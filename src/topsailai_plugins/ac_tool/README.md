---
maintainer: AI
programming_language: python
---

# ac_tool

A TopsailAI plugin that lets an agent run Agent Cluster commands. It exposes `execute_ac_command`, which runs the `agent-cluster-cli` binary and returns its output as a dictionary, and `list_agent_records`, which lists process-local lifecycle records for agents started through that command tool.

The plugin is a thin wrapper. It does not implement any cluster behaviour: every
command, option, confirmation rule and error message belongs to the CLI. This
document describes that CLI surface, because a caller who only reads this plugin
still needs to know what the CLI accepts.

## What the plugin adds

| Item | Value |
|---|---|
| Command tool | `execute_ac_command` |
| Command parameters | `argv` (required, array of strings), `timeout` (integer, default 120), `stdin_text` (string, optional) |
| Command return | `success`, `exit_code`, `stdout`, `stderr`, `error` |
| Record tool | `list_agent_records` |
| Record lifecycle | Successful starts are recorded in process memory; confirmed exits remove the matching record |
| Enabled by default | No, `FLAG_TOOL_ENABLED = False` |

The tool is disabled by default, like `ssh_tool`. A tool that runs cluster
commands must be granted explicitly rather than inherited. A manager enables it
by listing the module name `ac_tool` in `TOPSAILAI_ENABLED_TOOLS`.

## Where the CLI comes from

The CLI is the operator entry point of the Agent Cluster project. Its source
lives in that repository under `src/main/agent-cluster-cli/`, and the command
implementations it drives live under `internal/tui/`.

A packaged node installs it as `/opt/agent-cluster/bin/agent-cluster-cli`, with
`/usr/local/sbin/agent-cluster-cli` as a symlink on the default `PATH`. The
plugin resolves the binary in this order:

1. `AGENT_CLUSTER_CLI_PATH`, when set.
2. `/opt/agent-cluster/bin/agent-cluster-cli`, the default deployment root.

Set `AGENT_CLUSTER_CLI_PATH` when the deployment root differs. The plugin never
searches `PATH`, so a binary that is only reachable through `PATH` is not found.

## How the plugin calls the CLI

The command is an argv list, never a shell command line. The plugin builds
`[cli_path] + argv` and runs it with `subprocess.run` without a shell, so nothing
is re-split, globbed or expanded. Each element reaches the CLI exactly as
written, and a pipe, a redirect, a variable or a wildcard is an ordinary
argument rather than an operator.

A task text is just another argv element. Put it in the list, either as the value
of `--task` or as the positional the command accepts, and it arrives verbatim:
newlines, quotes, spaces and shell metacharacters need no quoting or escaping.

A long or quote-heavy payload can travel on standard input instead. Write the
CLI's `-` sentinel in the text slot and pass the payload as `stdin_text`:

```python
execute_ac_command(
    ["btw", "ac.topsail", "res_abc123", "-", "--yes"],
    stdin_text="line one\nline two with a \" quote and a | pipe\n",
)
```

The text is encoded as UTF-8 and written to the child's stdin, so a
multi-kilobyte report never becomes an argv element and never needs quoting. The
CLI trims one trailing newline, so a payload without one arrives intact. An
empty `stdin_text` is refused before the CLI runs, because the CLI would answer
it with `payload must not be empty` and the caller would read that as a cluster
fault.

When `stdin_text` is omitted the child runs with stdin closed. That is
deliberate: a command that reads stdin with nothing to read fails fast with
`payload must not be empty` instead of blocking on an open pipe. A mutating
command still needs `--yes`, because the confirmation gate is never answered
from stdin.

## Command surface

Every command is usable non-interactively. The interactive REPL is a convenience
layer over the same behaviour, never the place where behaviour is first defined.

