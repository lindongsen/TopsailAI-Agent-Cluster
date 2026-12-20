# Author: DawsonLin
# Purpose: Build, verify, package and operate the Agent Cluster locally.
#
# Production binaries are written to bin/ because scripts/start-local-cluster.sh
# loads them from there. The test-hooks variant stays in .tmp/artifacts/ so that
# building instrumented binaries never overwrites the ones a running cluster uses.
#
# Debian packages are built into DEB_DIR and are the deployment artifact: a node
# is provisioned with `dpkg -i` instead of copying a bundle directory. The package
# carries the same payload as a bundle (controller, role binary, configuration and
# TLS material), laid out according to Debian policy.
#
# DEB_DIR and DEB_BUILD_DIR are overridable so a release build can write the
# artifacts outside the source tree, for example into a mounted volume or a CI
# artifact directory. Both default to .tmp/, which is ignored by git. Override
# them on the command line or through the environment:
#
#   make deb DEB_DIR=/srv/artifacts/deb
#   DEB_DIR=/srv/artifacts/deb make deb
#
# The staging tree is kept separate from the output directory on purpose: a
# staging tree inside the output directory would be swept by `deb-clean` and
# would also be picked up by a `dpkg -i *.deb` glob if it ever held a package.

SHELL := /bin/bash

BIN_DIR := bin
TESTHOOKS_DIR := .tmp/artifacts
CONFORMANCE_DIR := .tmp/provider-conformance
TOPSAILAI_CONFORMANCE_DIR := .tmp/provider-topsailai-conformance
DEB_DIR ?= .tmp/deb
DEB_BUILD_DIR ?= .tmp/deb/build
LAUNCHER := scripts/start-local-cluster.sh
DEB_BUILDER := scripts/make-deb.sh
# Verifies the package and the image of one release describe it consistently. It
# is a script rather than a recipe block because the check it replaces lived
# inline in the `release` recipe, where no test could execute it: a test could
# only grep the recipe text, and a grep cannot notice that the two sides of a
# comparison are different kinds of version. That is how the defect survived
# review, so the check now has a seam a test can run.
RELEASE_VERIFIER := scripts/verify-release-artifacts.sh
# Decides whether a release may proceed and creates its tag exactly once. It is a
# script for the same reason RELEASE_VERIFIER is: the guard used to be an inline
# recipe condition, where no test could execute it, and the condition never read
# the revision its own message told the operator to pass. A script gives the
# decision a seam a test can run.
RELEASE_TAG_SCRIPT := scripts/release-tag.sh
# Archive root. Deliberately no default: a silent default turns "forgot to pass
# it" into "archived somewhere nobody knows", which is the same as not
# archiving. An empty value fails instead.
#
# The archive lives outside every checkout, because a build directory is scratch
# space and `git clean -xdf` deletes untracked files. The script refuses a path
# inside a worktree, so this cannot be pointed at one by accident.
ARCHIVE_DIR ?=
# The root a release archives into. /opt rather than /srv: / is the system disk
# (92G, 15G free) and filling it breaks apt, journald and /tmp, while /opt is
# the data disk (377G, 38G free) where a full disk only stops builds. The
# archive also sits on the same filesystem as the source, so one rsync migrates
# both and the archive cannot be left behind on an old machine.
RELEASE_ARCHIVE_ROOT ?= /opt/artifacts
# The archive directory name for this project. It is the common prefix of every
# package this repository builds -- agent-cluster-server, -endpoint, -node, -cli,
# agent-cluster-config-*, agent-cluster-provider-* -- so one directory holds the
# whole release set. The individual package names stay in the manifest.
PROJECT_NAME := agent-cluster
# Container image for the server. The release tag comes from the VERSION file, so
# the image and the Debian package state the same product version instead of each
# inventing one. A tree without a VERSION file falls back to the commit hash, which
# keeps a scratch build identifiable without pretending it is a release.
#
# Every build also carries a `sha-<commit>` tag, because a version alone cannot say
# which source produced the image: two builds of 0.1.0 from different commits are
# indistinguishable by version, and the commit tag is what separates them. `latest`
# is a moving alias for the newest release and is never a deployment reference.
#
# The build uses the host network because this host's containers have no outbound
# route: the default bridge resolves nothing and even a direct IP connection
# times out, so `go mod download` cannot reach a module proxy. The host network
# borrows the host's resolver and route, which is the only path that works here.
IMAGE_REPO := agent-cluster-server
RELEASE_VERSION := $(shell cat VERSION 2>/dev/null)
COMMIT_SHORT := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
# The image tag is the package version, not the bare VERSION file, so the image
# and the package carry one string. A release therefore tags `0.1.0-1` and a
# development build tags `0.1.0-0.dev<commit-time>.<sha>`.
#
# It is resolved through the same script the packages use, because a second
# derivation would let the image and the package disagree about which build they
# are, and the disagreement would be invisible until an operator compared the two
# artifacts. The origin check keeps it a simple variable, so the script runs once
# per make invocation instead of once per reference, and an override from the
# environment or the command line still wins.
ifeq ($(origin IMAGE_TAG),undefined)
IMAGE_TAG := $(shell bash $(DEB_BUILDER) --print-version 2>/dev/null || echo unknown)
endif
# The revision is the part after the first hyphen, which is what distinguishes a
# release from a development build. It is read from the resolved tag rather than
# probed again, so an overridden IMAGE_TAG cannot disagree with the branch.
#
# The builder now yields a development revision unless a release revision was
# requested explicitly, so this branch is a release only when someone asked for
# one. A clean tree no longer reaches it, because cleanliness is not approval.
IMAGE_REVISION := $(word 2,$(subst -, ,$(IMAGE_TAG)))
IMAGE_IS_RELEASE := $(if $(filter 1,$(IMAGE_REVISION)),1,)
# The base version, which is what a binary reports about itself. It is the tag
# with the revision removed, so the image tag and the binary's own `version`
# field come from one resolved string and cannot disagree. The revision is
# packaging metadata: injecting it would make the binary claim a version no
# release ever had.
IMAGE_VERSION := $(firstword $(subst -, ,$(IMAGE_TAG)))
IMAGE_DOCKERFILE := docker/Dockerfile
IMAGE_NETWORK := host
IMAGE_NAME := $(IMAGE_REPO):$(IMAGE_TAG)
# A release publishes its own tag, the commit tag and `latest`. A development
# build publishes only its own tag: moving `latest` would point a run command at
# uncommitted code, and taking the release tag would overwrite the bytes a
# published version already names. The commit is not lost, because the
# development tag carries the short commit itself.
#
# This sits below IMAGE_NAME because `:=` expands immediately, so a block placed
# above it would capture an empty name and tag nothing.
ifeq ($(IMAGE_IS_RELEASE),1)
IMAGE_TAGS := -t $(IMAGE_NAME) -t $(IMAGE_REPO):sha-$(COMMIT_SHORT) -t $(IMAGE_REPO):latest
else
IMAGE_TAGS := -t $(IMAGE_NAME)
endif

# Runtime wiring for `make image-run`. The container publishes both ports on the
# host so endpoints reach it through a bridge gateway address instead of the
# container IP, which changes on every recreate. TLS material and the SQLite
# database are mounted from /opt/agent-cluster, the same real directories the
# packaged node uses, and each mount point is the same path inside the container.
# A host path that differs from the container path makes an operator translate
# between two names for one file, so the image and a package would disagree about
# where state lives even while pointing at the same bytes.
IMAGE_CONTAINER := agent-cluster-server
IMAGE_NET := bind9-net
IMAGE_API_PORT := 53680
IMAGE_CHANNEL_PORT := 53943
IMAGE_CERTS_DIR := /opt/agent-cluster/certs
# Absolute path on purpose: the container state directory must be a real
# directory on a filesystem with free space. /opt/agent-cluster/data is now a real
# directory, so it is the single state location for both the packaged node and the
# container.
IMAGE_DATA_DIR := /opt/agent-cluster/data
IMAGE_TOKEN := $(shell sed -n 's/^AUTH_TOKEN=//p' /opt/agent-cluster/conf/server/node.conf 2>/dev/null | head -1)

SERVER_PKG := ./src/main/agent-cluster-server
ENDPOINT_PKG := ./src/main/agent-cluster-endpoint
CLI_PKG := ./src/main/agent-cluster-cli

# Test package groups, one per component. They are explicit lists rather than
# directory patterns because package ownership is not the same as directory
# nesting: internal/channel is shared by Server and Endpoint, so it belongs to
# common and must not be verified twice, while internal/adapter is Endpoint-only
# even though it sits beside shared packages. A new package therefore has to be
# assigned to a group deliberately instead of being picked up by accident.
#
# common: packages both roles depend on, plus the module root.
COMMON_TEST_PKGS := ./internal ./internal/protocol ./internal/providercli \
                    ./internal/providerconformance ./internal/config ./internal/logging ./internal/security \
                    ./internal/channel ./internal/version
