---
maintainer: AI
author: DawsonLin
status: active
created: 2026-12-07
---

# Development

Setup, build, test and directory layout for this project. Product intent lives in `README.md`;
requirements and boundaries live in `PRD.md` and `Contract.md`. This document records only how to
work on the code.

## Prerequisites

- Go 1.25 or newer. The module declares `go 1.25.0`; the toolchain used for verification is
  `go1.25.12`.
- `make`, `git`, and a POSIX shell. The `Makefile` sets `SHELL := /bin/bash`.
- Optional, only for the targets that need them: `dpkg-deb` for the packaging targets and a container
  runtime for the image targets.

The project has no runtime dependency on a database server. SQLite is embedded and its migrations are
compiled into the binaries, so no migration file is read from disk at runtime.

## Build

```text
make build
```

Writes the three role binaries to `bin/`: `agent-cluster-server`, `agent-cluster-endpoint` and
`agent-cluster-cli`. `scripts/start-local-cluster.sh` loads them from that directory, which is why the
production output is `bin/` rather than `.tmp/`.

```text
make build-testhooks
```

Writes the same three binaries with the `testhooks` build tag to `.tmp/artifacts/`. The instrumented
variant is kept separate on purpose: building it over `bin/` would replace the binaries a running
cluster is using.

```text
make vet
make fmt-check
```

`vet` runs `go vet ./...`. `fmt-check` fails when any file is not `gofmt`-clean. `make fmt` rewrites
the files instead.

## Release

The default state of this project is development. A release is an exception that needs two
conditions, both met at once: `VERSION` holds the intended `0.x.y` and that change is committed, and
a human explicitly approved shipping it. Neither alone is enough. A committed `VERSION` without
approval is a prepared release nobody authorised; approval without a committed `VERSION` has nothing
to tag.

```text
make deb DEB_SITE=<site> \
     DEB_CONFIG_SERVER=<site server node.conf> \
     DEB_CONFIG_ENDPOINT=<site endpoint node.conf>
make image-build
```

A config package carries one site's addresses and TLS identity, so it is never built from the
example template. The builder refuses a config package with no `--config`, and `make deb` refuses
before compiling anything, because a package built from `conf/node.<role>.conf.example` installs a
loopback configuration over the site's real one. Each config role needs its own file: the builder
compares the file's `ROLE` against the role being packaged, so one file cannot serve both. For a
local packaging check that is not deployed, pass `DEB_ALLOW_EXAMPLE_CONFIG=1` instead.

Both produce a development build by default, whatever the tree state. A development build carries
`0.x.y-0.dev<commit-time>.<short-commit>`, takes no `v0.x.y` tag, and does not move `latest`. A clean
tree means only that the work is committed; it is not evidence that anyone approved a release, so
cleanliness never selects the release revision.

```text
make release-check
```

Verifies the mechanical half of the release conditions and refuses when any fails: `VERSION` is
present and matches `0.x.y`, `VERSION` is committed, the tree is clean, the committed `VERSION`
equals the file, and the tag does not exist yet. The tag must not exist, because the release sequence
tags the commit only after the artifacts are built and verified.

What it cannot check is the other half: that a human approved this release. Approval is a discipline,
not a machine-checkable fact, and the target says so rather than implying its pass is authorisation.

```text
make release DEB_SITE=<site>
```

Builds the artifacts of one authorised release: `release-check` first, then the packages and the
image under one shared string `0.x.y-<RELEASE_REVISION>`. It deliberately does not create the tag.
Tagging requires explicit human permission, so a build target must never perform it as a side effect;
the two commands are printed as the next step instead.

The revision is stated by the target rather than inferred, because one version gets one tag and two
people must not pick different revisions for it. It appears in the package version only, never in
`VERSION` and never in the tag name.

## Test

The `Makefile` is the single entry point for tests, and it exposes two independent axes. A component
or larger-scope run MUST go through a `make` target rather than an ad-hoc `go test` invocation, because
a target carries the package group, the build tags and the working directory in one place.

