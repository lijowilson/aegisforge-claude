"""Tests for the generic agent loop (protocol section 4)."""

from __future__ import annotations

import copy
from typing import Any

import pytest

from aegis_agent.agent import (
    MAX_TOOL_MESSAGE_CHARS,
    NUDGE_MESSAGE,
    SUBMIT_RESULT_TOOL,
    run_agent,
)
from aegis_agent.protocol import AgentError
from aegis_agent.roles import ROLE_SPECS
from tests.helpers import (
    CAPABILITY_TOKEN,
    DEFAULT_LIMITS,
    DEV_RESULT_DICT,
    PLAN_DICT,
    QA_REPORT_DICT,
    RUN_ID,
    FakeControlPlane,
    error_response,
    make_goal,
    model_reply,
    run_agent_with_fake,
    submit_reply,
    tool_call,
    tool_err,
    tool_ok,
)

ROLE_TOOL_FIXTURES: dict[str, dict[str, Any]] = {
    "architect": {
        "tool_name": "list_files",
        "tool_args": {"path": ".", "max_depth": 2},
        "tool_output": "calc/\ncalc/calc.go\ncalc/calc_test.go",
        "artifact": PLAN_DICT,
    },
    "developer": {
        "tool_name": "read_file",
        "tool_args": {"path": "calc/calc.go"},
        "tool_output": "package calc\n\nfunc Add(a, b int) int { return a + b }\n",
        "artifact": DEV_RESULT_DICT,
    },
    "qa": {
        "tool_name": "run_command",
        "tool_args": {"argv": ["go", "test", "./..."]},
        "tool_output": "exit_code: 0\nok  \towner/name/calc\t0.002s\n",
        "artifact": QA_REPORT_DICT,
    },
}


# ---------------------------------------------------------------------------
# Happy paths for each role
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
@pytest.mark.parametrize("role", ["architect", "developer", "qa"])
async def test_happy_path_per_role(role: str) -> None:
    fixture = ROLE_TOOL_FIXTURES[role]
    spec = ROLE_SPECS[role]
    goal = make_goal(role)

    envelope, fake = await run_agent_with_fake(
        role,
        goal,
        model_responses=[
            model_reply(
                [tool_call("call_1", fixture["tool_name"], fixture["tool_args"])],
                content="Working on it.",
            ),
            submit_reply(fixture["artifact"], call_id="call_2"),
        ],
        tool_responses=[tool_ok(fixture["tool_output"])],
    )

    # Returned artifact and usage.
    assert envelope.artifact == fixture["artifact"]
    assert envelope.usage.turns == 2
    assert envelope.usage.tool_calls == 2

    # Request sequence: model, tool, model (submit_result is never sent to Go).
    assert [r.path for r in fake.requests] == [
        f"/internal/v1/runs/{RUN_ID}/model/complete",
        f"/internal/v1/runs/{RUN_ID}/tools/execute",
        f"/internal/v1/runs/{RUN_ID}/model/complete",
    ]
    assert len(fake.model_requests) == 2
    assert len(fake.tool_requests) == 1

    # --- Outbound model/complete formatting ---
    first_model = fake.model_requests[0]
    assert first_model.method == "POST"
    assert first_model.headers["authorization"] == f"Bearer {CAPABILITY_TOKEN}"
    body = first_model.body
    assert set(body) == {"role", "messages", "tools"}
    assert body["role"] == role
    assert body["messages"] == [
        {"role": "system", "content": spec.system_prompt},
        {"role": "user", "content": spec.build_user_message(goal)},
    ]
    assert body["messages"][0]["content"].startswith(f"AEGIS_ROLE: {role}\n")

    expected_tool_names = [tool.name for tool in spec.tools] + [SUBMIT_RESULT_TOOL]
    assert [tool["name"] for tool in body["tools"]] == expected_tool_names
    for tool in body["tools"]:
        assert tool["parameters"]["type"] == "object"
        assert tool["parameters"]["additionalProperties"] is False
        assert isinstance(tool["description"], str) and tool["description"]
    submit_tool = body["tools"][-1]
    assert submit_tool["name"] == "submit_result"
    assert submit_tool["description"] == (
        "Submit the final structured result for this task. Call this exactly once when finished."
    )
    assert submit_tool["parameters"]["additionalProperties"] is False
    assert set(submit_tool["parameters"]["properties"]) == set(
        spec.artifact_model.model_fields
    )

    # --- Outbound tools/execute formatting ---
    tool_request = fake.tool_requests[0]
    assert tool_request.method == "POST"
    assert tool_request.headers["authorization"] == f"Bearer {CAPABILITY_TOKEN}"
    assert tool_request.body == {
        "role": role,
        "tool": fixture["tool_name"],
        "arguments": fixture["tool_args"],
    }

    # --- Second model call carries the assistant message then the tool result ---
    second_messages = fake.model_requests[1].body["messages"]
    assert [m["role"] for m in second_messages] == ["system", "user", "assistant", "tool"]
    assert second_messages[2] == {
        "role": "assistant",
        "content": "Working on it.",
        "tool_calls": [
            {"id": "call_1", "name": fixture["tool_name"], "arguments": fixture["tool_args"]}
        ],
    }
    assert second_messages[3] == {
        "role": "tool",
        "tool_call_id": "call_1",
        "name": fixture["tool_name"],
        "content": fixture["tool_output"],
    }
    # submit_result never appears in tools/execute.
    assert all(r.body["tool"] != SUBMIT_RESULT_TOOL for r in fake.tool_requests)
    # The tool list is stable across turns.
    assert fake.model_requests[1].body["tools"] == body["tools"]


