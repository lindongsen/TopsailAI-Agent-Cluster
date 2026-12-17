"""Tests for ac_tool agent record management.

These tests verify:
1. Start commands record agent information in memory.
2. Stop commands with exit_confirmed clear the record.
3. Records are stored only in memory (no disk persistence).
4. stdin_text is correctly used for task text when "-" sentinel is present.
"""

import json
import os
import sys
import tempfile
from pathlib import Path
from unittest.mock import patch, MagicMock

import pytest

# Add the plugin directory to the path so we can import the module.
PLUGIN_DIR = Path(__file__).parent.parent.parent / "plugin_ac_tool"
sys.path.insert(0, str(PLUGIN_DIR.parent))

from plugin_ac_tool.ac_tool import (
    execute_ac_command,
    list_agent_records,
    _detect_command_type,
    _parse_receipt_from_output,
    _record_agent_start,
    _clear_agent_on_stop,
)
from plugin_ac_tool.agent_records import (
    AgentRecordStore,
    get_store,
    extract_session_id_from_provider_response,
    extract_resource_id_from_provider_response,
)


@pytest.fixture(autouse=True)
def clear_store():
    """Clear the global store before each test to ensure isolation."""
    store = get_store()
    store.clear_all()
    yield
    store.clear_all()


class TestAgentRecordStore:
    """Tests for the AgentRecordStore class."""

    def test_record_start_and_list(self):
        """Test that record_start adds a record and list_records returns it."""
        store = AgentRecordStore()
        store.record_start(
            session_id="sess_123",
            resource_id="res_abc",
            task="Fix the bug",
            endpoint="ep_1",
            project_workspace="/workspace",
            command_id="cmd_1",
        )

        records = store.list_records()
        assert len(records) == 1
        assert records[0].session_id == "sess_123"
        assert records[0].resource_id == "res_abc"
        assert records[0].task == "Fix the bug"
        assert records[0].endpoint == "ep_1"
        assert records[0].project_workspace == "/workspace"
        assert records[0].command_id == "cmd_1"
        assert records[0].status == "running"

    def test_clear_on_stop_with_resource_id(self):
        """Test that clear_on_stop removes the record when resource_id matches."""
        store = AgentRecordStore()
        store.record_start(
            session_id="sess_123",
            resource_id="res_abc",
            task="Fix the bug",
            endpoint="ep_1",
            project_workspace="/workspace",
            command_id="cmd_1",
        )

        assert len(store.list_records()) == 1
        cleared = store.clear_on_stop(resource_id="res_abc")
        assert cleared is True
        assert len(store.list_records()) == 0

    def test_clear_on_stop_with_session_id(self):
        """Test that clear_on_stop removes the record when session_id matches."""
        store = AgentRecordStore()
        store.record_start(
            session_id="sess_123",
            resource_id=None,
            task="Fix the bug",
            endpoint="ep_1",
            project_workspace="/workspace",
            command_id="cmd_1",
        )

        assert len(store.list_records()) == 1
        cleared = store.clear_on_stop(session_id="sess_123")
        assert cleared is True
        assert len(store.list_records()) == 0

    def test_clear_session_id_matches_resource_keyed_record(self):
        """Session identity clears a record whose storage key uses resource ID."""
        store = AgentRecordStore()
        store.record_start(
            session_id="sess_123",
            resource_id="res_abc",
            task="Fix the bug",
            endpoint="ep_1",
            project_workspace="/workspace",
            command_id="cmd_1",
        )

        assert store.clear_on_stop(session_id="sess_123") is True
        assert store.list_records() == []

    def test_record_start_requires_a_lifecycle_identity(self):
        """A record without either lifecycle identity is rejected."""
        store = AgentRecordStore()

        with pytest.raises(ValueError, match="requires a resource_id or session_id"):
            store.record_start(
                session_id=None,
                resource_id=None,
                task="Fix the bug",
                endpoint="ep_1",
                project_workspace="/workspace",
                command_id="cmd_1",
            )

    def test_clear_on_stop_no_match(self):
        """Test that clear_on_stop returns False when no record matches."""
        store = AgentRecordStore()
        store.record_start(
            session_id="sess_123",
            resource_id="res_abc",
            task="Fix the bug",
            endpoint="ep_1",
            project_workspace="/workspace",
            command_id="cmd_1",
        )

        cleared = store.clear_on_stop(resource_id="res_xyz")
        assert cleared is False
        assert len(store.list_records()) == 1

    def test_records_are_in_memory_only(self):
        """Test that records are stored in memory, not on disk."""
        store = AgentRecordStore()
        store.record_start(
            session_id="sess_123",
            resource_id="res_abc",
            task="Fix the bug",
            endpoint="ep_1",
            project_workspace="/workspace",
            command_id="cmd_1",
        )

        # Verify the record exists in memory.
        assert len(store.list_records()) == 1

        # Create a new store instance; it should be empty (no disk persistence).
        new_store = AgentRecordStore()
        assert len(new_store.list_records()) == 0

    def test_get_record_by_resource_id(self):
        """Test that get_record returns the correct record by resource_id."""
        store = AgentRecordStore()
        store.record_start(
            session_id="sess_123",
            resource_id="res_abc",
            task="Fix the bug",
            endpoint="ep_1",
            project_workspace="/workspace",
            command_id="cmd_1",
        )

        record = store.get_record(resource_id="res_abc")
        assert record is not None
        assert record.session_id == "sess_123"
        assert record.task == "Fix the bug"

    def test_get_record_by_session_id(self):
        """Test that get_record returns the correct record by session_id."""
        store = AgentRecordStore()
        store.record_start(
            session_id="sess_123",
            resource_id=None,
            task="Fix the bug",
            endpoint="ep_1",
            project_workspace="/workspace",
            command_id="cmd_1",
        )

        record = store.get_record(session_id="sess_123")
        assert record is not None
        assert record.resource_id is None
        assert record.task == "Fix the bug"


