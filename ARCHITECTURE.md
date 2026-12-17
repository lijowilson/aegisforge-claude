# AegisForge Architecture

## 1. Goals and non-goals

**Goals**

- Turn a human-filed GitHub issue into a small, reviewable, CI-verified pull request with no human keystrokes in between.
- Make the unsafe parts structurally impossible: the agent cannot merge, approve, deploy, hold credentials, reach the network, touch another task, or persist after its run.
- Recover cleanly from crashes, provider rate limits and lost sandboxes without duplicating PRs or losing audit trail.
- Keep every dollar, call, file change and decision accountable and bounded.

**Non-goals (P0)**

- Merging, approving, auto-merging, releasing or deploying — permanently out of scope for the automation.
- Multi-tenant hosting, a web dashboard, or a plugin marketplace.
- Running untrusted third-party agent code. The only LLM-driven component is our own Python runtime, and it still gets zero credentials.

## 2. System context

```mermaid
flowchart LR
    Human[Human maintainer] -->|labels issue aegisforge| GH[GitHub]
    GH -->|signed webhook| API[Go control plane<br/>public :8080]
    CLI[Operator CLI] -->|admin token| API
    API --> PG[(PostgreSQL)]
    API --> RIVER[River worker<br/>inside control plane]
    RIVER --> PG
    RIVER -->|POST /v1/invoke + shared secret| PY[Python agent runtime<br/>:8090]
    PY -->|capability token: model/complete| INT[Go internal API<br/>:8081]
    PY -->|capability token: tools/execute| INT
    INT --> GW[Model gateway]
    GW -->|HTTPS, API key| LLM[OpenRouter / OpenAI-compatible]
    INT --> BROKER[Tool broker]
    BROKER --> SBX[Docker sandbox<br/>1 container per run<br/>no network, read-only, non-root]
    RIVER -->|branches, blobs, commits, PRs| GH
```

**Trust zones**

| Zone | Trust | Holds | Can it reach GitHub / LLM / DB / host? |
|---|---|---|---|
| Go control plane | Trusted | DB credentials, GitHub credentials, model API key, capability signing secret | Yes (by design, single egress point) |
| River worker (same process) | Trusted | Workflow state, sandbox lifecycle | Yes |
| Python agent runtime | Untrusted cognition | Only the shared invoke secret; capability tokens are opaque | No — only HTTP to Go internal API |
| Sandbox container | Hostile code | Repository files at base commit + agent edits | No — no network, no host mounts, no credentials |
| Pull request | Untrusted until reviewed | Proposed code | GitHub CI only; merge requires a human |

## 3. Components

### 3.1 Go control plane (`cmd/aegisforge`, `internal/*`)

A modular monolith: one binary, one deployable, explicit package boundaries.

| Package | Responsibility |
|---|---|
| `config` | Environment-driven configuration, production secret validation |
| `api` | Public router: GitHub webhook (HMAC, allowlist, label, permission, rate limits), admin-auth endpoints, admin API (`/api/v1/*`: tasks, runs, repos, model settings, overview), health, metrics, embedded SPA fallback. Internal router: `model/complete` and `tools/execute`, authenticated by capability tokens |
| `adminauth` | Admin console authentication: bcrypt password verification, opaque session tokens stored only as SHA-256, per-session CSRF tokens, sliding idle expiry, in-memory login rate limiter / lockout |
| `settings` | Runtime-editable model configuration: validates provider/base URL/model ids, encrypts the LLM API token with AES-256-GCM before persisting, applies changes to the model gateway without a restart, never returns the token |
| `webui` | Serves the embedded React admin console bundle with SPA fallback and cache headers |
| `workflow` | River worker and durable engine. Steps: `sandbox → planning → developing ↔ reviewing → evaluating → publishing`. Owns checkpoints, retry classification, workspace replay, PR body generation, finalization |
| `agentclient` | HTTP client implementing the Go half of `docs/AGENT_PROTOCOL.md` |
| `tools` | Tool broker: role allowlist, path jail, protected-path and size checks, command allowlist, output caps, sandbox execution, recording to `tool_invocations` |
| `modelgateway` | Single LLM egress: canonical message/tool format → OpenAI-compatible chat completions (OpenRouter default), budget authorisation, price table, retries with `Retry-After`/backoff, per-call accounting, deterministic `FakeProvider` for tests/demo |
| `policy` | Pure deterministic safety logic: manifest parsing/validation, path cleaning, glob protections, diff computation and gate, secret redaction, capability token mint/verify |
| `sandbox` | `Sandbox` interface, hardened `DockerSandbox`, in-memory `MemorySandbox` for tests |
| `github` | `Client` interface (no merge method), REST implementation (Git App installation tokens preferred, PAT fallback), in-memory `FakeClient` serving fixture tarballs, webhook signature verification |
| `store` | pgx access layer, transactional helpers, embedded SQL migrations, River schema migration; admin sessions/settings, repository CRUD, analytics queries (daily/role/tool stats, runs-with-task, per-run activity) |
| `audit` | Append-only audit recorder with redaction, written with a non-cancellable context so failure records always land |
| `metrics` | Dependency-free Prometheus counters (`/metrics`) |