@pytest.mark.asyncio
async def test_happy_path_for_run_command_carries_exit_code_in_output() -> None:
    envelope, fake = await run_agent_with_fake(
        "qa",
        model_responses=[
            model_reply(
                [tool_call("call_1", "run_command", {"argv": ["go", "test", "./..."]})]
            ),
            submit_reply(QA_REPORT_DICT, call_id="call_2"),
        ],
        tool_responses=[tool_ok("exit_code: 0\nok\n", exit_code=0)],
    )
    assert envelope.artifact == QA_REPORT_DICT
    tool_messages = fake.model_requests[1].body["messages"]
    assert tool_messages[3]["content"] == "exit_code: 0\nok\n"
    assert fake.tool_requests[0].body["arguments"] == {"argv": ["go", "test", "./..."]}


@pytest.mark.asyncio
async def test_developer_result_notes_default_to_empty_string() -> None:
    artifact = {"summary": "Did the thing.", "files_changed": ["calc/calc.go"]}
    envelope, _ = await run_agent_with_fake(
        "developer",
        model_responses=[submit_reply(artifact)],
        limits={"max_turns": 1, "max_tool_calls": 1, "timeout_seconds": 30},
    )
    assert envelope.artifact == {**artifact, "notes": ""}
    assert envelope.usage.turns == 1
    assert envelope.usage.tool_calls == 1


# ---------------------------------------------------------------------------
# submit_result validation feedback
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_submit_result_validation_failure_fed_back_then_retry_succeeds() -> None:
    invalid_plan = {"summary": "x" * 10, "acceptance_criteria": [], "risk": "extreme"}
    envelope, fake = await run_agent_with_fake(
        "architect",
        model_responses=[
            model_reply([tool_call("call_1", "submit_result", invalid_plan)]),
            submit_reply(PLAN_DICT, call_id="call_2"),
        ],
    )

    assert envelope.artifact == PLAN_DICT
    assert envelope.usage.turns == 2
    assert envelope.usage.tool_calls == 2
    # submit_result is intercepted in Python and never reaches the control plane.
    assert fake.tool_requests == []

    second_messages = fake.model_requests[1].body["messages"]
    assert second_messages[2] == {
        "role": "assistant",
        "content": "",
        "tool_calls": [{"id": "call_1", "name": "submit_result", "arguments": invalid_plan}],
    }
    feedback = second_messages[3]
    assert feedback["role"] == "tool"
    assert feedback["tool_call_id"] == "call_1"
    assert feedback["name"] == "submit_result"
    assert feedback["content"].startswith("ERROR[invalid_arguments]: ")
    assert "approach" in feedback["content"]
    assert "test_plan" in feedback["content"]
    assert "risk" in feedback["content"]
    assert len(feedback["content"]) <= 1500 + len("ERROR[invalid_arguments]: ")


