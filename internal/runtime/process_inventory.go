package relayruntime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/pathcompare"
)

// ErrProcessPIDReused indicates that a target PID no longer matches the recorded
// process start time, so termination is refused to prevent killing an unrelated process.
var ErrProcessPIDReused = errors.New("process start time changed; refusing to terminate reused PID")

type HostProcess struct {
	PID       int       `json:"pid"`
	PPID      int       `json:"ppid,omitempty"`
	StartTime time.Time `json:"startTime,omitempty"`
	ExePath   string    `json:"exePath,omitempty"`
	RealExe   string    `json:"realExe,omitempty"`
	Args      []string  `json:"-"`
	CmdLine   string    `json:"cmdLine,omitempty"`
	CWD       string    `json:"cwd,omitempty"`
}

type ProcessTarget struct {
	PID       int       `json:"pid"`
	StartTime time.Time `json:"startTime,omitempty"`
}

type BackendProcessMatchOptions struct {
	Backend        string
	ResolvedBinary string
	RealBinary     string
	PackageRoot    string
	ExcludePIDs    map[int]bool
}

// ListCurrentUserProcesses enumerates processes owned by the current OS user.
func ListCurrentUserProcesses() ([]HostProcess, error) {
	return listCurrentUserProcesses()
}

// ExpandProcessTreePIDs returns all root PIDs and every descendant reachable
// through PPID links in procs.
func ExpandProcessTreePIDs(procs []HostProcess, roots []int) map[int]bool {
	children := make(map[int][]int, len(procs))
	for _, proc := range procs {
		if proc.PID > 0 && proc.PPID > 0 {
			children[proc.PPID] = append(children[proc.PPID], proc.PID)
		}
	}
	excluded := make(map[int]bool, len(roots)*2)
	queue := make([]int, 0, len(roots))
	for _, root := range roots {
		if root > 0 && !excluded[root] {
			excluded[root] = true
			queue = append(queue, root)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, child := range children[cur] {
			if child > 0 && !excluded[child] {
				excluded[child] = true
				queue = append(queue, child)
			}
		}
	}
	return excluded
}

// MatchBackendExternalProcesses finds running same-user host processes belonging
// to the specified backend binary/package while excluding daemon-owned process trees.
func MatchBackendExternalProcesses(procs []HostProcess, opts BackendProcessMatchOptions) []HostProcess {
	resolvedBin := canonicalInventoryPath(opts.ResolvedBinary)
	realBin := canonicalInventoryPath(opts.RealBinary)
	pkgRoot := canonicalInventoryPath(opts.PackageRoot)
	if pkgRoot == "" {
		pkgRoot = firstNonEmptyString(
			inferNodePackageRoot(realBin),
			inferNodePackageRoot(resolvedBin),
		)
	}
	if resolvedBin == "" && realBin == "" && pkgRoot == "" {
		return nil
	}
	selfPID := os.Getpid()
	matches := make([]HostProcess, 0, 8)
	for _, proc := range procs {
		if proc.PID <= 0 || proc.PID == selfPID || opts.ExcludePIDs[proc.PID] {
			continue
		}
		if isCodexRemoteExecutable(proc) {
			continue
		}
		if !hostProcessMatchesBackend(proc, resolvedBin, realBin, pkgRoot) {
			continue
		}
		if strings.TrimSpace(proc.CmdLine) == "" {
			if len(proc.Args) > 0 {
				proc.CmdLine = truncateCmdLine(strings.Join(proc.Args, " "), 240)
			} else if strings.TrimSpace(proc.ExePath) != "" {
				proc.CmdLine = truncateCmdLine(proc.ExePath, 240)
			}
		} else {
			proc.CmdLine = truncateCmdLine(proc.CmdLine, 240)
		}
		matches = append(matches, proc)
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].PID < matches[j].PID })
	return matches
}

