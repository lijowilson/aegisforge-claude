"""Runtime configuration loaded from environment variables.

Only the five variables listed in the protocol contract (section 4) are read.
The runtime never reads model API keys or GitHub tokens.
"""

from __future__ import annotations

import os
from dataclasses import dataclass, field
from typing import Mapping

DEFAULT_CONTROL_PLANE_URL = "http://127.0.0.1:8081"
DEFAULT_AGENT_HOST = "127.0.0.1"
DEFAULT_AGENT_PORT = 8090
DEFAULT_HTTP_TIMEOUT_SECONDS = 150.0

ENV_INVOKE_SECRET = "AEGIS_INVOKE_SECRET"
ENV_CONTROL_PLANE_URL = "AEGIS_CONTROL_PLANE_URL"
ENV_AGENT_HOST = "AEGIS_AGENT_HOST"
ENV_AGENT_PORT = "AEGIS_AGENT_PORT"
ENV_HTTP_TIMEOUT_SECONDS = "AEGIS_HTTP_TIMEOUT_SECONDS"

#: Environment variables the runtime is allowed to read (contract section 4).
CONTRACT_ENV_VARS = (
    ENV_INVOKE_SECRET,
    ENV_CONTROL_PLANE_URL,
    ENV_AGENT_HOST,
    ENV_AGENT_PORT,
    ENV_HTTP_TIMEOUT_SECONDS,
)


class ConfigError(RuntimeError):
    """Raised when required configuration is missing or invalid."""


@dataclass(frozen=True, slots=True)
class Settings:
    """Resolved runtime settings."""

    invoke_secret: str = field(repr=False)
    control_plane_url: str = DEFAULT_CONTROL_PLANE_URL
    agent_host: str = DEFAULT_AGENT_HOST
    agent_port: int = DEFAULT_AGENT_PORT
    http_timeout_seconds: float = DEFAULT_HTTP_TIMEOUT_SECONDS


def _read_value(env: Mapping[str, str], name: str, default: str) -> str:
    raw = env.get(name)
    if raw is None:
        return default
    stripped = raw.strip()
    return stripped or default


def load_settings(env: Mapping[str, str] | None = None) -> Settings:
    """Load settings from ``env`` (defaults to ``os.environ``).

    Raises:
        ConfigError: if ``AEGIS_INVOKE_SECRET`` is unset/empty or if any
            optional value cannot be parsed.
    """
    source: Mapping[str, str] = os.environ if env is None else env

    secret = source.get(ENV_INVOKE_SECRET, "")
    if not secret or not secret.strip():
        raise ConfigError(
            f"{ENV_INVOKE_SECRET} is required and must be a non-empty shared secret"
        )

    control_plane_url = _read_value(
        source, ENV_CONTROL_PLANE_URL, DEFAULT_CONTROL_PLANE_URL
    ).rstrip("/")
    if not control_plane_url.startswith(("http://", "https://")):
        raise ConfigError(
            f"{ENV_CONTROL_PLANE_URL} must be an http:// or https:// URL, "
            f"got {control_plane_url!r}"
        )

    agent_host = _read_value(source, ENV_AGENT_HOST, DEFAULT_AGENT_HOST)

    raw_port = _read_value(source, ENV_AGENT_PORT, str(DEFAULT_AGENT_PORT))
    try:
        agent_port = int(raw_port)
    except ValueError as exc:
        raise ConfigError(f"{ENV_AGENT_PORT} must be an integer, got {raw_port!r}") from exc
    if not 1 <= agent_port <= 65535:
        raise ConfigError(f"{ENV_AGENT_PORT} must be between 1 and 65535, got {agent_port}")

    raw_timeout = _read_value(
        source, ENV_HTTP_TIMEOUT_SECONDS, str(DEFAULT_HTTP_TIMEOUT_SECONDS)
    )
    try:
        http_timeout_seconds = float(raw_timeout)
    except ValueError as exc:
        raise ConfigError(
            f"{ENV_HTTP_TIMEOUT_SECONDS} must be a number, got {raw_timeout!r}"
        ) from exc
    if not http_timeout_seconds > 0:
        raise ConfigError(
            f"{ENV_HTTP_TIMEOUT_SECONDS} must be positive, got {http_timeout_seconds}"
        )

    return Settings(
        invoke_secret=secret,
        control_plane_url=control_plane_url,
        agent_host=agent_host,
        agent_port=agent_port,
        http_timeout_seconds=http_timeout_seconds,
    )
