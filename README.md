# AegisForge

**A GitHub-first autonomous SDLC platform with strict security boundaries and mandatory human oversight.**

A human labels a GitHub issue in an approved repository. AegisForge plans the work, writes scoped code and tests, runs builds/tests inside an isolated, network-less sandbox, reviews the result with a QA agent, enforces an automated policy gate, and opens a scoped feature pull request. Protected CI runs on that exact commit and **only a human can review and merge it**. AegisForge has no merge, approval, production, or deployment capability.

```
 GitHub issue (human labels it `aegisforge`)
        │
        ▼
 Go control plane ── durable workflow on PostgreSQL + River ── audit trail, budgets, rate limits
   │     │     │
   │     │     └──▶ Python agent runtime (Architect → Developer → QA, stateless per role)
   │     │                │ every model call and tool call goes back through Go
   │     │                ▼
   │     └───────▶ Model gateway (OpenRouter / OpenAI-compatible) — the only path to an LLM
   └─────────────▶ Isolated Docker/gVisor sandbox — no network, read-only rootfs, non-root, capped
                        │
                        ▼
                 Policy gate (protected paths, allowlisted commands, change limits)
                        │
                        ▼
                 Scoped pull request labelled `needs-human-review` → human review & merge only
```

## Why it is safe and reliable

| Property | How it is enforced |
|---|---|
| Only allowlisted repos, labeled issues, by a human with write permission | Webhook HMAC verification, repo allowlist, trigger label, GitHub permission check, bot rejection, per-actor rate limit |
| The agent cannot touch credentials | Python runtime holds no DB handle, no GitHub token, no model key; the sandbox never receives a token and has no network |
| Every model and tool call is brokered by Go | Per-run, per-role HMAC capability tokens, revoked when the run ends; server-side role allowlists, path jail, command allowlist, output caps |
| Each attempt runs isolated | Hardened container per run: `--network=none`, `--read-only`, non-root uid 1000, `--cap-drop=ALL`, `no-new-privileges`, tmpfs-only workspace, pid/memory/CPU limits; optional `--runtime=runsc` (gVisor) |
| Scoped changes only | `aegisforge.yaml` manifest pinned from the base commit; protected paths, allowed paths, max files/lines/bytes; binary files rejected |
| Bounded cost | Per-run USD budget, per-run model-call cap, daily spend cap, turn and tool-call caps, provider retry policy, pricing table with conservative fallback |
| Durable and recoverable | River (Postgres) jobs, per-step artifacts as checkpoints, transactional enqueue, sandbox workspace replay from the recorded write log |
| Impossible to self-merge | The `github.Client` interface has no merge/approve/deploy method, and a regression test asserts GitHub's merge endpoint is never referenced; PRs are labelled `ai-generated`, `needs-human-review` with an explicit human-oversight notice |
| Fully auditable | Append-only `audit_events` plus `model_calls`, `tool_invocations`, `artifacts`; secret redaction on every stored payload |

See [SECURITY.md](SECURITY.md) for the threat model and [ARCHITECTURE.md](ARCHITECTURE.md) for design details and how this iterates on the initial plan.

## Admin console

A React admin console is embedded in the control-plane binary and served at `http://<host>:8080/` — same origin as the API, no separate deployment.

![Admin dashboard](docs/screenshots/admin-dashboard.png)

- **Dashboard** (auto-refreshing every 3s): active runs, PRs opened, failed tasks, today’s spend against the daily budget, model/tool call counts; a 14-day runs & spend chart, a task-status donut, per-agent model/tool activity, tool usage, the live pipeline diagram for every in-progress run, and recent runs.
- **Runs**: active/all filters and the current step, QA iterations, spend and PR link for every run.
- **Run detail**: the agent pipeline diagram (Sandbox → Architect plan → Developer → QA review → Policy gate → Pull request) with the active or failed stage highlighted; per-role model usage and every brokered tool call; the plan, developer output, QA checks and executed test commands, policy report, PR card with the human-oversight notice; and the full audit trail.

![Run detail](docs/screenshots/admin-run-detail.png)

