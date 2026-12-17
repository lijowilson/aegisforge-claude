#!/usr/bin/env bash
# AegisForge local end-to-end demo.
#
# Runs the REAL control plane, the REAL Python agent runtime, a REAL hardened
# Docker sandbox and a REAL Postgres database, while substituting GitHub and
# the LLM provider with deterministic fakes:
#
#   GitHub     -> in-memory fake serving fixtures/e2e-repo   (AEGIS_GITHUB_MODE=fake)
#   LLM        -> scripted FakeProvider from fixtures/e2e-model-script.json
#   Postgres   -> disposable container (port AEGIS_E2E_PG_PORT, default 55433)
#   Sandbox    -> Docker image aegisforge/sandbox:local built from sandbox/
#
# The demo issue asks for a Multiply function. The pipeline plans, writes code
# and tests through the Go tool broker, runs `go test ./...` inside the offline
# sandbox, passes QA, clears the policy gate, and opens a pull request that is
# explicitly marked as requiring human review and merge.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

PG_PORT="${AEGIS_E2E_PG_PORT:-55433}"
PUB_PORT="${AEGIS_E2E_PUBLIC_PORT:-18080}"
INT_PORT="${AEGIS_E2E_INTERNAL_PORT:-18081}"
AGENT_PORT="${AEGIS_E2E_AGENT_PORT:-18090}"
PG_CONTAINER="aegis-e2e-pg"
LOG_DIR="${AEGIS_E2E_LOG_DIR:-$ROOT/.e2e-logs}"
mkdir -p "$LOG_DIR"

SHARED_SECRET="e2e-internal-secret-$$-shared"
ADMIN_TOKEN="e2e-admin-token"
DATABASE_URL="postgres://aegis:aegis@localhost:${PG_PORT}/aegis?sslmode=disable"
COOKIE_JAR="$LOG_DIR/cookies.txt"
rm -f "$COOKIE_JAR"
# The control plane runs in dev mode, so the admin console uses the documented
# development defaults (admin / dev-admin-password) and derives the settings
# encryption key from AEGIS_INTERNAL_SECRET.

need() { command -v "$1" >/dev/null 2>&1 || { echo "missing required tool: $1" >&2; exit 1; }; }
need docker; need go; need python3; need curl

AGENT_PID=""; CP_PID=""
cleanup() {
  set +e
  [ -n "$CP_PID" ] && kill "$CP_PID" 2>/dev/null
  [ -n "$AGENT_PID" ] && kill "$AGENT_PID" 2>/dev/null
  wait 2>/dev/null
  docker rm -f "$PG_CONTAINER" >/dev/null 2>&1
}
trap cleanup EXIT

echo "==> [1/7] building control plane"
go build -o bin/aegisforge ./cmd/aegisforge

echo "==> [2/7] ensuring agent runtime virtualenv"
if [ ! -x agent-runtime/.venv/bin/aegis-agent ]; then
  python3 -m venv agent-runtime/.venv
  agent-runtime/.venv/bin/pip install -q -e 'agent-runtime[dev]'
fi

echo "==> [3/7] ensuring sandbox image"
if ! docker image inspect aegisforge/sandbox:local >/dev/null 2>&1; then
  docker build -q -t aegisforge/sandbox:local sandbox/
fi

echo "==> [4/7] starting Postgres container ($PG_CONTAINER on :$PG_PORT)"
docker rm -f "$PG_CONTAINER" >/dev/null 2>&1 || true
docker run -d --name "$PG_CONTAINER" \
  -e POSTGRES_USER=aegis -e POSTGRES_PASSWORD=aegis -e POSTGRES_DB=aegis \
  -p "${PG_PORT}:5432" postgres:16-alpine >/dev/null
for _ in $(seq 1 60); do
  if docker exec "$PG_CONTAINER" pg_isready -U aegis -d aegis >/dev/null 2>&1; then break; fi
  sleep 0.5
done
docker exec "$PG_CONTAINER" pg_isready -U aegis -d aegis >/dev/null

echo "==> [5/7] starting Python agent runtime on :$AGENT_PORT"
AEGIS_INVOKE_SECRET="$SHARED_SECRET" \
AEGIS_CONTROL_PLANE_URL="http://127.0.0.1:${INT_PORT}" \
AEGIS_AGENT_HOST="127.0.0.1" \
AEGIS_AGENT_PORT="$AGENT_PORT" \
  agent-runtime/.venv/bin/python -m aegis_agent.main >"$LOG_DIR/agent.log" 2>&1 &
