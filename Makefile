# Repository-root Makefile
#
# The repository is the release unit: one repository, one product, one version,
# one tag. This file exists so that every build, test and release command is
# reachable from the repository root, which is where a release is decided.
#
# It holds no build logic. The real logic stays in
# src/topsailai_agent_cluster/Makefile, because that directory owns the Go
# module, the packaging scripts and the Dockerfile. Duplicating a target here
# would be a second answer to a question the module Makefile already answers,
# and the two would disagree the first time only one of them was edited.
#
# Every target is forwarded, including targets this file does not name, so a
# target added to the module Makefile is reachable from the root without editing
# this file. A hand-maintained list would silently drop the next one.
#
# `make -n` stays a true preview. The forwarding recipe is a bare $(MAKE) call
# with no chained command, because make executes a recipe line that contains
# $(MAKE) even under -n. A line such as `$(MAKE) ... && touch marker` would
# therefore perform the second command during a dry run. MAKEFLAGS propagates
# -n into the sub-make, so the sub-make only prints its plan.
#
# Command-line variables are forwarded unchanged: `make deb DEB_DIR=/srv/x` and
# `make release REVISION=2` reach the module Makefile with the same values,
# because a command-line assignment is exported to the sub-make.

# The directory holding this Makefile, resolved from the file itself rather than
# from the working directory, so `make -C <repo>` and a call from any other
# directory behave the same.
ROOT_DIR := $(patsubst %/,%,$(dir $(abspath $(lastword $(MAKEFILE_LIST)))))
MODULE_DIR := $(ROOT_DIR)/src/topsailai_agent_cluster

# The module Makefile's default goal is `build`, and the root keeps that
# behaviour so `make` alone does what it always did.
.DEFAULT_GOAL := build

# Stop make from trying to remake this Makefile through the catch-all rule below.
# Without this, make considers `Makefile` a target with no rule, matches `%`, and
# prints a confusing "Nothing to be done for 'Makefile'" before the real work.
Makefile makefile: ;

# The catch-all needs a prerequisite that never exists as a file, so the rule
# always runs instead of being skipped as up to date.
.PHONY: FORCE
FORCE:

# Forward every target to the module Makefile. $@ is the target name, so the
# module receives exactly what the caller asked for.
%: FORCE
	@$(MAKE) --no-print-directory -C $(MODULE_DIR) $@