- **Settings**: add, enable/disable and remove repositories the platform listens to (trigger label, default branch per repo), and configure the model provider, base URL, per-role model ids and the LLM API token. Changes are validated, persisted and applied to the model gateway immediately — no restart.

![Settings](docs/screenshots/admin-settings.png)

**Authentication and secrets**

- Sign-in uses a username and password verified with bcrypt (cost 12). Set `AEGIS_ADMIN_PASSWORD` (≥ 12 characters) or a pre-computed bcrypt `AEGIS_ADMIN_PASSWORD_HASH` outside dev; dev defaults are `admin` / `dev-admin-password`.
- A successful sign-in issues an opaque 256-bit session token in an `HttpOnly`, `SameSite=Strict` (and `Secure` behind TLS) cookie. Only the token’s SHA-256 is stored, sessions expire after 12h or 30m idle, and sign-out revokes them.
- Every state-changing request authenticated by cookie must carry the session’s CSRF token in `X-Aegis-CSRF`. Login attempts are rate-limited and locked out after 5 failures per 15 minutes. Responses carry a strict CSP and hardening headers.
- The model API token is write-only: encrypted at rest with AES-256-GCM using `AEGIS_ENCRYPTION_KEY` (dev derives it from `AEGIS_INTERNAL_SECRET`), never returned by the API, shown only as “configured (ends …last4)”, and redacted from audit payloads.
- Admin mutations are audited (`repo.added`, `repo.updated`, `repo.removed`, `settings.model_updated`, `admin.login_*`). The bearer `AEGIS_ADMIN_TOKEN` remains for the CLI/automation only.

**Explore it locally** (seeded demo: one real completed pipeline plus historical and in-progress runs):

```bash
./scripts/ui-demo.sh           # or: make ui-demo
# open http://127.0.0.1:18088/ and sign in with admin / dev-admin-password
```

## Repository layout

```
cmd/aegisforge/           Control-plane binary: serve | submit | status | audit | version
internal/                 Go control plane (modular monolith)
  api/                    Public router (webhooks, admin API) + internal router (model/tools endpoints)
  workflow/               River worker + durable engine: sandbox → plan → develop/review loop → gate → PR
  tools/                  Tool broker: authorises, jails, executes, caps and records every tool call
  modelgateway/           Single LLM egress: OpenAI-compatible (OpenRouter), pricing, budgets, retries, fake
  policy/                 Manifest parsing, path jail, diff gate, secret redaction, capability tokens
  sandbox/                Sandbox interface + hardened Docker implementation + in-memory test double
  github/                 GitHub REST client (App or PAT), fake client, webhook signature verification
  store/                  PostgreSQL access layer and embedded migrations (+ admin sessions, settings, analytics queries)
  adminauth/              bcrypt password check, hashed session tokens, CSRF tokens, login rate limiting
  settings/               Encrypted runtime model settings (AES-256-GCM) applied to the gateway at runtime
  webui/                  Embedded React admin console bundle (built from web/) + SPA handler
  agentclient/            Go half of the Go↔Python protocol
  audit/ metrics/ config/ app/ testutil/
web/                      React + TypeScript + Vite admin console source, Vitest tests
agent-runtime/            Python agent runtime (FastAPI): architect/developer/qa loops, prompts, tool schemas
migrations/               SQL schema (tasks, runs, artifacts, audit, budget accounting, tokens, admin sessions, settings)
docs/AGENT_PROTOCOL.md    Frozen Go↔Python contract
docs/DEPLOYMENT.md        Production deployment, GitHub App setup, gVisor, admin console, operations, config reference
docs/screenshots/         Admin console screenshots used in this README
sandbox/Dockerfile        Sandbox workspace image (Go, Python, Node, git, make; offline at runtime)
fixtures/                 E2E fixture repo, issue, and deterministic model script
scripts/e2e-local.sh      Full local end-to-end demo (real Go, Python, Docker sandbox, Postgres; fake GitHub/LLM)
scripts/ui-demo.sh        Seeded demo stack for exploring the admin console (admin / dev-admin-password)
deploy/                   Control-plane container image
docker-compose.yml        Postgres + control plane + agent runtime
aegisforge.example.yaml   Example per-repository security manifest
```

