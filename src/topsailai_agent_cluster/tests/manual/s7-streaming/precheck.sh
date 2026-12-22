#!/usr/bin/env bash
# S7 precheck: prove the streaming harness before any cluster is started.
#
# Starts the loopback mock LLM from one scenario config, writes the disposable
# project settings.yaml with LLM_RESPONSE_STREAM=1, runs
# `topsailai workspace agent <folder> --background --json --non-interactive
# --task ...` with an isolated HOME/TOPSAILAI_HOME, then checks the S7-A
# acceptance points:
#   1. the reply text reaches the session stdout;
#   2. /debug/state shows the completion request carried "stream": true;
#   3. the lifecycle record shows more than one streamed item (first_item_sent
#      and response_finished on the same request number).
# Everything this script starts is stopped by exact PID in the EXIT trap.
#
# Usage: tests/manual/s7-streaming/precheck.sh <absolute-run-dir> [scenario]
# Requires TOPSAILAI_REPO (the TopsailAI source root) and TOPSAILAI_PYTHON
# (a python3 >= 3.9 interpreter); both are refused when unset.
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
RUN_DIR=${1:-"${PROJECT_DIR}/.tmp/s7-streaming/precheck"}
SCENARIO=${2:-s7a-streaming}
case "${RUN_DIR}/" in
  "${PROJECT_DIR}/.tmp/"*) ;;
  *) echo "run dir must live under ${PROJECT_DIR}/.tmp/: ${RUN_DIR}" >&2; exit 1 ;;
esac

SCENARIO_DIR="${PROJECT_DIR}/tests/manual/s7-streaming/scenarios/${SCENARIO}"
if [ ! -f "${SCENARIO_DIR}/mock.json" ]; then
  echo "unknown scenario (no ${SCENARIO_DIR}/mock.json)" >&2
  exit 1
fi
SETTINGS_ENV="${SCENARIO_DIR}/settings.env"
if [ ! -f "${SETTINGS_ENV}" ]; then
  echo "scenario ${SCENARIO} has no settings.env" >&2
  exit 1
fi

# The TopsailAI source root is required, never defaulted: a personal absolute
# path in a committed script is a site value, and a wrong default would silently
# run the harness against the wrong checkout.
: "${TOPSAILAI_REPO:?set TOPSAILAI_REPO to the TopsailAI source root (the directory containing bin/topsailai)}"
: "${TOPSAILAI_PYTHON:?set TOPSAILAI_PYTHON to a python3 interpreter (>= 3.9) used to launch the loopback mock LLM}"
TOPSAILAI_BIN="${TOPSAILAI_REPO}/bin/topsailai"
FOLDER="${RUN_DIR}/proj-root/proj-a"
TASK_DIR="${RUN_DIR}/provider-home/workspace/task"
# The session control channel binds a Unix domain socket at
# ${TOPSAILAI_HOME}/workspace/task/{session}.{pid}.session.sock, and AF_UNIX
# paths are limited to about 107 bytes. RUN_DIR sits deep under the project's
# .tmp, so TOPSAILAI_HOME is presented through a short symlink in /tmp: the
# real files stay inside RUN_DIR, while the socket path stays bindable.
SHORT_HOME="/tmp/s7-ph-$(printf '%s' "${RUN_DIR}" | sha1sum | cut -c1-8)"
if [ "${#SHORT_HOME}" -gt 50 ]; then
  echo "short provider-home path is too long for an AF_UNIX control socket: ${SHORT_HOME}" >&2
  exit 1
fi
EXPECTED_REPLY=${S7_EXPECTED_REPLY:-"s7a streamed answer"}
WAIT_SECONDS=${S7_WAIT_SECONDS:-90}

MOCK_PID=""
AGENT_PID=""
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
  if [ -L "${SHORT_HOME}" ]; then
    target=$(readlink "${SHORT_HOME}")
    if [ "${target}" = "${RUN_DIR}/provider-home" ]; then
      rm -f "${SHORT_HOME}"
      echo "removed short provider-home symlink ${SHORT_HOME} -> ${target}"
    fi
  fi
  exit "${code}"
}
trap cleanup EXIT

rm -rf "${RUN_DIR}"
mkdir -p "${RUN_DIR}/runtime" "${TASK_DIR}" "${RUN_DIR}/home" "${RUN_DIR}/logs" \
  "${RUN_DIR}/out" "${FOLDER}/.topsailai"
if [ -L "${SHORT_HOME}" ]; then
  rm -f "${SHORT_HOME}"
  echo "removed stale symlink ${SHORT_HOME}"
elif [ -e "${SHORT_HOME}" ]; then
  echo "short provider-home path exists and is not a symlink: ${SHORT_HOME}" >&2
  exit 1
fi
ln -s "${RUN_DIR}/provider-home" "${SHORT_HOME}"
echo "PROVIDER_HOME ${SHORT_HOME} -> ${RUN_DIR}/provider-home"

PORT_FILE="${RUN_DIR}/runtime/mock-llm.port"
"${TOPSAILAI_PYTHON}" "${PROJECT_DIR}/tests/manual/s7-streaming/mock_llm.py" \
  --repo "${TOPSAILAI_REPO}" \
  --port-file "${PORT_FILE}" \
  --log "${RUN_DIR}/logs/mock-llm.log" \
  --config-file "${SCENARIO_DIR}/mock.json" \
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
echo "MOCK_LLM port=${LLM_PORT} pid=${MOCK_PID} scenario=${SCENARIO}"

