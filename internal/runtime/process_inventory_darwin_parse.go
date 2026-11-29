package relayruntime

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func parseDarwinPSCommLine(line string) (pid, ppid int, comm string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return 0, 0, "", false
	}
	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	if i == 0 || i >= len(trimmed) {
		return 0, 0, "", false
	}
	pidVal, err := strconv.Atoi(trimmed[:i])
	if err != nil || pidVal <= 0 {
		return 0, 0, "", false
	}
	rest := strings.TrimSpace(trimmed[i:])
	j := 0
	for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
		j++
	}
	if j == 0 {
		return 0, 0, "", false
	}
	ppidVal, _ := strconv.Atoi(rest[:j])
	commVal := strings.TrimSpace(rest[j:])
	if commVal == "" {
		return 0, 0, "", false
	}
	return pidVal, ppidVal, commVal, true
}

func isRegularFileStat(path string) bool {
	info, err := os.Stat(strings.TrimSpace(path))
	return err == nil && info.Mode().IsRegular()
}

func splitDarwinPSArgs(comm, exePath, realExe, argsLine string) []string {
	return splitDarwinPSArgsWithStat(comm, exePath, realExe, argsLine, isRegularFileStat)
}

func splitDarwinPSArgsWithStat(comm, exePath, realExe, argsLine string, regularExists func(string) bool) []string {
	if argsLine == "" {
		if comm == "" {
			return nil
		}
		return []string{comm}
	}
	prefixes := []string{exePath, realExe, comm}
	seen := map[string]bool{}
	for _, prefix := range prefixes {
		prefix = strings.TrimSpace(prefix)
		if prefix == "" || seen[prefix] {
			continue
		}
		seen[prefix] = true
		if argsLine == prefix {
			return []string{prefix}
		}
		if strings.HasPrefix(argsLine, prefix+" ") || strings.HasPrefix(argsLine, prefix+"\t") {
			rest := strings.TrimSpace(argsLine[len(prefix):])
			return append([]string{prefix}, strings.Fields(rest)...)
		}
	}
	// Fallback for argv[0] paths containing spaces when `comm` was truncated or resolved via symlink:
	// walk longest space-delimited prefix ending at an existing regular executable file.
	if regularExists != nil && strings.HasPrefix(argsLine, "/") {
		bestIdx := -1
		for i := 0; i < len(argsLine); i++ {
			if argsLine[i] == ' ' || argsLine[i] == '\t' {
				cand := argsLine[:i]
				if regularExists(cand) {
					bestIdx = i
				}
			}
		}
		if bestIdx > 0 {
			exe := argsLine[:bestIdx]
			rest := strings.TrimSpace(argsLine[bestIdx:])
			return append([]string{exe}, strings.Fields(rest)...)
		}
		if regularExists(argsLine) {
			return []string{argsLine}
		}
	}
	return strings.Fields(argsLine)
}

// parseDarwinLsofCWD parses `lsof -nP -a -d cwd -Fn -p <pids>` output into pid -> cwd.
func parseDarwinLsofCWD(raw string) map[int]string {
	result := make(map[int]string)
	currentPID := 0
	expectCWDName := false
	for _, rawLine := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			pid, err := strconv.Atoi(strings.TrimSpace(line[1:]))
			if err == nil && pid > 0 {
				currentPID = pid
			} else {
				currentPID = 0
			}
			expectCWDName = false
		case 'f':
			expectCWDName = strings.TrimSpace(line[1:]) == "cwd"
		case 'n':
			if currentPID > 0 && expectCWDName {
				cwd := strings.TrimSpace(line[1:])
				if cwd != "" && filepath.IsAbs(cwd) {
					result[currentPID] = filepath.Clean(cwd)
				}
				expectCWDName = false
			}
		}
	}
	return result
}
