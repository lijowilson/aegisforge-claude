"""Tests for the frozen protocol models and error mapping."""

from __future__ import annotations

import pytest
from pydantic import ValidationError

from aegis_agent.protocol import (
    AgentError,
    ArchitectGoal,
    ArtifactEnvelope,
    Check,
    DeveloperGoal,
    DeveloperResult,
    ErrorEnvelope,
    InvokeRequest,
    Issue,
    Limits,
    Manifest,
    ModelCompletionRequest,
    ModelCompletionResponse,
    Plan,
    QAGoal,
    QAReport,
    TestRun,
    ToolCall,
    ToolExecuteRequest,
    ToolExecuteResponse,
)
from tests.helpers import ISSUE, MANIFEST, make_goal, make_invoke_body

ALL_ARTIFACT_MODELS = (Plan, DeveloperResult, QAReport)


def test_issue_fields_exact() -> None:
    issue = Issue.model_validate(ISSUE)
    assert issue.model_dump() == ISSUE
    with pytest.raises(ValidationError):
        Issue.model_validate({**ISSUE, "labels": ["x"]})
    with pytest.raises(ValidationError):
        Issue.model_validate({"number": 1, "title": "t"})


def test_manifest_fields_and_defaults() -> None:
    manifest = Manifest.model_validate(MANIFEST)
    assert manifest.limits.max_files == 10
    assert manifest.test_commands == [["go", "test", "./..."]]
    sparse = Manifest.model_validate({"limits": MANIFEST["limits"]})
    assert sparse.allowed_commands == []
    assert sparse.test_commands == []
    assert sparse.protected_paths == []
    with pytest.raises(ValidationError):
        Manifest.model_validate({**MANIFEST, "extra": 1})
    with pytest.raises(ValidationError):
        Manifest.model_validate({"allowed_commands": []})


def test_limits_validation() -> None:
    limits = Limits.model_validate({"max_turns": 16, "max_tool_calls": 25, "timeout_seconds": 900})
    assert (limits.max_turns, limits.max_tool_calls, limits.timeout_seconds) == (16, 25, 900)
    for bad in (
        {"max_turns": 0, "max_tool_calls": 1, "timeout_seconds": 1},
        {"max_turns": 1, "max_tool_calls": 0, "timeout_seconds": 1},
        {"max_turns": 1, "max_tool_calls": 1, "timeout_seconds": 0},
        {"max_turns": 1, "max_tool_calls": 1},
    ):
        with pytest.raises(ValidationError):
            Limits.model_validate(bad)


def test_invoke_request_accepts_contract_body() -> None:
    req = InvokeRequest.model_validate(make_invoke_body("architect"))
    assert req.role == "architect"
    assert req.run_id == make_invoke_body("architect")["run_id"]


@pytest.mark.parametrize("role", ["architect", "developer", "qa"])
def test_invoke_request_accepts_all_roles(role: str) -> None:
    assert InvokeRequest.model_validate(make_invoke_body(role)).role == role


def test_invoke_request_rejects_unknown_role_and_extra_fields() -> None:
    with pytest.raises(ValidationError):
        InvokeRequest.model_validate({**make_invoke_body("architect"), "role": "manager"})
    with pytest.raises(ValidationError):
        InvokeRequest.model_validate({**make_invoke_body("architect"), "surprise": True})
    with pytest.raises(ValidationError):
        InvokeRequest.model_validate(make_invoke_body("architect", limits={"max_turns": 1}))


def test_role_goals_validate() -> None:
    a = ArchitectGoal.model_validate(make_goal("architect"))
    assert a.base_sha == "abc123def456"
    d = DeveloperGoal.model_validate(make_goal("developer"))
    assert d.iteration == 1 and d.qa_feedback is None
    assert isinstance(d.plan, Plan)
    d2 = DeveloperGoal.model_validate(
        {**make_goal("developer"), "qa_feedback": {"verdict": "fail", "summary": "broken"}}
    )
    assert d2.qa_feedback is not None and d2.qa_feedback.verdict == "fail"
    q = QAGoal.model_validate(make_goal("qa"))
    assert q.developer_result.files_changed == ["calc/calc.go", "calc/calc_test.go"]
    with pytest.raises(ValidationError):
        QAGoal.model_validate(make_goal("architect"))
    with pytest.raises(ValidationError):
        DeveloperGoal.model_validate({**make_goal("developer"), "iteration": 0})


