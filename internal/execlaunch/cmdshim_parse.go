package execlaunch

import (
	"path/filepath"
	"strings"
)

// WindowsCmdShimResolved describes an unwrapped Windows .cmd/.bat entrypoint.
type WindowsCmdShimResolved struct {
	Executable   string
	PrefixArgs   []string
	ScriptPath   string
	EnvOverrides map[string]string
}

type parsedCmdShim struct {
	InterpreterTokens   []string
	FallbackInterpreter string
	FixedArgs           []string
	ScriptPath          string
	EnvOverrides        map[string]string
}

// ParseWindowsCmdShim parses common deterministic npm/pnpm/yarn/corepack/scoop/Electron
// Windows .cmd wrappers and extracts direct target binary + prefix arguments without
// running cmd.exe. Complex or dynamic batch scripts return ok=false.
func ParseWindowsCmdShim(cmdPath string, content []byte) (parsedCmdShim, bool) {
	cmdPath = strings.TrimSpace(cmdPath)
	if cmdPath == "" || len(content) == 0 || len(content) > 64*1024 {
		return parsedCmdShim{}, false
	}
	text := strings.TrimPrefix(string(content), "\xEF\xBB\xBF")
	cmdDir := winPathDir(cmdPath)
	baseLower := strings.ToLower(winPathBase(cmdPath))

	lines := splitCmdLines(text)
	if isOfficialNPMOrNPXShim(baseLower, text) {
		cliName := "npm-cli.js"
		if baseLower == "npx.cmd" {
			cliName = "npx-cli.js"
		}
		scriptPath := winJoinPath(cmdDir, "node_modules", "npm", "bin", cliName)
		nodeCandidate := winJoinPath(cmdDir, "node.exe")
		return parsedCmdShim{
			InterpreterTokens:   []string{nodeCandidate},
			FallbackInterpreter: "node",
			FixedArgs:           []string{scriptPath},
			ScriptPath:          scriptPath,
		}, true
	}
	if hasUnsafeDynamicBatchConstruct(lines) {
		return parsedCmdShim{}, false
	}

	envVars := map[string]string{
		"dp0": cmdDir,
	}
	envOverrides := map[string]string{}

	var progCandidate string
	var progFallback string
	var invokeTokens []string
	inElseBranch := false

parseLoop:
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || isCmdCommentLine(line) {
			continue
		}
		noAt := strings.TrimSpace(strings.TrimPrefix(line, "@"))
		upper := strings.ToUpper(noAt)
		switch {
		case strings.HasPrefix(upper, "IF EXIST "):
			// Standard cmd-shim checks sibling node.exe first and falls back to `node`.
			if strings.Contains(upper, "NODE.EXE") {
				if candidate := extractDP0Executable(noAt, cmdDir); candidate != "" {
					progCandidate = candidate
					progFallback = "node"
				}
			}
			// Handle one-line old cmd-shim: @IF EXIST "%~dp0\node.exe" ("%~dp0\node.exe" "%~dp0\...\cli.js" %*) ELSE (... node "%~dp0\...\cli.js" %*)
			if inlineTokens, ok := extractCmdShimExecFromIfExist(noAt, cmdDir); ok {
				invokeTokens = inlineTokens
				break parseLoop
			}
			inElseBranch = false
			continue
		case upper == ") ELSE (" || upper == "ELSE (" || strings.HasPrefix(upper, ") ELSE"):
			inElseBranch = true
			continue
		case upper == ")":
			inElseBranch = false
			continue
		case strings.HasPrefix(upper, "SETLOCAL") || strings.HasPrefix(upper, "ECHO ") || upper == "ECHO" || strings.HasPrefix(upper, "GOTO ") || strings.HasPrefix(upper, ":") || strings.HasPrefix(upper, "CALL ") || strings.HasPrefix(upper, "EXIT "):
			continue
		case strings.HasPrefix(upper, "SET "):
			if k, v, ok := parseSetAssignment(line, cmdDir, envVars); ok {
				if strings.EqualFold(k, "_prog") {
					if !inElseBranch || progCandidate == "" {
						progCandidate = v
					} else if strings.EqualFold(v, "node") || strings.EqualFold(v, "node.exe") {
						progFallback = v
					}
					continue
				}
				if strings.EqualFold(k, "PATHEXT") || strings.EqualFold(k, "dp0") {
					continue
				}
				if strings.HasPrefix(strings.ToUpper(k), "NODE_") || strings.EqualFold(k, "ELECTRON_RUN_AS_NODE") {
					if !strings.Contains(v, "%") {
						envOverrides[k] = v
					}
				}
			}
			continue
		}

		candidateLine := noAt
		if idx := strings.Index(strings.ToLower(candidateLine), "endlocal"); idx >= 0 {
			if amp := strings.LastIndex(candidateLine, "&"); amp >= 0 && amp+1 < len(candidateLine) {
				candidateLine = strings.TrimSpace(candidateLine[amp+1:])
			}
		}
		if hasPercentStar(candidateLine) {
			toks, ok := parseCmdInvokeTokens(candidateLine)
			if ok && len(toks) > 0 {
				invokeTokens = toks
				break parseLoop
			}
		}
	}

	if len(invokeTokens) == 0 {
		return parsedCmdShim{}, false
	}

	expanded := make([]string, 0, len(invokeTokens))
	usesProgVar := false
	for i, tok := range invokeTokens {
		if i == 0 && strings.EqualFold(tok, "%_prog%") {
			usesProgVar = true
			if progCandidate != "" {
				expanded = append(expanded, progCandidate)
			} else if progFallback != "" {
				expanded = append(expanded, progFallback)
			} else {
				expanded = append(expanded, "node")
			}
			continue
		}
		val, ok := expandDeterministicCmdVars(tok, cmdDir, envVars)
		if !ok {
			return parsedCmdShim{}, false
		}
		expanded = append(expanded, val)
	}
	if len(expanded) == 0 || expanded[0] == "" {
		return parsedCmdShim{}, false
	}

	exeTok := expanded[0]
	fallback := ""
	if usesProgVar {
		fallback = progFallback
		if fallback == "" {
			fallback = "node"
		}
	} else if strings.EqualFold(winPathBase(exeTok), "node.exe") || strings.EqualFold(exeTok, "node") {
		fallback = "node"
	}

	fixedArgs := expanded[1:]
	scriptPath := ""
	for _, arg := range fixedArgs {
		lowerArg := strings.ToLower(arg)
		if strings.HasSuffix(lowerArg, ".js") || strings.HasSuffix(lowerArg, ".mjs") || strings.HasSuffix(lowerArg, ".cjs") {
			scriptPath = arg
			break
		}
	}
	return parsedCmdShim{
		InterpreterTokens:   []string{exeTok},
		FallbackInterpreter: fallback,
		FixedArgs:           fixedArgs,
		ScriptPath:          scriptPath,
		EnvOverrides:        envOverrides,
	}, true
}