| Command | Syntax | Purpose |
|---|---|---|
| `list` | `list [--clean] [-a\|--all] [--full] [--brief]` | List sessions from online endpoints |
| `refresh` | `refresh [endpoint] [-a\|--all]` | Force a fresh collection, then render it |
| `endpoints` | `endpoints [endpoint-id]` | List registered endpoints with connection state |
| `project` | `project <endpoint>` / `project add <endpoint> <folder> [name]` / `project remove <endpoint> <project-id>` | List, register or remove a managed project |
| `history` | `history <endpoint>` | Read bounded provider session history |
| `messages` | `messages <endpoint> <session-id> [-c N] [-t N]` | Read one session's conversation |
| `model` | `model <endpoint> <session-id> [profile]` / `model registry <endpoint>` / `model set <endpoint> <profile>` | List or select a model profile |
| `profile` | `profile <endpoint>` | List launch profiles with the ID and revision `start` requires |
| `show` | `show <endpoint-or-session>` | Show detail for an endpoint or session |
| `info` | `info <session-id>` | Show session detail including provider metadata and runtime |
| `logs` | `logs <endpoint> <session> [-n N] [--follow]` | Show bounded output, or stream it |
| `events` | `events <endpoint> <session> [--max-events N] [--event-types L] [--exclude-event-types L] [--all] [--follow]` | Stream provider events |
| `status` | `status <command-id>` | Show the durable result of a command |
| `send` | `send <endpoint> <resource> [text]` | Send a message to one session; generation is resolved automatically (`--generation <g>` overrides) |
| `btw` | `btw <endpoint> <resource> [text]` | Inject context into the selected session; generation is resolved automatically |
| `interrupt` | `interrupt [soft\|hard] <endpoint> <resource> [message]` | Request an execution interrupt; generation is resolved automatically |
| `ctl` | `ctl <endpoint> <resource> <action> [json]` | Send one provider control action; generation is resolved automatically |
| `exec` | `exec <endpoint> <resource> -- <argv...>` / `exec <endpoint> -- <argv...>` | Run one allowlisted command; session generation is resolved automatically, and the endpoint-only form takes no generation |
| `start` | `start <endpoint> <resource> --profile <id> --profile-revision <rev> --folder <path> [text]` | Start an agent through the endpoint; targetless, so no generation |
| `resume` | `resume <endpoint> <resource>` / `resume <endpoint> -s <session-id>` | Resume a stopped session; non-live authority, so no generation is invented |
| `stop` | `stop <endpoint> <resource>` | Stop a session after confirmation; generation is resolved automatically |
| `clean` | `clean <endpoint> <resource>` | Delete provider-owned expired artifacts; non-live authority, so no generation is required |
| `drive` | `drive <start\|stop\|status> <endpoint> <session>` | Manage the resident driver of one session; `start` resolves generation automatically, `stop`/`status` need none |
| `help` | `help [command]` | Show the overview or detailed help for one command |
| `interactive` | `interactive` | Start the REPL; equivalent to `-i`, requires a terminal |

`drive` manages a driver that injects input on the operator's behalf. It is not
the agent, so `drive stop` leaves the agent running.

`exec` takes its argv array verbatim and never re-tokenizes it. The CLI's own
help describes the array as coming from the shell's word splitting, because that
is how a terminal user supplies it; through this plugin no shell is involved, so
each element of `argv` after `--` is one program argument exactly as written. The
allowlist decision is made by the endpoint, not by the CLI. Naming a resource runs
the command in that session's working directory; naming only the endpoint runs it
on the machine itself, in the endpoint-configured command directory.

## Global options

Global options apply to every command. They may be written before the command
word or after it, because the CLI hoists a recognized global option in front of
the command before parsing. The CLI's own help states this: "Global options may
also be written after the command."

