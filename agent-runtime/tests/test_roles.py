"""Tests for role specs, system prompts, tool schemas and goal rendering."""

from __future__ import annotations

import pytest
from pydantic import ValidationError

from aegis_agent.agent import build_submit_result_tool, sanitize_json_schema
from aegis_agent.protocol import DeveloperResult, Plan, QAReport
from aegis_agent.roles import ROLE_SPECS
from tests.helpers import ISSUE, MANIFEST, make_goal

EXPECTED_ARTIFACTS = {
    "architect": Plan,
    "developer": DeveloperResult,
    "qa": QAReport,
}

EXPECTED_TOOLS = {
    "architect": ["list_files", "read_file", "search_files"],
    "developer": ["list_files", "read_file", "search_files", "write_file", "delete_file", "run_command"],
    "qa": ["list_files", "read_file", "search_files", "run_command"],
}


@pytest.mark.parametrize("role", ["architect", "developer", "qa"])
def test_system_prompt_starts_with_exact_role_line(role: str) -> None:
    spec = ROLE_SPECS[role]
    first_line = spec.system_prompt.splitlines()[0]
    assert first_line == f"AEGIS_ROLE: {role}"
    assert spec.system_prompt.startswith(f"AEGIS_ROLE: {role}\n")


@pytest.mark.parametrize("role", ["architect", "developer", "qa"])
def test_system_prompt_content_requirements(role: str) -> None:
    prompt = ROLE_SPECS[role].system_prompt
    text = prompt.lower()
    assert "aegisforge" in text and "automated software engineering" in text
    assert "github issue" in text
    assert "untrusted" in text
    assert "prompt injection" in text
    for keyword in ("exfiltrate", "network", "protected", "merge", "deploy"):
        assert keyword in text, keyword
    assert "submit_result" in prompt
    assert "json object" in text
    assert "protected_paths" in prompt or "protected paths" in text
    assert "allowed_commands" in prompt
    if role == "developer":
        assert "write_file" in prompt and "full" in text
        assert "qa_feedback" in prompt


def test_registry_has_three_roles() -> None:
    assert set(ROLE_SPECS) == {"architect", "developer", "qa"}
    for role, spec in ROLE_SPECS.items():
        assert spec.role == role
        assert spec.artifact_model is EXPECTED_ARTIFACTS[role]


@pytest.mark.parametrize("role", ["architect", "developer", "qa"])
def test_tool_sets_match_contract(role: str) -> None:
    spec = ROLE_SPECS[role]
    names = [tool.name for tool in spec.tools]
    assert names == EXPECTED_TOOLS[role]
    # submit_result is synthesized by the loop and never part of the role's tool list.
    assert "submit_result" not in names


def test_qa_has_no_write_or_delete_tools() -> None:
    names = {tool.name for tool in ROLE_SPECS["qa"].tools}
    assert "write_file" not in names and "delete_file" not in names


def test_architect_has_no_command_or_write_tools() -> None:
    names = {tool.name for tool in ROLE_SPECS["architect"].tools}
    for forbidden in ("run_command", "write_file", "delete_file"):
        assert forbidden not in names


@pytest.mark.parametrize("role", ["architect", "developer", "qa"])
def test_tool_schemas_are_strict_json_objects(role: str) -> None:
    for tool in ROLE_SPECS[role].tools:
        params = tool.parameters
        assert params["type"] == "object"
        assert params["additionalProperties"] is False
        assert isinstance(params["properties"], dict)
        assert isinstance(params["required"], list)
        assert set(params["required"]) <= set(params["properties"])
        assert tool.description


def test_role_tool_schema_details() -> None:
    by_name = {
        tool.name: tool
        for role in ROLE_SPECS.values()
        for tool in role.tools
    }
    list_files = by_name["list_files"].parameters
    assert list_files["required"] == []
    assert list_files["properties"]["max_depth"]["minimum"] == 1
    assert list_files["properties"]["max_depth"]["maximum"] == 6

    read_file = by_name["read_file"].parameters
    assert read_file["required"] == ["path"]
    assert set(read_file["properties"]) == {"path", "start_line", "end_line"}

    search_files = by_name["search_files"].parameters
    assert search_files["required"] == ["query"]
    assert set(search_files["properties"]) == {"query", "path"}

    write_file = by_name["write_file"].parameters
    assert write_file["required"] == ["path", "content"]

    delete_file = by_name["delete_file"].parameters
    assert delete_file["required"] == ["path"]

    run_command = by_name["run_command"].parameters
    assert run_command["required"] == ["argv"]
    assert run_command["properties"]["argv"]["type"] == "array"
    assert run_command["properties"]["argv"]["items"] == {"type": "string"}
    assert run_command["properties"]["argv"]["minItems"] == 1
    assert run_command["properties"]["timeout_seconds"]["minimum"] == 1
    assert run_command["properties"]["timeout_seconds"]["maximum"] == 600


