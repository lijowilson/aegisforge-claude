"""Shared test helpers: a scripted fake control plane and payload builders.

No network is used anywhere: every outbound httpx call goes through an
``httpx.MockTransport`` backed by :class:`FakeControlPlane`.
"""

from __future__ import annotations

import copy
import inspect
import json
from collections import deque
from dataclasses import dataclass
from typing import Any, Callable, Deque

import httpx

from aegis_agent.agent import run_agent
from aegis_agent.control_plane import ControlPlane
from aegis_agent.protocol import Limits
from aegis_agent.roles import ROLE_SPECS
from aegis_agent.roles.base import RoleSpec

CONTROL_PLANE_URL = "http://control-plane.test"
RUN_ID = "11111111-2222-3333-4444-555555555555"
INVOCATION_ID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
TASK_ID = "99999999-8888-7777-6666-555555555555"
CAPABILITY_TOKEN = "afc1.eyJyaWQiOiJydW4ifQ.c2lnbmF0dXJl"
INVOKE_SECRET = "test-invoke-secret"


@dataclass
class RecordedRequest:
    """One request observed by the fake control plane."""

    method: str
    path: str
    headers: httpx.Headers
    body: Any


Handler = Callable[[RecordedRequest], Any]


class FakeControlPlane:
    """Scriptable stand-in for the Go control plane.

    Responses are queued per endpoint (as ``httpx.Response`` objects or callables
    receiving the :class:`RecordedRequest`). Every request is recorded.
    """

    def __init__(self) -> None:
        self.requests: list[RecordedRequest] = []
        self._model: Deque[Any] = deque()
        self._tool: Deque[Any] = deque()
        self._default_tool: Any = None

    def script_model(self, *responses: Any) -> "FakeControlPlane":
        self._model.extend(responses)
        return self

    def script_tool(self, *responses: Any) -> "FakeControlPlane":
        self._tool.extend(responses)
        return self

    def default_tool(self, response: Any) -> "FakeControlPlane":
        self._default_tool = response
        return self

    async def handler(self, request: httpx.Request) -> httpx.Response:
        body = json.loads(request.content.decode("utf-8")) if request.content else None
        record = RecordedRequest(
            method=request.method, path=request.url.path, headers=request.headers, body=body
        )
        self.requests.append(record)
        if request.url.path.endswith("/model/complete"):
            if not self._model:
                raise AssertionError(f"unexpected model/complete call: {request.url}")
            item = self._model.popleft()
        elif request.url.path.endswith("/tools/execute"):
            if self._tool:
                item = self._tool.popleft()
            elif self._default_tool is not None:
                item = self._default_tool
            else:
                raise AssertionError(f"unexpected tools/execute call: {request.url}")
        else:
            return httpx.Response(
                404,
                json={"error": {"code": "not_found", "message": "no route", "retryable": False}},
            )
        if callable(item):
            item = item(record)
            if inspect.isawaitable(item):
                item = await item
        return item

    def transport(self) -> httpx.MockTransport:
        return httpx.MockTransport(self.handler)

    @property
    def model_requests(self) -> list[RecordedRequest]:
        return [r for r in self.requests if r.path.endswith("/model/complete")]

    @property
    def tool_requests(self) -> list[RecordedRequest]:
        return [r for r in self.requests if r.path.endswith("/tools/execute")]


# ---------------------------------------------------------------------------
# Response builders
# ---------------------------------------------------------------------------


def tool_call(call_id: str, name: str, arguments: Any) -> dict[str, Any]:
    """Build a tool call object as returned by the model."""
    return {"id": call_id, "name": name, "arguments": arguments}


def model_reply(
    tool_calls: list[dict[str, Any]] | None = None,
    *,
    content: str = "",
    finish_reason: str | None = None,
    response_id: str = "mc_test_1",
) -> httpx.Response:
    """Build a 200 model/complete response."""
    message: dict[str, Any] = {"role": "assistant", "content": content}
    if tool_calls:
        message["tool_calls"] = tool_calls
        finish_reason = finish_reason or "tool_calls"
    else:
        finish_reason = finish_reason or "stop"
    return httpx.Response(
        200,
        json={
            "id": response_id,
            "message": message,
            "finish_reason": finish_reason,
            "usage": {"prompt_tokens": 100, "completion_tokens": 20, "cost_usd": 0.0001},
        },
    )


def submit_reply(
    artifact: dict[str, Any],
    *,
    call_id: str = "call_submit",
    content: str = "",
    extra_calls: list[dict[str, Any]] | None = None,
) -> httpx.Response:
    """Convenience: a model reply calling submit_result with ``artifact``."""
    calls = list(extra_calls or []) + [tool_call(call_id, "submit_result", artifact)]
    return model_reply(calls, content=content)


def tool_ok(output: str, *, exit_code: int | None = None, truncated: bool = False) -> httpx.Response:
    """Build a 200 tools/execute success response."""
    payload: dict[str, Any] = {"ok": True, "output": output, "truncated": truncated}
    if exit_code is not None:
        payload["exit_code"] = exit_code
    return httpx.Response(200, json=payload)


def tool_err(code: str, message: str = "refused", *, retryable: bool = False) -> httpx.Response:
    """Build a 200 tools/execute non-retryable error response (``ok: false``)."""
    return httpx.Response(
        200,
        json={"ok": False, "error": {"code": code, "message": message, "retryable": retryable}},
    )


