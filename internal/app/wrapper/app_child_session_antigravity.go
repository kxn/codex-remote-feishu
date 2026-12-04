package wrapper

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/app/appserverargs"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
)

func (a *App) launchAntigravityChildSession(ctx context.Context, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo), translator *acpadapter.Translator) (*childSession, error) {
	if translator == nil {
		return nil, fmt.Errorf("antigravity translator is nil")
	}
	childArgs, childEnv := a.buildAntigravityChildLaunch()
	translator.SetMCPServers(a.feishuACPMCPServers())
	antigravityBinary, err := a.resolveAntigravityBinary(childEnv)
	if err != nil {
		return nil, err
	}
	return a.launchACPChildSession(ctx, "antigravity", antigravityBinary, childArgs, childEnv, rawLogger, reportProblem, translator)
}

func (a *App) buildAntigravityChildLaunch() ([]string, []string) {
	ruleDir := ""
	if config.EffectiveAntigravityPromptInjectionMode(nil, a.config.AntigravityPromptInjectionMode) == config.AntigravityPromptInjectionRuleFile {
		ruleDir = strings.TrimSpace(a.config.AntigravityRuleDir)
	}
	args := antigravityChildArgs(a.config.Args, a.config.AntigravityRuntimeAccessMode, ruleDir)
	for _, dir := range splitExistingAdditionalDirs(a.childEnvValue(config.AntigravityAdditionalDirsEnv)) {
		if !argsContainAddDir(args, dir) {
			args = append(args, "--add-dir", dir)
		}
	}
	env := config.SupplementDetachedPATH(config.RestoreChildProxyEnv(a.childBaseEnv(), a.config.ChildProxyEnv))
	return args, env
}

func splitExistingAdditionalDirs(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, string(filepath.ListSeparator))
	dirs := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		dir := strings.TrimSpace(part)
		if dir == "" {
			continue
		}
		dir = filepath.Clean(dir)
		if _, ok := seen[dir]; ok {
			continue
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		seen[dir] = struct{}{}
		dirs = append(dirs, dir)
	}
	return dirs
}

func antigravityChildArgs(wrapperArgs []string, accessMode, ruleDir string) []string {
	var extra []string
	if match, ok := appserverargs.Find(wrapperArgs); ok && match.Mode == appserverargs.ModeAntigravity {
		extra = wrapperArgs[match.Index+1:]
	}
	args := acpadapter.AntigravityBaseACPArgs()
	if state.AntigravityLaunchUsesSkipPermissions(accessMode) {
		args = append(args, "--dangerously-skip-permissions")
	}
	for i, arg := range extra {
		trimmed := strings.TrimSpace(arg)
		if i == 0 && trimmed == "acp" {
			continue
		}
		switch {
		case trimmed == "",
			trimmed == "--process-per-session",
			trimmed == "--disable-telemetry",
			trimmed == "--dangerously-skip-permissions",
			strings.HasPrefix(trimmed, "--dangerously-skip-permissions="):
			continue
		default:
			args = append(args, arg)
		}
	}
	if ruleDir = strings.TrimSpace(ruleDir); ruleDir != "" && !argsContainAddDir(args, ruleDir) {
		args = append(args, "--add-dir", ruleDir)
	}
	return args
}

func argsContainAddDir(args []string, dir string) bool {
	for i := 0; i < len(args); i++ {
		trimmed := strings.TrimSpace(args[i])
		if trimmed == "--add-dir" && i+1 < len(args) && strings.TrimSpace(args[i+1]) == dir {
			return true
		}
		if strings.TrimPrefix(trimmed, "--add-dir=") != trimmed && strings.TrimSpace(strings.TrimPrefix(trimmed, "--add-dir=")) == dir {
			return true
		}
	}
	return false
}

func (a *App) resolveAntigravityBinary(env []string) (string, error) {
	return a.resolveACPBinary(
		env,
		"antigravity",
		"antigravity_acp",
		agentproto.ErrCodeAntigravityBinaryNotFound,
		"wrapper 找不到 Antigravity (agy) 可执行文件。",
		func(cfg config.AppConfig) string { return cfg.Antigravity.BinaryPath },
		config.ResolveAntigravityBinaryWithStaleFallback,
	)
}
