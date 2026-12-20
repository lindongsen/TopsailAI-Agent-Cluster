#!/usr/bin/env bash
# S6-A precheck: prove the multi-turn harness before any cluster is started.
#
# Starts the ordinal-scripted loopback mock LLM, writes the disposable project
# settings.yaml with the session input pipe enabled, runs
# `topsailai workspace agent <folder> --background --json --non-interactive
# --task ...` with an isolated HOME/TOPSAILAI_HOME, then checks the three S6-A
# acceptance points:
#   1. the driver stays at ">>> Your Turn" (it did not exit on closed stdin);
#   2. the FIFO {session}.{pid}.session.pipe exists under the run-local
#      TOPSAILAI_HOME/workspace/task/;
#   3. one `runtime send` produces a further completion in /debug/state whose
#      request body carries the sent text.
# Everything this script starts is stopped by exact PID in the EXIT trap.
#
# Usage: tests/manual/s6-lifecycle/precheck.sh <absolute-run-dir>
# Requires TOPSAILAI_REPO (the TopsailAI source root) and TOPSAILAI_PYTHON
# (a python3 >= 3.9 interpreter); both are refused when unset.
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
RUN_DIR=${1:-"${PROJECT_DIR}/.tmp/s6-lifecycle/precheck"}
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
REPLIES_FILE=${S6_REPLIES_FILE:-"${PROJECT_DIR}/tests/manual/s6-lifecycle/replies.json"}
FOLDER="${RUN_DIR}/proj-root/proj-a"
TASK_DIR="${RUN_DIR}/provider-home/workspace/task"

MOCK_PID=""
AGENT_PID=""
cleanup() {
  local code=$?
  if [ -n "${AGENT_PID}" ] && kill -0 "${AGENT_PID}" 2>/dev/null; then
    kill -TERM "${AGENT_PID}" 2>/dev/null || true
    for _ in $(seq 1 10); do kill -0 "${AGENT_PID}" 2>/dev/null || break; sleep 0.5; done
    kill -0 "${AGENT_PID}" 2>/dev/null && kill -KILL "${AGENT_PID}" 2>/dev/null || true
    echo "stopped agent pid ${AGENT_PID}"
  fi
  if [ -n "${MOCK_PID}" ] && kill -0 "${MOCK_PID}" 2>/dev/null; then
    kill -TERM "${MOCK_PID}" 2>/dev/null || true
    for _ in $(seq 1 10); do kill -0 "${MOCK_PID}" 2>/dev/null || break; sleep 0.5; done
    kill -0 "${MOCK_PID}" 2>/dev/null && kill -KILL "${MOCK_PID}" 2>/dev/null || true
    echo "stopped mock llm pid ${MOCK_PID}"
  fi
  exit "${code}"
}
trap cleanup EXIT

rm -rf "${RUN_DIR}"
mkdir -p "${RUN_DIR}/runtime" "${TASK_DIR}" "${RUN_DIR}/home" "${RUN_DIR}/logs" \
  "${RUN_DIR}/out" "${FOLDER}/.topsailai"

PORT_FILE="${RUN_DIR}/runtime/mock-llm.port"
"${TOPSAILAI_PYTHON}" "${PROJECT_DIR}/tests/manual/s6-lifecycle/mock_llm.py" \
  --repo "${TOPSAILAI_REPO}" \
  --port-file "${PORT_FILE}" \
  --log "${RUN_DIR}/logs/mock-llm.log" \
  --replies-file "${REPLIES_FILE}" \
  > "${RUN_DIR}/out/mock-start.log" 2>&1 &
MOCK_PID=$!
deadline=$(( $(date +%s) + 60 ))
while [ ! -f "${PORT_FILE}" ]; do
  if ! kill -0 "${MOCK_PID}" 2>/dev/null; then
    cat "${RUN_DIR}/out/mock-start.log" >&2 || true
    echo "mock LLM exited before reporting a port" >&2
    exit 1
  fi
  [ "$(date +%s)" -ge "${deadline}" ] && { echo "mock LLM port not reported" >&2; exit 1; }
  sleep 0.2
done
LLM_PORT=$(cat "${PORT_FILE}")
echo "MOCK_LLM port=${LLM_PORT} pid=${MOCK_PID}"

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
    TOPSAILAI_AUTO_SESSION_NAME_ENABLED: "0"
    TOPSAILAI_INPUT_PIPE_ENABLED: "1"
    TOPSAILAI_INPUT_PIPE_TIMEOUT: ""
SETTINGS