# server: the Server service, its storage and its command entry point.
SERVER_TEST_PKGS := ./internal/server ./internal/storage/server \
                    ./src/main/agent-cluster-server
# endpoint: the Endpoint service, its adapters, its storage and its entry point.
ENDPOINT_TEST_PKGS := ./internal/adapter ./internal/adapter/genericcli \
                      ./internal/commandexec \
                      ./internal/endpoint ./internal/storage/endpoint \
                      ./src/main/agent-cluster-endpoint
# cli: the operator client, the TUI and the CLI entry point.
CLI_TEST_PKGS := ./internal/client ./internal/tui ./src/main/agent-cluster-cli

# Site values baked into a config package. The binary packages carry no site
# data, so a real deployment overrides these only when building the config
# package for one site:
#
#   make deb-config-endpoint DEB_SITE=ai-dev DEB_CONFIG=conf/site/node.conf \
#        DEB_CERT=... DEB_KEY=... DEB_CA=...
#
# A config package is never built from the example configuration. The builder
# refuses a config build with no --config, because a package built from
# conf/node.<role>.conf.example installs a loopback configuration over the site's
# real one; DEB_ALLOW_EXAMPLE_CONFIG=1 opts a local, non-deployed check into the
# template explicitly. DEB_SITE has no default because a config package name must
# name its site; the builder refuses a config build without it.
# The product version comes from the VERSION file and nowhere else, so this is
# not a site value. It exists only so a user-supplied value can be recognised and
# refused with a message that names the real source, rather than being silently
# ignored by a variable nothing reads.
DEB_VERSION :=
# Set only by `deb`, which derives the version once and pins it for every package
# in one run, so the packages cannot disagree about which version they are.
DEB_VERSION_PINNED :=
# The revision is deliberately empty: the builder then derives a development
# revision from the commit, so `make deb` produces a development build by default.
# A release revision is never inferred from a clean tree, because cleanliness says
# the work is committed, not that a human approved shipping it. `make release`
# is the only target that supplies a release revision, and it refuses unless the
# mechanical release conditions hold.
DEB_REVISION :=
# Set only by `release`, which is the one target allowed to supply a release
# revision. It is a marker rather than a value, so `make deb DEB_REVISION=1`
# cannot produce a release package beside a development image.
DEB_RELEASE_REQUESTED :=
DEB_ARCH :=
# Site configuration each config package is built from. A config package carries
# one site's addresses and TLS identity, so building it from the example template
# produces a package that installs a loopback configuration over the real one.
# That happened once: `make release` passed no configuration, the builder fell
# back to conf/node.<role>.conf.example, and installing the package replaced
# the node's node.conf with ENDPOINT_ID=local-endpoint and
# CHANNEL_ADDRESS=wss://127.0.0.1:53943. The cluster dropped to online(3)|
# offline(1) and was restored from a backup. The fallback is therefore no longer
# silent: the builder refuses a config package with no --config, and these
# variables are how a caller supplies one.
#
# Two role variables rather than one, because `deb` builds both config roles in a
# single run and one file cannot satisfy both: the builder compares the file's own
# ROLE against the role being packaged and refuses a mismatch, so a single
# DEB_CONFIG makes the second role fail. Measured: `make deb DEB_CONFIG=<endpoint
# file>` exits 2 at deb-config-server with "declares ROLE=endpoint but the package
# is built for server".
#
# DEB_CONFIG is kept as the single-role form, so `make deb-config-endpoint
# DEB_CONFIG=...` still works; it applies to whichever role is being built.
DEB_CONFIG :=
DEB_CONFIG_SERVER :=
DEB_CONFIG_ENDPOINT :=
# Opts a local build into the example template on purpose. It exists so the
# documented local packaging path still works, and it is deliberately a separate
# variable rather than an empty DEB_CONFIG: an unset variable must never mean
# "ship the loopback template", because that is the defect this replaces.
DEB_ALLOW_EXAMPLE_CONFIG :=
DEB_CERT :=
DEB_KEY :=
DEB_CA :=
DEB_ADAPTERS :=
# Provider type the optional Provider CLI package is built for. A Provider CLI is
# a standalone executable the Endpoint invokes, so its package is built on demand
# rather than as part of `deb`: an Endpoint deployment must not depend on any
# specific Provider, and a site that runs a different Provider must not receive
# this one by accident.
DEB_PROVIDER_TYPE ?= topsailai
# The ac_tool plugin package. It is part of this repository and ships inside this
# product, so its release is this release: it has no version of its own and its
# VERSION file is a symlink to the module VERSION. It is built by its own
# Makefile, which drives the host-level `dev-tools deb-build-cython-py3`
# packager, so this repository does not reimplement a Cython packaging path.
#
# It is a separate target rather than a step inside `deb` for the same reason the
# Provider is: `deb` is the set every Endpoint deployment needs, and a plugin is
# an optional capability. `deb-all` is the release set, so the plugin belongs
# there.
PLUGIN_DIR := $(abspath $(CURDIR)/../topsailai_plugins/ac_tool)
PLUGIN_PACKAGE := topsailai-plugin-ac-tool
# The plugin's own output directory, deliberately not DEB_DIR. Its `build-deb`
# begins by removing its output directory recursively, so pointing it at DEB_DIR
# would delete the five role packages this run had just built. The package is
# copied into DEB_DIR afterwards instead.
PLUGIN_OUTPUT_DIR ?= $(PLUGIN_DIR)/build/output
# The plugin's version scheme follows the same opt-in as `deb`: a release
# revision is a deliberate act, so a development build is the default and the
# release form is reachable only through DEB_REVISION plus the release marker.
PLUGIN_VERSION_SCHEME := $(if $(DEB_REVISION),semver-release,semver-dev)
PLUGIN_RELEASE_REQUESTED := $(if $(DEB_REVISION),1,)
PLUGIN_REVISION_ARG := $(if $(DEB_REVISION),REVISION=$(DEB_REVISION),)
# Site identifier that suffixes a config package name. Two sites build config
# packages with identical names and versions but different contents, so without
# this suffix dpkg cannot tell them apart and accepts the wrong one silently.
DEB_SITE :=

# Passes one optional builder argument only when the variable is non-empty, so an
# unset variable never becomes an empty positional value.
deb_arg = $(if $(strip $(2)),$(1) $(2))

# Argument groups shared by the package targets. Keeping them in variables makes
# each recipe a single line, so the echoed command never shows dangling
# continuations for arguments that were not supplied.
DEB_COMMON_ARGS = $(call deb_arg,--version,$(DEB_VERSION_PINNED)) \
                  $(call deb_arg,--revision,$(DEB_REVISION)) \
                  $(call deb_arg,--arch,$(DEB_ARCH))
# Selects the configuration for one config role. The role-specific variable wins
# and DEB_CONFIG is the fallback, so a single-role build keeps working while a
# whole-set build can supply one file per role.
#
# The argument is the uppercase role name, because the variable it selects is
# spelled DEB_CONFIG_SERVER and DEB_CONFIG_ENDPOINT. Passing the lowercase role
# would build the name DEB_CONFIG_server, which is a different and always-empty
# variable, so the lookup would silently fall through to DEB_CONFIG and the
# per-role file would never be read.
deb_config_for_role = $(if $(strip $(DEB_CONFIG_$(1))),$(DEB_CONFIG_$(1)),$(DEB_CONFIG))
# The site arguments are a function of the config role rather than a plain
# variable, because the two config packages in one `deb` run need different
# configuration files. A plain variable would hand the same file to both, and the
# builder refuses the second role for declaring the first role's ROLE.
DEB_SITE_ARGS = $(call deb_arg,--site,$(DEB_SITE)) \
                $(call deb_arg,--config,$(call deb_config_for_role,$(1))) \
                $(call deb_arg,--cert,$(DEB_CERT)) \
                $(call deb_arg,--key,$(DEB_KEY)) \
                $(call deb_arg,--ca,$(DEB_CA)) \
                $(if $(strip $(DEB_ALLOW_EXAMPLE_CONFIG)),--allow-example-config)

.DEFAULT_GOAL := build

.PHONY: help build build-testhooks vet fmt fmt-check \
        test test-all test-unit test-unit-common test-unit-server \
        test-unit-endpoint test-unit-cli test-provider-schema test-conformance \
        test-provider-topsailai test-provider-topsailai-conformance \
        test-bdd test-integration test-packaging test-harness test-live-smoke \
        test-live-smoke-bearer test-live-smoke-hmac test-live-smoke-hmac-no-grant \
        test-live-smoke-modes \
        test-cli-standalone-contract test-cli-standalone-cluster \
        test-clean \
        bdd integration \
        deb deb-all deb-version-guard deb-config-guard-server deb-config-guard-endpoint deb-node deb-server deb-endpoint deb-config-server deb-config-endpoint deb-provider deb-plugin \
        deb-inspect deb-clean archive deb-archive clean release-check release \
        image image-build image-run image-stop image-inspect image-clean \
        server-start server-stop server-restart server-status \
        endpoint-start endpoint-stop endpoint-restart endpoint-status \
        cluster-start cluster-stop cluster-restart cluster-status

