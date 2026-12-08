package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// rowAddressing classifies how one standard operation addresses a workspace row.
//
// The classification exists because "does this argv carry the process selector"
// is not a property of the operation family: it is a property of what the
// operation addresses. A session-addressed operation must not carry a PID, and a
// row-addressed one must, so a single blanket rule would be wrong in one
// direction or the other.
type rowAddressing int

const (
	// rowAddressingExact means the operation addresses one exact process, so its
	// argv must carry the PID and the stdout kind. Omitting either makes the
	// provider resolve a different row: without the PID it reaches the manager,
	// and without the kind it cannot see a member agent at all.
	rowAddressingExact rowAddressing = iota
	// rowAddressingPIDOnly means the operation addresses one exact process by PID,
	// and the provider derives the stdout kind from the row it resolves itself.
	// The PID is still mandatory, because a session-only selector reaches the
	// manager.
	rowAddressingPIDOnly
	// rowAddressingSession means the operation addresses a session rather than a
	// process. A PID here would be a different target, not a more precise one.
	rowAddressingSession
	// rowAddressingTargetless means the operation addresses the Endpoint itself,
	// so it carries no resource target at all.
	rowAddressingTargetless
)

// rowAddressingCase is one operation's declared addressing, with the reason the
// classification is what it is.
//
// The reason is required rather than optional: a classification without a reason
// is an assertion nobody can review, and the next person to add an operation
// would copy the nearest row instead of deciding.
type rowAddressingCase struct {
	operation  string
	addressing rowAddressing
	payload    string
	reason     string
}

// rowAddressingTable declares how every registered standard operation addresses a
// workspace row.
//
// This table is the guard's subject. The test below proves two things about it:
// every registered operation appears here, and every operation declared as
// row-addressed really produces an argv carrying the selector. The first half is
// what makes a newly added operation fail immediately instead of silently
// inheriting whatever the author remembered; the second half is what makes the
// declaration true rather than aspirational.
var rowAddressingTable = []rowAddressingCase{
	{
		operation:  operationMessageSend,
		addressing: rowAddressingExact,
		payload:    `{"text":"hi"}`,
		reason:     "the provider derives the input pipe from the PID, so a session-only selector writes to the manager's pipe",
	},
	{
		operation:  operationContextInject,
		addressing: rowAddressingExact,
		payload:    `{"text":"hi"}`,
		reason:     "the injection file is named after the PID, so a session-only selector appends to the manager's file",
	},
	{
		operation:  operationAgentStop,
		addressing: rowAddressingPIDOnly,
		payload:    `{}`,
		reason:     "runtime stop resolves the row by PID and reads is_task from that row itself, and it rejects --is-task as a usage error, so the kind is not an argv input",
	},
	{
		operation:  operationWorkspaceClean,
		addressing: rowAddressingPIDOnly,
		payload:    `{}`,
		reason:     "workspace clean filters the task directory by PID, and the PID alone names one file",
	},
	{
		operation:  operationAgentModelSelect,
		addressing: rowAddressingExact,
		payload:    `{"provider_resource_key":"model:gpt"}`,
		reason:     "a registered instruction resolves its target by scanning the stdout kind it was told to expect",
	},
	{
		operation:  operationExecutionInterrupt,
		addressing: rowAddressingExact,
		payload:    `{"action":"hard_interrupt"}`,
		reason:     "a control call resolves its target the same way, so a session-only selector signals the manager",
	},
	{
		operation:  operationAgentResume,
		addressing: rowAddressingSession,
		reason:     "resume exists for a session whose process is gone, so a PID would name a target that cannot be resumed",
	},
	{
		operation:  operationAgentDriveStart,
		addressing: rowAddressingSession,
		reason:     "the provider selects the unique live row itself and rejects an ambiguous target, so a PID would be a second opinion",
	},
	{
		operation:  operationAgentDriveStop,
		addressing: rowAddressingSession,
		reason:     "the controller record is addressed by session, including a residual record whose process is already gone",
	},
	{
		operation:  operationAgentStart,
		addressing: rowAddressingTargetless,
		reason:     "a launch profile is not a live process, so the target is the frozen profile identity and revision",
	},
	{
		operation:  operationAgentModelSet,
		addressing: rowAddressingTargetless,
		reason:     "the operation declares a machine-wide default, so it addresses the Endpoint rather than any row",
	},
	{
		operation:  operationProjectAdd,
		addressing: rowAddressingTargetless,
		reason:     "the resource does not exist yet, so there is no row to address",
	},
	{
		operation:  operationProjectRemove,
		addressing: rowAddressingTargetless,
		reason:     "the operation addresses a registry entry by project identity, not a process",
	},
}

