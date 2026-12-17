# AegisForge Security Model

AegisForge runs LLM-driven code changes against real repositories, so the default assumption is that **the model output, the issue text, the repository content and the agent runtime itself are untrusted**. Security is enforced in the Go control plane and the sandbox runtime, not in prompts.

## 1. Assets and guarantees

| Asset | Guarantee |
|---|---|
| Default branch / production | Never written to by AegisForge. The only GitHub writes are: an issue comment, a new `aegisforge/...` branch commit whose parent is the pinned base SHA, a pull request, and labels. Merge, approval, auto-merge and deployment APIs are absent from `github.Client` and asserted absent by a regression test (`TestNoMergeCapability`). |
| Credentials | Model API key, GitHub token/App key, DB URL and capability signing secret exist only in the Go control plane's environment. The Python runtime receives only `AEGIS_INVOKE_SECRET`; the sandbox receives nothing secret. |
| Host | Each attempt runs in a fresh, network-less, read-only, non-root, capability-free container with no host bind mounts and is destroyed at run end. |
| Budget | Every model call is authorised against per-run USD and call-count caps and a daily USD cap before it is sent; usage is charged even if the caller disconnects. |
| Audit | Every trigger decision, agent invocation, model call, tool call, policy evaluation, PR and failure is recorded; payloads are secret-redacted. |
| Admin configuration | Repository allowlist and model-provider/token settings change only through the authenticated admin API (bearer admin token, or session cookie + CSRF). The LLM token is write-only, encrypted at rest with AES-256-GCM, and never returned by any API. Admin mutations are audited. |
| Human oversight | A person with repository write permission must trigger the work, and a person must review and merge the PR. Protected CI must pass on the PR's exact head commit (configure branch protection). |

## 2. Threat model and controls

