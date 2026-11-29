package backendupgrade

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/codexupgrade"
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

var (
	ansiEscapePattern = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	semverBodyPattern = regexp.MustCompile(`^[vV]?([0-9]+)\.([0-9]+)(?:\.([0-9]+))?(?:[-+][0-9A-Za-z.-]+)?$`)
)

func Inspect(ctx context.Context, opts InspectOptions) Inspection {
	backend, ok := NormalizeBackend(string(opts.Backend))
	if !ok {
		return Inspection{
			Backend:  opts.Backend,
			Strategy: StrategyUnsupported,
			Problem:  fmt.Sprintf("不支持的 backend: %s", opts.Backend),
		}
	}
	env := opts.Env
	if len(env) == 0 {
		env = os.Environ()
	}
	configured := strings.TrimSpace(opts.ConfiguredBinary)
	if configured == "" && backend == BackendCodex {
		configured = config.DefaultAppConfig().Wrapper.CodexRealBinary
	}

	ins := Inspection{
		Backend:          backend,
		DisplayName:      DisplayName(backend),
		ConfiguredBinary: configured,
		Strategy:         StrategyUnsupported,
	}

	resolved, err := resolveBackendExecutable(backend, env, configured)
	if err != nil {
		ins.Problem = err.Error()
		return ins
	}
	ins.ResolvedBinary = strings.TrimSpace(resolved.Path)
	ins.RealBinary = xutil.FirstNonEmpty(strings.TrimSpace(resolved.RealPath), ins.ResolvedBinary)
	ins.Source = string(resolved.Source)
	ins.PackageRoot = inferNodePackageRoot(ins.RealBinary)
	version, versionErr := readCLIVersion(ctx, ins.ResolvedBinary, env)
	ins.CurrentVersion = version

	switch backend {
	case BackendCodex:
		codexInst := codexupgrade.Inspect(ctx, codexupgrade.InspectOptions{
			ConfiguredBinary: xutil.FirstNonEmpty(ins.ResolvedBinary, configured),
			NPMCommand:       opts.NPMCommand,
			Env:              env,
		})
		ins.CodexInstall = &codexInst
		if codexInst.BundleBacked() || wrapper.LooksLikeVSCodeBundleCodexPath(ins.ResolvedBinary) {
			ins.Strategy = StrategyVSCodeBundle
			ins.Upgradeable = false
			ins.Problem = "当前 Codex 来自 VS Code 扩展包，请通过 VS Code 更新，不在这里直接覆盖。"
			return ins
		}
		if codexInst.SourceKind == codexupgrade.SourceStandaloneNPM {
			ins.Strategy = StrategyNPMGlobal
			ins.PackageRoot = xutil.FirstNonEmpty(codexInst.PackageRoot, ins.PackageRoot)
			ins.ExtraMatchRoots = collectBackendExtraMatchRoots(backend, ins.ResolvedBinary, ins.RealBinary, ins.PackageRoot)
			ins.NPMCommand = codexInst.NPMCommand
			ins.PackageName = xutil.FirstNonEmpty(codexInst.PackageName, "@openai/codex")
			ins.CurrentVersion = xutil.FirstNonEmpty(ins.CurrentVersion, codexInst.PackageVersion)
			if strings.TrimSpace(ins.CurrentVersion) == "" && versionErr != nil {
				ins.Upgradeable = false
				ins.Problem = fmt.Sprintf("读取 Codex 当前版本失败：%v", versionErr)
				return ins
			}
			ins.Upgradeable = true
			if opts.LookupLatest {
				if latest, err := codexupgrade.LookupLatestVersion(ctx, codexupgrade.LatestVersionOptions{
					PackageName: ins.PackageName,
					Env:         env,
				}); err == nil && strings.TrimSpace(latest) != "" {
					ins.LatestVersion = strings.TrimSpace(latest)
					ins.TargetVersion = ins.LatestVersion
					ins.HasUpdate = isNewerSemver(ins.LatestVersion, ins.CurrentVersion)
				} else if err != nil {
					ins.Problem = fmt.Sprintf("查询 npm 最新版本失败：%v", err)
				}
			}
			ins.CommandSummary = fmt.Sprintf("npm install -g %s@%s", ins.PackageName, xutil.FirstNonEmpty(ins.TargetVersion, "latest"))
			return ins
		}
		ins.ExtraMatchRoots = collectBackendExtraMatchRoots(backend, ins.ResolvedBinary, ins.RealBinary, ins.PackageRoot)
		if versionErr != nil {
			ins.Upgradeable = false
			ins.Problem = fmt.Sprintf("读取 Codex 当前版本失败：%v", versionErr)
			return ins
		}
		if !supportsCodexSelfUpdate(ctx, ins.ResolvedBinary, env) {
			ins.Strategy = StrategyUnsupported
			ins.Upgradeable = false
			ins.Problem = "当前独立 Codex 二进制不支持 `codex update`，请通过其包管理器或手动更新。"
			return ins
		}
		ins.Strategy = StrategyCLISelfUpdate
		ins.Upgradeable = true
		ins.HasUpdate = true
		ins.CommandSummary = "codex update"
		return ins

	case BackendClaude:
		ins.ExtraMatchRoots = collectBackendExtraMatchRoots(backend, ins.ResolvedBinary, ins.RealBinary, ins.PackageRoot)
		if versionErr != nil {
			ins.Upgradeable = false
			ins.Problem = fmt.Sprintf("读取 Claude 当前版本失败：%v", versionErr)
			return ins
		}
		ins.Strategy = StrategyCLISelfUpdate
		ins.Upgradeable = true
		ins.HasUpdate = true
		ins.CommandSummary = "claude update"
		return ins

	case BackendOpenCode:
		ins.ExtraMatchRoots = collectBackendExtraMatchRoots(backend, ins.ResolvedBinary, ins.RealBinary, ins.PackageRoot)
		if versionErr != nil {
			ins.Upgradeable = false
			ins.Problem = fmt.Sprintf("读取 OpenCode 当前版本失败：%v", versionErr)
			return ins
		}
		ins.Strategy = StrategyCLISelfUpdate
		ins.Upgradeable = true
		ins.HasUpdate = true
		ins.CommandSummary = "opencode upgrade"
		return ins

	case BackendAntigravity:
		ins.ExtraMatchRoots = collectBackendExtraMatchRoots(backend, ins.ResolvedBinary, ins.RealBinary, ins.PackageRoot)
		if versionErr != nil {
			ins.Upgradeable = false
			ins.Problem = fmt.Sprintf("读取 Antigravity 当前版本失败：%v", versionErr)
			return ins
		}
		ins.Strategy = StrategyCLISelfUpdate
		ins.Upgradeable = true
		ins.HasUpdate = true
		ins.CommandSummary = "agy update"
		return ins
	}
	return ins
}