{
  cat <<SETTINGS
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
    LLM_RESPONSE_STREAM: "1"
    TOPSAILAI_AUTO_SESSION_NAME_ENABLED: "0"
    TOPSAILAI_INPUT_PIPE_ENABLED: "1"
    TOPSAILAI_INPUT_PIPE_TIMEOUT: ""
    TOPSAILAI_LLM_RESPONSE_EVENTS_ENABLED: "0"
    TOPSAILAI_PRINT_TOOL_STAT: "0"
    TOPSAILAI_ENABLE_PARALLEL_TOOL_CALLS: "0"
SETTINGS
  while IFS= read -r line; do
    case "${line}" in
      ''|'#'*) continue ;;
    esac
    key=${line%%=*}
    value=${line#*=}
    case "${key}" in
      *[!A-Za-z0-9_]*)
        echo "scenario settings.env key is invalid: ${key}" >&2
        exit 1
        ;;
    esac
    case "${value}" in
      *'"'*)
        echo "scenario settings.env value must not contain a double quote: ${line}" >&2
        exit 1
        ;;
    esac
    printf '    %s: "%s"\n' "${key}" "${value}"
  done < "${SETTINGS_ENV}"
} > "${FOLDER}/.topsailai/settings.yaml"
echo "SETTINGS_OK"

set +e
env -i PATH="$(dirname "${TOPSAILAI_PYTHON}"):${TOPSAILAI_REPO}/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
  HOME="${RUN_DIR}/home" \
  TOPSAILAI_HOME="${SHORT_HOME}" \
  TOPSAILAI_PROJECT_WORKSPACE="${FOLDER}" \
  TOPSAILAI_PWD="${FOLDER}" \
  TMPDIR="${RUN_DIR}/runtime" \
  LANG=C.UTF-8 \
  "${TOPSAILAI_BIN}" workspace agent "${FOLDER}" --background --json --non-interactive --task "s7 precheck task" \
  > "${RUN_DIR}/out/agent-start.json" 2> "${RUN_DIR}/out/agent-start.err"
RC=$?
set -e
echo "AGENT_START_RC=${RC}"
head -c 2000 "${RUN_DIR}/out/agent-start.json"; echo

# The launcher answers before its child writes the session files, so wait for
# the meta instead of reading it once.
meta_deadline=$(( $(date +%s) + WAIT_SECONDS ))
META=""
while :; do
  META=$(ls "${TASK_DIR}"/*.session.meta 2>/dev/null | head -1 || true)
  if [ -n "${META}" ]; then
    break
  fi
  if [ "$(date +%s)" -ge "${meta_deadline}" ]; then
    echo "no session meta within ${WAIT_SECONDS}s" >&2
    exit 1
  fi
  sleep 0.5
done
SESSION_ID=$("${TOPSAILAI_PYTHON}" -c 'import json,sys;print(json.load(open(sys.argv[1]))["session_id"])' "${META}")
AGENT_PID=$("${TOPSAILAI_PYTHON}" -c 'import json,sys;print(json.load(open(sys.argv[1]))["pid"])' "${META}")
echo "SESSION_ID=${SESSION_ID} AGENT_PID=${AGENT_PID}"
echo "${AGENT_PID}" > "${RUN_DIR}/agent-pid.txt"
STDOUT_FILE="${TASK_DIR}/${SESSION_ID}.${AGENT_PID}.session.stdout"

echo "--- waiting for the reply in the session stdout ---"
deadline=$(( $(date +%s) + WAIT_SECONDS ))
reply_seen=0
while [ "$(date +%s)" -lt "${deadline}" ]; do
  if grep -Fq "${EXPECTED_REPLY}" "${STDOUT_FILE}" 2>/dev/null; then
    reply_seen=1
    break
  fi
  sleep 0.5
done
echo "REPLY_SEEN=${reply_seen} expected='${EXPECTED_REPLY}'"

curl -s -m 5 "http://127.0.0.1:${LLM_PORT}/debug/state" > "${RUN_DIR}/out/mock-state.json" || true
"${TOPSAILAI_PYTHON}" - "${RUN_DIR}/out/mock-state.json" "${EXPECTED_REPLY}" <<'PY'
import json, sys

state = json.load(open(sys.argv[1]))
expected = sys.argv[2]
bodies = state.get("request_bodies", [])
print("request_bodies_count=", len(bodies))
stream_flags = []
for record in bodies:
    body = record.get("body") or {}
    stream_flags.append(body.get("stream") is True)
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
          f"stream={body.get('stream')} model={body.get('model')} "
          f"has_expected_text={expected in joined}")
print("STREAM_REQUEST_TRUE=", 1 if any(stream_flags) else 0)
records = state.get("lifecycle_records", [])
print("lifecycle_records_count=", len(records))
for record in records:
    print(f"lt request_number={record.get('request_number')} "
          f"headers_sent={record.get('headers_sent')} "
          f"first_item_sent={record.get('first_item_sent')} "
          f"response_finished={record.get('response_finished')} "
          f"disconnected={record.get('disconnected')}")
multi = [r for r in records if r.get("first_item_sent") and r.get("response_finished")]
print("LIFECYCLE_COMPLETED=", len(multi))
PY

echo "--- session stdout tail ---"
tail -30 "${STDOUT_FILE}" 2>/dev/null || true

echo "--- session meta ---"
head -c 2000 "${META}"; echo
