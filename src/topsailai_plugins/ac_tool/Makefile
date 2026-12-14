# ac_tool Makefile
#
# Targets:
#   build-deb          - Build the topsailai-plugin-ac-tool deb package
#   version            - Print the version this plugin would build
#   verify-version     - Check the version source and refuse when it is wrong
#   verify-deb-version - Check one built deb against the derived version
#   test               - Run the plugin unit tests
#   clean              - Remove build artifacts
#   release            - Refuse: this plugin is released with the Agent Cluster
#   help               - Show this help message
#
# Environment:
#   OUTPUT_DIR  - deb output directory (default: build/output)
#
# The builder is the host-level `dev-tools deb-build-cython-py3` command. It
# takes a project home and reads <project_home>/build/build.yaml, so this
# folder packages itself and needs no other repository.
#
# VERSION CONTRACT
#
# This plugin has no version number of its own. It is part of the Agent Cluster
# repository and ships inside the Agent Cluster product, so the product version
# is the one that already exists at src/topsailai_agent_cluster/VERSION.
# `VERSION` here is a symlink to that file, never a copy: one fact, one file. A
# copy would be a second answer to a question the Agent Cluster file already
# answers, and the two would disagree the first time only one of them was
# edited.
#
# A separate version number is also impossible to publish. The Agent Cluster
# release already owns the tag v0.1.0, so a plugin tag of the same name cannot
# exist, and a prefixed tag such as v0.1.0-ac-tool would name a release that no
# repository ever made. This plugin therefore never tags and never releases:
# `make release` here refuses and names the command that does release it.
#
# The version forms are the Agent Cluster contract, unchanged:
#
#   development build  <VERSION>-0.dev<UTC commit time>.<short commit>
#   release build      <VERSION>-<REVISION>
#
# The Debian revision is packaging metadata. It is never injected into the
# plugin's own code, so an installed module cannot claim a version that was
# never released.

SHELL := /bin/bash

# Auto-detect the project home as the directory containing this Makefile, so the
# target works from any working directory.
PROJECT_HOME := $(patsubst %/,%,$(dir $(abspath $(lastword $(MAKEFILE_LIST)))))
# Absolute output dir, because the builder resolves a relative one against its
# own working directory. After a build, $(OUTPUT_DIR)/.deb/<pkg>/ holds the
# unpacked staging layout, which lets you inspect the packaged tree before
# installing it.
OUTPUT_DIR   ?= $(PROJECT_HOME)/build/output
PLUGIN_HOME  := /root/.topsailai/plugins/ac_tool

# The plugin imports TopsailAI core helpers, so the tests need the core source
# tree on PYTHONPATH. Override TOPSAILAI_SRC when the core tree lives elsewhere.
TOPSAILAI_SRC ?= /TopsailAI/src
PYTHON        ?= python3
# dev-tools is not on the non-login PATH, so resolve it explicitly instead of
# relying on the caller's shell.
DEV_TOOLS ?= $(shell command -v dev-tools 2>/dev/null || echo /usr/local/sbin/dev-tools)

# The version source. Locked with `override` so a build cannot be pointed at a
# different file: a caller-supplied path would make the guard check the caller's
# own file, which proves nothing about what was built.
override VERSION_FILE := $(PROJECT_HOME)/VERSION
override AC_VERSION_FILE := $(abspath $(PROJECT_HOME)/../../topsailai_agent_cluster/VERSION)

# The base product version, read through the symlink. It is the Agent Cluster
# version, not a plugin version.
BASE_VERSION := $(shell cat $(VERSION_FILE) 2>/dev/null)
COMMIT_SHORT := $(shell git -C $(PROJECT_HOME) rev-parse --short HEAD 2>/dev/null)
COMMIT_TIME  := $(shell TZ=UTC git -C $(PROJECT_HOME) show -s --format=%cd --date=format:%Y%m%d%H%M%S HEAD 2>/dev/null)

# The version scheme, forwarded as -s. The packager prefers it over
# build/build.yaml, so a build never modifies a tracked file to select its own
# behaviour. An unknown name is rejected by the packager.
#
# It is a parameter rather than a constant because the Agent Cluster release
# builds this package beside five role packages, and all six must carry one
# version: the archive refuses a directory holding two versions, and a release
# whose plugin package names a development build cannot be installed as a set.
# A bare `make build-deb` still produces a development package, which is what a
# standalone build must produce.
#
# The release form is not reachable by naming the scheme alone. It requires
# RELEASE_REQUESTED=1 and a positive REVISION, the same opt-in the Agent Cluster
# `deb` target uses, so `make build-deb VERSION_SCHEME=semver-release` is refused
# instead of silently turning a development build into a release.
VERSION_SCHEME ?= semver-dev
RELEASE_REQUESTED :=

# The version this build must produce, derived here from the version source and
# the commit for a development build, or from the revision for a release build.
# Locked with `override` for the same reason as before: a caller-supplied
# expectation would make the guard compare the artifact against the caller's own
# claim, which proves nothing about what was built.
override EXPECTED_VERSION := $(if $(filter semver-release,$(VERSION_SCHEME)),$(BASE_VERSION)-$(REVISION),$(BASE_VERSION)-0.dev$(COMMIT_TIME).$(COMMIT_SHORT))

