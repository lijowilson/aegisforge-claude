"""Tests for the FastAPI application (``/healthz`` and ``POST /v1/invoke``)."""

from __future__ import annotations

import asyncio
import json
from typing import Any

import httpx
import pytest

from aegis_agent.config import ConfigError, Settings, load_settings
from aegis_agent.main import create_app
from tests.helpers import (
    CAPABILITY_TOKEN,
    DEV_RESULT_DICT,
    INVOKE_SECRET,
    PLAN_DICT,
    QA_REPORT_DICT,
    RUN_ID,
    FakeControlPlane,
    error_response,
    make_goal,
    make_invoke_body,
    model_reply,
    submit_reply,
    tool_call,
    tool_ok,
)

API_FIXTURES: dict[str, tuple[str, dict[str, Any], dict[str, Any]]] = {
    "architect": ("list_files", {"path": "."}, PLAN_DICT),
    "developer": ("read_file", {"path": "calc/calc.go"}, DEV_RESULT_DICT),
    "qa": ("run_command", {"argv": ["go", "test", "./..."]}, QA_REPORT_DICT),
}


def _settings(**overrides: Any) -> Settings:
    env = {
        "AEGIS_INVOKE_SECRET": INVOKE_SECRET,
        "AEGIS_CONTROL_PLANE_URL": "http://control-plane.test",
        "AEGIS_HTTP_TIMEOUT_SECONDS": "10",
    }
    env.update(overrides)
    return load_settings(env)


def _client(
    app: Any, *, secret: str | None = INVOKE_SECRET, send_header: bool = True
) -> httpx.AsyncClient:
    headers = {"X-Aegis-Invoke-Secret": secret} if send_header and secret is not None else {}
    return httpx.AsyncClient(
        transport=httpx.ASGITransport(app=app),
        base_url="http://agent.test",
        headers=headers,
    )


async def test_healthz() -> None:
    app = create_app(settings=_settings())
    async with _client(app) as client:
        response = await client.get("/healthz")
    assert response.status_code == 200
    assert response.json() == {"status": "ok"}


async def test_invoke_rejects_missing_secret() -> None:
    fake = FakeControlPlane()
    app = create_app(settings=_settings(), transport=fake.transport())
    async with _client(app, send_header=False) as client:
        response = await client.post("/v1/invoke", json=make_invoke_body("architect"))
    assert response.status_code == 401
    payload = response.json()
    assert payload["error"]["code"] == "invoke_unauthorized"
    assert payload["error"]["retryable"] is False
    assert payload["error"]["message"]
    assert fake.requests == []


async def test_invoke_rejects_wrong_secret() -> None:
    fake = FakeControlPlane()
    app = create_app(settings=_settings(), transport=fake.transport())
    async with _client(app, secret="definitely-wrong") as client:
        response = await client.post("/v1/invoke", json=make_invoke_body("architect"))
    assert response.status_code == 401
    payload = response.json()
    assert payload["error"]["code"] == "invoke_unauthorized"
    assert INVOKE_SECRET not in response.text
    assert fake.requests == []


@pytest.mark.parametrize("role", ["architect", "developer", "qa"])
async def test_invoke_happy_path_per_role(role: str) -> None:
    tool_name, tool_args, artifact = API_FIXTURES[role]
    fake = FakeControlPlane().script_model(
        model_reply([tool_call("call_1", tool_name, tool_args)]),
        submit_reply(artifact, call_id="call_2"),
    )
    fake.script_tool(tool_ok("tool output"))

    app = create_app(settings=_settings(), transport=fake.transport())
    body = make_invoke_body(role)
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=body)

    assert response.status_code == 200
    payload = response.json()
    assert payload == {"artifact": artifact, "usage": {"turns": 2, "tool_calls": 2}}
    assert len(fake.model_requests) == 2
    assert len(fake.tool_requests) == 1
    first_model = fake.model_requests[0]
    assert first_model.path == f"/internal/v1/runs/{RUN_ID}/model/complete"
    assert first_model.headers["authorization"] == f"Bearer {CAPABILITY_TOKEN}"
    assert first_model.body["role"] == role
    assert fake.tool_requests[0].body["role"] == role
    assert fake.tool_requests[0].body["tool"] == tool_name