func isOfficialNPMOrNPXShim(baseLower, text string) bool {
	if baseLower != "npm.cmd" && baseLower != "npx.cmd" {
		return false
	}
	return strings.Contains(text, "npm-cli.js") || strings.Contains(text, "npx-cli.js")
}

func splitCmdLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.Split(text, "\n")
}

func isCmdCommentLine(line string) bool {
	if strings.HasPrefix(line, "::") || strings.HasPrefix(line, "@::") {
		return true
	}
	upper := strings.ToUpper(line)
	return upper == "REM" || strings.HasPrefix(upper, "REM ") || strings.HasPrefix(upper, "@REM ")
}

func hasUnsafeDynamicBatchConstruct(lines []string) bool {
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || isCmdCommentLine(line) {
			continue
		}
		upper := strings.ToUpper(line)
		if strings.Contains(upper, "DELAYEDEXPANSION") {
			return true
		}
		for _, kw := range []string{"FOR ", "SET /P", "SET /A", "FINDSTR", "SHIFT"} {
			if strings.Contains(upper, kw) {
				return true
			}
		}
		// Reject unexpected redirection/pipes outside the standard cmd-shim `endLocal & goto #_undefined_# 2>NUL || title %COMSPEC%` line.
		if (strings.Contains(line, "|") || strings.Contains(line, ">")) && !strings.Contains(upper, "#_UNDEFINED_#") {
			return true
		}
	}
	return false
}