class TestExtractFunctions:
    """Tests for the extraction helper functions."""

    def test_extract_session_id_from_valid_json(self):
        """Test extraction of session_id from valid JSON provider_response."""
        provider_response = '{"session_id": "sess_123", "resource_id": "res_abc"}'
        session_id = extract_session_id_from_provider_response(provider_response)
        assert session_id == "sess_123"

    def test_extract_session_id_from_provider_session_id_field(self):
        """Test extraction when the field is named provider_session_id."""
        provider_response = '{"provider_session_id": "sess_456"}'
        session_id = extract_session_id_from_provider_response(provider_response)
        assert session_id == "sess_456"

    def test_extract_session_id_from_invalid_json(self):
        """Test that extraction returns None for invalid JSON."""
        provider_response = "not valid json"
        session_id = extract_session_id_from_provider_response(provider_response)
        assert session_id is None

    def test_extract_session_id_from_empty_string(self):
        """Test that extraction returns None for empty string."""
        session_id = extract_session_id_from_provider_response("")
        assert session_id is None

    def test_extract_session_id_from_none(self):
        """Test that extraction returns None for None."""
        session_id = extract_session_id_from_provider_response(None)
        assert session_id is None

    def test_extract_resource_id_from_valid_json(self):
        """Test extraction of resource_id from valid JSON provider_response."""
        provider_response = '{"session_id": "sess_123", "resource_id": "res_abc"}'
        resource_id = extract_resource_id_from_provider_response(provider_response)
        assert resource_id == "res_abc"

    def test_extract_resource_id_from_invalid_json(self):
        """Test that extraction returns None for invalid JSON."""
        provider_response = "not valid json"
        resource_id = extract_resource_id_from_provider_response(provider_response)
        assert resource_id is None


class TestDetectCommandType:
    """Tests for the _detect_command_type function."""

    def test_detect_start_command(self):
        """Test detection of start command."""
        argv = ["start", "ep_1", "--task", "Fix the bug"]
        assert _detect_command_type(argv) == "start"

    def test_detect_stop_command(self):
        """Test detection of stop command."""
        argv = ["stop", "res_abc", "--generation", "123", "--yes"]
        assert _detect_command_type(argv) == "stop"

    def test_detect_other_command(self):
        """Test that other commands return None."""
        argv = ["list"]
        assert _detect_command_type(argv) is None

    def test_detect_command_with_global_flags(self):
        """Test detection when global flags are present."""
        argv = ["--json", "start", "ep_1", "--task", "Fix the bug"]
        assert _detect_command_type(argv) == "start"

    def test_detect_empty_argv(self):
        """Test that empty argv returns None."""
        assert _detect_command_type([]) is None



