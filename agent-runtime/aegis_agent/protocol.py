"""Wire models and typed errors for the AegisForge Agent Protocol (v1).

Every model in this module mirrors ``docs/AGENT_PROTOCOL.md`` verbatim: JSON
field names, constraints and enums are frozen. Request/artifact models forbid
extra fields so that neither a model nor a caller can smuggle in unknown keys.
"""

from __future__ import annotations

from types import MappingProxyType
from typing import Any, Literal

from pydantic import BaseModel, ConfigDict, Field

Role = Literal["architect", "developer", "qa"]
RiskLevel = Literal["low", "medium", "high"]

# ---------------------------------------------------------------------------
# Invocation envelope: Go control plane -> Python runtime (section 1)
# ---------------------------------------------------------------------------


class Issue(BaseModel):
    """GitHub issue metadata. ``body``/``title`` are untrusted user content."""

    model_config = ConfigDict(extra="forbid")

    number: int
    title: str
    body: str
    url: str
    repo: str


class ManifestLimits(BaseModel):
    """Change-size limits from the repository manifest."""

    model_config = ConfigDict(extra="forbid")

    max_files: int = Field(ge=0)
    max_changed_lines: int = Field(ge=0)
    max_file_bytes: int = Field(ge=0)


class Manifest(BaseModel):
    """Repository execution manifest supplied with every goal."""

    model_config = ConfigDict(extra="forbid")

    allowed_commands: list[list[str]] = Field(default_factory=list)
    test_commands: list[list[str]] = Field(default_factory=list)
    protected_paths: list[str] = Field(default_factory=list)
    limits: ManifestLimits = Field(default_factory=ManifestLimits)


class Limits(BaseModel):
    """Per-invocation limits enforced by the Python agent loop."""

    model_config = ConfigDict(extra="forbid")

    max_turns: int = Field(ge=1, le=1000)
    max_tool_calls: int = Field(ge=1, le=5000)
    timeout_seconds: int = Field(ge=1, le=3600)


class InvokeRequest(BaseModel):
    """Body of ``POST /v1/invoke``."""

    model_config = ConfigDict(extra="forbid")

    invocation_id: str = Field(min_length=1, max_length=128)
    run_id: str = Field(min_length=1, max_length=128)
    task_id: str = Field(min_length=1, max_length=128)
    role: Role
    capability_token: str = Field(min_length=1, max_length=4096)
    goal: dict[str, Any]
    limits: Limits


# ---------------------------------------------------------------------------
# Role-specific goal shapes (section 1, "Role-specific goal fields")
# ---------------------------------------------------------------------------


class ArchitectGoal(BaseModel):
    """Goal for the architect role."""

    model_config = ConfigDict(extra="forbid")

    issue: Issue
    manifest: Manifest
    base_sha: str


class DeveloperGoal(BaseModel):
    """Goal for the developer role."""

    model_config = ConfigDict(extra="forbid")

    issue: Issue
    manifest: Manifest
    base_sha: str
    plan: "Plan"
    iteration: int = Field(ge=1)
    qa_feedback: "QAReport | None" = None


class QAGoal(BaseModel):
    """Goal for the qa role."""

    model_config = ConfigDict(extra="forbid")

    issue: Issue
    manifest: Manifest
    base_sha: str
    plan: "Plan"
    developer_result: "DeveloperResult"
    iteration: int = Field(ge=1)


# ---------------------------------------------------------------------------
# Artifacts (section 1.1): the arguments of the ``submit_result`` tool
# ---------------------------------------------------------------------------


class Plan(BaseModel):
    """Architect artifact."""

    model_config = ConfigDict(extra="forbid")

    summary: str = Field(max_length=4000)
    approach: str = Field(max_length=16000)
    acceptance_criteria: list[str] = Field(min_length=1)
    planned_files: list[str]
    test_plan: list[str] = Field(min_length=1)
    risk: RiskLevel