help:
	@echo "Usage: make <target>"
	@echo ""
	@echo "Build"
	@echo "  build             build server, endpoint and cli into $(BIN_DIR)/"
	@echo "  build-testhooks   build test-hook binaries into $(TESTHOOKS_DIR)/"
	@echo ""
	@echo "Verify"
	@echo "  vet               run go vet over all packages"
	@echo "  fmt               format every tracked Go file in place"
	@echo "  fmt-check         fail when any tracked Go file is not gofmt-clean"
	@echo ""
	@echo "  Test by kind"
	@echo "  test              run every untagged test (unit, harness, packaging, bdd)"
	@echo "  test-all          run every test kind, including the tagged integration suite"
	@echo "  test-unit         run the unit tests of every component"
	@echo "  test-provider-schema run the Provider CLI DTO and JSON Schema contract tests"
	@echo "  test-conformance   build and verify the independent Mock Provider executable"
	@echo "  test-provider-topsailai test the independent TopsailAI Provider module"
	@echo "  test-provider-topsailai-conformance drive the real TopsailAI Provider executable through the conformance suite"
	@echo "  test-bdd          run the BDD feature suite"
	@echo "  test-integration  run the integration suite with test hooks"
	@echo "  test-packaging    run the Debian packaging tests"
	@echo "  test-harness      run the test-harness self-tests"
	@echo "  test-clean        remove the test build cache and leftover scenario roots"
	@echo "  test-live-smoke   run the bounded live smoke: real Server, Endpoint and"
	@echo "                    Provider CLI, one asserted CLI answer, exact-PID stop"
	@echo "  test-cli-standalone-contract run the offline standalone CLI contract and harness self-tests"
	@echo "  test-cli-standalone-cluster  run the real isolated-cluster read-only standalone CLI tests"
	@echo ""
	@echo "  Test by component (unit tests)"
	@echo "  test-unit-common  run the shared packages: protocol, provider CLI, config,"
	@echo "                    logging, security, channel and the module root"
	@echo "  test-unit-server  run the Server service, storage and entry point"
	@echo "  test-unit-endpoint run the Endpoint service, adapters, storage and entry point"
	@echo "  test-unit-cli     run the operator client, TUI and CLI entry point"
	@echo ""
	@echo "  bdd, integration  aliases kept for the older target names"
	@echo ""
	@echo "Package (Debian)"
	@echo "  deb               build every package into $(DEB_DIR)/"
	@echo "  deb-all           build the whole release set: every package, the"
	@echo "                    optional Provider and the ac_tool plugin"
	@echo "  deb-node          build the controller package only"
	@echo "  deb-server        build the server binary package only"
	@echo "  deb-endpoint      build the endpoint binary package only"
	@echo "  deb-config-server build the server site configuration package only"
	@echo "  deb-config-endpoint build the endpoint site configuration package only"
	@echo "  deb-provider      build the optional Provider CLI package only"
	@echo "                    (DEB_PROVIDER_TYPE, default $(DEB_PROVIDER_TYPE))"
	@echo "  deb-plugin        build the ac_tool plugin package only"
	@echo "                    (PLUGIN_DIR, default $(PLUGIN_DIR))"
	@echo "  deb-inspect       list the packages and their control fields"
	@echo "  deb-clean         remove the package output and staging trees"
	@echo "  archive           copy the built packages to ARCHIVE_DIR (no default)"
	@echo "  deb-archive       build every package and archive it in one step"
	@echo "  release-check     verify the mechanical release conditions and refuse"
	@echo "                    when any fails; the tag must not exist yet"
	@echo "  release           build, verify, tag and push one authorised release"
	@echo "                    (REVISION, default $(REVISION)); running it is the"
	@echo "                    human approval, so it does the whole chain"
	@echo ""
	@echo "  Site values: DEB_ARCH DEB_CONFIG DEB_CERT"
	@echo "               DEB_KEY DEB_CA DEB_ADAPTERS"
	@echo "  Config package: DEB_SITE is required and suffixes the package name,"
	@echo "                  so two sites produce distinguishable artifacts"
	@echo "                  DEB_CONFIG_SERVER / DEB_CONFIG_ENDPOINT supply one"
	@echo "                  site file per role; DEB_CONFIG is the single-role"
	@echo "                  form. A config package is never built from the"
	@echo "                  example template: pass DEB_ALLOW_EXAMPLE_CONFIG=1"
	@echo "                  only for a local check that is not deployed"
	@echo "  Output paths: DEB_DIR (default $(DEB_DIR))"
	@echo "                DEB_BUILD_DIR (default $(DEB_BUILD_DIR))"
	@echo "                override either to write outside the source tree,"
	@echo "                e.g. make deb DEB_DIR=/srv/artifacts/deb"
	@echo ""
	@echo "Container image (server)"
	@echo "  image             build the server image as $(IMAGE_NAME)"
	@echo "  image-build       build the image only"
	@echo "  image-run         run the image on $(IMAGE_NET) with published ports"
	@echo "  image-stop        stop and remove the running container"
	@echo "  image-inspect     report the image id, size and health"
	@echo "  image-clean       remove the image built from this commit"
	@echo ""
	@echo "  Overrides: IMAGE_TAG IMAGE_NET IMAGE_API_PORT IMAGE_CHANNEL_PORT"
	@echo "             IMAGE_CERTS_DIR IMAGE_DATA_DIR IMAGE_TOKEN"
	@echo ""
	@echo "Cluster lifecycle (both roles)"
	@echo "  cluster-start     start server then endpoint"
	@echo "  cluster-stop      stop endpoint then server"
	@echo "  cluster-restart   restart both roles"
	@echo "  cluster-status    report both roles"
	@echo ""
	@echo "Server lifecycle"
	@echo "  server-start      start the server only"
	@echo "  server-stop       stop the server only"
	@echo "  server-restart    restart the server only"
	@echo "  server-status     report the server only"
	@echo ""
	@echo "Endpoint lifecycle"
	@echo "  endpoint-start    start the endpoint only"
	@echo "  endpoint-stop     stop the endpoint only"
	@echo "  endpoint-restart  restart the endpoint only"
	@echo "  endpoint-status   report the endpoint only"
# The version identity is injected rather than compiled in, so a binary can state
# which release it came from. VERSION is overridable because a release build pins
# one value for every artifact; the defaults describe a local build honestly
# instead of claiming a release that was never made.
#
# The commit is resolved once per make invocation rather than per binary, so the
# three binaries of one build cannot disagree about their source revision.
#
# TREE_STATE is decided here, at build time, and never by the running process: a
# binary cannot observe the tree state of the machine it happens to run on, and a
# runtime probe would answer a different question than the one the field exists for.
# It is a separate field rather than a suffix on the commit, because a dirty tree
# means the binary contains code that is not in HEAD and reporting the bare hash
# would point an investigation at source that does not match the running bytes.
#
# The probe asks git whether it is inside a work tree rather than testing for a
# `.git` directory, because this project is a subdirectory of the repository and
# `.git` lives at the repository root. A `.git` test here is always false, which
# silently labels a dirty build clean.
VERSION ?= $(if $(RELEASE_VERSION),$(RELEASE_VERSION),0.0.0-unpackaged)
COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
TREE_STATE ?= $(shell if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then \
	if git diff --quiet HEAD 2>/dev/null; then echo clean; else echo dirty; fi; \
	else echo unknown; fi)
VERSION_LDFLAGS := -X topsailai_agent_cluster/internal/version.Version=$(VERSION) \
	-X topsailai_agent_cluster/internal/version.Commit=$(COMMIT) \
	-X topsailai_agent_cluster/internal/version.TreeState=$(TREE_STATE) \
	-X topsailai_agent_cluster/internal/version.BuildDate=$(BUILD_TIME)

build:
	@mkdir -p $(BIN_DIR)
	go build -ldflags "$(VERSION_LDFLAGS)" -o $(BIN_DIR)/agent-cluster-server $(SERVER_PKG)
	go build -ldflags "$(VERSION_LDFLAGS)" -o $(BIN_DIR)/agent-cluster-endpoint $(ENDPOINT_PKG)
	go build -ldflags "$(VERSION_LDFLAGS)" -o $(BIN_DIR)/agent-cluster-cli $(CLI_PKG)

build-testhooks:
	@mkdir -p $(TESTHOOKS_DIR)
	go build -tags=testhooks -o $(TESTHOOKS_DIR)/agent-cluster-server $(SERVER_PKG)
	go build -tags=testhooks -o $(TESTHOOKS_DIR)/agent-cluster-endpoint $(ENDPOINT_PKG)
	go build -tags=testhooks -o $(TESTHOOKS_DIR)/agent-cluster-cli $(CLI_PKG)