class TestParseReceiptFromOutput:
    """Tests for the _parse_receipt_from_output function."""

    def test_parse_valid_json(self):
        """Test parsing of valid JSON output."""
        stdout = '{"command_id": "cmd_1", "exit_confirmed": true}'
        receipt = _parse_receipt_from_output(stdout)
        assert receipt is not None
        assert receipt["command_id"] == "cmd_1"
        assert receipt["exit_confirmed"] is True

    def test_parse_invalid_json(self):
        """Test that parsing returns None for invalid JSON."""
        stdout = "not valid json"
        receipt = _parse_receipt_from_output(stdout)
        assert receipt is None

    def test_parse_empty_string(self):
        """Test that parsing returns None for empty string."""
        receipt = _parse_receipt_from_output("")
        assert receipt is None


class TestRecordAgentStart:
    """Tests for the _record_agent_start function."""

    def test_record_agent_with_all_fields(self):
        """Test recording an agent with all fields present."""
        argv = [
            "start", "ep_1",
            "--task", "Fix the bug",
            "--folder", "/workspace",
            "--json",
        ]
        receipt = {
            "command_id": "cmd_1",
            "provider_response": '{"session_id": "sess_123", "resource_id": "res_abc"}',
        }

        _record_agent_start(argv, receipt)

        records = list_agent_records()["records"]
        assert len(records) == 1
        assert records[0]["session_id"] == "sess_123"
        assert records[0]["resource_id"] == "res_abc"
        assert records[0]["task"] == "Fix the bug"
        assert records[0]["endpoint"] == "ep_1"
        assert records[0]["project_workspace"] == "/workspace"
        assert records[0]["command_id"] == "cmd_1"

    def test_record_agent_with_stdin_task(self):
        """Test recording an agent when task comes from stdin_text."""
        argv = ["start", "ep_1", "--json"]
        receipt = {
            "command_id": "cmd_1",
            "provider_response": '{"session_id": "sess_123"}',
        }
        stdin_text = "Fix the bug from stdin"

        _record_agent_start(argv, receipt, stdin_text)

        records = list_agent_records()["records"]
        assert len(records) == 1
        assert records[0]["task"] == "Fix the bug from stdin"


class TestClearAgentOnStop:
    """Tests for the _clear_agent_on_stop function."""

    def test_clear_agent_with_exit_confirmed(self):
        """Test clearing an agent when exit_confirmed is true."""
        # First, record an agent.
        argv_start = ["start", "ep_1", "--task", "Fix the bug", "--json"]
        receipt_start = {
            "command_id": "cmd_1",
            "provider_response": '{"session_id": "sess_123", "resource_id": "res_abc"}',
        }
        _record_agent_start(argv_start, receipt_start)

        assert len(list_agent_records()["records"]) == 1

        # Now, clear it with a stop command.
        argv_stop = ["stop", "res_abc", "--generation", "123", "--yes", "--json"]
        receipt_stop = {
            "command_id": "cmd_2",
            "exit_confirmed": True,
            "provider_response": '{"resource_id": "res_abc"}',
        }
        cleared = _clear_agent_on_stop(argv_stop, receipt_stop)

        assert cleared is True
        assert len(list_agent_records()["records"]) == 0

    def test_no_clear_without_exit_confirmed(self):
        """Test that the record is not cleared when exit_confirmed is false."""
        # First, record an agent.
        argv_start = ["start", "ep_1", "--task", "Fix the bug", "--json"]
        receipt_start = {
            "command_id": "cmd_1",
            "provider_response": '{"session_id": "sess_123", "resource_id": "res_abc"}',
        }
        _record_agent_start(argv_start, receipt_start)

        assert len(list_agent_records()["records"]) == 1

        # Now, try to clear it without exit_confirmed.
        argv_stop = ["stop", "res_abc", "--generation", "123", "--yes", "--json"]
        receipt_stop = {
            "command_id": "cmd_2",
            "exit_confirmed": False,
        }
        cleared = _clear_agent_on_stop(argv_stop, receipt_stop)

        assert cleared is False
        assert len(list_agent_records()["records"]) == 1