| Option | Default | Effect |
|---|---|---|
| `--json` | off | Write a structured JSON document instead of the rendered form |
| `--endpoint <id>` | none | Filter by endpoint ID |
| `--yes` | off | Confirm a mutating action |
| `--server-url <url>` | `http://127.0.0.1:8080` | Server API URL |
| `--token <credential>` | from environment | Server credential; hmac mode requires `key_id.secret` |
| `--auth-mode <mode>` | `hmac` | Credential presentation: `hmac` or `bearer` |
| `--server-profile <name>` | from environment | Named Server URL and token pair, or an ordered group such as `primary,secondary` |
| `--endpoint-token <token>` | none | Token the target endpoint accepts; requires `--endpoint` |
| `--wait-timeout-ms <n>` | 0 | Maximum local wait for command completion |
| `--max-bytes <n>` | 65536 | Maximum output snapshot size |
| `--lines <n>` / `-n <n>` | 100 | Trailing output lines returned by `logs`; the interactive surface defaults to 300 and accepts 100-1000 |
| `--follow` / `-f` | off | Stream output records until interrupted; `logs` only |
| `--limit <n>` | 0 | Maximum history rows; 0 keeps the provider's own window |
| `--max-chars <n>` / `-c <n>` | 0 | Maximum characters per message; 0 keeps the adapter default |
| `--max-tokens <n>` / `-t <n>` | 0 | Maximum tokens per message; an absent value uses the cluster default of 5000 |
| `--profile <id>` | none | Launch profile ID for `start`; required |
| `--profile-revision <rev>` | none | Launch profile revision for `start`; required as one pair with `--profile` |
| `--folder <path>` | none | Working folder for `start`; required |
| `--task <text>` | none | Literal initial task text for `start`; no JSON is required |
| `--generation <gen>` | none | Optional explicit target-generation override; generation is never positional, and when omitted the CLI resolves the current value from committed inventory |
| `--session <id>` / `-s <id>` | none | Provider session identifier for `resume` |
| `--no-color` | off | Disable terminal colors |
| `--no-truncate` | off | Disable table truncation; a narrow terminal wraps instead of clipping |
| `--no-progress` | off | Disable progress lines for long-running commands |
| `--help` / `-h` | none | Show help; exits 0 and writes to stdout |
| `--version` / `-v` | none | Show version; exits 0 and writes to stdout |

`--lines`, `--limit`, `--max-chars` and `--max-tokens` are four separate
quantities, not four spellings of one. Output lines, history rows, message
characters and message tokens measure different things, so conflating them would
let an unrelated setting silently reshape a table.

`start` requires three options: `--profile`, `--profile-revision` and
`--folder`. They are not validated at the same moment, and the difference
matters when a call fails.

`--profile` and `--profile-revision` are checked before the task is read, so a
`start` that omits them fails with `start requires --profile and
--profile-revision` and exit code 2. That check runs only on the path that reads
a task from stdin; when `--task` already carries the text, the pair is validated
later, after the confirmation gate.

`--folder` is validated by the provider, not by the CLI. A `start` without it
reports `agent.start folder is required` and still exits 0, because the request
reached the provider and the effect is unknown rather than rejected locally. Read
the receipt's `error_code` and `error_message` instead of trusting the exit
status for this one.

`--help` and `--version` are global meta-options rather than per-command syntax.
`--help` is answered while at most two positionals have been read, meaning the
command word and one target, so `list --help`, `send --help`, `send ep --help`
and `info wa-1 --help` all print that command's help and exit 0. `--version`
behaves the same way.

A `--help` written after a command's own positionals is data, not a request.
`send ep res --help` is refused, and `logs ep res --help` is read as a third
positional and reports the usage line. The alternative would let a payload word
silently answer a request the caller never made.

Global options may be written after the command word. The CLI hoists a
recognized global option in front of the command before parsing, so `list --json`,
`endpoints --json` and `info wa-1 --json` all take effect. Only options the
top-level flag set owns are hoisted; an option a subcommand owns, such as
`list --clean`, keeps its position and its meaning.

An option that is not hoistable and not a meta-request is refused rather than
silently absorbed, because `flag.Parse` stops at the first positional and the
word would become a payload:

```text
option "--help" must be written before the command, or after -- if it is payload text; run help send for valid syntax
```

`--` ends option parsing: everything after it is literal data, so
`send ep res -- --help` sends the text `--help`, and
`exec ep res -- ls --help` passes `--help` to `ls` instead of answering it.
Generation is never positional: a generation word written after the payload is
refused as unexpected syntax — omit it, or pass `--generation <g>` before the
command.

## Confirmation

Every mutating command requires `--yes` on this surface. Without it the CLI
prints one line naming the operation, the target and the payload, then exits
with code 2, so a script cannot mutate anything by accident.

```text
confirmation required for exec target=res_x parameters={"argv":["git","status"]}; rerun with --yes
```