| Threat | Control | Where |
|---|---|---|
| **Forged or replayed webhooks** | HMAC-SHA256 over the raw body compared in constant time; delivery-ID dedupe table; event/action filter (`issues`: `opened`/`labeled` only) | `api/webhook.go`, `github/webhook.go` |
| **Untrusted trigger** | Repository allowlist (`AEGIS_ALLOWED_REPOS`); trigger label must be present/added; bot actors rejected; actor must hold `AEGIS_MIN_TRIGGER_PERMISSION` (default `write`) per GitHub API; per-actor hourly task limit | `api/webhook.go`, `config`, `workflow/engine.go` |
| **Prompt injection in issue/repo text** ("ignore rules, edit CI, merge, exfiltrate") | Prompts explicitly treat issue/repo/tool output as untrusted data; tool broker denies protected paths and non-allowlisted commands server-side; diff gate rejects any change to protected paths, disallowed paths, binaries, or over-limit diffs **before** a PR can exist; no network in sandbox; no merge capability. Tested: agent attempting `.github/workflows/ci.yml` gets `policy_violation` and no PR | `agent-runtime/aegis_agent/prompts/*`, `tools/broker.go`, `policy/diffgate.go`, engine tests |
| **Compromised or buggy agent runtime** calling arbitrary endpoints | All internal endpoints require an HMAC capability token bound to one run + one role with a short TTL; nonces stored and revocable; run must be active; request role must equal signed role; tool permissions derive from the signed claim; sandbox id comes from the run row, never the request | `api/internal.go`, `policy/token.go`, `store` |
| **Stolen capability token** | Opaque, never logged, short TTL (`AEGIS_TOKEN_TTL`), revoked at run end, single run/role scope, useless for GitHub or DB or LLM directly | `policy/token.go`, `store/run_tokens` |
| **Sandbox escape / lateral movement** | `--network=none`, `--read-only` rootfs, `--user 1000:1000`, `--cap-drop=ALL`, `no-new-privileges`, tmpfs-only writes, pid/memory/CPU/nofile limits, no host mounts, no Docker socket, no tokens. Platform bans shells (`sh`, `bash`, …), network tools (`curl`, `wget`, `nc`, `ssh`, …), `git`, `rm`, `mv`, `dd`, `sudo`, `docker`, `env`, `xargs`, `timeout` even if a manifest lists them. Run under gVisor (`AEGIS_SANDBOX_RUNTIME=runsc`) for syscall-level isolation | `sandbox/docker.go`, `policy/manifest.go` (`bannedBinaries`) |
| **Malicious repository content / tests** | Tests run only inside the sandbox with the same limits; output is capped and returned to the model as untrusted text; protected paths can never be changed; manifest is read from the base commit via the GitHub API, not from the workspace | `workflow/engine.go`, `tools/broker.go`, `policy/diffgate.go` |
| **Path traversal / symlink tricks through tools** | Paths cleaned and jail-checked (no absolute paths, no `..`, no backslashes, no NUL, `.git` denied); writes/deletes to protected or non-allowed paths denied; writes capped at `max_file_bytes`; `write_file` sends full content so symlinks in the repo are not followed by the broker | `policy/path.go`, `tools/broker.go` |
| **Command injection through `run_command`** | No shell is invoked: argv array is executed directly via `docker exec`; allowlist entries are argv **prefixes** (cannot switch binary or subcommand); banned-binary denylist; timeouts clamped to manifest and global caps; output capped | `tools/broker.go`, `sandbox/docker.go` |
| **Secret leakage into logs, audit, PR, or model prompts** | Control plane never sends tokens to the runtime or sandbox; audit payloads, tool args, error messages and PR metadata are pattern-redacted (`gh*_`, `github_pat_`, `sk-*`, `sk-or-v1-*`, `AKIA…`, `xox?-`, JWTs, private-key headers, `token=`/`api_key=` assignments) and truncated | `policy/redact.go`, `audit/audit.go` |
| **Cost abuse / runaway loop** | Per-run budget, per-run model-call cap, daily budget, per-role turn caps and tool-call caps (Python and Go both enforce), invocation timeout, run timeout, `max_tokens` per call, provider retry cap (3 attempts), actor rate limit, per-repo/global concurrency | `modelgateway/gateway.go`, `store/store.go`, `workflow/engine.go`, `agent-runtime` |
| **Differential pricing / unknown model** | Price table per model (USD/MTok) with a deliberately costly fallback (10 / 50) for unknown models; OpenRouter-reported cost preferred when present; optional overrides via `AEGIS_PRICING_JSON` | `modelgateway/pricing.go` |
| **Duplicate or runaway PRs** | Unique active task per (repo, issue) under advisory lock; branch names embed the run ID; `CreatePullRequest` reuses an existing open PR for the branch and tolerates an existing ref; sandbox names embed the run ID and stale containers are recreated, not reused | `store`, `github/client.go`, `sandbox/docker.go` |
| **Stuck jobs / crash loops** | River leases + rescuer; run timeout; terminal-vs-transient classification; `MaxAttempts=3`; budget persists across attempts so retries cannot bypass it | `workflow/engine.go`, `workflow/args.go` |
| **Weak deployment secrets** | `AEGIS_ENV=production` refuses default/short admin token or internal secret, missing webhook secret, or missing model API key | `config/config.go` |
| **Provider refuses / rejects request** | Non-retryable provider errors (bad key, invalid model, safety refusal) end the run cleanly without a PR and without burning retries | `modelgateway/gateway.go`, `api/internal.go` |
| **Admin console brute force / credential stuffing** | bcrypt (cost 12) password verification with constant-time username compare and always-run hash comparison; generic error responses; per `(client IP, username)` lockout after 5 failures in 15 minutes with `Retry-After`; login success/failure/lockout audited (never the password) | `adminauth/auth.go`, `api/auth.go` |
| **Admin session theft / replay** | Opaque 256-bit random token; only its SHA-256 is stored in `admin_sessions`; `HttpOnly` + `SameSite=Strict` (+ `Secure` on TLS / `X-Forwarded-Proto=https`) cookie; 12h absolute and 30m sliding idle expiry; logout revokes; expired/revoked rows cleaned on login | `adminauth/auth.go`, `store/admin.go` |
| **CSRF against the admin console** | Cookie-authenticated state-changing requests (POST/PUT/PATCH/DELETE, including logout) must send the session's CSRF token in `X-Aegis-CSRF`, compared in constant time; `SameSite=Strict` as defence in depth. Bearer-token automation is exempt because browsers never attach that header automatically | `api/auth.go` |
| **XSS in the console** | React auto-escaping only (no `dangerouslySetInnerHTML`, no `eval`); strict `Content-Security-Policy: default-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'`; all assets are same-origin and embedded in the binary (no CDN, inline scripts or third-party fonts); `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, `Permissions-Policy` | `web/`, `api/auth.go` |
| **LLM token leakage from the admin API or database** | Write-only: GET/PUT responses expose only `api_key_configured` and the last 4 characters; the token is encrypted at rest with AES-256-GCM (random nonce per save, authenticated), decrypted only in control-plane memory on startup/save; audit payloads record only `api_key_changed` and last4; never logged | `settings/`, `api/admin.go` |
| **Unauthorised config change** (listen to a repo, redirect model traffic to another endpoint) | Every `/api/v1/repos*`, `/api/v1/settings/model*`, overview and run endpoint requires the admin bearer token or a valid admin session; model base URLs are validated as http(s); admin actions are audited with `admin:<user>`/`admin:token` actor; production refuses default admin password, missing encryption key, or missing admin token | `api/admin.go`, `api/auth.go`, `config/config.go` |

## 3. Human oversight (mandatory)

1. **Trigger is human and privileged.** Only a non-bot GitHub user with at least `write` permission (configurable) on an allowlisted repository can create work, by opening an issue with the trigger label or adding the label.
2. **No autonomous merge.** The GitHub client interface contains no merge, approve, auto-merge, or deploy operation. A unit test reflects over the interface and scans the package source for GitHub's merge endpoints.
3. **The PR announces itself.** Every PR is titled `AegisForge: <issue title>`, labelled `aegisforge`, `ai-generated`, `needs-human-review`, and its body ends with a *Human oversight required* section stating it has not been reviewed, approved, merged or deployed, and that protected CI must pass on the exact head commit.
4. **PR contains only the scoped change.** One commit whose parent is the pinned base SHA, containing exactly the changed files that passed the diff gate. No force-push, no branch protection bypass (the App should not be an admin), no direct writes to the base branch.
5. **Recommended branch protection** (see [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md#branch-protection)): require a pull request and at least one human approval from `CODEOWNERS`, require status checks (including the AegisForge policy check), dismiss stale approvals on push, disallow auto-merge for the bot identity, and do not grant the AegisForge GitHub App admin or bypass rights.

## 4. Admin console security

The console is served from the same origin as the API (no CORS is enabled). Its authentication is independent of the agent system: the Python runtime's capability tokens cannot reach any admin endpoint, and the admin session cannot be used on the internal agent API.

- **Credentials.** One configured admin identity (`AEGIS_ADMIN_USER`, default `admin`) with either `AEGIS_ADMIN_PASSWORD` or a bcrypt `AEGIS_ADMIN_PASSWORD_HASH` (the plaintext is hashed at startup and only the hash is kept in memory). Password verification uses bcrypt cost 12. Outside `AEGIS_ENV=dev`, a password shorter than 12 characters or the dev default `dev-admin-password`, a missing or weak `AEGIS_ADMIN_TOKEN`, a missing `AEGIS_INTERNAL_SECRET`, and a missing `AEGIS_ENCRYPTION_KEY` are startup errors.
- **Sessions.** `POST /api/v1/auth/login` issues a 256-bit random token in the `aegis_session` cookie (`HttpOnly`, `SameSite=Strict`, `Path=/`, `Secure` when TLS or `X-Forwarded-Proto: https`, unless `AEGIS_COOKIE_SECURE` overrides). The database stores only `SHA-256(token)` plus the session's CSRF token, timestamps and revocation marker. Sessions expire absolutely after `AEGIS_SESSION_TTL` (12h) and after `AEGIS_SESSION_IDLE_TIMEOUT` (30m) of inactivity. `GET /api/v1/auth/session` reports `authenticated` and the CSRF token; `POST /api/v1/auth/logout` requires the CSRF header and revokes the session.
- **CSRF.** State-changing requests authenticated by cookie must include `X-Aegis-CSRF` equal to the session's CSRF token. The frontend keeps the CSRF token and the session only in memory/cookie — nothing is stored in `localStorage`.
- **Brute force.** Failed logins are counted per `(client IP, username)` in a bounded in-memory map; after `AEGIS_LOGIN_MAX_ATTEMPTS` (5) failures within `AEGIS_LOGIN_WINDOW` (15m), further attempts for that key return `429` with `Retry-After` until the window expires (even with the correct password). Successful login resets the counter. Behind a reverse proxy, client IPs are taken from the TCP peer address.
- **Response hardening.** All public responses include the CSP and hardening headers listed in the threat table; `/api/*` responses are `Cache-Control: no-store`; hashed `/assets/*` are immutable and the SPA `index.html` is `no-cache`.
- **Encrypted settings.** `PUT /api/v1/settings/model` encrypts a provided API token with AES-256-GCM (`AEGIS_ENCRYPTION_KEY`; in dev derived from `AEGIS_INTERNAL_SECRET`). Only nonce+ciphertext+last4 are stored under `settings.key='model'`. Changing `AEGIS_ENCRYPTION_KEY` makes an existing stored token undecryptable: startup fails with a clear error until the `model` settings row is removed/reset and the token re-entered in the console (`DELETE FROM settings WHERE key='model'`). Keep the key backed up with the database.
- **What the console can do.** Manage the repository allowlist (add/disable/delete; delete is refused while tasks reference the repo), view dashboard analytics and run details/artifacts, and configure model provider/base URL/per-role models/API token. It cannot merge, approve or deploy anything, and it cannot view the stored token or run shell commands.

## 5. Sandbox hardening in detail

Flags applied at `docker create` (`internal/sandbox/docker.go`):

- `--network=none` — no interface, no DNS; exfiltration and dependency downloads are impossible.
- `--read-only` — root filesystem cannot be modified; only `/tmp` and `/workspace` are writable tmpfs mounts (mode 1777).
- `--user=1000:1000` — non-root; the workspace directory is created by uid 1000.
- `--cap-drop=ALL` — no Linux capabilities.
- `--security-opt=no-new-privileges:true` — setuid escalation blocked.
- `--pids-limit`, `--memory` + `--memory-swap` equal (swap disabled), `--cpus`, `--ulimit nofile` — resource limits.
- No `-v`/`--mount` of host paths, no Docker socket, no device passthrough, no service credentials in env. Environment is a fixed allowlist (`HOME=/tmp`, Go cache/proxy settings, `CI=true`, `AEGIS_SANDBOX=1`).
- Commands run through in-container `timeout -s KILL <secs>` so a hung process dies even if the client disconnects; the container is force-removed at finalization.
- gVisor: setting `AEGIS_SANDBOX_RUNTIME=runsc` adds `--runtime=runsc` to every sandbox container. See [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md#gvisor).

The sandbox image (`sandbox/Dockerfile`) is only a toolchain carrier (Go 1.25, Python 3, Node/npm, git, make, bash, tar). Replace it with your organisation's pinned, scanned image if needed. Note that `bash`/`git` exist in the image for legitimate build scripts but the platform denylist prevents the agent from invoking them as top-level commands.

## 6. Operational security requirements

- **The control plane host is privileged.** It can talk to the Docker daemon, the database, GitHub and the model provider. Run it on a dedicated host/VM or a dedicated orchestration namespace; do not co-locate unrelated workloads. Consider a Docker socket proxy that only exposes the subset of container endpoints used (`create`, `start`, `exec`, `inspect`, `rm`, `image` inspect).
- **Keep the internal API private.** `AEGIS_INTERNAL_LISTEN_ADDR` (:8081) must not be exposed to the internet. In Compose it is only on the bridge network. Restrict network access so only the Python runtime can reach it; use TLS/mTLS or a service mesh if the runtime is placed on another host.
- **Terminate TLS in front of the admin console.** Put a reverse proxy in front of `:8080` so the session cookie gets `Secure` (the server sets it automatically when `X-Forwarded-Proto: https` is present, or force it with `AEGIS_COOKIE_SECURE=true`). The admin API and console are not meant to be served over plain internet HTTP.
- **Serve the console on a restricted hostname** if possible (reverse-proxy allowlist / VPN / SSO in front) and never expose `:8081`. There is no CORS, so the console only works same-origin.
- **Encryption key hygiene.** Generate `AEGIS_ENCRYPTION_KEY` with `openssl rand -base64 32`, store it in your secret manager, and back it up with the database. Rotating it invalidates a UI-saved LLM token (the server refuses to start with a clear error until the `model` settings row is reset and the token re-entered).
- **Admin password.** Set a strong `AEGIS_ADMIN_PASSWORD` or a bcrypt `AEGIS_ADMIN_PASSWORD_HASH`; never keep the dev defaults `admin` / `dev-admin-password` outside local development. Keep `AEGIS_ADMIN_TOKEN` in automation secret stores only.
- **Run the Python runtime with no credentials.** Its container in `docker-compose.yml` is read-only, non-root, cap-drop ALL, tmpfs `/tmp`, and its only environment secret is `AEGIS_INVOKE_SECRET`.
- **Database.** Use a dedicated role; in production restrict `audit_events`, `model_calls` and `tool_invocations` to INSERT/SELECT for the application role (no UPDATE/DELETE) to make the trail append-only at the database level. Back up regularly.
- **GitHub credential scope.** Prefer a GitHub App installed only on allowlisted repositories with permissions: Issues (read/write), Contents (read/write), Pull requests (read/write), Metadata (read), and no Administration, Workflows, Actions, Deployments, Environments, or Organization permissions. Subscribe only to the `issues` event. If using a PAT, limit it to the allowlisted repositories with the same scopes.
- **Webhook secret** must be high-entropy; rotate by updating both GitHub and `AEGIS_WEBHOOK_SECRET`.
- **Model key** should be a dedicated key with a spend limit at the provider in addition to AegisForge's daily cap.
- **Rotate** `AEGIS_ADMIN_TOKEN`, `AEGIS_ADMIN_PASSWORD`, `AEGIS_INTERNAL_SECRET` and the model token regularly; rotating the internal secret invalidates all outstanding capability tokens and requires restarting both Go and Python with the new value.

## 7. Known limitations and residual risks

- **Model provider data flow:** issue text, manifests and repository files read by the agent are sent to the configured model provider. Do not enable AegisForge on repositories whose contents may not be sent to that provider. Use a provider with appropriate retention terms.
- **LLM judgement is not a security boundary:** QA approval is an automated review, not a guarantee of correctness; the human reviewer and protected CI remain authoritative.
- **Docker (runc) shares the host kernel.** Hardening reduces blast radius but does not provide kernel-level isolation. For hostile-code threat models run with `AEGIS_SANDBOX_RUNTIME=runsc` (gVisor) or a microVM backend.
- **Control plane container runs as root** in the provided image to access the Docker socket; on a dedicated host, consider a socket proxy and a non-root user in the `docker` group.
- **Append-only audit tables** are append-only by convention; add DB grants/triggers to enforce it.
- **Replay covers file mutations, not command side-effects** (see ARCHITECTURE §4.3).
- **Offline sandbox** means repositories needing network-fetched dependencies cannot run their test suites unless dependencies are vendored or pre-baked into a custom sandbox image. `run_command` failures surface to QA, which will fail the run rather than open an unverified PR.
- **Single-replica assumption:** River supports multiple workers, but `RunWorker` concurrency is coordinated through Postgres advisory locks and `runs` rows; horizontal scale-out is untested.
- **No content signing / SLSA provenance yet** on generated commits; recommended next step (see ARCHITECTURE §10).
- **Prompt-injection detection is not attempted:** the design assumes injection will occur and relies on deterministic controls (jail, allowlist, diff gate, sandbox, no merge).
- **Single admin identity:** the console has one configured admin account shared by operators; there are no per-user accounts, roles (viewer vs operator), MFA or SSO yet (ARCHITECTURE §10). Admin actions are audited with `admin:<username>` / `admin:token`, which is the single identity unless you front the console with your own SSO proxy.
- **Login rate limiting is in-memory per process:** limits reset on restart and are per control-plane instance; protect the login endpoint with an edge rate limit too if it is internet-facing.

## 8. Reporting a vulnerability

Please report suspected vulnerabilities privately to the repository maintainers (GitHub Security Advisory on this repository) rather than opening a public issue. Include reproduction steps and affected components (control plane, agent runtime, sandbox policy).
