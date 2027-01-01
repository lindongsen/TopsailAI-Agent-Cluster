---
name: agent-cluster-cli-noninteractive
description: Use when a user or agent needs to drive Agent Cluster from a script, CI job or another program through the standalone (non-interactive) `agent-cluster-cli` surface — listing sessions and endpoints, forcing a collection, reading output, history, messages, projects, models or launch profiles, and submitting lifecycle or control actions such as send, btw, interrupt, ctl, exec, start, resume, stop, clean, drive, model set, project add or project remove. Covers the exact command grammar, the global options and their placement, the `--yes` confirmation matrix, the `--json` document shapes, exit codes and the fact that a rejected receipt still exits 0, the credential and configuration precedence, the argument traps that silently change a command's meaning, how to find the `res_...` launch profile ID that `start --profile` requires, how to choose between the local `topsailai runtime` surface and this cluster surface, when to use `send` versus `btw`, and how to read an agent's own output with `logs`.
version: 1.0.0
author: DawsonLin
license: Apache-2.0
metadata:
  tags: [agent-cluster, cli, non-interactive, automation, json, scripting]
  related_skills: [agent-cluster-cli-interactive, agent-cluster-cli-watch-trigger]
---

# Agent Cluster CLI Non-Interactive Mode

## Overview

`agent-cluster-cli` has two surfaces over one implementation: an interactive REPL and a
standalone command surface. This skill covers only the standalone surface, because it is the
one a script, a CI job or another agent can drive without a terminal.

The standalone surface is the contract. Every command has an explicit syntax, validates its
own arguments, and offers a machine-readable `--json` mode. The REPL is a convenience layer
over the same behaviour, so anything described here is also what the REPL does — but the
reverse is not true: the REPL accepts row numbers, scope defaults and prompts that the
standalone surface does not.

Two properties decide how you must use this surface:

- **A rejected command still exits `0`, and so does a missing target on an action command.** The
  durable receipt is the authority, not the exit status. A command the Endpoint refused
  (`target_still_active`, `generation_required`, `target_generation_mismatch`, `policy_denied`)
  prints a receipt and exits `0`. Verified on 2026-11-30: `send`, `btw`, `stop`, `interrupt`,
  `clean` and `resume` aimed at a nonexistent resource **also** exit `0`, with
  `error_code: target_not_found` and `delivery_boundary: not_started` — provided the command's own
  required arguments are present. A former positional generation is now a usage error before any
  receipt exists; omit it for automatic resolution or state an explicit override with `--generation`.
  Only the read commands
  (`show`, `info`, `logs`, `messages`) exit `2` for a missing target. Always read `status` /
  `error_code` from the receipt or the `--json` document, and read the message before treating
  exit `2` as a syntax error.
- **The rendered status label and the JSON `Status` disagree on the same failure.** Verified: a
  `send` to a nonexistent resource renders `failed` on stdout, while the `--json` document for the
  identical call reports `"Status": "rejected"`. Do not compare a rendered label against a JSON
  status in a script; pick one form and read `error_code` for the cause.
- **Diagnostics go to stderr, data goes to stdout.** The resolved Server profile line
  (`using server profile "primary" (http://...)`) is written to stderr, so `--json` output on
  stdout stays parseable.

## When to Use

Use this skill when the task is to:

- read the fleet: sessions, endpoints, one session's detail, output, history, messages,
  projects, model registry;
- force a fresh collection before reading, so the next read is not stale;
- submit an action: `send`, `btw`, `interrupt`, `ctl`, `exec`, `start`, `resume`, `stop`,
  `clean`, `drive start|stop`, `model set`, `project add|remove`;
- poll a submitted command's durable result with `status`;
- build automation that must parse results, so it needs the `--json` shapes and the exit-code
  rules.

Do not use this skill for the interactive REPL, for row-number selection, for `cd`/scope
navigation, for `watch`, or for the `!` command prefix. Those exist only interactively, and they are
covered by `agent-cluster-cli-interactive`.

## The Daily Workflow: What Did the Agent Just Do

The most common question is "what did this agent just do", and it needs two reads with **opposite
identifier rules**. One `--json list` read resolves both identifiers, so no lookup is repeated.

```bash
# 1. Resolve both identifiers in one read
agent-cluster-cli --json list 2>/dev/null \
  | jq -r '.[] | [.endpoint_id,.cluster_session_id,.provider_session_id,.provider_generation] | @tsv'
```

```text
ac.node-1	res_0123456789abcdef0123456789abcdef	20261123131848	636422598
```

```bash
# 2. Conversation: the PROVIDER session ID, and it is oldest-first, so tail it
agent-cluster-cli --json messages ac.node-1 20261123131848 -c 2000 2>/dev/null \
  | jq -r '.messages[-2:][] | "--- #\(.no) \(.role) ---\n\(.content)"'

# 3. Recent output: the CLUSTER resource ID; -n and --lines are the same bound
agent-cluster-cli --json logs ac.node-1 res_0123456789abcdef0123456789abcdef -n 50 2>/dev/null \
  | jq -r '.data'
```

| Read | Accepts | Rejects |
|---|---|---|
| `messages <endpoint> <session>` | the **provider session ID** (`20261123131848`) | a cluster resource ID → `invalid_target: session_id must be the provider session ID, not a cluster resource ID` |
| `logs <endpoint> <session>` | the **cluster resource ID** (`res_50da...`) | a provider session ID → `output snapshot failed: unknown_resource` |

The two mismatches do **not** fail the same way, and the difference decides whether a script notices:

| Mismatch | Human output | `--json` output | Exit |
|---|---|---|---|
| `messages` given a cluster resource ID | `server request failed (400): invalid_target: ...` on stderr | nothing on stdout | `2` |
| `logs` given a provider session ID | `output snapshot failed: unknown_resource` on stderr | nothing on stdout | `2` |

Both forms now fail the same way, because one shared guard performs the read and the check before
either renderer runs. A script may therefore trust the exit status for `logs`, and `--json` never
prints a document describing a read that failed.

The reason the two reads take opposite identifiers is deliberate: `messages` reads persisted provider
data, which a stopped session still has and which is keyed by the provider's own identifier, while
`logs` addresses a cluster resource.

**Action commands accept either identifier.** `send`, `btw`, `interrupt`, `ctl`, `exec`, `stop`,
`clean`, `resume`, `drive start` and `drive stop` resolve their `<resource>` in two namespaces: the
cluster resource ID (`res_...`) first, then the provider session ID (`wa-...`). A provider session ID
that matches exactly one inventory row is adopted as that row's cluster resource ID, so
`send ac.topsail wa-xxx "text" --yes` works without a lookup. One provider session ID can own several
rows (a main session plus one row per task), and that case is refused with the count and the candidate
rows (`res_...`, qualifier, state) rather than guessed — pass the `res_...` that names the intended
row, or narrow the rows with `--qualifier <value>`:

```bash
agent-cluster-cli send ac.topsail wa-xxx "text" --qualifier task --yes
```

`--qualifier` keeps only the candidate rows whose provider session qualifier equals the value, so the
candidate list's `[task]` marker is the value to pass. Exactly one row left selects it; several rows
left is still refused with the remaining candidates; a value no row carries is refused with the rows
that exist, so the available qualifiers are visible. A qualifier that contradicts an already exact
`res_...` row is refused rather than ignored. `drive status` and the endpoint-only `exec` form take no
qualifier, because neither addresses a session row. A token that matches no row keeps the existing
`is not an exact row` refusal.

`messages` prints oldest first, so the newest turn is the **last** element. Reading `.messages[0]`
answers "how did this start", not "what just happened".

### The Rendered Table Is For Reading, Not For Addressing

