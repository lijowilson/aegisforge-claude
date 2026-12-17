"""QA role specification."""

from __future__ import annotations

from typing import Any

from ..prompts.qa import SYSTEM_PROMPT
from ..protocol import QAGoal, QAReport, ToolSpec
from .base import RoleSpec, render_user_message
from .tools import LIST_FILES, READ_FILE, RUN_COMMAND, SEARCH_FILES

ROLE = "qa"
ARTIFACT_MODEL = QAReport
GOAL_MODEL = QAGoal

#: The QA agent verifies independently: read tools plus the allowed command runner, never write/delete.
TOOLS: tuple[ToolSpec, ...] = (LIST_FILES, READ_FILE, SEARCH_FILES, RUN_COMMAND)

_FOOTER = (
    "Verify the developer_result independently against the issue, plan and acceptance criteria, "
    "then call the `submit_result` tool exactly once with a QAReport object."
)


def build_user_message(goal: dict[str, Any]) -> str:
    """Validate the QA goal and render the initial user message."""
    parsed = GOAL_MODEL.model_validate(goal)
    return render_user_message(
        role_label=ROLE,
        goal=parsed,
        input_fields=("base_sha", "iteration", "plan", "developer_result"),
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
