"""Agent lifecycle parsing and process-local record updates for ac_tool."""

from __future__ import annotations

import json
from typing import Any

from topsailai.logger import logger

from .agent_records import (
    extract_resource_id_from_provider_response,
    extract_session_id_from_provider_response,
    get_store,
)


_VALUE_OPTIONS = {
    "--auth-mode", "--endpoint", "--endpoint-token", "--event-types",
    "--exclude-event-types", "--folder", "--generation", "--limit", "--lines",
    "--max-bytes", "--max-chars", "--max-events", "--max-tokens", "--profile",
    "--profile-revision", "--server-profile", "--server-url", "--session",
    "--task", "--token", "--wait-timeout-ms", "-c", "-n", "-s", "-t",
}
_SERVER_VALUE_OPTIONS = {
    "--auth-mode", "--endpoint", "--endpoint-token", "--server-profile",
    "--server-url", "--token",
}


def detect_command_type(argv: list[str]) -> str | None:
    """Detect a start or stop command without treating option values as commands."""
    index = 0
    while index < len(argv):
        arg = argv[index]
        if arg in _VALUE_OPTIONS:
            index += 2
            continue
        if arg in ("start", "stop"):
            return arg
        index += 1
    return None


def parse_receipt_from_output(stdout: str) -> dict[str, Any] | None:
    """Parse a JSON receipt from CLI stdout."""
    if not stdout:
        return None
    try:
        data = json.loads(stdout)
    except (json.JSONDecodeError, TypeError, ValueError):
        return None
    return data if isinstance(data, dict) else None


def command_id_from_output(stdout: str) -> str | None:
    """Extract the durable command ID from an ordinary rendered receipt."""
    for line in stdout.splitlines():
        key, separator, value = line.partition(":")
        if separator and key.strip() == "command_id" and value.strip():
            return value.strip()
    return None


def status_options(argv: list[str]) -> list[str]:
    """Keep the Server-selection options needed to query the same command."""
    result: list[str] = []
    index = 0
    while index < len(argv):
        if argv[index] in _SERVER_VALUE_OPTIONS and index + 1 < len(argv):
            result.extend(argv[index:index + 2])
            index += 2
            continue
        index += 1
    return result


def command_positionals(argv: list[str], command: str) -> list[str]:
    """Return positional values following one command, excluding option values."""
    try:
        index = argv.index(command) + 1
    except ValueError:
        return []
    positionals: list[str] = []
    while index < len(argv):
        arg = argv[index]
        if arg in _VALUE_OPTIONS:
            index += 2
            continue
        if arg.startswith("-"):
            index += 1
            continue
        positionals.append(arg)
        index += 1
    return positionals


def option_value(argv: list[str], option: str) -> str | None:
    """Return the value following one option."""
    try:
        index = argv.index(option)
    except ValueError:
        return None
    if index + 1 >= len(argv):
        return None
    return argv[index + 1]


def record_agent_start(
    argv: list[str],
    receipt: dict[str, Any],
    stdin_text: str | None = None,
) -> None:
    """Record an agent after a successful start command."""
    positionals = command_positionals(argv, "start")
    endpoint = positionals[0] if positionals else None
    task = option_value(argv, "--task")
    if task == "-" or task is None:
        task = stdin_text or (positionals[2] if len(positionals) > 2 else "")

    provider_response = receipt.get("provider_response")
    session_id = extract_session_id_from_provider_response(provider_response)
    resource_id = extract_resource_id_from_provider_response(provider_response)
    if not session_id and not resource_id:
        logger.warning(
            "Agent Cluster start %s returned no trackable agent identity",
            receipt.get("command_id", ""),
        )
        return

    get_store().record_start(
        session_id=session_id,
        resource_id=resource_id,
        task=task or "",
        endpoint=endpoint,
        project_workspace=option_value(argv, "--folder"),
        command_id=receipt.get("command_id"),
    )


def clear_agent_on_stop(argv: list[str], receipt: dict[str, Any]) -> bool:
    """Clear a record only after a stop receipt confirms process exit."""
    if not receipt.get("exit_confirmed", False):
        return False

    provider_response = receipt.get("provider_response")
    session_id = extract_session_id_from_provider_response(provider_response)
    resource_id = extract_resource_id_from_provider_response(provider_response)
    positionals = command_positionals(argv, "stop")
    if not resource_id and len(positionals) > 1 and positionals[1].startswith("res_"):
        resource_id = positionals[1]
    return get_store().clear_on_stop(
        resource_id=resource_id,
        session_id=session_id,
    )
