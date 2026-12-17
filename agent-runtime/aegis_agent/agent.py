"""Generic agent loop implementing section 4 of the protocol contract.

The loop is role-agnostic: it receives a :class:`RoleSpec`, the validated goal
is rendered into the initial user message, and every model/tool interaction is
an HTTP call through the injected :class:`ControlPlane`. No shared mutable
state exists between invocations.
"""

from __future__ import annotations

import json
import logging
from typing import Any

from pydantic import BaseModel, ValidationError

from .control_plane import ControlPlane
from .protocol import (
    AgentError,
    ArtifactEnvelope,
    ChatMessage,
    ErrorBody,
    InvocationUsage,
    Limits,
    ModelCompletionRequest,
    ToolCall,
    ToolExecuteRequest,
    ToolSpec,
    capability_invalid,
    infra_error,
    invalid_output,
    invalid_request,
    tool_call_limit_exceeded,
    turn_limit_exceeded,
)
from .roles.base import RoleSpec
from .util import summarize_validation_error, truncate_text

logger = logging.getLogger(__name__)

SUBMIT_RESULT_TOOL = "submit_result"
SUBMIT_RESULT_DESCRIPTION = (
    "Submit the final structured result for this task. Call this exactly once when finished."
)
NUDGE_MESSAGE = "You must finish by calling the submit_result tool with valid arguments."

#: Defensive cap on any single tool message content sent back to the model.
MAX_TOOL_MESSAGE_CHARS = 48_000
#: Number of nudges after which a model that never calls tools is failed.
MAX_NUDGES = 2
#: Cap on the validation error summary fed back to the model.
MAX_VALIDATION_SUMMARY_CHARS = 1500

INVALID_ARGS_NOT_OBJECT = "ERROR[invalid_arguments]: arguments must be a JSON object"


def _sanitize_schema(node: dict[str, Any]) -> dict[str, Any]:
    """Recursively strip ``title`` noise and force ``additionalProperties: false``."""
    out: dict[str, Any] = {}
    for key, value in node.items():
        if key == "title":
            continue
        if key == "properties" and isinstance(value, dict):
            # Keys here are field names, not schema keywords: never strip those.
            out[key] = {
                name: _sanitize_schema(prop) if isinstance(prop, dict) else prop
                for name, prop in value.items()
            }
        elif key in ("$defs", "definitions") and isinstance(value, dict):
            out[key] = {
                name: _sanitize_schema(sub) if isinstance(sub, dict) else sub
                for name, sub in value.items()
            }
        elif key in ("items", "additionalProperties", "not", "contains") and isinstance(value, dict):
            out[key] = _sanitize_schema(value)
        elif key in ("anyOf", "oneOf", "allOf", "prefixItems") and isinstance(value, list):
            out[key] = [_sanitize_schema(item) if isinstance(item, dict) else item for item in value]
        else:
            out[key] = value
    if out.get("type") == "object" or "properties" in out:
        # Keep a dict-schema additionalProperties (e.g. dict[str, X] fields) intact.
        if not isinstance(out.get("additionalProperties"), dict):
            out["additionalProperties"] = False
    return out


def sanitize_json_schema(schema: dict[str, Any]) -> dict[str, Any]:
    """Return a cleaned copy of a pydantic-generated JSON schema.

    Removes ``title`` annotations and guarantees ``additionalProperties: false``
    on every object schema (top level and nested), matching the artifact models'
    ``extra="forbid"`` behaviour.
    """
    return _sanitize_schema(schema)


def build_submit_result_tool(artifact_model: type[BaseModel]) -> ToolSpec:
    """Build the ``submit_result`` tool spec from an artifact model."""
    schema = sanitize_json_schema(artifact_model.model_json_schema())
    return ToolSpec(
        name=SUBMIT_RESULT_TOOL,
        description=SUBMIT_RESULT_DESCRIPTION,
        parameters=schema,
    )


def _coerce_arguments(raw: Any) -> dict[str, Any]:
    """Normalize model-supplied tool arguments for echoing back on the wire.

    On the wire arguments must always be JSON objects. If the model produced a
    string that looks like a JSON object we recover it; otherwise we echo ``{}``
    while the loop feeds back an ``invalid_arguments`` error to the model.
    """
    if isinstance(raw, dict):
        return raw
    if isinstance(raw, str):
        try:
            parsed = json.loads(raw)
        except ValueError:
            return {}
        if isinstance(parsed, dict):
            return parsed
    return {}


def _tool_message(tool_call_id: str, name: str, content: str) -> ChatMessage:
    """Build a tool result message with defensive truncation."""
    return ChatMessage(
        role="tool",
        tool_call_id=tool_call_id,
        name=name,
        content=truncate_text(content, MAX_TOOL_MESSAGE_CHARS),
    )


def _retryable_tool_error_to_agent_error(error: ErrorBody) -> AgentError:
    """Map a retryable (or capability) tool error to an aborting AgentError."""
    if error.code == "capability_invalid":
        return capability_invalid(f"capability token rejected during tool execution: {error.message}")
    return infra_error(f"tool execution failed with retryable error {error.code}: {error.message}")