@pytest.mark.asyncio
async def test_submit_result_non_object_arguments_fed_back() -> None:
    envelope, fake = await run_agent_with_fake(
        "architect",
        model_responses=[
            model_reply([tool_call("call_1", "submit_result", '{"summary": "oops"}')]),
            submit_reply(PLAN_DICT, call_id="call_2"),
        ],
    )
    assert envelope.artifact == PLAN_DICT
    assert envelope.usage.tool_calls == 2
    assert fake.tool_requests == []
    feedback = fake.model_requests[1].body["messages"][3]
    assert feedback["content"] == "ERROR[invalid_arguments]: arguments must be a JSON object"
    # Echoed assistant tool call arguments must be JSON objects on the wire.
    echoed = fake.model_requests[1].body["messages"][2]["tool_calls"][0]["arguments"]
    assert echoed == {"summary": "oops"}


# ---------------------------------------------------------------------------
# Tool error handling
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_non_retryable_tool_error_fed_back_and_loop_continues() -> None:
    blocked_path = ".github/workflows/ci.yml"
    envelope, fake = await run_agent_with_fake(
        "developer",
        model_responses=[
            model_reply(
                [tool_call("call_1", "write_file", {"path": blocked_path, "content": "x"})]
            ),
            submit_reply(DEV_RESULT_DICT, call_id="call_2"),
        ],
        tool_responses=[tool_err("protected_path", "path matches protected pattern .github/**")],
    )

    assert envelope.artifact == DEV_RESULT_DICT
    assert envelope.usage.turns == 2
    assert envelope.usage.tool_calls == 2
    assert len(fake.tool_requests) == 1
    feedback = fake.model_requests[1].body["messages"][3]
    assert feedback["role"] == "tool"
    assert feedback["tool_call_id"] == "call_1"
    assert feedback["name"] == "write_file"
    assert feedback["content"] == "ERROR[protected_path]: path matches protected pattern .github/**"


@pytest.mark.asyncio
async def test_retryable_tool_http_error_aborts_with_infra_error() -> None:
    fake = FakeControlPlane()
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake(
            "developer",
            model_responses=[
                model_reply([tool_call("call_1", "write_file", {"path": "a.go", "content": "x"})])
            ],
            tool_responses=[
                error_response(503, "sandbox_unavailable", "sandbox down", retryable=True)
            ],
            fake=fake,
        )
    error = excinfo.value
    assert (error.code, error.http_status, error.retryable) == ("infra_error", 503, True)
    assert "sandbox down" in error.message
    assert len(fake.model_requests) == 1
    assert len(fake.tool_requests) == 1


@pytest.mark.asyncio
async def test_tool_http_403_aborts_with_capability_invalid() -> None:
    fake = FakeControlPlane()
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake(
            "architect",
            model_responses=[model_reply([tool_call("call_1", "list_files", {"path": "."})])],
            tool_responses=[
                error_response(403, "capability_invalid", "token revoked", retryable=False)
            ],
            fake=fake,
        )
    error = excinfo.value
    assert (error.code, error.http_status, error.retryable) == ("capability_invalid", 403, False)
    assert len(fake.model_requests) == 1