The rendered `list` table prints a `NO` column (`1`, `2`, `3`, ...) and truncates every long path to
`...`. Both are presentation, and both mislead a caller who treats them as data. Measured 2026-12-10
on `1.7.0+25+g185b1e0`.

**The `NO` column is not an address.** A row number exists only after an interactive render, so the
standalone surface refuses it: `logs ac.topsail 3` is not a session, and `logs`' own help states that
"a row number is not accepted, because a row number only exists after an interactive render". The
table hands you a number that no standalone command will accept. Address a session by its
`SESSION_ID` column (`wa-...`) or by the `res_...` from `--json`; never by the row number.

**A truncated path cannot be resolved by eye.** The `PROJECT_WORKSPACE` column keeps only the last
20 columns of an over-wide path, so `/srv/work/topsailai-weixin/workspace` and
`/data/work/topsailai-weixin/workspace` both render as `...lai-weixin/workspace` — two different
checkouts. The rendered form gives no way to tell them apart, and guessing wrong means editing or
committing in the wrong repository. Read the full path from
`--json` (`provider_project_workspace`) whenever the path is going to be used rather than merely
recognised:

```bash
agent-cluster-cli --json list 2>/dev/null \
  | jq -r '.[] | [.provider_session_id,.provider_project_workspace] | @tsv'
```

The same truncation applies to `history` (`PROJECT_WORKSPACE`) and `project` (`PATH`), so the rule is
general: **a rendered table is for a human to scan; a script and a decision read `--json`.**

## Choosing The Entry Point: Local Runtime Or Cluster

Two command surfaces can reach an agent, and the choice depends on where the agent runs, not on
which one looks shorter.

| The agent runs... | Use | Why |
|---|---|---|
| on this host, as a local process | `topsailai runtime ...` | it addresses the process directly through its own control channel, with no Server hop |
| on any endpoint of the cluster | `agent-cluster-cli ...` | it addresses the cluster resource, so it works for a container endpoint or a remote host |

The human calls the cluster CLI `topsailai2` when speaking, and `ac` when naming the cluster. `ac` is
a spoken name only. `topsailai2` is a real installed symlink to `agent-cluster-cli` on this host as of
2026-12-01 (`/usr/local/sbin/topsailai2 -> agent-cluster-cli`, resolving to
`/opt/agent-cluster/bin/agent-cluster-cli`), so it runs and reports the same version. Prefer the
canonical name `agent-cluster-cli` in scripts, because the symlink is a local convenience that another
host may not have. Resolve the target from the sentence, then run the canonical binary name.

The local surface is documented in the `topsailai-agent-worker` skill. Verified traps on this host
(2026-11-30), all read-only probes:

- **`--is-task` belongs to `logs`, not to `info`.** `runtime logs -s <sid> -p <task-pid>` without the
  flag exits `3` with `target_not_found`; adding `--is-task` reads the task stdout and exits `0`.
  `runtime info` needs no flag at all: `runtime info -s <sid> -p <task-pid>` exits `0` and already
  reports `is_task: true` and `session_qualifier: task`.
- **`info` rejects `--is-task`.** `runtime info ... --is-task` exits `2` with `usage_error`, with or
  without `--json`. The flag is accepted only by the actions whose help lists it.
- **`-p` is mandatory for `info` only.** `runtime info -s <sid>` without `-p` exits `2` with
  `usage_error`. `runtime logs -s <sid>` without `-p` resolves the session and exits `0`, and
  `runtime btw -s <sid>` without `-p` also succeeds on a live session.
- **`send` without `-p` does not fail fast.** Against a real session it waits and then exits `5` with
  `timeout`, instead of the `3` that a bad PID returns. Always pass `-p` to `send`.
- **An empty `-m` is a usage error**, not a no-op: `runtime send ... -m ''` exits `2`.
- **A nonexistent target exits `3`** with `target_not_found` for `send`, `btw` and `logs`. This is the
  local surface's counterpart to the cluster's exit `2` for a missing target, so do not read exit `3`
  as a syntax problem.

A verified local `btw` reports `Runtime btw: injection_queued` and exits `0`. That means queued, not
consumed. Consumption is visible only in the target agent's own stdout, as
`injected 1 runtime message(s) into Agent2LLM context` followed by a `--- runtime message 1/1 ---`
block containing the text and its timestamp. Verified on 2026-11-30: the injected block appeared in
the target's session stdout, while that session's `agent2llm_inject_messages.jsonl` stayed at zero
bytes, so the injection is not persisted in that file. Do not use `messages` to confirm a `btw`;
read the target's `logs`.

## send Versus btw: Pick By What The Agent Is Doing

The two actions carry different intent, and choosing the wrong one changes whether the agent treats
the text as a task or as background context.

| Action | Meaning | Use when |
|---|---|---|
| `send` | submit literal input to the agent | the agent is **waiting for input**, so the text becomes the next turn |
| `btw` | queue side context, distinct from normal input | the agent is **still running**, so the text is injected as context without becoming a task |

The two actions share one grammar and one confirmation requirement, so the choice is about intent
only. `help send` describes `send` as submitting a message to one session; `help btw` describes
`btw` as injecting context into the selected session, and notes that `btw` takes literal text with
no JSON required. Neither help text promises a different transport, and no transport difference was
observed: a delivered `btw` arrives in the target as a user message with `step_name: observation`,
the same shape a `send` produces. Treat the difference as intent, not as a delivery guarantee.

A cluster `send` that reaches the provider but fails to deliver still prints a full receipt and exits
`0`. Verified shape on 2026-11-30, against a live session:

```text
confirmed result
command_id: tui-1796035673080358429
phase: receipt_recorded
delivery_boundary: submitted
effect_certainty: acknowledged
provider_response:
  action: send
  bytes_written: 0
  delivery_state: not_delivered
  delivery_unknown: false
  error_code: timeout
  exit_code: 5
  message: Runtime operation failed
  ok: false
```

Read `provider_response.ok` and `provider_response.delivery_state`, not the exit status and not
`delivery_boundary`. `delivery_boundary: submitted` with `effect_certainty: acknowledged` still
described a delivery that wrote zero bytes. A successful cluster delivery receipt was not observed
here, so do not assume `ok: true` is the only success marker; check `bytes_written` and
`delivery_state` together.

Read the session state before choosing. `--json list` reports `state`; a session in `running` takes
`btw`, and a session blocked on input takes `send`. When the state is unclear, `btw` is the safer
choice because it does not become a task the agent must answer.

## Reading What An Agent Is Doing

`logs` is the fastest answer to "what is this agent doing right now", because it shows the agent's
own stdout: the tool calls it is issuing, the token statistics, and the model's reasoning markers.

```bash
# The cluster resource ID, not the provider session ID
agent-cluster-cli logs ac.node-1 res_0123456789abcdef0123456789abcdef -n 50 2>/dev/null
```

The snapshot is bounded by `-n` and reports `truncated: true` when the bound cut the head, so a
truncated snapshot still ends at the newest line. Verified on 2026-11-30: the `-n 3` payload is a
byte-exact **suffix** of the `-n 100` payload, never a prefix, so truncation always drops the oldest
output. `--json` returns `{data, observed_at_ms, truncated}`. The default bound is `100`, so omitting
`-n` returned the same payload as `-n 100`. `-n 0` is accepted and exits `0`, but it is not
"unbounded": it returned a shorter suffix than `-n 100` (4857 bytes against 12843 on the same
session), so do not use `-n 0` to mean "everything". `-n -1` is rejected with
`--lines -1 is negative; a bound must be zero or a positive count`, exit `2`, and empty stdout. Use
`-f` to follow. Passing a provider session ID here fails with `output snapshot failed:
unknown_resource` and exit `2`, which is the same trap as the table above.

## Invocation and Global Options

```text
agent-cluster-cli [options] <command> [arguments]
```

Global options may be written **before or after** the command word; the parser hoists trailing
options. Both `--json` and `-json` are accepted.

