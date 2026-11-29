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
	Backend         string
	ResolvedBinary  string
	RealBinary      string
	PackageRoot     string
	ExtraMatchRoots []string
	ExcludePIDs     map[int]bool
}

// ListCurrentUserProcesses enumerates processes owned by the current OS user.
func ListCurrentUserProcesses() ([]HostProcess, error) {
	return listCurrentUserProcesses()
}

// ExpandProcessTreePIDs returns all root PIDs and every descendant reachable
// through PPID links in procs, rejecting child links whose start time precedes
// the parent's start time (indicating PID reuse).
func ExpandProcessTreePIDs(procs []HostProcess, roots []int) map[int]bool {
	children := make(map[int][]int, len(procs))
	byPID := make(map[int]HostProcess, len(procs))
	for _, proc := range procs {
		if proc.PID <= 0 {
			continue
		}
		byPID[proc.PID] = proc
		if proc.PPID > 0 {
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
		parentProc, hasParent := byPID[cur]
		for _, child := range children[cur] {
			if child <= 0 || excluded[child] {
				continue
			}
			if childProc, hasChild := byPID[child]; hasParent && hasChild && !parentProc.StartTime.IsZero() && !childProc.StartTime.IsZero() {
				if childProc.StartTime.Before(parentProc.StartTime.Add(-2 * time.Second)) {
					continue
				}
			}
			excluded[child] = true
			queue = append(queue, child)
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
	matchRoots := collectCanonicalInventoryRoots(pkgRoot, opts.ExtraMatchRoots)
	if resolvedBin == "" && realBin == "" && len(matchRoots) == 0 {
		return nil
	}
	selfPID := os.Getpid()
	selfPath, _ := os.Executable()
	selfExe := cleanInventoryPath(selfPath)
	selfReal := canonicalInventoryPath(selfPath)
	matches := make([]HostProcess, 0, 8)
	for _, proc := range procs {
		if proc.PID <= 0 || proc.PID == selfPID || opts.ExcludePIDs[proc.PID] {
			continue
		}
		if isCodexRemoteExecutable(proc, selfExe, selfReal) {
			continue
		}
		if !hostProcessMatchesBackend(proc, resolvedBin, realBin, matchRoots) {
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
	sortMatchedExternalProcessesPostOrder(matches)
	return matches
}

// TerminateVerifiedProcess terminates target after verifying PID start time
// matches target.StartTime (preventing accidental kill of a reused PID).
func TerminateVerifiedProcess(target ProcessTarget, grace time.Duration) error {
	if target.PID <= 0 {
		return nil
	}
	if target.StartTime.IsZero() {
		if !processAlive(target.PID) {
			return nil
		}
		return fmt.Errorf("%w: pid=%d missing recorded start time", ErrProcessPIDReused, target.PID)
	}
	if grace <= 0 {
		grace = 5 * time.Second
	}
	return terminateVerifiedProcess(target, grace)
}

func collectCanonicalInventoryRoots(primary string, extras []string) []string {
	roots := make([]string, 0, 1+len(extras))
	addRoot := func(raw string) {
		canon := canonicalInventoryPath(raw)
		if canon == "" {
			return
		}
		for _, existing := range roots {
			if sameInventoryPath(existing, canon) {
				return
			}
		}
		roots = append(roots, canon)
	}
	addRoot(primary)
	for _, extra := range extras {
		addRoot(extra)
	}
	return roots
}

func sortMatchedExternalProcessesPostOrder(matches []HostProcess) {
	if len(matches) <= 1 {
		return
	}
	byPID := make(map[int]HostProcess, len(matches))
	for _, proc := range matches {
		byPID[proc.PID] = proc
	}
	depths := make(map[int]int, len(matches))
	visiting := make(map[int]bool, len(matches))
	var depthOf func(int) int
	depthOf = func(pid int) int {
		if d, ok := depths[pid]; ok {
			return d
		}
		if visiting[pid] {
			return 0
		}
		visiting[pid] = true
		defer delete(visiting, pid)
		proc, ok := byPID[pid]
		if !ok || proc.PPID <= 0 || proc.PPID == proc.PID {
			depths[pid] = 0
			return 0
		}
		parent, hasParent := byPID[proc.PPID]
		if !hasParent {
			depths[pid] = 0
			return 0
		}
		if !parent.StartTime.IsZero() && !proc.StartTime.IsZero() && proc.StartTime.Before(parent.StartTime.Add(-2*time.Second)) {
			depths[pid] = 0
			return 0
		}
		d := depthOf(proc.PPID) + 1
		depths[pid] = d
		return d
	}
	for _, proc := range matches {
		depthOf(proc.PID)
	}
	sort.Slice(matches, func(i, j int) bool {
		di, dj := depths[matches[i].PID], depths[matches[j].PID]
		if di != dj {
			return di > dj
		}
		return matches[i].PID > matches[j].PID
	})
}

func hostProcessMatchesBackend(proc HostProcess, resolvedBin, realBin string, matchRoots []string) bool {
	exeClean := cleanInventoryPath(proc.ExePath)
	realClean := canonicalInventoryPath(firstNonEmptyString(proc.RealExe, proc.ExePath))
	for _, candidate := range []string{exeClean, realClean} {
		if pathMatchesBackendTarget(candidate, resolvedBin, realBin, matchRoots) {
			return true
		}
	}
	runtimePath := firstNonEmptyString(realClean, exeClean)
	if isJSRuntimeExecutable(runtimePath) {
		entry := extractJSRuntimeEntrypoint(runtimePath, proc.Args)
		if entry != "" {
			if !filepath.IsAbs(entry) && strings.TrimSpace(proc.CWD) != "" && filepath.IsAbs(proc.CWD) {
				entry = filepath.Join(proc.CWD, entry)
			}
			entryClean := canonicalInventoryPath(entry)
			if pathMatchesBackendTarget(entryClean, resolvedBin, realBin, matchRoots) {
				return true
			}
		}
	}
	return false
}

func pathMatchesBackendTarget(candidate, resolvedBin, realBin string, matchRoots []string) bool {
	if candidate == "" {
		return false
	}
	if sameInventoryPath(candidate, resolvedBin) || sameInventoryPath(candidate, realBin) {
		return true
	}
	for _, root := range matchRoots {
		if root != "" && pathWithinInventoryRoot(candidate, root) {
			return true
		}
	}
	return false
}

func extractJSRuntimeEntrypoint(runtimePath string, args []string) string {
	if len(args) < 2 {
		return ""
	}
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(strings.TrimSpace(runtimePath)), ".exe"))
	allowSubcommand := base == "deno" || base == "bun"
	expectValue := false
	for i := 1; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		if arg == "" {
			continue
		}
		if expectValue {
			expectValue = false
			continue
		}
		if arg == "--" {
			if i+1 < len(args) {
				return strings.TrimSpace(args[i+1])
			}
			return ""
		}
		if arg == "-" {
			return ""
		}
		if strings.HasPrefix(arg, "-") {
			if isJSInlineEvalFlag(arg) {
				return ""
			}
			if !strings.Contains(arg, "=") && isJSValueTakingFlag(arg) {
				expectValue = true
			}
			continue
		}
		if allowSubcommand {
			allowSubcommand = false
			if arg == "run" || arg == "exec" || arg == "eval" {
				if arg == "eval" {
					return ""
				}
				continue
			}
		}
		return arg
	}
	return ""
}

func isJSInlineEvalFlag(arg string) bool {
	switch arg {
	case "-e", "--eval", "-p", "--print", "-c", "--check":
		return true
	default:
		return strings.HasPrefix(arg, "--eval=") || strings.HasPrefix(arg, "--print=")
	}
}

func isJSValueTakingFlag(arg string) bool {
	switch arg {
	case "-r", "--require", "--import", "--loader", "-C", "--conditions",
		"--env-file", "--max-old-space-size", "--inspect", "--inspect-brk",
		"--title", "--watch-path", "--config", "--preload", "--input-type",
		"--experimental-loader", "--heapsnapshot-signal", "--diagnostic-dir":
		return true
	default:
		return false
	}
}

func isCodexRemoteExecutable(proc HostProcess, selfExe, selfReal string) bool {
	for _, p := range []string{proc.ExePath, proc.RealExe} {
		cleaned := cleanInventoryPath(p)
		if cleaned != "" && (sameInventoryPath(cleaned, selfExe) || sameInventoryPath(cleaned, selfReal)) {
			return true
		}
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
