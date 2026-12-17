"""Tests for the control-plane HTTP client (protocol sections 2 and 3)."""

from __future__ import annotations

import httpx
import pytest

from aegis_agent.control_plane import ControlPlane
from aegis_agent.protocol import (
    AgentError,
    ChatMessage,
    ModelCompletionRequest,
    ToolCall,
    ToolExecuteRequest,
    ToolSpec,
)
from tests.helpers import (
    CAPABILITY_TOKEN,
    CONTROL_PLANE_URL,
    RUN_ID,
    FakeControlPlane,
    error_response,
    model_reply,
    tool_call,
    tool_err,
    tool_ok,
)


def _model_request() -> ModelCompletionRequest:
    return ModelCompletionRequest(
        role="architect",
        messages=[
            ChatMessage(role="system", content="sys"),
            ChatMessage(role="user", content="hi"),
        ],
        tools=[
            ToolSpec(
                name="list_files",
                description="d",
                parameters={"type": "object", "properties": {}, "required": []},
            )
        ],
    )


def _tool_request() -> ToolExecuteRequest:
    return ToolExecuteRequest(
        role="developer", tool="write_file", arguments={"path": "a.go", "content": "x"}
    )


async def test_complete_posts_contract_request() -> None:
    fake = FakeControlPlane().script_model(
        model_reply([tool_call("call_1", "list_files", {"path": "."})])
    )
    async with ControlPlane(CONTROL_PLANE_URL, timeout_seconds=5, transport=fake.transport()) as cp:
        response = await cp.complete(CAPABILITY_TOKEN, RUN_ID, _model_request())

    assert response.id == "mc_test_1"
    assert response.finish_reason == "tool_calls"
    assert response.message.tool_calls is not None
    assert response.message.tool_calls[0].arguments == {"path": "."}

    [recorded] = fake.requests
    assert recorded.method == "POST"
    assert recorded.path == f"/internal/v1/runs/{RUN_ID}/model/complete"
    assert recorded.headers["authorization"] == f"Bearer {CAPABILITY_TOKEN}"
    assert recorded.body == {
        "role": "architect",
        "messages": [
            {"role": "system", "content": "sys"},
            {"role": "user", "content": "hi"},
        ],
        "tools": [
            {
                "name": "list_files",
                "description": "d",
                "parameters": {"type": "object", "properties": {}, "required": []},
            }
        ],
    }


async def test_complete_serializes_history_without_null_fields() -> None:
    fake = FakeControlPlane().script_model(model_reply([tool_call("call_2", "submit_result", {"a": 1})]))
    assistant_call = ToolCall(id="call_1", name="read_file", arguments={"path": "a.go"})
    request = ModelCompletionRequest(
        role="developer",
        messages=[
            ChatMessage(role="system", content="sys"),
            ChatMessage(role="user", content="goal"),
            ChatMessage(role="assistant", content="", tool_calls=[assistant_call]),
            ChatMessage(role="tool", tool_call_id="call_1", name="read_file", content="package a"),
        ],
        tools=[],
    )
    async with ControlPlane(CONTROL_PLANE_URL, transport=fake.transport()) as cp:
        await cp.complete(CAPABILITY_TOKEN, RUN_ID, request)

    messages = fake.model_requests[0].body["messages"]
    assert messages[0] == {"role": "system", "content": "sys"}
    assert messages[1] == {"role": "user", "content": "goal"}
    assert messages[2] == {
        "role": "assistant",
        "content": "",
        "tool_calls": [{"id": "call_1", "name": "read_file", "arguments": {"path": "a.go"}}],
    }
    assert messages[3] == {
        "role": "tool",
        "tool_call_id": "call_1",
        "name": "read_file",
        "content": "package a",
    }