# Removes every build artifact this repository produces, and nothing else.
#
# This is the aggregate the repository root needs: the root Makefile forwards
# every target verbatim and holds no build logic, so `make clean` at the root
# reaches this target without the root having to know which sub-cleans exist.
# `make -C src/topsailai_agent_cluster clean` reaches the same target, which a
# root-only rule could not provide.
#
# The three binaries are removed by name rather than by `rm -rf $(BIN_DIR)`.
# $(BIN_DIR) also holds .env.local, the CLI's own configuration file: the CLI
# reads it from the directory of its executable, so it is a local setting, not a
# build artifact, and deleting it would silently break every later CLI call.
#
# image-clean is deliberately not part of this aggregate. It removes
# $(IMAGE_NAME), which defaults to a development tag, so after a release it
# would report "no image named ..." and leave the release image in place. A
# clean that silently misses the artifact it was asked to remove is worse than
# one that does not claim to cover it; run `make image-clean IMAGE_TAG=<tag>`
# explicitly when an image must go.
#
# Every step tolerates a missing artifact, so a second run exits 0. The two
# sub-cleans are invoked as bare $(MAKE) lines: make executes a recipe line
# containing $(MAKE) even under -n, so a chained command on the same line would
# run during a dry run.
clean:
	@rm -f $(BIN_DIR)/agent-cluster-server $(BIN_DIR)/agent-cluster-endpoint $(BIN_DIR)/agent-cluster-cli
	@rm -rf $(TESTHOOKS_DIR)
	@$(MAKE) --no-print-directory test-clean
	@$(MAKE) --no-print-directory deb-clean
	@echo "removed $(BIN_DIR) binaries, $(TESTHOOKS_DIR), test and deb artifacts"

vet:
	go vet ./...

# Unit tests are grouped by component so a failure names the component that owns
# it, and so one component can be verified without paying for the others. The
# groups are the explicit package lists above, not a directory pattern:
# internal/channel is shared by Server and Endpoint, so it is verified once with
# common instead of twice, and a new package has to be assigned deliberately.
test-unit: test-unit-common test-unit-server test-unit-endpoint test-unit-cli

test-unit-common:
	@mkdir -p "$(TEST_TMP_DIR)"
	TMPDIR="$(TEST_TMP_DIR)" go test -count=1 $(COMMON_TEST_PKGS)

test-unit-server:
	@mkdir -p "$(TEST_TMP_DIR)"
	TMPDIR="$(TEST_TMP_DIR)" go test -count=1 $(SERVER_TEST_PKGS)

test-unit-endpoint:
	@mkdir -p "$(TEST_TMP_DIR)"
	TMPDIR="$(TEST_TMP_DIR)" go test -count=1 $(ENDPOINT_TEST_PKGS)

test-unit-cli:
	@mkdir -p "$(TEST_TMP_DIR)"
	TMPDIR="$(TEST_TMP_DIR)" go test -count=1 $(CLI_TEST_PKGS)

# Provider CLI contract tests validate the strict Go DTO boundary and the
# language-neutral JSON Schema inventory together. This target stays separate so
# Provider implementations can run the seam contract without the whole project.
test-provider-schema:
	go test -count=1 ./internal/providercli

# Executable conformance builds the independent Mock Provider module and drives
# it only through the Provider CLI process boundary. All generated binaries, Go
# cache data and compiler temporary files stay under .tmp/.
test-conformance:
	mkdir -p $(CONFORMANCE_DIR)/bin $(CONFORMANCE_DIR)/go-cache $(CONFORMANCE_DIR)/go-tmp
	cd providers/mock && GOCACHE=$(abspath $(CONFORMANCE_DIR)/go-cache) GOTMPDIR=$(abspath $(CONFORMANCE_DIR)/go-tmp) go build -o $(abspath $(CONFORMANCE_DIR)/bin/agent-cluster-provider-mock) ./src
	AGENT_CLUSTER_MOCK_EXECUTABLE=$(abspath $(CONFORMANCE_DIR)/bin/agent-cluster-provider-mock) \
	AGENT_CLUSTER_PROVIDER_SESSION_ID=session:stable \
	GOCACHE=$(abspath $(CONFORMANCE_DIR)/go-cache) GOTMPDIR=$(abspath $(CONFORMANCE_DIR)/go-tmp) go test -count=1 ./internal/providerconformance

# The independent TopsailAI Provider module is tested outside the root Go module.
# Its compiler cache and temporary files remain under .tmp/.
test-provider-topsailai:
	mkdir -p .tmp/provider-topsailai/go-cache .tmp/provider-topsailai/go-tmp
	cd providers/topsailai && TMPDIR=$(abspath .tmp/provider-topsailai) GOCACHE=$(abspath .tmp/provider-topsailai/go-cache) GOTMPDIR=$(abspath .tmp/provider-topsailai/go-tmp) go test -count=1 ./...

# The TopsailAI Provider is a separate executable, so the provider-neutral
# conformance suite is driven against its real binary instead of the Mock. The
# business CLI behind it is a conformance fixture owned by the Provider
# workspace, because the suite must not require a real TopsailAI installation.
# The fixture lives in that workspace so the Provider's own dependency stand-in
# is versioned, built and tested together with the Provider it stands in for.
# Every generated binary, cache entry and compiler temporary file stays under
# .tmp/.
test-provider-topsailai-conformance:
	mkdir -p $(TOPSAILAI_CONFORMANCE_DIR)/bin $(TOPSAILAI_CONFORMANCE_DIR)/go-cache $(TOPSAILAI_CONFORMANCE_DIR)/go-tmp
	cd providers/topsailai && GOCACHE=$(abspath $(TOPSAILAI_CONFORMANCE_DIR)/go-cache) GOTMPDIR=$(abspath $(TOPSAILAI_CONFORMANCE_DIR)/go-tmp) go build -o $(abspath $(TOPSAILAI_CONFORMANCE_DIR)/bin/topsailai-provider-conformance-fixture) ./tests/fixtures/topsailai_provider_conformance
	cd providers/topsailai && GOCACHE=$(abspath $(TOPSAILAI_CONFORMANCE_DIR)/go-cache) GOTMPDIR=$(abspath $(TOPSAILAI_CONFORMANCE_DIR)/go-tmp) go build -o $(abspath $(TOPSAILAI_CONFORMANCE_DIR)/bin/agent-cluster-provider-topsailai) ./src
	AGENT_CLUSTER_PROVIDER_EXECUTABLE=$(abspath $(TOPSAILAI_CONFORMANCE_DIR)/bin/agent-cluster-provider-topsailai) \
	AGENT_CLUSTER_PROVIDER_ADAPTER_ID=topsailai \
	AGENT_CLUSTER_PROVIDER_SESSION_ID=fixture-session \
	AGENT_CLUSTER_PROVIDER_ENVIRONMENT=AGENT_CLUSTER_TOPSAILAI_EXECUTABLE \
	AGENT_CLUSTER_PROVIDER_TIMEOUT_MS=5000 \
	AGENT_CLUSTER_TOPSAILAI_EXECUTABLE=$(abspath $(TOPSAILAI_CONFORMANCE_DIR)/bin/topsailai-provider-conformance-fixture) \
	GOCACHE=$(abspath $(TOPSAILAI_CONFORMANCE_DIR)/go-cache) GOTMPDIR=$(abspath $(TOPSAILAI_CONFORMANCE_DIR)/go-tmp) go test -count=1 ./internal/providerconformance

# The BDD suite is cross-component on purpose: a scenario drives the real Server,
# Endpoint and CLI together, so splitting it by component would either duplicate
# scenarios or assert a component in isolation, which the unit groups already do.
# The feature files are registered in tests/bdd/suite_test.go.
# The suite drives real Server, Endpoint and CLI processes, and several scenarios
# wait for a bounded liveness or settlement window to expire before they can
# assert anything. That makes the whole run exceed Go's 10-minute default, which
# would kill the suite mid-scenario and report a timeout panic instead of a test
# result.
#
# The suite therefore runs as bounded groups, one `go test` process per group.
# Go's -timeout is a budget for the whole test binary, so a group only gets its
# own budget and its own report when it runs in its own process; a t.Run subtest
# would share the parent's deadline and reproduce the original defect, where one
# long group decides whether every other group reports at all.
#
# The groups are defined in tests/bdd/suite_groups_test.go and split by measured
# duration, not by topic alone. Measured on 2026-11-18, the whole registry cost
# 352.9s and two features dominated it: endpoint_server_rehome_receipts at 130.2s
# and endpoint_server_rehome_fallback at 96.6s. Each of those is its own group so
# neither can consume another feature's budget.
#
# BDD_GROUPS is overridable so a caller can run one group while debugging:
#   make test-bdd BDD_GROUPS=policy
BDD_GROUPS ?= rehome-receipts rehome-fallback rehome policy lifecycle surface

# BDD_GROUP_TIMEOUT is the per-group ceiling. It is a ceiling for a hung
# scenario, not an expected duration: the longest measured group is 130.2s, so a
# group that reaches this budget has a real problem to investigate.
BDD_GROUP_TIMEOUT ?= 20m

