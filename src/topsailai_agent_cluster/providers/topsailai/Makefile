# Author: DawsonLin
# Purpose: Build, verify and run the TopsailAI Provider workspace.
#
# This workspace is an independent Go module, so it is built and tested here
# rather than from the cluster Makefile. The cluster targets that need this
# executable call `go build ./src` from this directory; they do not own its
# build recipe.
#
# Every generated file stays under .tmp/ so a build never writes into the source
# directory or the workspace root. The binary is written to .tmp/bin/ instead of
# the workspace root because `go build .` in the module root would drop an
# executable named after the module beside go.mod.

SHELL := /bin/bash

MODULE := agent-cluster-provider-topsailai
SRC := ./src
BIN_DIR := .tmp/bin
BIN := $(BIN_DIR)/$(MODULE)
TMP_ROOT := $(abspath .tmp)

# The Go toolchain writes its cache and compiler temporaries outside the
# workspace by default. Pinning both under .tmp/ keeps a build reproducible and
# keeps the residue visible, so `make clean` can remove all of it.
GO_ENV := TMPDIR=$(TMP_ROOT) GOCACHE=$(TMP_ROOT)/go-cache GOTMPDIR=$(TMP_ROOT)/go-tmp

.DEFAULT_GOAL := build

.PHONY: help build vet fmt test check clean

help:
	@echo "Usage: make <target>"
	@echo ""
	@echo "  build   build the TopsailAI Provider into $(BIN)"
	@echo "  vet     run go vet over this module"
	@echo "  fmt     format the sources in place"
	@echo "  test    run the unit tests of this module"
	@echo "  check   vet, then test"
	@echo "  clean   remove $(BIN_DIR) and the Go cache under .tmp/"

# The version identity is injected rather than compiled in, so the binary can state
# which release it came from. The defaults describe a local build honestly instead
# of claiming a release that was never made.
#
# The tree state is decided here, at build time, and never by the running process: a
# binary cannot observe the tree state of the machine it happens to run on. The probe
# asks git whether it is inside a work tree rather than testing for a `.git`
# directory, because this workspace is a subdirectory of the repository and `.git`
# lives at the repository root.
#
# The release version has one source: the project `VERSION` file two levels up. A
# provider built from this workspace must report the same version as the cluster
# binaries built from the same tree, because they ship as one release. Hardcoding a
# default here made the two disagree: the cluster reported 0.1.0 while the provider
# reported 0.0.0-unpackaged from the identical checkout, and the provider's own
# version output then looked like a build that had never been packaged.
#
# `?=` keeps the value overridable, so the packaging script can still inject the
# version it resolved, and a caller can build a labelled artifact by hand.
RELEASE_VERSION := $(shell cat ../../VERSION 2>/dev/null)
VERSION ?= $(if $(RELEASE_VERSION),$(RELEASE_VERSION),0.0.0-unpackaged)
COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
TREE_STATE ?= $(shell if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then \
	if git diff --quiet HEAD 2>/dev/null; then echo clean; else echo dirty; fi; \
	else echo unknown; fi)
VERSION_LDFLAGS := -X main.providerVersion=$(VERSION) \
	-X main.providerCommit=$(COMMIT) \
	-X main.providerTreeState=$(TREE_STATE) \
	-X main.providerBuildDate=$(BUILD_TIME)

build:
	@mkdir -p $(BIN_DIR) $(TMP_ROOT)/go-cache $(TMP_ROOT)/go-tmp
	$(GO_ENV) go build -ldflags "$(VERSION_LDFLAGS)" -o $(BIN) $(SRC)

vet:
	@mkdir -p $(TMP_ROOT)/go-cache $(TMP_ROOT)/go-tmp
	$(GO_ENV) go vet ./...

fmt:
	gofmt -w src

test:
	@mkdir -p $(TMP_ROOT)/go-cache $(TMP_ROOT)/go-tmp
	$(GO_ENV) go test -count=1 ./...

check: vet test

# Removes only this workspace's generated directories. Both paths are guarded
# against an empty value, because `rm -rf $(BIN_DIR)` with an empty variable
# becomes `rm -rf /`.
clean:
	@[ -n "$(BIN_DIR)" ] || { echo "BIN_DIR is empty; refusing to clean" >&2; exit 1; }
	@[ -n "$(TMP_ROOT)" ] || { echo "TMP_ROOT is empty; refusing to clean" >&2; exit 1; }
	rm -rf $(BIN_DIR) $(TMP_ROOT)/go-cache $(TMP_ROOT)/go-tmp
	@echo "removed $(BIN_DIR) and the Go cache under $(TMP_ROOT)"