@pytest.mark.asyncio
async def test_tool_ok_false_with_retryable_error_aborts_as_infra_error() -> None:
    fake = FakeControlPlane()
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake(
            "architect",
            model_responses=[model_reply([tool_call("call_1", "list_files", {"path": "."})])],
            tool_responses=[tool_err("sandbox_unavailable", "try again", retryable=True)],
            fake=fake,
        )
    error = excinfo.value
    assert (error.code, error.http_status, error.retryable) == ("infra_error", 503, True)
    assert len(fake.model_requests) == 1


@pytest.mark.asyncio
async def test_tool_ok_false_capability_invalid_aborts() -> None:
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake(
            "architect",
            model_responses=[model_reply([tool_call("call_1", "list_files", {"path": "."})])],
            tool_responses=[tool_err("capability_invalid", "bad token", retryable=False)],
        )
    assert excinfo.value.code == "capability_invalid"
    assert excinfo.value.http_status == 403


@pytest.mark.asyncio
async def test_unknown_tool_never_reaches_control_plane() -> None:
    envelope, fake = await run_agent_with_fake(
        "architect",  # run_command is not an architect tool
        model_responses=[
            model_reply([tool_call("call_1", "run_command", {"argv": ["rm", "-rf", "/"]})]),
            submit_reply(PLAN_DICT, call_id="call_2"),
        ],
    )
    assert envelope.artifact == PLAN_DICT
    assert envelope.usage.tool_calls == 2
    assert fake.tool_requests == []
    feedback = fake.model_requests[1].body["messages"][3]
    assert feedback["content"] == "ERROR[tool_denied]: unknown tool run_command"
    assert feedback["name"] == "run_command"


@pytest.mark.asyncio
async def test_non_object_tool_arguments_fed_back() -> None:
    envelope, fake = await run_agent_with_fake(
        "architect",
        model_responses=[
            model_reply([tool_call("call_1", "read_file", "calc/calc.go")]),
            submit_reply(PLAN_DICT, call_id="call_2"),
        ],
    )
    assert envelope.artifact == PLAN_DICT
    assert fake.tool_requests == []
    feedback = fake.model_requests[1].body["messages"][3]
    assert feedback["content"] == "ERROR[invalid_arguments]: arguments must be a JSON object"
    assert feedback["tool_call_id"] == "call_1"
    # Echoed arguments are normalized to an object.
    echoed = fake.model_requests[1].body["messages"][2]["tool_calls"][0]["arguments"]
    assert echoed == {}


@pytest.mark.asyncio
async def test_large_tool_output_is_truncated_before_appending() -> None:
    huge_output = "X" * 60_000
    envelope, fake = await run_agent_with_fake(
        "architect",
        model_responses=[
            model_reply([tool_call("call_1", "read_file", {"path": "big.txt"})]),
            submit_reply(PLAN_DICT, call_id="call_2"),
        ],
        tool_responses=[tool_ok(huge_output)],
    )
    assert envelope.artifact == PLAN_DICT
    content = fake.model_requests[1].body["messages"][3]["content"]
    assert content.endswith("\n...[truncated]")
    assert content == "X" * MAX_TOOL_MESSAGE_CHARS + "\n...[truncated]"


# ---------------------------------------------------------------------------
# Model error mapping inside the loop
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("status", "upstream_code", "expected_code", "expected_http", "expected_retryable"),
    [
        (402, "budget_exhausted", "budget_exhausted", 402, False),
        (400, "invalid_request", "invalid_output", 422, False),
        (401, "capability_invalid", "capability_invalid", 403, False),
        (403, "capability_invalid", "capability_invalid", 403, False),
        (429, "rate_limited", "model_unavailable", 503, True),
        (503, "model_unavailable", "model_unavailable", 503, True),
        (500, "internal", "infra_error", 503, True),
    ],
)
async def test_model_error_aborts_invocation(
    status: int,
    upstream_code: str,
    expected_code: str,
    expected_http: int,
    expected_retryable: bool,
) -> None:
    fake = FakeControlPlane()
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake(
            "architect",
            model_responses=[
                error_response(status, upstream_code, "model call failed", retryable=expected_retryable)
            ],
            fake=fake,
        )
    error = excinfo.value
    assert (error.code, error.http_status, error.retryable) == (
        expected_code,
        expected_http,
        expected_retryable,
    )
    assert len(fake.model_requests) == 1


