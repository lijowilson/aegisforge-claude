#!/usr/bin/env python3
"""Emits SQL that seeds demo history for the Admin console preview.

The UI demo script pipes this into psql after one real end-to-end run has
completed, so the dashboard shows: a real completed run with artifacts and a
PR, several days of historical throughput/spend, and one in-progress run at
the Developer stage (no River job is created for seeded rows, so the worker
leaves them untouched).
"""
import json
import random

rng = random.Random(7342)
out: list[str] = []


def q(s: str) -> str:
    return "'" + s.replace("'", "''") + "'"


def jb(obj) -> str:
    return q(json.dumps(obj)) + "::jsonb"


def ago(hours: float) -> str:
    return f"now() - interval '{hours:.2f} hours'"


REPO = "(SELECT id FROM repos WHERE full_name='fixture/app')"


def new_task_run(issue, title, status, step, requested_by, started_h, duration_h, *, failed_code=None, failed_msg=None, qa=1, pr=False):
    """Emit INSERTs for a task + run; returns (task_expr, run_expr) SQL subqueries."""
    task_status = "pr_opened" if status == "succeeded" else ("failed" if status == "failed" else "running")
    pr_number = 500 + issue
    pr_url = f"https://github.example/fixture/app/pull/{pr_number}" if pr else None
    head = f"{issue:040x}" if pr else None
    run_id = f"(SELECT id FROM runs WHERE task_id=t_id_{issue})"
    out.append(f"""
INSERT INTO tasks (id, repo_id, repo_full_name, issue_number, issue_title, issue_body, issue_url,
                   requested_by, source, base_ref, base_sha, status, status_reason, pr_number, pr_url, head_sha,
                   created_at, updated_at)
VALUES (gen_random_uuid(), {REPO}, 'fixture/app', {issue}, {q(title)}, 'Demo seeded task for the admin console preview.',
        'https://github.example/fixture/app/issues/{issue}', {q(requested_by)}, 'github', 'main',
        '88d5bea90ed18e6ea3b66ec97b5c64ee1c3e3f53', {q(task_status)},
        {q(failed_code or '')}, {pr_number if pr else 'NULL'}, {q(pr_url) if pr_url else 'NULL'}, {q(head) if head else 'NULL'},
        {ago(started_h)}, {ago(max(0.05, started_h - duration_h))});
INSERT INTO runs (id, task_id, status, step, base_sha, budget_usd, spent_usd, max_model_calls, model_calls,
                  prompt_tokens, completion_tokens, qa_iterations, error_code, error_message,
                  started_at, finished_at, created_at)
SELECT gen_random_uuid(), id, {q(status)}, {q(step)}, '88d5bea90ed18e6ea3b66ec97b5c64ee1c3e3f53', 3.0, 0, 60, 0,
       0, 0, {qa}, {q(failed_code) if failed_code else 'NULL'}, {q(failed_msg) if failed_msg else 'NULL'},
       {ago(started_h)}, {ago(max(0.05, started_h - duration_h)) if status != 'running' else 'NULL'}, {ago(started_h)}
FROM tasks WHERE repo_full_name='fixture/app' AND issue_number={issue};
""")
    return run_id


def add_model_calls(issue, role, calls, started_h, unit_cost):
    run_id = f"(SELECT r.id FROM runs r JOIN tasks t ON t.id=r.task_id WHERE t.repo_full_name='fixture/app' AND t.issue_number={issue})"
    for i in range(calls):
        p = rng.randint(600, 2600)
        c = rng.randint(150, 700)
        out.append(f"""
INSERT INTO model_calls (run_id, role, provider, model, request_id, prompt_tokens, completion_tokens, cost_usd, duration_ms, finish_reason, created_at)
VALUES ({run_id}, {q(role)}, 'openrouter', 'anthropic/claude-opus-5-5', 'demo-{issue}-{role}-{i}', {p}, {c},
        {unit_cost:.4f}, {rng.randint(700, 4200)}, 'stop', {ago(max(0.03, started_h - i * 0.01))});
UPDATE runs SET model_calls = model_calls + 1, prompt_tokens = prompt_tokens + {p}, completion_tokens = completion_tokens + {c},
       spent_usd = spent_usd + {unit_cost:.4f}
WHERE id = {run_id};
""")
    # one audit event for the role
    out.append(f"""
INSERT INTO audit_events (run_id, task_id, actor, action, payload, created_at)
SELECT r.id, t.id, {q('agent:' + role)}, {q('agent.completed')},
       {jb({'role': role, 'turns': calls, 'tool_calls': max(1, calls - 1), 'demo': True})}, {ago(max(0.03, started_h - 0.02))}
FROM runs r JOIN tasks t ON t.id=r.task_id WHERE t.repo_full_name='fixture/app' AND t.issue_number={issue};
""")


