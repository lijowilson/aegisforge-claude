# AegisForge Agent Runtime Protocol (v1)

This document is the **frozen contract** between the Go control plane and the
Python agent runtime. Both sides implement it verbatim; `internal/agentclient`
(Go) and `agent-runtime/aegis_agent` (Python) are its two halves.

```
 +--------------------------+          (1) POST /v1/invoke            +------------------------+
 | Go control plane         | --------------------------------------> | Python agent runtime   |
 |  (trusted, :8081)        | <-------------------------------------- |  (untrusted, :8090)    |
 +--------------------------+    200 {artifact, usage} | error JSON   +------------------------+
        ^                                                                     |
        | (2) model/complete  + tools/execute  (Bearer capability token)      |
        +---------------------------------------------------------------------+
```

The Python runtime owns **no** database handle, **no** model credentials, **no**
GitHub token and **no** host shell. Every model call and every tool call leaves
the runtime as an HTTP request to the Go control plane authenticated with a
per-run capability token. The Go side is the only enforcement point.

## 1. Go -> Python: `POST /v1/invoke`

Headers: `Content-Type: application/json`,
`X-Aegis-Invoke-Secret: <AEGIS_INTERNAL_SECRET>` (shared secret, compared in
constant time by Python).

Request body:

```json
{
  "invocation_id": "uuid",
  "run_id": "uuid",
  "task_id": "uuid",
  "role": "architect | developer | qa",
  "capability_token": "afc1.<base64url payload>.<base64url hmac>",
  "goal": { "...role specific, see below..." },
  "limits": {
    "max_turns": 16,
    "max_tool_calls": 25,
    "timeout_seconds": 900
  }
}
```

`goal.issue` is always:

```json
{"number": 12, "title": "...", "body": "...", "url": "https://...", "repo": "owner/name"}
```

`goal.manifest` is always:

```json
{
  "allowed_commands": [["go", "test"], ["go", "build"]],
  "test_commands": [["go", "test", "./..."]],
  "protected_paths": [".github/**", "aegisforge.yaml"],
  "limits": {"max_files": 10, "max_changed_lines": 400, "max_file_bytes": 524288}
}
```

Role-specific goal fields:

| role        | extra fields                                                                 |
|-------------|------------------------------------------------------------------------------|
| `architect` | `base_sha`                                                                   |
| `developer` | `base_sha`, `plan` (Plan artifact), `iteration` (int >= 1), `qa_feedback` (QAReport or null) |
| `qa`        | `base_sha`, `plan`, `developer_result` (DeveloperResult), `iteration` (int >= 1) |

### 1.1 Artifacts (the `submit_result` tool arguments)

Every role finishes by calling the tool `submit_result` whose arguments are
validated in Python against these schemas.

**Plan** (architect):

```json
{
  "summary": "string, <= 4000 chars",
  "approach": "string markdown, <= 16000 chars",
  "acceptance_criteria": ["string, at least 1 item"],
  "planned_files": ["relative/path", "..."],
  "test_plan": ["string, at least 1 item"],
  "risk": "low | medium | high"
}
```

**DeveloperResult** (developer):

```json
{
  "summary": "string, <= 4000 chars",
  "files_changed": ["relative/path", "..."],
  "notes": "string, <= 4000 chars (may be empty)"
}
```

**QAReport** (qa):

```json
{
  "verdict": "pass | fail",
  "summary": "string, <= 4000 chars",
  "checks": [{"name": "string", "status": "pass | fail | skipped", "details": "string"}],
  "findings": ["string", "..."],
  "tests_run": [{"argv": ["go", "test", "./..."], "exit_code": 0, "summary": "string"}]
}
```

### 1.2 Success response (HTTP 200)

```json
{"artifact": { "...the validated artifact object..." }, "usage": {"turns": 5, "tool_calls": 7}}
```

### 1.3 Error response (non-2xx)

```json
{"error": {"code": "<code>", "message": "human readable", "retryable": false}}
```