set +e
env -i PATH="$(dirname "${TOPSAILAI_PYTHON}"):${TOPSAILAI_REPO}/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
  HOME="${RUN_DIR}/home" \
  TOPSAILAI_HOME="${RUN_DIR}/provider-home" \
  TOPSAILAI_PROJECT_WORKSPACE="${FOLDER}" \
  TOPSAILAI_PWD="${FOLDER}" \
  TMPDIR="${RUN_DIR}/runtime" \
  LANG=C.UTF-8 \
  "${TOPSAILAI_BIN}" workspace agent "${FOLDER}" --background --json --non-interactive --task "s6 precheck task" \
  > "${RUN_DIR}/out/agent-start.json" 2> "${RUN_DIR}/out/agent-start.err"
RC=$?
set -e
echo "AGENT_START_RC=${RC}"
head -c 2000 "${RUN_DIR}/out/agent-start.json"; echo

echo "--- waiting for the driver to reach >>> Your Turn ---"
deadline=$(( $(date +%s) + 60 ))
turn_ready=0
while [ "$(date +%s)" -lt "${deadline}" ]; do
  if grep -Fq ">>> Your Turn" "${TASK_DIR}"/*.session.stdout 2>/dev/null; then
    turn_ready=1
    break
  fi
  sleep 0.5
done
echo "DRIVER_AT_YOUR_TURN=${turn_ready}"

META=$(ls "${TASK_DIR}"/*.session.meta 2>/dev/null | head -1 || true)
if [ -z "${META}" ]; then
  echo "no session meta found" >&2
  exit 1
fi
SESSION_ID=$("${TOPSAILAI_PYTHON}" -c 'import json,sys;print(json.load(open(sys.argv[1]))["session_id"])' "${META}")
AGENT_PID=$("${TOPSAILAI_PYTHON}" -c 'import json,sys;print(json.load(open(sys.argv[1]))["pid"])' "${META}")
echo "SESSION_ID=${SESSION_ID} AGENT_PID=${AGENT_PID}"
echo "${AGENT_PID}" > "${RUN_DIR}/agent-pid.txt"

PIPE="${TASK_DIR}/${SESSION_ID}.${AGENT_PID}.session.pipe"
if [ -p "${PIPE}" ]; then
  echo "FIFO_EXISTS=1 path=${PIPE}"
else
  echo "FIFO_EXISTS=0 path=${PIPE}"
fi

echo "--- one runtime send ---"
set +e
env -i PATH="$(dirname "${TOPSAILAI_PYTHON}"):${TOPSAILAI_REPO}/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
  HOME="${RUN_DIR}/home" \
  TOPSAILAI_HOME="${RUN_DIR}/provider-home" \
  TOPSAILAI_PROJECT_WORKSPACE="${FOLDER}" \
  TOPSAILAI_PWD="${FOLDER}" \
  TMPDIR="${RUN_DIR}/runtime" \
  LANG=C.UTF-8 \
  "${TOPSAILAI_BIN}" runtime send -s "${SESSION_ID}" -p "${AGENT_PID}" -m "s6 precheck send text" --json \
  > "${RUN_DIR}/out/send.json" 2> "${RUN_DIR}/out/send.err"
SEND_RC=$?
set -e
echo "SEND_RC=${SEND_RC}"
head -c 2000 "${RUN_DIR}/out/send.json"; echo

echo "--- waiting for a second completion in /debug/state ---"
deadline=$(( $(date +%s) + 60 ))
second=0
while [ "$(date +%s)" -lt "${deadline}" ]; do
  curl -s -m 5 "http://127.0.0.1:${LLM_PORT}/debug/state" > "${RUN_DIR}/out/mock-state.json" || true
  if grep -Eq '"total_requests": *[2-9]' "${RUN_DIR}/out/mock-state.json" 2>/dev/null; then
    second=1
    break
  fi
  sleep 1
done
echo "SECOND_COMPLETION=${second}"
"${TOPSAILAI_PYTHON}" - "${RUN_DIR}/out/mock-state.json" <<'PY'
import json, sys
state = json.load(open(sys.argv[1]))
bodies = state.get("request_bodies", [])
print("request_bodies_count=", len(bodies))
for record in bodies:
    body = record.get("body") or {}
    messages = body.get("messages") or []
    texts = []
    for message in messages:
        content = message.get("content")
        if isinstance(content, str):
            texts.append(content)
        elif isinstance(content, list):
            texts.extend(str(item) for item in content)
    joined = "\n".join(texts)
    print(f"request_number={record.get('request_number')} messages={len(messages)} "
          f"has_send_text={'s6 precheck send text' in joined}")
PY

echo "--- session stdout tail ---"
tail -20 "${TASK_DIR}/${SESSION_ID}.${AGENT_PID}.session.stdout" 2>/dev/null || true
