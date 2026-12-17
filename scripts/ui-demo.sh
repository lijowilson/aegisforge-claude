#!/usr/bin/env bash
# Starts a self-contained AegisForge stack for exploring the Admin console:
# disposable Postgres, Python agent runtime, Go control plane in fake
# GitHub/model mode, one real end-to-end run, plus seeded demo history and an
# in-progress run so the dashboard charts and pipeline diagram have something
# to show. Runs in the foreground; Ctrl-C tears everything down.
#
# Uses the documented dev-mode defaults for admin sign-in
# (admin / dev-admin-password). Never use those outside local development.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

PG_CONTAINER="${AEGIS_UI_PG_CONTAINER:-aegis-ui-pg}"
PG_PORT="${AEGIS_UI_PG_PORT:-55434}"
PUB_PORT="${AEGIS_UI_PORT:-18088}"
INT_PORT="${AEGIS_UI_INTERNAL_PORT:-18089}"
AGENT_PORT="${AEGIS_UI_AGENT_PORT:-18091}"
LOG_DIR="${AEGIS_UI_LOG_DIR:-/tmp/aegis-ui-demo}"

mkdir -p "$LOG_DIR" bin
SHARED_SECRET="ui-demo-internal-$$"

echo "==> building control plane + ensuring runtime/sandbox image"
go build -o bin/aegisforge ./cmd/aegisforge
if [ ! -x agent-runtime/.venv/bin/aegis-agent ]; then
  python3 -m venv agent-runtime/.venv
  agent-runtime/.venv/bin/pip install -q -e 'agent-runtime[dev]'
fi
if ! docker image inspect aegisforge/sandbox:local >/dev/null 2>&1; then
  docker build -q -t aegisforge/sandbox:local sandbox/
fi

echo "==> starting Postgres container on :$PG_PORT"
docker rm -f "$PG_CONTAINER" >/dev/null 2>&1 || true
docker run -d --name "$PG_CONTAINER" \
  -e POSTGRES_USER=aegis -e POSTGRES_PASSWORD=aegis -e POSTGRES_DB=aegis \
  -p "${PG_PORT}:5432" postgres:16-alpine >/dev/null
for _ in $(seq 1 60); do
  if docker exec "$PG_CONTAINER" pg_isready -U aegis -d aegis >/dev/null 2>&1; then break; fi
  sleep 0.5
done
docker exec "$PG_CONTAINER" pg_isready -U aegis -d aegis >/dev/null

echo "==> starting Python agent runtime on :$AGENT_PORT"
AEGIS_INVOKE_SECRET="$SHARED_SECRET" \
AEGIS_CONTROL_PLANE_URL="http://127.0.0.1:${INT_PORT}" \
AEGIS_AGENT_HOST="127.0.0.1" \
AEGIS_AGENT_PORT="$AGENT_PORT" \
  agent-runtime/.venv/bin/python -m aegis_agent.main >"$LOG_DIR/agent.log" 2>&1 &
AGENT_PID=$!

echo "==> starting Go control plane on :$PUB_PORT"
AEGIS_ENV=dev \
AEGIS_LISTEN_ADDR="127.0.0.1:${PUB_PORT}" \
AEGIS_INTERNAL_LISTEN_ADDR="127.0.0.1:${INT_PORT}" \
AEGIS_DATABASE_URL="postgres://aegis:aegis@localhost:${PG_PORT}/aegis?sslmode=disable" \
AEGIS_ADMIN_TOKEN="ui-demo-token" \
AEGIS_INTERNAL_SECRET="$SHARED_SECRET" \
AEGIS_AGENT_RUNTIME_URL="http://127.0.0.1:${AGENT_PORT}" \
AEGIS_GITHUB_MODE=fake \
AEGIS_FAKE_REPOS="fixture/app=${ROOT}/fixtures/e2e-repo:main" \
AEGIS_FAKE_DEFAULT_PERMISSION=write \
AEGIS_MODEL_PROVIDER=fake \
AEGIS_FAKE_MODEL_SCRIPT="${ROOT}/fixtures/e2e-model-script.json" \
AEGIS_SANDBOX_IMAGE=aegisforge/sandbox:local \
AEGIS_RUN_BUDGET_USD=1.0 \
AEGIS_MAX_MODEL_CALLS_PER_RUN=40 \
  ./bin/aegisforge serve >"$LOG_DIR/controlplane.log" 2>&1 &
CP_PID=$!

cleanup() {
  set +e
  kill "$CP_PID" "$AGENT_PID" 2>/dev/null
  wait 2>/dev/null
  docker rm -f "$PG_CONTAINER" >/dev/null 2>&1
}
trap cleanup EXIT INT TERM

wait_health() {
  for _ in $(seq 1 80); do
    if curl -fsS "$1" >/dev/null 2>&1; then return 0; fi
    sleep 0.25
  done
  echo "service failed to start: $1" >&2
  tail -n 30 "$LOG_DIR/controlplane.log" "$LOG_DIR/agent.log" >&2 || true
  exit 1
}
wait_health "http://127.0.0.1:${AGENT_PORT}/healthz"
wait_health "http://127.0.0.1:${PUB_PORT}/readyz"

echo "==> running one real end-to-end pipeline (placeholder issue already in fixtures)"
TITLE="$(python3 -c 'import json;print(json.load(open("fixtures/issue.json"))["title"])')"
BODY="$(python3 -c 'import json;print(json.load(open("fixtures/issue.json"))["body"])')"
SUBMIT="$(AEGIS_CONTROL_PLANE_URL="http://127.0.0.1:${PUB_PORT}" AEGIS_ADMIN_TOKEN="ui-demo-token" \
  ./bin/aegisforge submit -repo fixture/app -issue 1 -title "$TITLE" -body "$BODY" -actor demo-human)"
RUN_ID="$(python3 -c 'import json,sys;print(json.loads(sys.argv[1])["run_id"])' "$SUBMIT")"
for _ in $(seq 1 200); do
  J="$(curl -fsS -H "Authorization: Bearer ui-demo-token" "http://127.0.0.1:${PUB_PORT}/api/v1/runs/${RUN_ID}")"
  ST="$(python3 -c 'import json,sys;print(json.loads(sys.argv[1])["run"]["status"])' "$J")"
  case "$ST" in succeeded|failed|cancelled) break ;; esac
  sleep 0.5
done
echo "    pipeline finished with status: $ST (run $RUN_ID)"

echo "==> seeding demo history and an in-progress run"
python3 scripts/seed_ui_demo.py | docker exec -i "$PG_CONTAINER" psql -q -v ON_ERROR_STOP=1 -U aegis -d aegis >/dev/null

echo
echo "AegisForge admin console: http://127.0.0.1:${PUB_PORT}/"
echo "Dev sign-in (documented defaults): admin / dev-admin-password"
echo "Logs: $LOG_DIR/controlplane.log, $LOG_DIR/agent.log — Ctrl-C to stop."
echo

wait "$CP_PID"
