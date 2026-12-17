"""System prompts for each AegisForge agent role.

Every prompt starts with an exact ``AEGIS_ROLE: <role>`` first line; the model
gateway's fake provider in tests keys its scripted behaviour on that line.
"""

from .architect import SYSTEM_PROMPT as ARCHITECT_SYSTEM_PROMPT
from .developer import SYSTEM_PROMPT as DEVELOPER_SYSTEM_PROMPT
from .qa import SYSTEM_PROMPT as QA_SYSTEM_PROMPT

__all__ = [
    "ARCHITECT_SYSTEM_PROMPT",
    "DEVELOPER_SYSTEM_PROMPT",
    "QA_SYSTEM_PROMPT",
]