Hoisting stops at the `--` separator. Everything after `--` is literal argv by contract, so a
global option written there is a command argument and never an option. `exec` is the command with
that separator, and `exec ep -- apt-get install --yes pkg` is a legitimate invocation in which the
trailing `--yes` belongs to `apt-get`. Write the confirming `--yes` before `--`, as in
`exec <endpoint> --yes -- <argv...>`.

**`--endpoint` is a filter, and it never fills a positional slot.** Measured 2026-12-10 on
`1.7.0+25+g185b1e0`. `btw`, `logs`, `messages`, `send`, `start` and every other command that names
an endpoint take it as their **first positional**, so `--endpoint` is a filter only on the commands
that list endpoints rather than address one.
Writing it in front of a command that already needs the endpoint does not fail as an unknown flag:
the flag is accepted, the positional count is then one short, and the command reports its own usage
line instead.

```text
# Wrong: the flag is swallowed, then the positional count fails
agent-cluster-cli --endpoint ac.topsail logs res_abc -n 3
# -> usage: logs <endpoint-id> <session-id>   (exit 2)

# Right: the endpoint is the first positional
agent-cluster-cli logs ac.topsail res_abc -n 3
```

The failure is misleading because the message names the syntax, not the swallowed flag, so it reads
as "I typed the command wrong" when the real cause is "the endpoint I supplied was ignored". The
`[--endpoint <id>]` in the `help` overview is a global-option listing, not a promise that every
command accepts it in place of its positional. Only `list`, `refresh` and `endpoints` use it as a
filter; `refresh` and `endpoints` also take the endpoint positionally, so either form works there.

| Option | Meaning |
|---|---|
| `--json` | Write the structured document instead of the rendered form |
| `--endpoint <id>` | Filter by endpoint ID; **`list`/`refresh`/`endpoints` only** — it never fills another command's positional endpoint slot; also required by `--endpoint-token` |
| `--yes` | Confirm a mutating action |
| `--server-url <url>` | Server API URL (default `http://127.0.0.1:8080`) |
| `--token <token>` | Server credential; `hmac` mode needs `key_id.secret` form |
| `--auth-mode <hmac\|bearer>` | Credential presentation mode (default `hmac`) |
| `--server-profile <name[,name]>` | Named Server profile or ordered failover group (default `primary,secondary`) |
| `--endpoint-token <token>` | Token the target Endpoint accepts; requires a single endpoint |
| `--wait-timeout-ms <n>` | Maximum local wait for command completion |
| `--max-bytes <n>` | Maximum output snapshot size in bytes (default `65536`) |
| `--lines <n>` | Output lines for `logs` (default `100`; the standalone surface accepts any non-negative count, and a negative value is rejected; the interactive REPL defaults to `300` and accepts `100`-`1000`) |
| `--follow`, `-f` | Stream output records until interrupted; `logs` only |
| `--limit <n>` | Maximum history rows; `0` keeps the provider's own window |
| `--max-chars <n>`, `-c <n>` | Maximum characters per message; ceiling `100000` |
| `--max-tokens <n>`, `-t <n>` | Maximum tokens per message; ceiling `200000`; `0` means no bound, and an absent value uses `5000` |
| `--generation <g>` | Explicit target-generation override. Live standalone operations resolve the verified generation from committed inventory when omitted; generation is never positional |
| `--qualifier <value>` | Select one inventory row when the target token matches several, by the provider session qualifier the candidate list prints (such as `task`); standalone action commands only, and refused by `drive status` and the endpoint-only `exec` form |
| `-s <id>`, `--session <id>` | Provider session identifier for `resume` |
| `--profile <id>`, `--profile-revision <rev>` | Launch profile for `start` (both required); the id is a cluster resource ID `res_...`, see "Launching an agent non-interactively" |
| `--folder <path>`, `--task <text>` | Working folder (required for `start`) and literal initial task for `start` |
| `--no-color`, `--no-truncate`, `--no-progress` | Presentation only; never change the data |
| `--help`, `-h` | Detailed help for the command; same output as `help <command>`; exits `0` |
| `--version`, `-v` | Print the binary identity; add `--json` for a structured document; exits `0` |

`--` ends option parsing. Before it, `--help` and `-v` are meta-options; after it, everything is
literal data. `exec` keeps its own `--` because the terminator is part of its syntax.

**`--help` is answered only while at most two positionals have been read.** The scan stops at the
third positional, so `list --help`, `send --help`, `send ep --help` and `info wa-1 --help` all print
help and exit `0`. The target is the **first** positional only, so a two-word command answers with
its parent's help: `drive status --help`, `model registry --help` and `project add --help` print the
`drive`, `model` and `project` help respectively. That parent help is sufficient, because its syntax
line already spells the subcommands, and `help` itself takes one word only, so `help drive status`
is refused with `usage: help [command]`. A `--help` written after a command's own positionals is
data, not a request: `send ep res --help` is refused with `option "--help" must be written before
the command, or after -- if it is payload text`, and `logs ep res --help` is read as a third
positional and reports the usage line. The alternative would let a payload word silently answer a
request the caller never made, so write `--` when the payload really begins with a dash.

## Command Reference

### Read commands

| Command | Syntax | Notes |
|---|---|---|
| `list` | `list [--clean] [-a\|--all] [--full] [--brief] [--model] [--show-endpoint]` | Reads only the Server's persisted inventory. Offline endpoints are omitted; in the rendered form they are reported once as `offline endpoints hidden: N (use --all to include)` on stdout, and `--json` omits that line. `--all` includes them; `--clean` omits an online endpoint that failed to report. `--brief` prints NO, SESSION_NAME, MSG, LLM and CTS and omits MODEL and ENDPOINT by default; `--model` and `--show-endpoint` add them back |
| `refresh` | `refresh [endpoint] [-a\|--all]` | Forces one fresh collection and waits for it to be committed, then renders the committed inventory. The only command that makes the next read fresh |
| `endpoints` | `endpoints [endpoint-id]` | Registered endpoints with connection state, observation time and capability revision. Never forces discovery |
| `show` | `show <endpoint-or-session>` | Endpoint or session detail; returns `{capabilities, command_history, endpoint, inventory, session}` |
| `info` | `info <session-id>` | Session detail including the provider's own `provider_metadata` and `provider_runtime` documents |
| `logs` | `logs <endpoint> <session> [-n N\|--lines N] [-f\|--follow]` | Bounded output snapshot, or a live tail with `--follow`; `-n` and `--lines` are one bound |
| `events` | `events <endpoint> <session> [--max-events N] [-f\|--follow] [--all] [--event-types P] [--exclude-event-types P] [--max-bytes N]` | Streams provider events. **No replay**: a bounded read reports what happens next, and an empty result means nothing happened while watching, never that nothing ever happened. `--max-events` and `--follow` are mutually exclusive. `--all` shows the tool-call payload events the default view hides; `--event-types` **replaces** the default view while `--exclude-event-types` **composes** with it. A dropped link resumes from the current moment, so events produced while the link was down are lost. `--json` writes one JSON object per line with the reduced-view fact as a field |
| `history` | `history <endpoint-id-or-hostname> [--limit N]` | Live provider session history, never a persisted projection |
| `messages` | `messages <endpoint> <session-id> [-c N] [-t N]` | Persisted conversation; a stopped session can still be read. The session must be a provider session ID, not a cluster resource ID |
| `project` | `project <endpoint>` | Managed projects as standard Project resources; a live provider read |
| `profile` | `profile <endpoint-id-or-hostname>` | Launch profiles this endpoint can start, each with its `LAUNCH_PROFILE_ID` and `REVISION`; the pair `start` requires. A live provider read |
| `model registry` | `model registry <endpoint>` | Models a launch from this endpoint can use, with the one in use marked |
| `model` | `model <endpoint> <session> [profile]` | Model profiles one session can select. This is a live provider query and can fail with `provider_error` |
| `status` | `status <command-id>` | Durable result of a submitted command |
| `drive status` | `drive status <endpoint> <session>` | Standard drive state from the persisted inventory; never probes the provider; takes no generation; accepts a cluster resource ID or a provider session ID |

