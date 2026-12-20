#!/usr/bin/env bash
# Stop the isolated S4 mutation manual test using only the exact resources this
# run created: the two tmux sessions, the start_services supervisor (exact PID)
# and the PIDs the supervisor recorded. Every deletion is logged.
#
# Usage: tests/manual/s4-mutation/stop.sh <absolute-run-dir>
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
RUN_DIR=${1:-"${PROJECT_DIR}/.tmp/s4-mutation/run"}
case "${RUN_DIR}/" in
  "${PROJECT_DIR}/.tmp/"*) ;;
  *) echo "run dir must live under ${PROJECT_DIR}/.tmp/: ${RUN_DIR}" >&2; exit 1 ;;
esac
SERVICES_TMUX=${S4_SERVICES_TMUX:-s4-mutation-services}
CLI_TMUX=${S4_CLI_TMUX:-s4-mutation-cli}
STOP_TIMEOUT_SECONDS=${STOP_TIMEOUT_SECONDS:-30}
LOG="${RUN_DIR}/stop.log"

log() { printf '%s\n' "$*" | tee -a "${LOG}"; }

if tmux has-session -t "${CLI_TMUX}" 2>/dev/null; then
  tmux kill-session -t "${CLI_TMUX}"
  log "killed tmux session ${CLI_TMUX}"
else
  log "tmux session ${CLI_TMUX} absent"
fi
if tmux has-session -t "${SERVICES_TMUX}" 2>/dev/null; then
  tmux kill-session -t "${SERVICES_TMUX}"
  log "killed tmux session ${SERVICES_TMUX}"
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