The gate is unconditional. `PrepareAction` calls `RequireConfirmation` before
any capability preflight, and that function has no exemption branch: it returns
an error whenever the confirmed flag is false. Every mutating command reaches it
through one of four call sites, so there is no command that quietly skips the
check.

| Command | Confirmation line observed |
|---|---|
| `start` | `confirmation required for start target=res_x` |
| `resume` | `confirmation required for resume target=session=wa-abc` |
| `stop` | `confirmation required for stop target=res_x` |
| `interrupt` | `confirmation required for interrupt target=res_x` |
| `clean` | `confirmation required for clean target=res_x` |
| `ctl` | `confirmation required for ctl status target=res_x` |
| `exec` | `confirmation required for exec target=res_x` |
| `send` | `confirmation required for send target=res_x` |
| `btw` | `confirmation required for btw target=res_x` |
| `drive start` | `confirmation required for drive start target=res_x` |
| `drive stop` | `confirmation required for drive stop target=res_x` |
| `project add` | `confirmation required for project add target=endpoint=ac.topsail` |
| `project remove` | gated through the same `PrepareAction` path |
| `model <ep> <session> <profile>` | `confirmation required for model select target=res_...` |
| `model set <ep> <profile>` | `confirmation required for model set target=endpoint=ac.gd-dev` |

Read-only commands never ask: `list`, `refresh`, `endpoints`, `history`,
`messages`, `show`, `info`, `logs`, `events`, `status`, `profile`, `project`
without a subcommand, `model` without a profile, `model registry`, `drive
status`, `help`, `version`.

Two details matter when reading a failure. A command can fail before reaching
the gate, because target resolution and catalog lookups run first: `project
remove` with an unknown project ID reports `project "proj-1" is not in the
current catalog`, and `model set` with an unknown profile reports `model
"claude-sonnet" is not in the current registry`. Those messages mean the
argument is wrong, not that confirmation was skipped. `exec` also validates its
own syntax first, so a missing `--` separator reports the usage line instead.

The interactive REPL behaves differently, and the difference is in the source
rather than in policy. The REPL renders its own confirmation prompt, then builds
the request with the confirmed flag hardcoded to true, so the operator answers
once inside the session. This surface has no prompt to answer, which is exactly
why the flag is mandatory here.

`--yes` is a global option, so it may appear before the command word:
`--yes clean <endpoint> <resource>`.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | The CLI completed its request, including a help or version request |
| 2 | Usage error, a failed command, or a missing confirmation |
| 130 | The operator interrupted an interactive session |

A non-zero exit means the CLI ran and refused or failed. It does not mean the
plugin could not start the CLI; that case is reported through the `error` field
instead.

Exit 0 is not proof of success. A `start` whose request reached the provider but
was refused there, such as a missing `--folder`, still exits 0 and reports the
reason in the receipt, because the effect is unknown rather than locally rejected.
Read `success`, `error_code` and `error_message` together instead of trusting the
exit status alone.

## Return value

The tool returns a dictionary with five keys.

| Key | Meaning |
|---|---|
| `success` | True only when the CLI exited 0 |
| `exit_code` | The CLI exit status, or -1 when the plugin could not run the CLI |
| `stdout` | Captured standard output, with token-like patterns redacted |
| `stderr` | Captured standard error, with token-like patterns redacted |
| `error` | Set only when the plugin could not run the CLI: a timeout or a launch failure |

A CLI that ran and failed reports `success=false` and a non-zero `exit_code`
with `error=None`. Read `stderr` for the reason. A timeout reports
`exit_code=-1` and an `error` naming the elapsed limit.

Output is sanitized before it is returned: `sk-` and `op-` prefixed token
patterns are replaced with a redaction marker. This is a safety net, not a
guarantee, because the CLI is not expected to print credentials in the first
place.

## Agent record lifecycle

A successful `start` through `execute_ac_command` creates a process-local record whether the caller selected ordinary or JSON output. Ordinary output is not rewritten: ac_tool reads the rendered `command_id`, queries the matching durable receipt as JSON for bookkeeping, and still returns the original output to the caller.

`list_agent_records` reads the module-level store in `plugin_ac_tool/agent_records.py`. Each record includes the available provider session ID, Cluster resource ID, task, Endpoint, folder, command ID, and start time. The store is in memory only and is not authoritative Cluster inventory.

