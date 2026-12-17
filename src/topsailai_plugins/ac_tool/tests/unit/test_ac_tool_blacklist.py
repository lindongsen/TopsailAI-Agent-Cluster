"""Prove that execute_ac_command refuses follow-style commands before the CLI runs.

The blacklist is data-driven: DENY_PATTERNS lists (command, option) pairs that
are denied. These tests verify that a denied command is rejected with a clear
error, that the CLI binary is never launched, and that allowed commands still
pass through unchanged.
"""

import json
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


def test_logs_with_short_follow_is_rejected(echo_cli):
    """logs -f is denied: the follow option streams output indefinitely."""
    result = ac_tool.execute_ac_command(["logs", "ac.topsail", "res_abc", "-f"])
    assert result["success"] is False
    assert result["exit_code"] == -1
    assert result["error"].startswith("blacklisted-command:")
    assert "logs" in result["error"]
    assert "-f" in result["error"]


def test_logs_with_long_follow_is_rejected(echo_cli):
    """logs --follow is denied: the long form of the same option."""
    result = ac_tool.execute_ac_command(["logs", "ac.topsail", "res_abc", "--follow"])
    assert result["success"] is False
    assert result["exit_code"] == -1
    assert result["error"].startswith("blacklisted-command:")
    assert "logs" in result["error"]
    assert "--follow" in result["error"]


def test_events_with_short_follow_is_rejected(echo_cli):
    """events -f is denied: the follow option streams events indefinitely."""
    result = ac_tool.execute_ac_command(["events", "ac.topsail", "res_abc", "-f"])
    assert result["success"] is False
    assert result["exit_code"] == -1
    assert result["error"].startswith("blacklisted-command:")
    assert "events" in result["error"]
    assert "-f" in result["error"]


def test_events_with_long_follow_is_rejected(echo_cli):
    """events --follow is denied: the long form of the same option."""
    result = ac_tool.execute_ac_command(["events", "ac.topsail", "res_abc", "--follow"])
    assert result["success"] is False
    assert result["exit_code"] == -1
    assert result["error"].startswith("blacklisted-command:")
    assert "events" in result["error"]
    assert "--follow" in result["error"]


def test_logs_without_follow_is_allowed(echo_cli):
    """logs without -f or --follow is allowed: bounded output is fine."""
    result = ac_tool.execute_ac_command(["logs", "ac.topsail", "res_abc", "-n", "100"])
    assert result["success"] is True
    assert result["error"] is None
    received = json.loads(result["stdout"])
    assert received == ["logs", "ac.topsail", "res_abc", "-n", "100"]


def test_events_without_follow_is_allowed(echo_cli):
    """events without -f or --follow is allowed: bounded events are fine."""
    result = ac_tool.execute_ac_command(["events", "ac.topsail", "res_abc", "--max-events", "50"])
    assert result["success"] is True
    assert result["error"] is None
    received = json.loads(result["stdout"])
    assert received == ["events", "ac.topsail", "res_abc", "--max-events", "50"]


def test_blacklist_check_is_data_driven():
    """DENY_PATTERNS is a list of tuples, so adding a denied command is one entry."""
    assert isinstance(ac_tool.DENY_PATTERNS, list)
    assert len(ac_tool.DENY_PATTERNS) >= 4
    for entry in ac_tool.DENY_PATTERNS:
        assert isinstance(entry, tuple)
        assert len(entry) == 2
        assert isinstance(entry[0], str)
        assert isinstance(entry[1], str)


def test_blacklist_check_function_exists():
    """_check_blacklist is a callable that returns None or an error string."""
    assert callable(ac_tool._check_blacklist)
    assert ac_tool._check_blacklist(["list"]) is None
    assert ac_tool._check_blacklist(["logs", "-f"]) is not None


def test_blacklist_error_message_is_clear(echo_cli):
    """The error message names the command and option, so the caller knows why."""
    result = ac_tool.execute_ac_command(["logs", "ac.topsail", "res_abc", "-f"])
    assert "blacklisted" in result["error"].lower()
    assert "logs" in result["error"]
    assert "-f" in result["error"]


def test_blacklist_runs_before_cli_launch(echo_cli):
    """A denied command never reaches the CLI: the stub would echo argv if it ran."""
    # If the CLI ran, it would print the argv as JSON. Instead, we get an error.
    result = ac_tool.execute_ac_command(["events", "ac.topsail", "res_abc", "--follow"])
    assert result["success"] is False
    assert result["stdout"] == ""
    assert result["stderr"] == ""
    assert result["error"].startswith("blacklisted-command:")