### 3.2 Python agent runtime (`agent-runtime/aegis_agent`)

FastAPI service exposing `GET /healthz` and `POST /v1/invoke`. For each role invocation it:

1. Receives `{role, goal, limits, capability_token}` (authenticated by the shared `X-Aegis-Invoke-Secret`).
2. Builds the role system prompt (starting with `AEGIS_ROLE: <role>`) plus a rendered goal (issue, manifest summary, plan, QA feedback).
3. Runs the tool-calling loop: `model/complete` → for each `submit_result` call validate against the role's Pydantic artifact schema; for every other tool call POST `tools/execute` and feed the bounded output back.
4. Enforces `max_turns`, `max_tool_calls` and `timeout_seconds`; maps control-plane errors to the protocol's error codes; returns the validated artifact.

It has **no** database driver, GitHub client, model SDK, or API key, and holds no state across invocations. Prompt templates and JSON schemas are its only domain logic; the workflow that sequences roles lives in Go.

### 3.3 PostgreSQL schema (`migrations/0001_init.sql`)

| Table | Purpose |
|---|---|
| `repos` | Allowlisted repositories, trigger label, cached manifest |
| `tasks` | One per issue trigger: issue snapshot, pinned base SHA, requester, status, PR number/URL/head SHA. Partial unique index allows at most one active (`queued`/`running`) task per (repo, issue) |
| `runs` | One per task execution: status/step, pinned manifest, sandbox id, branch, budget/spend, model-call count, token totals, QA iterations, error code/message |
| `run_tokens` | Nonces of minted capability tokens for revocation |
| `artifacts` | Checkpoints keyed by `(run_id, kind, iteration)`: `plan`, `developer_result`, `qa_report`, `policy_report`, `pr` |
| `model_calls` | Per-call usage and cost (also drives the daily budget) |
| `tool_invocations` | Every tool call: args (redacted), ok, error code, exit code, duration, output size; successful `write_file`/`delete_file` rows double as the workspace replay log |
| `audit_events` | Append-only business-level events (actor, action, payload) |
| `webhook_deliveries` | Delivery-id dedupe |
| `admin_sessions` | Admin console sessions: SHA-256 of the random session token, username, per-session CSRF token, created/last-seen/expiry/revoked timestamps (the raw cookie value is never stored) |
| `settings` | Runtime configuration keyed by name (`model`): provider, base URL, per-role model ids, AES-256-GCM-encrypted API token, last4 hint, updated_by/updated_at |

River creates and owns its own tables in the same database; jobs are inserted **in the same transaction** as the task and run rows, so a webhook can never create a run without a job or vice versa.

### 3.4 Isolated execution sandbox

`DockerSandbox` creates one container per run, named `aegis-sbx-<run-id>`:

```
docker create --name aegis-sbx-<id> [--runtime=runsc] \
  --network=none --read-only --user=1000:1000 --cap-drop=ALL \
  --security-opt=no-new-privileges:true --pids-limit=<n> --memory=<n>m --memory-swap=<n>m \
  --cpus=<n> --ulimit=nofile=1024:1024 \
  --tmpfs /tmp:rw,exec,nosuid,nodev,size=<n>m,mode=1777 \
  --tmpfs /workspace:rw,exec,nosuid,nodev,size=<n>m,mode=1777 \
  -e HOME=/tmp -e GOCACHE=/tmp/go-build -e GOMODCACHE=/tmp/go-mod -e GOPROXY=off -e GOTOOLCHAIN=local \
  <image> sleep infinity
```

