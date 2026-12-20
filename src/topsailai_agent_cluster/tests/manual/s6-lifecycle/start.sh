#!/usr/bin/env bash
# Start the isolated S6 lifecycle manual test: real Server, Endpoint, CLI and
# the real TopsailAI Provider driving the real TopsailAI business CLI against a
# loopback mock LLM scripted by request ordinal, driven through tmux. Every
# artifact stays inside the run directory, listeners bind loopback on dynamic
# ports, and cleanup is by exact PID or exact tmux session name.
#
# Two differences from the S5 harness base:
#   1. the disposable project settings enable the session input pipe
#      (TOPSAILAI_INPUT_PIPE_ENABLED=1, empty TOPSAILAI_INPUT_PIPE_TIMEOUT), so
#      the driver stays alive at ">>> Your Turn" instead of exiting on the
#      closed stdin of a background launch;
#   2. the mock LLM is started in-process with complete_response_replies, so a
#      different reply can be scripted per completion request number.
#
# Usage: tests/manual/s6-lifecycle/start.sh <absolute-run-dir>
# Requires TOPSAILAI_REPO (the TopsailAI source root) and TOPSAILAI_PYTHON
# (a python3 >= 3.9 interpreter); both are refused when unset.
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
RUN_DIR=${1:-"${PROJECT_DIR}/.tmp/s6-lifecycle/run"}
case "${RUN_DIR}" in
  /*) ;;
  *) echo "run dir must be absolute: ${RUN_DIR}" >&2; exit 1 ;;
esac
case "${RUN_DIR}/" in
  "${PROJECT_DIR}/.tmp/"*) ;;
  *) echo "run dir must live under ${PROJECT_DIR}/.tmp/: ${RUN_DIR}" >&2; exit 1 ;;
esac

STARTUP_TIMEOUT_SECONDS=${STARTUP_TIMEOUT_SECONDS:-120}
CLI_TMUX=${S6_CLI_TMUX:-s6-lifecycle-cli}
CAPABILITIES="${PROJECT_DIR}/tests/manual/s6-lifecycle/capabilities.json"
# The TopsailAI source root is required, never defaulted: a personal absolute
# path in a committed script is a site value, and a wrong default would silently
# run the harness against the wrong checkout.
: "${TOPSAILAI_REPO:?set TOPSAILAI_REPO to the TopsailAI source root (the directory containing bin/topsailai)}"
: "${TOPSAILAI_PYTHON:?set TOPSAILAI_PYTHON to a python3 interpreter (>= 3.9) used to launch the loopback mock LLM}"
TOPSAILAI_BIN="${TOPSAILAI_REPO}/bin/topsailai"
REPLIES_FILE=${S6_REPLIES_FILE:-"${PROJECT_DIR}/tests/manual/s6-lifecycle/replies.json"}

if tmux has-session -t "${CLI_TMUX}" 2>/dev/null; then
  echo "tmux session already exists: ${CLI_TMUX}" >&2
  exit 1
fi

rm -rf "${RUN_DIR}"
mkdir -p "${RUN_DIR}/bin" "${RUN_DIR}/runtime" "${RUN_DIR}/provider-home/workspace/task" \
  "${RUN_DIR}/project-root/proj-a" "${RUN_DIR}/evidence" "${RUN_DIR}/out" "${RUN_DIR}/logs" \
  "${RUN_DIR}/home"

echo "== build =="
( cd "${PROJECT_DIR}" && go build -o "${RUN_DIR}/bin/agent-cluster-server" ./src/main/agent-cluster-server )
( cd "${PROJECT_DIR}" && go build -o "${RUN_DIR}/bin/agent-cluster-endpoint" ./src/main/agent-cluster-endpoint )
( cd "${PROJECT_DIR}" && go build -o "${RUN_DIR}/bin/agent-cluster-cli" ./src/main/agent-cluster-cli )
( cd "${PROJECT_DIR}/providers/topsailai" && go build -o "${RUN_DIR}/bin/agent-cluster-provider-topsailai" ./src )
echo "BUILD_OK"

echo "== mock llm =="
PORT_FILE="${RUN_DIR}/runtime/mock-llm.port"
"${TOPSAILAI_PYTHON}" "${PROJECT_DIR}/tests/manual/s6-lifecycle/mock_llm.py" \
  --repo "${TOPSAILAI_REPO}" \
  --port-file "${PORT_FILE}" \
  --log "${RUN_DIR}/logs/mock-llm.log" \
  --replies-file "${REPLIES_FILE}" \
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
cat > "${RUN_DIR}/project-root/proj-a/.topsailai/settings.yaml" <<EOF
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
    LLM_RESPONSE_STREAM: "0"
    # The auto session-name call always streams (workspace/llm_shell.py:119)
    # regardless of LLM_RESPONSE_STREAM, and the mock LLM CLI has no stream
    # configuration, so disable the naming call the same way the TopsailAI BDD
    # harnesses do (tests/bdd/tool_prompt_message_role_harness.py:123).
    TOPSAILAI_AUTO_SESSION_NAME_ENABLED: "0"
    # S6: keep the driver alive on its session input pipe. A background launch
    # spawns the launcher with stdin=/dev/null, so without the pipe the driver
    # exits at ">>> Your Turn" with exit_reason "input channel closed".
    TOPSAILAI_INPUT_PIPE_ENABLED: "1"
    TOPSAILAI_INPUT_PIPE_TIMEOUT: ""
EOF
echo "SETTINGS_OK"

echo "== services =="
"${TOPSAILAI_PYTHON}" "${PROJECT_DIR}/tests/manual/live-tmux/start_services.py" \
  --runtime "${RUN_DIR}/runtime" \
  --bin-dir "${RUN_DIR}/bin" \
  --provider-home "${RUN_DIR}/provider-home" \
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
echo "READY OK: ${CLI_TMUX}"
