'''
Author: DawsonLin
Email: lin_dongsen@126.com
Created: 2026-12-08
Purpose: Execute Agent Cluster (ac) commands for the Manager agent.
Env:
@AGENT_CLUSTER_CLI_PATH: optional, path to the agent-cluster-cli binary. Agent Cluster
    installs under /opt/agent-cluster/ by default, so the binary is the
    bin/agent-cluster-cli entry inside that deployment root; set this variable
    when the deployment root differs.
'''
import json
import os
import subprocess
from typing import Any
from topsailai.logger import logger
from topsailai.utils import env_tool
from topsailai.tools.tool_utils.parameter import (
    resolve_finite_int,
    resolve_json_container,
)
from .agent_records import (
    get_store,
    extract_session_id_from_provider_response,
    extract_resource_id_from_provider_response,
)

# Agent Cluster installs under /opt/agent-cluster/ by default; the CLI is the
# bin/agent-cluster-cli entry inside that deployment root. Override the whole
# path with AGENT_CLUSTER_CLI_PATH when the deployment root differs.
DEFAULT_CLI_PATH = "/opt/agent-cluster/bin/agent-cluster-cli"

# Blacklist of denied command+option patterns. Each entry is a tuple of
# (command, option) where command is the CLI subcommand (e.g. "logs") and
# option is the denied flag (e.g. "-f" or "--follow"). A command is denied
# when the command word appears in argv AND any of its denied options also
# appears. Adding a new denied command is one entry here; no code change is
# needed. The check runs before the CLI binary is launched, so a denied
# command never reaches the child process.
DENY_PATTERNS: list[tuple[str, str]] = [
    ("logs", "-f"),
    ("logs", "--follow"),
    ("events", "-f"),
    ("events", "--follow"),
]


def _check_blacklist(argv: list[str]) -> str | None:
    """Return an error message when argv matches a denied pattern, else None.

    The check is data-driven: it scans DENY_PATTERNS and reports the first
    match. A command is denied only when both the command word and the denied
    option appear in argv, so `logs -n 100` is allowed while `logs -f` is not.
    """
    for command, option in DENY_PATTERNS:
        if command in argv and option in argv:
            return (
                f"command '{command}' with option '{option}' is blacklisted; "
                f"follow/streaming commands are not allowed through this tool"
            )
    return None

# Environment variable keys that contain tokens (never print these)
TOKEN_ENV_KEYS = {
    "AGENT_CLUSTER_CLI_ENDPOINT_TOKENS",
    "OPENAI_API_KEY",
    "OPENAI_API_BASE",
}


def _get_cli_path() -> str:
    """Get the path to agent-cluster-cli from environment or default."""
    return env_tool.EnvReaderInstance.get("AGENT_CLUSTER_CLI_PATH") or DEFAULT_CLI_PATH


def _sanitize_output(output: str) -> str:
    """Remove any token-like patterns from output before returning."""
    # This is a basic sanitization; in practice, agent-cluster-cli should not
    # output tokens, but we add this as a safety measure.
    # Token patterns: sk-*, op-*, etc.
    import re
    # Remove sk- prefixed tokens (OpenAI-style)
    output = re.sub(r'sk-[a-zA-Z0-9]{20,}', 'sk-***REDACTED***', output)
    # Remove op- prefixed tokens (Agent Cluster operator tokens)
    output = re.sub(r'op-[a-zA-Z0-9._-]{20,}', 'op-***REDACTED***', output)
    return output