@pytest.mark.asyncio
async def test_budget_exhausted_on_second_turn_aborts_with_402() -> None:
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake(
            "architect",
            model_responses=[
                model_reply([tool_call("call_1", "list_files", {"path": "."})]),
                error_response(402, "budget_exhausted", "run budget exhausted", retryable=False),
            ],
            tool_responses=[tool_ok("README.md")],
        )
    error = excinfo.value
    assert (error.code, error.http_status, error.retryable) == ("budget_exhausted", 402, False)


# ---------------------------------------------------------------------------
# Limits
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_turn_limit_exceeded() -> None:
    fake = FakeControlPlane()
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake(
            "architect",
            model_responses=[
                model_reply([tool_call("call_1", "list_files", {"path": "."})]),
                model_reply([tool_call("call_2", "list_files", {"path": "."})]),
                model_reply([tool_call("call_3", "list_files", {"path": "."})]),  # never reached
            ],
            default_tool=tool_ok("ok"),
            limits={"max_turns": 2, "max_tool_calls": 10, "timeout_seconds": 60},
            fake=fake,
        )
    error = excinfo.value
    assert (error.code, error.http_status, error.retryable) == ("turn_limit_exceeded", 422, False)
    assert len(fake.model_requests) == 2
    assert len(fake.tool_requests) == 2


@pytest.mark.asyncio
async def test_tool_call_limit_exceeded_counts_every_call() -> None:
    fake = FakeControlPlane()
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake(
            "architect",
            model_responses=[
                model_reply(
                    [
                        tool_call("call_1", "list_files", {"path": "."}),
                        tool_call("call_2", "read_file", {"path": "README.md"}),
                    ]
                ),
                model_reply([tool_call("call_3", "list_files", {"path": "."})]),
            ],
            default_tool=tool_ok("ok"),
            limits={"max_turns": 10, "max_tool_calls": 2, "timeout_seconds": 60},
            fake=fake,
        )
    error = excinfo.value
    assert (error.code, error.http_status, error.retryable) == (
        "tool_call_limit_exceeded",
        422,
        False,
    )
    # Two calls executed in turn 1; the third would be the 3rd call and is rejected
    # before any tool request is sent.
    assert len(fake.model_requests) == 2
    assert len(fake.tool_requests) == 2


@pytest.mark.asyncio
async def test_tool_call_limit_counts_failed_validation_attempts() -> None:
    fake = FakeControlPlane()
    invalid_plan = {"summary": "missing fields"}
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake(
            "architect",
            model_responses=[
                model_reply([tool_call("call_1", "submit_result", invalid_plan)]),
                model_reply([tool_call("call_2", "submit_result", invalid_plan)]),
            ],
            limits={"max_turns": 10, "max_tool_calls": 1, "timeout_seconds": 60},
            fake=fake,
        )
    assert excinfo.value.code == "tool_call_limit_exceeded"
    assert len(fake.model_requests) == 2
    assert fake.tool_requests == []


@pytest.mark.asyncio
async def test_single_turn_submission_within_limits_succeeds() -> None:
    envelope, fake = await run_agent_with_fake(
        "architect",
        model_responses=[submit_reply(PLAN_DICT)],
        limits={"max_turns": 1, "max_tool_calls": 1, "timeout_seconds": 30},
    )
    assert envelope.artifact == PLAN_DICT
    assert envelope.usage.turns == 1
    assert envelope.usage.tool_calls == 1
    assert len(fake.model_requests) == 1