### Action commands

| Command | Syntax | Confirmation |
|---|---|---|
| `send` | `send <endpoint> <resource> [text]` | `--yes`; generation is resolved automatically; use when the agent is waiting for input |
| `btw` | `btw <endpoint> <resource> [text]` | `--yes`; generation is resolved automatically; use when the agent is still running |
| `interrupt` | `interrupt [soft\|hard] <endpoint> <resource> [message]` | `--yes`; generation is resolved automatically |
| `ctl` (alias `control`) | `ctl <endpoint> <resource> <action> [json]` | `--yes`; generation is resolved automatically |
| `exec` | `exec <endpoint> <resource> -- <argv...>` or `exec <endpoint> -- <argv...>`; `--yes` goes **before** `--` | `--yes`; session generation is resolved automatically; endpoint form has no generation |
| `start` | `start <endpoint> <resource> [text] --profile <id> --profile-revision <rev> --folder <path>` | `--yes`; targetless, so no generation |
| `resume` | `resume <endpoint> <resource>` or `resume <endpoint> -s <session-id>` | `--yes`; non-live authority, so no generation is invented |
| `stop` | `stop <endpoint> <resource>` | `--yes`; generation is resolved automatically |
| `clean` | `clean <endpoint> <resource>` | `--yes`; non-live authority, so no generation is required |
| `drive start` / `drive stop` | `drive <start\|stop> <endpoint> <session>` | `--yes`; start resolves generation automatically; stop uses non-live controller authority |
| `model set` | `model set <endpoint> <model-profile-id-or-name>` | `--yes` |
| `project add` | `project add <endpoint> <folder> [name]` | `--yes` |
| `project remove` | `project remove <endpoint> <project-id>` | `--yes` |

`<resource>` in every action command above accepts either the cluster resource ID (`res_...`) or the
provider session ID (`wa-...`); see "Action commands accept either identifier" for the ambiguity rule.
When one provider session ID owns several rows, `--qualifier <value>` selects one of them by the
qualifier the candidate list prints, so no `res_...` lookup is needed.

### Graceful shutdown with `/exit`

`stop` sends SIGTERM and terminates the process immediately. For a graceful shutdown, send the `/exit` command to the agent instead:

```bash
agent-cluster-cli send <endpoint> <resource> /exit --yes
```

The agent receives `/exit` as a normal input message and exits cleanly, allowing it to finish any pending work, close files, and release resources. Use this when the agent has completed its task and should shut down gracefully rather than being force-terminated.

**When to use each:**
- `/exit` via `send`: graceful shutdown of a completed or idle agent
- `stop`: force termination of a running or unresponsive agent

**Verification:** After sending `/exit`, check the session state with `list --json`. The session should transition to `stopped` or disappear from the list. If it remains `running`, the agent may not have processed the `/exit` command yet, or it may be ignoring it.

### Launching an agent non-interactively

`start` works without the REPL wizard. The only hard part is the `--profile` value.

**`--profile` takes a cluster resource ID (`res_...`), not an adapter ID and not a provider key.** Passing either of those fails with a different error code, and both exit 0, so the exit status tells you nothing:

| Value passed | error_code | Meaning |
|---|---|---|
| `topsailai-default` (provider key) | `adapter_not_configured` | no mapping, and no adapter by that name |
| `topsailai-local` (adapter ID) | `profile_not_found` | resolves as a resource but is not a launch profile |
| `res_0123456789abcdef0123456789abcdef` | `null` | works |

**How to find the resource ID.** Use `profile <endpoint>`:

```bash
agent-cluster-cli profile <endpoint>
agent-cluster-cli profile <endpoint> --json
```

It prints one row per launch handler with `PROFILE`, `ADAPTER`, `REVISION` and
`LAUNCH_PROFILE_ID`. Pass the `LAUNCH_PROFILE_ID` value to `start --profile` and the
`REVISION` value to `start --profile-revision`. `--json` returns `endpoint_id` plus a
`rows` array carrying the same fields, so a script can read the pair without parsing
a table.

An endpoint with no configured launch adapter is stated plainly rather than shown as
an empty table, and a provider that cannot answer is reported as a provider failure
rather than as an empty catalog. Those are different facts and the command keeps them
apart.

**Why this command exists.** Before it, no CLI surface exposed the catalog. Measured
on 2026-12-08 against a live endpoint, every alternative failed:

| Attempt | Result |
|---|---|
| `profile`, `profiles`, `launch`, `launch-profile`, `launch_profile`, `launch-options` | `unknown command` for every spelling |
| `show <endpoint>` and `show <endpoint> --json` | top-level keys are `capabilities`, `command_history`, `endpoint`, `inventory`; no launch profile anywhere |
| `endpoints --json` | 7 keys only (`endpoint_id`, `instance_id`, `display_name`, `hostname`, `connection_state`, `observed_at_ms`, `capability_revision`) |
| `info <session> --json` | no `launch_profile_id` field, although the binary carries that JSON tag |
| `model registry <endpoint>` | lists models, not launch profiles |
| `start` without `--profile` | `start requires --profile and --profile-revision`; it does not offer a choice. That refusal is immediate only when no task text is supplied; with `--task` the confirmation line comes first, see "The three required options are not validated at the same moment" |

**The REPL wizard does not show a profile either.** Driven through a real pty, its prompts are
`start.endpoint>` then `start.folder>` then `start.task>`; `start.task>` is the only `start.*` prompt
string in the binary. The wizard resolves the profile internally, so a human watching it never sees
the `res_...` value and cannot copy it out. Use `profile` when a script needs the value.

**The Server route works, but only from a client that signs like the CLI.** The binary contains
`/api/v1/launch-options?endpoint_id=`. A plain `curl` with `Authorization: Bearer <token>` returns
`{"code":"unauthorized"}`, because the server runs `AUTH_MODE=hmac` and rejects an unsigned bearer
header. That is a signing mismatch, **not** an unreachable route: a probe built from the project's own
`internal/client` + `internal/security` with `AuthMode = security.ModeHMAC` returns the catalog
(`err=<nil>`, one handler with `LaunchProfileID: res_...`). `profile` is that same read, exposed as a
command.

**Reading the endpoint's SQLite works, but it is a cache, not the catalog.** The endpoint mints the
`res_...` on demand: `internal/endpoint/launch.go` `LaunchOptions` calls `adapter.LaunchProfile`, which
goes through `GetOrCreateResourceID` (`internal/adapter/genericcli/adapter.go:526-535`). The
`resource_mapping` row is a side effect of that minting, so a stale row is possible. Prefer `profile`;
this read remains the fallback when the Server is unreachable.
The server container bind-mounts that file from the host:

```bash
python3 -c "
import sqlite3
c=sqlite3.connect('file:/opt/agent-cluster/data/endpoint/ac.node-1/endpoint.sqlite?mode=ro',uri=True)
cur=c.cursor()
cur.execute(\"SELECT adapter_id,provider_resource_key,resource_id FROM resource_mapping WHERE resource_kind='launch_profile'\")
for r in cur.fetchall(): print(r)
"
```

Observed on `ac.node-1` (2026-12-03), the only row:
`('topsailai-local', 'topsailai-default', 'res_0123456789abcdef0123456789abcdef')`

Observed on `ac.topsail` (2026-12-08), the only row:
`('topsailai-local', 'topsailai-default', 'res_5e008617bdff66ddb4a97da1741921de')`