@pytest.mark.parametrize(
    ("status", "upstream_code", "expected_code", "expected_http", "expected_retryable"),
    [
        (400, "invalid_request", "invalid_output", 422, False),
        (401, "capability_invalid", "capability_invalid", 403, False),
        (403, "capability_invalid", "capability_invalid", 403, False),
        (402, "budget_exhausted", "budget_exhausted", 402, False),
        (429, "rate_limited", "model_unavailable", 503, True),
        (503, "model_unavailable", "model_unavailable", 503, True),
        (500, "internal", "infra_error", 503, True),
        (502, "bad_gateway", "infra_error", 503, True),
    ],
)
async def test_complete_error_mapping(
    status: int,
    upstream_code: str,
    expected_code: str,
    expected_http: int,
    expected_retryable: bool,
) -> None:
    fake = FakeControlPlane().script_model(
        error_response(status, upstream_code, "upstream says no", retryable=expected_retryable)
    )
    async with ControlPlane(CONTROL_PLANE_URL, transport=fake.transport()) as cp:
        with pytest.raises(AgentError) as excinfo:
            await cp.complete(CAPABILITY_TOKEN, RUN_ID, _model_request())
    error = excinfo.value
    assert error.code == expected_code
    assert error.http_status == expected_http
    assert error.retryable is expected_retryable
    assert "upstream says no" in error.message
    # Python never retries model calls itself.
    assert len(fake.model_requests) == 1


async def test_complete_error_mapping_without_json_body() -> None:
    fake = FakeControlPlane().script_model(httpx.Response(503, text="<html>bad gateway</html>"))
    async with ControlPlane(CONTROL_PLANE_URL, transport=fake.transport()) as cp:
        with pytest.raises(AgentError) as excinfo:
            await cp.complete(CAPABILITY_TOKEN, RUN_ID, _model_request())
    assert excinfo.value.code == "model_unavailable"
    assert excinfo.value.retryable is True


def _raise_connect_error(_record: object) -> httpx.Response:
    raise httpx.ConnectError("connection refused")


async def test_complete_transport_error_maps_to_model_unavailable() -> None:
    fake = FakeControlPlane().script_model(_raise_connect_error)
    async with ControlPlane(CONTROL_PLANE_URL, transport=fake.transport()) as cp:
        with pytest.raises(AgentError) as excinfo:
            await cp.complete(CAPABILITY_TOKEN, RUN_ID, _model_request())
    assert excinfo.value.code == "model_unavailable"
    assert excinfo.value.retryable is True
    assert excinfo.value.http_status == 503


async def test_complete_malformed_200_maps_to_infra_error() -> None:
    fake = FakeControlPlane().script_model(httpx.Response(200, json={"nope": True}))
    async with ControlPlane(CONTROL_PLANE_URL, transport=fake.transport()) as cp:
        with pytest.raises(AgentError) as excinfo:
            await cp.complete(CAPABILITY_TOKEN, RUN_ID, _model_request())
    assert excinfo.value.code == "infra_error"
    assert excinfo.value.retryable is True


async def test_execute_tool_posts_contract_request() -> None:
    fake = FakeControlPlane().script_tool(tool_ok("Wrote 1 bytes to a.go"))
    async with ControlPlane(CONTROL_PLANE_URL, transport=fake.transport()) as cp:
        response = await cp.execute_tool(CAPABILITY_TOKEN, RUN_ID, _tool_request())

    assert response.ok is True
    assert response.output == "Wrote 1 bytes to a.go"
    [recorded] = fake.requests
    assert recorded.method == "POST"
    assert recorded.path == f"/internal/v1/runs/{RUN_ID}/tools/execute"
    assert recorded.headers["authorization"] == f"Bearer {CAPABILITY_TOKEN}"
    assert recorded.body == {
        "role": "developer",
        "tool": "write_file",
        "arguments": {"path": "a.go", "content": "x"},
    }


async def test_execute_tool_parses_run_command_exit_code() -> None:
    fake = FakeControlPlane().script_tool(tool_ok("exit_code: 0\nok\n", exit_code=0))
    async with ControlPlane(CONTROL_PLANE_URL, transport=fake.transport()) as cp:
        response = await cp.execute_tool(CAPABILITY_TOKEN, RUN_ID, _tool_request())
    assert response.ok is True
    assert response.exit_code == 0
    assert response.output.startswith("exit_code: 0")