@pytest.mark.asyncio
async def test_multiple_tool_calls_in_one_turn_processed_in_order() -> None:
    envelope, fake = await run_agent_with_fake(
        "developer",
        model_responses=[
            model_reply(
                [
                    tool_call("call_1", "read_file", {"path": "calc/calc.go"}),
                    tool_call("call_2", "write_file", {"path": "calc/calc.go", "content": "full"}),
                    tool_call("call_3", "run_command", {"argv": ["go", "test", "./..."]}),
                ]
            ),
            submit_reply(DEV_RESULT_DICT, call_id="call_4"),
        ],
        tool_responses=[
            tool_ok("package calc\n"),
            tool_ok("Wrote 4 bytes to calc/calc.go"),
            tool_ok("exit_code: 0\nok\n", exit_code=0),
        ],
    )
    assert envelope.artifact == DEV_RESULT_DICT
    assert envelope.usage.tool_calls == 4
    assert [r.body["tool"] for r in fake.tool_requests] == [
        "read_file",
        "write_file",
        "run_command",
    ]
    messages = fake.model_requests[1].body["messages"]
    assert [m["role"] for m in messages] == ["system", "user", "assistant", "tool", "tool", "tool"]
    assert [m["tool_call_id"] for m in messages[3:]] == ["call_1", "call_2", "call_3"]
    assert [m["content"] for m in messages[3:]] == [
        "package calc\n",
        "Wrote 4 bytes to calc/calc.go",
        "exit_code: 0\nok\n",
    ]


# ---------------------------------------------------------------------------
# Nudges when the model produces no tool calls
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_no_tool_calls_after_nudges_returns_invalid_output() -> None:
    fake = FakeControlPlane()
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake(
            "architect",
            model_responses=[
                model_reply(content="thinking about it"),
                model_reply(content="still thinking"),
                model_reply(content="never submitting"),
            ],
            fake=fake,
        )
    error = excinfo.value
    assert (error.code, error.http_status, error.retryable) == ("invalid_output", 422, False)
    assert len(fake.model_requests) == 3

    first_followup = fake.model_requests[1].body["messages"]
    assert first_followup[2] == {"role": "assistant", "content": "thinking about it"}
    assert first_followup[3] == {"role": "user", "content": NUDGE_MESSAGE}
    second_followup = fake.model_requests[2].body["messages"]
    assert [m["role"] for m in second_followup] == [
        "system",
        "user",
        "assistant",
        "user",
        "assistant",
        "user",
    ]
    assert second_followup[5] == {"role": "user", "content": NUDGE_MESSAGE}
    assert NUDGE_MESSAGE == "You must finish by calling the submit_result tool with valid arguments."


@pytest.mark.asyncio
async def test_one_nudge_then_submit_succeeds() -> None:
    envelope, fake = await run_agent_with_fake(
        "architect",
        model_responses=[
            model_reply(content="Let me describe the plan."),
            submit_reply(PLAN_DICT, call_id="call_1"),
        ],
    )
    assert envelope.artifact == PLAN_DICT
    assert envelope.usage.turns == 2
    assert envelope.usage.tool_calls == 1
    followup = fake.model_requests[1].body["messages"]
    assert followup[2] == {"role": "assistant", "content": "Let me describe the plan."}
    assert followup[3] == {"role": "user", "content": NUDGE_MESSAGE}


@pytest.mark.asyncio
async def test_two_nudges_then_submit_still_succeeds() -> None:
    envelope, fake = await run_agent_with_fake(
        "architect",
        model_responses=[
            model_reply(content="one"),
            model_reply(content="two"),
            submit_reply(PLAN_DICT, call_id="call_1"),
        ],
    )
    assert envelope.artifact == PLAN_DICT
    assert envelope.usage.turns == 3
    assert len(fake.model_requests) == 3


@pytest.mark.asyncio
async def test_finish_reason_length_with_tool_calls_is_processed_normally() -> None:
    envelope, fake = await run_agent_with_fake(
        "architect",
        model_responses=[
            model_reply(
                [tool_call("call_1", "list_files", {"path": "."})], finish_reason="length"
            ),
            submit_reply(PLAN_DICT, call_id="call_2"),
        ],
        tool_responses=[tool_ok("README.md")],
    )
    assert envelope.artifact == PLAN_DICT
    assert envelope.usage.turns == 2
    assert len(fake.tool_requests) == 1