func resolveBackendExecutable(backend Backend, env []string, configured string) (config.ResolvedBackendBinary, error) {
	switch backend {
	case BackendCodex:
		return wrapper.ResolveNormalCodexBinaryPreviewWithEnv(env, configured)
	case BackendClaude:
		return config.ResolveClaudeBinaryWithStaleFallback(env, configured)
	case BackendOpenCode:
		return config.ResolveOpenCodeBinaryWithStaleFallback(env, configured)
	case BackendAntigravity:
		return config.ResolveAntigravityBinaryWithStaleFallback(env, configured)
	default:
		return config.ResolvedBackendBinary{}, fmt.Errorf("unsupported backend %s", backend)
	}
}

func supportsCodexSelfUpdate(ctx context.Context, binaryPath string, env []string) bool {
	binaryPath = strings.TrimSpace(binaryPath)
	if binaryPath == "" {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := execlaunch.CommandContext(probeCtx, binaryPath, "update", "--help")
	cmd.Stdin = nil
	if len(env) > 0 {
		cmd.Env = append([]string{}, env...)
	}
	prepareUpgradeProcess(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &cappedWriter{buf: &stdout, max: 2048}
	cmd.Stderr = &cappedWriter{buf: &stderr, max: 2048}
	if err := cmd.Run(); err != nil {
		return false
	}
	combined := strings.ToLower(stripANSI(stdout.String() + "\n" + stderr.String()))
	for _, needle := range []string{"unrecognized subcommand", "unknown command", "unknown subcommand", "unknown argument"} {
		if strings.Contains(combined, needle) {
			return false
		}
	}
	return true
}

func readCLIVersion(ctx context.Context, binaryPath string, env []string) (string, error) {
	binaryPath = strings.TrimSpace(binaryPath)
	if binaryPath == "" {
		return "", fmt.Errorf("empty binary path")
	}
	vCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := execlaunch.CommandContext(vCtx, binaryPath, "--version")
	cmd.Stdin = nil
	if len(env) > 0 {
		cmd.Env = append([]string{}, env...)
	}
	prepareUpgradeProcess(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &cappedWriter{buf: &stdout, max: 2048}
	cmd.Stderr = &cappedWriter{buf: &stderr, max: 2048}
	runErr := cmd.Run()
	parsed := parseVersionOutput(stdout.String() + "\n" + stderr.String())
	if runErr != nil {
		return "", runErr
	}
	if parsed == "" {
		return "", fmt.Errorf("unrecognized --version output")
	}
	return parsed, nil
}

func stripANSI(raw string) string {
	return ansiEscapePattern.ReplaceAllString(raw, "")
}

func parseVersionOutput(raw string) string {
	cleaned := stripANSI(strings.ReplaceAll(raw, "\r\n", "\n"))
	for _, line := range strings.Split(cleaned, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		for _, field := range strings.Fields(line) {
			token := strings.Trim(field, "(),[];:")
			if token == "" {
				continue
			}
			matches := semverBodyPattern.FindStringSubmatch(token)
			if len(matches) == 0 {
				continue
			}
			return strings.TrimPrefix(strings.TrimPrefix(token, "v"), "V")
		}
	}
	return ""
}

type parsedSemver struct {
	major int
	minor int
	patch int
	pre   string
}

func parseSemverParts(raw string) (parsedSemver, bool) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(raw, "v"), "V"))
	if trimmed == "" {
		return parsedSemver{}, false
	}
	if plus := strings.IndexByte(trimmed, '+'); plus >= 0 {
		trimmed = trimmed[:plus]
	}
	core := trimmed
	pre := ""
	if dash := strings.IndexByte(trimmed, '-'); dash >= 0 {
		core = trimmed[:dash]
		pre = trimmed[dash+1:]
	}
	parts := strings.Split(core, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return parsedSemver{}, false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return parsedSemver{}, false
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return parsedSemver{}, false
	}
	patch := 0
	if len(parts) == 3 {
		patch, err = strconv.Atoi(parts[2])
		if err != nil {
			return parsedSemver{}, false
		}
	}
	return parsedSemver{major: major, minor: minor, patch: patch, pre: pre}, true
}