def add_tools(issue, role, tools, started_h):
    run_id = f"(SELECT r.id FROM runs r JOIN tasks t ON t.id=r.task_id WHERE t.repo_full_name='fixture/app' AND t.issue_number={issue})"
    for i, (tool, args, ok, err, exit_code) in enumerate(tools):
        out.append(f"""
INSERT INTO tool_invocations (run_id, role, tool, arguments, ok, error_code, exit_code, duration_ms, output_bytes, created_at)
VALUES ({run_id}, {q(role)}, {q(tool)}, {jb(args)}, {'true' if ok else 'false'}, {q(err or '')},
        {exit_code if exit_code is not None else 'NULL'}, {rng.randint(5, 420)}, {rng.randint(20, 4000)},
        {ago(max(0.03, started_h - i * 0.008))});
""")


def add_artifact(issue, kind, iteration, content):
    run_id = f"(SELECT r.id FROM runs r JOIN tasks t ON t.id=r.task_id WHERE t.repo_full_name='fixture/app' AND t.issue_number={issue})"
    out.append(f"""
INSERT INTO artifacts (run_id, task_id, kind, iteration, content)
SELECT id, task_id, {q(kind)}, {iteration}, {jb(content)} FROM runs WHERE id = {run_id}
ON CONFLICT (run_id, kind, iteration) DO UPDATE SET content = EXCLUDED.content;
""")


# ---- Historical days (13 days ago .. yesterday) ---------------------------
titles = [
    ("Fix pagination off-by-one in list endpoint",),
    ("Add retry with backoff to price fetch",),
    ("Validate currency codes in checkout",),
    ("Document scoring algorithm in README",),
    ("Return 404 for unknown SKU lookups",),
    ("Add table-driven tests for discounts",),
    ("Handle empty cart totals correctly",),
    ("Add rate-limit headers to search API",),
]
issue_no = 1000
for day in range(13, 0, -1):
    started_today = day * 24 + 2  # hours ago
    count = 1 if day % 5 == 0 else rng.choice([1, 2, 2, 3])
    for k in range(count):
        issue_no += 1
        title = titles[issue_no % len(titles)][0]
        start_h = started_today + k * 1.5 + rng.random() * 0.6
        dur = rng.uniform(0.05, 0.18)  # hours = 3..11 minutes
        failing = (day % 5 == 0) or (k == 2 and day % 3 == 0)
        if failing:
            new_task_run(issue_no, title, "failed", "evaluating", rng.choice(["alice", "bob", "maya"]), start_h, dur,
                         failed_code="policy_violation", failed_msg="calc/calc.go: protected path may not be changed", qa=1)
            out.append(f"""
INSERT INTO audit_events (run_id, task_id, actor, action, payload, created_at)
SELECT r.id, t.id, 'system', 'run.failed', {jb({'code': 'policy_violation', 'demo': True})}, {ago(max(0.05, start_h - dur))}
FROM runs r JOIN tasks t ON t.id=r.task_id WHERE t.repo_full_name='fixture/app' AND t.issue_number={issue_no};
""")
        else:
            new_task_run(issue_no, title, "succeeded", "publishing", rng.choice(["alice", "bob", "maya", "dev"]), start_h, dur, qa=rng.choice([1, 1, 2]), pr=True)
            out.append(f"""
INSERT INTO audit_events (run_id, actor, action, payload, created_at)
SELECT r.id, 'system', 'run.succeeded', {jb({'demo': True, 'pr_number': 500 + issue_no})}, {ago(max(0.05, start_h - dur))}
FROM runs r JOIN tasks t ON t.id=r.task_id WHERE t.repo_full_name='fixture/app' AND t.issue_number={issue_no};
""")
        # model + tool activity (heavier for successful runs)
        calls_a = 2
        calls_d = rng.choice([3, 4]) if not failing else 2
        calls_q = 2 if not failing else 0
        add_model_calls(issue_no, "architect", calls_a, start_h, 0.0061)
        add_model_calls(issue_no, "developer", calls_d, start_h - 0.02, 0.0093)
        if calls_q:
            add_model_calls(issue_no, "qa", calls_q, start_h - 0.04, 0.0052)
        add_tools(issue_no, "architect", [
            ("list_files", {"path": ".", "max_depth": 2}, True, "", None),
            ("read_file", {"path": "calc/calc.go"}, True, "", None),
        ], max(0.05, start_h - 0.01))
        dev_tools = [
            ("read_file", {"path": "calc/calc.go"}, True, "", None),
            ("write_file", {"path": "calc/calc.go"}, True, "", None),
            ("write_file", {"path": "calc/calc_test.go"}, True, "", None),
            ("run_command", {"argv": ["go", "test", "./..."]}, True, "", 0),
        ]
        if failing:
            dev_tools.append(("write_file", {"path": ".github/workflows/ci.yml"}, False, "protected_path", None))
        add_tools(issue_no, "developer", dev_tools, max(0.05, start_h - 0.03))
        if calls_q:
            add_tools(issue_no, "qa", [
                ("run_command", {"argv": ["go", "test", "./..."]}, True, "", 0),
                ("run_command", {"argv": ["go", "vet", "./..."]}, True, "", 0),
            ], max(0.05, start_h - 0.05))

