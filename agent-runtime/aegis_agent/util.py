"""Small shared helpers for the agent runtime."""

from __future__ import annotations

import json
from typing import Any

from pydantic import ValidationError

TRUNCATED_MARKER = "\n...[truncated]"


def truncate_text(text: str, max_chars: int, marker: str = TRUNCATED_MARKER) -> str:
    """Return ``text`` truncated to ``max_chars`` characters plus ``marker``."""
    if len(text) <= max_chars:
        return text
    return text[:max_chars] + marker


def pretty_json(value: Any) -> str:
    """Serialize ``value`` as pretty, human-readable JSON."""
    return json.dumps(value, indent=2, ensure_ascii=False, sort_keys=False)


def summarize_validation_error(exc: ValidationError, max_chars: int = 1500) -> str:
    """Produce a concise, bounded summary of a pydantic ValidationError.

    Only schema-level messages (field location + explanation) are included, never
    the raw input value, so large or untrusted payloads cannot flood the context.
    """
    parts: list[str] = []
    for error in exc.errors(include_url=False, include_input=False, include_context=False):
        loc = ".".join(str(part) for part in error.get("loc", ())) or "<root>"
        msg = str(error.get("msg", "invalid value"))
        parts.append(f"{loc}: {msg}")
    summary = "; ".join(parts) if parts else "validation failed"
    if len(summary) > max_chars:
        summary = summary[: max_chars - 3] + "..."
    return summary
