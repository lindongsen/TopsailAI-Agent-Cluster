package clievolution

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// RunsDirName is the directory the harness owns below the project's .tmp.
const RunsDirName = "cli-evolution"

var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// RunRoot is one isolated run directory. Every writable path the harness
// creates is below Root.
type RunRoot struct {
	ID   string
	Root string
}

// layout lists the directory structure the plan requires for one run.
func layoutPaths(root string) []string {
	return []string{
		filepath.Join(root, "bin"),
		filepath.Join(root, "project", ".topsailai"),
		filepath.Join(root, "home"),
		filepath.Join(root, "topsailai-home"),
		filepath.Join(root, "config"),
		filepath.Join(root, "certs"),
		filepath.Join(root, "data", "server"),
		filepath.Join(root, "data", "endpoint"),
		filepath.Join(root, "logs"),
		filepath.Join(root, "tmp"),
		filepath.Join(root, "evidence"),
	}
}

// ProjectFolder resolves the project directory by walking up from this source
// file until a go.mod declares the expected module.
func ProjectFolder() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", fmt.Errorf("locate harness source file")
	}
	dir := filepath.Dir(file)
	for {
		mod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil && strings.Contains(string(mod), "module topsailai_agent_cluster") {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod for module topsailai_agent_cluster not found")
		}
		dir = parent
	}
}

// RepoRoot resolves the repository root by walking up from the project folder
// until a .git entry is found.
func RepoRoot() (string, error) {
	project, err := ProjectFolder()
	if err != nil {
		return "", err
	}
	dir := project
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf(".git not found above %s", project)
		}
		dir = parent
	}
}

// RunsBase returns the directory that holds every run root.
func RunsBase() (string, error) {
	project, err := ProjectFolder()
	if err != nil {
		return "", err
	}
	return filepath.Join(project, ".tmp", RunsDirName), nil
}

// CreateRunRoot validates id, creates the run root layout and refuses reuse.
func CreateRunRoot(id string) (*RunRoot, error) {
	if !runIDPattern.MatchString(id) {
		return nil, fmt.Errorf("invalid run id %q: must match %s", id, runIDPattern)
	}
	base, err := RunsBase()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(base, id)
	if _, err := os.Stat(root); err == nil {
		return nil, fmt.Errorf("run id %q already exists at %s: refusing to reuse", id, root)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("inspect run root %s: %w", root, err)
	}
	if _, err := ResolveInside(base, root); err != nil {
		return nil, fmt.Errorf("run root escapes runs base: %w", err)
	}
	for _, dir := range layoutPaths(root) {
		if _, err := ResolveInside(root, dir); err != nil {
			return nil, fmt.Errorf("layout path escapes run root: %w", err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create run directory %s: %w", dir, err)
		}
	}
	return &RunRoot{ID: id, Root: root}, nil
}

// Path returns one of the standard paths below the run root.
func (r *RunRoot) Path(elem ...string) string {
	parts := append([]string{r.Root}, elem...)
	return filepath.Join(parts...)
}

// Within reports whether path resolves inside root.
func Within(root, path string) bool {
	absRoot, err := resolveExistingPrefix(root)
	if err != nil {
		absRoot = filepath.Clean(root)
	}
	abs, err := resolveExistingPrefix(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	if abs == absRoot {
		return true
	}
	return strings.HasPrefix(abs, absRoot+string(filepath.Separator))
}

// ResolveInside resolves path and refuses a destination outside root.
func ResolveInside(root, path string) (string, error) {
	abs, err := resolveExistingPrefix(path)
	if err != nil {
		return "", err
	}
	if !Within(root, abs) {
		return "", fmt.Errorf("path %s resolves to %s outside %s", path, abs, root)
	}
	return abs, nil
}

// resolveExistingPrefix resolves symlinks on the longest existing prefix of
// path and rejoins the non-existent remainder, so a not-yet-created file can
// still be checked for escape.
func resolveExistingPrefix(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	existing := abs
	var remainder []string
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return filepath.Clean(abs), nil
		}
		remainder = append([]string{filepath.Base(existing)}, remainder...)
		existing = parent
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		resolved = existing
	}
	parts := append([]string{resolved}, remainder...)
	return filepath.Clean(filepath.Join(parts...)), nil
}

// SweepResult reports what a retention sweep removed.
type SweepResult struct {
	Removed []string
	Bytes   int64
}

// SweepRuns removes run roots below base that are older than maxAge, then
// removes the oldest remaining roots until the total size is at most maxBytes.
// Every removal is logged through logf. The active run (excludeID) is never
// removed. base must be named RunsDirName so a mispointed call cannot delete an
// unrelated tree.
func SweepRuns(base string, maxAge time.Duration, maxBytes int64, excludeID string, logf func(format string, args ...any)) (SweepResult, error) {
	result := SweepResult{}
	if filepath.Base(filepath.Clean(base)) != RunsDirName {
		return result, fmt.Errorf("refusing to sweep %s: base must be named %s", base, RunsDirName)
	}
	entries, err := os.ReadDir(base)
	if os.IsNotExist(err) {
		return result, nil
	}
	if err != nil {
		return result, fmt.Errorf("list run roots: %w", err)
	}
	type candidate struct {
		name string
		path string
		mod  time.Time
		size int64
	}
	var candidates []candidate
	var total int64
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == excludeID {
			continue
		}
		path := filepath.Join(base, entry.Name())
		if !Within(base, path) {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		size, sizeErr := dirBytes(path)
		if sizeErr != nil {
			continue
		}
		candidates = append(candidates, candidate{name: entry.Name(), path: path, mod: info.ModTime(), size: size})
		total += size
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].mod.Before(candidates[j].mod) })
	now := time.Now()
	for len(candidates) > 0 {
		c := candidates[0]
		expired := maxAge > 0 && now.Sub(c.mod) > maxAge
		overQuota := maxBytes > 0 && total > maxBytes
		if !expired && !overQuota {
			break
		}
		if err := removeRunRoot(c.path, logf); err != nil {
			return result, err
		}
		result.Removed = append(result.Removed, c.path)
		result.Bytes += c.size
		total -= c.size
		candidates = candidates[1:]
	}
	return result, nil
}

// removeRunRoot deletes one run root and logs the deletion with its readable
// size, because every deletion the harness performs must be observable.
func removeRunRoot(path string, logf func(format string, args ...any)) error {
	size, err := dirBytes(path)
	if err != nil {
		size = 0
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("remove run root %s: %w", path, err)
	}
	if logf != nil {
		logf("removed run root %s (%d bytes)", path, size)
	}
	return nil
}

// dirBytes sums the sizes of regular files below dir.
func dirBytes(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type().IsRegular() {
			info, infoErr := entry.Info()
			if infoErr != nil {
				return infoErr
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}
