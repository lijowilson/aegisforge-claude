"""Role registry: system prompt, tools, artifact model and goal renderer per role."""

from .architect import ROLE_SPEC as ARCHITECT_SPEC
from .base import RoleSpec
from .developer import ROLE_SPEC as DEVELOPER_SPEC
from .qa import ROLE_SPEC as QA_SPEC

ROLE_SPECS: dict[str, RoleSpec] = {
    "architect": ARCHITECT_SPEC,
    "developer": DEVELOPER_SPEC,
    "qa": QA_SPEC,
}

__all__ = ["ARCHITECT_SPEC", "DEVELOPER_SPEC", "QA_SPEC", "ROLE_SPECS", "RoleSpec"]
