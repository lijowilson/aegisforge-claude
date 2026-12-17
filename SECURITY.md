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

## 3. Human oversight (mandatory)

1. **Trigger is human and privileged.** Only a non-bot GitHub user with at least `write` permission (configurable) on an allowlisted repository can create work, by opening an issue with the trigger label or adding the label.
2. **No autonomous merge.** The GitHub client interface contains no merge, approve, auto-merge, or deploy operation. A unit test reflects over the interface and scans the package source for GitHub's merge endpoints.
3. **The PR announces itself.** Every PR is titled `AegisForge: <issue title>`, labelled `aegisforge`, `ai-generated`, `needs-human-review`, and its body ends with a *Human oversight required* section stating it has not been reviewed, approved, merged or deployed, and that protected CI must pass on the exact head commit.
4. **PR contains only the scoped change.** One commit whose parent is the pinned base SHA, containing exactly the changed files that passed the diff gate. No force-push, no branch protection bypass (the App should not be an admin), no direct writes to the base branch.
5. **Recommended branch protection** (see [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md#branch-protection)): require a pull request and at least one human approval from `CODEOWNERS`, require status checks (including the AegisForge policy check), dismiss stale approvals on push, disallow auto-merge for the bot identity, and do not grant the AegisForge GitHub App admin or bypass rights.

## 4. Sandbox hardening in detail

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

## 5. Operational security requirements

- **The control plane host is privileged.** It can talk to the Docker daemon, the database, GitHub and the model provider. Run it on a dedicated host/VM or a dedicated orchestration namespace; do not co-locate unrelated workloads. Consider a Docker socket proxy that only exposes the subset of container endpoints used (`create`, `start`, `exec`, `inspect`, `rm`, `image` inspect).
- **Keep the internal API private.** `AEGIS_INTERNAL_LISTEN_ADDR` (:8081) must not be exposed to the internet. In Compose it is only on the bridge network. Restrict network access so only the Python runtime can reach it; use TLS/mTLS or a service mesh if the runtime is placed on another host.
- **Run the Python runtime with no credentials.** Its container in `docker-compose.yml` is read-only, non-root, cap-drop ALL, tmpfs `/tmp`, and its only environment secret is `AEGIS_INVOKE_SECRET`.
- **Database.** Use a dedicated role; in production restrict `audit_events`, `model_calls` and `tool_invocations` to INSERT/SELECT for the application role (no UPDATE/DELETE) to make the trail append-only at the database level. Back up regularly.
- **GitHub credential scope.** Prefer a GitHub App installed only on allowlisted repositories with permissions: Issues (read/write), Contents (read/write), Pull requests (read/write), Metadata (read), and no Administration, Workflows, Actions, Deployments, Environments, or Organization permissions. Subscribe only to the `issues` event. If using a PAT, limit it to the allowlisted repositories with the same scopes.
- **Webhook secret** must be high-entropy; rotate by updating both GitHub and `AEGIS_WEBHOOK_SECRET`.
- **Model key** should be a dedicated key with a spend limit at the provider in addition to AegisForge's daily cap.
- **Rotate** `AEGIS_ADMIN_TOKEN` and `AEGIS_INTERNAL_SECRET` regularly; rotating the internal secret invalidates all outstanding capability tokens and requires restarting both Go and Python with the new value.

## 6. Known limitations and residual risks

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

## 7. Reporting a vulnerability

Please report suspected vulnerabilities privately to the repository maintainers (GitHub Security Advisory on this repository) rather than opening a public issue. Include reproduction steps and affected components (control plane, agent runtime, sandbox policy).