The path is per endpoint: `/opt/agent-cluster/data/endpoint/{endpoint_id}/endpoint.sqlite`. Both
`ac.node-1` and `ac.topsail` had a directory at the time of measurement; the other endpoints are
unverified.

Read it read-only (`?mode=ro` in the URI). The file is owned by uid 10001 and the CLI is the only
writer, so a stray write from a shell can corrupt a live endpoint's resource mapping.

**`--profile-revision` is validated.** The current value is `topsailai-launch-v1` (`providers/topsailai/src/query.go:17`). A wrong revision returns `profile_revision_mismatch`, so it is a real check, not decoration.

**Working command, single-line task:**

```bash
agent-cluster-cli start ac.node-1 ignored \
  --profile res_0123456789abcdef0123456789abcdef \
  --profile-revision topsailai-launch-v1 \
  --folder /path/to/project \
  --task "the task text" \
  --yes
```

**The task can come from stdin, in four shapes.** All four are verified against the shipped binary.
The reader finishes on a standalone `EOF` line **or** on end of input, so a sentinel line is a
convenience rather than a requirement. The accepted task is echoed verbatim before submission, so it
can be checked before anything is launched.

```bash
# 1. Omitted task: the reader runs because no task was stated.
printf 'line one\nline two\nEOF\n' | agent-cluster-cli start ac.node-1 ignored \
  --profile res_0123456789abcdef0123456789abcdef \
  --profile-revision topsailai-launch-v1 \
  --folder /path/to/project \
  --yes

# 2. Omitted task, plain stream: end of input ends the task.
printf 'line one\nline two\n' | agent-cluster-cli start ac.node-1 ignored \
  --profile res_0123456789abcdef0123456789abcdef \
  --profile-revision topsailai-launch-v1 \
  --folder /path/to/project \
  --yes

# 3. File redirect: the file's end is the task's end.
agent-cluster-cli start ac.node-1 ignored \
  --profile res_0123456789abcdef0123456789abcdef \
  --profile-revision topsailai-launch-v1 \
  --folder /path/to/project \
  --yes < brief.txt

# 4. Dash sentinel: "-" states "read the task from stdin" explicitly.
printf 'line one\nline two\n' | agent-cluster-cli start ac.node-1 ignored \
  --profile res_0123456789abcdef0123456789abcdef \
  --profile-revision topsailai-launch-v1 \
  --folder /path/to/project \
  --task - \
  --yes
```

**`-` is the conventional stdin sentinel, and it is a statement of intent rather than a requirement.**
`--task -` and a positional `-` both read the block, so a script can say where the text comes from
instead of relying on an absent argument. The same sentinel works on `send` and `btw`, where the text
occupies a positional slot with no flag form:

```bash
printf 'the message\n' | agent-cluster-cli send ac.node-1 res_0123456789abcdef0123456789abcdef - --yes
printf 'side context\n' | agent-cluster-cli btw ac.node-1 res_0123456789abcdef0123456789abcdef - --yes
```

**A literal `-` is still sendable, through the omitted form.** The block reader treats every line as
content, so a piped `-` is the message itself:

```bash
printf -- '-\n' | agent-cluster-cli send ac.node-1 res_0123456789abcdef0123456789abcdef --yes
```

**The sentinel is not reported as a discarded block.** A `-` states that stdin is the source, so the
"stdin carries a block and an explicit text was supplied" hint is suppressed for it. That hint still
fires for real literal text, because there the pipe really is being ignored.

**`--task -` beside a positional task is still refused**, because two statements of the task conflict
regardless of what one of them contains.

The REPL wizard reaches the same multi-line reader when `start.task>` is answered with an empty line,
so neither surface is limited to one line.

**An explicit task wins over stdin, and the pipe is then discarded.** A positional task and
`--task "text"` both suppress the stdin read entirely, so `printf ... | start ... --task "x"` submits
`x` and never reads the pipe. Precedence itself is unchanged: an explicit argument is the more
specific statement of intent. The one exception is the `-` sentinel, which is not text at all: it
names stdin as the source, so it reads the block instead of suppressing it.

The discard is reported for the **positional** form only, because that is the ambiguous one: the
operator may have meant the pipe. `--task` is an explicit statement of intent, so it is silent. The
diagnostic goes to stderr and never to stdout, so `--json` output stays parseable:

```text
stdin carries a block and a positional task was supplied, so the block is ignored; omit the task to read it from stdin
```

The same rule applies to `send` and `btw`, whose positional text suppresses the block read in exactly
the same way. Those three commands — `start`, `send` and `btw` — are the only ones that read a block
from stdin; `interrupt` and every other command take their payload from arguments only, so a pipe
given to them is never read and never reported.

**Generation is never a positional.** `send` and `btw` resolve it from the exact committed inventory
row when it is omitted. A piped block therefore needs only the `-` sentinel when the caller wants to
state the input source explicitly:

```bash
printf 'the message\n' | agent-cluster-cli btw ac.node-1 res_0123456789abcdef0123456789abcdef - --yes
printf 'the message\n' | agent-cluster-cli send ac.node-1 res_0123456789abcdef0123456789abcdef - --yes
```

An explicit override is an option and can be stated without changing payload position:
`--generation 123456789`. A former positional generation is rejected as unexpected syntax, so it can
no longer be confused with text. The `-` form with closed stdin exits `2` with
`payload must not be empty`, which proves the sentinel means "take stdin" rather than literal text.
A caller whose stdin is closed must pass text as one positional; a caller with a real pipe should use
the sentinel because it avoids quoting a multi-kilobyte report into one argv token.

**The bounds, and how each one reports.** A task is bounded in total, and the refusal names the limit
rather than truncating:

| Input | Result |
|---|---|
| empty stdin, no task argument | `payload must not be empty`, exit `2` |
| total above 96 KiB (98304 bytes) | `task exceeds the maximum length of 98304 bytes`, exit `2` |
| exactly 98304 bytes, one line or many | accepted |
| quotes, backslash, `$`, backtick, tab, CJK | preserved verbatim, no shell re-interpretation |

The bound is a byte count, not a line count, so many short lines reach it just as one long line does.
There is no separate per-line bound for a task: the per-line limit is derived from the body bound, so
a single long line is refused by the body bound and never by a smaller line limit. A task that must
exceed 96 KiB is not expressible through this surface; split the work into several launches rather
than relying on truncation, because no truncation happens.

The 96 KiB figure is the contract ceiling, and the CLI reader always uses it, because the CLI has no
task-bound setting of its own. A deployment can configure a smaller bound on the Endpoint with
`AGENT_CLUSTER_ENDPOINT_TASK_MAX_BYTES` (or `--task-max-bytes`), and that smaller bound is enforced
later, by the Endpoint, so a task between the two values is read by the CLI and then refused by the
Endpoint with its own message. Treat the number in whichever message you receive as authoritative, and
do not assume the CLI's 98304 is the deployment's limit.

**`--folder` is required, and omitting it fails quietly.** The cluster refuses an empty folder with
`agent.start folder is required`, but the shipped binary exits **0** with `effect unknown` for a launch
that never happened, so a caller checking only the exit status reads a missing folder as a success.
Always state `--folder`, and treat `effect unknown` as a failure to investigate rather than a launch.

**The three required options are not validated at the same moment, and only one of them is a usage
error.** `--profile` and `--profile-revision` are checked twice. The first check sits on the path
that reads a task from stdin, before the read, so a `start` with no task text and no profile fails
immediately with `start requires --profile and --profile-revision` and exit `2`. The second check
lives in `PrepareAction`, which runs `RequireConfirmation` first and only then builds the intent, so
a `start ... --task "x"` without a profile prints the confirmation line first and refuses the pair
only once `--yes` is added. `--folder` is different: `ValidateFolder` returns nil for an empty
value, so the CLI never rejects it, and the Endpoint refuses it with `agent.start folder is
required` inside a receipt that exits `0`. Read `error_code` and `error_message` for all three, and
never infer "the options were fine" from the exit status.