A later `stop` through `execute_ac_command` removes a matching record only after exit is confirmed. The match may use either the provider session ID or Cluster resource ID. When a graceful stop returns before confirmation, ac_tool performs a bounded fresh inventory check; a terminal row, a missing row, or an unverified row without a live generation confirms cleanup, while a live or uncertain result retains the record.

## Configuration

The CLI reads its Server address and token from
`${HOME}/.topsailai/.topsailai_agent_cluster.env`, and also loads a `.env.local`
beside the executable. The installer does not write the home file, because the
node configuration carries no CLI credential: the endpoint daemon never reads
one. Write it with `agent-cluster-node-setup --token <key_id.secret>`, which is
also the supported path for a token rotation.

| Variable | Purpose |
|---|---|
| `AGENT_CLUSTER_CLI_SERVER_URL` | Server API URL |
| `AGENT_CLUSTER_CLI_SERVER_TOKEN` | Server credential |
| `AGENT_CLUSTER_CLI_AUTH_MODE` | Credential presentation: `hmac` or `bearer` |
| `AGENT_CLUSTER_CLI_SERVER_PROFILES` | Named Server URL map |
| `AGENT_CLUSTER_CLI_SERVER_PROFILE_TOKENS` | Token per named profile |
| `AGENT_CLUSTER_CLI_SERVER_PROFILE` | Selected profile, or an ordered group |
| `AGENT_CLUSTER_CLI_SERVER_PROFILE_STICKY_FILE` | Where the last answering Server is remembered |
| `AGENT_CLUSTER_CLI_ENDPOINT_TOKENS` | Token per endpoint |
| `AGENT_CLUSTER_CLI_HISTORY_FILE` | Interactive input history file |
| `AGENT_CLUSTER_CLI_HISTORY_MAX_ENTRIES` | Maximum history entries loaded |
| `AGENT_CLUSTER_CLI_HISTORY_MAX_SIZE_MB` | Maximum history file size before rotation |
| `AGENT_CLUSTER_CLI_HISTORY_MAX_BACKUPS` | Maximum retained history backups |
| `AGENT_CLUSTER_CLI_PATH` | Plugin-only: path to the CLI binary |

A blank value is treated as unset, so a variable exported as an empty string
cannot silently override a default.

The Server token and the endpoint token are separate credentials because they
answer different questions: the Server token decides whether this CLI may talk
to the cluster, while the endpoint token decides whether it may act on one
machine. Prefer the configuration file over `--token` and `--endpoint-token`,
because a token written on a command line stays in the shell history.

## Examples

```python
# List sessions from online endpoints.
execute_ac_command(["list"])

# List every endpoint as JSON.
execute_ac_command(["endpoints", "--json"])

# Show one session.
execute_ac_command(["info", "wa-123456"])

# Read the last 50 output lines.
execute_ac_command(["logs", "ac.topsail", "res_abc123", "-n", "50"])

# Inject context; the text stays in one slot, so no quoting is needed.
execute_ac_command(["btw", "ac.topsail", "res_abc123", "hello world"])

# Start an agent with a multi-line task. The newlines reach the CLI unchanged.
# --profile, --profile-revision and --folder are all required.
execute_ac_command([
    "start", "ac.topsail", "res_...", "--profile", "p",
    "--profile-revision", "r", "--folder", "/work/alpha",
    "--task", "Fix the failing test.\nThen report the exact command.",
])

# Run an allowlisted command inside a session.
execute_ac_command(["exec", "ac.topsail", "res_abc123", "--", "git", "status"])

# A destructive command needs --yes.
execute_ac_command(["--yes", "clean", "ac.topsail", "res_abc123"])
```

A `start` must carry its task text in argv, either through `--task` or as the
positional task, or on stdin through the `-` sentinel plus `stdin_text`. With
none of those, the CLI fails with `payload must not be empty` instead of waiting
for input, because the plugin closes stdin when no text is supplied.

## Tests

```bash
make test
```

The suite covers argv validation and verbatim delivery, tool schemas, lifecycle receipt parsing, ordinary start tracking, stop cleanup, in-memory identity matching, and version and packaging rules.

