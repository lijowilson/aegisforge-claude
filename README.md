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
  store/                  PostgreSQL access layer and embedded migrations
  agentclient/            Go half of the Go↔Python protocol
  audit/ metrics/ config/ app/ testutil/
agent-runtime/            Python agent runtime (FastAPI): architect/developer/qa loops, prompts, tool schemas
migrations/               SQL schema (tasks, runs, artifacts, audit, budget accounting, tokens)
docs/AGENT_PROTOCOL.md    Frozen Go↔Python contract
docs/DEPLOYMENT.md        Production deployment, GitHub App setup, gVisor, operations, config reference
sandbox/Dockerfile        Sandbox workspace image (Go, Python, Node, git, make; offline at runtime)
fixtures/                 E2E fixture repo, issue, and deterministic model script
scripts/e2e-local.sh      Full local end-to-end demo (real Go, Python, Docker sandbox, Postgres; fake GitHub/LLM)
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

- `AEGIS_MODEL_PROVIDER=openrouter` (default) with `AEGIS_MODEL_API_KEY`; per-role models default to `anthropic/claude-opus-5-5`. Any OpenAI-compatible endpoint works via `openrouter`/`openai` + `AEGIS_MODEL_BASE_URL`.
- `AEGIS_RUN_BUDGET_USD`, `AEGIS_MAX_MODEL_CALLS_PER_RUN`, `AEGIS_DAILY_BUDGET_USD`, `AEGIS_MAX_TASKS_PER_ACTOR_PER_HOUR`, `AEGIS_MAX_CONCURRENT_RUNS_PER_REPO`, `AEGIS_MAX_CONCURRENT_RUNS`.
- `AEGIS_SANDBOX_RUNTIME=runsc` to run every sandbox under gVisor.
- `AEGIS_ENV=production` refuses weak/default secrets, missing webhook secret, or missing model key.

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

# Everything, including the full-stack demo
./scripts/e2e-local.sh
```

## HTTP API summary

| Surface | Endpoint | Auth |
|---|---|---|
| Public | `POST /webhooks/github` | GitHub HMAC-SHA256 (`X-Hub-Signature-256`) |
| Public | `GET /healthz`, `GET /readyz`, `GET /metrics` | none |
| Admin | `POST /api/v1/tasks` `{repo, issue_number, title?, body?, base_ref?}` | `Authorization: Bearer <AEGIS_ADMIN_TOKEN>` |
| Admin | `GET /api/v1/tasks/{id}`, `GET /api/v1/runs/{id}` | admin token |
| Admin | `GET /api/v1/runs/{id}/artifacts`, `GET /api/v1/runs/{id}/audit` | admin token |
| Admin | `GET /api/v1/pull-requests` (fake GitHub mode only) | admin token |
| Internal (`:8081`, keep private) | `POST /internal/v1/runs/{run_id}/model/complete` | per-run capability token |
| Internal | `POST /internal/v1/runs/{run_id}/tools/execute` | per-run capability token |

The model/tool contract is specified in [docs/AGENT_PROTOCOL.md](docs/AGENT_PROTOCOL.md).

## Design in one paragraph

A **Go modular monolith** is the trusted control plane: it owns state, scheduling (River), budgets, policy, credentials, sandbox lifecycle, and the only GitHub and model API access. **Python** is used only where its ecosystem helps — prompt-heavy agent cognition — as a stateless per-role service that cannot read the database, run a shell, or see a credential, and whose every model and tool call returns to Go for authorisation and accounting. **PostgreSQL** stores durable workflow state, leases, artifacts, budgets and audit logs so runs recover cleanly from crashes, rate limits and lost sandboxes. **Each attempt runs in its own hardened container** (gVisor-ready) and is destroyed when the run ends.

## Status

P0 implementation: Architect → Developer → QA pipeline, GitHub webhook and manual triggers, PR publishing, policy gate, budgets, audit, metrics, gVisor-ready Docker sandbox, deterministic local E2E. See [ARCHITECTURE.md](ARCHITECTURE.md#roadmap) for planned next steps (live dashboard, GitHub App onboarding flow, richer sandbox images with vendored dependency caches, multi-provider native clients, approval gates per risk tier).