func isNewerSemver(latest, current string) bool {
	trimmedLatest := strings.TrimSpace(latest)
	trimmedCurrent := strings.TrimSpace(current)
	if trimmedLatest == "" {
		return false
	}
	if trimmedCurrent == "" {
		return true
	}
	lVer, lOK := parseSemverParts(trimmedLatest)
	cVer, cOK := parseSemverParts(trimmedCurrent)
	if !lOK || !cOK {
		return trimmedLatest != trimmedCurrent
	}
	if lVer.major != cVer.major {
		return lVer.major > cVer.major
	}
	if lVer.minor != cVer.minor {
		return lVer.minor > cVer.minor
	}
	if lVer.patch != cVer.patch {
		return lVer.patch > cVer.patch
	}
	if cVer.pre == "" && lVer.pre == "" {
		return false
	}
	if cVer.pre != "" && lVer.pre == "" {
		return true
	}
	if cVer.pre == "" && lVer.pre != "" {
		return false
	}
	return compareSemverPrerelease(lVer.pre, cVer.pre) > 0
}

func compareSemverPrerelease(left, right string) int {
	lp := strings.Split(left, ".")
	rp := strings.Split(right, ".")
	limit := len(lp)
	if len(rp) < limit {
		limit = len(rp)
	}
	for i := 0; i < limit; i++ {
		if lp[i] == rp[i] {
			continue
		}
		li, lErr := strconv.Atoi(lp[i])
		ri, rErr := strconv.Atoi(rp[i])
		switch {
		case lErr == nil && rErr == nil:
			if li > ri {
				return 1
			}
			return -1
		case lErr == nil:
			return -1
		case rErr == nil:
			return 1
		case lp[i] > rp[i]:
			return 1
		default:
			return -1
		}
	}
	if len(lp) > len(rp) {
		return 1
	}
	if len(lp) < len(rp) {
		return -1
	}
	return 0
}

func collectBackendExtraMatchRoots(backend Backend, resolvedBinary, realBinary, pkgRoot string) []string {
	seen := make(map[string]struct{})
	var roots []string
	addRoot := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		cleaned := filepath.Clean(trimmed)
		if _, ok := seen[cleaned]; ok {
			return
		}
		seen[cleaned] = struct{}{}
		roots = append(roots, cleaned)
	}
	for _, candidate := range []string{resolvedBinary, realBinary} {
		addRoot(inferNodePackageRoot(candidate))
	}
	if pkgRoot != "" {
		addRoot(pkgRoot)
		parent := filepath.Dir(pkgRoot)
		var pattern string
		switch backend {
		case BackendCodex:
			pattern = filepath.Join(parent, "codex-*")
		case BackendOpenCode:
			pattern = filepath.Join(parent, "opencode-*")
		}
		if pattern != "" {
			if matches, err := filepath.Glob(pattern); err == nil {
				for _, m := range matches {
					addRoot(m)
				}
			}
		}
	}
	if backend == BackendClaude && realBinary != "" {
		slashLower := strings.ToLower(filepath.ToSlash(realBinary))
		if strings.Contains(slashLower, "/claude/versions/") {
			addRoot(filepath.Dir(realBinary))
		}
	}
	return roots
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
	return filepath.FromSlash(normalized[:idx+len("/node_modules/")] + strings.Join(parts[:pkgLen], "/"))
}

type cappedWriter struct {
	buf *bytes.Buffer
	max int
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	remaining := w.max - w.buf.Len()
	if remaining > 0 {
		chunk := p
		if len(chunk) > remaining {
			chunk = chunk[:remaining]
		}
		_, _ = w.buf.Write(chunk)
	}
	return len(p), nil
}