def _resolve_argv(argv: Any) -> tuple[list[str] | None, str | None]:
    """Validate an argv list so every argument reaches the CLI unchanged.

    A list is the accepted form: each element occupies exactly one argv slot,
    so a payload containing spaces, newlines, quotes, or shell metacharacters
    is passed through verbatim. A JSON-encoded array string is parsed as JSON
    for a caller that serializes the list. A plain command string is rejected
    because splitting it would need quoting rules that mangle such payloads.
    """
    if isinstance(argv, str):
        # Accept a JSON-encoded list, because a caller may serialize the array.
        # Never accept a plain command string: that is the form this tool
        # deliberately stopped supporting.
        if argv.lstrip().startswith("["):
            parsed, error = resolve_json_container(argv, "argv", list)
            if error:
                return None, error["reason"]
            argv = parsed
        else:
            return None, (
                "argv must be a list of strings, one element per argument; "
                "a command string is not accepted"
            )
    if not isinstance(argv, list):
        return None, f"argv must be a list of strings, got {type(argv).__name__}"
    if not argv:
        return None, "argv must not be empty"

    resolved: list[str] = []
    for index, item in enumerate(argv):
        if not isinstance(item, str):
            return None, f"argv[{index}] must be a string, got {type(item).__name__}"
        if "\x00" in item:
            return None, f"argv[{index}] must not contain a NUL byte"
        resolved.append(item)
    return resolved, None

def _detect_command_type(argv: list[str]) -> str | None:
    """Detect the command type from argv.

    Returns "start", "stop", or None for other commands.
    """
    if not argv:
        return None
    # The command is typically the first non-flag argument.
    # Skip global flags like --json, --yes, etc.
    for arg in argv:
        if arg.startswith("-"):
            continue
        # Found the first non-flag argument; this is the command.
        cmd = arg.lower()
        if cmd in ("start", "stop"):
            return cmd
        # Other commands like list, info, btw, etc. are not tracked.
        return None
    return None


def _ensure_json_flag(argv: list[str]) -> list[str]:
    """Ensure --json is present in argv for start/stop commands.

    This allows reliable parsing of the receipt for record management.
    """
    if "--json" in argv:
        return argv
    # Add --json at the end; the CLI accepts global flags anywhere.
    return argv + ["--json"]


def _parse_receipt_from_output(stdout: str) -> dict[str, Any] | None:
    """Parse the JSON receipt from CLI stdout.

    Returns the parsed receipt dict, or None if parsing fails.
    """
    if not stdout:
        return None
    try:
        # The CLI with --json outputs indented JSON.
        # Try to parse the entire output as JSON.
        data = json.loads(stdout)
        if isinstance(data, dict):
            return data
    except (json.JSONDecodeError, TypeError, ValueError):
        pass
    return None


def _record_agent_start(
    argv: list[str],
    receipt: dict[str, Any],
    stdin_text: str | None = None,
) -> None:
    """Record an agent after a successful start command.

    Extracts session_id, resource_id, task, endpoint, and project_workspace
    from the argv and receipt, then stores the record.
    """
    # Extract endpoint and task from argv.
    # The start command format is: start <endpoint> <resource_id> [flags...]
    # or: start <endpoint> --profile <profile> --task <task> [flags...]
    endpoint = None
    resource_id = None
    task = None
    project_workspace = None

    # Parse argv to extract endpoint and other parameters.
    i = 0
    while i < len(argv):
        arg = argv[i]
        if arg == "start":
            # Next non-flag argument is the endpoint.
            i += 1
            while i < len(argv) and argv[i].startswith("-"):
                i += 1
            if i < len(argv):
                endpoint = argv[i]
        elif arg == "--task" and i + 1 < len(argv):
            task = argv[i + 1]
            i += 1
        elif arg == "--project-workspace" and i + 1 < len(argv):
            project_workspace = argv[i + 1]
            i += 1
        elif arg == "--resource-id" and i + 1 < len(argv):
            resource_id = argv[i + 1]
            i += 1
        i += 1

    # If task is not in argv, it might be in stdin_text (when "-" sentinel is used).
    if task is None and stdin_text:
        task = stdin_text

    # Extract session_id and resource_id from the receipt's provider_response.
    provider_response = receipt.get("provider_response")
    session_id_from_receipt = extract_session_id_from_provider_response(provider_response)
    resource_id_from_receipt = extract_resource_id_from_provider_response(provider_response)

    # Prefer resource_id from receipt over argv.
    if resource_id_from_receipt:
        resource_id = resource_id_from_receipt

    # Extract command_id from the receipt.
    command_id = receipt.get("command_id")

    # Record the agent.
    store = get_store()
    store.record_start(
        session_id=session_id_from_receipt,
        resource_id=resource_id,
        task=task or "",
        endpoint=endpoint,
        project_workspace=project_workspace,
        command_id=command_id,
    )


