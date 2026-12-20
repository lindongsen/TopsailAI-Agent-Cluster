#!/usr/bin/env python3
"""Start the loopback OpenAI-compatible mock LLM and report its port.

The mock server itself belongs to the TopsailAI project; this wrapper only
starts it with --port 0, waits for its listening line and writes the chosen port
to a file, so the caller reads one machine-readable fact instead of parsing a
log line.

The child process is owned by this wrapper and is terminated in the finally
block, so stopping the wrapper cannot leave the mock server behind.
"""
import argparse
import json
from pathlib import Path
import re
import signal
import subprocess
import sys


def _raise_system_exit(signum, frame):
    """Turn SIGTERM/SIGINT into SystemExit so the finally block stops the child.

    Without this a SIGTERM kills the wrapper immediately: the finally block never
    runs and the mock server child survives as an orphan (observed in the S5-B
    first attempt, child pid leaked with ppid 1).
    """
    raise SystemExit(128 + signum)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--server", required=True, type=Path)
    parser.add_argument("--port-file", required=True, type=Path)
    parser.add_argument("--log", required=True, type=Path)
    # The agent parses a step list, so the baseline reply is a JSON step list
    # with a final_answer step (the same shape the TopsailAI BDD harnesses use,
    # tests/bdd/support/summary_provider.py:19). Plain text "Mock response" is
    # reported as "LLM Mistake: maybe only thought" and ends the turn.
    default_reply = json.dumps([{"step_name": "final_answer", "raw_text": "s5 mock final answer"}])
    parser.add_argument("--reply", default=default_reply)
    args = parser.parse_args()

    signal.signal(signal.SIGTERM, _raise_system_exit)
    signal.signal(signal.SIGINT, _raise_system_exit)

    process = subprocess.Popen(
        [sys.executable, str(args.server), "--host", "127.0.0.1", "--port", "0", "--reply", args.reply],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        bufsize=1,
    )
    # The child PID is also written to a file so stop.sh can clean up by exact
    # PID even if the wrapper's trap cannot run.
    child_pid_file = args.port_file.with_name("mock-llm-child.pid")
    child_pid_file.write_text(str(process.pid), encoding="utf-8")
    if process.stdout is None:
        raise SystemExit("mock LLM has no stdout")

    port = 0
    try:
        with args.log.open("w", encoding="utf-8") as log:
            for line in process.stdout:
                log.write(line)
                log.flush()
                match = re.search(r"listening at http://[^:]+:(\d+)/v1", line)
                if match and port == 0:
                    port = int(match.group(1))
                    args.port_file.write_text(str(port), encoding="utf-8")
                    print(f"READY mock_llm port={port} pid={process.pid}", flush=True)
                # Keep draining so the mock server never blocks on a full pipe.
            return process.wait()
    except KeyboardInterrupt:
        return 0
    finally:
        if process.poll() is None:
            process.terminate()
            try:
                process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=5)
            print(f"stopped mock_llm pid {process.pid}", flush=True)
        try:
            child_pid_file.unlink()
        except FileNotFoundError:
            pass


if __name__ == "__main__":
    raise SystemExit(main())
