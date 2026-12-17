"""Tool specifications advertised to the model (protocol section 3.1).

``submit_result`` is not defined here: the agent loop synthesizes it from the
role's artifact model, and it is intercepted in Python (never sent to Go).
"""

from __future__ import annotations

from ..protocol import ToolSpec

LIST_FILES = ToolSpec(
    name="list_files",
    description=(
        "List files and directories inside the repository, relative to the repository root. "
        "Use it to discover the project layout before reading files."
    ),
    parameters={
        "type": "object",
        "properties": {
            "path": {
                "type": "string",
                "description": 'Repository-relative directory to list. Defaults to the repository root (".").',
            },
            "max_depth": {
                "type": "integer",
                "description": "Maximum directory depth to descend (1-6). Defaults to 3.",
                "minimum": 1,
                "maximum": 6,
            },
        },
        "required": [],
        "additionalProperties": False,
    },
)

READ_FILE = ToolSpec(
    name="read_file",
    description=(
        "Read a file from the repository. Returns the file content, optionally limited to a "
        "1-based inclusive line range."
    ),
    parameters={
        "type": "object",
        "properties": {
            "path": {
                "type": "string",
                "description": 'Repository-relative path of the file to read, e.g. "calc/calc.go".',
            },
            "start_line": {
                "type": "integer",
                "description": "First line to return (1-based, inclusive). Optional.",
                "minimum": 1,
            },
            "end_line": {
                "type": "integer",
                "description": "Last line to return (1-based, inclusive). Optional.",
                "minimum": 1,
            },
        },
        "required": ["path"],
        "additionalProperties": False,
    },
)

SEARCH_FILES = ToolSpec(
    name="search_files",
    description=(
        "Search repository files for a regular expression. Returns matching paths and lines."
    ),
    parameters={
        "type": "object",
        "properties": {
            "query": {
                "type": "string",
                "description": "Regular expression to search for in repository files.",
            },
            "path": {
                "type": "string",
                "description": 'Repository-relative directory or file to limit the search to. Defaults to (".").',
            },
        },
        "required": ["query"],
        "additionalProperties": False,
    },
)

WRITE_FILE = ToolSpec(
    name="write_file",
    description=(
        "Create or overwrite a repository file with the given complete contents. The file is "
        "replaced in full, so always send the entire file. Read an existing file before rewriting it."
    ),
    parameters={
        "type": "object",
        "properties": {
            "path": {
                "type": "string",
                "description": "Repository-relative path of the file to create or overwrite.",
            },
            "content": {
                "type": "string",
                "description": "The complete new contents of the file (the file is replaced, not appended to).",
            },
        },
        "required": ["path", "content"],
        "additionalProperties": False,
    },
)

DELETE_FILE = ToolSpec(
    name="delete_file",
    description="Delete a file from the repository. Only use for files the plan removes.",
    parameters={
        "type": "object",
        "properties": {
            "path": {
                "type": "string",
                "description": "Repository-relative path of the file to delete.",
            }
        },
        "required": ["path"],
        "additionalProperties": False,
    },
)

RUN_COMMAND = ToolSpec(
    name="run_command",
    description=(
        "Run an allowed command in the repository checkout, offline. Pass the program and its "
        'arguments as an argv array (no shell syntax), e.g. ["go", "test", "./..."]. The output '
        "starts with 'exit_code: N'; a non-zero exit code means the command failed."
    ),
    parameters={
        "type": "object",
        "properties": {
            "argv": {
                "type": "array",
                "description": (
                    'Command and arguments as an argv array, e.g. ["go", "test", "./..."]. '
                    "No shell syntax, pipes or redirection."
                ),
                "items": {"type": "string"},
                "minItems": 1,
            },
            "timeout_seconds": {
                "type": "integer",
                "description": "Optional command timeout in seconds (1-600). If exceeded, the output reports exit_code: 124.",
                "minimum": 1,
                "maximum": 600,
            },
        },
        "required": ["argv"],
        "additionalProperties": False,
    },
)