AGENT_PID=$!

echo "==> [6/7] starting Go control plane (public :$PUB_PORT, internal :$INT_PORT)"
AEGIS_ENV=dev \
AEGIS_LISTEN_ADDR="127.0.0.1:${PUB_PORT}" \
AEGIS_INTERNAL_LISTEN_ADDR="127.0.0.1:${INT_PORT}" \
AEGIS_DATABASE_URL="$DATABASE_URL" \
AEGIS_ADMIN_TOKEN="$ADMIN_TOKEN" \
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

health_wait() { # url name
  for _ in $(seq 1 80); do
    if curl -fsS "$1" >/dev/null 2>&1; then return 0; fi
    sleep 0.25
  done
  echo "service '$2' did not become healthy at $1" >&2
  echo "--- $2 log ---" >&2; tail -n 40 "$LOG_DIR/$2.log" >&2 || true
  return 1
}
health_wait "http://127.0.0.1:${AGENT_PORT}/healthz" agent
health_wait "http://127.0.0.1:${PUB_PORT}/readyz" controlplane

echo "==> admin console & auth smoke checks"
PUB="http://127.0.0.1:${PUB_PORT}"
# 1. The embedded React console is served with security headers.
INDEX_HTML="$(curl -fsS "$PUB/")"
echo "$INDEX_HTML" | grep -q '<div id="root">' || { echo "E2E FAILED: admin UI index not served" >&2; exit 1; }
curl -fsSI "$PUB/" | grep -qi '^content-security-policy:.*default-src' || { echo "E2E FAILED: CSP header missing" >&2; exit 1; }
curl -fsSI "$PUB/" | grep -qi '^x-frame-options: DENY' || { echo "E2E FAILED: X-Frame-Options missing" >&2; exit 1; }
curl -fsS "$PUB/runs/deep-link" | grep -q '<div id="root">' || { echo "E2E FAILED: SPA fallback not working" >&2; exit 1; }
# 2. The admin API refuses unauthenticated access and bad credentials.
CODE="$(curl -s -o /dev/null -w '%{http_code}' "$PUB/api/v1/overview")"
[ "$CODE" = "401" ] || { echo "E2E FAILED: unauthenticated overview returned $CODE" >&2; exit 1; }
CODE="$(curl -s -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' -d '{"username":"admin","password":"not-the-password"}' "$PUB/api/v1/auth/login")"
[ "$CODE" = "401" ] || { echo "E2E FAILED: wrong credentials returned $CODE" >&2; exit 1; }
# 3. Sign in with the documented dev default; receive a session cookie + CSRF token.
LOGIN_JSON="$(curl -fsS -c "$COOKIE_JAR" -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"dev-admin-password"}' "$PUB/api/v1/auth/login")"
CSRF="$(python3 -c 'import json,sys;print(json.loads(sys.argv[1])["csrf_token"])' "$LOGIN_JSON")"
grep -q 'aegis_session' "$COOKIE_JAR" || { echo "E2E FAILED: session cookie not set" >&2; exit 1; }
echo "    signed in as admin; HttpOnly session cookie + CSRF token issued"
# 4. Cookie-authenticated admin API works; mutations require the CSRF header.
curl -fsS -b "$COOKIE_JAR" "$PUB/api/v1/overview" | grep -q '"active_runs"' || { echo "E2E FAILED: overview with session failed" >&2; exit 1; }
curl -fsS -b "$COOKIE_JAR" "$PUB/api/v1/repos" | grep -q 'fixture/app' || { echo "E2E FAILED: repos list missing fixture" >&2; exit 1; }
CODE="$(curl -s -o /dev/null -w '%{http_code}' -b "$COOKIE_JAR" -H 'Content-Type: application/json' -d '{"full_name":"acme/no-csrf"}' "$PUB/api/v1/repos")"
[ "$CODE" = "403" ] || { echo "E2E FAILED: mutation without CSRF returned $CODE (want 403)" >&2; exit 1; }
# 5. Repository allowlist CRUD from the console API (with CSRF).
ADD_JSON="$(curl -fsS -b "$COOKIE_JAR" -H "X-Aegis-CSRF: ${CSRF}" -H 'Content-Type: application/json' \
  -d '{"full_name":"acme/console-added","trigger_label":"af-bot","default_branch":"develop"}' "$PUB/api/v1/repos")"
