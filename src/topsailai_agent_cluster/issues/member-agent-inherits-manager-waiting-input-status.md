---
maintainer: AI
author: DawsonLin
status: open
created: 2026-12-01
---

# A member agent inherits its manager's `waiting_input` status

## Symptom

A task (member) agent that is actively running is reported as `waiting_input` whenever its
manager agent is waiting for input. The member is not waiting for anything; it is working.

Reported by the human on 2026-12-01, wording normalized, meaning preserved:

> A member agent's state follows the manager agent's state. When the manager is `waiting-input`,
> the member also shows `waiting-input`, even though the member is still running.

## Verified evidence

Live inventory on this host, one session with a manager row and two task rows:

| Row | pid | reported status | process alive |
|---|---|---|---|
| manager | 1287093 | `input` | yes, `cli/ai_team.py`, 02:35:38 |
| task | 1946239 | `input` | **yes**, `cli/team_agent.py`, 34:41 |
| task | 2029562 | `idle` | no |

The middle row is the defect: the process is alive and working, and it is reported as `input`.

Pipe ownership, checked directly:

```text
wa-b1362b1f548c.1287093.session.pipe   exists, held by pid 1287093 (fd 38)
wa-b1362b1f548c.1946239.session.pipe   does not exist
```

The task holds no session pipe of its own. Its `input` status therefore cannot come from its own
process.

## Root cause, traced to the producer

The status is produced by the provider project, not by the cluster. The cluster forwards what the
provider reports and contains no inheritance logic.

1. `cli/cli_topsailai/log_files.py:305-314` assigns every task row the **parent manager's** pid:

   ```python
   session_pids = {
       item["session_id"]: item["pid"]
       for item in log_files
       if not item["is_task"] and item["session_id"] not in (None, "(temp)")
   }
   for item in log_files:
       if item["is_task"]:
           item["session_pid"] = session_pids.get(item["session_id"])
       else:
           item["session_pid"] = item["pid"]
   ```

2. `cli/cli_topsailai/formatting.py:183-186` derives the status from that row:

   ```python
   file_info["workspace_status"] = (
       "input" if pid and is_session_pipe_open(file_info)
       else "running" if pid else "idle"
   )
   ```

3. `cli/cli_topsailai/log_files.py:575-590` checks **both** pids:

   ```python
   for pid in (row_pid, session_pid):
       ...
       if is_process_holding_file(pid, pipe_path):
           return True
   ```

For a task row, `session_pid` is the manager, the manager holds its own pipe, so the probe returns
true and the task is reported as `input`.

## The provider already knows this hazard, and works around it at one site only

`cli/cli_topsailai/workspace_kill_graceful.py:151-156` states the problem and overrides the field
before probing:

```python
# The agent state is judged on the row's own pipe, never on its parent's.
# ``is_session_pipe_open`` checks the row PID and then the ``session_pid``
# fallback, and a task row's ``session_pid`` is its parent manager. Judging
# a member by its manager's pipe would authorize a delivery the member
# cannot consume, because the manager's pipe belongs to a different process.
# The probe row therefore states the row's own PID as its session PID, which
# makes the fallback resolve to the same process instead of the parent.
probe_row = dict(row, session_pid=row.get("pid"))
```

So the hazard is documented and corrected on the kill path, while the display path at
`formatting.py:184` still uses the raw row. This is the recorded class of defect where a helper
duplicated across two routes drifts: the fix landed on one route and the other kept the old
behaviour.

## Why the cluster cannot fix it

The cluster maps each row's own `state`/`status` (`providers/topsailai/src/read.go:281-286`) and
contains no parent lookup. Correcting the value in the cluster would make the cluster the author of
a provider fact, which the seam rule forbids. The fix belongs in the provider project.

## Impact

- An operator reads a working member as blocked on input, and may send it input it does not need,
  or stop supervising it.
- Any consumer that treats `waiting_input` as "needs an operator answer" is wrong for every member
  row whose manager is waiting.
- The `drive` controller, which submits input when a session is waiting, could act on a member that
  is not waiting.

## Fix direction

Make the row's own process the only authority for its own status, and remove the parent fallback
from the status probe rather than patching each caller.

- `is_session_pipe_open` should not consult `session_pid` for a task row, or the caller should pass
  the row's own pid as the probe row does. Prefer one shared helper so the kill path and the display
  path cannot drift again.
- Keep `session_pid` for the completion filter, which legitimately needs the parent record
  (`log_files.py:511-515`). The two uses are different and must not share one field blindly.
- Add a regression test with a manager holding a pipe and a live task holding none, asserting the
  task reports `running`, not `input`.

### The four callers are asymmetric, and only the display path lacks the override

`is_session_pipe_open` has four production callers. Three of them already force the probe onto the
row's own pid, and only the display path does not:

| Caller | Passes the row's own pid as `session_pid` | Consequence |
|---|---|---|
| `workspace_kill_graceful.py:156` | yes, `probe_row = dict(row, session_pid=row.get("pid"))` | correct |
| `scripts/session_agent_driver/driver_targets.py:17` | yes, `dict(record, session_pid=record.get("pid"))` | correct |
| `scripts/session_agent_driver/session_agent_driver.py:242` | passes records through `observe_records` | inherits whatever the record carries |
| `formatting.py:184` | no, passes `file_info` unchanged | **the defect** |

This asymmetry is the strongest evidence that the intended contract is "judge the row by its own
pipe", and that the display path is the one site that was never updated. It also decides the minimal
fix: change the display call site to pass the row's own pid, exactly as the kill path already does.

Changing `is_session_pipe_open` itself to ignore `session_pid` for task rows would be the wrong
repair, because it would silently change the behaviour of the other three callers, two of which
depend on the override being applied at the call site rather than inside the helper. The helper's
two-pid probe is not itself the defect; the defect is one caller that supplies a parent pid and then
asks the helper to judge the row by it.

The regression test must therefore assert the composed display path, not the helper: a manager row
holding its own pipe plus a live task row holding none must render the task as `running`. A test of
`is_session_pipe_open` alone would pass both before and after the fix, because the helper is behaving
as designed in both cases.

## Scope note

The defect is in the `topsailai` provider project. This record lives in the cluster workspace
because the cluster is where it was observed and where the plan is tracked; the code change must be
made and verified in the provider project.
