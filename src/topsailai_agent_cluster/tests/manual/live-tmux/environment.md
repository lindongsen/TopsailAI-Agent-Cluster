---
maintainer: AI
author: DawsonLin
---

# Environment and ownership

## ENV-01 Build and prerequisites

Require tmux, Go, the real TopsailAI provider, model connectivity and a valid isolated provider configuration. Build server, endpoint and CLI from the same working tree into workspace `.tmp/live-tmux-audit/bin/`; do not use stale binaries. Record build hashes, tool versions and repository revision plus dirty status. Do not persist authentication material in command transcripts.

## ENV-02 Isolation

Create a uniquely owned tmux session and server/endpoint database, ephemeral loopback ports and protected TLS/auth configuration. Start services in their own window using a supervisor; startup scripts must not drive terminal interaction. CLI configuration resides beside the binary or is passed through its supported boundary. Readiness requires a live endpoint and fresh inventory, not just a printed startup message. Keep existing user sessions untouched.

Create a test project under workspace `.tmp/live-tmux-audit/project/`, with a real chat-mode agent instructed to answer briefly and not use tools or modify files. Start agents through the CLI under test. Record every created provider ID, PID and generation in an ownership ledger. Never send or stop an agent absent from this ledger.

## ENV-03 Evidence and timing

Set terminal to 180 columns by 40 rows with scrollback sufficient for help all. For each command, capture plain and ANSI text before and after. Synchronize on a new bottom prompt and new output, not a substring remaining in scrollback. Save one transcript per case and an append-only bounded run ledger; use task-scoped retention and retain current acceptance evidence only. Model operations may need longer than inventory operations; record timeouts as failures, not empty successes. Logs may contain context; keep raw evidence local, do not copy secrets to maintained documents.

## ENV-04 Startup

Launch interactive CLI in a dedicated window. Expect table headings NO, SESSION_NAME, MSG, LLM, MODEL, PROJECT_WORKSPACE, ENDPOINT, DATA_STATUS and one green `workspace>` prompt. MODEL is the model name the provider reports this session is using now, printed from persisted inventory, and it shows `-` for a row with no reported model name. SESSION_ID is absent because the interactive table hides that column; the standalone `list` command still prints it, and a provider session ID is still accepted as a selector. PROJECT_WORKSPACE is the workspace the session is working on as reported by the provider; it is descriptive context only and never selects a route, capability, or permission, and it is empty when the provider reported none. SESSION_STATUS is absent because the whole data row is coloured by session state; it appears only when colour is disabled, such as redirected output, `NO_COLOR`, or `TERM` set to `dumb`. A dumb terminal also loses the line editor: the CLI falls back to the plain reader, so arrow-key recall and in-line editing are unavailable and no input reaches the history file. A tester who runs the audit in a dumb terminal therefore sees SESSION_STATUS appear and must not report the missing recall as a defect. There is no DRIVER column. A `[drive] ` prefix on SESSION_NAME means the Provider verified that the drive controller is running; the marker can appear on a waiting-input session because it describes the controller rather than the session state. Use `drive status` or `info` for non-running or unverified drive detail. A healthy session has DATA_STATUS ok carrying a trailing local-time stamp such as `ok (11:58:36)`, which is a time of day, not an ID or a date. Verify startup does not create an agent. Save evidence and process ownership before proceeding.