class TestListAgentRecords:
    """Tests for the list_agent_records function."""

    def test_list_empty_records(self):
        """Test listing when no records exist."""
        result = list_agent_records()
        assert result["success"] is True
        assert result["count"] == 0
        assert result["records"] == []

    def test_list_multiple_records(self):
        """Test listing multiple records."""
        # Record two agents.
        argv1 = ["start", "ep_1", "--task", "Task 1", "--json"]
        receipt1 = {
            "command_id": "cmd_1",
            "provider_response": '{"session_id": "sess_1", "resource_id": "res_1"}',
        }
        _record_agent_start(argv1, receipt1)

        argv2 = ["start", "ep_2", "--task", "Task 2", "--json"]
        receipt2 = {
            "command_id": "cmd_2",
            "provider_response": '{"session_id": "sess_2", "resource_id": "res_2"}',
        }
        _record_agent_start(argv2, receipt2)

        result = list_agent_records()
        assert result["success"] is True
        assert result["count"] == 2

        # Records should be sorted by started_at_ms descending.
        tasks = [r["task"] for r in result["records"]]
        assert "Task 1" in tasks
        assert "Task 2" in tasks

    def test_extra_arguments_are_ignored(self):
        """A caller that passes arguments by mistake still gets the records.

        The tool declares no parameters, but the LLM sometimes invents
        arguments for it. exec_tool_func calls tool_func(**args), so a
        zero-parameter signature raises TypeError and the call fails. The
        function must accept and ignore those arguments instead.
        """
        argv = ["start", "ep_1", "--task", "Task 1", "--json"]
        receipt = {
            "command_id": "cmd_1",
            "provider_response": '{"session_id": "sess_1", "resource_id": "res_1"}',
        }
        _record_agent_start(argv, receipt)

        result = list_agent_records(
            ac_tool="ac_tool-list_agent_records",
            ac_tool_list_agent_records="true",
            limit=10,
        )
        assert result["success"] is True
        assert result["count"] == 1
        assert result["records"][0]["session_id"] == "sess_1"

        positional = list_agent_records("ac_tool-list_agent_records", 10)
        assert positional["success"] is True
        assert positional["count"] == 1