**`startup_confirmed: false` is normal.** The receipt says `Launch submitted; startup is not confirmed`. Confirm in two steps:

```bash
agent-cluster-cli --json list --all | jq -r '.[] | select(.provider_session_id=="<sid>") | [.cluster_session_id,.state,.provider_generation] | @tsv'
agent-cluster-cli --json messages ac.node-1 <sid> -c 2000 | jq -r '.messages[] | "--- \(.role) ---\n\(.content)"'
```

The `messages` read is the real proof the task arrived. A session row alone is not.

**`--json` is rejected only in interactive mode.** `interactive` refuses `--json` and `--yes` with exit `2`, but a non-interactive `start --json` emits exactly one JSON document and appends no rendered table, so a script should parse that document instead of the rendered receipt.

### Meta commands

| Command | Meaning |
|---|---|
| `help [command]` | Command overview, or detailed help for one command; exits `0` |
| `interactive` (or `-i`) | Start the REPL. Requires a terminal on stdin; refuses `--json` and `--yes`; exits `2` without a terminal |

### Shorthands

| Spelling | Expands to |
|---|---|
| `lf` | `list --full` |
| `lb` | `list --brief` |
| `logf` | `logs -f` (follow is implied; a repeated `--follow` is rejected) |
| `control` | `ctl` |

## Confirmation and `--yes`

Every mutating command refuses to run without `--yes` and exits `2` with a message that names
the operation, the target and the exact payload:

```text
confirmation required for send target=res_fedcba9876543210fedcba9876543210 parameters={"text":"probe"}; rerun with --yes
```

The target is rendered as whichever identity the request carries: a cluster resource ID, or
`session=<provider-session-id>` for the `resume -s` form, or `endpoint=<endpoint-id>` for a
target-less operation such as `model set` and `project add`.

Read the `parameters=` fragment before adding `--yes`. It is the canonical payload the command
will submit, so it is the cheapest way to confirm that the text, action word or argv you meant
is the one that was parsed. This is how the argument traps below are caught before submission.

Read-only commands never ask: `list`, `refresh`, `endpoints`, `history`, `messages`, `show`,
`info`, `logs`, `events`, `status <command-id>`, `profile <endpoint>`, `project <endpoint>`,
`model <endpoint> <session>`, `model registry <endpoint>`, `drive status`, `help`. A bare `model`
or `project` only prints its usage line, so it proves nothing about the gate. `version` is not a
command at all; the binary identity is the `--version` option. The gate is unconditional for the
rest: `PrepareAction` calls `RequireConfirmation` before any capability preflight, and that
function has no exemption branch, so no mutating command quietly skips the check.

## Argument Traps

These are verified behaviours, not hypotheticals. Each one changes what a command means without
reporting an error.

- **A text payload is one argv token.** `send <endpoint> <resource> [text]` has one optional
  text positional. `send ep res hello world` is rejected with `unexpected arguments`; quote the
  message so it stays one argument. The CLI receives argv tokens, so "one token" is the rule and
  quoting is only how a shell produces one: `send ep res "hello world"` and an argv array
  `["send","ep","res","hello world"]` are the same request. Omit the text and pipe a multi-line
  block when the text is long.
- **Generation is resolved automatically and is never positional.** Live standalone operations read
  the exact resource row from committed inventory and submit its verified generation. If an explicit
  value is required, use `--generation <g>`; placing it after the payload is rejected as unexpected
  syntax instead of being mistaken for text. Endpoint and Provider still revalidate it immediately
  before mutation, so a session replaced after the lookup returns `target_generation_mismatch`.
  Human output explains that an explicit value is stale or belongs to another process and that nothing
  was applied; JSON output keeps the receipt unchanged, and the receipt still exits `0` under the
  existing contract.
- **A dash-led payload word needs `--`.** The help and version scans read the option region of the
  command line, so a payload word that looks like an option is refused rather than silently
  answered: `btw ep res -v` reports `option "-v" must be written before the command, or after
  -- if it is payload text`. Write `btw ep res -- -v` when the text really begins with a dash.
  Without the terminator the CLI would print a version banner and exit 0 while sending nothing,
  which a caller checking only the exit status cannot distinguish from success.
- **`interrupt` gives the action word its own slot.** The grammar is
  `interrupt [soft|hard] <endpoint> <resource> [message]`. The action word is a
  subcommand, exactly like `drive <start|stop|status>`, so the message is a **separate** positional
  and never has to be prefixed with an action word:
  `interrupt ep res soft "stop now"` submits `{"action":"soft_interrupt","message":"stop now"}`.
  Both actions accept a message; the cluster forwards it without deciding which action may carry
  one, because that is a provider implementation detail. A bare `interrupt ep res` submits the hard
  default. A message with no action word is refused rather than guessed, so
  `interrupt ep res "stop now"` reports `interrupt needs an action word (soft or hard) before the
  message` instead of silently choosing an action.
- **`interrupt` resolves generation automatically.** There is no positional generation slot.
  `interrupt ep res soft "stop now"` resolves the verified generation from committed inventory;
  `--generation <gen>` remains an explicit override. An unquoted message is refused with
  `unexpected arguments "stop now"; quote the message text so it stays one argument`.
- **`interrupt` accepts exactly two action words.** `soft` and `hard` are the only CLI words;
  `s`, `h`, `soft_interrupt` and `hard_interrupt` are refused with
  `interrupt needs an action word (soft or hard) before the message`. The wire names
  `soft_interrupt` and `hard_interrupt` are what the provider decodes, so they appear in the
  payload and never on the command line.
- **The `interrupt` JSON form is validated locally.** A JSON object in the message slot is
  accepted, but only with the fields `action` and `message`, and `action` must be the wire name
  that agrees with the action word. `{"action":"soft_interrupt","msg":"x"}` is refused with
  `JSON field "msg" is not part of the interrupt payload`, and `{"action":"soft"}` is refused
  with `the document carries the wire action name`. An empty `{}` receives the action word, so
  `interrupt soft ep res '{}'` submits `{"action":"soft_interrupt"}`. Prefer the plain form.
- **A message on `hard` is refused by the shipped provider, not by the cluster.** The cluster
  contract allows a message on both actions and forwards it without deciding which action may carry
  one. The TopsailAI provider does not implement that: `interrupt hard ep res "please stop"` is
  accepted by the cluster and then refused at the provider seam with
  `hard_interrupt does not accept a message` as `invalid_request` / `not_applied`. Treat this as a
  provider limitation rather than a syntax error, and use `soft` when a message must reach the agent.
- **`exec` requires `--`, and `--yes` must come before it.** Without `--` the command reports
  `usage: exec <endpoint-id> <resource-id> -- <argv...> | exec <endpoint-id> -- <argv...>`. The argv array comes from
  the shell's own word splitting and is never re-tokenized. A caller that builds argv itself, such
  as a plugin passing a list, supplies one element per program argument and never needs quoting.
  The endpoint-only form (`exec <endpoint> -- <argv>`) must not carry a generation.
  A `--yes` written after `--` becomes part of the argv, so the command stays unconfirmed and the
  refusal says `the --yes after -- is part of the command argv, so it did not confirm; write --yes
  before --`. That wording is the signal to move the flag, not to add it again. The tail is never
  rewritten, because `exec ep -- apt-get install --yes pkg` legitimately passes `--yes` to
  `apt-get`.