By component, for unit tests:

| Target | Scope |
|---|---|
| `make test-unit-common` | packages shared by Server and Endpoint, including `internal/channel` |
| `make test-unit-server` | Server-only packages |
| `make test-unit-endpoint` | Endpoint-only packages |
| `make test-unit-cli` | CLI and TUI packages |
| `make test-unit` | all four groups above |

The groups are explicit package lists, not directory patterns, because package ownership is not
directory nesting: `internal/channel` is shared, so it is verified once with common instead of twice,
while `internal/adapter` is Endpoint-only even though it sits beside shared packages. A new package
has to be assigned to a group deliberately.

By kind:

| Target | Scope |
|---|---|
| `make test-unit` | unit tests, split by component as above |
| `make test-provider-schema` | Provider CLI contract: strict Go DTOs and the JSON Schema inventory |
| `make test-conformance` | executable conformance driven against the Mock Provider binary |
| `make test-provider-topsailai` | the independent TopsailAI Provider module, tested outside the root module |
| `make test-provider-topsailai-conformance` | conformance driven against the real TopsailAI Provider binary |
| `make test-bdd` | Gherkin scenarios, run as six groups |
| `make test-integration` | tagged integration suite |
| `make test-packaging` | Debian package assertions |
| `make test-harness` | the shared test harness itself |
| `make test-cli-standalone-contract` | offline standalone CLI contract and harness self-tests (build tag `clievolution`, 16 tests) |
| `make test-cli-standalone-cluster` | real isolated-cluster read-only standalone CLI tests (build tag `clievolution`, 7 tests) |
| `make test-all` | `fmt-check` plus the kinds below it, minus the exclusions stated after the table |

`test-all` deliberately does not include `test-provider-topsailai` or
`test-provider-topsailai-conformance`. Those two build and test a separate Go module, so they are run
explicitly when a change touches the Provider. Run them before committing any Provider change.

`test-all` also does not include the `test-live-smoke*` targets or the two `test-cli-standalone-*`
targets. The live smoke targets start real Server, Endpoint and Provider processes, and the standalone
targets either drive a real isolated cluster or carry a build tag that keeps them out of the default
`go test ./...` run; each is invoked explicitly.

`make test-clean` removes the test temporary directories. It refuses to run when either variable is
empty, because `rm -rf $(TEST_TMP_DIR)` with an empty value becomes `rm -rf /`.

## Test temporary directories

Every test artifact is written under `.tmp/`, never into the source tree. Two variables control it and
both have defaults, so a plain `make test-unit` needs no configuration:

| Variable | Default | Purpose |
|---|---|---|
| `TEST_TMP_DIR` | `.tmp/test-tmp` | passed to every test target as `TMPDIR` |
| `BDD_BUILD_DIR` | `.tmp/test-build` | passed to the BDD suite as `AGENT_CLUSTER_TEST_BUILD_DIR` |

`TMPDIR` matters because Go removes a `t.TempDir()` tree when the test function returns, so a killed or
interrupted run leaves the whole tree behind. Under the system temporary directory that residue is
invisible to `du` on the project tree and accumulates until the filesystem fills. Pointing `TMPDIR` at
`.tmp/test-tmp` keeps it where `make test-clean` can remove it.

`BDD_BUILD_DIR` keeps the shared test binaries across the six BDD groups. Without it each group would
rebuild them, and the first group would delete the cache the next five depend on.

## Provider guards and the TopsailAI source root

The guards in `providers/topsailai` read the TopsailAI business CLI source to prove that the shipped
catalog names only actions the Provider really executes, that pinned instruction names are registered,
and that every flag this executable sends to `workspace list` is registered. That project is separate
from this one and is not always checked out beside it, so its location is discovered rather than
assumed.

The guards search three places in order:

1. `AGENT_CLUSTER_TEST_PROVIDER_TOPSAILAI_SOURCE_ROOT`, when set.
2. The sibling layout, where both projects share one parent directory.
3. `/TopsailAI/src`, then that directory's immediate children.

