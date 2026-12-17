"""FastAPI application and console entrypoint for the AegisForge agent runtime.

Endpoints (protocol section 4):
    GET  /healthz     -> {"status": "ok"}
    POST /v1/invoke   -> ArtifactEnvelope | ErrorEnvelope
"""

from __future__ import annotations

import asyncio
import hmac
import logging
import sys
from typing import Any

import httpx
import uvicorn
from fastapi import FastAPI, Request
from fastapi.responses import JSONResponse
from pydantic import ValidationError

from . import __version__
from .agent import run_agent
from .config import ConfigError, Settings, load_settings
from .control_plane import ControlPlane
from .protocol import (
    AgentError,
    InvokeRequest,
    internal,
    invalid_request,
    invocation_timeout,
    invoke_unauthorized,
)
from .roles import ROLE_SPECS
from .util import summarize_validation_error

logger = logging.getLogger("aegis_agent")


def _error_response(error: AgentError) -> JSONResponse:
    """Render an AgentError as a protocol error envelope response."""
    return JSONResponse(status_code=error.http_status, content=error.to_envelope_body())


def create_app(
    settings: Settings | None = None,
    transport: httpx.AsyncBaseTransport | None = None,
) -> FastAPI:
    """Build the FastAPI application.

    Args:
        settings: Resolved runtime settings; loaded from the environment when
            omitted.
        transport: Optional httpx transport injected into the control-plane
            client (used by tests to avoid network access).
    """
    resolved = settings if settings is not None else load_settings()
    app = FastAPI(
        title="AegisForge Agent Runtime",
        version=__version__,
        docs_url=None,
        redoc_url=None,
        openapi_url=None,
    )
    app.state.settings = resolved
    app.state.control_plane_transport = transport

    @app.get("/healthz")
    async def healthz() -> dict[str, str]:
        return {"status": "ok"}

    @app.post("/v1/invoke")
    async def invoke(request: Request) -> JSONResponse:
        return await _handle_invoke(request, resolved, transport)

    return app


def _secret_matches(provided: str | None, expected: str) -> bool:
    """Constant-time comparison of the invoke secret header."""
    if not provided:
        return False
    return hmac.compare_digest(provided.encode("utf-8"), expected.encode("utf-8"))


async def _handle_invoke(
    request: Request,
    settings: Settings,
    transport: httpx.AsyncBaseTransport | None,
) -> JSONResponse:
    """Validate and dispatch one ``POST /v1/invoke`` request."""
    provided_secret = request.headers.get("X-Aegis-Invoke-Secret")
    if not _secret_matches(provided_secret, settings.invoke_secret):
        return _error_response(invoke_unauthorized())

    try:
        raw_body: Any = await request.json()
    except Exception:
        return _error_response(invalid_request("request body must be valid JSON"))

    if not isinstance(raw_body, dict):
        return _error_response(invalid_request("request body must be a JSON object"))

    try:
        invoke_request = InvokeRequest.model_validate(raw_body)
    except ValidationError as exc:
        return _error_response(
            invalid_request(f"invalid invoke request: {summarize_validation_error(exc)}")
        )

    spec = ROLE_SPECS.get(invoke_request.role)
    if spec is None:  # pragma: no cover - InvokeRequest already restricts the role literal
        return _error_response(invalid_request(f"unknown role: {invoke_request.role}"))

    try:
        spec.goal_model.model_validate(invoke_request.goal)
    except ValidationError as exc:
        return _error_response(
            invalid_request(
                f"invalid goal for role {invoke_request.role}: {summarize_validation_error(exc)}"
            )
        )

    try:
        async with ControlPlane.from_settings(settings, transport=transport) as control_plane:
            async with asyncio.timeout(invoke_request.limits.timeout_seconds):
                envelope = await run_agent(
                    spec=spec,
                    goal=invoke_request.goal,
                    limits=invoke_request.limits,
                    control_plane=control_plane,
                    capability_token=invoke_request.capability_token,
                    run_id=invoke_request.run_id,
                )
    except AgentError as exc:
        return _error_response(exc)
    except TimeoutError:
        return _error_response(
            invocation_timeout(
                f"invocation exceeded limits.timeout_seconds={invoke_request.limits.timeout_seconds}"
            )
        )
    except Exception:
        # Log the traceback server-side but never leak details or secrets to the caller.
        logger.exception(
            "unexpected failure during invocation %s (run_id=%s)",
            invoke_request.invocation_id,
            invoke_request.run_id,
        )
        return _error_response(internal("unexpected runtime failure"))

    return JSONResponse(status_code=200, content=envelope.model_dump(mode="json"))


def run() -> None:
    """Console entrypoint: load settings (exit 1 on error) and serve with uvicorn."""
    logging.basicConfig(
        level=logging.INFO,
        format="%(asctime)s %(levelname)s %(name)s: %(message)s",
    )
    try:
        settings = load_settings()
    except ConfigError as exc:
        print(f"aegis-agent: configuration error: {exc}", file=sys.stderr)
        raise SystemExit(1) from exc
    app = create_app(settings)
    uvicorn.run(app, host=settings.agent_host, port=settings.agent_port)


if __name__ == "__main__":
    run()