# BDD_BUILD_DIR keeps the shared test binaries across groups. Without it each
# group would rebuild the Server, the Endpoint and the provider fixture, which
# would add the same cost to every group instead of paying it once.
#
# It defaults to the same path the harness uses on its own, so a direct
# `go test ./tests/bdd` and `make test-bdd` share one build location instead of
# creating two. One concept, one directory.
BDD_BUILD_DIR ?= $(abspath .tmp/test-build)

# TEST_TMP_DIR bounds the scenario roots that t.TempDir() creates.
#
# Go removes a t.TempDir() tree when the test function returns, so a killed,
# timed-out or interrupted run leaves the whole tree behind. Under the system
# temporary directory that residue is invisible to `du` on the project tree and
# accumulates until someone notices the filesystem is full. Pointing TMPDIR at a
# project-local directory keeps the residue where it can be seen and removed by
# `make test-clean`.
TEST_TMP_DIR ?= $(abspath .tmp/test-tmp)

test-bdd:
	@mkdir -p "$(BDD_BUILD_DIR)" "$(TEST_TMP_DIR)"; \
	failed=""; \
	for group in $(BDD_GROUPS); do \
		echo "=== BDD group: $$group ==="; \
		if TMPDIR="$(TEST_TMP_DIR)" \
			AGENT_CLUSTER_TEST_BUILD_DIR="$(BDD_BUILD_DIR)" \
			AGENT_CLUSTER_BDD_GROUP="$$group" \
			go test ./tests/bdd -count=1 -v -timeout $(BDD_GROUP_TIMEOUT); then \
			echo "=== BDD group $$group: PASS ==="; \
		else \
			echo "=== BDD group $$group: FAIL ==="; \
			failed="$$failed $$group"; \
		fi; \
	done; \
	if [ -n "$$failed" ]; then \
		echo "=== BDD groups failed:$$failed ==="; \
		exit 1; \
	fi; \
	echo "=== all BDD groups passed ==="

# The integration suite is cross-component for the same reason, and it needs the
# testhooks build tag because it exercises fault injection inside the binaries.
test-integration:
	@mkdir -p "$(TEST_TMP_DIR)"
	TMPDIR="$(TEST_TMP_DIR)" go test -tags='integration testhooks' ./tests/integration -count=1

# The packaging tests live in an untagged package so the default suite below
# discovers them. This target runs them alone while iterating on the packager.
test-packaging:
	@mkdir -p "$(TEST_TMP_DIR)"
	TMPDIR="$(TEST_TMP_DIR)" go test -count=1 ./tests/packaging

# The bounded live smoke starts the real binaries and asserts one real CLI
# answer. It is bounded by an explicit startup deadline, run deadline and stop
# deadline, and it stops every child by its exact PID, so a hung provider can
# never leave an orphan behind. Artifacts live under .tmp/unit8/live-smoke.
test-live-smoke:
	bash tests/manual/live-tmux/bounded_smoke.sh $(abspath .tmp/unit8/live-smoke)

# The Endpoint credential is proven in both modes, because the two modes are two
# different contracts and one passing says nothing about the other. Bearer is the
# compatibility form and HMAC is the default, so a regression in either would be
# invisible to a suite that only ran the other.
#
# Each mode gets its own run directory so a failure names the mode that produced
# it and the artifacts of one run cannot be read as evidence for another.
#
# The HMAC pair is a literal test credential, not a secret: it exists only inside
# this throwaway run directory and is written into the policy file the same run
# generates. It is deliberately not a realistic value, so it cannot be mistaken for
# a deployed credential.
LIVE_SMOKE_HMAC_CREDENTIAL := ops.live-smoke-secret

test-live-smoke-bearer:
	ENDPOINT_AUTH_MODE=bearer \
	ENDPOINT_CREDENTIAL=$(LIVE_SMOKE_HMAC_CREDENTIAL) \
	bash tests/manual/live-tmux/bounded_smoke.sh $(abspath .tmp/unit8/live-smoke-bearer)

test-live-smoke-hmac:
	ENDPOINT_AUTH_MODE=hmac \
	ENDPOINT_CREDENTIAL=$(LIVE_SMOKE_HMAC_CREDENTIAL) \
	bash tests/manual/live-tmux/bounded_smoke.sh $(abspath .tmp/unit8/live-smoke-hmac)

test-live-smoke-hmac-no-grant:
	ENDPOINT_AUTH_MODE=hmac \
	ENDPOINT_NO_GRANT=1 \
	ENDPOINT_CREDENTIAL=$(LIVE_SMOKE_HMAC_CREDENTIAL) \
	bash tests/manual/live-tmux/bounded_smoke.sh $(abspath .tmp/unit8/live-smoke-hmac-no-grant)

# The aggregate target runs every mode in sequence. It is separate from
# test-live-smoke so the original single-mode smoke keeps its exact behaviour and
# its exact run directory.
test-live-smoke-modes: test-live-smoke-bearer test-live-smoke-hmac test-live-smoke-hmac-no-grant

# tests/harness is test support rather than a component: its tests start real
# Server, Endpoint and fixture processes, so it is verified on its own instead of
# being folded into a component group.
test-harness:
	@mkdir -p "$(TEST_TMP_DIR)"
	TMPDIR="$(TEST_TMP_DIR)" go test -count=1 ./tests/harness

# The standalone CLI evolution suite is tagged `clievolution` so it stays out of
# the default `go test ./...` run. The two targets below partition the existing
# 23 tests: the offline contract target runs the harness self-tests and the
# standalone grammar/help/stdin/JSON/exit-status tests, and the cluster target
# runs the real isolated-cluster read-only tests. The mock-LLM and evolution
# targets proposed by the plan are deferred: no automated test or corpus exists
# for them, and an empty target would advertise a check nobody runs.
test-cli-standalone-contract:
	@mkdir -p "$(TEST_TMP_DIR)"
	TMPDIR="$(TEST_TMP_DIR)" go test -tags clievolution -count=1 -timeout 500s \
		-run '^(TestStandalone|TestEnvironment|TestRunRoot|TestPreflight|TestHungChild|TestNoOpStartStop|TestRepeatRun|TestSweepRuns|TestBoundLogs)' \
		./tests/cli_evolution

test-cli-standalone-cluster:
	@mkdir -p "$(TEST_TMP_DIR)"
	TMPDIR="$(TEST_TMP_DIR)" go test -tags clievolution -count=1 -timeout 500s \
		-run '^TestReadOnly' ./tests/cli_evolution

# The default suite is every untagged test, which is what `go test ./...` already
# covers: the unit groups, the harness package, the packaging tests and the BDD
# suite. The tagged integration suite is not included, so `test-all` is the target
# that verifies everything.
test:
	@mkdir -p "$(TEST_TMP_DIR)"
	TMPDIR="$(TEST_TMP_DIR)" go test -count=1 ./...

# Removes the test build cache and any scenario roots a killed run left behind.
#
# Both paths are guarded against an empty value, because `rm -rf $(TEST_TMP_DIR)`
# with an empty variable becomes `rm -rf /`. Only the two test directories are
# removed, so a concurrent build or a running cluster is unaffected.
test-clean:
	@[ -n "$(TEST_TMP_DIR)" ] || { echo "TEST_TMP_DIR is empty; refusing to clean" >&2; exit 1; }
	@[ -n "$(BDD_BUILD_DIR)" ] || { echo "BDD_BUILD_DIR is empty; refusing to clean" >&2; exit 1; }
	rm -rf $(TEST_TMP_DIR)
	rm -rf $(BDD_BUILD_DIR)
	@echo "removed $(TEST_TMP_DIR) and $(BDD_BUILD_DIR)"

# Full verification: every test kind, including the tagged integration suite.
# fmt-check runs first because it is the cheapest check and a formatting
# violation is a defect in the change, not a test failure to investigate.
test-all: fmt-check test-unit test-provider-schema test-conformance test-bdd test-integration test-packaging test-harness

# Kept as aliases because earlier plans and habits refer to these names.
bdd: test-bdd

integration: test-integration

# Formatting covers every tracked Go file, not a hand-maintained path list. The
# previous list named src, internal and the two provider src directories, so it
# could never reach tests/ (75 files) or the provider conformance fixture, and a
# non-compliant file there stayed non-compliant forever because no command could
# fix it. git ls-files excludes .tmp by identity rather than by path, which
# matters because the build writes generated cgo files under .tmp that must never
# be reformatted.
fmt:
	@git ls-files -z '*.go' | xargs -0 -r gofmt -w

# fmt-check fails when any tracked Go file is not gofmt-clean. Without it the
# defect is invisible: gofmt -w silently fixes what it is pointed at, so a file
# outside the path list looks compliant because nothing ever looked at it.
fmt-check:
	@out=$$(git ls-files -z '*.go' | xargs -0 -r gofmt -l); \
	if [ -n "$$out" ]; then \
		echo "not gofmt-clean:"; echo "$$out"; exit 1; \
	fi; \
	echo "gofmt: all tracked Go files are clean"

