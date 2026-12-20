#!/usr/bin/env python3
"""Start the loopback OpenAI-compatible mock LLM scripted by request ordinal.

The mock server belongs to the TopsailAI project. Its command-line entry point
exposes only a single ``--reply`` value, while ``MockServerConfig`` carries
``complete_response_replies``, a tuple selected by the completion request
number. S6 needs a different reply per turn (the first turn must leave the
driver alive on its input pipe, later turns answer the send and btw messages),
so this wrapper starts the server in-process with that tuple and publishes the
chosen port to a file.

The server runs in a daemon thread and is shut down in the finally block, so
stopping the wrapper cannot leave the listener behind. SIGTERM/SIGINT are
turned into SystemExit so the finally block actually runs.
"""
import argparse
import json
from pathlib import Path
import signal
import sys
import threading


def _raise_system_exit(signum, frame):
    """Turn SIGTERM/SIGINT into SystemExit so the finally block stops the server."""
    raise SystemExit(128 + signum)


def _load_replies(args) -> tuple[str, ...]:
    """Return the per-request reply tuple from the file or the inline option."""
    if args.replies_file:
        raw = json.loads(Path(args.replies_file).read_text(encoding="utf-8"))
    elif args.replies:
        raw = json.loads(args.replies)
    else:
        raw = [json.dumps([{"step_name": "final_answer", "raw_text": "s6 mock final answer"}])]
    if not isinstance(raw, list) or not all(isinstance(item, str) for item in raw):
        raise SystemExit("replies must be a JSON list of reply strings")
    return tuple(raw)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, type=Path, help="TopsailAI repository root")
    parser.add_argument("--port-file", required=True, type=Path)
    parser.add_argument("--log", required=True, type=Path)
    parser.add_argument("--replies-file", type=Path)
    parser.add_argument("--replies")
    parser.add_argument("--request-body-capacity", type=int, default=64)
    args = parser.parse_args()

    signal.signal(signal.SIGTERM, _raise_system_exit)
    signal.signal(signal.SIGINT, _raise_system_exit)

    sys.path.insert(0, str(args.repo))
    from tests.mock.llm_mock_server import MockServerConfig, create_server

    replies = _load_replies(args)
    server = create_server(
        MockServerConfig(
            port=0,
            complete_response_replies=replies,
            request_body_capacity=args.request_body_capacity,
        )
    )
    thread = threading.Thread(
        target=server.serve_forever,
        name="s6-mock-llm-server",
        daemon=True,
    )
    thread.start()
    port = server.server_port
    args.port_file.write_text(str(port), encoding="utf-8")
    args.log.write_text(
        f"mock llm listening on 127.0.0.1:{port} replies={len(replies)}\n",
        encoding="utf-8",
    )
    print(f"READY mock_llm port={port} replies={len(replies)}", flush=True)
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