REPO_ID="$(python3 -c 'import json,sys;print(json.loads(sys.argv[1])["repo"]["id"])' "$ADD_JSON")"
curl -fsS -b "$COOKIE_JAR" "$PUB/api/v1/repos" | grep -q 'acme/console-added' || { echo "E2E FAILED: added repo not listed" >&2; exit 1; }
curl -fsS -b "$COOKIE_JAR" -H "X-Aegis-CSRF: ${CSRF}" -X PATCH -H 'Content-Type: application/json' -d '{"enabled":false}' "$PUB/api/v1/repos/${REPO_ID}" | grep -q '"enabled":false' || { echo "E2E FAILED: repo disable failed" >&2; exit 1; }
curl -fsS -b "$COOKIE_JAR" -H "X-Aegis-CSRF: ${CSRF}" -X DELETE "$PUB/api/v1/repos/${REPO_ID}" | grep -q '"deleted":true' || { echo "E2E FAILED: repo delete failed" >&2; exit 1; }
echo "    repository allowlist: add -> disable -> delete verified"
# 6. Model settings: saved to the database and applied to the gateway at runtime.
curl -fsS -b "$COOKIE_JAR" "$PUB/api/v1/settings/model" | grep -q '"provider":"fake"' || { echo "E2E FAILED: initial model settings wrong" >&2; exit 1; }
SAVED_MODEL="$(curl -fsS -b "$COOKIE_JAR" -H "X-Aegis-CSRF: ${CSRF}" -X PUT -H 'Content-Type: application/json' \
  -d '{"provider":"fake","models":{"architect":"demo/architect","developer":"demo/developer","qa":"demo/qa"}}' "$PUB/api/v1/settings/model")"
echo "$SAVED_MODEL" | grep -q '"source":"database"' || { echo "E2E FAILED: model settings not persisted" >&2; exit 1; }
STORED_SETTINGS="$(docker exec "$PG_CONTAINER" psql -U aegis -d aegis -tAc "SELECT value FROM settings WHERE key='model'")"
echo "$STORED_SETTINGS" | grep -q 'demo/developer' || { echo "E2E FAILED: model settings row missing" >&2; exit 1; }
echo "    model settings saved to database and applied to the gateway at runtime"

echo "==> submitting issue #1 on fixture/app (human trigger)"
TITLE="$(python3 -c 'import json;print(json.load(open("fixtures/issue.json"))["title"])')"
BODY="$(python3 -c 'import json;print(json.load(open("fixtures/issue.json"))["body"])')"
SUBMIT="$(AEGIS_CONTROL_PLANE_URL="http://127.0.0.1:${PUB_PORT}" AEGIS_ADMIN_TOKEN="$ADMIN_TOKEN" \
  ./bin/aegisforge submit -repo fixture/app -issue 1 -title "$TITLE" -body "$BODY" -actor demo-human)"
echo "    $SUBMIT"
RUN_ID="$(python3 -c 'import json,sys;print(json.loads(sys.argv[1])["run_id"])' "$SUBMIT")"

echo "    waiting for run $RUN_ID ..."
STATUS="queued"; LAST_STEP=""
for _ in $(seq 1 300); do
  J="$(curl -fsS -H "Authorization: Bearer ${ADMIN_TOKEN}" "http://127.0.0.1:${PUB_PORT}/api/v1/runs/${RUN_ID}")"
  STATUS="$(python3 -c 'import json,sys;print(json.loads(sys.argv[1])["run"]["status"])' "$J")"
  STEP="$(python3 -c 'import json,sys;print(json.loads(sys.argv[1])["run"]["step"])' "$J")"
  if [ "$STEP" != "$LAST_STEP" ] && [ -n "$STEP" ]; then echo "    step: $STEP"; LAST_STEP="$STEP"; fi
  case "$STATUS" in succeeded|failed|cancelled) break ;; esac
  sleep 0.5
done

echo
echo "==> [7/7] result"
AEGIS_CONTROL_PLANE_URL="http://127.0.0.1:${PUB_PORT}" AEGIS_ADMIN_TOKEN="$ADMIN_TOKEN" ./bin/aegisforge status -run "$RUN_ID" || true
echo
echo "--- audit trail ---"
AEGIS_CONTROL_PLANE_URL="http://127.0.0.1:${PUB_PORT}" AEGIS_ADMIN_TOKEN="$ADMIN_TOKEN" ./bin/aegisforge audit -run "$RUN_ID" || true

