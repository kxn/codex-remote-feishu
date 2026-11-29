package backendupgrade

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/codexupgrade"
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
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
	ins.CurrentVersion = readCLIVersion(ctx, ins.ResolvedBinary, env)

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
			ins.NPMCommand = codexInst.NPMCommand
			ins.PackageName = xutil.FirstNonEmpty(codexInst.PackageName, "@openai/codex")
			ins.CurrentVersion = xutil.FirstNonEmpty(ins.CurrentVersion, codexInst.PackageVersion)
			ins.Upgradeable = true
			if opts.LookupLatest {
				if latest, err := codexupgrade.LookupLatestVersion(ctx, codexupgrade.LatestVersionOptions{
					PackageName: ins.PackageName,
					Env:         env,
				}); err == nil && strings.TrimSpace(latest) != "" {
					ins.LatestVersion = strings.TrimSpace(latest)
					ins.TargetVersion = ins.LatestVersion
					ins.HasUpdate = ins.LatestVersion != strings.TrimSpace(ins.CurrentVersion)
				} else if err != nil {
					ins.Problem = fmt.Sprintf("查询 npm 最新版本失败：%v", err)
				}
			}
			ins.CommandSummary = fmt.Sprintf("npm install -g %s@%s", ins.PackageName, xutil.FirstNonEmpty(ins.TargetVersion, "latest"))
			return ins
		}
		ins.Strategy = StrategyCLISelfUpdate
		ins.Upgradeable = true
		ins.HasUpdate = true
		ins.CommandSummary = "codex update"
		return ins

	case BackendClaude:
		ins.Strategy = StrategyCLISelfUpdate
		ins.Upgradeable = true
		ins.HasUpdate = true
		ins.CommandSummary = "claude update"
		return ins

	case BackendOpenCode:
		ins.Strategy = StrategyCLISelfUpdate
		ins.Upgradeable = true
		ins.HasUpdate = true
		ins.CommandSummary = "opencode upgrade"
		return ins

	case BackendAntigravity:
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
		return config.ResolveClaudeBinaryDetailed(env, configured)
	case BackendOpenCode:
		return config.ResolveOpenCodeBinaryDetailed(env, configured)
	case BackendAntigravity:
		return config.ResolveAntigravityBinaryDetailed(env, configured)
	default:
		return config.ResolvedBackendBinary{}, fmt.Errorf("unsupported backend %s", backend)
	}
}

func readCLIVersion(ctx context.Context, binaryPath string, env []string) string {
	binaryPath = strings.TrimSpace(binaryPath)
	if binaryPath == "" {
		return ""
	}
	vCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := execlaunch.CommandContext(vCtx, binaryPath, "--version")
	cmd.Stdin = nil
	if len(env) > 0 {
		cmd.Env = append([]string{}, env...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &cappedWriter{buf: &stdout, max: 512}
	cmd.Stderr = &cappedWriter{buf: &stderr, max: 512}
	if err := cmd.Run(); err != nil {
		return ""
	}
	return parseVersionOutput(stdout.String() + "\n" + stderr.String())
}

func parseVersionOutput(raw string) string {
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		for _, field := range strings.Fields(line) {
			candidate := strings.TrimPrefix(strings.Trim(field, "(),[]"), "v")
			if len(candidate) >= 3 && candidate[0] >= '0' && candidate[0] <= '9' && strings.Contains(candidate, ".") {
				return candidate
			}
		}
		return line
	}
	return ""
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
