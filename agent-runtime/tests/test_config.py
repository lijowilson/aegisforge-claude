"""Tests for environment-driven configuration (contract section 4)."""

from __future__ import annotations

import pytest

from aegis_agent.config import (
    CONTRACT_ENV_VARS,
    ConfigError,
    Settings,
    load_settings,
)
from aegis_agent.main import run


def test_requires_invoke_secret_when_missing() -> None:
    with pytest.raises(ConfigError, match="AEGIS_INVOKE_SECRET"):
        load_settings({})


def test_requires_invoke_secret_when_blank() -> None:
    with pytest.raises(ConfigError, match="AEGIS_INVOKE_SECRET"):
        load_settings({"AEGIS_INVOKE_SECRET": "   "})


def test_defaults_match_contract() -> None:
    settings = load_settings({"AEGIS_INVOKE_SECRET": "s3cr3t"})
    assert settings.invoke_secret == "s3cr3t"
    assert settings.control_plane_url == "http://127.0.0.1:8081"
    assert settings.agent_host == "127.0.0.1"
    assert settings.agent_port == 8090
    assert settings.http_timeout_seconds == 150.0


def test_overrides_from_env_mapping() -> None:
    settings = load_settings(
        {
            "AEGIS_INVOKE_SECRET": "s3cr3t",
            "AEGIS_CONTROL_PLANE_URL": "http://control-plane:8081/",
            "AEGIS_AGENT_HOST": "0.0.0.0",
            "AEGIS_AGENT_PORT": "9090",
            "AEGIS_HTTP_TIMEOUT_SECONDS": "42.5",
        }
    )
    assert settings.control_plane_url == "http://control-plane:8081"
    assert settings.agent_host == "0.0.0.0"
    assert settings.agent_port == 9090
    assert settings.http_timeout_seconds == 42.5


def test_empty_optional_values_fall_back_to_defaults() -> None:
    settings = load_settings(
        {
            "AEGIS_INVOKE_SECRET": "s3cr3t",
            "AEGIS_CONTROL_PLANE_URL": "",
            "AEGIS_AGENT_HOST": "",
            "AEGIS_AGENT_PORT": "",
            "AEGIS_HTTP_TIMEOUT_SECONDS": "",
        }
    )
    assert settings.control_plane_url == "http://127.0.0.1:8081"
    assert settings.agent_host == "127.0.0.1"
    assert settings.agent_port == 8090
    assert settings.http_timeout_seconds == 150.0


@pytest.mark.parametrize(
    ("env", "message"),
    [
        ({"AEGIS_AGENT_PORT": "abc"}, "AEGIS_AGENT_PORT"),
        ({"AEGIS_AGENT_PORT": "0"}, "AEGIS_AGENT_PORT"),
        ({"AEGIS_AGENT_PORT": "70000"}, "AEGIS_AGENT_PORT"),
        ({"AEGIS_HTTP_TIMEOUT_SECONDS": "fast"}, "AEGIS_HTTP_TIMEOUT_SECONDS"),
        ({"AEGIS_HTTP_TIMEOUT_SECONDS": "0"}, "AEGIS_HTTP_TIMEOUT_SECONDS"),
        ({"AEGIS_CONTROL_PLANE_URL": "ftp://nope"}, "AEGIS_CONTROL_PLANE_URL"),
    ],
)
def test_invalid_values_raise_config_error(env: dict[str, str], message: str) -> None:
    with pytest.raises(ConfigError, match=message):
        load_settings({"AEGIS_INVOKE_SECRET": "s3cr3t", **env})


def test_load_settings_reads_os_environ(monkeypatch: pytest.MonkeyPatch) -> None:
    for name in CONTRACT_ENV_VARS:
        monkeypatch.delenv(name, raising=False)
    with pytest.raises(ConfigError):
        load_settings()
    monkeypatch.setenv("AEGIS_INVOKE_SECRET", "from-os-env")
    settings = load_settings()
    assert isinstance(settings, Settings)
    assert settings.invoke_secret == "from-os-env"


def test_secret_is_not_in_repr() -> None:
    settings = load_settings({"AEGIS_INVOKE_SECRET": "super-secret-value"})
    assert "super-secret-value" not in repr(settings)


def test_only_contract_env_vars_are_referenced() -> None:
    # Guard against accidentally reading model API keys or GitHub tokens.
    import aegis_agent.config as config_module

    source = open(config_module.__file__, encoding="utf-8").read().upper()
    for forbidden in ("OPENROUTER", "OPENAI", "ANTHROPIC", "GITHUB_TOKEN", "API_KEY"):
        assert forbidden not in source


def test_entrypoint_exits_nonzero_without_secret(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    monkeypatch.delenv("AEGIS_INVOKE_SECRET", raising=False)
    with pytest.raises(SystemExit) as excinfo:
        run()
    assert excinfo.value.code == 1
    captured = capsys.readouterr()
    assert "AEGIS_INVOKE_SECRET" in captured.err