| HTTP | code                      | retryable | meaning                                         |
|------|---------------------------|-----------|-------------------------------------------------|
| 400  | `invalid_request`         | false     | malformed invoke body / unknown role            |
| 401  | `invoke_unauthorized`     | false     | bad or missing `X-Aegis-Invoke-Secret`          |
| 402  | `budget_exhausted`        | false     | run budget / model-call cap exhausted           |
| 403  | `capability_invalid`      | false     | capability token rejected by control plane      |
| 422  | `invalid_output`          | false     | model never produced a valid `submit_result`    |
| 422  | `turn_limit_exceeded`     | false     | `limits.max_turns` reached                      |
| 422  | `tool_call_limit_exceeded`| false     | `limits.max_tool_calls` reached                 |
| 503  | `model_unavailable`       | true      | upstream model provider failed after retries    |
| 503  | `infra_error`             | true      | control plane / sandbox temporarily unavailable |
| 504  | `invocation_timeout`      | true      | `limits.timeout_seconds` elapsed                |
| 500  | `internal`                | true      | unexpected runtime failure                      |

## 2. Python -> Go: `POST {CONTROL_PLANE}/internal/v1/runs/{run_id}/model/complete`

Header: `Authorization: Bearer <capability_token>`.
Body:

```json
{
  "role": "architect | developer | qa",
  "messages": [
    {"role": "system", "content": "..."},
    {"role": "user", "content": "..."},
    {"role": "assistant", "content": "optional text",
     "tool_calls": [{"id": "call_1", "name": "read_file", "arguments": {"path": "README.md"}}]},
    {"role": "tool", "tool_call_id": "call_1", "name": "read_file", "content": "..."}
  ],
  "tools": [
    {"name": "read_file", "description": "...", "parameters": {"type": "object", "properties": {}, "required": []}}
  ]
}
```

`arguments` in both assistant `tool_calls` and `tools[].parameters` are JSON
objects (never strings). Tool result `content` is always a string.

Response 200:

```json
{
  "id": "mc_...",
  "message": {
    "role": "assistant",
    "content": "optional assistant text (may be empty)",
    "tool_calls": [{"id": "call_1", "name": "read_file", "arguments": {"path": "README.md"}}]
  },
  "finish_reason": "stop | tool_calls | length",
  "usage": {"prompt_tokens": 123, "completion_tokens": 45, "cost_usd": 0.0012}
}
```

Non-2xx error body: `{"error": {"code": "...", "message": "...", "retryable": bool}}`

| HTTP | code                  | retryable | Python maps to                |
|------|-----------------------|-----------|-------------------------------|
| 400  | `invalid_request`     | false     | abort `invalid_output`        |
| 401/403 | `capability_invalid` | false   | abort `capability_invalid`    |
| 402  | `budget_exhausted`    | false     | abort `budget_exhausted`      |
| 429  | `rate_limited`        | true      | abort `model_unavailable`     |
| 503  | `model_unavailable`   | true      | abort `model_unavailable`     |
| 500  | `internal`            | true      | abort `infra_error`           |

## 3. Python -> Go: `POST {CONTROL_PLANE}/internal/v1/runs/{run_id}/tools/execute`

Header: `Authorization: Bearer <capability_token>`.
Body:

```json
{"role": "developer", "tool": "write_file", "arguments": {"path": "calc/calc.go", "content": "..."}}
```

Response 200 (tool executed, or a non-retryable policy/argument error):

```json
{"ok": true, "output": "Wrote 123 bytes to calc/calc.go", "exit_code": 0, "truncated": false}
```

```json
{"ok": false, "error": {"code": "tool_denied", "message": "...", "retryable": false}}
```

`exit_code` is present only for `run_command` (the command ran; a non-zero exit
code is still `ok: true`, the output carries `exit_code: N` on its first line).
Non-retryable error codes returned with HTTP 200: `tool_denied`,
`invalid_arguments`, `not_found`, `path_denied`, `command_not_allowed`,
`too_large`, `protected_path`. Python turns these into a tool result string
`ERROR[<code>]: <message>` that is fed back to the model.

Infrastructure errors (HTTP 403/503, `retryable: true`): `capability_invalid`
(HTTP 403) or `sandbox_unavailable` / `internal` (HTTP 503). Python aborts the
invocation with `capability_invalid` or `infra_error` respectively.