def _clear_agent_on_stop(
    argv: list[str],
    receipt: dict[str, Any],
) -> bool:
    """Clear an agent record after a successful stop command with exit confirmation.

    Returns True if a record was cleared, False otherwise.
    """
    # Check if exit is confirmed.
    exit_confirmed = receipt.get("exit_confirmed", False)
    if not exit_confirmed:
        return False

    # Extract resource_id from argv or receipt.
    resource_id = None
    for i, arg in enumerate(argv):
        if arg == "--resource-id" and i + 1 < len(argv):
            resource_id = argv[i + 1]
            break

    # Try to extract from receipt's provider_response.
    provider_response = receipt.get("provider_response")
    resource_id_from_receipt = extract_resource_id_from_provider_response(provider_response)
    if resource_id_from_receipt:
        resource_id = resource_id_from_receipt

    # Also try session_id from argv (for stop commands that use session_id).
    session_id = None
    for i, arg in enumerate(argv):
        # The stop command format is: stop <resource_id> --generation <gen> --yes
        # or: stop --session-id <sid> --generation <gen> --yes
        if arg == "--session-id" and i + 1 < len(argv):
            session_id = argv[i + 1]
            break

    # If no resource_id or session_id, try to extract from the command's target.
    # The stop command typically has the resource_id as a positional argument.
    if not resource_id and not session_id:
        # Look for a positional argument that looks like a resource_id (res_xxx).
        for arg in argv:
            if arg.startswith("res_"):
                resource_id = arg
                break

    store = get_store()
    return store.clear_on_stop(resource_id=resource_id, session_id=session_id)