func extractDP0Executable(line, cmdDir string) string {
	toks, ok := splitBalancedCmdTokens(line)
	if !ok {
		return ""
	}
	for _, tok := range toks {
		expanded, ok := expandDeterministicCmdVars(strings.Trim(tok, `"`), cmdDir, map[string]string{"dp0": cmdDir})
		if ok && strings.HasSuffix(strings.ToLower(expanded), "node.exe") {
			return expanded
		}
	}
	return ""
}

func extractCmdShimExecFromIfExist(line, cmdDir string) ([]string, bool) {
	open := strings.IndexByte(line, '(')
	if open < 0 {
		return nil, false
	}
	closeParen := strings.IndexByte(line[open+1:], ')')
	if closeParen < 0 {
		return nil, false
	}
	inner := strings.TrimSpace(line[open+1 : open+1+closeParen])
	if !hasPercentStar(inner) {
		return nil, false
	}
	toks, ok := parseCmdInvokeTokens(inner)
	if !ok || len(toks) == 0 {
		return nil, false
	}
	// Resolve any dp0 vars to ensure deterministic contents.
	for _, tok := range toks {
		if _, ok := expandDeterministicCmdVars(tok, cmdDir, map[string]string{"dp0": cmdDir}); !ok {
			return nil, false
		}
	}
	return toks, true
}

func parseSetAssignment(line, cmdDir string, envVars map[string]string) (key, val string, ok bool) {
	trimmed := strings.TrimSpace(line)
	trimmed = strings.TrimPrefix(trimmed, "@")
	if len(trimmed) < 4 || !strings.EqualFold(trimmed[:3], "SET") || (trimmed[3] != ' ' && trimmed[3] != '\t') {
		return "", "", false
	}
	rest := strings.TrimSpace(trimmed[4:])
	if strings.HasPrefix(rest, `"`) && strings.HasSuffix(rest, `"`) && len(rest) >= 2 {
		rest = rest[1 : len(rest)-1]
	}
	eq := strings.IndexByte(rest, '=')
	if eq <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(rest[:eq])
	rawVal := strings.TrimSpace(rest[eq+1:])
	rawVal = strings.Trim(rawVal, `"`)
	if key == "" {
		return "", "", false
	}
	if expanded, ok := expandDeterministicCmdVars(rawVal, cmdDir, envVars); ok {
		return key, expanded, true
	}
	return key, rawVal, true
}

func hasPercentStar(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasSuffix(trimmed, "%*") || strings.HasSuffix(trimmed, `"%*"`)
}

func parseCmdInvokeTokens(line string) ([]string, bool) {
	trimmed := strings.TrimSpace(line)
	trimmed = strings.TrimPrefix(trimmed, "@")
	trimmed = strings.TrimSpace(trimmed)
	if strings.HasSuffix(trimmed, `"%*"`) {
		trimmed = strings.TrimSpace(trimmed[:len(trimmed)-4])
	} else if strings.HasSuffix(trimmed, "%*") {
		trimmed = strings.TrimSpace(trimmed[:len(trimmed)-2])
	} else {
		return nil, false
	}
	if trimmed == "" {
		return nil, false
	}
	return splitBalancedCmdTokens(trimmed)
}