# The release revision. It is packaging metadata, never a plugin version: this
# plugin has no version of its own and is released only with the Agent Cluster.
REVISION ?= 1
RELEASE_VERSION = $(BASE_VERSION)-$(REVISION)

# The paths the test seam may point at. No production target reads them.
SOURCE_VERSION_FILE ?=
SOURCE_AC_VERSION_FILE ?=

# The version-source guard, defined once. `verify-version` runs it against the
# locked paths and `verify-version-source` runs the same text against paths a
# test supplies, so the check a build performs and the check a test performs are
# one check. A second copy would be a second answer to "is this version source
# correct", and the two would drift.
#
# $(1) the version file, $(2) the Agent Cluster version file it must resolve to.
define CHECK_VERSION_SOURCE
version_file="$(1)"; \
ac_version_file="$(2)"; \
if [ -z "$$version_file" ] || [ -z "$$ac_version_file" ]; then \
	echo "ERROR: both a version file and the Agent Cluster version file are required" >&2; \
	exit 1; \
fi; \
if [ ! -e "$$version_file" ]; then \
	echo "ERROR: [$$version_file] does not exist; it must be a symlink to the Agent Cluster VERSION file" >&2; \
	exit 1; \
fi; \
if [ ! -L "$$version_file" ]; then \
	echo "ERROR: [$$version_file] is a regular file, not a symlink." >&2; \
	echo "       This plugin has no version of its own. A second copy of the product version is a second answer to a question the Agent Cluster VERSION file already answers, and the two disagree the first time only one of them is edited." >&2; \
	exit 1; \
fi; \
resolved=$$(realpath -e "$$version_file" 2>/dev/null) || { echo "ERROR: cannot resolve [$$version_file]" >&2; exit 1; }; \
expected=$$(realpath -e "$$ac_version_file" 2>/dev/null) || { echo "ERROR: cannot resolve [$$ac_version_file]" >&2; exit 1; }; \
if [ "$$resolved" != "$$expected" ]; then \
	echo "ERROR: [$$version_file] resolves to [$$resolved], not to the Agent Cluster VERSION file [$$expected]" >&2; \
	exit 1; \
fi; \
version=$$(tr -d '[:space:]' < "$$version_file"); \
if ! printf '%s' "$$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$$'; then \
	echo "ERROR: [$$version] is not a 0.x.y product version" >&2; \
	exit 1; \
fi; \
if [ -z "$(COMMIT_SHORT)" ] || [ -z "$(COMMIT_TIME)" ]; then \
	echo "ERROR: cannot derive the development version: commit=[$(COMMIT_SHORT)] commit_time=[$(COMMIT_TIME)]" >&2; \
	exit 1; \
fi; \
echo "==> Version source ok: $$version from $$resolved"
endef

# The artifact guard, defined once. `build-deb` expands it after the build and
# `verify-deb-version` expands it as a standalone target, so the check that runs
# after a build and the check a test runs are the same check.
#
# $(1) the deb to check; an empty value means "the newest deb in OUTPUT_DIR".
define VERIFY_DEB_VERSION
deb="$(1)"; \
if [ -z "$$deb" ]; then \
	deb=$$(ls -t $(OUTPUT_DIR)/topsailai-plugin-ac-tool-[0-9]*.deb 2>/dev/null | head -1); \
fi; \
if [ -z "$$deb" ] || [ ! -f "$$deb" ]; then \
	echo "ERROR: no deb to verify; build one first or pass DEB=<path>" >&2; \
	exit 1; \
fi; \
actual=$$(dpkg-deb -f "$$deb" Version 2>/dev/null); \
if [ "$$actual" != "$(EXPECTED_VERSION)" ]; then \
	echo "ERROR: deb version [$$actual] does not match the contract [$(EXPECTED_VERSION)]." >&2; \
	echo "       The packager did not apply the requested version scheme." >&2; \
	exit 1; \
fi; \
echo "==> Version contract satisfied: $$actual"
endef

.PHONY: build-deb version verify-version verify-version-source verify-deb-version verify-release-request test clean release help

# Refuses a release build that nobody asked for, and refuses a release revision
# that dpkg would reject. The Agent Cluster `deb` target carries the same two
# refusals, so a release built from either entry point is authorised the same
# way: an explicit request plus a positive integer revision.
#
# The scheme alone is not enough. `make build-deb VERSION_SCHEME=semver-release`
# would otherwise produce a package claiming to be a release of a version no
# human approved, and the artifact would look identical to an authorised one.
verify-release-request:
	@case "$(VERSION_SCHEME)" in \
		semver-dev|semver-release|timestamp) ;; \
		*) echo "ERROR: unknown VERSION_SCHEME [$(VERSION_SCHEME)]; accepted: semver-dev, semver-release, timestamp" >&2; exit 1 ;; \
	esac; \
	if [ "$(VERSION_SCHEME)" = "semver-release" ]; then \
		if [ "$(RELEASE_REQUESTED)" != "1" ]; then \
			echo "ERROR: VERSION_SCHEME=semver-release needs RELEASE_REQUESTED=1." >&2; \
			echo "       A release package is built by the Agent Cluster release path, which passes that marker; naming the scheme alone must not turn a development build into a release." >&2; \
			exit 1; \
		fi; \
		case "$(REVISION)" in \
			''|*[!0-9]*) echo "ERROR: REVISION [$(REVISION)] is not a positive integer" >&2; exit 1 ;; \
			0) echo "ERROR: REVISION must be 1 or greater; 0 is reserved for development builds" >&2; exit 1 ;; \
		esac; \
	fi

