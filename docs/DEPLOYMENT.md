# Deploying and Operating AegisForge

## 1. Prerequisites

- A host (Linux recommended) with Docker Engine; for gVisor, the `runsc` runtime registered with Docker.
- PostgreSQL 16 (the Compose file provides one; any managed Postgres works).
- Go ≥ 1.25 and Python ≥ 3.11 only if building from source.
- A GitHub App (recommended) or a fine-grained PAT on the allowlisted repositories.
- An OpenRouter API key (or any OpenAI-compatible endpoint key).

## 2. GitHub setup

### 2.1 Create a GitHub App (recommended)

1. GitHub → Settings → Developer settings → GitHub Apps → **New GitHub App**.
2. Webhook URL: `https://<your-aegisforge-host>/webhooks/github`; Webhook secret: a long random string (`AEGIS_WEBHOOK_SECRET`).
3. Subscribe to events: **Issues** only.
4. Repository permissions:
   - **Issues**: Read and write (read issues, post comments, add labels)
   - **Contents**: Read and write (read manifest/tarball, create blobs/trees/commits/refs)
   - **Pull requests**: Read and write (open PRs, list open PRs for idempotency)
   - **Metadata**: Read (mandatory)
   - Do **not** grant Administration, Workflows, Actions, Deployments, Environments, organization, or content-approval permissions. The App cannot merge without Pull requests merge rights on a protected branch anyway — and AegisForge never calls merge.
5. Generate a private key (`.pem`). Install the App on **only** the repositories you will allowlist.
6. Set:
   ```
   AEGIS_GITHUB_MODE=real
   AEGIS_WEBHOOK_SECRET=...
   AEGIS_GITHUB_APP_ID=<app id>
   AEGIS_GITHUB_APP_INSTALLATION_ID=<installation id>
   AEGIS_GITHUB_APP_PRIVATE_KEY_PATH=/run/secrets/github-app.pem
   ```
   The control plane mints short-lived installation tokens (cached until 5 minutes before expiry). Alternatively set `AEGIS_GITHUB_TOKEN` to use a PAT.

### 2.2 Allowlist repositories

```
AEGIS_ALLOWED_REPOS=acme/service-a,acme/service-b
```

Repositories not present in the `repos` table are ignored even if a valid webhook arrives. `AEGIS_TRIGGER_LABEL` (default `aegisforge`) and `AEGIS_MIN_TRIGGER_PERMISSION` (default `write`: accepts `write`, `maintain`, `admin`) control triggering.

### 2.3 Onboard a repository

1. Commit `aegisforge.yaml` to the default branch (start from `aegisforge.example.yaml`). Tune `commands.allow`, `test_commands`, `protected_paths`, `allowed_paths`, and `limits`. Fail closed: list only the commands your build genuinely needs.
2. Ensure dependencies needed by tests are vendored (e.g. `go mod vendor`, committed `node_modules` not recommended, a virtualenv committed, or pre-baked into a custom sandbox image) — the sandbox has **no network**.
3. Protect the default branch:
   - Require a pull request before merging, with at least one human approval.
   - Require status checks (your protected CI) and require branches to be up to date.
   - Dismiss stale approvals on new commits.
   - Restrict who can dismiss reviews and push.
   - Do not give the AegisForge App admin/bypass rights; do not enable auto-merge for it.
4. (Recommended) protect `aegisforge.yaml` and `.github/**` with CODEOWNERS; the platform protects them regardless.
5. Create a test issue with the `aegisforge` label as a collaborator with write permission. Watch `aegisforge status -run <run-id>` and the audit trail.

> **Protected CI running on the exact commit.** The PR's head commit is the single AegisForge commit (parent = pinned base SHA). Configure branch protection to require your CI checks; GitHub will run the repository's own workflows on the PR head commit. If your CI triggers on `pull_request`, verify it runs on the PR's head SHA and not on a merge ref if you need exact-commit guarantees (`actions/checkout` defaults to the merge commit for `pull_request`; use `ref: ${{ github.event.pull_request.head.sha }}` or `pull_request_target`-free `push` workflows if you require the exact head).

## 3. Deployment

### 3.1 Docker Compose (single host)

```bash
cp .env.example .env            # fill in
docker build -t aegisforge/sandbox:local sandbox/
docker compose up --build -d
docker compose logs -f controlplane
```