def test_plan_constraints() -> None:
    valid = {
        "summary": "s",
        "approach": "a",
        "acceptance_criteria": ["c"],
        "planned_files": [],
        "test_plan": ["t"],
        "risk": "medium",
    }
    plan = Plan.model_validate(valid)
    assert plan.model_dump() == valid
    bad_cases = [
        {**valid, "summary": "x" * 4001},
        {**valid, "approach": "x" * 16001},
        {**valid, "acceptance_criteria": []},
        {**valid, "test_plan": []},
        {**valid, "risk": "extreme"},
        {**valid, "unexpected": 1},
    ]
    for bad in bad_cases:
        with pytest.raises(ValidationError):
            Plan.model_validate(bad)
    # Boundary lengths are accepted.
    Plan.model_validate({**valid, "summary": "x" * 4000, "approach": "y" * 16000})


def test_developer_result_constraints() -> None:
    result = DeveloperResult.model_validate({"summary": "done", "files_changed": ["a.go"]})
    assert result.notes == ""
    result2 = DeveloperResult.model_validate(
        {"summary": "done", "files_changed": [], "notes": "n" * 4000}
    )
    assert result2.notes == "n" * 4000
    for bad in (
        {"summary": "done"},
        {"files_changed": []},
        {"summary": "s" * 4001, "files_changed": []},
        {"summary": "s", "files_changed": [], "notes": "n" * 4001},
        {"summary": "s", "files_changed": [], "extra": "x"},
    ):
        with pytest.raises(ValidationError):
            DeveloperResult.model_validate(bad)


def test_qa_report_constraints() -> None:
    report = QAReport.model_validate(
        {
            "verdict": "fail",
            "summary": "tests fail",
            "checks": [{"name": "unit", "status": "fail", "details": "TestSubtract failed"}],
            "findings": ["Subtract returns the wrong value"],
            "tests_run": [{"argv": ["go", "test", "./..."], "exit_code": 1, "summary": "failed"}],
        }
    )
    assert report.checks[0].status == "fail"
    assert report.tests_run[0].argv == ["go", "test", "./..."]
    minimal = QAReport.model_validate({"verdict": "pass", "summary": "ok"})
    assert minimal.checks == [] and minimal.findings == [] and minimal.tests_run == []
    with pytest.raises(ValidationError):
        QAReport.model_validate({"verdict": "maybe", "summary": "ok"})
    with pytest.raises(ValidationError):
        QAReport.model_validate({"verdict": "pass", "summary": "x" * 4001})
    with pytest.raises(ValidationError):
        Check.model_validate({"name": "c", "status": "unknown"})
    with pytest.raises(ValidationError):
        Check.model_validate({"name": "c", "status": "pass", "extra": 1})
    with pytest.raises(ValidationError):
        TestRun.model_validate({"argv": [], "exit_code": 0})
    with pytest.raises(ValidationError):
        TestRun.model_validate({"argv": ["go"], "exit_code": 0, "extra": 1})
    with pytest.raises(ValidationError):
        QAReport.model_validate({"verdict": "pass", "summary": "ok", "extra": 1})


@pytest.mark.parametrize("model", ALL_ARTIFACT_MODELS)
def test_artifact_models_forbid_extra_fields(model: type) -> None:
    fields = model.model_fields
    sample = {
        Plan: {
            "summary": "s",
            "approach": "a",
            "acceptance_criteria": ["c"],
            "planned_files": [],
            "test_plan": ["t"],
            "risk": "low",
        },
        DeveloperResult: {"summary": "s", "files_changed": []},
        QAReport: {"verdict": "pass", "summary": "s"},
    }[model]
    assert set(sample) <= set(fields)
    with pytest.raises(ValidationError):
        model.model_validate({**sample, "sneaky": "value"})


