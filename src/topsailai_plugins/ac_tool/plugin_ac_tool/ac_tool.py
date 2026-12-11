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

import os
import subprocess
from typing import Any
from topsailai.logger import logger
from topsailai.utils import env_tool
from topsailai.tools.tool_utils.parameter import (
    resolve_finite_int,
    resolve_json_container,
)

# Agent Cluster installs under /opt/agent-cluster/ by default; the CLI is the
# bin/agent-cluster-cli entry inside that deployment root. Override the whole
# path with AGENT_CLUSTER_CLI_PATH when the deployment root differs.
DEFAULT_CLI_PATH = "/opt/agent-cluster/bin/agent-cluster-cli"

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


def execute_ac_command(
        argv: list[str],
        timeout: int = 120,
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

    A start command must carry its task text in argv. This tool always runs the
    CLI with stdin closed, so the CLI cannot fall back to reading a task from
    stdin: a start with neither --task nor a positional task fails with
    "payload must not be empty" instead of waiting for input. That closed stdin
    is deliberate, because an open one would make the CLI block on a
    confirmation prompt and hang the call.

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

    # Build the full command as a list: the CLI path plus one element per
    # argument. No shell is involved, so nothing is re-split, globbed, or
    # expanded, and each argument arrives exactly as the caller wrote it.
    full_cmd = [cli_path] + resolved_argv
    
    try:
        result = subprocess.run(
            full_cmd,
            capture_output=True,
            text=True,
            # The task text may carry bytes that are not valid UTF-8; decode
            # them with surrogateescape so the output is never lost to a
            # UnicodeDecodeError.
            errors="surrogateescape",
            timeout=timeout,
            env=os.environ.copy(),  # Inherit environment (includes tokens)
            # The child must never inherit this process's stdin. A start
            # command with no task text makes the CLI read stdin and then wait
            # for a confirmation prompt, which would block the call forever
            # when stdin is an open pipe. DEVNULL makes that read fail fast.
            stdin=subprocess.DEVNULL,
        )
        
        # Sanitize output to remove any tokens
        stdout_clean = _sanitize_output(result.stdout)
        stderr_clean = _sanitize_output(result.stderr)
        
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


# Export the tool for the plugin loader
TOOLS = dict(
    execute_ac_command=execute_ac_command,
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
                },
                "required": ["argv"],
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
