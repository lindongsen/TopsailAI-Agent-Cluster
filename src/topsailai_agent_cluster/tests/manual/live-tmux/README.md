---
maintainer: AI
author: DawsonLin
---

# Live manual test via tmux

This is an operator acceptance procedure, not a claim that unit tests prove live behavior. Execute modules in order. Inspect the actual terminal after each command. A driver may send reproducible keystrokes and capture evidence; visual checks and effect verification remain explicit.

## Run order

- [Environment and ownership](environment.md)
- [Help and command contracts](help.md)
- [Navigation and observation](navigation.md)
- [Terminal editing](editing.md)
- [Lifecycle and control](lifecycle.md)
- [Provider control and allowlisted command execution](control-and-exec.md)
- [Failures and cleanup](failures.md)
- [Execution status](results.md)

Use PASS only with fresh command output and the required effect. FAIL stops dependent checks until repaired and rerun. BLOCKED is not PASS. Capability absence is UNSUPPORTED only when accurately advertised; advertised-but-broken is FAIL. Never equate queued delivery, command completion and agent consumption.

Every case records case ID, input including keys, precondition, output, expected state, actual state, elapsed time and evidence. Full help and command transcripts live under workspace `.tmp/live-tmux-audit/`; no credentials in persisted documentation. Dynamic values `<endpoint>`, `<resource>`, `<generation>`, `<command-id>`, `<session-id>` and `<time>` come from the current run, never copied from old runs.

The documented interactive command set is list, endpoints, cd, show, info, start, resume, stop, clean, btw, interrupt, ctl, drive, logs, events, send, status, refresh, watch, project, history, messages, model, profile, personalization, help, quit, exit. Aliases: ?=help, q=quit, r=refresh, l=list, w=watch, control=ctl, >=send, m=model. `quit` is scope-aware: outside workspace scope it returns to workspace scope and re-renders the list like a bare `cd`, while in workspace scope it leaves the REPL. `q` is only an alias of `quit`, so both spellings always behave identically. `exit` is a separate canonical command that leaves the REPL from every scope, so it is never an alias and never navigates. Standalone CLI flags are not implicitly supported in the REPL, with one exception: the global presentation flags `--no-color` and `--no-truncate` are parsed before the command word and therefore apply to every table the REPL renders. See [Narrow terminal presentation](navigation.md#narrow-terminal-presentation).

`!` is an input-prefix form rather than a command word, so it has no `help <command>` entry of its own and is not part of the command set above. A line beginning with `!` is recognised before the command word is split, so `!git status` never reaches the dispatcher as a command named `!git`. It runs in session scope and in endpoint scope; workspace scope refuses it, because a command must run on a named machine. Its behaviour is reachable non-interactively through `exec`, which is the contract surface and always requires a session target; see [Provider control and allowlisted command execution](control-and-exec.md).

`watch [interval] [--force] [-a|--all] [-t|--trigger[=<path>]] [-b|--bell]` re-renders the list on a timer until any key is pressed, and `-t` is the short spelling of `--trigger`. It collects once immediately on start, before the first tick, so the current inventory appears at once instead of after a whole interval. The default re-reads the persisted inventory every 5s; `--force` performs a forced Endpoint collection with a 10s floor, because each tick launches one provider discovery per endpoint. The table layout is re-read on every render, so resizing the terminal during a loop is honoured on the next tick instead of being frozen at the width in force when the command started. A tick that produces an unchanged payload prints nothing, so the table does not reprint identical content. A tick that changes the row set prints one rebinding diagnostic, so a row number never changes silently. The keypress that stops the loop is then applied normally, so erase it with backspace before typing the next command. `watch` is unavailable in session scope, because a forced refresh can invalidate the pinned session.

`-b` is the short spelling of `--bell`, which rings the terminal bell on any observed state change. It is opt-in, it is silent on the first collection because that collection describes what was already there, and it rings once per tick however many sessions changed. The bell answers "did any state change", which is a different question from the suppression above: a tick whose table reprints only because a `DATA_STATUS` timestamp moved rings nothing, and a tick that observed a state change rings even when the rendered table is identical. The bell is a BEL byte written into the terminal stream, so it reaches the operator's own terminal over SSH; it is not the same mechanism as `--trigger`, whose script runs on the Endpoint host and cannot write to the operator's terminal. See [watch_bell.py](watch_bell.py) for the acceptance procedure.

`btw` is the only spelling of context injection: the REPL dispatches no `inject` command word and registers no alias for it, so `help btw` is the only entry that describes the behaviour. `btw` submits the text it is given directly, without a confirmation question, because the command word and the text are already on screen; a bare `btw` reads a multi-line context block instead.
