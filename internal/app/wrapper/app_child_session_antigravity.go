package wrapper

import (
	"context"
	"fmt"
	"os"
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
	env := config.FilterEnvWithoutProxy(append([]string{}, os.Environ()...))
	env = append(env, a.config.ChildProxyEnv...)
	env = config.EnsureLoopbackNoProxy(env)
	return args, env
}

func antigravityChildArgs(wrapperArgs []string, accessMode, ruleDir string) []string {
	var extra []string
	if match, ok := appserverargs.Find(wrapperArgs); ok && match.Mode == appserverargs.ModeAntigravity {
		extra = wrapperArgs[match.Index+1:]
	}
	args := []string{"acp", "--process-per-session", "--disable-telemetry"}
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
	configured := ""
	if loaded, err := config.LoadAppConfigAtPath(a.config.ConfigPath); err == nil {
		configured = loaded.Config.Antigravity.BinaryPath
	} else {
		a.debugf("antigravity config load skipped for binary resolution: path=%s err=%v", a.config.ConfigPath, err)
	}
	resolved, err := config.ResolveAntigravityBinary(env, configured)
	if err != nil {
		return "", agentproto.ErrorInfoFromError(err, agentproto.ErrorInfo{
			Code:      "antigravity_binary_not_found",
			Layer:     "wrapper",
			Stage:     "launch",
			Operation: "antigravity_acp",
			Message:   "wrapper 找不到 Antigravity (agy) 可执行文件。",
			Retryable: true,
		})
	}
	return resolved, nil
}
