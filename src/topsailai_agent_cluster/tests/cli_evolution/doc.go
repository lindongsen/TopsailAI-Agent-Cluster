// Package clievolution provides the isolated run-root harness for the
// mock-LLM standalone CLI testing plan.
//
// Everything the harness creates lives below .tmp/cli-evolution/<run-id>/
// inside the project folder. Child processes receive an explicit whitelist
// environment instead of os.Environ(), listeners bind 127.0.0.1 on dynamically
// allocated ports, and teardown signals only the exact process groups the
// harness started itself.
//
// The harness is S1 of .task/plan_mock_llm_cli_testing.md.
package clievolution