Services: `postgres`, `controlplane` (mounts `/var/run/docker.sock` to launch sandboxes; env from `.env`), `agent-runtime` (no secrets except `AEGIS_INTERNAL_SECRET`; read-only, cap-drop ALL). Only `:8080` is published. Put TLS in front with a reverse proxy; expose only `/webhooks/github` (and optionally the admin API) to the internet.

### 3.2 Running without Compose

```bash
# 1. Postgres
docker run -d --name aegis-pg -e POSTGRES_USER=aegis -e POSTGRES_PASSWORD=aegis -e POSTGRES_DB=aegis -p 5432:5432 postgres:16-alpine

# 2. Agent runtime (separate user/container; note it has NO model/GitHub/DB credentials)
AEGIS_INVOKE_SECRET=<shared> AEGIS_CONTROL_PLANE_URL=http://127.0.0.1:8081 \
  agent-runtime/.venv/bin/python -m aegis_agent.main

# 3. Control plane (loads .env; runs migrations + River + both HTTP listeners)
set -a; . ./.env; set +a
./bin/aegisforge serve
```

The control plane needs the `docker` CLI on PATH and access to the Docker daemon socket.

## 4. gVisor

```bash
# On the Docker host (Linux):
curl -fsSL https://storage.googleapis.com/gvisor/releases/release/latest/$(uname -m)/runsc -o /usr/local/bin/runsc
chmod +x /usr/local/bin/runsc
runsc install            # adds the runtime to /etc/docker/daemon.json
systemctl restart docker
docker run --rm --runtime=runsc alpine uname -a
```

Then set `AEGIS_SANDBOX_RUNTIME=runsc` and restart the control plane. Every sandbox container is created with `--runtime=runsc`; no other change is required. Verify with `docker inspect` on a live `aegis-sbx-*` container (`HostConfig.Runtime`). gVisor runs on Linux hosts only; on macOS/Windows Docker Desktop it is unavailable, so keep `AEGIS_SANDBOX_RUNTIME` empty there.

## 5. Configuration reference

All variables are read by the **control plane** unless marked *agent runtime*.

