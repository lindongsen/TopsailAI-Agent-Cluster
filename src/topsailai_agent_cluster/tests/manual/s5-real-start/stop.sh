#!/usr/bin/env bash
# Stop the isolated S5 real-provider manual test using only the exact resources
# this run created: the tmux session, the start_services supervisor (exact PID),
# the mock LLM wrapper (exact PID) and the PIDs the supervisor recorded. Every
# deletion is logged.
#
# Usage: tests/manual/s5-real-start/stop.sh <absolute-run-dir>
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
RUN_DIR=${1:-"${PROJECT_DIR}/.tmp/s5-real-start/run"}
case "${RUN_DIR}/" in
  "${PROJECT_DIR}/.tmp/"*) ;;
  *) echo "run dir must live under ${PROJECT_DIR}/.tmp/: ${RUN_DIR}" >&2; exit 1 ;;
esac
CLI_TMUX=${S5_CLI_TMUX:-s5-real-start-cli}
STOP_TIMEOUT_SECONDS=${STOP_TIMEOUT_SECONDS:-30}
LOG="${RUN_DIR}/stop.log"

log() { printf '%s\n' "$*" | tee -a "${LOG}"; }

if tmux has-session -t "${CLI_TMUX}" 2>/dev/null; then
  tmux kill-session -t "${CLI_TMUX}"
  log "killed tmux session ${CLI_TMUX}"
else
  log "tmux session ${CLI_TMUX} absent"
fi

if [ -f "${RUN_DIR}/start-services.pid" ]; then
  pid=$(cat "${RUN_DIR}/start-services.pid")
  if kill -0 "${pid}" 2>/dev/null; then
    kill -TERM "${pid}" 2>/dev/null || true
    for _ in $(seq 1 "${STOP_TIMEOUT_SECONDS}"); do
      kill -0 "${pid}" 2>/dev/null || break
      sleep 1
    done
    if kill -0 "${pid}" 2>/dev/null; then
      kill -KILL "${pid}" 2>/dev/null || true
      log "killed start_services pid ${pid} (HOLD)"
    else
      log "stopped start_services pid ${pid}"
    fi
  else
    log "start_services pid ${pid} already exited"
  fi
fi

if [ -f "${RUN_DIR}/mock-llm.pid" ]; then
  pid=$(cat "${RUN_DIR}/mock-llm.pid")
  if kill -0 "${pid}" 2>/dev/null; then
    kill -TERM "${pid}" 2>/dev/null || true
    for _ in $(seq 1 15); do kill -0 "${pid}" 2>/dev/null || break; sleep 1; done
    if kill -0 "${pid}" 2>/dev/null; then
      kill -KILL "${pid}" 2>/dev/null || true
      log "killed mock_llm pid ${pid} (HOLD)"
    else
      log "stopped mock_llm pid ${pid}"
    fi
  else
    log "mock_llm pid ${pid} already exited"
  fi
fi

if [ -f "${RUN_DIR}/runtime/mock-llm-child.pid" ]; then
  pid=$(cat "${RUN_DIR}/runtime/mock-llm-child.pid")
  if kill -0 "${pid}" 2>/dev/null; then
    kill -TERM "${pid}" 2>/dev/null || true
    for _ in $(seq 1 10); do kill -0 "${pid}" 2>/dev/null || break; sleep 0.5; done
    if kill -0 "${pid}" 2>/dev/null; then
      kill -KILL "${pid}" 2>/dev/null || true
      log "killed mock_llm child pid ${pid} (HOLD)"
    else
      log "stopped mock_llm child pid ${pid}"
    fi
  else
    log "mock_llm child pid ${pid} already exited"
  fi
fi

PIDS_FILE="${RUN_DIR}/runtime/pids-both.json"
if [ -f "${PIDS_FILE}" ]; then
  for pid in $(python3 -c 'import json,sys;print(" ".join(str(p) for p in json.load(open(sys.argv[1]))))' "${PIDS_FILE}"); do
    if kill -0 "${pid}" 2>/dev/null; then
      kill -TERM "${pid}" 2>/dev/null || true
      for _ in $(seq 1 10); do kill -0 "${pid}" 2>/dev/null || break; sleep 0.5; done
      kill -0 "${pid}" 2>/dev/null && kill -KILL "${pid}" 2>/dev/null || true
      log "stopped recorded child pid ${pid}"
    else
      log "recorded child pid ${pid} already exited"
    fi
  done
fi

log "tmux sessions remaining:"
tmux ls 2>&1 | tee -a "${LOG}" || true
