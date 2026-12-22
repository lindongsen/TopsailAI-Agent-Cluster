#!/usr/bin/env bash
# Stop the isolated S7 streaming manual test using only the exact resources this
# run created: the tmux session, the start_services supervisor (exact PID), the
# mock LLM wrapper (exact PID), any recorded agent PIDs and the PIDs the
# supervisor recorded. Every deletion is logged.
#
# Usage: tests/manual/s7-streaming/stop.sh <absolute-run-dir> [tmux-session]
# Requires TOPSAILAI_PYTHON (a python3 >= 3.9 interpreter); refused when unset.
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
RUN_DIR=${1:-"${PROJECT_DIR}/.tmp/s7-streaming/run"}
CLI_TMUX=${2:-${S7_CLI_TMUX:-s7-streaming-cli}}
STOP_TIMEOUT_SECONDS=${STOP_TIMEOUT_SECONDS:-30}
: "${TOPSAILAI_PYTHON:?set TOPSAILAI_PYTHON to a python3 interpreter (>= 3.9) used to parse the recorded PID list}"
case "${RUN_DIR}/" in
  "${PROJECT_DIR}/.tmp/"*) ;;
  *) echo "run dir must live under ${PROJECT_DIR}/.tmp/: ${RUN_DIR}" >&2; exit 1 ;;
esac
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

# Agent PIDs recorded by the manual run (one per line, exact PIDs only).
if [ -f "${RUN_DIR}/agent-pids.txt" ]; then
  while read -r pid; do
    [ -n "${pid}" ] || continue
    if kill -0 "${pid}" 2>/dev/null; then
      kill -TERM "${pid}" 2>/dev/null || true
      for _ in $(seq 1 10); do kill -0 "${pid}" 2>/dev/null || break; sleep 0.5; done
      kill -0 "${pid}" 2>/dev/null && kill -KILL "${pid}" 2>/dev/null || true
      log "stopped recorded agent pid ${pid}"
    else
      log "recorded agent pid ${pid} already exited"
    fi
  done < "${RUN_DIR}/agent-pids.txt"
fi

PIDS_FILE="${RUN_DIR}/runtime/pids-both.json"
if [ -f "${PIDS_FILE}" ]; then
  for pid in $("${TOPSAILAI_PYTHON}" -c 'import json,sys;print(" ".join(str(p) for p in json.load(open(sys.argv[1]))))' "${PIDS_FILE}"); do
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

# start.sh presents TOPSAILAI_HOME through a short symlink in /tmp so the
# AF_UNIX control socket path stays under the 107-byte limit. Remove only that
# link, and only when it still points at this run's provider-home.
SHORT_HOME="/tmp/s7-ph-$(printf '%s' "${RUN_DIR}" | sha1sum | cut -c1-8)"
if [ -L "${SHORT_HOME}" ]; then
  target=$(readlink "${SHORT_HOME}")
  if [ "${target}" = "${RUN_DIR}/provider-home" ]; then
    rm -f "${SHORT_HOME}"
    log "removed short provider-home symlink ${SHORT_HOME} -> ${target}"
  else
    log "short provider-home symlink ${SHORT_HOME} points elsewhere (${target}); left in place"
  fi
else
  log "short provider-home symlink ${SHORT_HOME} absent"
fi

log "tmux sessions remaining:"
tmux ls 2>&1 | tee -a "${LOG}" || true