- **The endpoint-only form needs `AGENT_CLUSTER_ENDPOINT_COMMAND_DIR` on that Endpoint.** The form
  addresses the machine, so its working directory comes from Endpoint configuration rather than
  from a session. When the setting is unset the request is refused with
  `command_directory_unavailable` and a message naming the setting; the form is then unavailable
  until an operator configures it. This is distinct from `session_directory_unavailable`, which
  means a session-scoped request found no usable directory in provider evidence. Do not read the
  endpoint-scope refusal as "this endpoint has no session" — the form addresses no session by
  design.
- **`stop` resolves generation automatically** from committed inventory. `clean` does not require
  one, because an expired session may have no verified liveness. `--generation` remains an explicit
  override where accepted; it is never positional.
- **`drive status` takes no generation** and refuses one.
- **`drive status` accepts a cluster resource ID or a provider session ID.** The resource ID
  namespace is searched first, so a token that is both keeps its routing meaning; a provider session
  ID that matches several rows is refused with the count and the remedy rather than resolved to the
  first. `drive start` and `drive stop` accept either identifier too, because they share the action
  target resolver. Start resolves the live generation automatically; stop addresses the recorded
  controller through non-live authority.
- **`--qualifier <value>` disambiguates a provider session ID that owns several rows.** The candidate
  list prints each row's qualifier in brackets, and that value is what the flag takes. One row left
  selects it; several left is still refused with the remaining candidates; a value no row carries is
  refused with the rows that exist. `drive status` and the endpoint-only `exec` form refuse the flag,
  because neither addresses a session row.
- **`-n` and `--lines` are the same bound on both surfaces.** `logs ep res -n 3` works standalone.
  Stating both with different values is refused with `--lines 5 and -n 3 disagree; state the bound
  once`, because either choice would silently ignore a bound the operator stated.
- **`resume` accepts either `-s <session-id>` or a positional resource ID, never both.** Resume
  uses non-live authority and does not invent a generation. An optional explicit `--generation`
  remains non-live evidence; generation is never positional.
- **`messages` rejects a disagreeing duplicate bound.** `-c 100 --max-chars 200` fails with
  `--max-chars 200 and -c 100 disagree; state the bound once`. A value above the ceiling is
  rejected rather than clamped, so the bound honoured is the bound asked for.
- **`model` and `project` subcommands are recognised only as the first argument**, so an
  endpoint identifier that happens to be spelled `set`, `registry`, `add` or `remove` is still
  usable in the read form.
- **`--endpoint-token` requires a single endpoint**, stated with `--endpoint` or as the
  command's own endpoint argument.

## JSON Output Shapes

`--json` writes one document to stdout. Verified shapes:

| Command | Document |
|---|---|
| `list`, `refresh` | Array of session rows: `endpoint_id`, `adapter_id`, `cluster_session_id`, `provider_session_id`, `provider_display_name`, `provider_project_workspace`, `provider_generation`, `state`, `collection_status`, `stale`, `unknown`, `last_success_at_ms`, `messages`, `drive` |
| `endpoints` | Array: `endpoint_id`, `instance_id`, `display_name`, `hostname`, `connection_state`, `observed_at_ms`, `capability_revision` |
| `show` | Object: `capabilities`, `command_history`, `endpoint`, `inventory`, `session` |
| `info` | Object: `endpoint_id`, `session`, `provider_metadata`, `provider_runtime` |
| `logs` | Object: `data`, `observed_at_ms`, `truncated` |
| `logs --follow --json` | One document per record, carrying a `Lines` array |
| `history` | Object: `endpoint_id`, `rows` |
| `project` | Object: `projects` (each with `project_id`, `name`, `path`) |
| `model registry` | Object: `endpoint_id`, `rows` (each with `no`, `model_profile_id`, `provider_display_name`, `available`) |
| `messages` | Object: `endpoint_id`, `provider_session_id`, `messages` |
| `drive status` | Object: `endpoint_id`, `cluster_session_id`, `provider_generation`, `observed_at_ms`, `drive` (`state`, `reason`, `verified`, `observed_at_ms`) |
| Action commands, `status` | Receipt envelope carrying both spellings of each field: `CommandID`/`command_id`, `Status`/`status`, `Phase`/`phase`, `DeliveryBoundary`/`delivery_boundary`, `EffectCertainty`/`effect_certainty`, `ErrorCode`/`error_code`, `ProviderResponse`/`provider_response`, `ProviderResponseTruncated`/`provider_response_truncated`, `intent_json`, `request_hash` |

The rendered (non-JSON) form of an action result prints the status label, then
`command_id`, `phase`, `delivery_boundary`, `effect_certainty`, `outcome`, `error_code`,
`error_message`, then a `provider_response:` section holding the provider's own document. A
`finished` receipt renders only `confirmed result`, so use `--json` when you need the full
evidence.

## Exit Codes and Failure Semantics

| Code | Meaning |
|---|---|
| `0` | Success — **and also a rejected or failed receipt**, and also `help` and `--version` |
| `2` | Usage error, missing `--yes`, configuration error, unknown command, unknown flag, **and a missing target on a read command** |
| `130` | Interactive REPL interrupted |

Three failure classes exist, and the difference decides what a script must do:

| Class | Exit | Example | Meaning |
|---|---|---|---|
| **Receipt rejection** | `0` | `resume` on a live session → `status: rejected`, `error_code: target_still_active`; `send` to a nonexistent resource → `error_code: target_not_found` | The command reached the Endpoint and was refused. The receipt is the authority |
| **Local or transport failure** | `2` | `show no-such-endpoint` → `endpoint or session "..." was not found`; `info res_doesnotexist` → `session "..." was not found on any endpoint`; `status cmd_doesnotexist` → `server request failed (404): not_found`; `send node-1 ...` → `endpoint "node-1" inventory not found` | The command never produced a receipt. Nothing was submitted |
| **Read failure** | `2` | `--json logs ep <provider-session-id>` → stderr `output snapshot failed: unknown_resource`, stdout empty | The read failed. One shared guard performs the read and the check before either renderer runs, so the human and `--json` forms fail identically |

Consequences you must respect:

- Never treat exit `0` as proof that an action happened. Read `status` and `error_code`.
  Verified example: `resume` on a live session exits `0` with `status: rejected`,
  `error_code: target_still_active`, `effect_certainty: not_applied`.
- **A nonexistent resource is not a local failure for an action command.** Verified on 2026-11-30:
  `send`, `btw`, `stop`, `interrupt`, `clean` and `resume` against `res_0000...dead` all exit `0`
  with `error_code: target_not_found`. A script that only checks the exit status reports a
  successful send that never happened.
- A `--json` read that fails exits `2` and prints nothing on stdout, so an empty `data` field now
  means the read succeeded and the provider had nothing to show.
- Never treat exit `2` as proof that the command was malformed. A missing target on a read command
  also exits `2`, so read the message before concluding that the syntax was wrong.
- A usage error exits `2` and writes the reason to stderr, so a script can distinguish "the
  command was malformed" from "the Endpoint refused the command".
- A non-interactive command never silently degrades to a weaker behaviour. If the stronger
  behaviour is unavailable it fails explicitly rather than returning cached or partial data
  under the same command name.
- `logs --follow` ends on SIGINT with `log.follow> follow stopped` and exit `0`. That is a
  normal stop, not a failure.

## Credentials and Configuration

The CLI resolves configuration from five sources, first match wins per key:

| Rank | Source |
|---|---|
| 1 | Explicit flag (`--server-url`, `--token`) |
| 2 | Process environment |
| 3 | `/opt/agent-cluster/bin/.env.local` |
| 4 | `${HOME}/.topsailai/.topsailai_agent_cluster.env` |
| 5 | Built-in default (`http://127.0.0.1:8080`, empty token) |