# Refuses a user-supplied product version before any package is built. The
# version comes from the VERSION file, so a value passed on the command line has
# no legitimate use: it would either be ignored by a variable nothing reads, or
# it would produce a package whose version disagrees with the committed file.
# Refusing names the real source instead of failing silently.
#
# Every package target depends on this, because each one is a public entry point
# and a guard on `deb` alone would leave the six single-package targets open.
deb-version-guard:
	@[ -z "$(DEB_VERSION)" ] || { echo "DEB_VERSION is not a site value; the product version comes from the VERSION file, so change that file and commit it" >&2; exit 1; }

# Refuses a config build with no site configuration before any binary is built.
#
# The builder refuses the same case, but it is reached only after the large
# binaries have been compiled, so a release would spend minutes building and then
# fail at the last step. This guard makes the mistake visible while it is still
# cheap to correct, and it names the variable to set.
#
# One guard per role, because the two config packages need different files: a
# single check would pass as soon as either file was supplied and leave the other
# role to fail later.
deb-config-guard-server:
	@[ -n "$(strip $(call deb_config_for_role,SERVER))" ] || [ -n "$(strip $(DEB_ALLOW_EXAMPLE_CONFIG))" ] || { echo "no server site configuration; a config package carries one site's addresses and TLS identity, so pass DEB_CONFIG_SERVER=<site server node.conf> (or DEB_CONFIG for a single-role build), or DEB_ALLOW_EXAMPLE_CONFIG=1 for a local packaging check that is not deployed" >&2; exit 1; }

deb-config-guard-endpoint:
	@[ -n "$(strip $(call deb_config_for_role,ENDPOINT))" ] || [ -n "$(strip $(DEB_ALLOW_EXAMPLE_CONFIG))" ] || { echo "no endpoint site configuration; a config package carries one site's addresses and TLS identity, so pass DEB_CONFIG_ENDPOINT=<site endpoint node.conf> (or DEB_CONFIG for a single-role build), or DEB_ALLOW_EXAMPLE_CONFIG=1 for a local packaging check that is not deployed" >&2; exit 1; }

# Builds one package. The builder derives the version from the VERSION file and
# the commit, so a package always identifies the commit it was built from.
deb-node: deb-version-guard
	@mkdir -p $(DEB_DIR)
	@bash $(DEB_BUILDER) --role node --dest $(DEB_DIR) --build-dir $(DEB_BUILD_DIR) $(DEB_COMMON_ARGS)

deb-server: deb-version-guard
	@mkdir -p $(DEB_DIR)
	@bash $(DEB_BUILDER) --role server --dest $(DEB_DIR) --build-dir $(DEB_BUILD_DIR) $(DEB_COMMON_ARGS)

deb-endpoint: deb-version-guard
	@mkdir -p $(DEB_DIR)
	@bash $(DEB_BUILDER) --role endpoint --dest $(DEB_DIR) --build-dir $(DEB_BUILD_DIR) $(DEB_COMMON_ARGS)

# Builds the site configuration package for one role. It carries node.conf and the
# TLS identity, so it is built per site and is not interchangeable between
# machines. The binary packages stay generic, which is what keeps a private key out
# of an artifact that is copied to every node.
#
# The role is passed into DEB_SITE_ARGS so each target reads its own configuration
# variable. A shared plain variable would hand one file to both roles, and the
# builder refuses the second role for declaring the first role's ROLE.
deb-config-server: deb-version-guard deb-config-guard-server
	@mkdir -p $(DEB_DIR)
	@bash $(DEB_BUILDER) --role config --config-role server --dest $(DEB_DIR) --build-dir $(DEB_BUILD_DIR) $(DEB_COMMON_ARGS) $(call DEB_SITE_ARGS,SERVER)

deb-config-endpoint: deb-version-guard deb-config-guard-endpoint
	@mkdir -p $(DEB_DIR)
	@bash $(DEB_BUILDER) --role config --config-role endpoint --dest $(DEB_DIR) --build-dir $(DEB_BUILD_DIR) $(DEB_COMMON_ARGS) $(call DEB_SITE_ARGS,ENDPOINT) \
		$(call deb_arg,--adapters,$(DEB_ADAPTERS))

# Builds the optional Provider CLI package. It is deliberately not part of `deb`:
# an Endpoint deployment must not depend on any specific Provider, and a site that
# runs a different Provider must not receive this one by accident. The payload
# installs to one fixed path per Provider type, so a site configuration never has
# to name a version and installing a new package replaces the executable an
# Adapter runs. A rollback is a reinstall of the previous package.
deb-provider: deb-version-guard
	@mkdir -p $(DEB_DIR)
	@bash $(DEB_BUILDER) --role provider --provider-type $(DEB_PROVIDER_TYPE) --dest $(DEB_DIR) --build-dir $(DEB_BUILD_DIR) $(DEB_COMMON_ARGS)

# Builds the ac_tool plugin package. It is deliberately not part of `deb`, for
# the same reason the Provider is not: `deb` is the set every Endpoint
# deployment needs, and a plugin is an optional capability that a site enables
# explicitly. `deb-all` is the release set, so the plugin belongs there.
#
# The package is built by the plugin's own Makefile, which drives the host-level
# `dev-tools deb-build-cython-py3` packager. This repository does not
# reimplement that packaging path: a second implementation would be a second
# answer to how a Cython plugin is packaged, and the two would disagree the
# first time only one of them was edited.
#
# The plugin builds into its own output directory and the package is copied into
# DEB_DIR afterwards, because its `build-deb` removes its output directory
# recursively before building. Pointing it at DEB_DIR would delete the role
# packages this run had just produced, and the failure would look like a missing
# package rather than a deleted one.
#
# The version scheme is passed explicitly so the plugin package carries the same
# version as the role packages. A development build gets the development form,
# and a release gets `<VERSION>-<REVISION>`. Without this the plugin would always
# build a development version, and the archive refuses a directory holding two
# versions while a release whose plugin names a development build cannot be
# installed as a set.
#
# The copied package is verified against the version the role packages carry, so
# a plugin that silently built a different version stops the release here rather
# than at the archive or, worse, after the tag exists.
deb-plugin: deb-version-guard
	@[ -n "$(DEB_DIR)" ] || { echo "DEB_DIR is empty; refusing to build" >&2; exit 1; }
	@[ -n "$(PLUGIN_DIR)" ] || { echo "PLUGIN_DIR is empty; refusing to build" >&2; exit 1; }
	@[ -d "$(PLUGIN_DIR)" ] || { echo "ERROR: the ac_tool plugin directory [$(PLUGIN_DIR)] does not exist; the release set cannot include a package that is not in this repository" >&2; exit 1; }
	@mkdir -p $(DEB_DIR)
	@$(MAKE) --no-print-directory -C $(PLUGIN_DIR) build-deb \
		OUTPUT_DIR=$(PLUGIN_OUTPUT_DIR) \
		VERSION_SCHEME=$(PLUGIN_VERSION_SCHEME) \
		RELEASE_REQUESTED=$(PLUGIN_RELEASE_REQUESTED) \
		$(PLUGIN_REVISION_ARG)
	@# A plugin package left by an earlier build is removed before the copy, so
	@# exactly one plugin package is present afterwards whatever the entry point.
	@# `deb-clean` also removes it, but `make deb-all` can be run without a clean,
	@# and a stale package carrying an older version would then abort the archive
	@# on its mixed-version check.
	@rm -f $(DEB_DIR)/$(PLUGIN_PACKAGE)-*.deb
	@# Exactly one package must be produced. A glob that matches two files is the
	@# state where `dpkg -i *.deb` installs whichever the shell expands last, so an
	@# ambiguous match is refused rather than resolved by picking the first.
	@shopt -s nullglob; \
	built=($(PLUGIN_OUTPUT_DIR)/$(PLUGIN_PACKAGE)-*.deb); \
	if [ "$${#built[@]}" -eq 0 ]; then \
		echo "ERROR: the plugin build produced no $(PLUGIN_PACKAGE) package in $(PLUGIN_OUTPUT_DIR)" >&2; exit 1; \
	fi; \
	if [ "$${#built[@]}" -gt 1 ]; then \
		echo "ERROR: $${#built[@]} $(PLUGIN_PACKAGE) packages in $(PLUGIN_OUTPUT_DIR); a release must name exactly one artifact" >&2; \
		printf '  %s\n' "$${built[@]}" >&2; exit 1; \
	fi; \
	cp -p "$${built[0]}" $(DEB_DIR)/ || exit 1; \
	echo "plugin package: $(DEB_DIR)/$$(basename "$${built[0]}")"
	@# The copied package must carry the version the role packages carry. The
	@# expected value is the pinned one when `deb` resolved it, and otherwise the
	@# version this build would produce, so the check works from either entry point.
	@expected="$(DEB_VERSION_PINNED)"; \
	if [ -z "$$expected" ]; then \
		expected=$$(bash $(DEB_BUILDER) --print-version $(call deb_arg,--revision,$(DEB_REVISION))) || exit 1; \
	fi; \
	actual=$$(dpkg-deb -f $(DEB_DIR)/$(PLUGIN_PACKAGE)-*.deb Version 2>/dev/null); \
	if [ "$$actual" != "$$expected" ]; then \
		echo "ERROR: the plugin package carries version [$$actual] but the role packages carry [$$expected]; a release set must carry one version" >&2; \
		exit 1; \
	fi; \
	echo "plugin package version matches the release set: $$actual"

