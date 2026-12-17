"""Async HTTP client for the Go control plane (protocol sections 2 and 3).

The runtime never inspects or verifies capability tokens; they are attached
verbatim as ``Authorization: Bearer <token>``. The Go gateway is the only
enforcement point. Python does not retry model calls (the gateway already does).
"""

from __future__ import annotations

import logging
import re
from typing import Any

import httpx
from pydantic import ValidationError

from .config import Settings
from .protocol import (
    AgentError,
    ErrorBody,
    ModelCompletionRequest,
    ModelCompletionResponse,
    ToolExecuteRequest,
    ToolExecuteResponse,
    budget_exhausted,
    capability_invalid,
    infra_error,
    invalid_output,
    invalid_request,
    model_unavailable,
)

logger = logging.getLogger(__name__)

_RUN_ID_RE = re.compile(r"^[A-Za-z0-9._:-]+$")


def _validate_run_id(run_id: str) -> str:
    """Ensure ``run_id`` is safe to interpolate into the request path."""
    if not run_id or len(run_id) > 128 or not _RUN_ID_RE.match(run_id):
        raise invalid_request("run_id is missing or contains unsupported characters")
    return run_id


def _parse_error_body(response: httpx.Response) -> ErrorBody | None:
    """Extract ``{"error": {code, message, retryable}}`` from an error response."""
    try:
        payload: Any = response.json()
    except ValueError:
        return None
    if not isinstance(payload, dict):
        return None
    error = payload.get("error")
    if not isinstance(error, dict):
        return None
    try:
        return ErrorBody.model_validate(error)
    except ValidationError:
        return None


def _describe_error(status: int, response: httpx.Response, body: ErrorBody | None) -> str:
    """Build a short human-readable detail string for an upstream error."""
    if body is not None:
        return f"{body.code}: {body.message}"
    text = (response.text or "").strip()
    if text:
        return f"HTTP {status}: {text[:300]}"
    return f"HTTP {status}"


def _map_model_error(status: int, response: httpx.Response, body: ErrorBody | None) -> AgentError:
    """Map a non-2xx ``model/complete`` response to an AgentError (section 2 table)."""
    detail = _describe_error(status, response, body)
    if status == 400:
        # Contract: 400 invalid_request -> abort invalid_output.
        return invalid_output(f"model gateway rejected the request: {detail}")
    if status in (401, 403):
        return capability_invalid(f"capability token rejected during model completion: {detail}")
    if status == 402:
        return budget_exhausted(f"run budget exhausted: {detail}")
    if status == 429:
        return model_unavailable(f"model provider rate limited: {detail}")
    if status == 503:
        # The gateway reports retryability in the envelope (e.g. a provider
        # rejected the request outright: retrying identical input won't help).
        retryable = True if body is None else body.retryable
        return AgentError(
            "model_unavailable", f"model provider unavailable: {detail}", retryable=retryable
        )
    if status == 500:
        return infra_error(f"control plane internal error during model completion: {detail}")
    return infra_error(f"unexpected control plane response during model completion: {detail}")


def _map_tool_error(status: int, response: httpx.Response, body: ErrorBody | None) -> AgentError:
    """Map a non-2xx ``tools/execute`` response to an AgentError (section 3)."""
    detail = _describe_error(status, response, body)
    if status in (401, 403):
        return capability_invalid(f"capability token rejected during tool execution: {detail}")
    return infra_error(f"tool execution infrastructure error: {detail}")


class ControlPlane:
    """Client for ``/internal/v1/runs/{run_id}/model/complete`` and ``/tools/execute``.

    Use as an async context manager (or call :meth:`aclose`) so the underlying
    ``httpx.AsyncClient`` is closed deterministically. An injectable
    ``httpx.AsyncBaseTransport`` allows tests to run without a network.
    """

    def __init__(
        self,
        base_url: str,
        timeout_seconds: float = 150.0,
        transport: httpx.AsyncBaseTransport | None = None,
    ) -> None:
        self._base_url = base_url.rstrip("/")
        self._timeout = httpx.Timeout(timeout_seconds)
        self._transport = transport
        self._client: httpx.AsyncClient | None = None

    @classmethod
    def from_settings(
        cls, settings: Settings, transport: httpx.AsyncBaseTransport | None = None
    ) -> "ControlPlane":
        """Build a client from resolved runtime settings."""
        return cls(
            base_url=settings.control_plane_url,
            timeout_seconds=settings.http_timeout_seconds,
            transport=transport,
        )

    def _ensure_client(self) -> httpx.AsyncClient:
        if self._client is None:
            self._client = httpx.AsyncClient(
                base_url=self._base_url,
                timeout=self._timeout,
                transport=self._transport,
            )
        return self._client

    async def aclose(self) -> None:
        """Close the underlying HTTP client if it was created."""
        if self._client is not None:
            await self._client.aclose()
            self._client = None

    async def __aenter__(self) -> "ControlPlane":
        self._ensure_client()
        return self

    async def __aexit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        await self.aclose()

    @staticmethod
    def _headers(capability_token: str) -> dict[str, str]:
        return {
            "Authorization": f"Bearer {capability_token}",
            "Content-Type": "application/json",
            "Accept": "application/json",
        }

    async def complete(
        self, capability_token: str, run_id: str, request: ModelCompletionRequest
    ) -> ModelCompletionResponse:
        """POST ``model/complete`` and parse the model response.

        Raises:
            AgentError: mapped per the section 2 table; transport failures map
                to ``model_unavailable`` (retryable).
        """
        safe_run_id = _validate_run_id(run_id)
        url = f"/internal/v1/runs/{safe_run_id}/model/complete"
        body = request.model_dump(mode="json", exclude_none=True)
        client = self._ensure_client()
        try:
            response = await client.post(url, json=body, headers=self._headers(capability_token))
        except httpx.HTTPError as exc:
            raise model_unavailable(
                f"model completion transport error: {exc.__class__.__name__}"
            ) from exc

        if response.status_code != 200:
            raise _map_model_error(
                response.status_code, response, _parse_error_body(response)
            )

        try:
            return ModelCompletionResponse.model_validate(response.json())
        except (ValueError, ValidationError) as exc:
            raise infra_error(
                f"control plane returned a malformed model completion response: {exc.__class__.__name__}"
            ) from exc

    async def execute_tool(
        self, capability_token: str, run_id: str, request: ToolExecuteRequest
    ) -> ToolExecuteResponse:
        """POST ``tools/execute`` and parse the tool result.

        A 200 response may carry ``ok: false`` with a non-retryable tool error;
        that is returned to the caller as-is. HTTP-level failures raise
        ``AgentError`` (403 -> ``capability_invalid``, otherwise ``infra_error``).
        """
        safe_run_id = _validate_run_id(run_id)
        url = f"/internal/v1/runs/{safe_run_id}/tools/execute"
        body = request.model_dump(mode="json", exclude_none=True)
        client = self._ensure_client()
        try:
            response = await client.post(url, json=body, headers=self._headers(capability_token))
        except httpx.HTTPError as exc:
            raise infra_error(
                f"tool execution transport error: {exc.__class__.__name__}"
            ) from exc

        if response.status_code != 200:
            raise _map_tool_error(
                response.status_code, response, _parse_error_body(response)
            )

        try:
            return ToolExecuteResponse.model_validate(response.json())
        except (ValueError, ValidationError) as exc:
            raise infra_error(
                f"control plane returned a malformed tool execution response: {exc.__class__.__name__}"
            ) from exc