| Variable | Default | Notes |
|---|---|---|
| `AEGIS_ENV` | `dev` | Non-`dev` enforces strong admin token, ≥16-char internal secret, webhook secret (real mode), model key (non-fake) |
| `AEGIS_LISTEN_ADDR` | `:8080` | Public API/webhooks |
| `AEGIS_INTERNAL_LISTEN_ADDR` | `:8081` | Internal API for the Python runtime; keep private |
| `AEGIS_DATABASE_URL` | local dev DSN | pgx connection string |
| `AEGIS_ADMIN_TOKEN` | `dev-admin-token` | Bearer token for `/api/v1/*` (CLI / automation) |
| `AEGIS_ADMIN_USER` | `admin` | Admin console sign-in username |
| `AEGIS_ADMIN_PASSWORD` | `dev-admin-password` | Admin console password (hashed with bcrypt at startup). Non-dev requires ≥ 12 chars and not the dev default |
| `AEGIS_ADMIN_PASSWORD_HASH` | empty | Optional bcrypt hash (cost ≥ 10 recommended) used instead of `AEGIS_ADMIN_PASSWORD`; validated at startup |
| `AEGIS_ENCRYPTION_KEY` | empty | Base64-encoded 32-byte AES-256-GCM key encrypting the UI-saved LLM token (`openssl rand -base64 32`). **Required outside dev**; in dev derived from `AEGIS_INTERNAL_SECRET` |
| `AEGIS_SESSION_TTL` | `12h` | Admin session absolute lifetime |
| `AEGIS_SESSION_IDLE_TIMEOUT` | `30m` | Admin session idle timeout |
| `AEGIS_COOKIE_SECURE` | `auto` | `auto` (Secure on TLS or `X-Forwarded-Proto: https`), `true`, or `false` |
| `AEGIS_LOGIN_MAX_ATTEMPTS` | `5` | Failures per `(IP, username)` before lockout |
| `AEGIS_LOGIN_WINDOW` | `15m` | Lockout / counting window for failed logins |
| `AEGIS_INTERNAL_SECRET` | `dev-internal-secret-change-me` | Shared secret for Go→Python and HMAC key for capability tokens |
| `AEGIS_AGENT_RUNTIME_URL` | `http://127.0.0.1:8090` | Python runtime base URL |
| `AEGIS_ALLOWED_REPOS` | empty | Comma-separated `owner/name` allowlist |
| `AEGIS_TRIGGER_LABEL` | `aegisforge` | Label that triggers work |
| `AEGIS_MIN_TRIGGER_PERMISSION` | `write` | `read`/`triage`/`write`/`maintain`/`admin` |
| `AEGIS_GITHUB_MODE` | `real` | `real` or `fake` (demo/tests) |
| `AEGIS_GITHUB_TOKEN` / `GITHUB_TOKEN` | empty | PAT fallback |
| `AEGIS_GITHUB_APP_ID`, `AEGIS_GITHUB_APP_INSTALLATION_ID`, `AEGIS_GITHUB_APP_PRIVATE_KEY_PATH` | empty | GitHub App token source (preferred) |
| `AEGIS_GITHUB_API_BASE_URL` | `https://api.github.com` | For GitHub Enterprise |
| `AEGIS_WEBHOOK_SECRET` | empty | Required in real mode |
| `AEGIS_FAKE_REPOS`, `AEGIS_FAKE_DEFAULT_PERMISSION` | empty / `admin` | Fake GitHub fixture repos (`name=/abs/dir:branch`) |
| `AEGIS_COMMENT_ON_ISSUE` | `true` | Post status comments to the issue |
| `AEGIS_MODEL_PROVIDER` | `openrouter` | `openrouter`, `openai`, `fake` |
| `AEGIS_MODEL_API_KEY` (fallback `OPENROUTER_API_KEY` / `OPENAI_API_KEY`) | empty | Model provider key |
| `AEGIS_MODEL_BASE_URL` | `https://openrouter.ai/api/v1` (openrouter) / `https://api.openai.com/v1` (openai) | Compatible endpoint |
| `AEGIS_MODEL_ARCHITECT`, `AEGIS_MODEL_DEVELOPER`, `AEGIS_MODEL_QA` | `anthropic/claude-opus-5-5` | Model id per role |
| `AEGIS_MODEL_MAX_TOKENS` | `16000` | Per-completion max output |
| `AEGIS_MODEL_TIMEOUT` | `240s` | Per provider attempt |
| `AEGIS_PRICING_JSON` | empty | `{"model":{"input":USDperMTok,"output":USDperMTok}}` overrides |
| `AEGIS_FAKE_MODEL_SCRIPT` | empty | Path or inline JSON script for the fake provider |
| `AEGIS_RUN_BUDGET_USD` | `3.00` | Per-run spend cap |
| `AEGIS_MAX_MODEL_CALLS_PER_RUN` | `60` | Per-run completion cap |
| `AEGIS_DAILY_BUDGET_USD` | `25.00` | Sum of `model_calls.cost_usd` since midnight DB time |
| `AEGIS_MAX_TASKS_PER_ACTOR_PER_HOUR` | `5` | Ingest rate limit per requester |
| `AEGIS_MAX_CONCURRENT_RUNS_PER_REPO` | `1` | Also enforced at worker start |
| `AEGIS_MAX_CONCURRENT_RUNS` | `2` | River worker concurrency and ingest cap |
| `AEGIS_MAX_QA_ITERATIONS` | `2` | Developer↔QA rounds before `qa_failed` |
| `AEGIS_RUN_TIMEOUT` | `30m` | Whole run wall clock |
| `AEGIS_MAX_TURNS_ARCHITECT` / `_DEVELOPER` / `_QA` | `16` / `32` / `24` | Model calls per role invocation |
| `AEGIS_MAX_TOOL_CALLS_ARCHITECT` / `_DEVELOPER` / `_QA` | `24` / `80` / `48` | Tool calls per role invocation |
| `AEGIS_INVOCATION_TIMEOUT` | `10m` | Per role invocation |
| `AEGIS_TOKEN_TTL` | `15m` | Capability token lifetime |
| `AEGIS_SANDBOX_IMAGE` | `aegisforge/sandbox:local` | Workspace image |
| `AEGIS_SANDBOX_RUNTIME` | empty | `runsc` for gVisor |
| `AEGIS_SANDBOX_MEMORY_MB` / `_CPUS` / `_PIDS_LIMIT` | `2048` / `2` / `256` | Resource limits |
| `AEGIS_SANDBOX_WORKSPACE_MB` / `_TEMP_MB` | `512` / `512` | tmpfs sizes |
| `AEGIS_SANDBOX_COMMAND_TIMEOUT` | `180s` | Default (manifest caps it further) |
| `AEGIS_LOG_LEVEL` | `info` | `debug` for verbose logs |
| `AEGIS_INVOKE_SECRET` *(agent runtime)* | required | Must equal `AEGIS_INTERNAL_SECRET` |
| `AEGIS_CONTROL_PLANE_URL` *(agent runtime)* | `http://127.0.0.1:8081` | Internal API base URL |
| `AEGIS_AGENT_HOST` / `AEGIS_AGENT_PORT` *(agent runtime)* | `127.0.0.1` / `8090` | Listen address |
| `AEGIS_HTTP_TIMEOUT_SECONDS` *(agent runtime)* | `150` | httpx timeout for control-plane calls |