def execute_ac_command(
        argv: list[str],
        timeout: int = 120,
        stdin_text: str | None = None,
) -> dict[str, Any]:
    """
    Execute an Agent Cluster command and return the result.

    The command is an argv list, never a shell command line. No shell runs, so
    nothing is re-split, globbed, or expanded: each element reaches the CLI
    exactly as written. A pipe, a redirect, a variable, or a wildcard is an
    ordinary argument, not an operator.

    A task text is just another argv element. Put it in the list, either as the
    value of --task or as the positional the command accepts, and it arrives
    verbatim: newlines, quotes, spaces, and shell metacharacters need no
    quoting or escaping, because no shell and no splitter ever sees them.

    A long or quote-heavy payload can travel on standard input instead. Write
    the CLI's "-" sentinel in the text slot and pass the payload as stdin_text:
    the text is written to the child's stdin and the CLI reads it, so the
    payload never becomes an argv element and never needs quoting. The CLI
    trims one trailing newline, so a payload without one arrives intact.

    When stdin_text is omitted the child runs with stdin closed. That is
    deliberate: a command that reads stdin with nothing to read fails fast with
    "payload must not be empty" instead of blocking on an open pipe. A mutating
    command still needs --yes, because the confirmation gate is never answered
    from stdin.

    Args:
        argv: The command as an argument list, one element per argument, e.g.
              ["list"], ["info", "wa-123456"],
              ["btw", "ac.topsail", "res_abc123", "hello world", "768098538"].
              Never a single command string: a list keeps spaces, newlines,
              quotes, and shell metacharacters inside one argument intact.
              A JSON-encoded array string such as '["list", "--json"]' is also
              accepted, for a caller that serializes the list; it is parsed as
              JSON, never split as a command line.
        timeout: Maximum time to wait for the command (seconds, default 120).
                 A value of 0 or less expires immediately and reports a
                 timeout, so pass a positive number.
        stdin_text: Text written to the child's stdin, or None to close it.
                 Use it with the CLI's "-" sentinel in the text slot, e.g.
                 argv=["btw", "ac.topsail", "res_abc", "-", "768098538"] with
                 stdin_text="the payload". The text is encoded as UTF-8 and
                 written verbatim, so a multi-kilobyte report, a newline, a
                 quote, or a pipe needs no escaping. An empty string is
                 rejected, because the CLI answers it with "payload must not
                 be empty" and the caller would read that as a CLI fault.

    Returns:
        dict with keys:
            - success: bool, true only when the CLI exited 0
            - exit_code: int, the CLI exit status, or -1 when this tool could
              not run the CLI at all
            - stdout: str (sanitized, tokens removed)
            - stderr: str (sanitized, tokens removed)
            - error: str or None, set only when this tool could not run the
              CLI, meaning a timeout or a launch failure. A CLI that ran and
              failed reports success=false and a non-zero exit_code with
              error=None, so read stderr for the reason.

    Examples:
        # A plain command: one element per argument.
        execute_ac_command(["list"])
        execute_ac_command(["info", "wa-123456"])

        # A payload with spaces stays in one slot; no quoting is needed.
        execute_ac_command(["btw", "ac.topsail", "res_abc123", "hello world", "768098538"])

        # A multi-line task is one --task element. The newlines reach the CLI
        # unchanged and nothing needs escaping.
        execute_ac_command([
            "start", "ac.topsail", "res_...", "--profile", "p",
            "--profile-revision", "r",
            "--task", "Fix the failing test.\nThen report the exact command.",
        ])

        # A long report travels on stdin: "-" is the text slot and the
        # generation stays last. Nothing is quoted and nothing is re-split.
        execute_ac_command(
            ["btw", "ac.topsail", "res_abc123", "-", "768098538", "--yes"],
            stdin_text="line one\nline two with a \" quote and a | pipe\n",
        )

    For the complete command grammar, the global options and their placement,
    the --yes confirmation matrix, the --json document shapes, and the argument
    traps that silently change a command's meaning, see skill:
    agent-cluster-cli-noninteractive.
    """
    # Coerce timeout to a finite int. Callers may send a string (the loader
    # schema is untyped without TOOLS_INFO), and subprocess.run computes
    # end_time = time() + timeout, which raises TypeError on a str and never
    # starts the command. Reject non-finite values with a clear error instead.
    timeout_value, timeout_error = resolve_finite_int(timeout, "timeout")
    if timeout_error:
        return {
            "success": False,
            "exit_code": -1,
            "stdout": "",
            "stderr": "",
            "error": f"invalid-timeout: {timeout_error['reason']}",
        }
    timeout = timeout_value

    cli_path = _get_cli_path()

    if not os.path.exists(cli_path):
        return {
            "success": False,
            "exit_code": -1,
            "stdout": "",
            "stderr": "",
            "error": (
                f"agent-cluster-cli not found at {cli_path}; Agent Cluster "
                "installs under /opt/agent-cluster/ by default, so the binary "
                "is bin/agent-cluster-cli inside that deployment root. Set "
                "AGENT_CLUSTER_CLI_PATH when the deployment root differs."
            ),
        }

    resolved_argv, argv_error = _resolve_argv(argv)
    if argv_error:
        return {
            "success": False,
            "exit_code": -1,
            "stdout": "",
            "stderr": "",
            "error": f"invalid-argv: {argv_error}",
        }

    # Refuse a blacklisted command before the CLI binary is launched. The
    # check is data-driven (DENY_PATTERNS), so adding a new denied command is
    # one entry in that list, not a new if-statement here.
    blacklist_error = _check_blacklist(resolved_argv)
    if blacklist_error:
        return {
            "success": False,
            "exit_code": -1,
            "stdout": "",
            "stderr": "",
            "error": f"blacklisted-command: {blacklist_error}",
        }

    # Validate the stdin payload before the CLI runs. An empty string is a
    # caller mistake, not a CLI fault: the CLI answers it with "payload must
    # not be empty", which reads as a cluster error. Reject it here instead.
    if stdin_text is not None:
        if not isinstance(stdin_text, str):
            return {
                "success": False,
                "exit_code": -1,
                "stdout": "",
                "stderr": "",
                "error": (
                    "invalid-stdin_text: must be a string, got "
                    f"{type(stdin_text).__name__}"
                ),
            }
        if not stdin_text:
            return {
                "success": False,
                "exit_code": -1,
                "stdout": "",
                "stderr": "",
                "error": (
                    "invalid-stdin_text: must not be empty; omit it to close "
                    "stdin, or pass the payload the CLI should read"
                ),
            }

    # Detect if this is a start/stop command for record management.
    # The record management only works when the caller explicitly adds --json,
    # so we don't modify the argv here. This preserves the existing behavior
    # where argv is passed through verbatim.
    command_type = _detect_command_type(resolved_argv)

    # Build the full command as a list: the CLI path plus one element per
    # argument. No shell is involved, so nothing is re-split, globbed, or
    # expanded, and each argument arrives exactly as the caller wrote it.
    full_cmd = [cli_path] + resolved_argv

    # Two mutually exclusive stdin modes, chosen by the caller:
    #
    #   stdin_text given  -> stdin is a pipe carrying that text, so the CLI's
    #                        "-" sentinel reads the payload. The pipe is closed
    #                        after the write, so the read reaches EOF and the
    #                        call cannot block.
    #   stdin_text absent -> stdin is DEVNULL. A command that reads stdin then
    #                        fails fast with "payload must not be empty"
    #                        instead of waiting on an open pipe forever.
    #
    # encoding="utf-8" is explicit rather than inherited from the locale: the
    # CLI speaks UTF-8, and a C/POSIX locale would otherwise encode a non-ASCII
    # payload as ASCII and raise UnicodeEncodeError before the CLI ever ran.
    if stdin_text is None:
        stdin_options: dict[str, Any] = {"stdin": subprocess.DEVNULL}
    else:
        stdin_options = {"input": stdin_text}

    try:
        result = subprocess.run(
            full_cmd,
            capture_output=True,
            text=True,
            encoding="utf-8",
            # The task text may carry bytes that are not valid UTF-8; decode
            # them with surrogateescape so the output is never lost to a
            # UnicodeDecodeError.
            errors="surrogateescape",
            timeout=timeout,
            env=os.environ.copy(),  # Inherit environment (includes tokens)
            **stdin_options,
        )
        
        # Sanitize output to remove any tokens
        stdout_clean = _sanitize_output(result.stdout)
        stderr_clean = _sanitize_output(result.stderr)

        # For start/stop commands, parse the receipt and update the agent records.
        # This is best-effort: if parsing fails, the command still succeeds and the
        # caller gets the output; only the record management is affected.
        if command_type in ("start", "stop") and result.returncode == 0:
            receipt = _parse_receipt_from_output(stdout_clean)
            if receipt:
                if command_type == "start":
                    _record_agent_start(resolved_argv, receipt, stdin_text)
                elif command_type == "stop":
                    _clear_agent_on_stop(resolved_argv, receipt)

        return {
            "success": result.returncode == 0,
            "exit_code": result.returncode,
            "stdout": stdout_clean,
            "stderr": stderr_clean,
            "error": None,
        }
        
    except subprocess.TimeoutExpired:
        return {
            "success": False,
            "exit_code": -1,
            "stdout": "",
            "stderr": "",
            "error": f"Command timed out after {timeout} seconds",
        }
    except Exception as e:
        logger.exception(f"Failed to execute ac command: {e}")
        return {
            "success": False,
            "exit_code": -1,
            "stdout": "",
            "stderr": "",
            "error": str(e),
        }