async def test_execute_tool_returns_non_retryable_error_body() -> None:
    fake = FakeControlPlane().script_tool(tool_err("protected_path", "path is protected"))
    async with ControlPlane(CONTROL_PLANE_URL, transport=fake.transport()) as cp:
        response = await cp.execute_tool(CAPABILITY_TOKEN, RUN_ID, _tool_request())
    assert response.ok is False
    assert response.error is not None
    assert (response.error.code, response.error.message, response.error.retryable) == (
        "protected_path",
        "path is protected",
        False,
    )


@pytest.mark.parametrize(
    ("status", "upstream_code", "expected_code", "expected_http", "expected_retryable"),
    [
        (403, "capability_invalid", "capability_invalid", 403, False),
        (401, "capability_invalid", "capability_invalid", 403, False),
        (503, "sandbox_unavailable", "infra_error", 503, True),
        (500, "internal", "infra_error", 503, True),
        (400, "invalid_request", "infra_error", 503, True),
    ],
)
async def test_execute_tool_error_mapping(
    status: int,
    upstream_code: str,
    expected_code: str,
    expected_http: int,
    expected_retryable: bool,
) -> None:
    fake = FakeControlPlane().script_tool(
        error_response(status, upstream_code, "sandbox down", retryable=expected_retryable)
    )
    async with ControlPlane(CONTROL_PLANE_URL, transport=fake.transport()) as cp:
        with pytest.raises(AgentError) as excinfo:
            await cp.execute_tool(CAPABILITY_TOKEN, RUN_ID, _tool_request())
    error = excinfo.value
    assert (error.code, error.http_status, error.retryable) == (
        expected_code,
        expected_http,
        expected_retryable,
    )
    assert "sandbox down" in error.message


async def test_execute_tool_transport_error_maps_to_infra_error() -> None:
    fake = FakeControlPlane().script_tool(_raise_connect_error)
    async with ControlPlane(CONTROL_PLANE_URL, transport=fake.transport()) as cp:
        with pytest.raises(AgentError) as excinfo:
            await cp.execute_tool(CAPABILITY_TOKEN, RUN_ID, _tool_request())
    assert excinfo.value.code == "infra_error"
    assert excinfo.value.retryable is True
    assert excinfo.value.http_status == 503


async def test_execute_tool_malformed_200_maps_to_infra_error() -> None:
    fake = FakeControlPlane().script_tool(httpx.Response(200, json={"ok": "maybe"}))
    async with ControlPlane(CONTROL_PLANE_URL, transport=fake.transport()) as cp:
        with pytest.raises(AgentError) as excinfo:
            await cp.execute_tool(CAPABILITY_TOKEN, RUN_ID, _tool_request())
    assert excinfo.value.code == "infra_error"


@pytest.mark.parametrize("bad_run_id", ["", "a/b", "../x", "has space", "x" * 129])
async def test_invalid_run_id_is_rejected_before_any_request(bad_run_id: str) -> None:
    fake = FakeControlPlane()
    async with ControlPlane(CONTROL_PLANE_URL, transport=fake.transport()) as cp:
        with pytest.raises(AgentError) as model_exc:
            await cp.complete(CAPABILITY_TOKEN, bad_run_id, _model_request())
        with pytest.raises(AgentError) as tool_exc:
            await cp.execute_tool(CAPABILITY_TOKEN, bad_run_id, _tool_request())
    assert model_exc.value.code == "invalid_request"
    assert tool_exc.value.code == "invalid_request"
    assert fake.requests == []


async def test_from_settings_uses_configured_base_url() -> None:
    from aegis_agent.config import load_settings

    settings = load_settings(
        {"AEGIS_INVOKE_SECRET": "s3cr3t", "AEGIS_CONTROL_PLANE_URL": "http://cp.internal:9999"}
    )
    fake = FakeControlPlane().script_model(model_reply([]))
    async with ControlPlane.from_settings(settings, transport=fake.transport()) as cp:
        await cp.complete(CAPABILITY_TOKEN, RUN_ID, _model_request())
    assert fake.requests[0].path == f"/internal/v1/runs/{RUN_ID}/model/complete"