## 6. Admin console

The React admin console is embedded in the control-plane binary (`internal/webui/dist`, built from `web/` with `npm run build`) and served at `http://<your-host>:8080/`. There is no separate frontend deployment.

### Signing in

1. Sign in at `/login` with `AEGIS_ADMIN_USER` / `AEGIS_ADMIN_PASSWORD` (or the password whose bcrypt hash is in `AEGIS_ADMIN_PASSWORD_HASH`). In dev mode the defaults are `admin` / `dev-admin-password`; **change them before any shared deployment**.
2. After sign-in you get an `HttpOnly`, `SameSite=Strict` session cookie (Secure behind TLS / `X-Forwarded-Proto: https`) valid for `AEGIS_SESSION_TTL` with `AEGIS_SESSION_IDLE_TIMEOUT` idle expiry; the SPA keeps the session's CSRF token in memory and sends it as `X-Aegis-CSRF` on changes. Sign out revokes the session server-side.
3. Five failed attempts for the same `(IP, username)` within `AEGIS_LOGIN_WINDOW` lock that pair out for the remainder of the window (even the right password returns 429 until it expires). Admin login events (`admin.login_succeeded`, `admin.login_failed`, `admin.login_rate_limited`) are in the audit table.

If you want to store a hash instead of the plaintext password, generate a bcrypt hash (`$2a$`/`$2b$`, cost 12) with your usual tool (for example `htpasswd -bnBC 12 "" 'your-password'`, replacing a `$2y$` prefix with `$2a$`) and set `AEGIS_ADMIN_PASSWORD_HASH`; the server validates it at startup and refuses malformed hashes.

### What you can configure (applies immediately, no restart)

- **Repositories** (`Settings → Repositories`): add `owner/name` with an optional trigger label (default `AEGIS_TRIGGER_LABEL`) and default branch (default `main`); enable/disable; delete. Repositories seeded from `AEGIS_ALLOWED_REPOS` at startup and repositories added from the console share the same table. A repository that already has task history cannot be deleted (409) — disable it instead. The change takes effect for the next webhook/manual submission.
- **Model provider & API token** (`Settings → Model provider & API token`): provider (`openrouter` or `openai`; `fake` only in dev), base URL, model id per role (Architect/Developer/QA), and the API token. Saving validates inputs, encrypts the token with AES-256-GCM using `AEGIS_ENCRYPTION_KEY`, writes it to the `settings` table and reconfigures the model gateway in place. Leaving the token field blank keeps the stored token (or the environment `AEGIS_MODEL_API_KEY` fallback). The stored token is never displayed by the API or the UI — only “configured (ends …last4)”; fill the field only to rotate it. Saved settings survive restarts and take precedence over `AEGIS_MODEL_*` environment values; clear them with `DELETE FROM settings WHERE key='model'` to return to environment defaults.
- **Read-only views**: the Dashboard (counts, budget usage, 14-day runs/spend trend, task-status donut, per-agent model/tool activity, tool usage, live pipeline cards, recent runs) polls the API every 3 seconds. Runs and Run detail show the pipeline diagram, per-role activity, tool calls, artifacts (plan, developer result, QA checks/commands, policy report, PR) and the audit trail.
- All console mutations are audited (`repo.added`, `repo.updated`, `repo.removed`, `settings.model_updated` with last4 only, never the token).

### Encryption key lifecycle

Generate the key once with `openssl rand -base64 32`, keep it in your secret manager alongside the database backups, and never rotate it casually: a UI-saved model token is encrypted with it. If the key changes, the control plane refuses to start with “decrypt stored API key: …”; either restore the old key or reset the `model` setting (`DELETE FROM settings WHERE key='model'`) and re-enter the token in the console.

### Exploring the console locally

