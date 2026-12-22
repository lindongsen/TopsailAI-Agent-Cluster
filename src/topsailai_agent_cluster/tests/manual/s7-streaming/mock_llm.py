#!/usr/bin/env python3
"""Start the loopback OpenAI-compatible mock LLM from a JSON scenario file.

The mock server belongs to the TopsailAI project. Its command-line entry point
exposes only a single ``--reply`` value, while ``MockServerConfig`` carries every
S7 knob (streamed chunks, streamed tool-call deltas, scripted SSE errors,
scripted HTTP errors, delays and tool-call responses). S7 needs those per
request ordinal, so this wrapper builds the config from a JSON file and starts
the server in-process.

Two S7 faults have no ``MockServerConfig`` field: a stream with no ``[DONE]`` and
a mid-stream disconnect. They are injected by a harness-side handler subclass
that this wrapper installs in the mock module's request-handler name after the
module is imported and before the server is created, so the TopsailAI project is
never modified.

The server runs in a daemon thread and is shut down in the finally block, so
stopping the wrapper cannot leave the listener behind. SIGTERM/SIGINT are turned
into SystemExit so the finally block actually runs.
"""
import argparse
import json
from pathlib import Path
import signal
import sys
import threading

# Configuration fields that the mock server expects as tuples. JSON has only
# arrays, so each declared field is converted to the exact shape it names.
TUPLE_OF_STR_FIELDS = ("complete_response_replies", "stream_chunks", "stream_error_messages")
TUPLE_OF_FLOAT_FIELDS = (
    "response_header_delays",
    "first_chunk_delays",
    "after_first_chunk_delays",
    "complete_response_delays",
)
TUPLE_OF_TUPLE_OF_STR_FIELDS = ("stream_response_chunks",)
TUPLE_OF_DICT_TUPLE_FIELDS = ("tool_call_responses", "stream_tool_call_deltas")
TUPLE_OF_HTTP_ERROR_FIELDS = ("stream_http_error_responses",)
SCALAR_FIELDS = (
    "report_usage",
    "report_cache_usage",
    "request_body_capacity",
    "cache_capacity",
    "chars_per_token",
    "lifecycle_capacity",
    "tool_call_response_content",
)


def _raise_system_exit(signum, frame):
    """Turn SIGTERM/SIGINT into SystemExit so the finally block stops the server."""
    raise SystemExit(128 + signum)


def _as_tuple(value, field):
    """Convert one JSON array into the tuple the named field declares."""
    if value is None:
        return None
    if not isinstance(value, list):
        raise SystemExit(f"{field} must be a JSON array or null")
    return tuple(value)


def _to_config_kwargs(raw):
    """Build MockServerConfig keyword arguments from the decoded JSON object."""
    kwargs = {}
    for field in SCALAR_FIELDS:
        if field in raw:
            kwargs[field] = raw[field]
    for field in TUPLE_OF_STR_FIELDS:
        if field in raw:
            kwargs[field] = _as_tuple(raw[field], field)
    for field in TUPLE_OF_FLOAT_FIELDS:
        if field in raw:
            kwargs[field] = tuple(float(item) for item in _as_tuple(raw[field], field))
    for field in TUPLE_OF_TUPLE_OF_STR_FIELDS:
        if field in raw:
            kwargs[field] = tuple(tuple(item) for item in _as_tuple(raw[field], field))
    for field in TUPLE_OF_DICT_TUPLE_FIELDS:
        if field in raw:
            # Each entry is either null (no tool call for that response ordinal)
            # or a tuple of dicts, so a JSON array inside a response must become
            # a tuple before the mock validates the native fixture shape.
            kwargs[field] = tuple(
                None if entry is None else tuple(entry)
                for entry in _as_tuple(raw[field], field)
            )
    for field in TUPLE_OF_HTTP_ERROR_FIELDS:
        if field in raw:
            kwargs[field] = tuple(
                (int(status), str(message)) for status, message in _as_tuple(raw[field], field)
            )
    unknown = set(raw) - set(SCALAR_FIELDS) - set(TUPLE_OF_STR_FIELDS) \
        - set(TUPLE_OF_FLOAT_FIELDS) - set(TUPLE_OF_TUPLE_OF_STR_FIELDS) \
        - set(TUPLE_OF_DICT_TUPLE_FIELDS) - set(TUPLE_OF_HTTP_ERROR_FIELDS) - {"faults"}
    if unknown:
        raise SystemExit(f"unknown mock config fields: {sorted(unknown)}")
    return kwargs