// TestEveryRegisteredOperationDeclaresItsRowAddressing proves the table covers the
// registry in both directions.
//
// A one-directional check would pass while a newly registered operation was simply
// absent from the table, because an absent operation leaves no trace to assert
// against. The reverse direction is what catches that: every table entry must also
// be a registered operation, so the table cannot rot into a list of names that no
// longer mean anything.
func TestEveryRegisteredOperationDeclaresItsRowAddressing(t *testing.T) {
	declared := make(map[string]rowAddressingCase, len(rowAddressingTable))
	for _, entry := range rowAddressingTable {
		if _, duplicate := declared[entry.operation]; duplicate {
			t.Fatalf("%s is declared twice, so one declaration would silently win", entry.operation)
		}
		if strings.TrimSpace(entry.reason) == "" {
			t.Fatalf("%s is declared without a reason, so nobody can review the classification", entry.operation)
		}
		declared[entry.operation] = entry
	}

	var undeclared []string
	for _, operation := range supportedMutationOperations {
		if _, ok := declared[operation]; !ok {
			undeclared = append(undeclared, operation)
		}
	}
	if len(undeclared) > 0 {
		t.Fatalf("these registered operations declare no row addressing: %v; add each one to rowAddressingTable "+
			"with the reason it does or does not carry the process selector, because an operation that is not "+
			"classified here is an operation whose selector nobody checked", undeclared)
	}

	registered := make(map[string]bool, len(supportedMutationOperations))
	for _, operation := range supportedMutationOperations {
		registered[operation] = true
	}
	var stale []string
	for _, entry := range rowAddressingTable {
		if !registered[entry.operation] {
			stale = append(stale, entry.operation)
		}
	}
	if len(stale) > 0 {
		t.Fatalf("these declared operations are not registered: %v; the table describes a surface that no longer exists", stale)
	}
}

// TestRowAddressedOperationsCarryTheProcessSelector proves every operation declared
// as row-addressed really produces an argv carrying the selector.
//
// The assertion is on the produced argv rather than on the source text, because a
// source scan can only prove a flag appears somewhere in a file. The argv is the
// only place the selector can be present or absent for one invocation, so it is the
// only evidence that distinguishes "the builder mentions the flag" from "this
// operation sends it".
//
// The target is a member agent row on purpose. A manager row would pass without the
// kind flag, because the provider defaults to the session kind, so a fixture that
// cannot express the failure mode would certify nothing.
func TestRowAddressedOperationsCarryTheProcessSelector(t *testing.T) {
	for _, entry := range rowAddressingTable {
		switch entry.addressing {
		case rowAddressingExact:
			argv := rowAddressedArgv(t, entry)
			assertArgvCarries(t, entry.operation, argv, "-p", "77")
			assertArgvHasFlag(t, entry.operation, argv, "--is-task")
		case rowAddressingPIDOnly:
			argv := rowAddressedArgv(t, entry)
			assertArgvCarries(t, entry.operation, argv, "-p", "77")
			if containsArgvElement(argv, "--is-task") {
				t.Fatalf("%s sends --is-task, but its declaration says the provider derives the kind itself; "+
					"argv=%v", entry.operation, argv)
			}
		}
	}
}

// TestControlActionsCarryTheProcessSelector proves the dynamic ctl. family carries
// the selector too.
//
// The ctl. family is addressed by a name from local configuration rather than from
// the frozen operation list, so it cannot appear in rowAddressingTable. It is
// covered here instead, because it is the one family whose argv is assembled from an
// operator-supplied template: that template is exactly where a selector would be
// forgotten, and the Provider appends it so the template cannot omit it.
func TestControlActionsCarryTheProcessSelector(t *testing.T) {
	path := writeCatalog(t, `{"actions":[{"name":"heartbeat","command":["runtime","control","heartbeat","-s","{session}","--json"]}]}`)
	catalog, err := loadControlCatalog([]string{controlActionsEnvironment + "=" + path})
	if err != nil {
		t.Fatalf("load catalog: %v", err)
	}
	target := providerSessionTarget{SessionID: "s-1", PID: 77, IsTask: true}
	argv, err := catalog.args("ctl.heartbeat", target, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("build argv: %v", err)
	}
	assertArgvCarries(t, "ctl.heartbeat", argv, "-p", "77")
	assertArgvHasFlag(t, "ctl.heartbeat", argv, "--is-task")
}

// rowAddressedArgv builds the production argv for one declared operation against a
// member agent row.
func rowAddressedArgv(t *testing.T, entry rowAddressingCase) []string {
	t.Helper()
	argv, err := mutationArgs(mutationInvocation{
		Operation:  entry.operation,
		Generation: "7",
		Resolved:   providerSessionTarget{SessionID: "s-1", PID: 77, IsTask: true},
		Payload:    json.RawMessage(entry.payload),
	})
	if err != nil {
		t.Fatalf("%s: build argv: %v", entry.operation, err)
	}
	return argv
}

// assertArgvCarries fails unless flag is immediately followed by value.
//
// The pair is asserted together rather than as two independent presences, because a
// flag without its value is a different argv: the provider would consume the next
// token as the value, so `-p --is-task` would read the flag as a PID.
func assertArgvCarries(t *testing.T, operation string, argv []string, flag, value string) {
	t.Helper()
	for index := 0; index+1 < len(argv); index++ {
		if argv[index] == flag && argv[index+1] == value {
			return
		}
	}
	t.Fatalf("%s does not carry %s %s, so it addresses a different row than the one the authority check accepted; argv=%v",
		operation, flag, value, argv)
}

// assertArgvHasFlag fails unless one exact flag element is present.
//
// A valueless flag is asserted by presence rather than by a flag/value pair,
// because `--is-task` takes no value: pairing it with the next token would assert
// that the following argument is the flag's value, which it is not.
func assertArgvHasFlag(t *testing.T, operation string, argv []string, flag string) {
	t.Helper()
	if !containsArgvElement(argv, flag) {
		t.Fatalf("%s does not carry %s, so the provider resolves the session stdout kind and cannot see a member agent row; argv=%v",
			operation, flag, argv)
	}
}

// containsArgvElement reports whether one exact element is present.
func containsArgvElement(argv []string, wanted string) bool {
	for _, element := range argv {
		if element == wanted {
			return true
		}
	}
	return false
}