```bash
./scripts/ui-demo.sh     # or: make ui-demo
# open http://127.0.0.1:18088/ → admin / dev-admin-password
```

This disposable stack (Postgres on 55434, API on 18088, internal on 18089, agent runtime on 18091) runs one real end-to-end pipeline and seeds several days of history plus an in-progress run so the charts and pipeline diagram are populated. Ctrl-C tears everything down.

### Frontend development

```bash
cd web
npm install
npm run dev        # Vite on :5173, proxies /api, /healthz, /readyz, /metrics to a control plane on :8080
npm test           # Vitest + Testing Library
npm run build      # writes the bundle into internal/webui/dist (committed; embedded by go build)
```

The built bundle in `internal/webui/dist` is committed so `go build` produces a self-contained binary and the Go tests always serve the real UI; CI rebuilds it and fails if the committed output differs from the source.

## 7. Operations

### Inspecting runs

```bash
./bin/aegisforge submit -repo acme/service-a -issue 42
./bin/aegisforge status -run <run-id>
./bin/aegisforge audit  -run <run-id>
```

Or with HTTP (admin token):

- `GET /api/v1/tasks/{id}`
- `GET /api/v1/runs/{id}` — run state plus artifact summaries (`plan`, `developer_result`, `qa_report`, `policy_report`, `pr`)
- `GET /api/v1/runs/{id}/artifacts` — full artifact contents
- `GET /api/v1/runs/{id}/audit` — audit events
- `GET /metrics` — Prometheus text; scrape with your usual stack
- `GET /readyz` — DB reachability

### Why did my run not open a PR?

Look at `error_code` / `status_reason` on the run/task:

| Code | Meaning | Action |
|---|---|---|
| `qa_failed` | QA did not approve after `AEGIS_MAX_QA_ITERATIONS` rounds | Read the `qa_report` artifact; improve the manifest test commands, issue clarity, or model choice |
| `policy_violation` | Diff touched protected/disallowed paths, exceeded limits, or was binary/empty | Check the `policy_report` artifact; tighten the issue or relax manifest limits deliberately |
| `budget_exhausted` | Run USD budget or model-call cap reached | Raise `AEGIS_RUN_BUDGET_USD` / `AEGIS_MAX_MODEL_CALLS_PER_RUN` or model efficiency |
| `run_timeout` | Exceeded `AEGIS_RUN_TIMEOUT` | Raise timeout or reduce scope |
| `publish_failed` | GitHub rejected the PR (e.g. branch protection or permission) | Check App permissions on the repo |
| `retry_exhausted` / `agent_*` / `sandbox_unavailable` | Transient failures persisted through retries | Inspect control-plane and agent-runtime logs; provider status |
| `model_unavailable` (non-retryable) | Provider rejected the request (auth, invalid model id, refusal) | Check key/model id |

To retry an issue after it reached a terminal state: remove and re-add the trigger label as an authorized user, or call `POST /api/v1/tasks` with `{repo, issue_number}`. An active task blocks duplicates automatically.

### Housekeeping

- **Orphan sandboxes** after a hard crash are named `aegis-sbx-<run-id>`; remove with `docker ps -a --filter name=aegis-sbx-` then `docker rm -f`. A run's own sandbox is removed when it finalizes and on every resume mismatch.
- **Stuck runs**: River rescues jobs whose lease expires. If a run is stuck `running` with no River job (e.g. job discarded), check `river_job` table and audit trail.
- **Webhook not arriving**: use the GitHub App's Advanced → Recent Deliveries; look for `webhook.repo_ignored`, `webhook.actor_rejected`, `webhook.label_ignored`, `webhook.signature_invalid` and `task.rejected` in the audit table.
- **Database backup**: back up Postgres (tasks, artifacts, audit, model/tool accounting, River jobs). The Docker Compose volume is `pgdata`.
- **Logs**: control plane logs structured JSON (`AEGIS_ENV≠dev`); agent runtime logs uvicorn access logs and structured logger output. Neither logs secrets or tokens.

## 8. Upgrades

1. Back up the database.
2. Deploy the new control-plane binary/image; migrations are embedded and applied on startup (`schema_migrations` + River migrations).
3. Deploy the new agent runtime; the protocol is versioned (`docs/AGENT_PROTOCOL.md` v1). During a rolling restart, in-flight runs may receive retryable errors from a briefly unavailable runtime and resume automatically.
4. Rotate the internal secret if needed by restarting both components together.