async def test_invoke_rejects_bad_json_body() -> None:
    fake = FakeControlPlane()
    app = create_app(settings=_settings(), transport=fake.transport())
    async with _client(app) as client:
        response = await client.post(
            "/v1/invoke", content=b"{not json", headers={"Content-Type": "application/json"}
        )
    assert response.status_code == 400
    assert response.json()["error"]["code"] == "invalid_request"
    assert response.json()["error"]["retryable"] is False
    assert fake.requests == []


async def test_invoke_rejects_non_object_body() -> None:
    fake = FakeControlPlane()
    app = create_app(settings=_settings(), transport=fake.transport())
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=[1, 2, 3])
    assert response.status_code == 400
    assert response.json()["error"]["code"] == "invalid_request"


@pytest.mark.parametrize(
    ("mutate", "needle"),
    [
        (lambda b: b.pop("limits"), "limits"),
        (lambda b: b.update(role="manager"), "role"),
        (lambda b: b.update(surprise=True), "surprise"),
        (lambda b: b.update(limits={"max_turns": 0, "max_tool_calls": 1, "timeout_seconds": 1}), "max_turns"),
        (lambda b: b.pop("capability_token"), "capability_token"),
    ],
)
async def test_invoke_rejects_invalid_request_models(
    mutate: Any, needle: str
) -> None:
    fake = FakeControlPlane()
    app = create_app(settings=_settings(), transport=fake.transport())
    body = make_invoke_body("architect")
    mutate(body)
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=body)
    assert response.status_code == 400
    payload = response.json()
    assert payload["error"]["code"] == "invalid_request"
    assert payload["error"]["retryable"] is False
    assert needle in payload["error"]["message"]
    assert fake.requests == []


async def test_invoke_rejects_unknown_role_with_clear_message() -> None:
    app = create_app(settings=_settings())
    body = {**make_invoke_body("architect"), "role": "manager"}
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=body)
    assert response.status_code == 400
    assert response.json()["error"]["code"] == "invalid_request"


async def test_invoke_rejects_role_mismatched_goal() -> None:
    fake = FakeControlPlane()
    app = create_app(settings=_settings(), transport=fake.transport())
    body = make_invoke_body("qa", goal=make_goal("architect"))
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=body)
    assert response.status_code == 400
    payload = response.json()
    assert payload["error"]["code"] == "invalid_request"
    assert "goal" in payload["error"]["message"]
    assert fake.requests == []


async def test_invoke_maps_model_errors_to_protocol_statuses() -> None:
    fake = FakeControlPlane().script_model(
        error_response(402, "budget_exhausted", "run budget exhausted", retryable=False)
    )
    app = create_app(settings=_settings(), transport=fake.transport())
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=make_invoke_body("architect"))
    assert response.status_code == 402
    payload = response.json()
    assert payload["error"]["code"] == "budget_exhausted"
    assert payload["error"]["retryable"] is False
    assert "run budget exhausted" in payload["error"]["message"]


async def test_invoke_maps_model_unavailable_to_503() -> None:
    fake = FakeControlPlane().script_model(
        error_response(503, "model_unavailable", "provider down", retryable=True)
    )
    app = create_app(settings=_settings(), transport=fake.transport())
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=make_invoke_body("architect"))
    assert response.status_code == 503
    payload = response.json()
    assert payload["error"]["code"] == "model_unavailable"
    assert payload["error"]["retryable"] is True


