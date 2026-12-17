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
    _ensure_json_flag,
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


class TestEnsureJsonFlag:
    """Tests for the _ensure_json_flag function."""

    def test_add_json_flag_when_absent(self):
        """Test that --json is added when absent."""
        argv = ["start", "ep_1", "--task", "Fix the bug"]
        result = _ensure_json_flag(argv)
        assert "--json" in result
        assert result[-1] == "--json"

    def test_no_duplicate_json_flag(self):
        """Test that --json is not duplicated when already present."""
        argv = ["start", "ep_1", "--json", "--task", "Fix the bug"]
        result = _ensure_json_flag(argv)
        assert result.count("--json") == 1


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
            "--project-workspace", "/workspace",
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


# Note: Integration tests with actual CLI execution are not included here
# because they require a running Agent Cluster endpoint. The unit tests above
# verify the record management logic in isolation.