# ---- Two extra completed runs earlier today (before the real E2E run) -----
for k, (title, requester) in enumerate([("Return 404 for unknown SKU lookups", "maya"), ("Add rate-limit headers to search API", "alice")]):
    issue_no += 1
    start_h = 1.2 + k * 0.8
    new_task_run(issue_no, title, "succeeded", "publishing", requester, start_h, 0.08, qa=1, pr=True)
    add_model_calls(issue_no, "architect", 2, start_h, 0.0061)
    add_model_calls(issue_no, "developer", 4, start_h - 0.02, 0.0093)
    add_model_calls(issue_no, "qa", 2, start_h - 0.04, 0.0052)
    add_tools(issue_no, "developer", [
        ("read_file", {"path": "calc/calc.go"}, True, "", None),
        ("write_file", {"path": "calc/calc.go"}, True, "", None),
        ("run_command", {"argv": ["go", "test", "./..."]}, True, "", 0),
    ], start_h - 0.03)
    add_tools(issue_no, "qa", [("run_command", {"argv": ["go", "test", "./..."]}, True, "", 0)], start_h - 0.05)
    out.append(f"""
INSERT INTO audit_events (run_id, actor, action, payload, created_at)
SELECT r.id, 'system', 'run.succeeded', {jb({'demo': True, 'pr_number': 500 + issue_no})}, {ago(max(0.05, start_h - 0.08))}
FROM runs r JOIN tasks t ON t.id=r.task_id WHERE t.repo_full_name='fixture/app' AND t.issue_number={issue_no};
""")

