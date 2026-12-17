"""Architect role specification."""

from __future__ import annotations

from typing import Any

from ..prompts.architect import SYSTEM_PROMPT
from ..protocol import ArchitectGoal, Plan, ToolSpec
from .base import RoleSpec, render_user_message
from .tools import LIST_FILES, READ_FILE, SEARCH_FILES

ROLE = "architect"
ARTIFACT_MODEL = Plan
GOAL_MODEL = ArchitectGoal

#: The architect explores the repository read-only and plans; it has no shell or write tools.
TOOLS: tuple[ToolSpec, ...] = (LIST_FILES, READ_FILE, SEARCH_FILES)

_FOOTER = (
    "Explore the repository as needed, then call the `submit_result` tool exactly once "
    "with a Plan object."
)


def build_user_message(goal: dict[str, Any]) -> str:
    """Validate the architect goal and render the initial user message."""
    parsed = GOAL_MODEL.model_validate(goal)
    return render_user_message(
        role_label=ROLE,
        goal=parsed,
        input_fields=("base_sha",),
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