## Quickstart: full local end-to-end demo

Prerequisites: Docker, Go ≥ 1.25, Python ≥ 3.11, `curl`.

```bash
./scripts/e2e-local.sh        # or: make e2e
```

This runs the **real** Go control plane, the **real** Python agent runtime, a **real hardened Docker sandbox**, and a **real PostgreSQL** database. GitHub and the LLM are replaced with deterministic fakes so it is free and repeatable:

1. Starts a disposable Postgres container and builds the sandbox image.
2. Starts the Python agent runtime and the Go control plane (migrations + River worker + APIs).
3. Submits the fixture issue *“Add a Multiply function to package calc”*.
4. The Architect plans, the Developer edits `calc/calc.go` and `calc/calc_test.go` **through the Go tool broker**, QA runs `go test ./...` and `go vet ./...` **inside the offline sandbox**, the policy gate approves, and a PR is opened.
5. Prints the run status, the full audit trail, and the pull-request body (including the mandatory human-oversight notice). Logs land in `.e2e-logs/`.

## Running for real

```bash
cp .env.example .env                          # fill in secrets, allowlist, model key
docker build -t aegisforge/sandbox:local sandbox/
docker compose up --build                     # Postgres + control plane + agent runtime
```

Then, for each repository you onboard:

1. Add a GitHub App (recommended) or PAT and the webhook secret to `.env`, and set `AEGIS_GITHUB_MODE=real` — see [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md).
2. Add the repository to `AEGIS_ALLOWED_REPOS`.
3. Commit an [`aegisforge.yaml`](aegisforge.example.yaml) manifest to the repository’s default branch.
4. Open (or label) an issue with the `aegisforge` label as a collaborator with `write` (or higher) permission.
5. Review the PR that appears with the `needs-human-review` label; protected CI runs on its head commit; **a human merges it**.

```bash
# submit manually via the admin API (also works for real GitHub issues by number)
./bin/aegisforge submit -repo your-org/your-repo -issue 42
./bin/aegisforge status -run <run-id>
./bin/aegisforge audit  -run <run-id>
```

## Configuration

All configuration is environment-driven; every variable is documented in [.env.example](.env.example) and [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md). Highlights:

- `AEGIS_MODEL_PROVIDER=openrouter` (default) with `AEGIS_MODEL_API_KEY`; per-role models default to `anthropic/claude-opus-5-5`. Any OpenAI-compatible endpoint works via `openrouter`/`openai` + `AEGIS_MODEL_BASE_URL`. These environment defaults can be overridden at runtime from **Settings** in the admin console; the UI-saved token is encrypted at rest and takes precedence.
- `AEGIS_ADMIN_USER`, `AEGIS_ADMIN_PASSWORD` (or bcrypt `AEGIS_ADMIN_PASSWORD_HASH`), `AEGIS_ENCRYPTION_KEY` (base64 32 bytes; required outside dev), `AEGIS_SESSION_TTL`, `AEGIS_SESSION_IDLE_TIMEOUT`, `AEGIS_COOKIE_SECURE`, `AEGIS_LOGIN_MAX_ATTEMPTS`, `AEGIS_LOGIN_WINDOW` — admin console authentication and settings encryption.
- `AEGIS_ALLOWED_REPOS` seeds repositories at startup; **Settings** in the admin console adds, disables and removes them at runtime.
- `AEGIS_RUN_BUDGET_USD`, `AEGIS_MAX_MODEL_CALLS_PER_RUN`, `AEGIS_DAILY_BUDGET_USD`, `AEGIS_MAX_TASKS_PER_ACTOR_PER_HOUR`, `AEGIS_MAX_CONCURRENT_RUNS_PER_REPO`, `AEGIS_MAX_CONCURRENT_RUNS`.
- `AEGIS_SANDBOX_RUNTIME=runsc` to run every sandbox under gVisor.
- `AEGIS_ENV=production` refuses weak/default secrets (admin token, admin password, internal secret), a missing encryption key, a missing webhook secret, or a missing model key.

## Testing