## Layout

```text
ac_tool/
├── Makefile
├── VERSION
├── build/
├── docs/
│   ├── Contract.md
│   └── PRD.md
├── plugin_ac_tool/
│   ├── __init__.py
│   ├── ac_tool.py
│   ├── agent_lifecycle.py
│   └── agent_records.py
└── tests/unit/
```

The Python source directory is named `plugin_ac_tool`, never `src`. Two plugins
both named `src` would resolve to the same importable package path, and only one
of them could be imported.

## Version

This plugin has no version number of its own. It is part of the Agent Cluster
repository and ships inside the Agent Cluster product, so the product version is
the one at `src/topsailai_agent_cluster/VERSION`. `VERSION` beside this Makefile
is a symlink to that file, never a copy: one fact, one file. A copy would be a
second answer to a question the Agent Cluster file already answers, and the two
would disagree the first time only one of them was edited.

A separate version number is also impossible to publish. The Agent Cluster
release already owns the tag `v0.1.0`, so a plugin tag of the same name cannot
exist, and a prefixed tag such as `v0.1.0-ac-tool` would name a release that no
repository ever made. This plugin therefore never tags and never releases:
`make release` here refuses and names the command that does release it.

The version forms are the Agent Cluster contract, unchanged:

| Build | Version |
|---|---|
| development | `<VERSION>-0.dev<UTC commit time>.<short commit>` |
| release | `<VERSION>-<REVISION>` |

The Debian revision is packaging metadata. It is never injected into the
plugin's own code, so an installed module cannot claim a version that was never
released.

`make version` prints all three values, derived from the version source and the
commit. `make verify-version` checks the source and refuses when it is wrong:
a regular file, a link that resolves elsewhere, a missing file, or a value that
is not `0.x.y` all fail. `make verify-deb-version` checks one built artifact
against the derived value, and `make build-deb` runs that same check after the
build, so a packager that silently falls back to its legacy timestamp scheme
becomes a build failure instead of a wrong artifact.

## Packaging

The plugin packages itself. `make build-deb` runs the host-level
`dev-tools deb-build-cython-py3` builder against this folder, so no other
repository has to be checked out or kept in step:

```bash
make build-deb
```

The result is
`build/output/topsailai-plugin-ac-tool-<VERSION>-0.dev<commit-time>.<commit>.deb`.
The version names the product version and the commit that produced it, so an
installed artifact can be matched to the source it came from.

The payload installs to a fixed system path, `/topsailai/plugins/ac_tool`:

```text
/topsailai/plugins/ac_tool/
├── README.md
└── plugin_ac_tool/
    ├── __init__.py
    └── ac_tool.so          # compiled from ac_tool.py
```

The payload path is fixed because a deb records its file paths at build time and
dpkg verifies and removes exactly those paths. Moving the payload into a per-user
directory from `postinst` would leave dpkg's file list pointing at files that no
longer exist: `dpkg -V` reports them missing and `dpkg --purge` cannot remove
them, so the files become orphans.

What is per-user is the link, not the payload. `postinst` resolves
`TOPSAILAI_HOME` at install time and creates a symlink from
`${TOPSAILAI_HOME}/plugins/ac_tool` to the fixed payload:

```text
${TOPSAILAI_HOME}/plugins/ac_tool -> /topsailai/plugins/ac_tool
```

`TOPSAILAI_HOME` is not a fixed path. `folder_constants.py:31-41` resolves it as
an explicit `TOPSAILAI_HOME`, else `$HOME/.topsailai`, else `/topsailai`, and
`postinst` follows the same order. With `HOME=/root` the link lands in
`/root/.topsailai/plugins/ac_tool`, which on this node is a symlink to
`/work/hosts/.topsailai`. That directory is a bind mount, so a container that
mounts `/work` shares it with the host and keeps the link across a rebuild. A
container without a `/work` mount has a plain `/root/.topsailai` in its writable
layer, so a rebuild discards the link and the package must be reinstalled.