// TerminateVerifiedProcess terminates target after verifying PID start time
// matches target.StartTime (preventing accidental kill of a reused PID).
func TerminateVerifiedProcess(target ProcessTarget, grace time.Duration) error {
	if target.PID <= 0 {
		return nil
	}
	if !processAlive(target.PID) {
		return nil
	}
	if !target.StartTime.IsZero() {
		actual, ok := processStartTime(target.PID)
		if !ok {
			if !processAlive(target.PID) {
				return nil
			}
			return fmt.Errorf("%w: pid=%d start time unavailable while process alive", ErrProcessPIDReused, target.PID)
		}
		diff := actual.Sub(target.StartTime)
		if diff < 0 {
			diff = -diff
		}
		if diff > 2*time.Second {
			return fmt.Errorf("%w: pid=%d expected=%s actual=%s", ErrProcessPIDReused, target.PID, target.StartTime.UTC().Format(time.RFC3339Nano), actual.UTC().Format(time.RFC3339Nano))
		}
	}
	return TerminateProcess(target.PID, grace)
}

func hostProcessMatchesBackend(proc HostProcess, resolvedBin, realBin, pkgRoot string) bool {
	exeClean := cleanInventoryPath(proc.ExePath)
	realClean := canonicalInventoryPath(firstNonEmptyString(proc.RealExe, proc.ExePath))
	for _, candidate := range []string{exeClean, realClean} {
		if candidate == "" {
			continue
		}
		if sameInventoryPath(candidate, resolvedBin) || sameInventoryPath(candidate, realBin) {
			return true
		}
		if pkgRoot != "" && pathWithinInventoryRoot(candidate, pkgRoot) {
			return true
		}
	}
	if isJSRuntimeExecutable(firstNonEmptyString(realClean, exeClean)) {
		for _, arg := range proc.Args {
			argClean := canonicalInventoryPath(arg)
			if argClean == "" {
				continue
			}
			if sameInventoryPath(argClean, resolvedBin) || sameInventoryPath(argClean, realBin) {
				return true
			}
			if pkgRoot != "" && pathWithinInventoryRoot(argClean, pkgRoot) {
				return true
			}
		}
	}
	return false
}

func isCodexRemoteExecutable(proc HostProcess) bool {
	for _, p := range []string{proc.ExePath, proc.RealExe} {
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(strings.TrimSpace(p)), ".exe"))
		if base == "codex-remote" {
			return true
		}
	}
	return false
}

func isJSRuntimeExecutable(path string) bool {
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(strings.TrimSpace(path)), ".exe"))
	switch base {
	case "node", "nodejs", "bun", "deno":
		return true
	default:
		return false
	}
}

func inferNodePackageRoot(path string) string {
	cleaned := filepath.Clean(strings.TrimSpace(path))
	if cleaned == "" || cleaned == "." {
		return ""
	}
	normalized := filepath.ToSlash(cleaned)
	lower := strings.ToLower(normalized)
	idx := strings.LastIndex(lower, "/node_modules/")
	if idx < 0 {
		return ""
	}
	after := normalized[idx+len("/node_modules/"):]
	parts := strings.Split(after, "/")
	if len(parts) == 0 || parts[0] == "" {
		return ""
	}
	pkgLen := 1
	if strings.HasPrefix(parts[0], "@") && len(parts) >= 2 && parts[1] != "" {
		pkgLen = 2
	}
	prefix := normalized[:idx+len("/node_modules/")] + strings.Join(parts[:pkgLen], "/")
	return filepath.FromSlash(prefix)
}

func canonicalInventoryPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	cleaned := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && strings.TrimSpace(resolved) != "" {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func cleanInventoryPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}

func sameInventoryPath(left, right string) bool {
	if strings.TrimSpace(left) == "" || strings.TrimSpace(right) == "" {
		return false
	}
	return pathcompare.SameCleanPlatformPath(cleanInventoryPath(left), cleanInventoryPath(right))
}

func pathWithinInventoryRoot(path, root string) bool {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(root) == "" {
		return false
	}
	rel, err := filepath.Rel(cleanInventoryPath(root), cleanInventoryPath(path))
	if err != nil {
		return false
	}
	rel = filepath.Clean(rel)
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func truncateCmdLine(raw string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || maxRunes <= 0 {
		return ""
	}
	runes := []rune(trimmed)
	if len(runes) <= maxRunes {
		return trimmed
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
