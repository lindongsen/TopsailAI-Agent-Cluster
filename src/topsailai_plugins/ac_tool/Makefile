# ac_tool Makefile
#
# Targets:
#   build-deb   - Build the topsailai-plugin-ac-tool deb package
#   test        - Run the plugin unit tests
#   clean       - Remove build artifacts
#   help        - Show this help message
#
# Environment:
#   OUTPUT_DIR  - deb output directory (default: build/output)
#
# The builder is the host-level `dev-tools deb-build-cython-py3` command. It
# takes a project home and reads <project_home>/build/build.yaml, so this
# folder packages itself and needs no other repository.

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

.PHONY: build-deb test clean help

## Build the ac_tool deb package
build-deb:
	@echo "==> Building ac_tool deb package (install target: $(PLUGIN_HOME))..."
	@mkdir -p $(OUTPUT_DIR)
	@dev-tools deb-build-cython-py3 -p $(PROJECT_HOME) -o $(OUTPUT_DIR)
	@echo "==> Done. deb packages are in $(OUTPUT_DIR)/"
	@ls -lh $(OUTPUT_DIR)/*.deb

## Run the plugin unit tests
test:
	@echo "==> Running ac_tool unit tests..."
	@PYTHONPATH=$(TOPSAILAI_SRC):$(PROJECT_HOME) $(PYTHON) -m pytest \
		$(PROJECT_HOME)/tests/unit -q --color=no

## Remove build artifacts
clean:
	@echo "==> Cleaning build artifacts..."
	@rm -rf $(OUTPUT_DIR)
	@echo "==> Done."

## Show this help message
help:
	@echo "Usage:"
	@echo "  make <target>"
	@echo ""
	@echo "Targets:"
	@echo "  build-deb      Build the ac_tool deb package"
	@echo "  test           Run the plugin unit tests"
	@echo "  clean          Remove build artifacts"
	@echo "  help           Show this help message"