```bash
# Go unit tests (no external services)
go test ./...

# Go unit + Postgres integration tests (engine, webhook API, budgets, resume/replay)
docker run -d --name aegis-pg-test -e POSTGRES_USER=aegis -e POSTGRES_PASSWORD=aegis \
  -e POSTGRES_DB=aegis -p 55432:5432 postgres:16-alpine
AEGIS_TEST_DATABASE_URL='postgres://aegis:aegis@localhost:55432/aegis?sslmode=disable' go test ./... -count=1

# Real Docker sandbox lifecycle/hardening test (needs `make sandbox-image` first)
AEGIS_TEST_DOCKER=1 go test ./internal/sandbox -run TestDockerSandboxLifecycle -count=1 -v

# Python agent runtime tests
make venv && make test-python

# Admin console tests (Vitest + Testing Library) and bundle build
cd web && npm ci && npm test && npm run build

# Everything, including the full-stack demo (now also exercises the admin
# console API: login, CSRF, repo CRUD, encrypted model settings and analytics)
./scripts/e2e-local.sh
```

## HTTP API summary

| Surface | Endpoint | Auth |
|---|---|---|
| Public | `POST /webhooks/github` | GitHub HMAC-SHA256 (`X-Hub-Signature-256`) |
| Public | `GET /healthz`, `GET /readyz`, `GET /metrics` | none |
| Public | `GET /` and client routes | embedded React admin console (sign in required for data) |
| Auth | `POST /api/v1/auth/login`, `POST /api/v1/auth/logout`, `GET /api/v1/auth/session` | password → HttpOnly session cookie + CSRF token |
| Admin | `POST /api/v1/tasks` `{repo, issue_number, title?, body?, base_ref?}` | bearer admin token **or** session cookie (+ `X-Aegis-CSRF` on mutations) |
| Admin | `GET /api/v1/tasks/{id}`, `GET /api/v1/runs`, `GET /api/v1/runs/{id}`, `GET /api/v1/runs/{id}/activity` | admin token or session + CSRF |
| Admin | `GET /api/v1/runs/{id}/artifacts`, `GET /api/v1/runs/{id}/audit`, `GET /api/v1/overview` | admin token or session |
| Admin | `GET|POST /api/v1/repos`, `PATCH|DELETE /api/v1/repos/{id}` | admin token or session + CSRF |
| Admin | `GET|PUT /api/v1/settings/model` (token is write-only) | admin token or session + CSRF |
| Admin | `GET /api/v1/pull-requests` (fake GitHub mode only) | admin token or session |
| Internal (`:8081`, keep private) | `POST /internal/v1/runs/{run_id}/model/complete` | per-run capability token |
| Internal | `POST /internal/v1/runs/{run_id}/tools/execute` | per-run capability token |

The model/tool contract is specified in [docs/AGENT_PROTOCOL.md](docs/AGENT_PROTOCOL.md).

## Design in one paragraph

A **Go modular monolith** is the trusted control plane: it owns state, scheduling (River), budgets, policy, credentials, sandbox lifecycle, and the only GitHub and model API access. **Python** is used only where its ecosystem helps — prompt-heavy agent cognition — as a stateless per-role service that cannot read the database, run a shell, or see a credential, and whose every model and tool call returns to Go for authorisation and accounting. **PostgreSQL** stores durable workflow state, leases, artifacts, budgets and audit logs so runs recover cleanly from crashes, rate limits and lost sandboxes. **Each attempt runs in its own hardened container** (gVisor-ready) and is destroyed when the run ends.

## Status

P0 implementation: Architect → Developer → QA pipeline, GitHub webhook and manual triggers, PR publishing, policy gate, budgets, audit, metrics, gVisor-ready Docker sandbox, deterministic local E2E — plus the embedded React admin console (session auth + CSRF, repo allowlist management, encrypted runtime model/token settings, live dashboard with pipeline diagrams, per-agent activity and 14-day charts, detailed run artifacts and audit timeline). See [ARCHITECTURE.md](ARCHITECTURE.md#roadmap) for planned next steps (GitHub App onboarding flow, richer sandbox images with vendored dependency caches, native multi-provider clients, approval gates per risk tier, signed commits/provenance).