class DeveloperResult(BaseModel):
    """Developer artifact."""

    model_config = ConfigDict(extra="forbid")

    summary: str = Field(max_length=4000)
    files_changed: list[str]
    notes: str = Field(default="", max_length=4000)


class Check(BaseModel):
    """One verification check in a QA report."""

    model_config = ConfigDict(extra="forbid")

    name: str
    status: Literal["pass", "fail", "skipped"]
    details: str = ""


class TestRun(BaseModel):
    """One command executed by the QA agent."""

    model_config = ConfigDict(extra="forbid")

    argv: list[str] = Field(min_length=1)
    exit_code: int
    summary: str = ""


class QAReport(BaseModel):
    """QA artifact."""

    model_config = ConfigDict(extra="forbid")

    verdict: Literal["pass", "fail"]
    summary: str = Field(max_length=4000)
    checks: list[Check] = Field(default_factory=list)
    findings: list[str] = Field(default_factory=list)
    tests_run: list[TestRun] = Field(default_factory=list)


# Resolve the forward references used by DeveloperGoal/QAGoal.
ArchitectGoal.model_rebuild()
DeveloperGoal.model_rebuild()
QAGoal.model_rebuild()


# ---------------------------------------------------------------------------
# Python -> Go: model completion (section 2)
# ---------------------------------------------------------------------------


class ToolCall(BaseModel):
    """A tool call emitted by the model.

    ``arguments`` is a JSON object on the wire. It is typed permissively so a
    malformed model response can be answered with corrective feedback instead of
    crashing the loop; the agent loop validates that it really is a dict.
    """

    model_config = ConfigDict(extra="forbid")

    id: str
    name: str
    arguments: Any = Field(default_factory=dict)


class ChatMessage(BaseModel):
    """One message in the model conversation."""

    model_config = ConfigDict(extra="forbid")

    role: Literal["system", "user", "assistant", "tool"]
    content: str = ""
    tool_calls: list[ToolCall] | None = None
    tool_call_id: str | None = None
    name: str | None = None


class ToolSpec(BaseModel):
    """Tool definition advertised to the model. ``parameters`` is a JSON Schema object."""

    model_config = ConfigDict(extra="forbid")

    name: str
    description: str
    parameters: dict[str, Any]


class ModelCompletionRequest(BaseModel):
    """Body of ``POST /internal/v1/runs/{run_id}/model/complete``."""

    model_config = ConfigDict(extra="forbid")

    role: Role
    messages: list[ChatMessage] = Field(min_length=1)
    tools: list[ToolSpec] = Field(default_factory=list)


class ModelUsage(BaseModel):
    """Token/cost usage reported by the model gateway."""

    model_config = ConfigDict(extra="ignore")

    prompt_tokens: int = 0
    completion_tokens: int = 0
    cost_usd: float = 0.0


class ModelCompletionResponse(BaseModel):
    """200 response of ``model/complete``."""

    model_config = ConfigDict(extra="ignore")

    id: str = ""
    message: ChatMessage
    finish_reason: Literal["stop", "tool_calls", "length"] = "stop"
    usage: ModelUsage | None = None


# ---------------------------------------------------------------------------
# Python -> Go: tool execution (section 3)
# ---------------------------------------------------------------------------


class ToolExecuteRequest(BaseModel):
    """Body of ``POST /internal/v1/runs/{run_id}/tools/execute``."""

    model_config = ConfigDict(extra="forbid")

    role: Role
    tool: str
    arguments: dict[str, Any]


class ToolExecuteResponse(BaseModel):
    """200 response of ``tools/execute`` (success or a non-retryable tool error)."""

    model_config = ConfigDict(extra="ignore")

    ok: bool
    output: str = ""
    exit_code: int | None = None
    truncated: bool = False
    error: "ErrorBody | None" = None


# ---------------------------------------------------------------------------
# Success and error envelopes (sections 1.2, 1.3)
# ---------------------------------------------------------------------------