def error_response(
    status: int, code: str, message: str = "failed", *, retryable: bool = False
) -> httpx.Response:
    """Build a non-2xx protocol error envelope response."""
    return httpx.Response(
        status, json={"error": {"code": code, "message": message, "retryable": retryable}}
    )


# ---------------------------------------------------------------------------
# Goal / invocation builders
# ---------------------------------------------------------------------------

ISSUE: dict[str, Any] = {
    "number": 12,
    "title": "Add Subtract function to calc package",
    "body": "Please add a Subtract(a, b int) int function and a test for it.",
    "url": "https://github.com/owner/name/issues/12",
    "repo": "owner/name",
}

MANIFEST: dict[str, Any] = {
    "allowed_commands": [["go", "test"], ["go", "build"]],
    "test_commands": [["go", "test", "./..."]],
    "protected_paths": [".github/**", "aegisforge.yaml"],
    "limits": {"max_files": 10, "max_changed_lines": 400, "max_file_bytes": 524288},
}

PLAN_DICT: dict[str, Any] = {
    "summary": "Add Subtract to calc with unit tests.",
    "approach": "Add Subtract(a, b int) int to calc/calc.go and a table test in calc/calc_test.go.",
    "acceptance_criteria": ["Subtract(5, 3) == 2", "go test ./... passes"],
    "planned_files": ["calc/calc.go", "calc/calc_test.go"],
    "test_plan": ["Run go test ./..."],
    "risk": "low",
}

DEV_RESULT_DICT: dict[str, Any] = {
    "summary": "Implemented Subtract and added tests.",
    "files_changed": ["calc/calc.go", "calc/calc_test.go"],
    "notes": "Ran go test ./... (exit 0).",
}

QA_REPORT_DICT: dict[str, Any] = {
    "verdict": "pass",
    "summary": "Subtract matches the issue and all tests pass.",
    "checks": [
        {"name": "Subtract(5, 3) == 2", "status": "pass", "details": "Covered by TestSubtract."},
        {"name": "go test ./... passes", "status": "pass", "details": "exit_code 0"},
    ],
    "findings": [],
    "tests_run": [
        {"argv": ["go", "test", "./..."], "exit_code": 0, "summary": "ok owner/name/calc"}
    ],
}

DEFAULT_LIMITS: dict[str, int] = {"max_turns": 8, "max_tool_calls": 10, "timeout_seconds": 60}


def make_goal(role: str, **overrides: Any) -> dict[str, Any]:
    """Build a valid role-specific goal dict."""
    goal: dict[str, Any] = {
        "issue": copy.deepcopy(ISSUE),
        "manifest": copy.deepcopy(MANIFEST),
        "base_sha": "abc123def456",
    }
    if role == "architect":
        pass
    elif role == "developer":
        goal["plan"] = copy.deepcopy(PLAN_DICT)
        goal["iteration"] = 1
        goal["qa_feedback"] = None
    elif role == "qa":
        goal["plan"] = copy.deepcopy(PLAN_DICT)
        goal["developer_result"] = copy.deepcopy(DEV_RESULT_DICT)
        goal["iteration"] = 1
    else:  # pragma: no cover - defensive
        raise ValueError(f"unknown role {role!r}")
    goal.update(overrides)
    return goal


def make_invoke_body(
    role: str,
    *,
    goal: dict[str, Any] | None = None,
    limits: dict[str, Any] | None = None,
    run_id: str = RUN_ID,
) -> dict[str, Any]:
    """Build a valid POST /v1/invoke request body."""
    return {
        "invocation_id": INVOCATION_ID,
        "run_id": run_id,
        "task_id": TASK_ID,
        "role": role,
        "capability_token": CAPABILITY_TOKEN,
        "goal": goal if goal is not None else make_goal(role),
        "limits": limits if limits is not None else dict(DEFAULT_LIMITS),
    }


async def run_agent_with_fake(
    role: str,
    goal: dict[str, Any] | None = None,
    *,
    model_responses: list[Any] | None = None,
    tool_responses: list[Any] | None = None,
    default_tool: Any = None,
    limits: dict[str, Any] | None = None,
    fake: FakeControlPlane | None = None,
    spec: RoleSpec | None = None,
) -> tuple[Any, FakeControlPlane]:
    """Run the agent loop against a scripted fake control plane."""
    role_spec = spec or ROLE_SPECS[role]
    fake_cp = fake or FakeControlPlane()
    if model_responses:
        fake_cp.script_model(*model_responses)
    if tool_responses:
        fake_cp.script_tool(*tool_responses)
    if default_tool is not None:
        fake_cp.default_tool(default_tool)
    limits_obj = Limits.model_validate(limits if limits is not None else DEFAULT_LIMITS)
    async with ControlPlane(
        CONTROL_PLANE_URL, timeout_seconds=10.0, transport=fake_cp.transport()
    ) as control_plane:
        envelope = await run_agent(
            spec=role_spec,
            goal=goal if goal is not None else make_goal(role),
            limits=limits_obj,
            control_plane=control_plane,
            capability_token=CAPABILITY_TOKEN,
            run_id=RUN_ID,
        )
    return envelope, fake_cp
