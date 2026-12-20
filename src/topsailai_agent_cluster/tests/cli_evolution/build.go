package clievolution

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Binary names built once per run into the run root's bin directory. Repeating
// a scenario inside one run reuses these files; nothing is rebuilt per
// scenario, so the number of build artifacts does not grow with scenarios.
const (
	ServerBinaryName   = "agent-cluster-server"
	EndpointBinaryName = "agent-cluster-endpoint"
	CLIBinaryName      = "agent-cluster-cli"
	MockProviderName   = "agent-cluster-provider-mock"
)

// BinarySet lists the paths of the four binaries a run needs.
type BinarySet struct {
	Server   string
	Endpoint string
	CLI      string
	Mock     string
}

// BuildBinaries compiles every binary into <runRoot>/bin once. A binary that
// already exists in this run root is not rebuilt.
func BuildBinaries(run *RunRoot) (BinarySet, error) {
	binDir, err := EnsureDirectory(run.Root, run.Path("bin"))
	if err != nil {
		return BinarySet{}, err
	}
	project, err := ProjectFolder()
	if err != nil {
		return BinarySet{}, err
	}
	set := BinarySet{
		Server:   filepath.Join(binDir, ServerBinaryName),
		Endpoint: filepath.Join(binDir, EndpointBinaryName),
		CLI:      filepath.Join(binDir, CLIBinaryName),
		Mock:     filepath.Join(binDir, MockProviderName),
	}
	builds := []struct {
		output  string
		dir     string
		pkgPath string
	}{
		{set.Server, project, "./src/main/agent-cluster-server"},
		{set.Endpoint, project, "./src/main/agent-cluster-endpoint"},
		{set.CLI, project, "./src/main/agent-cluster-cli"},
		{set.Mock, filepath.Join(project, "providers", "mock"), "./src"},
	}
	for _, build := range builds {
		if _, statErr := os.Stat(build.output); statErr == nil {
			continue
		}
		if err := goBuild(build.output, build.dir, build.pkgPath); err != nil {
			return BinarySet{}, err
		}
	}
	return set, nil
}

// goBuild runs one go build in dir, writing the binary to output.
func goBuild(output, dir, pkgPath string) error {
	cmd := exec.Command("go", "build", "-tags=testhooks", "-o", output, pkgPath)
	cmd.Dir = dir
	combined, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("build %s in %s: %w\n%s", pkgPath, dir, err, strings.TrimSpace(string(combined)))
	}
	return nil
}
