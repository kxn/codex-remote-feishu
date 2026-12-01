package backendupgrade

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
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
	if ins.PackageRoot == "" && strings.EqualFold(filepath.Ext(ins.ResolvedBinary), ".cmd") {
		if unwrapped, ok := execlaunch.ResolveWindowsCmdShimTarget(ins.ResolvedBinary, env); ok && unwrapped.ScriptPath != "" {
			ins.PackageRoot = inferNodePackageRoot(unwrapped.ScriptPath)
		}
	}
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
		if problem, summary, managed := detectPackageManagedBackendInstall(backend, ins.ResolvedBinary, ins.RealBinary); managed {
			ins.Strategy = StrategyUnsupported
			ins.Upgradeable = false
			ins.Problem = problem
			ins.CommandSummary = summary
			return ins
		}
		if !supportsCLISelfUpdateSubcommand(ctx, ins.ResolvedBinary, env, "update") {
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
		if problem, summary, managed := detectPackageManagedBackendInstall(backend, ins.ResolvedBinary, ins.RealBinary); managed {
			ins.Strategy = StrategyUnsupported
			ins.Upgradeable = false
			ins.Problem = problem
			ins.CommandSummary = summary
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
		if problem, summary, managed := detectPackageManagedBackendInstall(backend, ins.ResolvedBinary, ins.RealBinary); managed {
			ins.Strategy = StrategyUnsupported
			ins.Upgradeable = false
			ins.Problem = problem
			ins.CommandSummary = summary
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
		if problem, summary, managed := detectPackageManagedBackendInstall(backend, ins.ResolvedBinary, ins.RealBinary); managed {
			ins.Strategy = StrategyUnsupported
			ins.Upgradeable = false
			ins.Problem = problem
			ins.CommandSummary = summary
			return ins
		}
		if !supportsCLISelfUpdateSubcommand(ctx, ins.ResolvedBinary, env, "update") {
			ins.Strategy = StrategyUnsupported
			ins.Upgradeable = false
			ins.Problem = "当前 Antigravity (agy) 二进制不支持 `agy update`，请通过桌面应用或包管理器更新。"
			return ins
		}
		ins.Strategy = StrategyCLISelfUpdate
		ins.Upgradeable = true
		ins.HasUpdate = true
		ins.CommandSummary = "agy update"
		return ins

	case BackendDeepSeek:
		ins.ExtraMatchRoots = collectBackendExtraMatchRoots(backend, ins.ResolvedBinary, ins.RealBinary, ins.PackageRoot)
		if ins.PackageRoot != "" || strings.Contains(strings.ToLower(filepath.ToSlash(ins.RealBinary)), "/@deepseek-ai/dsh/") {
			ins.Strategy = StrategyNPMGlobal
			ins.PackageName = "@deepseek-ai/dsh"
			ins.NPMCommand = xutil.FirstNonEmpty(strings.TrimSpace(opts.NPMCommand), "npm")
			if ins.ResolvedBinary != "" && strings.TrimSpace(opts.NPMCommand) == "" {
				binDir := filepath.Dir(ins.ResolvedBinary)
				candidates := []string{"npm"}
				if runtime.GOOS == "windows" {
					candidates = []string{"npm.cmd", "npm.exe", "npm"}
				}
				for _, name := range candidates {
					siblingNPM := filepath.Join(binDir, name)
					if _, statErr := os.Stat(siblingNPM); statErr == nil {
						ins.NPMCommand = siblingNPM
						break
					}
				}
			}
			if strings.TrimSpace(ins.CurrentVersion) == "" && versionErr != nil {
				ins.Upgradeable = false
				ins.Problem = fmt.Sprintf("读取 DeepSeek Harness 当前版本失败：%v", versionErr)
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
		if versionErr != nil {
			ins.Upgradeable = false
			ins.Problem = fmt.Sprintf("读取 DeepSeek Harness 当前版本失败：%v", versionErr)
			return ins
		}
		if problem, summary, managed := detectPackageManagedBackendInstall(backend, ins.ResolvedBinary, ins.RealBinary); managed {
			ins.Strategy = StrategyUnsupported
			ins.Upgradeable = false
			ins.Problem = problem
			ins.CommandSummary = summary
			return ins
		}
		ins.Strategy = StrategyUnsupported
		ins.Upgradeable = false
		ins.Problem = "当前 DeepSeek Harness (dsh) 未通过可识别的全局 npm 安装，请手动执行 `npm install -g @deepseek-ai/dsh@latest` 更新。"
		ins.CommandSummary = "npm install -g @deepseek-ai/dsh@latest"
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
	case BackendDeepSeek:
		return config.ResolveDeepSeekBinaryWithStaleFallback(env, configured)
	default:
		return config.ResolvedBackendBinary{}, fmt.Errorf("unsupported backend %s", backend)
	}
}

func supportsCodexSelfUpdate(ctx context.Context, binaryPath string, env []string) bool {
	return supportsCLISelfUpdateSubcommand(ctx, binaryPath, env, "update")
}

func supportsCLISelfUpdateSubcommand(ctx context.Context, binaryPath string, env []string, subcommand string) bool {
	binaryPath = strings.TrimSpace(binaryPath)
	subcommand = strings.TrimSpace(subcommand)
	if binaryPath == "" || subcommand == "" {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := execlaunch.CommandContextWithEnv(probeCtx, binaryPath, env, subcommand, "--help")
	cmd.Stdin = nil
	prepareUpgradeProcess(cmd)
	stdout := xutil.NewLimitedUTF8Buffer(2048)
	stderr := xutil.NewLimitedUTF8Buffer(2048)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return false
	}
	combined := strings.ToLower(stripANSI(stdout.String() + "\n" + stderr.String()))
	for _, needle := range []string{"unrecognized subcommand", "unknown command", "unknown subcommand", "unknown argument", "unknown option"} {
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
	cmd := execlaunch.CommandContextWithEnv(vCtx, binaryPath, env, "--version")
	cmd.Stdin = nil
	prepareUpgradeProcess(cmd)
	stdout := xutil.NewLimitedUTF8Buffer(2048)
	stderr := xutil.NewLimitedUTF8Buffer(2048)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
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

func isNewerSemver(latest, current string) bool {
	return xutil.IsNewerSemver(latest, current)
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

func detectPackageManagedBackendInstall(backend Backend, resolvedBinary, realBinary string) (problem, summary string, ok bool) {
	for _, raw := range []string{resolvedBinary, realBinary} {
		cleaned := filepath.Clean(strings.TrimSpace(raw))
		if cleaned == "" || cleaned == "." {
			continue
		}
		parts := strings.Split(filepath.ToSlash(cleaned), "/")
		for i, seg := range parts {
			switch strings.ToLower(seg) {
			case "cellar":
				if i+1 < len(parts) && parts[i+1] != "" {
					formula := parts[i+1]
					return fmt.Sprintf("当前 %s 通过 Homebrew 安装，请在终端执行 `brew upgrade %s`。", DisplayName(backend), formula),
						"brew upgrade " + formula,
						true
				}
			case "caskroom":
				if i+1 < len(parts) && parts[i+1] != "" {
					cask := parts[i+1]
					return fmt.Sprintf("当前 %s 通过 Homebrew Cask 安装，请在终端执行 `brew upgrade --cask %s`。", DisplayName(backend), cask),
						"brew upgrade --cask " + cask,
						true
				}
			}
		}
		lowerSlash := strings.ToLower(filepath.ToSlash(cleaned))
		if backend == BackendAntigravity && strings.Contains(lowerSlash, ".app/contents/") {
			return "当前 Antigravity CLI 来自桌面应用（.app）捆绑目录，请通过 Antigravity 应用或 Homebrew Cask 更新。",
				"brew upgrade --cask antigravity",
				true
		}
	}
	return "", "", false
}

func inferNodePackageRoot(path string) string {
	cleaned := filepath.Clean(strings.TrimSpace(path))
	if cleaned == "" || cleaned == "." {
		return ""
	}
	normalized := filepath.ToSlash(cleaned)
	parts := strings.Split(normalized, "/")
	nodeModsIdx := -1
	for i := len(parts) - 1; i >= 0; i-- {
		if strings.EqualFold(parts[i], "node_modules") {
			nodeModsIdx = i
			break
		}
	}
	if nodeModsIdx < 0 || nodeModsIdx+1 >= len(parts) || parts[nodeModsIdx+1] == "" {
		return ""
	}
	pkgLen := 1
	if strings.HasPrefix(parts[nodeModsIdx+1], "@") && nodeModsIdx+2 < len(parts) && parts[nodeModsIdx+2] != "" {
		pkgLen = 2
	}
	return filepath.FromSlash(strings.Join(parts[:nodeModsIdx+1+pkgLen], "/"))
}