def list_agent_records(*args, **kwargs) -> dict[str, Any]:
    """List all agent records currently tracked in memory.

    This tool returns the in-memory agent records created by successful start
    commands. Records are cleared when a stop command confirms the agent has
    exited. The records are process-local and not persisted to disk.

    Returns:
        dict with keys:
            - success: bool, always true (this tool never fails)
            - records: list of agent records, each with:
                - session_id: str or None, provider session ID
                - resource_id: str or None, cluster resource ID
                - task: str, task text sent to the agent
                - endpoint: str or None, endpoint ID
                - project_workspace: str or None, project workspace path
                - command_id: str or None, command ID from the start receipt
                - started_at_ms: int, Unix timestamp in milliseconds
                - status: str, current status ("running")
            - count: int, number of records

    Extra positional and keyword arguments are accepted and ignored: the tool
    takes no parameters, but a caller that passes arguments by mistake must
    still get the record list instead of a TypeError.

    Examples:
        # List all tracked agents.
        list_agent_records()
    """
    store = get_store()
    records = store.list_records()

    # Convert records to dicts for JSON serialization.
    record_dicts = []
    for record in records:
        record_dicts.append({
            "session_id": record.session_id,
            "resource_id": record.resource_id,
            "task": record.task,
            "endpoint": record.endpoint,
            "project_workspace": record.project_workspace,
            "command_id": record.command_id,
            "started_at_ms": record.started_at_ms,
            "status": record.status,
        })

    return {
        "success": True,
        "records": record_dicts,
        "count": len(record_dicts),
    }


