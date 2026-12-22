#!/usr/bin/env bash
# Start the isolated S7 streaming manual test for one scenario: real Server,
# Endpoint, CLI and the real TopsailAI Provider driving the real TopsailAI
# business CLI against a loopback mock LLM configured from a scenario file.
#
# Three differences from the S6 harness base:
#   1. the mock LLM reads its MockServerConfig fields from
#      scenarios/<name>/mock.json, so streamed chunks, streamed tool-call deltas,
#      scripted SSE/HTTP errors and delays are scripted per request ordinal;
#   2. the disposable project settings carry the streaming baseline
#      (LLM_RESPONSE_STREAM=1) plus scenarios/<name>/settings.env;
#   3. the scenario name is a required argument.
#
# Usage: tests/manual/s7-streaming/start.sh <absolute-run-dir> <scenario>
# Requires TOPSAILAI_REPO (the TopsailAI source root) and TOPSAILAI_PYTHON
# (a python3 >= 3.9 interpreter); both are refused when unset.
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
RUN_DIR=${1:-"${PROJECT_DIR}/.tmp/s7-streaming/run"}
SCENARIO=${2:-}
case "${RUN_DIR}" in
  /*) ;;
  *) echo "run dir must be absolute: ${RUN_DIR}" >&2; exit 1 ;;
esac
case "${RUN_DIR}/" in
  "${PROJECT_DIR}/.tmp/"*) ;;
  *) echo "run dir must live under ${PROJECT_DIR}/.tmp/: ${RUN_DIR}" >&2; exit 1 ;;
esac
if [ -z "${SCENARIO}" ]; then
  echo "usage: start.sh <absolute-run-dir> <scenario>" >&2
  exit 1
fi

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

STARTUP_TIMEOUT_SECONDS=${STARTUP_TIMEOUT_SECONDS:-120}
CLI_TMUX=${S7_CLI_TMUX:-s7-streaming-cli}
CAPABILITIES="${PROJECT_DIR}/tests/manual/s7-streaming/capabilities.json"
: "${TOPSAILAI_REPO:?set TOPSAILAI_REPO to the TopsailAI source root (the directory containing bin/topsailai)}"
: "${TOPSAILAI_PYTHON:?set TOPSAILAI_PYTHON to a python3 interpreter (>= 3.9) used to launch the loopback mock LLM}"
TOPSAILAI_BIN="${TOPSAILAI_REPO}/bin/topsailai"

if [ -f "${RUN_DIR}/start-services.pid" ] && kill -0 "$(cat "${RUN_DIR}/start-services.pid")" 2>/dev/null; then
  echo "a previous run is still supervised: ${RUN_DIR}" >&2
  exit 1
fi

rm -rf "${RUN_DIR}"
mkdir -p "${RUN_DIR}/bin" "${RUN_DIR}/runtime" "${RUN_DIR}/provider-home/workspace/task" \
  "${RUN_DIR}/project-root/proj-a" "${RUN_DIR}/evidence" "${RUN_DIR}/out" "${RUN_DIR}/logs" \
  "${RUN_DIR}/home"
printf '%s\n' "${SCENARIO}" > "${RUN_DIR}/scenario"

# The session control channel binds a Unix domain socket at
# ${TOPSAILAI_HOME}/workspace/task/{session}.{pid}.session.sock, and AF_UNIX
# paths are limited to about 107 bytes. RUN_DIR sits deep under the project's
# .tmp, so TOPSAILAI_HOME is presented through a short symlink in /tmp: the
# real files stay inside RUN_DIR for the evidence, while the socket path stays
# short enough to bind. A real directory at the link path is refused, never
# removed.
SHORT_HOME="/tmp/s7-ph-$(printf '%s' "${RUN_DIR}" | sha1sum | cut -c1-8)"
if [ "${#SHORT_HOME}" -gt 50 ]; then
  echo "short provider-home path is too long for an AF_UNIX control socket: ${SHORT_HOME}" >&2
  exit 1
fi
if [ -L "${SHORT_HOME}" ]; then
  rm -f "${SHORT_HOME}"
  echo "removed stale symlink ${SHORT_HOME}"
elif [ -e "${SHORT_HOME}" ]; then
  echo "short provider-home path exists and is not a symlink: ${SHORT_HOME}" >&2
  exit 1
fi
ln -s "${RUN_DIR}/provider-home" "${SHORT_HOME}"
echo "PROVIDER_HOME ${SHORT_HOME} -> ${RUN_DIR}/provider-home"

echo "== build =="
( cd "${PROJECT_DIR}" && go build -o "${RUN_DIR}/bin/agent-cluster-server" ./src/main/agent-cluster-server )
( cd "${PROJECT_DIR}" && go build -o "${RUN_DIR}/bin/agent-cluster-endpoint" ./src/main/agent-cluster-endpoint )
( cd "${PROJECT_DIR}" && go build -o "${RUN_DIR}/bin/agent-cluster-cli" ./src/main/agent-cluster-cli )
( cd "${PROJECT_DIR}/providers/topsailai" && go build -o "${RUN_DIR}/bin/agent-cluster-provider-topsailai" ./src )
echo "BUILD_OK"

echo "== mock llm =="
PORT_FILE="${RUN_DIR}/runtime/mock-llm.port"
"${TOPSAILAI_PYTHON}" "${PROJECT_DIR}/tests/manual/s7-streaming/mock_llm.py" \
  --repo "${TOPSAILAI_REPO}" \
  --port-file "${PORT_FILE}" \
  --log "${RUN_DIR}/logs/mock-llm.log" \
  --config-file "${SCENARIO_DIR}/mock.json" \
  > "${RUN_DIR}/start-mock.log" 2>&1 &
MOCK_PID=$!
printf '%s\n' "${MOCK_PID}" > "${RUN_DIR}/mock-llm.pid"
deadline=$(( $(date +%s) + STARTUP_TIMEOUT_SECONDS ))
while [ ! -f "${PORT_FILE}" ]; do
  if ! kill -0 "${MOCK_PID}" 2>/dev/null; then
    cat "${RUN_DIR}/start-mock.log" >&2 || true
    echo "mock LLM exited before reporting a port" >&2
    exit 1
  fi
  if [ "$(date +%s)" -ge "${deadline}" ]; then
    echo "mock LLM port not reported within ${STARTUP_TIMEOUT_SECONDS}s" >&2
    exit 1
  fi
  sleep 0.2
done
LLM_PORT=$(cat "${PORT_FILE}")
echo "MOCK_LLM_READY port=${LLM_PORT} pid=${MOCK_PID}"

echo "== project settings =="
mkdir -p "${RUN_DIR}/project-root/proj-a/.topsailai"
SETTINGS_FILE="${RUN_DIR}/project-root/proj-a/.topsailai/settings.yaml"
{
  cat <<EOF
# The launcher requires ai_agent_driver; without it it exits 1 with
# "ai_agent_driver is not defined in settings.yaml" and the CLI reports
# spawn_failed. workspace "." is the project folder (the business CLI chdirs
# into it before launching). context.default suppresses the non-interactive
# fallback warning, and context._ stays empty for a deterministic baseline.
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
    # S7 baseline: ask for a streamed completion. The mock refuses stream=true
    # with HTTP 400 unless the scenario configures streamed chunks, so a
    # scenario that forgets this shows the refusal instead of a silent pass.
    LLM_RESPONSE_STREAM: "1"
    # The auto session-name call always streams (workspace/llm_shell.py:119)
    # regardless of LLM_RESPONSE_STREAM; keep it off so the request ordinals in
    # every scenario belong only to the agent's own completions.
    TOPSAILAI_AUTO_SESSION_NAME_ENABLED: "0"
    # Keep the driver alive on its session input pipe: a background launch
    # spawns the launcher with stdin=/dev/null, so without the pipe the driver
    # exits at ">>> Your Turn" with exit_reason "input channel closed".
    TOPSAILAI_INPUT_PIPE_ENABLED: "1"
    TOPSAILAI_INPUT_PIPE_TIMEOUT: ""
    # Keep the event channel and tool statistics quiet: the evidence is the
    # session stdout, the session meta, the Provider receipt and /debug/state.
    TOPSAILAI_LLM_RESPONSE_EVENTS_ENABLED: "0"
    TOPSAILAI_PRINT_TOOL_STAT: "0"
    TOPSAILAI_ENABLE_PARALLEL_TOOL_CALLS: "0"
EOF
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
} > "${SETTINGS_FILE}"
echo "SETTINGS_OK ${SETTINGS_FILE}"

echo "== services =="
"${TOPSAILAI_PYTHON}" "${PROJECT_DIR}/tests/manual/live-tmux/start_services.py" \
  --runtime "${RUN_DIR}/runtime" \
  --bin-dir "${RUN_DIR}/bin" \
  --provider-home "${SHORT_HOME}" \
  --project "${RUN_DIR}/project-root/proj-a" \
  --provider "${RUN_DIR}/bin/agent-cluster-provider-topsailai" \
  --home "${RUN_DIR}/home" \
  --endpoint-env "AGENT_CLUSTER_TOPSAILAI_EXECUTABLE=${TOPSAILAI_BIN}" \
  --capabilities "${CAPABILITIES}" \
  --endpoint-auth-mode bearer \
  --project-root "${RUN_DIR}/project-root" \
  --startup-timeout-seconds "${STARTUP_TIMEOUT_SECONDS}" \
  --timeout-seconds 0 \
  > "${RUN_DIR}/start.log" 2>&1 &
START_PID=$!
echo "start_services pid ${START_PID}"
printf '%s\n' "${START_PID}" > "${RUN_DIR}/start-services.pid"

cleanup_on_fail() {
  if kill -0 "${START_PID}" 2>/dev/null; then
    kill -TERM "${START_PID}" 2>/dev/null || true
    for _ in $(seq 1 20); do kill -0 "${START_PID}" 2>/dev/null || break; sleep 0.5; done
    kill -0 "${START_PID}" 2>/dev/null && kill -KILL "${START_PID}" 2>/dev/null || true
  fi
  echo "--- start.log ---" >&2
  cat "${RUN_DIR}/start.log" >&2 || true
}

deadline=$(( $(date +%s) + STARTUP_TIMEOUT_SECONDS ))
while ! grep -q '^READY ' "${RUN_DIR}/start.log" 2>/dev/null; do
  if ! kill -0 "${START_PID}" 2>/dev/null; then
    cleanup_on_fail
    echo "start_services exited before reporting readiness" >&2
    exit 1
  fi
  if [ "$(date +%s)" -ge "${deadline}" ]; then
    cleanup_on_fail
    echo "no READY line within ${STARTUP_TIMEOUT_SECONDS}s" >&2
    exit 1
  fi
  sleep 0.2
done
grep '^READY ' "${RUN_DIR}/start.log"
echo "READY OK: ${RUN_DIR} scenario=${SCENARIO} llm_port=${LLM_PORT}"

# The CLI loads .env.local beside its executable. Inherited AGENT_CLUSTER_* take
# precedence over it, so the runner clears them exactly as start_services prints.
RUNNER="${RUN_DIR}/cli-runner.sh"
EXIT_MARKER="${RUN_DIR}/cli-exit"
rm -f "${EXIT_MARKER}"
cat > "${RUNNER}" <<'RUNNER'
#!/usr/bin/env bash
set -u
cli_path=$1
exit_marker=$2
env -u AGENT_CLUSTER_CLI_SERVER_URL -u AGENT_CLUSTER_CLI_SERVER_TOKEN \
    -u AGENT_CLUSTER_CLI_SERVER_PROFILES -u AGENT_CLUSTER_CLI_SERVER_PROFILE_TOKENS \
    -u AGENT_CLUSTER_CLI_SERVER_PROFILE -u AGENT_CLUSTER_CLI_AUTH_MODE \
    "${cli_path}" interactive
status=$?
printf '%s\n' "${status}" > "${exit_marker}"
sleep 2
exit "${status}"
RUNNER
chmod 700 "${RUNNER}"

tmux new-session -d -s "${CLI_TMUX}" -c "${RUN_DIR}" "${RUNNER}" "${RUN_DIR}/bin/agent-cluster-cli" "${EXIT_MARKER}"
tmux resize-window -t "${CLI_TMUX}" -x 240 -y 40
echo "cli tmux ${CLI_TMUX} pane_pid $(tmux display-message -p -t "${CLI_TMUX}" '#{pane_pid}')"

CAPTURE="${RUN_DIR}/out/start-pane.txt"
deadline=$(( $(date +%s) + STARTUP_TIMEOUT_SECONDS ))
while :; do
  tmux capture-pane -p -t "${CLI_TMUX}" > "${CAPTURE}" 2>/dev/null || true
  if grep -Fq 'workspace>' "${CAPTURE}"; then break; fi
  if [ -f "${EXIT_MARKER}" ]; then
    cat "${CAPTURE}" >&2
    echo "CLI exited before ready (code $(cat "${EXIT_MARKER}"))" >&2
    exit 1
  fi
  if [ "$(date +%s)" -ge "${deadline}" ]; then
    cat "${CAPTURE}" >&2
    echo "prompt not ready within ${STARTUP_TIMEOUT_SECONDS}s" >&2
    exit 1
  fi
  sleep 0.2
done
echo "CLI_READY OK: ${CLI_TMUX}"