Keys: `AGENT_CLUSTER_CLI_SERVER_URL`, `_SERVER_TOKEN`, `_AUTH_MODE`, `_SERVER_PROFILES`,
`_SERVER_PROFILE_TOKENS`, `_SERVER_PROFILE`, `_SERVER_PROFILE_STICKY_FILE`,
`_ENDPOINT_TOKENS`, `_HISTORY_FILE`, `_HISTORY_MAX_ENTRIES`, `_HISTORY_MAX_SIZE_MB`,
`_HISTORY_MAX_BACKUPS`.

The legacy names (`AGENT_CLUSTER_SERVER_URL`, `AGENT_CLUSTER_TOKEN`, `AGENT_CLUSTER_CLI_TOKEN`,
`AGENT_CLUSTER_ENDPOINT_TOKENS`, `AGENT_CLUSTER_HISTORY_*`) are **no longer read**. A CLI that
still exports one of them silently uses the built-in default, and no warning is printed.

Two credentials are independent. The Server token is verified by the Server and terminates
there. The Endpoint token is verified by the Endpoint and forwarded opaquely by the Server, so a
missing Endpoint token produces a `policy_denied` refusal that the CLI annotates with the
missing configuration key. In `hmac` mode the Endpoint token must be in `key_id.secret` form; a
token that cannot be signed is reported as a local configuration error before anything is sent.

## Common Pitfalls

- **Reading the exit status instead of the receipt.** A refused action exits `0`. Parse
  `status`/`error_code`, or you will report a refusal as a success.
- **Forgetting `--yes` and calling it a failure.** The refusal is exit `2` with the exact
  payload printed. Read that payload, then re-run with `--yes` only if it is what you meant.
- **Splitting a text payload across argv tokens.** Extra words are rejected instead of being
  mistaken for generation. Pass the text as one token, or pipe a block and finish it with a
  standalone `EOF` line or Ctrl+D.
- **Writing a dash-led payload word without `--`.** The word is refused as a misplaced option, and
  before that guard existed it printed a version banner and exited 0 while sending nothing. Write
  `--` before the payload when the text begins with a dash.
- **Passing both `--task` and a positional task to `start`.** The two spellings state one value, so
  the pair is refused with `start accepts either --task or a positional task, not both; the
  positional "..." would be discarded`. Choose one; the positional was previously dropped and the
  command still reported success.
- **Assuming `list` is fresh.** `list` renders only the persisted inventory. Use `refresh` when
  the answer must be current, and remember `refresh` is the only command that forces a
  collection.
- **Expecting `list` to show every endpoint.** Offline endpoints are omitted by default and
  reported as a hidden count on stdout; `--all` includes them.
- **Writing `--endpoint` in front of a command that takes the endpoint positionally.** The flag is
  accepted and then ignored, so the positional count is one short and the command prints its own
  usage line — which reads as a syntax mistake rather than a swallowed flag. `--endpoint` filters
  `list`/`refresh`/`endpoints` only; every other command takes the endpoint as its first positional.
- **Addressing a session by the rendered `NO` column.** That number exists only in an interactive
  render, so no standalone command accepts it. Use `SESSION_ID` (`wa-...`) or the `res_...` from
  `--json`.
- **Reading a path out of a rendered table.** Long paths keep only their last 20 columns, so
  `/srv/work/topsailai-weixin/workspace` and `/data/work/topsailai-weixin/workspace` both render as
  `...lai-weixin/workspace`. Read `provider_project_workspace` from `--json` before using a path for
  anything.
- **Using a cluster resource ID where a provider session ID is required.** `messages` accepts
  only the provider session ID, because a stopped session has no cluster resource ID.
- **Using a provider session ID where a cluster resource ID is required.** `logs` accepts only the
  cluster resource ID, so `logs ep 20261123131848` fails with
  `output snapshot failed: unknown_resource` and exits `2` in both the human and `--json` forms.
  `drive status` is the exception among the drive actions: it also accepts a provider session ID,
  because it reads persisted data rather than addressing a live process. The two reads take opposite
  identifiers; see "The Daily Workflow" above.
- **Treating `model <endpoint> <session>` as always available.** It is a live provider query and
  can fail with `provider_error`; `model registry` is the machine-level read and is the safer
  probe.
- **Assuming `drive stop` stops the agent.** A driver injects input on the operator's behalf; it
  is not the agent. `drive stop` leaves the agent running.
- **Assuming `project remove` deletes a folder.** It removes one registry entry only. The folder
  and its contents are untouched.
- **Assuming `clean` always deletes something.** It deletes only provider-owned expired
  artifacts for one exact session. The provider reports four delivery states, and only one of
  them removed anything: `nothing_to_delete` (no eligible file, or every candidate was skipped
  by mutation-time revalidation), `preview` (files are eligible but the provider was not
  confirmed), `partial` (some deletions failed), and `deleted`. The eligibility rule is stated
  in the provider message: files must be idle and older than three days. Check `deleted` and
  `failed` rather than assuming success.
- **Parsing stdout when diagnostics are mixed in.** The resolved Server profile line goes to
  stderr, so `--json` on stdout stays clean. Do not merge the streams before parsing.
- **Writing global options after a positional payload.** They are hoisted, so a flag written
  after the payload is still a flag. That is convenient, and it is also why a mutating command
  can run when you believed you were only inspecting it. Hoisting stops at `--`: a flag written
  after the separator is argv, so `exec ep -- ls --yes` runs `ls --yes` unconfirmed instead of
  confirming the command.
- **Sending `send` when `btw` was meant, or the reverse.** `send` submits a turn the agent must
  answer; `btw` injects context into a running agent. Read `state` from `--json list` first, and
  prefer `btw` when the state is unclear.
- **Reaching a local agent through the cluster CLI, or a cluster agent through `topsailai
  runtime`.** The cluster CLI addresses a cluster resource and works across endpoints; `topsailai
  runtime` addresses one local process. A local task agent also needs `--is-task` on the actions
  that accept it, and a nonexistent local target exits `3` rather than the cluster's `2`.
- **Assuming `topsailai2` is portable.** It is the human's spoken name for the cluster CLI, and on
  this host it is a real symlink to `agent-cluster-cli`. Another host may not have it, so run
  `agent-cluster-cli` in scripts and treat the symlink as a local convenience.

## Verification Checklist

- [ ] The command spelling was taken from `agent-cluster-cli help <command>`, not recalled.
- [ ] Every text payload is one argv token, or a piped block terminated by `EOF`.
- [ ] A dash-led payload word is written after `--`, and `start` carries only one task spelling.
- [ ] Every mutating command carries `--yes`, and the printed `parameters=` was read first.
- [ ] The result was judged by `status`/`error_code`, not by the exit status alone.
- [ ] `--json` was used when the result must be parsed, and stdout was parsed without stderr.
- [ ] `refresh` was used when the answer had to be current, and `list` was not assumed fresh.
- [ ] The credential came from the documented source, and no legacy variable name was relied on.
- [ ] A destructive command was confirmed against the exact target; live generation was resolved from committed inventory or supplied explicitly and still revalidated before mutation.
- [ ] The entry point matched where the agent runs: `topsailai runtime` for a local process,
  `agent-cluster-cli` for a cluster resource.
- [ ] `send` was used only for an agent waiting on input, and `btw` for a running agent.
- [ ] `logs` was read with the cluster resource ID to see what the agent is actually doing.

## File Structure Description

- **bin/**: None. This skill ships no executable of its own. It documents the installed
  `agent-cluster-cli`, whose default deployment location is
  `/opt/agent-cluster/bin/agent-cluster-cli`. That path is the product root every node and role
  installs under, so it is the path to name in a script, a unit file or a diagnostic. The
  `topsailai2` symlink in `/usr/local/sbin` resolves to it, but it is a local convenience that
  another host may not have, so it is not the deployment location.
- **scripts/**: None. Every command in this skill is invoked directly.
- **references/**: None. The command grammar, confirmation matrix, JSON shapes and exit codes
  are complete in this document.
- **assets/**: None.