# Builds the whole release set: every role package, the optional Provider package
# and the ac_tool plugin package. `deb` stays Provider-free and plugin-free on
# purpose (see deb-provider and deb-plugin above), so a release that ships them
# needs a target that names all three. It is an aggregate rather than a widened
# `deb`, because widening `deb` would make every Endpoint deployment depend on
# one Provider and one plugin again.
#
# The Provider and the plugin are built after `deb`, never before: `deb` begins
# by removing $(DEB_DIR)/agent-cluster-*.deb, and the Provider package name
# matches that glob, so a Provider built before `deb` would be deleted by `deb`
# itself. The plugin package name does not match that glob, which is exactly why
# `deb-clean` removes it separately: a plugin package left by an earlier build
# would otherwise survive into this run and abort the archive on its
# mixed-version check.
deb-all: deb deb-provider deb-plugin

# Verifies the mechanical half of the release conditions, and refuses when any of
# them fails. It is a pre-tag gate: the tag must NOT exist yet, because the release
# sequence tags the commit only after the artifacts are built and verified. An
# earlier version of this target required HEAD to be already tagged, which meant it
# could only pass after the tag existed, so it could never stop a bad release.
#
# What it cannot check is the other half: that a human approved this release. A
# REVISION variable would prove only that someone typed it, not who, so approval
# is the act of running `make release` itself and is never presented as machine
# guaranteed. This target therefore proves the tree is releasable, not that the
# release is authorised.
#
# The version is printed before anything is built, so a wrong value is visible
# while it is still cheap to correct.
#
# REVISION is validated here rather than at the point of use, because a
# non-numeric revision would otherwise reach dpkg and fail after the package had
# already been built, leaving a half-finished release.
#
# The VERSION path is spelled from the repository root (`:/VERSION` and
# `HEAD:VERSION`) rather than relative to this directory, because the module
# VERSION is a symlink to the root file. A pathspec of `VERSION` matches the
# symlink entry, whose content is the link target, so the diff check would report
# clean while the root file changed, and the committed-value read would return
# the link target instead of the version. Both checks would then be blind to the
# file they claim to guard.
release-check:
	@version=$$(tr -d '[:space:]' < VERSION 2>/dev/null); \
	if [ -z "$$version" ]; then \
		echo "ERROR: VERSION is missing or empty" >&2; exit 1; \
	fi; \
	case "$$version" in \
		0.[0-9]*.[0-9]*) ;; \
		*) echo "ERROR: VERSION holds '$$version'; the scheme is 0.x.y and the major stays 0 until 1.0.0 is authorised" >&2; exit 1 ;; \
	esac; \
	case "$(REVISION)" in \
		''|*[!0-9]*) echo "ERROR: REVISION '$(REVISION)' is not a positive integer" >&2; exit 1 ;; \
		0) echo "ERROR: REVISION must be 1 or greater; 0 is not a packaging revision" >&2; exit 1 ;; \
	esac; \
	if ! git diff --quiet HEAD -- :/VERSION 2>/dev/null; then \
		echo "ERROR: VERSION is modified but not committed; a tag would point at a commit that does not contain $$version" >&2; exit 1; \
	fi; \
	if [ -n "$$(git status --porcelain 2>/dev/null)" ]; then \
		echo "ERROR: the working tree is dirty; a release is built from a committed tree" >&2; exit 1; \
	fi; \
	committed=$$(git show HEAD:VERSION 2>/dev/null | tr -d '[:space:]'); \
	if [ "$$committed" != "$$version" ]; then \
		echo "ERROR: HEAD contains VERSION '$$committed' but the file says $$version" >&2; exit 1; \
	fi; \
	bash $(RELEASE_TAG_SCRIPT) check --repo "$(CURDIR)" --version "$$version" --revision "$(REVISION)" || exit 1; \
	echo "release conditions hold for $$version-$(REVISION)"

# Builds, tags and pushes one authorised release, and does the whole chain in one
# command. Running this target is the human approval: the script cannot verify who
# ran it, so it makes that one act sufficient instead of demanding a second
# confirmation. A release that needs the operator to remember a follow-up command
# is a release that will be half-done, so the tag is created here rather than
# printed as a next step.
#
# The revision is a Debian packaging revision, not a build number: 0.x.y-1 is the
# first packaging of upstream 0.x.y, and -2 means the same upstream version was
# repackaged because the packaging itself was wrong. It resets to 1 whenever the
# upstream version changes, and it is recorded in the package version only, never
# in VERSION and never in the tag name.
#
# The output directory is cleared here rather than relying on `make clean`,
# because a stale package from an earlier version survives a clean and a
# "newest artifact in the directory" lookup can then read the old value.
#
# The artifacts are verified before the tag is created, because a tag names a
# release and a release whose artifacts disagree about what they are cannot be
# rolled back to a single pair. The verification is a script rather than a block
# here so that a test can execute it; scripts/verify-release-artifacts.sh states
# why the package version and the image label are different fields by design.
#
# The verification, the archive and the tag are three separate recipe lines, and
# none of them contains $(MAKE), because make executes a recipe line containing
# $(MAKE) even under -n, so a dry run would create and push the tag it was only
# meant to preview.
#
# The archive sits between the verification and the tag on purpose. Archiving an
# unverified artifact is worse than not archiving it: it gives a bad package the
# appearance of a record. And the tag is the first irreversible step, so an
# archive failure must stop the release before the tag exists.
#
# The tag block re-reads VERSION instead of reusing the earlier shell variable,
# because each recipe line is its own shell: a variable set on one line is gone on
# the next, and an empty $version would create a tag named "v".
REVISION ?= 1
release:
	@$(MAKE) --no-print-directory release-check
	@$(MAKE) --no-print-directory deb-config-guard-server deb-config-guard-endpoint
	@echo "releasing $(RELEASE_VERSION)-$(REVISION)"
	@$(MAKE) --no-print-directory deb-clean
	@$(MAKE) --no-print-directory deb-all DEB_REVISION=$(REVISION) DEB_RELEASE_REQUESTED=1 DEB_SITE=$(DEB_SITE)
	@$(MAKE) --no-print-directory image-build IMAGE_TAG=$(RELEASE_VERSION)-$(REVISION) IMAGE_IS_RELEASE=1
	@version=$$(tr -d '[:space:]' < VERSION); \
	release_version="$$version-$(REVISION)"; \
	bash $(RELEASE_VERIFIER) --release-version "$$release_version" --base-version "$$version" \
		--repo $(IMAGE_REPO) --deb-dir $(DEB_DIR) \
		--provider-type $(DEB_PROVIDER_TYPE) || exit 1
	@bash $(CURDIR)/build/archive-artifacts.sh \
		--deb-dir $(DEB_DIR) \
		--archive-root $(RELEASE_ARCHIVE_ROOT) \
		--project $(PROJECT_NAME) || exit 1
	@version=$$(tr -d '[:space:]' < VERSION); \
	bash $(RELEASE_TAG_SCRIPT) create --repo "$(CURDIR)" --version "$$version" --revision "$(REVISION)" || exit 1