# ---- One in-progress run, currently at the Developer stage ----------------
ACTIVE = 2077
out.append(f"""
INSERT INTO tasks (id, repo_id, repo_full_name, issue_number, issue_title, issue_body, issue_url,
                   requested_by, source, base_ref, base_sha, status, status_reason, created_at, updated_at)
VALUES (gen_random_uuid(), {REPO}, 'fixture/app', {ACTIVE}, 'Add caching layer to price service',
        'Add a small in-memory cache with TTL to the price lookup and cover expiry with tests.',
        'https://github.example/fixture/app/issues/{ACTIVE}', 'maya', 'github', 'main',
        '88d5bea90ed18e6ea3b66ec97b5c64ee1c3e3f53', 'running', '', now() - interval '150 seconds', now() - interval '5 seconds');
INSERT INTO runs (id, task_id, status, step, base_sha, sandbox_id, budget_usd, spent_usd, max_model_calls, model_calls,
                  prompt_tokens, completion_tokens, qa_iterations, started_at, created_at)
SELECT gen_random_uuid(), id, 'running', 'developing', '88d5bea90ed18e6ea3b66ec97b5c64ee1c3e3f53', gen_random_uuid()::text,
       3.0, 0.1385, 60, 5, 8240, 2140, 0, now() - interval '140 seconds', now() - interval '150 seconds'
FROM tasks WHERE repo_full_name='fixture/app' AND issue_number={ACTIVE};
""")
add_model_calls(ACTIVE, "architect", 2, 0.03, 0.0061)
add_model_calls(ACTIVE, "developer", 3, 0.015, 0.0093)
add_tools(ACTIVE, "architect", [
    ("list_files", {"path": ".", "max_depth": 2}, True, "", None),
    ("search_files", {"query": "func (Add|Subtract)", "path": "."}, True, "", None),
    ("read_file", {"path": "calc/calc.go"}, True, "", None),
], 0.028)
add_tools(ACTIVE, "developer", [
    ("read_file", {"path": "calc/calc.go"}, True, "", None),
    ("read_file", {"path": "calc/calc_test.go"}, True, "", None),
    ("write_file", {"path": "calc/calc.go", "content": "package calc\\n// ...updated..."}, True, "", None),
    ("run_command", {"argv": ["write_file"], "note": "demo"}, False, "command_not_allowed", None),
], 0.012)
add_artifact(ACTIVE, "plan", 0, {
    "summary": "Introduce a tiny TTL cache around price lookups with explicit expiry tests.",
    "approach": "1. Add a `priceCache` type with `Get`/`Set` and a clock injection point.\n2. Wrap `LookupPrice` with the cache and a 60s TTL.\n3. Add table-driven tests for hit, miss and expiry using a fake clock.\n4. Keep the change scoped to `pricing/` and run `go test ./...`.",
    "acceptance_criteria": [
        "Repeated lookups within the TTL are served from memory",
        "Entries expire after the TTL and are recomputed",
        "go test ./... and go vet ./... pass",
    ],
    "planned_files": ["pricing/cache.go", "pricing/cache_test.go", "pricing/lookup.go"],
    "test_plan": ["go test ./...", "go vet ./..."],
    "risk": "low",
})
out.append(f"""
INSERT INTO audit_events (run_id, task_id, actor, action, payload, created_at)
SELECT r.id, t.id, 'human:maya', 'task.created', {jb({'repo': 'fixture/app', 'issue': ACTIVE, 'source': 'github', 'demo': True})}, now() - interval '150 seconds'
FROM runs r JOIN tasks t ON t.id=r.task_id WHERE t.repo_full_name='fixture/app' AND t.issue_number={ACTIVE};
INSERT INTO audit_events (run_id, task_id, actor, action, payload, created_at)
SELECT r.id, t.id, 'system', 'run.started', {jb({'attempt': 1})}, now() - interval '140 seconds'
FROM runs r JOIN tasks t ON t.id=r.task_id WHERE t.repo_full_name='fixture/app' AND t.issue_number={ACTIVE};
INSERT INTO audit_events (run_id, task_id, actor, action, payload, created_at)
SELECT r.id, t.id, 'system', 'sandbox.ready', {jb({'runtime': '', 'files': 5, 'replayed_writes': 0})}, now() - interval '138 seconds'
FROM runs r JOIN tasks t ON t.id=r.task_id WHERE t.repo_full_name='fixture/app' AND t.issue_number={ACTIVE};
INSERT INTO audit_events (run_id, task_id, actor, action, payload, created_at)
SELECT r.id, t.id, 'agent:architect', 'plan.created', {jb({'summary': 'Introduce a tiny TTL cache around price lookups with explicit expiry tests.', 'risk': 'low', 'planned_files': ['pricing/cache.go', 'pricing/cache_test.go', 'pricing/lookup.go']})}, now() - interval '90 seconds'
FROM runs r JOIN tasks t ON t.id=r.task_id WHERE t.repo_full_name='fixture/app' AND t.issue_number={ACTIVE};
""")

print("\n".join(out))