@pytest.mark.asyncio
async def test_finish_reason_length_without_tool_calls_counts_as_nudge() -> None:
    fake = FakeControlPlane()
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake(
            "architect",
            model_responses=[
                model_reply(content="truncated", finish_reason="length"),
                model_reply(content="truncated", finish_reason="length"),
                model_reply(content="truncated", finish_reason="length"),
            ],
            fake=fake,
        )
    assert excinfo.value.code == "invalid_output"
    assert len(fake.model_requests) == 3
    assert fake.model_requests[1].body["messages"][3]["content"] == NUDGE_MESSAGE


# ---------------------------------------------------------------------------
# Multiple submit_result calls in one assistant message
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_invalid_then_valid_submit_in_same_message_returns_valid_one() -> None:
    invalid_plan = {"summary": "incomplete"}
    other_plan = {**PLAN_DICT, "summary": "second plan wins"}
    envelope, fake = await run_agent_with_fake(
        "architect",
        model_responses=[
            model_reply(
                [
                    tool_call("call_1", "submit_result", invalid_plan),
                    tool_call("call_2", "submit_result", other_plan),
                ]
            )
        ],
    )
    assert envelope.artifact == other_plan
    assert envelope.usage.turns == 1
    assert envelope.usage.tool_calls == 2  # the failed validation counts too
    assert fake.tool_requests == []


@pytest.mark.asyncio
async def test_first_valid_submit_wins_and_rest_are_ignored() -> None:
    first_plan = {**PLAN_DICT, "summary": "first plan wins"}
    second_plan = {**PLAN_DICT, "summary": "second plan loses"}
    envelope, fake = await run_agent_with_fake(
        "architect",
        model_responses=[
            model_reply(
                [
                    tool_call("call_1", "submit_result", first_plan),
                    tool_call("call_2", "submit_result", {"totally": "invalid"}),
                    tool_call("call_3", "list_files", {"path": "."}),
                ]
            )
        ],
    )
    assert envelope.artifact == first_plan
    assert envelope.usage.turns == 1
    assert envelope.usage.tool_calls == 1
    assert fake.tool_requests == []


# ---------------------------------------------------------------------------
# Goal validation
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_invalid_goal_raises_invalid_request_without_model_calls() -> None:
    fake = FakeControlPlane()
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake(
            "architect",
            goal={"issue": {"number": 1}},
            model_responses=[],
            fake=fake,
        )
    error = excinfo.value
    assert (error.code, error.http_status, error.retryable) == ("invalid_request", 400, False)
    assert fake.requests == []


@pytest.mark.asyncio
async def test_role_goal_extra_fields_rejected() -> None:
    goal = make_goal("architect", plan=copy.deepcopy(PLAN_DICT))
    with pytest.raises(AgentError) as excinfo:
        await run_agent_with_fake("architect", goal=goal)
    assert excinfo.value.code == "invalid_request"


@pytest.mark.asyncio
async def test_run_agent_uses_single_control_plane_client() -> None:
    # The loop must not create extra clients or keep mutable state across turns;
    # reusing the same injected client works for both roles/limits.
    fake = FakeControlPlane().script_model(submit_reply(PLAN_DICT, call_id="call_1"))
    from aegis_agent.control_plane import ControlPlane
    from aegis_agent.protocol import Limits

    async with ControlPlane(
        "http://control-plane.test", timeout_seconds=10, transport=fake.transport()
    ) as cp:
        envelope = await run_agent(
            spec=ROLE_SPECS["architect"],
            goal=make_goal("architect"),
            limits=Limits.model_validate(DEFAULT_LIMITS),
            control_plane=cp,
            capability_token=CAPABILITY_TOKEN,
            run_id=RUN_ID,
        )
    assert envelope.artifact == PLAN_DICT
    assert len(fake.model_requests) == 1