async def test_invoke_returns_422_invalid_output_when_model_never_submits() -> None:
    fake = FakeControlPlane().script_model(
        model_reply(content="thinking"),
        model_reply(content="still thinking"),
        model_reply(content="nope"),
    )
    app = create_app(settings=_settings(), transport=fake.transport())
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=make_invoke_body("architect"))
    assert response.status_code == 422
    payload = response.json()
    assert payload["error"]["code"] == "invalid_output"
    assert payload["error"]["retryable"] is False


async def test_invoke_returns_422_turn_limit_exceeded() -> None:
    fake = FakeControlPlane()
    fake.script_model(
        model_reply([tool_call("call_1", "list_files", {"path": "."})]),
        model_reply([tool_call("call_2", "list_files", {"path": "."})]),
    )
    fake.default_tool(tool_ok("ok"))
    app = create_app(settings=_settings(), transport=fake.transport())
    body = make_invoke_body(
        "architect", limits={"max_turns": 1, "max_tool_calls": 5, "timeout_seconds": 30}
    )
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=body)
    assert response.status_code == 422
    assert response.json()["error"]["code"] == "turn_limit_exceeded"
    assert len(fake.model_requests) == 1


async def test_invoke_returns_504_on_timeout() -> None:
    async def slow_model(_record: Any) -> httpx.Response:
        await asyncio.sleep(10)
        return httpx.Response(500)  # pragma: no cover - cancelled by the timeout

    fake = FakeControlPlane().script_model(slow_model)
    app = create_app(settings=_settings(), transport=fake.transport())
    body = make_invoke_body(
        "architect", limits={"max_turns": 2, "max_tool_calls": 2, "timeout_seconds": 1}
    )
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=body)
    assert response.status_code == 504
    payload = response.json()
    assert payload["error"]["code"] == "invocation_timeout"
    assert payload["error"]["retryable"] is True
    assert "timeout_seconds=1" in payload["error"]["message"]


async def test_invoke_unexpected_exception_returns_generic_500() -> None:
    def exploding_model(_record: Any) -> httpx.Response:
        raise RuntimeError(f"internal boom with secret {INVOKE_SECRET}")

    fake = FakeControlPlane().script_model(exploding_model)
    app = create_app(settings=_settings(), transport=fake.transport())
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=make_invoke_body("architect"))
    assert response.status_code == 500
    payload = response.json()
    assert payload["error"]["code"] == "internal"
    assert payload["error"]["retryable"] is True
    assert payload["error"]["message"] == "unexpected runtime failure"
    assert INVOKE_SECRET not in response.text
    assert "boom" not in response.text


async def test_invoke_tool_infra_error_returns_503_envelope() -> None:
    fake = FakeControlPlane().script_model(
        model_reply([tool_call("call_1", "list_files", {"path": "."})])
    )
    fake.script_tool(error_response(503, "sandbox_unavailable", "sandbox down", retryable=True))
    app = create_app(settings=_settings(), transport=fake.transport())
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=make_invoke_body("architect"))
    assert response.status_code == 503
    payload = response.json()
    assert payload["error"]["code"] == "infra_error"
    assert payload["error"]["retryable"] is True


async def test_create_app_without_settings_reads_env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("AEGIS_INVOKE_SECRET", "env-secret")
    app = create_app()
    async with _client(app, secret="env-secret") as client:
        assert (await client.get("/healthz")).json() == {"status": "ok"}

    monkeypatch.delenv("AEGIS_INVOKE_SECRET", raising=False)
    with pytest.raises(ConfigError):
        create_app()


async def test_invoke_response_is_json_with_expected_shape() -> None:
    fake = FakeControlPlane().script_model(submit_reply(PLAN_DICT, call_id="call_1"))
    app = create_app(settings=_settings(), transport=fake.transport())
    async with _client(app) as client:
        response = await client.post("/v1/invoke", json=make_invoke_body("architect"))
    assert response.status_code == 200
    assert response.headers["content-type"].startswith("application/json")
    decoded = json.loads(response.text)
    assert set(decoded) == {"artifact", "usage"}
    assert set(decoded["usage"]) == {"turns", "tool_calls"}