- **Seeding without credentials:** Go downloads the GitHub tarball at the pinned base SHA (token stays in Go), extracts it in memory with traversal/size checks, and streams a tar into the sandbox. The sandbox never sees a GitHub token and has no `.git` remote or history.
- **Commands:** executed as argv without a shell via `docker exec` wrapped in in-container `timeout -s KILL`, bounded in output. Exit code, truncation and timeout are surfaced to the agent.
- **File operations:** validated relative paths; writes via a fixed `sh -c 'mkdir -p -- "$(dirname -- "$1")" && cat > "$1"'` wrapper where the path is a positional argument (no interpolation).
- **Diffing:** Go tars the workspace back and compares it with the base snapshot (line-level LCS for added/deleted counts, binary detection).
- **gVisor:** install `runsc` as a Docker runtime and set `AEGIS_SANDBOX_RUNTIME=runsc`; nothing else changes. See [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md#gvisor).

### 3.5 Admin console and runtime configuration

The admin console is a React + TypeScript + Vite single-page app (`web/`) whose production bundle is written into `internal/webui/dist` and embedded in the Go binary with `go:embed`. It is served by the public router under `GET /` with an SPA fallback for client routes; unknown `/api/*` paths return JSON 404. Recharts renders the dashboard visuals as SVG (no external CDN or fonts; the CSP allows only `'self'`).

```mermaid
flowchart LR
    B[Browser SPA<br/>session cookie + X-Aegis-CSRF] -->|/api/v1/auth/login| A[Go api: adminauth]
    B -->|/api/v1/repos · /settings/model · /overview · /runs| R[requireAdmin]
    R -->|bearer admin token or cookie session + CSRF| H[handlers]
    H --> S[(PostgreSQL: repos, settings, admin_sessions, tasks, runs, model_calls, tool_invocations)]
    H -->|UpdateModel: encrypt key, validate, persist| G[modelgateway.Reconfigure<br/>provider + per-role models swapped atomically]
    H -->|AES-256-GCM decrypt on startup| G2[settings.Bootstrap]
```

**Pages**

- *Login*: username/password form → `POST /api/v1/auth/login`. The returned CSRF token is kept only in memory; the session is an `HttpOnly`, `SameSite=Strict` cookie (plus `Secure` when served over TLS / `X-Forwarded-Proto=https`).
- *Dashboard*: polls `GET /api/v1/overview` every 3s (paused while the tab is hidden): task/run status counts, today's spend vs the daily budget, 14-day runs-started/failed + spend composed chart, task-status donut, per-role model/tool call chart and table, tool-usage chart with denials, live cards for each active run showing the pipeline diagram (current stage highlighted) plus recent runs.
- *Runs*: `GET /api/v1/runs?active=true|false` with filter tabs.
- *Run detail*: polls `GET /api/v1/runs/{id}` and `/audit`; renders the six-stage pipeline diagram (sandbox → plan → develop → review → policy gate → PR) with done/active/failed/pending states derived from `status`/`step`/`error_code` (`web/src/pipeline.ts`), per-role activity cards (`agent_activity.model_calls_by_role`), the latest brokered tool calls, and artifact cards for the plan, developer result(s), QA report(s) with checks + executed commands, policy report and PR (or a clear “no PR” explanation for failed runs), plus the full audit timeline.
- *Settings*: repository allowlist CRUD (`GET/POST /api/v1/repos`, `PATCH/DELETE /api/v1/repos/{id}`) and model settings (`GET/PUT /api/v1/settings/model`). Deleting a repository referenced by tasks is refused (history must stay intact) — disable it instead.

**Admin API authentication (`requireAdmin`)**

Two modes are accepted, matching the two kinds of callers:

1. `Authorization: Bearer <AEGIS_ADMIN_TOKEN>` for CLI/automation (the token is not ambient in browsers, so no CSRF header is required).
2. The session cookie from `/api/v1/auth/login`. Any non-GET request in this mode must also send `X-Aegis-CSRF` equal to the session's CSRF token (constant-time compared). `/logout` enforces the same check when a live cookie is present.

Login hardening: generic errors for bad user or password (bcrypt comparison always runs to equalise timing), lockout after `AEGIS_LOGIN_MAX_ATTEMPTS` failures per `(client IP, username)` for `AEGIS_LOGIN_WINDOW`, `Retry-After` on 429, and audit events for success/failure/lockout. Sessions expire after `AEGIS_SESSION_TTL` or `AEGIS_SESSION_IDLE_TIMEOUT`; the idle timestamp slides at most once per 30s of writes; logout and expiry cleanup remove/revoke rows. Every public response gets CSP (`default-src 'self'`, `frame-ancestors 'none'`, …), `X-Content-Type-Options`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`; `/api/*` is `Cache-Control: no-store`.

**Runtime model settings (`settings.Service`)**

- Persisted under `settings.key = 'model'` as `{provider, base_url, models{architect,developer,qa}, api_key_enc{nonce,ciphertext}, api_key_last4}`. The token is encrypted with AES-256-GCM (`AEGIS_ENCRYPTION_KEY`, 32 bytes base64; in dev it is derived from `AEGIS_INTERNAL_SECRET`). It is never returned by any endpoint — the view reports `api_key_configured` and the last four characters only.
- Updating without re-entering the token keeps the saved one (or the environment key); switching providers requires an effective key (except the dev-only `fake` provider). Validation failures return 422 with a specific message.
- On save, a provider is built from the new settings and `gateway.Reconfigure(provider, models)` swaps provider + per-role models under a mutex; in-flight model calls finish with the provider they started on. Startup calls `settings.Bootstrap` so saved settings survive restarts and take precedence over `AEGIS_MODEL_*` environment defaults. Audit records `settings.model_updated` (provider, models, last4, whether the key changed) without key material.
- `AEGIS_MODEL_PROVIDER=fake` builds the deterministic scripted provider; the fake provider cannot be selected from the UI outside `AEGIS_ENV=dev`.

**Repositories**

Environment-seeded allowlisted repos (`AEGIS_ALLOWED_REPOS`) are upserted at startup; runtime-managed repos live in the same `repos` table, so both appear in the console. Full names must be `owner/name`; trigger labels 1–50 printable chars; default branches validated as safe git branch names. Each mutation (`repo.added`, `repo.updated`, `repo.removed`) is audited with the admin actor.

**Testing the UI:** Vitest + Testing Library cover the API client (CSRF header behaviour, error mapping, 401 handling), pipeline/format logic, login flow, dashboard rendering and empty/error states, run detail (success/failed/active variants), settings (repo CRUD, CSRF, key write-only semantics, validation errors) and end-to-end app routing with a scripted `fetch`. `scripts/e2e-local.sh` additionally drives the real server with curl: login, cookie + CSRF enforcement, repo add/disable/delete, model settings persistence, and post-run overview/run-detail analytics.

## 4. End-to-end workflow

```mermaid
sequenceDiagram
    participant H as Human
    participant GH as GitHub
    participant CP as Go control plane
    participant PY as Python runtime
    participant SB as Sandbox
    participant LLM as Model provider

    H->>GH: label issue `aegisforge`
    GH->>CP: issues webhook (HMAC)
    CP->>CP: verify sig, allowlist, label, permission, rate limits
    CP->>CP: pin base SHA + aegisforge.yaml → tx{task, run, River job}
    CP-->>GH: comment "accepted, run <id>"
    CP->>SB: create, seed base tarball at base SHA
    loop Architect
        CP->>PY: invoke(architect)
        PY->>CP: model/complete (capability token)
        CP->>LLM: chat completion (budgeted)
        PY->>CP: tools/execute read-only
        CP->>SB: list/read/search
        PY-->>CP: Plan artifact
    end
    loop up to MAX_QA_ITERATIONS
        CP->>PY: invoke(developer, plan, qa_feedback?)
        PY->>CP: model/complete + write_file / run_command
        CP->>SB: jailed writes / allowlisted commands
        PY-->>CP: DeveloperResult artifact
        CP->>PY: invoke(qa)
        PY->>CP: model/complete + read_file / run_command
        PY-->>CP: QAReport (pass | fail)
    end
    CP->>SB: snapshot workspace
    CP->>CP: diff gate vs manifest (protected paths, limits)
    CP->>GH: blobs → tree → commit(parent=base) → branch → PR + labels
    CP->>CP: revoke tokens, destroy sandbox, mark succeeded, audit
    CP-->>GH: comment with PR link
    H->>GH: review, CI on head SHA, merge (human only)
```

### 4.1 Run states and checkpoints

Run status: `queued → running → succeeded | failed` (plus `cancelled`). Task status: `queued → running → pr_opened | failed`.

Each step persists its artifact before the next begins. On resume, the engine reloads artifacts and never redoes completed work:

| Artifact | Produced by | Reused on resume |
|---|---|---|
| `plan` (iter 0) | Architect | Skips planning |
| `developer_result` (iter *n*) | Developer | Skips that developer iteration |
| `qa_report` (iter *n*) | QA | Skips that QA review; `fail` at iter *n < max* drives the next developer iteration with `qa_feedback` |
| `policy_report` (iter 0) | Diff gate | — (recomputed cheaply) |
| `pr` (iter 0) | Publisher | — |

### 4.2 Failure classification

| Class | Examples | Handling |
|---|---|---|
| Terminal (no retry) | QA failed after max iterations, policy violation, budget/call cap exhausted, run timeout, invalid capability, non-retryable provider rejection, GitHub 4xx | Run + task marked failed; sandbox destroyed; tokens revoked; issue commented with reason; **no PR** |
| Transient (retry) | Agent runtime unreachable, provider 5xx/429 after gateway retries, invalid/missing `submit_result` (model off-script), sandbox unavailable, GitHub 5xx | Run stays `running`; River retries with backoff (attempt 1 → 1s, attempt 2 → 16s) and resumes from checkpoints; after `MaxAttempts=3` marked failed with `retry_exhausted` |
| Capacity | Per-repo or global concurrency saturated at worker start | `river.JobSnooze(10s)` — does not consume an attempt |
| Shutdown | Process receives SIGTERM / context cancelled | Worker returns the context error; River rescues the job after its lease; the run resumes |

### 4.3 Recovery from a lost sandbox

If the container dies mid-run (host restart, OOM, manual removal), the resumed attempt detects `Alive == false`, recreates the container from the base tarball, then **replays the write log**: successful `write_file` and `delete_file` rows from `tool_invocations` in chronological order. The workspace converges to the state the crashed attempt had reached, and the engine continues from the next missing checkpoint. Interactive `run_command` side-effects (e.g. a formatter rewriting a file) are not replayed; those files are re-derived by the re-run role or caught by the diff gate.

### 4.4 Idempotency

- Webhook delivery IDs are deduped; an active task per (repo, issue) is enforced by a partial unique index inside an advisory-locked transaction.
- Branch names embed the run ID; `CreatePullRequest` first looks for an existing open PR for that branch and returns it, and tolerates an existing ref, so a retry after a crash cannot open a duplicate PR.
- Sandbox container names embed the run ID; a stale container is force-removed and recreated from scratch rather than trusted.
- Re-running the same issue is possible once the previous task is terminal (e.g. remove and re-add the trigger label).

## 5. Security enforcement points

| Boundary | Enforced by | Mechanism |
|---|---|---|
| GitHub → control plane | `api/webhook.go` | HMAC-SHA256 signature, delivery dedupe, event/action filter, repo allowlist, trigger label, bot rejection, permission check (`AEGIS_MIN_TRIGGER_PERMISSION`), actor hourly rate limit |
| Control plane → Python | `agentclient`, `main.py` | Shared secret header on Go→Python; per-run, per-role HMAC capability token (short TTL, nonce stored, revoked at run end) on Python→Go |
| Python → model | `api/internal.go` → `modelgateway` | Token role must equal request role; run must be active and `running`; structural request validation; budget + call-cap authorisation under row lock; only Go holds the provider key |
| Python → tools | `api/internal.go` → `tools/broker.go` | Signed role claim decides tool permissions (never the request body); path jail; protected paths; allowed paths; size caps; argv allowlist + platform banned binaries; timeout/output caps; sandbox id from the run row, never from the request |
| Control plane → sandbox | `sandbox/docker.go` | Hardened flags above; no host mounts; no network; non-root; read-only root |
| Sandbox → GitHub | by construction | No token, no network, no `.git` remote |
| Diff → PR | `policy/diffgate.go` | Protected paths, allowed paths, max files/lines/bytes, binary rejection, non-empty change requirement; manifest pinned from base SHA, protected from edits |
| Control plane → GitHub | `github` | Interface has no merge/approve/deploy method; regression test scans the package for merge endpoints; PR labels + human-oversight notice |
| Anywhere → logs/audit | `policy/redact.go` | Secret-pattern redaction and truncation on audit payloads, tool arguments, errors and PR metadata |

## 6. How this iterates on the original plan

The starting plan was *Go modular monolith control plane + Python shared agent runtime + PostgreSQL/River + gVisor sandbox*. That skeleton is sound and was kept. The following changes make it simpler to reason about and harder to break:

1. **Python is a stateless cognition service, not the workflow owner.** Originally the Python runtime would run the Architect→Developer→QA loop and own its own state. Now Go owns the state machine; Python is invoked once per role with a goal and returns one validated artifact. Benefits: all state is in Postgres (crash recovery is trivial), role boundaries are enforceable by Go (a token is bound to one role), budgets and turn caps are enforced on both sides, and Python holds nothing worth stealing.
2. **One structured-output mechanism: `submit_result` as a tool call.** Instead of provider-specific JSON modes or brittle text parsing, every role ends by calling a `submit_result` tool whose arguments are validated by a Pydantic schema. Validation errors are fed back to the model as `ERROR[invalid_arguments]` tool results so it can self-correct. This works identically across OpenAI-compatible providers.
3. **The sandbox never receives a GitHub token.** Instead of cloning with credentials inside the sandbox, Go downloads the tarball at the base SHA and streams files into a tmpfs workspace. This removes the token-leak problem, removes `.git` history from the agent, and is what makes `--network=none` viable for the clone step.
4. **Manifest pinned at ingest, stored on the run, always protected.** The `aegisforge.yaml` is read via the GitHub contents API at the base SHA (never from the agent workspace), validated with strict unknown-field rejection, and stored on the run row so tool calls and the diff gate use the exact same policy even after a resume. Defaults are deny-by-default for commands.
5. **Event-sourced workspace recovery.** Successful file mutations are recorded in `tool_invocations` and replayed when a sandbox is recreated after a crash. This is what turns "each attempt is isolated" into "crashes are invisible to the user".
6. **Capability tokens bound to run *and* role, minted per invocation, revocable.** The original sketch assumed a runtime trusted to send its own role; now the role is inside the signed token and the request role must match, so a compromised (or confused) runtime cannot escalate from QA to Developer.
7. **The diff gate is the real scope boundary, not the prompt.** Prompt rules ask the agent to stay in scope, but a deterministic post-hoc gate on the actual workspace snapshot (protected paths, allowed paths, limits, binaries) decides whether a PR may exist. A prompt-injected agent that touches `.github/workflows` gets no PR, as tested end-to-end.
8. **Model gateway defaults to OpenRouter (OpenAI-compatible) with a conservative pricing table.** One provider client covers OpenRouter and any compatible endpoint, so adding a vendor is configuration, not code. Unknown models are charged at a deliberately high fallback rate; OpenRouter's reported `usage.cost` is preferred when present. Budget authorisation happens before the call under a row lock and usage is charged even if the caller disconnects.
9. **Merge is removed from the type system, not by convention.** `github.Client` has no merge/approve/deploy method and a Go test asserts neither the interface nor the package source mentions GitHub's merge endpoints.
10. **Per-repo concurrency via Postgres advisory locks.** Ingest serialises per repo/issue and tries to start the run under a repo-scoped advisory lock in `TryStartRun`, closing the check-then-act race between two workers.
11. **Runtime configuration instead of env-only operators.** Repositories and model settings (including the LLM token) can be managed from an embedded admin console. This is safe only because it is backed by a real auth model — bcrypt passwords, hashed revocable session tokens in HttpOnly SameSite=Strict cookies, per-session CSRF tokens, login lockout and security headers — and because secrets are encrypted at rest (AES-256-GCM) and write-only over the API; the gateway is reconfigured atomically under a mutex so no restart is needed. The existing bearer admin token remains for automation, and all admin mutations are audited.

### Language and datastore choices, revisited

| Option considered | Verdict | Why |
|---|---|---|
| **Go control plane** | **Keep** | Single static binary, strong concurrency, pgx, River is native Go with transactional enqueue, easy to embed strict policy code and test it. Rust would be safe but slower to iterate and adds async runtime complexity for no security gain at this scale. TypeScript/Node would share a language with neither runtime and has weaker typing for a security-critical broker. |
| **Python agent runtime** | **Keep, but shrank its role** | The work that benefits from Python is prompt construction, JSON-schema validation and LLM client ergonomics. The work that benefits from Go (state, leases, budgets, policy, concurrency) was moved out of Python. Running the whole agent loop inside Go would remove a network hop and a process, and is a reasonable future consolidation if a Go-native structured-output workflow proves ergonomic — but the separate process makes the "no credentials" boundary physically auditable today, which is worth one HTTP hop. |
| **PostgreSQL + River** | **Keep** | Transactional job enqueue with domain rows, leases, rescue of stuck jobs, retries with exponential backoff, a single datastore to back up. Temporal/Redis would add operational surface for P0. |
| **Docker (runc) → gVisor (`runsc`)** | **Keep, runtime-swappable** | Docker is universal and gives the capability/read-only/tmpfs controls; gVisor is a one-flag upgrade (`AEGIS_SANDBOX_RUNTIME=runsc`) when the host has `runsc` registered. Firecracker/microVM is a possible later backend behind the same `Sandbox` interface. |
| **GitHub App installation tokens vs PAT** | **App preferred, PAT supported** | App tokens are short-lived and scoped to explicitly granted permissions. The token source is abstracted; PAT remains for development. |

## 7. Concurrency and performance

- River queue `runs` runs at most `AEGIS_MAX_CONCURRENT_RUNS` workers, each executing one run end to end.
- Per-repo limit `AEGIS_MAX_CONCURRENT_RUNS_PER_REPO` is enforced at ingest (409/429) and again at start (`TryStartRun` advisory lock) with snooze for races.
- One sandbox container per active run; it is destroyed on success, failure, and (for orphans after a hard crash) by inspecting `aegis-sbx-*` containers.
- Agent turns are bounded per role (architect 16, developer 32, QA 24 by default) and per invocation timeout (10m default); runs time out at 30m by default.
- Tool outputs are capped (40 KB read/search, 100 KB command ceiling) before they reach the model to control token spend; tool result messages are additionally truncated at 48 K characters in Python.

## 8. Observability

- **Audit:** `audit_events` (who/what/when with payloads) + `model_calls` (tokens, cost, latency, finish reason) + `tool_invocations` (tool, args, outcome, exit code, bytes). Query via `GET /api/v1/runs/{id}/audit` or `aegisforge audit -run <id>`.
- **Metrics:** `GET /metrics` exposes run started/succeeded/failed, model calls, model cost micro-dollars, tool calls/denials, webhook received/rejected, agent invocations, uptime.
- **Logs:** structured `slog` (text in dev, JSON otherwise); provider model keys, GitHub tokens and database URLs are never logged.

## 9. Extending

- **New model provider:** implement `modelgateway.Provider` (`Name`, `Complete`) or point `AEGIS_MODEL_PROVIDER=openai` at any compatible base URL and add prices via `AEGIS_PRICING_JSON`.
- **New agent role / stage:** add a role in Python (`roles/`, `prompts/`, artifact model) and a step + artifact kind in the Go engine; bind an allowed tool set in `tools/roleTools`; add `MaxTurns*` config.
- **New tool:** add broker validation/execution in `tools/`, a schema in Python `roles/tools.py`, and the role allowlist entry. Everything is still recorded and capability-checked.
- **Different sandbox backend:** implement `sandbox.Sandbox` (Create/Alive/Destroy/Seed/Exec/PutFile/GetFile/DeleteFile/List/Snapshot).

## 10. Roadmap

- **Multi-user admin accounts** (currently a single configured admin identity): per-user passwords/SSO, roles (viewer vs operator), session listing and revocation.
- **GitHub App onboarding:** automatic installation → repo allowlist, per-installation tokens, webhook signature per installation.
- **Richer sandbox images / dependency caches:** pre-baked module caches or vendored dependency mirrors so ecosystems beyond stdlib-only builds test offline.
- **Risk-tiered human gates:** e.g. require a maintainer comment approval before a PR for `risk: high` plans.
- **Signed commits / provenance:** sign AegisForge commits (App bot identity + `Signed-off-by`) and attach the policy report as a check run.
- **Audit immutability hardening:** DB roles with INSERT-only grants on `audit_events`, optional hash chaining.
- **Replay completeness:** replay command side-effects by snapshotting workspace deltas per iteration.
- **Native Anthropic/other provider adapters** behind the same `Provider` interface.