async def run_agent(
    *,
    spec: RoleSpec,
    goal: dict[str, Any],
    limits: Limits,
    control_plane: ControlPlane,
    capability_token: str,
    run_id: str,
) -> ArtifactEnvelope:
    """Run the generic tool-calling loop for one invocation.

    Returns the validated artifact and loop usage. Raises :class:`AgentError`
    for every protocol-level failure (limit exhaustion, retryable upstream
    errors, invalid output, ...).
    """
    try:
        user_message = spec.build_user_message(goal)
    except ValidationError as exc:
        raise invalid_request(
            f"invalid goal for role {spec.role}: {summarize_validation_error(exc)}"
        ) from exc

    tools: list[ToolSpec] = [*spec.tools, build_submit_result_tool(spec.artifact_model)]
    allowed_tool_names = frozenset(tool.name for tool in spec.tools)

    messages: list[ChatMessage] = [
        ChatMessage(role="system", content=spec.system_prompt),
        ChatMessage(role="user", content=user_message),
    ]
    turns = 0
    tool_calls_used = 0
    nudges = 0

    while True:
        turns += 1
        if turns > limits.max_turns:
            raise turn_limit_exceeded(
                f"turn limit exceeded: max_turns={limits.max_turns}"
            )

        request = ModelCompletionRequest(role=spec.role, messages=messages, tools=tools)  # type: ignore[arg-type]
        response = await control_plane.complete(capability_token, run_id, request)

        assistant = response.message
        content = assistant.content or ""
        original_calls: list[ToolCall] = list(assistant.tool_calls or [])

        if not original_calls:
            # No tool calls: record the assistant reply and nudge the model.
            messages.append(ChatMessage(role="assistant", content=content))
            nudges += 1
            if nudges > MAX_NUDGES:
                raise invalid_output(
                    "model did not produce a valid submit_result call after "
                    f"{MAX_NUDGES} reminders (finish_reason={response.finish_reason})"
                )
            logger.info(
                "role=%s run_id=%s turn=%d no tool calls (finish_reason=%s); nudging %d/%d",
                spec.role,
                run_id,
                turns,
                response.finish_reason,
                nudges,
                MAX_NUDGES,
            )
            messages.append(ChatMessage(role="user", content=NUDGE_MESSAGE))
            continue

        # Echo the assistant message back with JSON-object arguments before any tool results.
        normalized_calls = [
            ToolCall(id=call.id, name=call.name, arguments=_coerce_arguments(call.arguments))
            for call in original_calls
        ]
        messages.append(ChatMessage(role="assistant", content=content, tool_calls=normalized_calls))

        for call, raw_call in zip(normalized_calls, original_calls):
            tool_calls_used += 1
            if tool_calls_used > limits.max_tool_calls:
                raise tool_call_limit_exceeded(
                    f"tool call limit exceeded: max_tool_calls={limits.max_tool_calls}"
                )

            raw_args = raw_call.arguments

            if call.name == SUBMIT_RESULT_TOOL:
                # Intercepted in Python; never forwarded to Go.
                if not isinstance(raw_args, dict):
                    messages.append(_tool_message(call.id, call.name, INVALID_ARGS_NOT_OBJECT))
                    continue
                try:
                    artifact = spec.artifact_model.model_validate(raw_args)
                except ValidationError as exc:
                    summary = summarize_validation_error(
                        exc, max_chars=MAX_VALIDATION_SUMMARY_CHARS
                    )
                    logger.info(
                        "role=%s run_id=%s turn=%d submit_result validation failed: %s",
                        spec.role,
                        run_id,
                        turns,
                        summary[:300],
                    )
                    messages.append(
                        _tool_message(
                            call.id, call.name, f"ERROR[invalid_arguments]: {summary}"
                        )
                    )
                    continue
                logger.info(
                    "role=%s run_id=%s completed in turns=%d tool_calls=%d",
                    spec.role,
                    run_id,
                    turns,
                    tool_calls_used,
                )
                # First valid submit_result wins; any remaining calls are ignored.
                return ArtifactEnvelope(
                    artifact=artifact.model_dump(mode="json"),
                    usage=InvocationUsage(turns=turns, tool_calls=tool_calls_used),
                )

            if call.name not in allowed_tool_names:
                messages.append(
                    _tool_message(
                        call.id, call.name, f"ERROR[tool_denied]: unknown tool {call.name}"
                    )
                )
                continue

            if not isinstance(raw_args, dict):
                messages.append(_tool_message(call.id, call.name, INVALID_ARGS_NOT_OBJECT))
                continue

            tool_response = await control_plane.execute_tool(
                capability_token,
                run_id,
                ToolExecuteRequest(role=spec.role, tool=call.name, arguments=raw_args),  # type: ignore[arg-type]
            )

            if tool_response.ok:
                messages.append(_tool_message(call.id, call.name, tool_response.output))
                continue

            error = tool_response.error
            if error is None:
                messages.append(
                    _tool_message(
                        call.id,
                        call.name,
                        "ERROR[internal]: tool execution failed without error details",
                    )
                )
                continue
            if error.retryable or error.code == "capability_invalid":
                # Infrastructure failures abort the invocation immediately.
                raise _retryable_tool_error_to_agent_error(error)
            messages.append(
                _tool_message(call.id, call.name, f"ERROR[{error.code}]: {error.message}")
            )