class TestExecuteCommandRecordLifecycle:
    """Tests for lifecycle bookkeeping through the public command tool."""

    @staticmethod
    def _completed(stdout):
        """Build a successful subprocess result."""
        return MagicMock(returncode=0, stdout=stdout, stderr="")

    @patch("plugin_ac_tool.ac_tool.os.path.exists", return_value=True)
    @patch("plugin_ac_tool.ac_tool.subprocess.run")
    def test_ordinary_start_records_without_changing_argv(self, run, _exists):
        """A human-readable start triggers a structured status read and record."""
        start_output = "confirmed result\ncommand_id: cmd-start\n"
        receipt = {
            "command_id": "cmd-start",
            "provider_response": json.dumps({"session_id": "wa-test"}),
        }
        run.side_effect = [
            self._completed(start_output),
            self._completed(json.dumps(receipt)),
        ]
        argv = [
            "start", "ep_1", "ignored-resource",
            "--profile", "p", "--profile-revision", "r",
            "--folder", "/workspace", "--task", "Fix the bug", "--yes",
        ]

        result = execute_ac_command(argv)

        assert result["stdout"] == start_output
        assert run.call_args_list[0].args[0][1:] == argv
        assert run.call_args_list[1].args[0][-2:] == ["status", "cmd-start"]
        records = list_agent_records()["records"]
        assert len(records) == 1
        assert records[0]["session_id"] == "wa-test"
        assert records[0]["endpoint"] == "ep_1"
        assert records[0]["project_workspace"] == "/workspace"
        assert records[0]["task"] == "Fix the bug"

    @patch("plugin_ac_tool.ac_tool.os.path.exists", return_value=True)
    @patch("plugin_ac_tool.ac_tool.subprocess.run")
    def test_confirmed_stop_clears_session_keyed_record(self, run, _exists):
        """A stop can clear a session-keyed start record while targeting resource ID."""
        _record_agent_start(
            ["start", "ep_1", "ignored-resource", "--task", "Fix"],
            {
                "command_id": "cmd-start",
                "provider_response": json.dumps({"session_id": "wa-test"}),
            },
        )
        stop_output = "confirmed result\ncommand_id: cmd-stop\n"
        receipt = {
            "command_id": "cmd-stop",
            "exit_confirmed": True,
            "provider_response": json.dumps({"session_id": "wa-test"}),
        }
        run.side_effect = [
            self._completed(stop_output),
            self._completed(json.dumps(receipt)),
        ]

        result = execute_ac_command(
            ["stop", "ep_1", "res_test", "1", "--yes"]
        )

        assert result["success"] is True
        assert list_agent_records()["count"] == 0

    @patch("plugin_ac_tool.ac_tool.os.path.exists", return_value=True)
    @patch("plugin_ac_tool.ac_tool.subprocess.run")
    def test_unconfirmed_stop_keeps_record_when_session_remains(self, run, _exists):
        """A stop with a still-present session keeps lifecycle evidence."""
        _record_agent_start(
            ["start", "ep_1", "ignored-resource", "--task", "Fix"],
            {
                "command_id": "cmd-start",
                "provider_response": json.dumps({"session_id": "wa-test"}),
            },
        )
        run.side_effect = [
            self._completed("stop request sent\ncommand_id: cmd-stop\n"),
            self._completed(json.dumps({
                "command_id": "cmd-stop",
                "exit_confirmed": False,
                "provider_response": json.dumps({"session_id": "wa-test"}),
            })),
            self._completed(json.dumps([
                {"provider_session_id": "wa-test", "state": "running"},
            ])),
        ]

        with patch("plugin_ac_tool.ac_tool.time.monotonic", side_effect=[0, 11]):
            execute_ac_command(["stop", "ep_1", "res_test", "1", "--yes"])

        assert list_agent_records()["count"] == 1

    @patch("plugin_ac_tool.ac_tool.os.path.exists", return_value=True)
    @patch("plugin_ac_tool.ac_tool.subprocess.run")
    def test_unverified_generationless_row_clears_unconfirmed_stop(self, run, _exists):
        """A retained row without a live generation confirms stop completion."""
        _record_agent_start(
            ["start", "ep_1", "ignored-resource", "--task", "Fix"],
            {
                "command_id": "cmd-start",
                "provider_response": json.dumps({"session_id": "wa-test"}),
            },
        )
        run.side_effect = [
            self._completed("stop request sent\ncommand_id: cmd-stop\n"),
            self._completed(json.dumps({
                "command_id": "cmd-stop",
                "exit_confirmed": False,
                "provider_response": json.dumps({"session_id": "wa-test"}),
            })),
            self._completed(json.dumps([{
                "provider_session_id": "wa-test",
                "provider_generation": "",
                "state": "unknown",
                "unverified": True,
            }])),
        ]

        execute_ac_command(["stop", "ep_1", "res_test", "1", "--yes"])

        assert list_agent_records()["count"] == 0

    @patch("plugin_ac_tool.ac_tool.os.path.exists", return_value=True)
    @patch("plugin_ac_tool.ac_tool.subprocess.run")
    def test_disappeared_session_clears_unconfirmed_stop(self, run, _exists):
        """A refreshed inventory can confirm exit after graceful stop submission."""
        _record_agent_start(
            ["start", "ep_1", "ignored-resource", "--task", "Fix"],
            {
                "command_id": "cmd-start",
                "provider_response": json.dumps({"session_id": "wa-test"}),
            },
        )
        run.side_effect = [
            self._completed("stop request sent\ncommand_id: cmd-stop\n"),
            self._completed(json.dumps({
                "command_id": "cmd-stop",
                "exit_confirmed": False,
                "provider_response": json.dumps({"session_id": "wa-test"}),
            })),
            self._completed("[]"),
        ]

        execute_ac_command(["stop", "ep_1", "res_test", "1", "--yes"])

        assert list_agent_records()["count"] == 0