A candidate is accepted only when it contains `cli/cli_topsailai`, so a wrong candidate is skipped
rather than trusted. The project is identified by the CLI it contains, never by the candidate's own
name.

**`/TopsailAI/src` is the default for this machine's development layout, not a product path. Any other
environment overrides it with `AGENT_CLUSTER_TEST_PROVIDER_TOPSAILAI_SOURCE_ROOT`.**

The two failure directions are deliberately different:

- A configured value that does not contain `cli/cli_topsailai` fails the guard. A wrong configuration
  must never degrade into a silent skip, because an operator who mistyped a path would otherwise
  believe the guard ran.
- An unset value with no candidate found skips the guard and names the variable. A machine without the
  checkout reports a visible skip instead of a failure unrelated to the code under test.

The variable is test-only. It is read by `providers/topsailai/src/repopath_test.go` and by no Server,
Endpoint or CLI process, which is why it carries the `AGENT_CLUSTER_TEST_` prefix rather than the
product prefix. It is listed with the other test-only variables in `Environment_Variables.md`.

## Manual harnesses

`tests/manual/` holds the suites that drive real processes through tmux: the live-tmux service
starter, the S4 mutation harness, the S5 real-start harness, the S6 lifecycle harness and the S7
streaming harness. They are not
part of any `make` target, because they start real Server, Endpoint, Provider and business-CLI
processes and need an operator watching the run.

The S5, S6 and S7 harnesses drive the real TopsailAI business CLI, so they need two variables and refuse
to start when either is unset:

| Variable | Meaning |
|---|---|
| `TOPSAILAI_REPO` | the TopsailAI source root, the directory containing `bin/topsailai` |
| `TOPSAILAI_PYTHON` | a `python3` interpreter (3.9 or newer) used to launch the loopback mock LLM wrapper and the harness helpers |

Neither has a default. A personal absolute path committed into a script is a site value, and a wrong
default would silently run the harness against a checkout nobody chose, so the scripts fail with the
variable name instead of guessing. The provider guards above use a different rule because they are
read-only checks that can skip visibly; a manual harness that starts processes must not.

Both variables are test-only and are listed with the other test-only variables in
`Environment_Variables.md`.

## Directory layout

```text
internal/            shared libraries: protocol, channel, storage, adapter, endpoint, server, tui
src/main/            the three role entry points
providers/topsailai/ independent Go module: the production Provider CLI
providers/mock/      independent Go module: the test-only Provider CLI
protocol/            language-neutral JSON Schema for the Provider CLI wire protocol
conf/                shipped configuration templates
skills/              shipped skill documents and their scripts, installed beside the CLI
scripts/             launcher, packaging and maintenance scripts
docker/              Server container image
tests/               bdd, integration, packaging, harness, live and manual suites
docs/                requirements, boundaries and implementation detail
issues/              defect and design-gap records; resolved ones under done/
features/            one-line records of capabilities added autonomously
```

`providers/topsailai` and `providers/mock` are workspaces in their own right, each with its own
`README.md`, `Makefile`, `go.mod` and `src/`. They do not import a cluster package and are not compiled
into the Endpoint. Build and test either one from its own directory, or through the `make` targets
above.

`skills/` holds the skill documents that describe the operator CLI surface, plus the scripts those
documents tell an operator to run. The endpoint package installs the tree at
`/opt/agent-cluster/skills/`, beside the `agent-cluster-cli` binary, so a node installed from the
package carries the documents and their executor. The packager copies only tracked files, so a
`__pycache__` directory left by a local run is never shipped; the Server package ships no skills,
because a Server-only node installs no operator CLI.

## Before committing

1. `make fmt-check` and `make vet`.
2. `make test-unit`, plus the kind that covers the change.
3. `make test-provider-topsailai` when the change touches a Provider.
4. Review the complete diff, and scan it for credentials and site-specific values.