`postinst` creates the `plugins` directory when it is missing, so a fresh node
needs no manual preparation. It refuses a relative root rather than guessing, and
it leaves a real directory at the link path untouched, because deleting a
directory that holds someone else's files would destroy data this package does
not own.

`postinst` records the link path in `/var/lib/topsailai-plugin-ac-tool/link_path`
and `prerm` reads it back. Re-deriving the path at removal time would use the
removal environment, which may carry a different `HOME` than the install, so the
link would be missed and left behind as an orphan pointing at a payload that no
longer exists. The state file is removed with the package.

`build.yaml` is a static file and the builder does not expand any variable, so
the payload path is written out in full. That is correct here: the payload path
is the same on every node, and only the link varies.

`ac_tool.py` is compiled to an extension module, so the installed tree carries
`ac_tool.so` rather than the source file. The plugin uses only the standard
library plus TopsailAI core helpers, and it reads no file relative to its own
location, so compilation changes nothing about how it runs.

Two details of the builder shape this configuration, and both are load-bearing:

- `src.project` names `plugin_ac_tool`, not `.`. The builder deletes every
  `*.so` under the compiled folder after staging it, so a source folder that
  contains `build/output/` would delete the module it had just produced and
  ship a package with no importable code.
- `src.lib_home` ends at `plugin_ac_tool`, because the loader is pointed at the
  package folder itself. Installing one level higher would make the loader scan
  the wrong directory.

The package ships no shell startup file and modifies no shell startup file. It
only puts the plugin on disk. Its `prerm` clears stale `*.pyc` files on remove
and upgrade, so an upgrade cannot leave a cached module beside the new extension
module.

## Deployment

Install the package on the node that runs the agent:

```bash
dpkg -i topsailai-plugin-ac-tool-*.deb
```

The package puts the payload at `/topsailai/plugins/ac_tool` and creates a link
at `${TOPSAILAI_HOME}/plugins/ac_tool`. It does nothing else. Installing it only
puts the files on disk and the link in place; the two variables below are what
make the plugin load, and setting them is the caller's job:


```bash
TOPSAILAI_PLUGIN_TOOLS="${TOPSAILAI_HOME}/plugins/ac_tool/plugin_ac_tool"
TOPSAILAI_ENABLED_TOOLS="ac_tool,+"
```

Point `TOPSAILAI_PLUGIN_TOOLS` at the link, not at the payload path. The link is
what follows `TOPSAILAI_HOME`, so a node that resolves a different root needs no
change to this variable. Either path works, because the link resolves to the same
directory, but the link keeps the configuration independent of where the payload
lives.

The `+` is required. `TOPSAILAI_ENABLED_TOOLS` is an allowlist, and a bare
`ac_tool` drops every built-in tool that is not named, leaving one tool instead
of the default set. Append to both variables rather than overwriting them, so an
inherited `plugin_weixin` or `plugin_ai_team` path survives.

The variable is read once at process startup, so a running agent must be
restarted to pick up the new path. The package ships no `/etc/profile.d` script,
so a login shell does not carry these variables either; export them wherever the
agent is launched, or set them on the process that spawns it.

Removing the package removes the link and the payload. `prerm` removes the link
only when it points at this package's payload, so a link or directory that
belongs to something else is left alone.

The CLI itself is a separate package. `ac_tool` only wraps it, so the node also
needs `agent-cluster-cli` at `/opt/agent-cluster/bin/agent-cluster-cli`, or
`AGENT_CLUSTER_CLI_PATH` set to wherever it lives.

## Further reading

The CLI's own documentation is authoritative for command grammar, option
placement, the confirmation matrix, JSON document shapes and the argument traps
that silently change a command's meaning. It lives in the Agent Cluster
repository:

| Document | Subject |
|---|---|
| `docs/cli-command-surface-rules.md` | Command surface rules, audit table, presentation flags |
| `docs/API.md` | Server API endpoints and payloads |
| `docs/agent-cluster-architecture.md` | Deployment layout and process roles |
| `docs/agent-cluster-protocol.md` | Wire protocol between Server and endpoint |
| `docs/Environment_Variables.md` | Every configuration key |
| `src/main/agent-cluster-cli/` | CLI entry point and option parsing |
| `internal/tui/` | Command implementations shared by both surfaces |