## Build the ac_tool deb package
build-deb: verify-version verify-release-request
	@echo "==> Building ac_tool deb package (install target: $(PLUGIN_HOME))..."
	@# Refuse an empty output directory before removing anything. The removal
	@# below is recursive, and an empty value would make it a path relative to
	@# the filesystem root, which is never what the caller meant.
	@[ -n "$(OUTPUT_DIR)" ] || { echo "OUTPUT_DIR is empty; refusing to build" >&2; exit 1; }
	@# Clear the output directory before building. The artifact guard reads "the
	@# newest deb in OUTPUT_DIR", so a package left by an earlier build can be
	@# read instead of the one just produced. Measured 2026-12-12: this folder
	@# held four debs from three commits, two of them under the legacy timestamp
	@# scheme, and a "newest" lookup would have compared the guard against a
	@# stale artifact.
	@rm -rf $(OUTPUT_DIR)
	@mkdir -p $(OUTPUT_DIR)
	@# The scheme is passed as -s, which the packager prefers over build.yaml, so
	@# no build has to modify a tracked file to select its own behaviour. REVISION
	@# is exported because the packager reads it from the environment for the
	@# release form, and it is ignored by the development form.
	@REVISION=$(REVISION) $(DEV_TOOLS) deb-build-cython-py3 -p $(PROJECT_HOME) -o $(OUTPUT_DIR) -s $(VERSION_SCHEME) || exit 1; \
	$(call VERIFY_DEB_VERSION,)
	@echo "==> Done. deb packages are in $(OUTPUT_DIR)/"
	@ls -lh $(OUTPUT_DIR)/*.deb

## Print the version this plugin would build
version: verify-version
	@echo "base version      : $(BASE_VERSION)"
	@echo "development build : $(EXPECTED_VERSION)"
	@echo "release build     : $(RELEASE_VERSION)"
	@echo "version source    : $(VERSION_FILE) -> $(AC_VERSION_FILE)"
	@echo "release authority : src/topsailai_agent_cluster/Makefile (make release)"

## Check the version source and refuse when it is wrong
verify-version:
	@$(call CHECK_VERSION_SOURCE,$(VERSION_FILE),$(AC_VERSION_FILE))

## Run the same guard against supplied paths; used by the tests, never by a build
verify-version-source:
	@$(call CHECK_VERSION_SOURCE,$(SOURCE_VERSION_FILE),$(SOURCE_AC_VERSION_FILE))

## Check one built deb against the derived version
verify-deb-version: verify-version
	@$(call VERIFY_DEB_VERSION,$(DEB))

## Run the plugin unit tests
test:
	@echo "==> Running ac_tool unit tests..."
	@# Test artifacts belong under .tmp/, which is ignored by git, so a test run
	@# never leaves a cache or a temporary directory in the source tree. pytest
	@# requires the basetemp parent to exist, so it is created here rather than
	@# assumed.
	@mkdir -p $(PROJECT_HOME)/.tmp
	@PYTHONPATH=$(TOPSAILAI_SRC):$(PROJECT_HOME) $(PYTHON) -m pytest \
		$(PROJECT_HOME)/tests/unit -q --color=no \
		--basetemp=$(PROJECT_HOME)/.tmp/pytest

## Remove build artifacts
clean:
	@echo "==> Cleaning build artifacts..."
	@rm -rf $(OUTPUT_DIR)
	@echo "==> Done."

## Refuse: this plugin is released with the Agent Cluster, never on its own
release:
	@echo "ERROR: ac_tool is not released on its own." >&2
	@echo "       It is part of the Agent Cluster repository and ships inside the Agent Cluster product, so its version is the Agent Cluster version and its release is the Agent Cluster release." >&2
	@echo "       The tag v$(BASE_VERSION) already belongs to that release. A plugin tag of the same name cannot exist, and a prefixed tag would name a release no repository made." >&2
	@echo "       Run 'make release' in src/topsailai_agent_cluster instead, then rebuild this package from the released commit." >&2
	@exit 1

## Show this help message
help:
	@echo "Usage:"
	@echo "  make <target>"
	@echo ""
	@echo "Targets:"
	@echo "  build-deb          Build the ac_tool deb package"
	@echo "  version            Print the version this plugin would build"
	@echo "  verify-version     Check the version source and refuse when it is wrong"
	@echo "  verify-deb-version Check one built deb against the derived version"
	@echo "  test               Run the plugin unit tests"
	@echo "  clean              Remove build artifacts"
	@echo "  release            Refuse: this plugin is released with the Agent Cluster"
	@echo "  help               Show this help message"
