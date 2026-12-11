"""Prove that execute_ac_command passes each argv element through unchanged.

The tool must never build a command string and split it again: a payload with
spaces, newlines, quotes, or shell metacharacters has to arrive at the CLI as
one argument. These tests replace the real CLI with a stub that echoes the argv
it received, so the assertion is about what the child process actually saw.
"""

import json
import os
import stat
import sys
from pathlib import Path

import pytest

PLUGIN_ROOT = Path(__file__).resolve().parents[2]
SRC_ROOT = PLUGIN_ROOT / "plugin_ac_tool"

for _path in (PLUGIN_ROOT, SRC_ROOT):
    _entry = str(_path)
    if _entry not in sys.path:
        sys.path.insert(0, _entry)

import plugin_ac_tool.ac_tool as ac_tool  # noqa: E402


ECHO_ARGV_SCRIPT = """#!/usr/bin/env python3
import json
import sys

print(json.dumps(sys.argv[1:]))
"""


@pytest.fixture()
def echo_cli(tmp_path, monkeypatch):
    """Install a stub CLI that prints the argv it received as JSON."""
    cli_path = tmp_path / "echo-argv-cli"
    cli_path.write_text(ECHO_ARGV_SCRIPT, encoding="utf-8")
    cli_path.chmod(cli_path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
    monkeypatch.setenv("AGENT_CLUSTER_CLI_PATH", str(cli_path))
    return cli_path


def _received_argv(result):
    """Return the argv the stub CLI reported, failing loudly on any error."""
    assert result["error"] is None, result
    assert result["success"] is True, result
    return json.loads(result["stdout"])


def test_argument_with_spaces_arrives_as_one_element(echo_cli):
    """A multi-word payload stays in a single argv slot."""
    result = ac_tool.execute_ac_command(
        ["btw", "ac.topsail", "res_abc123", "hello world from ac", "768098538"]
    )
    assert _received_argv(result) == [
        "btw",
        "ac.topsail",
        "res_abc123",
        "hello world from ac",
        "768098538",
    ]


def test_argument_with_newlines_arrives_verbatim(echo_cli):
    """Embedded newlines survive without being split into separate arguments."""
    payload = "line one\nline two\n\nline four"
    result = ac_tool.execute_ac_command(["start", "--task", payload, "--yes"])
    assert _received_argv(result) == ["start", "--task", payload, "--yes"]


def test_argument_with_quotes_arrives_verbatim(echo_cli):
    """Quote characters are data, not syntax, so they are not stripped."""
    payload = 'he said "hi" and \'bye\' and `tick`'
    result = ac_tool.execute_ac_command(["btw", "ac.topsail", "res_abc", payload, "1"])
    assert _received_argv(result) == ["btw", "ac.topsail", "res_abc", payload, "1"]


def test_argument_with_shell_metacharacters_arrives_verbatim(echo_cli):
    """Pipes, redirects, and expansions are literal because no shell runs."""
    payload = "a | b > /tmp/x && c ; d $HOME * ?"
    result = ac_tool.execute_ac_command(["start", "--task", payload])
    assert _received_argv(result) == ["start", "--task", payload]


def test_very_long_argument_arrives_verbatim(echo_cli):
    """A long payload is not truncated or re-split."""
    payload = "x" * 20000 + " tail with spaces"
    result = ac_tool.execute_ac_command(["start", "--task", payload, "--yes"])
    received = _received_argv(result)
    assert received == ["start", "--task", payload, "--yes"]
    assert len(received[2]) == len(payload)


def test_plain_command_string_is_rejected(echo_cli):
    """The old string form is refused instead of being split again."""
    result = ac_tool.execute_ac_command("btw ac.topsail res_abc 'hello world' 1")
    assert result["success"] is False
    assert result["exit_code"] == -1
    assert result["error"].startswith("invalid-argv:")
    assert "list of strings" in result["error"]


def test_json_encoded_list_is_accepted(echo_cli):
    """A serialized array is parsed, then passed element by element."""
    result = ac_tool.execute_ac_command(json.dumps(["info", "wa-123456"]))
    assert _received_argv(result) == ["info", "wa-123456"]


def test_non_string_element_is_rejected(echo_cli):
    """A non-string element cannot be passed to the CLI safely."""
    result = ac_tool.execute_ac_command(["info", 123456])
    assert result["success"] is False
    assert result["error"].startswith("invalid-argv:")
    assert "argv[1]" in result["error"]


def test_empty_argv_is_rejected(echo_cli):
    """An empty list would run the CLI with no subcommand."""
    result = ac_tool.execute_ac_command([])
    assert result["success"] is False
    assert result["error"].startswith("invalid-argv:")


def test_nul_byte_is_rejected(echo_cli):
    """A NUL byte cannot cross the exec boundary, so it is refused early."""
    result = ac_tool.execute_ac_command(["info", "wa-1\x00bad"])
    assert result["success"] is False
    assert result["error"].startswith("invalid-argv:")
    assert "NUL" in result["error"]


def test_tools_info_declares_argv_array():
    """The loader schema must advertise an array, not a command string."""
    schema = ac_tool.TOOLS_INFO["execute_ac_command"]["function"]["parameters"]
    assert schema["required"] == ["argv"]
    assert schema["properties"]["argv"]["type"] == "array"
    assert schema["properties"]["argv"]["items"] == {"type": "string"}
    assert "command" not in schema["properties"]


def _task_from_received(received):
    """Return the --task value the stub CLI received."""
    assert "--task" in received, received
    index = received.index("--task")
    assert index + 1 < len(received), received
    return received[index + 1]


def test_task_as_one_argv_element_arrives_byte_identical(echo_cli):
    """A multi-line task placed in argv reaches the CLI byte for byte."""
    text = "第一行 task\nsecond line\n\nfourth line with  spaces\n"

    result = ac_tool.execute_ac_command(
        ["start", "ac.topsail", "res_x", "--task", text]
    )

    assert _task_from_received(_received_argv(result)) == text


def test_task_with_special_characters_arrives_verbatim(echo_cli):
    """Quotes, pipes, dollars and wildcards stay literal inside one element."""
    text = "it's \"quoted\" | grep $HOME * ; rm -rf /tmp/x"

    result = ac_tool.execute_ac_command(
        ["start", "ac.topsail", "res_x", "--task", text]
    )

    assert _task_from_received(_received_argv(result)) == text


def test_very_long_task_arrives_verbatim(echo_cli):
    """A long task is not truncated."""
    text = "x" * 20000

    result = ac_tool.execute_ac_command(
        ["start", "ac.topsail", "res_x", "--task", text]
    )

    assert _task_from_received(_received_argv(result)) == text


def test_task_as_positional_arrives_verbatim(echo_cli):
    """The positional task form works the same way."""
    result = ac_tool.execute_ac_command(
        ["start", "ac.topsail", "res_x", "do the thing"]
    )

    assert _received_argv(result) == [
        "start", "ac.topsail", "res_x", "do the thing"
    ]


def test_tools_info_declares_only_argv_and_timeout():
    """The schema exposes no task channel beside argv."""
    schema = ac_tool.TOOLS_INFO["execute_ac_command"]["function"]["parameters"]

    assert set(schema["properties"]) == {"argv", "timeout"}
    assert schema["required"] == ["argv"]


def test_docstring_shows_a_task_inside_argv():
    """The docstring is the agent-visible description, so it must show usage."""
    doc = ac_tool.execute_ac_command.__doc__

    assert "--task" in doc
    assert "No shell runs" in doc
    assert "agent-cluster-cli-noninteractive" in doc


def test_docstring_states_the_error_field_semantics():
    """error is None when the CLI ran and failed, so the docstring must say so."""
    doc = ac_tool.execute_ac_command.__doc__

    assert "error=None" in doc
    assert "read stderr for the reason" in doc


def test_docstring_states_that_start_must_carry_its_task():
    """A start without a task fails on closed stdin, so the docstring must warn."""
    doc = ac_tool.execute_ac_command.__doc__

    assert "payload must not be empty" in doc
    assert "stdin closed" in doc


def test_docstring_states_the_json_array_string_form():
    """A serialized list is accepted, so the docstring must not deny it."""
    doc = ac_tool.execute_ac_command.__doc__

    assert "JSON-encoded array string" in doc
    assert "never split as a command line" in doc


def test_docstring_states_the_timeout_zero_trap():
    """timeout=0 expires immediately, so the docstring must warn."""
    doc = ac_tool.execute_ac_command.__doc__

    assert "expires immediately" in doc