### 3.1 Tool argument schemas

| tool           | arguments                                                         | roles                         |
|----------------|-------------------------------------------------------------------|-------------------------------|
| `list_files`   | `{"path": ".", "max_depth": 3}` (`path` optional, `max_depth` 1..6) | architect, developer, qa      |
| `read_file`    | `{"path": "a/b.go", "start_line": 1, "end_line": 80}` (lines optional) | architect, developer, qa  |
| `search_files` | `{"query": "regex", "path": "."}` (`path` optional)              | architect, developer, qa      |
| `write_file`   | `{"path": "a/b.go", "content": "full file contents"}`             | developer                     |
| `delete_file`  | `{"path": "a/b.go"}`                                              | developer                     |
| `run_command`  | `{"argv": ["go", "test", "./..."], "timeout_seconds": 120}`      | developer, qa                 |
| `submit_result`| artifact object (see 1.1) — **intercepted by Python, never sent to Go** | all                     |

### 3.2 `run_command` output format

```
exit_code: 0
<combined stdout/stderr, truncated to the output cap>
```

If the command was killed by the timeout: `exit_code: 124` and the partial
output. Output cap is 40 000 bytes (Go truncates, sets `truncated: true` and
appends `\n...[output truncated]`).

## 4. Python runtime requirements

* Framework: FastAPI + uvicorn + httpx + pydantic. No database driver, no
  GitHub client, no model SDK and no API keys.
* Environment variables:
  * `AEGIS_INVOKE_SECRET` (required — process exits if unset)
  * `AEGIS_CONTROL_PLANE_URL` (default `http://127.0.0.1:8081`)
  * `AEGIS_AGENT_HOST` (default `127.0.0.1`)
  * `AEGIS_AGENT_PORT` (default `8090`)
  * `AEGIS_HTTP_TIMEOUT_SECONDS` (default `150`)
* Endpoints: `GET /healthz` -> `{"status": "ok"}`; `POST /v1/invoke`.
* Every system prompt **must begin with a line** `AEGIS_ROLE: <role>` — the
  fake model provider used in tests keys its scripted behaviour on it.
* The agent loop per invocation:
  1. Build `messages` (system + user goal) and `tools` (role tools +
     `submit_result`).
  2. Call model/complete. If the assistant message has `tool_calls`:
     * For each `submit_result` call: validate `arguments` against the
       artifact model. On success, finish and return the artifact. On
       validation failure, feed back a tool message
       `ERROR[invalid_arguments]: <validation summary>` so the model can retry
       (counts toward tool calls and turns).
     * For any other tool call: call tools/execute and append a tool message
       with the output (or `ERROR[...]` string for non-retryable errors).
       Abort immediately on retryable infra errors.
     * Append the assistant message (content + tool_calls) before tool results.
     * Enforce `max_turns` (model calls) and `max_tool_calls` (all tool calls
       including `submit_result`).
  3. If the assistant message has no tool calls: append it and add a user
     nudge asking the model to call `submit_result`. After 2 nudges without a
     valid submission, return `invalid_output` (HTTP 422).
* `finish_reason == "length"` with no tool calls counts as a nudge too.
* All calls to the control plane use one `httpx.AsyncClient`; HTTP error
  bodies are parsed as `{"error": {code, message, retryable}}`.
* Concurrency: each `/v1/invoke` is independent (no shared mutable state).

## 5. Capability token

`afc1.<base64url(payload)>.<base64url(hmac_sha256(secret, "afc1."+payload))>`
where `payload` is compact JSON
`{"rid": "<run_id>", "role": "<role>", "nonce": "<hex>", "exp": <unix seconds>}`.
Python **never inspects or verifies** it — it only attaches it verbatim. Go
mints a fresh token for every role invocation (short TTL), stores the nonce in
`run_tokens`, binds the token to one run and one role, revokes all tokens when
the run ends, and on every call verifies the signature, expiry, revocation,
URL/`rid` match and that the request `role` equals the signed `role`.