def _to_fault_sets(raw_faults):
    """Return the fault ordinals as sets of zero-based response indices."""
    if raw_faults is None:
        return set(), set()
    if not isinstance(raw_faults, dict):
        raise SystemExit("faults must be a JSON object")
    unknown = set(raw_faults) - {"missing_done", "disconnect_after_first_chunk"}
    if unknown:
        raise SystemExit(f"unknown fault names: {sorted(unknown)}")
    missing = {int(number) - 1 for number in raw_faults.get("missing_done", [])}
    disconnect = {int(number) - 1 for number in raw_faults.get("disconnect_after_first_chunk", [])}
    return missing, disconnect


def install_fault_handler(module, missing_done, disconnect_after_first_chunk):
    """Install a handler subclass that injects the two faults S7 needs.

    A missing ``[DONE]`` suppresses only the terminating sentinel. A mid-stream
    disconnect raises after the first content chunk is flushed, so the client
    sees headers and one chunk followed by an abrupt close.
    """
    base = module.LLMMockRequestHandler

    class InjectedDisconnect(Exception):
        """Signal an intentional mid-stream transport close."""

    class FaultInjectingHandler(base):
        def _write_stream(self, payload, cache_result, lifecycle):
            """Remember the response ordinal so the SSE writer can consult faults."""
            self._s7_index = cache_result["request_number"] - 1
            super()._write_stream(payload, cache_result, lifecycle)

        def _write_sse(self, payload):
            """Drop the [DONE] sentinel or abort mid-stream when configured."""
            index = getattr(self, "_s7_index", -1)
            if payload == "[DONE]" and index in missing_done:
                return
            super()._write_sse(payload)
            if index in disconnect_after_first_chunk and payload != "[DONE]":
                self._s7_sent = getattr(self, "_s7_sent", 0) + 1
                if self._s7_sent >= 2:
                    raise InjectedDisconnect(f"injected mid-stream disconnect at response {index}")

        def do_POST(self):
            """Swallow the intentional disconnect so no traceback reaches the log."""
            try:
                super().do_POST()
            except InjectedDisconnect:
                self.close_connection = True

    module.LLMMockRequestHandler = FaultInjectingHandler


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, type=Path, help="TopsailAI repository root")
    parser.add_argument("--port-file", required=True, type=Path)
    parser.add_argument("--log", required=True, type=Path)
    parser.add_argument("--config-file", required=True, type=Path)
    args = parser.parse_args()

    signal.signal(signal.SIGTERM, _raise_system_exit)
    signal.signal(signal.SIGINT, _raise_system_exit)

    raw = json.loads(args.config_file.read_text(encoding="utf-8"))
    if not isinstance(raw, dict):
        raise SystemExit("the scenario config must be a JSON object")
    missing_done, disconnect = _to_fault_sets(raw.get("faults"))
    kwargs = _to_config_kwargs(raw)

    sys.path.insert(0, str(args.repo))
    from tests.mock import llm_mock_server

    install_fault_handler(llm_mock_server, missing_done, disconnect)
    server = llm_mock_server.create_server(
        llm_mock_server.MockServerConfig(port=0, **kwargs)
    )
    thread = threading.Thread(
        target=server.serve_forever,
        name="s7-mock-llm-server",
        daemon=True,
    )
    thread.start()
    port = server.server_port
    args.port_file.write_text(str(port), encoding="utf-8")
    args.log.write_text(
        f"mock llm listening on 127.0.0.1:{port} config={args.config_file}"
        f" missing_done={sorted(missing_done)} disconnect={sorted(disconnect)}\n",
        encoding="utf-8",
    )
    print(
        f"READY mock_llm port={port} missing_done={sorted(missing_done)}"
        f" disconnect={sorted(disconnect)}",
        flush=True,
    )
    try:
        thread.join()
    except KeyboardInterrupt:
        return 0
    finally:
        server.shutdown()
        server.server_close()
        print(f"stopped mock_llm port {port}", flush=True)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