func splitBalancedCmdTokens(s string) ([]string, bool) {
	var tokens []string
	var cur strings.Builder
	inQuote := false
	hasToken := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '"' {
			inQuote = !inQuote
			hasToken = true
			continue
		}
		if !inQuote && (ch == ' ' || ch == '\t') {
			if hasToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				hasToken = false
			}
			continue
		}
		cur.WriteByte(ch)
		hasToken = true
	}
	if inQuote {
		return nil, false
	}
	if hasToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, true
}

func expandDeterministicCmdVars(raw, cmdDir string, envVars map[string]string) (string, bool) {
	val := raw
	for _, repl := range []struct{ from, to string }{
		{`%~dp0\`, cmdDir + string(winSeparator(cmdDir))},
		{`%~dp0/`, cmdDir + string(winSeparator(cmdDir))},
		{`%~dp0`, cmdDir + string(winSeparator(cmdDir))},
		{`%dp0%\`, cmdDir + string(winSeparator(cmdDir))},
		{`%dp0%/`, cmdDir + string(winSeparator(cmdDir))},
		{`%dp0%`, cmdDir},
	} {
		val = replaceFoldPrefixOrExact(val, repl.from, repl.to)
	}
	for k, v := range envVars {
		val = replaceCaseInsensitivePercentVar(val, k, v)
	}
	if strings.Contains(val, "%") {
		return "", false
	}
	return normalizeJoinedCmdPath(val, cmdDir), true
}

func replaceFoldPrefixOrExact(s, pattern, repl string) string {
	lowerS := strings.ToLower(s)
	lowerPat := strings.ToLower(pattern)
	for {
		idx := strings.Index(lowerS, lowerPat)
		if idx < 0 {
			return s
		}
		s = s[:idx] + repl + s[idx+len(pattern):]
		lowerS = strings.ToLower(s)
	}
}

func replaceCaseInsensitivePercentVar(s, key, val string) string {
	return replaceFoldPrefixOrExact(s, "%"+key+"%", val)
}

func winSeparator(path string) byte {
	if strings.Contains(path, "\\") {
		return '\\'
	}
	if strings.Contains(path, "/") {
		return '/'
	}
	return filepath.Separator
}

func winPathDir(path string) string {
	norm := strings.ReplaceAll(path, "\\", "/")
	dir := filepath.ToSlash(filepath.Dir(norm))
	if strings.Contains(path, "\\") {
		return strings.ReplaceAll(dir, "/", "\\")
	}
	return dir
}

func winPathBase(path string) string {
	idx := strings.LastIndexAny(path, `/\`)
	if idx >= 0 {
		return path[idx+1:]
	}
	return path
}

func winJoinPath(base string, elems ...string) string {
	sep := string(winSeparator(base))
	all := make([]string, 0, len(elems)+1)
	all = append(all, strings.TrimRight(base, `/\`))
	for _, el := range elems {
		trimmed := strings.Trim(el, `/\`)
		if trimmed != "" {
			all = append(all, trimmed)
		}
	}
	return strings.Join(all, sep)
}

func normalizeJoinedCmdPath(val, cmdDir string) string {
	sep := winSeparator(cmdDir)
	if !strings.Contains(val, `/`) && !strings.Contains(val, `\`) {
		return val
	}
	// Preserve Windows drive or UNC prefix while cleaning redundant `..` / `.` segments.
	if strings.HasPrefix(val, `\\`) || (len(val) >= 2 && val[1] == ':') || strings.HasPrefix(val, `/`) {
		slash := strings.ReplaceAll(val, `\`, `/`)
		cleaned := filepath.ToSlash(filepath.Clean(slash))
		if strings.HasPrefix(val, `\\`) && !strings.HasPrefix(cleaned, "//") {
			cleaned = "/" + cleaned
		}
		if sep == '\\' {
			return strings.ReplaceAll(cleaned, "/", `\`)
		}
		return cleaned
	}
	return val
}