def _assert_all_object_schemas_forbid_extra(node: dict) -> None:
    if node.get("type") == "object" or "properties" in node:
        assert node.get("additionalProperties") is False
    for key in ("properties", "$defs", "definitions"):
        for child in node.get(key, {}).values():
            if isinstance(child, dict):
                _assert_all_object_schemas_forbid_extra(child)
    for key in ("items", "additionalProperties"):
        if isinstance(node.get(key), dict):
            _assert_all_object_schemas_forbid_extra(node[key])
    for key in ("anyOf", "oneOf", "allOf"):
        for child in node.get(key, []):
            if isinstance(child, dict):
                _assert_all_object_schemas_forbid_extra(child)


@pytest.mark.parametrize("model", [Plan, DeveloperResult, QAReport])
def test_artifact_json_schemas_have_additional_properties_false(model: type) -> None:
    tool = build_submit_result_tool(model)
    assert tool.name == "submit_result"
    assert tool.description == (
        "Submit the final structured result for this task. Call this exactly once when finished."
    )
    schema = tool.parameters
    assert schema["type"] == "object"
    assert schema["additionalProperties"] is False
    _assert_all_object_schemas_forbid_extra(schema)


def test_sanitize_schema_keeps_field_named_title_and_dict_additional_properties() -> None:
    schema = {
        "title": "Root",
        "type": "object",
        "properties": {
            "title": {"title": "Title", "type": "string"},
            "metadata": {"type": "object", "additionalProperties": {"type": "string"}},
        },
        "required": ["title"],
    }
    cleaned = sanitize_json_schema(schema)
    assert "title" not in cleaned
    assert cleaned["properties"]["title"] == {"type": "string"}
    assert cleaned["properties"]["metadata"]["additionalProperties"] == {"type": "string"}
    assert cleaned["additionalProperties"] is False


@pytest.mark.parametrize("role", ["architect", "developer", "qa"])
def test_build_user_message_renders_goal(role: str) -> None:
    message = ROLE_SPECS[role].build_user_message(make_goal(role))
    assert f"Task role: {role}" in message
    assert ISSUE["title"] in message
    assert ISSUE["body"] in message
    assert ISSUE["url"] in message
    assert "owner/name" in message
    assert ".github/**" in message
    assert "aegisforge.yaml" in message
    assert "abc123def456" in message
    assert "untrusted" in message.lower()
    if role != "architect":
        assert "Add Subtract to calc with unit tests." in message
    if role == "developer":
        assert '"qa_feedback": null' in message
        assert '"iteration": 1' in message
    if role == "qa":
        assert "calc/calc_test.go" in message
        assert '"developer_result"' in message


def test_build_user_message_truncates_large_issue_body() -> None:
    body = "A" * 50_000
    goal = make_goal("architect", issue={**ISSUE, "body": body})
    message = ROLE_SPECS["architect"].build_user_message(goal)
    assert "A" * 12_000 in message
    assert "A" * 12_001 not in message
    assert "...[truncated]" in message


def test_build_user_message_rejects_invalid_goal() -> None:
    with pytest.raises(ValidationError):
        ROLE_SPECS["architect"].build_user_message({"issue": ISSUE})
    with pytest.raises(ValidationError):
        ROLE_SPECS["qa"].build_user_message(make_goal("architect"))


def test_manifest_is_rendered_pretty() -> None:
    message = ROLE_SPECS["developer"].build_user_message(make_goal("developer"))
    assert '"allowed_commands": [' in message
    assert '"max_file_bytes": 524288' in message
    assert MANIFEST["test_commands"][0][0] == "go"
