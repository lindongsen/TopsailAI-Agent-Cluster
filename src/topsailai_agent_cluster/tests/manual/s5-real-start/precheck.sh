#!/usr/bin/env bash
# S5-B2: prove the disposable project settings fix with a direct business-CLI
# launch before any cluster is started.
#
# Starts the loopback mock LLM (tmux `s5-precheck-mock`), writes the project
# settings.yaml (ai_agent_driver + workspace + context + loopback environment),
# runs `topsailai workspace agent <folder> --background --json --non-interactive
# --task ...` with an isolated HOME/TOPSAILAI_HOME, captures the receipt, asks
# the mock LLM for its captured request state, and stops what this script
# started by exact PID / exact tmux session.
#
# Usage: tests/manual/s5-real-start/precheck.sh <absolute-run-dir>
# Requires TOPSAILAI_REPO (the TopsailAI source root) and TOPSAILAI_PYTHON
# (a python3 >= 3.9 interpreter); both are refused when unset.
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
RUN_DIR=${1:-"${PROJECT_DIR}/.tmp/s5-real-start/precheck"}
case "${RUN_DIR}/" in
  "${PROJECT_DIR}/.tmp/"*) ;;
  *) echo "run dir must live under ${PROJECT_DIR}/.tmp/: ${RUN_DIR}" >&2; exit 1 ;;
esac

# The TopsailAI source root is required, never defaulted: a personal absolute
# path in a committed script is a site value, and a wrong default would silently
# run the harness against the wrong checkout.
: "${TOPSAILAI_REPO:?set TOPSAILAI_REPO to the TopsailAI source root (the directory containing bin/topsailai)}"
: "${TOPSAILAI_PYTHON:?set TOPSAILAI_PYTHON to a python3 interpreter (>= 3.9) used to launch the loopback mock LLM}"
TOPSAILAI_BIN="${TOPSAILAI_REPO}/bin/topsailai"
MOCK_LLM="${TOPSAILAI_REPO}/tests/mock/llm_mock_server.py"
MOCK_TMUX=s5-precheck-mock
FOLDER="${RUN_DIR}/proj-root/proj-a"

if tmux has-session -t "${MOCK_TMUX}" 2>/dev/null; then
  echo "tmux session already exists: ${MOCK_TMUX}" >&2
  exit 1
fi

MOCK_CHILD_PID_FILE="${RUN_DIR}/runtime/mock-llm-child.pid"
cleanup() {
  local code=$?
  if tmux has-session -t "${MOCK_TMUX}" 2>/dev/null; then
    tmux kill-session -t "${MOCK_TMUX}"
    echo "stopped tmux session ${MOCK_TMUX}"
  fi
  if [ -f "${MOCK_CHILD_PID_FILE}" ]; then
    local child
    child=$(cat "${MOCK_CHILD_PID_FILE}")
    if kill -0 "${child}" 2>/dev/null; then
      kill -TERM "${child}" 2>/dev/null || true
      sleep 0.5
      kill -0 "${child}" 2>/dev/null && kill -KILL "${child}" 2>/dev/null || true
      echo "stopped mock llm child pid ${child}"
    else
      echo "mock llm child pid ${child} already exited"
    fi
  fi
  exit "${code}"
}
trap cleanup EXIT

rm -rf "${RUN_DIR}"
mkdir -p "${RUN_DIR}/runtime" "${RUN_DIR}/provider-home/workspace/task" \
  "${RUN_DIR}/home" "${RUN_DIR}/logs" "${RUN_DIR}/out" "${FOLDER}/.topsailai"

PORT_FILE="${RUN_DIR}/runtime/mock-llm.port"
tmux new-session -d -s "${MOCK_TMUX}" \
  "'${TOPSAILAI_PYTHON}' '${PROJECT_DIR}/tests/manual/s5-real-start/mock_llm.py' --server '${MOCK_LLM}' --port-file '${PORT_FILE}' --log '${RUN_DIR}/logs/mock-llm.log'"
deadline=$(( $(date +%s) + 60 ))
while [ ! -f "${PORT_FILE}" ]; do
  [ "$(date +%s)" -ge "${deadline}" ] && { echo "mock LLM port not reported" >&2; exit 1; }
  sleep 0.2
done
LLM_PORT=$(cat "${PORT_FILE}")
echo "MOCK_LLM port=${LLM_PORT}"

cat > "${FOLDER}/.topsailai/settings.yaml" <<SETTINGS
ai_agent_driver: "topsailai_agent_chats"
workspace: "."
context:
  _: []
  default: []
environment:
  _:
    OPENAI_API_BASE: "http://127.0.0.1:${LLM_PORT}/v1"
    OPENAI_BASE_URL: "http://127.0.0.1:${LLM_PORT}/v1"
    OPENAI_API_KEY: "mock-key"
    OPENAI_MODEL: "topsailai-mock"
    LLM_RESPONSE_STREAM: "0"
    # The auto session-name call always streams, so disable it as start.sh and
    # the TopsailAI BDD harnesses do.
    TOPSAILAI_AUTO_SESSION_NAME_ENABLED: "0"
SETTINGS

set +e
env -i PATH="$(dirname "${TOPSAILAI_PYTHON}"):${TOPSAILAI_REPO}/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
  HOME="${RUN_DIR}/home" \
  TOPSAILAI_HOME="${RUN_DIR}/provider-home" \
  TOPSAILAI_PROJECT_WORKSPACE="${FOLDER}" \
  TOPSAILAI_PWD="${FOLDER}" \
  TMPDIR="${RUN_DIR}/runtime" \
  LANG=C.UTF-8 \
  "${TOPSAILAI_BIN}" workspace agent "${FOLDER}" --background --json --non-interactive --task "s5 precheck task" \
  > "${RUN_DIR}/out/agent-start.json" 2> "${RUN_DIR}/out/agent-start.err"
RC=$?
set -e
echo "AGENT_START_RC=${RC}"
head -c 4000 "${RUN_DIR}/out/agent-start.json"; echo
head -c 2000 "${RUN_DIR}/out/agent-start.err"; echo

echo "--- waiting for the mock LLM to capture a completion request ---"
deadline=$(( $(date +%s) + 60 ))
captured=0
while [ "$(date +%s)" -lt "${deadline}" ]; do
  curl -s -m 5 "http://127.0.0.1:${LLM_PORT}/debug/state" > "${RUN_DIR}/out/mock-state.json" || true
  if grep -Eq '"total_requests": *[1-9]' "${RUN_DIR}/out/mock-state.json" 2>/dev/null; then
    captured=1
    break
  fi
  sleep 1
done
echo "MOCK_REQUEST_CAPTURED=${captured}"
head -c 4000 "${RUN_DIR}/out/mock-state.json"; echo

echo "--- launch logs ---"
ls -la "${RUN_DIR}/provider-home/workspace/task/" 2>/dev/null || true
for f in "${RUN_DIR}/provider-home/workspace/task/"*.agent-launch.log; do
  [ -f "$f" ] || continue
  echo "== $(basename "$f") =="
  tail -30 "$f"
done