# Builds every package. Packages left by an earlier version are removed first: a
# directory holding two versions of the same package is what `dpkg -i *.deb`
# picks up, and it installs whichever file the shell happens to expand last. The
# controller package is built first because every other package depends on it, so
# a failure there stops before the large binaries build.
#
# The version is resolved once here and pinned for every build. Each builder
# invocation otherwise re-derives it from git, so a commit landing mid-run yields
# a set whose packages depend on a controller version that was never built, and
# dpkg then refuses to install them.
#
# The config packages are built last because they depend on nothing else and are
# the only artifacts that carry site data. A site that only needs to change its
# certificate rebuilds one config package instead of the whole set.
#
# DEB_SITE is required because a config package name carries its site. Building
# the whole set without one would produce a config package that cannot be told
# apart from another site's, which is the defect the suffix exists to prevent.
deb:
	@[ -n "$(DEB_DIR)" ] || { echo "DEB_DIR is empty; refusing to build" >&2; exit 1; }
	@[ -n "$(DEB_BUILD_DIR)" ] || { echo "DEB_BUILD_DIR is empty; refusing to build" >&2; exit 1; }
	@[ -n "$(DEB_SITE)" ] || { echo "DEB_SITE is empty; a config package name carries its site, so pass DEB_SITE=<site>" >&2; exit 1; }
	@[ -z "$(DEB_VERSION)" ] || { echo "DEB_VERSION is not a site value; the product version comes from the VERSION file, so change that file and commit it" >&2; exit 1; }
	@[ -z "$(DEB_REVISION)" ] || [ "$(DEB_RELEASE_REQUESTED)" = "1" ] || { echo "DEB_REVISION decides a release, so it is not a site value; run 'make release REVISION=$(DEB_REVISION)' instead" >&2; exit 1; }
	@$(MAKE) --no-print-directory deb-config-guard-server deb-config-guard-endpoint
	@rm -f $(DEB_DIR)/agent-cluster-*.deb
	@version=$$(bash $(DEB_BUILDER) --print-version $(call deb_arg,--revision,$(DEB_REVISION))) || exit 1; \
	echo "building version $$version"; \
	$(MAKE) --no-print-directory deb-node deb-server deb-endpoint \
		deb-config-server deb-config-endpoint DEB_VERSION_PINNED="$$version" DEB_REVISION=
	@echo ""
	@echo "packages in $(DEB_DIR):"
	@ls -1 $(DEB_DIR)/*.deb

# Reports what each package contains and how it is declared, which is the check
# that matters before handing a package to a node. conffiles is a separate
# control file rather than a control field, so it is read from the control
# archive; dpkg-deb -f cannot report it. Provides is printed because a config
# package name carries its site, so the unsuffixed virtual name it provides is the
# only thing that shows the generic binary package's dependency is satisfiable.
deb-inspect:
	@for package in $(DEB_DIR)/*.deb; do \
		[ -f "$${package}" ] || continue; \
		echo "=== $${package} ==="; \
		dpkg-deb -f "$${package}" Package Version Architecture Depends Provides Conflicts; \
		echo "--- conffiles ---"; \
		dpkg-deb --ctrl-tarfile "$${package}" | tar -xO ./conffiles 2>/dev/null \
			|| echo "(none)"; \
		echo "--- contents ---"; \
		dpkg-deb -c "$${package}" | awk '{print $$1, $$6, $$7, $$8}'; \
		echo ""; \
	done

# Removes the staging tree and the built packages, which is what the help text
# promises. Keeping the packages would leave a stale version behind for the next
# `dpkg -i *.deb`.
#
# The staging tree is removed from DEB_BUILD_DIR, not from inside DEB_DIR, because
# the two are independent overrides. Both are guarded against an empty value: an
# empty override would turn the removal into a path relative to the filesystem
# root, which is never what the caller meant.
#
# The plugin package is removed by its own name, because it does not match the
# `agent-cluster-*` glob. Leaving it behind is not cosmetic: it would survive into
# the next build, and the archive refuses a directory holding two versions, so a
# stale plugin package would abort a later release at the archive step. The
# plugin's own output directory is cleared as well, so a package built there by an
# earlier run cannot be copied into DEB_DIR by a later one.
deb-clean:
	@[ -n "$(DEB_DIR)" ] || { echo "DEB_DIR is empty; refusing to clean" >&2; exit 1; }
	@[ -n "$(DEB_BUILD_DIR)" ] || { echo "DEB_BUILD_DIR is empty; refusing to clean" >&2; exit 1; }
	@[ -n "$(PLUGIN_OUTPUT_DIR)" ] || { echo "PLUGIN_OUTPUT_DIR is empty; refusing to clean" >&2; exit 1; }
	rm -rf $(DEB_BUILD_DIR)
	rm -f $(DEB_DIR)/agent-cluster-*.deb
	rm -f $(DEB_DIR)/$(PLUGIN_PACKAGE)-*.deb
	rm -rf $(PLUGIN_OUTPUT_DIR)
	@echo "removed $(DEB_BUILD_DIR), $(DEB_DIR)/*.deb and $(PLUGIN_OUTPUT_DIR)"

# Archive the packages already in DEB_DIR. Separate from `deb` on purpose: a
# development build carries a timestamped version, so archiving every one of them
# would accumulate a directory per build. A release archives, and an operator who
# wants a development build kept can ask for it.
#
# ARCHIVE_DIR has no default, so this target refuses to run without one.
#
# The project name is passed as the root only: the script appends
# {project}/{version}/{commit} itself, so passing the project directory here as
# well would nest it twice.
archive:
	@bash $(CURDIR)/build/archive-artifacts.sh \
		--deb-dir $(DEB_DIR) \
		--archive-root "$(ARCHIVE_DIR)" \
		--project $(PROJECT_NAME)

# Build the whole release set and archive it in one step, for a development build
# that must be kept.
deb-archive: deb-all archive

# Builds the server image. The context is the project directory and .dockerignore
# keeps the 183 MB .tmp tree, the databases and the TLS private keys out of it.
#
# The tag set is decided by IMAGE_TAGS, so a release publishes its own tag, the
# commit tag and `latest`, while a development build publishes only its own tag.
# The build arg carries the same string the tag names, so the image's own
# `version` field and its tag cannot disagree about which build it is.
image: image-build

image-build:
	docker build --network $(IMAGE_NETWORK) -f $(IMAGE_DOCKERFILE) \
		--build-arg VERSION=$(IMAGE_VERSION) \
		--build-arg COMMIT=$(COMMIT) \
		--build-arg TREE_STATE=$(TREE_STATE) \
		--build-arg BUILD_TIME=$(BUILD_TIME) \
		$(IMAGE_TAGS) .

# Runs the image with the ports published on the host. Publishing is what makes
# the container address-independent: endpoints dial a bridge gateway address, so
# a new container IP after a recreate changes nothing on their side.
#
# The state directory is shared with the host endpoint, so ownership is granted
# per entry instead of recursively: the directory and the server database belong
# to the image's unprivileged uid, while the endpoint database keeps its own
# owner. A recursive chown would hand the endpoint database to the container and
# weaken the isolation that keeps it unreadable there. SQLite reports a
# permission failure as "out of memory (14)", which hides the real cause.
image-run:
	@test -n "$(IMAGE_TOKEN)" || { echo "ERROR: no AUTH_TOKEN found; set IMAGE_TOKEN"; exit 1; }
	@mkdir -p $(IMAGE_CERTS_DIR) $(IMAGE_DATA_DIR)
	@chown 10001:10001 $(IMAGE_DATA_DIR)
	@chown 10001:10001 $(IMAGE_DATA_DIR)/server.sqlite* 2>/dev/null || true
	docker run -d --name $(IMAGE_CONTAINER) --network $(IMAGE_NET) \
		-p $(IMAGE_API_PORT):53680 -p $(IMAGE_CHANNEL_PORT):53943 \
		-e AGENT_CLUSTER_SERVER_AUTH_TOKEN=$(IMAGE_TOKEN) \
		-v $(IMAGE_CERTS_DIR):/opt/agent-cluster/certs:ro \
		-v $(IMAGE_DATA_DIR):/opt/agent-cluster/data \
		--restart unless-stopped \
		$(IMAGE_NAME)
	@echo "waiting for the health probe"
	@for i in $$(seq 1 20); do \
		status=$$(docker inspect $(IMAGE_CONTAINER) --format '{{.State.Health.Status}}' 2>/dev/null); \
		[ "$$status" = "healthy" ] && { echo "container is healthy"; exit 0; }; \
		sleep 1; \
	done; \
	echo "ERROR: container did not become healthy"; docker logs $(IMAGE_CONTAINER) 2>&1 | tail -20; exit 1

image-stop:
	@docker rm -f $(IMAGE_CONTAINER) 2>/dev/null || echo "no container named $(IMAGE_CONTAINER)"

# Reports the facts that matter before trusting an image: which commit it came
# from, its size, and whether the binary is static and runs as a non-root user.
image-inspect:
	@echo "=== $(IMAGE_NAME) ==="
	@docker image inspect $(IMAGE_NAME) --format 'id={{.Id}} size={{.Size}} created={{.Created}}'
	@echo "--- binary ---"
	@docker run --rm --entrypoint sh $(IMAGE_NAME) -c \
		'ls -l /opt/agent-cluster/bin/agent-cluster-server; id'
	@echo "--- healthcheck ---"
	@docker image inspect $(IMAGE_NAME) --format '{{json .Config.Healthcheck}}'

image-clean:
	@docker image rm $(IMAGE_NAME) 2>/dev/null || echo "no image named $(IMAGE_NAME)"

cluster-start:
	bash $(LAUNCHER) start

cluster-stop:
	bash $(LAUNCHER) stop

cluster-restart:
	bash $(LAUNCHER) restart

cluster-status:
	bash $(LAUNCHER) status

server-start:
	bash $(LAUNCHER) start-server

server-stop:
	bash $(LAUNCHER) stop-server

server-restart:
	bash $(LAUNCHER) restart-server

server-status:
	bash $(LAUNCHER) status-server

endpoint-start:
	bash $(LAUNCHER) start-endpoint

endpoint-stop:
	bash $(LAUNCHER) stop-endpoint

endpoint-restart:
	bash $(LAUNCHER) restart-endpoint

endpoint-status:
	bash $(LAUNCHER) status-endpoint