class InvocationUsage(BaseModel):
    """Loop usage counters returned with a successful invocation."""

    model_config = ConfigDict(extra="forbid")

    turns: int = Field(ge=0)
    tool_calls: int = Field(ge=0)


class ArtifactEnvelope(BaseModel):
    """200 response body of ``POST /v1/invoke``."""

    model_config = ConfigDict(extra="forbid")

    artifact: dict[str, Any]
    usage: InvocationUsage


class ErrorBody(BaseModel):
    """Error detail shared by every error response in the protocol."""

    model_config = ConfigDict(extra="ignore")

    code: str
    message: str
    retryable: bool


class ErrorEnvelope(BaseModel):
    """Non-2xx response body: ``{"error": {code, message, retryable}}``."""

    model_config = ConfigDict(extra="forbid")

    error: ErrorBody


ToolExecuteResponse.model_rebuild()


# ---------------------------------------------------------------------------
# Typed errors (section 1.3 table)
# ---------------------------------------------------------------------------

#: code -> (HTTP status, retryable) per the contract's error table.
ERROR_SPECS: MappingProxyType[str, tuple[int, bool]] = MappingProxyType(
    {
        "invalid_request": (400, False),
        "invoke_unauthorized": (401, False),
        "budget_exhausted": (402, False),
        "capability_invalid": (403, False),
        "invalid_output": (422, False),
        "turn_limit_exceeded": (422, False),
        "tool_call_limit_exceeded": (422, False),
        "model_unavailable": (503, True),
        "infra_error": (503, True),
        "invocation_timeout": (504, True),
        "internal": (500, True),
    }
)


class AgentError(Exception):
    """An error that maps directly onto a protocol error response."""

    def __init__(
        self,
        code: str,
        message: str,
        *,
        retryable: bool | None = None,
        http_status: int | None = None,
    ) -> None:
        default_status, default_retryable = ERROR_SPECS.get(code, (500, True))
        self.code = code
        self.message = message
        self.retryable = default_retryable if retryable is None else retryable
        self.http_status = default_status if http_status is None else http_status
        super().__init__(f"{code}: {message}")

    def to_error_body(self) -> ErrorBody:
        """Return the protocol error body for this error."""
        return ErrorBody(code=self.code, message=self.message, retryable=self.retryable)

    def to_envelope_body(self) -> dict[str, Any]:
        """Return the JSON-serializable ``{"error": {...}}`` response body."""
        return {"error": self.to_error_body().model_dump(mode="json")}

    def __repr__(self) -> str:  # pragma: no cover - debugging aid
        return (
            f"AgentError(code={self.code!r}, message={self.message!r}, "
            f"retryable={self.retryable!r}, http_status={self.http_status})"
        )


def invalid_request(message: str) -> AgentError:
    return AgentError("invalid_request", message)


def invoke_unauthorized(message: str = "missing or invalid X-Aegis-Invoke-Secret") -> AgentError:
    return AgentError("invoke_unauthorized", message)


def budget_exhausted(message: str) -> AgentError:
    return AgentError("budget_exhausted", message)


def capability_invalid(message: str) -> AgentError:
    return AgentError("capability_invalid", message)


def invalid_output(message: str) -> AgentError:
    return AgentError("invalid_output", message)


def turn_limit_exceeded(message: str) -> AgentError:
    return AgentError("turn_limit_exceeded", message)


def tool_call_limit_exceeded(message: str) -> AgentError:
    return AgentError("tool_call_limit_exceeded", message)


def model_unavailable(message: str) -> AgentError:
    return AgentError("model_unavailable", message)


def infra_error(message: str) -> AgentError:
    return AgentError("infra_error", message)


def invocation_timeout(message: str) -> AgentError:
    return AgentError("invocation_timeout", message)


def internal(message: str) -> AgentError:
    return AgentError("internal", message)