# Export the tool for the plugin loader
TOOLS = dict(
    execute_ac_command=execute_ac_command,
    list_agent_records=list_agent_records,
)

# Typed schema for the loader. Without this the loader falls back to an
# untyped schema, callers send a string timeout, and subprocess.run raises
# TypeError before the command starts. Declaring the types here keeps the
# timeout an integer and argv a required array of strings.
TOOLS_INFO = {
    "execute_ac_command": {
        "type": "function",
        "function": {
            "name": "execute_ac_command",
            "description": execute_ac_command.__doc__,
            "parameters": {
                "type": "object",
                "properties": {
                    "argv": {
                        "type": "array",
                        "items": {"type": "string"},
                        "description": (
                            "The agent-cluster-cli command as an argument list, "
                            "one element per argument. Never a single command "
                            "string."
                        ),
                    },
                    "timeout": {"type": "integer", "default": 120},
                    "stdin_text": {
                        "type": "string",
                        "description": (
                            "Text written to the CLI's stdin. Use it with the "
                            "'-' sentinel in the text slot, e.g. "
                            "[\"btw\", \"ac.topsail\", \"res_abc\", \"-\", "
                            "\"768098538\"]. Omit it to close stdin."
                        ),
                    },
                },
                "required": ["argv"],
                "additionalProperties": False,
            },
        },
    },
    "list_agent_records": {
        "type": "function",
        "function": {
            "name": "list_agent_records",
            "description": list_agent_records.__doc__,
            "parameters": {
                "type": "object",
                "properties": {},
                "required": [],
                "additionalProperties": False,
            },
        },
    },
}

# Disabled by default, like ssh_tool and multimodal_readonly_tool: a tool that
# runs cluster commands must be granted explicitly, never inherited.
#
# topsailai/tools/base/init.py checks FLAG_TOOL_ENABLED (lines 61-71) before the
# "+" fallback (lines 73-76), so a member whose .env says "ssh_tool,+" does not
# pick this tool up. The manager lists the module name "ac_tool" in
# TOPSAILAI_ENABLED_TOOLS, which matches at line 52 and returns True before the
# FLAG check runs.
FLAG_TOOL_ENABLED = False
