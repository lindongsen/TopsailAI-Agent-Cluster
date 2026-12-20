#!/usr/bin/env bash
# Start the isolated S4 mutation manual test: real Server, Endpoint, CLI and
# Mock Provider, driven through tmux. Every artifact stays inside the run
# directory, listeners bind loopback on dynamic ports, and cleanup is by exact
# PID or exact tmux session name.
#
# Usage: tests/manual/s4-mutation/start.sh <absolute-run-dir>
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
RUN_DIR=${1:-"${PROJECT_DIR}/.tmp/s4-mutation/run"}
case "${RUN_DIR}" in
  /*) ;;
  *) echo "run dir must be absolute: ${RUN_DIR}" >&2; exit 1 ;;
esac
case "${RUN_DIR}/" in
  "${PROJECT_DIR}/.tmp/"*) ;;
  *) echo "run dir must live under ${PROJECT_DIR}/.tmp/: ${RUN_DIR}" >&2; exit 1 ;;
esac

STARTUP_TIMEOUT_SECONDS=${STARTUP_TIMEOUT_SECONDS:-90}
SERVICES_TMUX=${S4_SERVICES_TMUX:-s4-mutation-services}
CLI_TMUX=${S4_CLI_TMUX:-s4-mutation-cli}
CAPABILITIES="${PROJECT_DIR}/tests/manual/s4-mutation/mock-capabilities.json"

for name in "${SERVICES_TMUX}" "${CLI_TMUX}"; do
  if tmux has-session -t "${name}" 2>/dev/null; then
    echo "tmux session already exists: ${name}" >&2
    exit 1
  fi
done

rm -rf "${RUN_DIR}"
mkdir -p "${RUN_DIR}/bin" "${RUN_DIR}/runtime" "${RUN_DIR}/provider-home" \
  "${RUN_DIR}/project" "${RUN_DIR}/project-root/proj-a" "${RUN_DIR}/command-dir" \
  "${RUN_DIR}/evidence" "${RUN_DIR}/out" "${RUN_DIR}/logs"

printf 'pwd\necho\n' > "${RUN_DIR}/allowlist.conf"

echo "== build =="
( cd "${PROJECT_DIR}" && go build -o "${RUN_DIR}/bin/agent-cluster-server" ./src/main/agent-cluster-server )
( cd "${PROJECT_DIR}" && go build -o "${RUN_DIR}/bin/agent-cluster-endpoint" ./src/main/agent-cluster-endpoint )
( cd "${PROJECT_DIR}" && go build -o "${RUN_DIR}/bin/agent-cluster-cli" ./src/main/agent-cluster-cli )
( cd "${PROJECT_DIR}/providers/mock" && go build -o "${RUN_DIR}/bin/agent-cluster-provider-mock" ./src )
echo "BUILD_OK"

START_LOG="${RUN_DIR}/start.log"
python3 "${PROJECT_DIR}/tests/manual/live-tmux/start_services.py" \
  --runtime "${RUN_DIR}/runtime" \
  --bin-dir "${RUN_DIR}/bin" \
  --provider-home "${RUN_DIR}/provider-home" \
  --project "${RUN_DIR}/project" \
  --provider "${RUN_DIR}/bin/agent-cluster-provider-mock" \
  --provider-arg=--mode --provider-arg=mixed \
  --provider-arg=--session-dir --provider-arg="${RUN_DIR}/project" \
  --provider-arg=--record-file --provider-arg="${RUN_DIR}/evidence/provider-records.jsonl" \
  --provider-arg=--mutation-file --provider-arg="${RUN_DIR}/evidence/mutations.jsonl" \
  --provider-arg=--discovery-count-file --provider-arg="${RUN_DIR}/evidence/discovery-count.txt" \
  --provider-arg=--project-path --provider-arg="${RUN_DIR}/project-root/proj-a" \
  --capabilities "${CAPABILITIES}" \
  --endpoint-auth-mode bearer \
  --allowlist "${RUN_DIR}/allowlist.conf" \
  --command-dir "${RUN_DIR}/command-dir" \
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
  cat "${START_LOG}" >&2 || true
}

deadline=$(( $(date +%s) + STARTUP_TIMEOUT_SECONDS ))
while ! grep -q '^READY ' "${START_LOG}" 2>/dev/null; do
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
grep '^READY ' "${START_LOG}"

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