if [ "$STATUS" != "succeeded" ]; then
  echo
  echo "E2E FAILED: run status is '$STATUS'" >&2
  echo "--- control plane log (tail) ---" >&2; tail -n 60 "$LOG_DIR/controlplane.log" >&2 || true
  echo "--- agent runtime log (tail) ---" >&2; tail -n 60 "$LOG_DIR/agent.log" >&2 || true
  exit 1
fi

PR_JSON="$(curl -fsS -H "Authorization: Bearer ${ADMIN_TOKEN}" "http://127.0.0.1:${PUB_PORT}/api/v1/pull-requests")"
python3 - "$PR_JSON" "$RUN_ID" <<'PY'
import json, sys
prs = json.loads(sys.argv[1])["pull_requests"]
run_id = sys.argv[2]
assert len(prs) == 1, f"expected exactly 1 PR, found {len(prs)}"
pr = prs[0]
print()
print("--- pull request opened for human review ---")
print(f"#{pr['number']} {pr['title']}")
print(f"url:      {pr['url']}")
print(f"branch:   {pr['branch']} -> {pr['base_ref']}")
print(f"head sha: {pr['head_sha']}")
print(f"labels:   {', '.join(pr['labels'])}")
print(f"files:    {', '.join(pr['files'])}")
body = pr["body"]
assert "Human oversight required" in body, "PR body missing human oversight notice"
assert "Closes [#1]" in body, "PR body missing issue link"
assert "needs-human-review" in pr["labels"], "PR missing needs-human-review label"
assert pr["files"] == ["calc/calc.go", "calc/calc_test.go"], f"unexpected files: {pr['files']}"
assert "Policy gate" in body or "policy gate" in body, "PR body missing policy gate section"
print()
print(body)
PY


echo "--- admin console API after the run ---"
DASH_JSON="$(curl -fsS -b "$COOKIE_JAR" "$PUB/api/v1/overview")"
DETAIL_JSON="$(curl -fsS -b "$COOKIE_JAR" "$PUB/api/v1/runs/${RUN_ID}")"
python3 - "$DASH_JSON" "$DETAIL_JSON" "$RUN_ID" <<'PY'
import json, sys
ov = json.loads(sys.argv[1]); detail = json.loads(sys.argv[2]); run_id = sys.argv[3]
counts = {s["status"]: s["count"] for s in ov["counts"]["tasks_by_status"]}
assert counts.get("pr_opened", 0) >= 1, f"overview task counts missing pr_opened: {counts}"
assert len(ov["daily"]) == 14, "daily chart should have 14 points"
assert ov["daily"][-1]["runs_started"] >= 1 and ov["daily"][-1]["spend_usd"] > 0, "today's trend bucket is empty"
roles = {r["role"]: r for r in ov["roles"]}
for role in ("architect", "developer", "qa"):
    assert roles[role]["model_calls"] >= 1, f"role stats missing model calls for {role}: {roles[role]}"
assert any(t["calls"] > 0 for t in ov["tools"]), f"tool stats empty: {ov['tools']}"
act = detail.get("agent_activity", {})
assert act.get("model_calls_by_role"), "run detail missing agent activity"
assert len(act.get("recent_tools", [])) >= 3, f"run detail missing tool calls: {len(act.get('recent_tools', []))}"
kinds = {a["kind"] for a in detail["artifacts"]}
assert {"plan", "developer_result", "qa_report", "policy_report", "pr"} <= kinds, f"artifacts missing: {kinds}"
assert detail["task"]["pr_url"], "run detail missing PR link"
print(f"    overview: tasks={counts} today_spend=${ov['today']['spend_usd']:.4f} active_runs={len(ov['active_runs'])}")
print("    roles: " + ", ".join(f"{role}={roles[role]['model_calls']} calls/{roles[role]['tool_calls']} tools" for role in ('architect','developer','qa')))
print(f"    run {run_id}: {len(act['recent_tools'])} brokered tool calls, {len(kinds)} artifact kinds, PR {detail['task']['pr_url']}")
PY

if docker ps -a --format '{{.Names}}' | grep -q "^aegis-sbx-${RUN_ID}$"; then
  echo "E2E FAILED: sandbox container for the run was not destroyed" >&2
  exit 1
fi
if ! docker images --format '{{.Repository}}:{{.Tag}}' | grep -q '^aegisforge/sandbox:local$'; then
  echo "E2E FAILED: sandbox image missing" >&2
  exit 1
fi

echo
echo "E2E PASSED: run ${RUN_ID} opened PR #1 and left no sandbox behind. A human must review and merge."
