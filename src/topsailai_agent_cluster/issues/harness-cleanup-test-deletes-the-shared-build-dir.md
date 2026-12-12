---
maintainer: AI
author: DawsonLin
workspace: /TopsailAI/src/topsailai_agent_cluster
ProjectFolder: /TopsailAI/src/topsailai_agent_cluster
ProjectRootFolder: /TopsailAI
ProjectCode: topsailai_agent_cluster
programming_language: go
---

# The harness cleanup test deletes the shared build directory that a parallel BDD package is executing

## Trigger

Found on 2026-12-13 while verifying an unrelated change (moving `VERSION` and the
release `Makefile` to the repository root). The full suite was run through the
repository-root Makefile:

```
make -C <repo> test
```

## Symptom

`tests/bdd` fails with four scenarios while every other package passes:

```
--- FAIL: TestFeatures (366.19s)
    --- FAIL: TestFeatures/one_failed_source_does_not_affect_another_source
        suite.go:640: start process .../src/topsailai_agent_cluster/.tmp/test-build/agent-cluster-server:
            fork/exec ...: no such file or directory
    --- FAIL: TestFeatures/failed_source_retains_its_last_successful_data_as_stale
    --- FAIL: TestFeatures/first_source_failure_is_unknown_rather_than_an_empty_list
    --- FAIL: TestFeatures/cancellation_and_dispatch_have_one_atomic_winner_through_the_real_boundary
        dispatch winner provider invocation count=0, want 1
174 scenarios (170 passed, 4 failed)
```

The same package passes when run alone:

```
TMPDIR=.../.tmp/test-tmp AGENT_CLUSTER_TEST_BUILD_DIR=.../.tmp/test-build \
  go test ./tests/bdd -count=1 -timeout 20m
ok  topsailai_agent_cluster/tests/bdd  353.018s
```

## Root cause

`go test ./...` runs packages in parallel. Two packages disagree about who owns
`.tmp/test-build`:

- `tests/bdd` (through `tests/harness`) resolves the default shared build
  directory and executes the three binaries in it.
- `tests/harness`'s own `TestCleanupSharedBuildDirRemovesOnlyOwnedDirectory`
  clears the override with `t.Setenv(sharedBuildDirEnv, "")`, resolves the same
  default directory, records it as owned, and calls `CleanupSharedBuildDir`,
  which runs `os.RemoveAll(dir)`.

Measured directly: seeding the directory with a marker and the three binaries,
then running only that one test, leaves the directory absent.

```
=== seed the shared build dir ===
SEED-MARKER
agent-cluster-cli
agent-cluster-endpoint
agent-cluster-server
=== run ONLY the harness cleanup test ===
--- PASS: TestCleanupSharedBuildDirRemovesOnlyOwnedDirectory (0.01s)
=== shared build dir after the harness test ===
ls: cannot access '.../src/topsailai_agent_cluster/.tmp/test-build': No such file or directory
```

So the test proves its own contract correctly and destroys a directory another
package is using at the same time. The BDD scenarios that need the Server or the
Endpoint then fail to `fork/exec`, and the cancellation scenario reports
`provider invocation count=0` because its provider never started.

## Impact

`make test` is not a reliable gate: it fails intermittently depending on package
scheduling, and the failure looks like a product defect in inventory and
cancellation behaviour rather than a test-infrastructure collision. A developer
who trusts the red result will investigate the wrong component.

## Suggested direction

The cleanup test must not operate on the shared default path. Point it at a
`t.TempDir()` for both halves, so it still proves "owned is removed" and
"caller-supplied is preserved" without touching the directory a concurrent
package executes from. Alternatively, give the harness package its own
`AGENT_CLUSTER_TEST_BUILD_DIR` in the `test` target so the two packages never
share a path.

## Scope note

Not caused by, and not fixed in, the `VERSION`/`Makefile` relocation change.
`tests/harness/sharedbuild_test.go` is unmodified by that work.
