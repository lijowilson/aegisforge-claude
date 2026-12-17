"""Developer role specification."""

from __future__ import annotations

from typing import Any

from ..prompts.developer import SYSTEM_PROMPT
from ..protocol import DeveloperGoal, DeveloperResult, ToolSpec
from .base import RoleSpec, render_user_message
from .tools import DELETE_FILE, LIST_FILES, READ_FILE, RUN_COMMAND, SEARCH_FILES, WRITE_FILE

ROLE = "developer"
ARTIFACT_MODEL = DeveloperResult
GOAL_MODEL = DeveloperGoal

#: The developer has read tools, write/delete tools and the allowed command runner.
TOOLS: tuple[ToolSpec, ...] = (
    LIST_FILES,
    READ_FILE,
    SEARCH_FILES,
    WRITE_FILE,
    DELETE_FILE,
    RUN_COMMAND,
)

_FOOTER = (
    "Implement the plan in the repository, verify with the manifest's test commands when "
    "practical, then call the `submit_result` tool exactly once with a DeveloperResult object. "
    "If qa_feedback is present, address every finding and failing check."
)


def build_user_message(goal: dict[str, Any]) -> str:
    """Validate the developer goal and render the initial user message."""
    parsed = GOAL_MODEL.model_validate(goal)
    return render_user_message(
        role_label=ROLE,
        goal=parsed,
        input_fields=("base_sha", "iteration", "plan", "qa_feedback"),
        footer=_FOOTER,
    )


ROLE_SPEC = RoleSpec(
    role=ROLE,
    system_prompt=SYSTEM_PROMPT,
    tools=TOOLS,
    artifact_model=ARTIFACT_MODEL,
    goal_model=GOAL_MODEL,
    build_user_message=build_user_message,
)