def test_model_wire_models() -> None:
    call = ToolCall.model_validate({"id": "call_1", "name": "read_file", "arguments": {"path": "README.md"}})
    assert call.arguments == {"path": "README.md"}
    req = ModelCompletionRequest.model_validate(
        {
            "role": "architect",
            "messages": [
                {"role": "system", "content": "sys"},
                {"role": "user", "content": "usr"},
                {"role": "assistant", "content": "", "tool_calls": [call.model_dump()]},
                {"role": "tool", "tool_call_id": "call_1", "name": "read_file", "content": "hi"},
            ],
            "tools": [
                {
                    "name": "read_file",
                    "description": "d",
                    "parameters": {"type": "object", "properties": {}, "required": []},
                }
            ],
        }
    )
    dumped = req.model_dump(mode="json", exclude_none=True)
    assert dumped["messages"][0] == {"role": "system", "content": "sys"}
    assert dumped["messages"][2]["tool_calls"][0]["arguments"] == {"path": "README.md"}
    with pytest.raises(ValidationError):
        ModelCompletionRequest.model_validate({"role": "wizard", "messages": [{"role": "user", "content": "x"}]})

    resp = ModelCompletionResponse.model_validate(
        {
            "id": "mc_1",
            "message": {"role": "assistant", "content": "", "tool_calls": [call.model_dump()]},
            "finish_reason": "tool_calls",
            "usage": {"prompt_tokens": 1, "completion_tokens": 2, "cost_usd": 0.01},
        }
    )
    assert resp.message.tool_calls is not None
    assert resp.finish_reason == "tool_calls"


def test_tool_execute_models() -> None:
    req = ToolExecuteRequest.model_validate(
        {"role": "developer", "tool": "write_file", "arguments": {"path": "a", "content": "b"}}
    )
    assert req.role == "developer"
    ok = ToolExecuteResponse.model_validate(
        {"ok": True, "output": "Wrote 1 bytes", "exit_code": None, "truncated": False}
    )
    assert ok.ok and ok.error is None
    run_resp = ToolExecuteResponse.model_validate(
        {"ok": True, "output": "exit_code: 0\nok", "exit_code": 0, "truncated": False}
    )
    assert run_resp.exit_code == 0
    err = ToolExecuteResponse.model_validate(
        {"ok": False, "error": {"code": "tool_denied", "message": "no", "retryable": False}}
    )
    assert err.ok is False and err.error is not None and err.error.code == "tool_denied"


def test_artifact_envelope_and_error_envelope_shapes() -> None:
    envelope = ArtifactEnvelope.model_validate(
        {"artifact": {"summary": "s"}, "usage": {"turns": 2, "tool_calls": 3}}
    )
    assert envelope.model_dump() == {
        "artifact": {"summary": "s"},
        "usage": {"turns": 2, "tool_calls": 3},
    }
    error = ErrorEnvelope.model_validate(
        {"error": {"code": "invalid_output", "message": "m", "retryable": False}}
    )
    assert error.error.code == "invalid_output"


@pytest.mark.parametrize(
    ("factory_name", "code", "status", "retryable"),
    [
        ("invalid_request", "invalid_request", 400, False),
        ("invoke_unauthorized", "invoke_unauthorized", 401, False),
        ("budget_exhausted", "budget_exhausted", 402, False),
        ("capability_invalid", "capability_invalid", 403, False),
        ("invalid_output", "invalid_output", 422, False),
        ("turn_limit_exceeded", "turn_limit_exceeded", 422, False),
        ("tool_call_limit_exceeded", "tool_call_limit_exceeded", 422, False),
        ("model_unavailable", "model_unavailable", 503, True),
        ("infra_error", "infra_error", 503, True),
        ("invocation_timeout", "invocation_timeout", 504, True),
        ("internal", "internal", 500, True),
    ],
)
def test_agent_error_factories_match_contract_table(
    factory_name: str, code: str, status: int, retryable: bool
) -> None:
    from aegis_agent import protocol

    error = getattr(protocol, factory_name)("detail")
    assert isinstance(error, AgentError)
    assert (error.code, error.http_status, error.retryable) == (code, status, retryable)
    assert error.to_envelope_body() == {
        "error": {"code": code, "message": "detail", "retryable": retryable}
    }


def test_agent_error_explicit_overrides() -> None:
    error = AgentError("custom", "msg", retryable=False, http_status=418)
    assert (error.code, error.http_status, error.retryable) == ("custom", 418, False)
    assert str(error) == "custom: msg"
