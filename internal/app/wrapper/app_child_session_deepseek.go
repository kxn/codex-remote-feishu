package wrapper

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/app/appserverargs"
	"github.com/kxn/codex-remote-feishu/internal/app/deepseekprofile"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

// DeepSeekLaunchSpec carries optional structured per-instance launch overrides
// supplied by the daemon (single chat or Team Mode) via CODEX_REMOTE_DEEPSEEK_LAUNCH_JSON.
type DeepSeekLaunchSpec struct {
	Profile            *config.DeepSeekProfileConfig `json:"profile,omitempty"`
	DenyEscalation     bool                          `json:"denyEscalation,omitempty"`
	TeamMode           *bool                         `json:"teamMode,omitempty"`
	AppendSystemPrompt string                        `json:"appendSystemPrompt,omitempty"`
	MCPServers         []acpadapter.MCPServer        `json:"mcpServers,omitempty"`
	SessionStorageRoot string                        `json:"sessionStorageRoot,omitempty"`
}

func (a *App) launchDeepSeekChildSession(ctx context.Context, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo), runtime *deepseekBackendRuntime) (*childSession, error) {
	if runtime == nil || runtime.translator == nil {
		return nil, fmt.Errorf("deepseek runtime is nil")
	}
	childArgs, childEnv, patchPath, mat, mcpServers, err := a.buildDeepSeekChildLaunch()
	if err != nil {
		return nil, err
	}
	if patchPath != "" {
		runtime.trackTempPatchFile(patchPath)
	}
	removePatchOnFail := func() {
		if patchPath != "" {
			_ = os.Remove(patchPath)
		}
	}
	runtime.translator.SetInitialSelection(
		mat.InitialProvider,
		xutil.FirstNonEmpty(a.config.DeepSeekModel, mat.InitialModel),
		xutil.FirstNonEmpty(a.config.DeepSeekEffort, mat.InitialReasoningEffort),
	)
	runtime.translator.SetMCPServers(mcpServers)
	deepSeekBinary, err := a.resolveDeepSeekBinary(childEnv)
	if err != nil {
		removePatchOnFail()
		return nil, err
	}
	child, err := a.launchACPChildSession(ctx, "deepseek", deepSeekBinary, childArgs, childEnv, rawLogger, reportProblem, runtime.translator)
	if err != nil {
		removePatchOnFail()
		return nil, err
	}
	return child, nil
}

func (a *App) buildDeepSeekChildLaunch() ([]string, []string, string, deepseekprofile.LaunchMaterial, []acpadapter.MCPServer, error) {
	baseEnv := config.SupplementDetachedPATH(config.RestoreChildProxyEnv(a.childBaseEnv(), a.config.ChildProxyEnv))
	var loadedAppCfg config.AppConfig
	if configPath := strings.TrimSpace(a.config.ConfigPath); configPath != "" {
		if loaded, err := config.LoadAppConfigAtPath(configPath); err == nil {
			loadedAppCfg = loaded.Config
		} else {
			a.debugf("deepseek config load skipped for launch: path=%s err=%v", configPath, err)
		}
	}

	var spec DeepSeekLaunchSpec
	if rawSpec := strings.TrimSpace(a.config.DeepSeekLaunchJSON); rawSpec != "" {
		if err := json.Unmarshal([]byte(rawSpec), &spec); err != nil {
			return nil, nil, "", deepseekprofile.LaunchMaterial{}, nil, agentproto.ErrorInfo{
				Code:      "deepseek_launch_spec_invalid",
				Layer:     "wrapper",
				Stage:     "launch",
				Operation: "deepseek_acp",
				Message:   "DeepSeek 启动参数（launchSpec）解析失败。",
				Details:   err.Error(),
				Retryable: false,
			}.Normalize()
		}
	}

	configuredHome := xutil.FirstNonEmpty(strings.TrimSpace(a.config.DeepSeekHomeDir), strings.TrimSpace(loadedAppCfg.DeepSeek.HomeDir))
	homeDir := config.ResolveDeepSeekHomeDir(baseEnv, configuredHome)

	var profile config.DeepSeekProfile
	if spec.Profile != nil {
		normalized := config.NormalizeDeepSeekProfileConfig(*spec.Profile)
		profile = config.DeepSeekProfile{
			DeepSeekProfileConfig: normalized,
			BuiltIn:               config.IsBuiltInDeepSeekProfileID(normalized.ID),
		}
	} else {
		profileID := state.NormalizeDeepSeekProfileID(a.config.DeepSeekProfileID)
		resolved, status, ok := config.ResolveDeepSeekProfileWithStatus(loadedAppCfg, profileID)
		if !ok {
			return nil, nil, "", deepseekprofile.LaunchMaterial{}, nil, agentproto.ErrorInfo{
				Code:      "deepseek_profile_not_found",
				Layer:     "wrapper",
				Stage:     "launch",
				Operation: "deepseek_acp",
				Message:   fmt.Sprintf("找不到 DeepSeek Profile %q。", profileID),
				Retryable: false,
			}.Normalize()
		}
		if status != "" {
			return nil, nil, "", deepseekprofile.LaunchMaterial{}, nil, agentproto.ErrorInfo{
				Code:      "deepseek_profile_prepare_failed",
				Layer:     "wrapper",
				Stage:     "launch",
				Operation: "deepseek_acp",
				Message:   fmt.Sprintf("DeepSeek Profile %q 不可用（%s）。", profileID, status),
				Retryable: false,
			}.Normalize()
		}
		profile = resolved
	}

	teamMode := a.config.DeepSeekTeamMode
	if spec.TeamMode != nil {
		teamMode = *spec.TeamMode
	}
	appendPrompt := xutil.FirstNonEmpty(strings.TrimSpace(spec.AppendSystemPrompt), strings.TrimSpace(a.config.DeepSeekAppendPrompt))
	accessMode := state.NormalizeDeepSeekRuntimeAccessMode(a.config.DeepSeekRuntimeAccessMode)

	mat, err := deepseekprofile.CompileLaunchMaterial(deepseekprofile.CompileOptions{
		HomeDir:            homeDir,
		Profile:            profile,
		AccessMode:         accessMode,
		DenyEscalation:     spec.DenyEscalation,
		TeamMode:           teamMode,
		AppendSystemPrompt: appendPrompt,
		SessionStorageRoot: spec.SessionStorageRoot,
	})
	if err != nil {
		return nil, nil, "", deepseekprofile.LaunchMaterial{}, nil, agentproto.ErrorInfoFromError(err, agentproto.ErrorInfo{
			Code:      "deepseek_profile_compile_failed",
			Layer:     "wrapper",
			Stage:     "launch",
			Operation: "deepseek_acp",
			Message:   "生成 DeepSeek Harness 运行配置失败。",
			Retryable: false,
		})
	}

	childEnv := envutil.Remove(baseEnv, config.DeepSeekLaunchJSONEnv)
	if profile.BuiltIn || config.IsBuiltInDeepSeekProfileID(profile.ID) || strings.TrimSpace(mat.Env[config.DeepSeekProfileAPIKeyEnv]) == "" {
		childEnv = envutil.Remove(childEnv, config.DeepSeekProfileAPIKeyEnv)
	}
	for k, v := range mat.Env {
		childEnv = envutil.Upsert(childEnv, k, v)
	}

	patchPath := ""
	if strings.TrimSpace(mat.PatchYAML) != "" {
		patchPath, err = a.writeTempDeepSeekPatchFile(mat.PatchYAML)
		if err != nil {
			return nil, nil, "", deepseekprofile.LaunchMaterial{}, nil, err
		}
	}

	args := deepSeekChildArgs(a.config.Args, patchPath)
	mcpServers := append(a.feishuACPMCPServers(), spec.MCPServers...)
	return args, childEnv, patchPath, mat, mcpServers, nil
}

func (a *App) writeTempDeepSeekPatchFile(patchYAML string) (string, error) {
	dir := os.TempDir()
	if stateDir := strings.TrimSpace(a.config.RuntimePaths.StateDir); stateDir != "" {
		dir = filepath.Join(stateDir, "deepseek-patches")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "dsh-patch-*.yml")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if _, err := f.WriteString(patchYAML); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func deepSeekChildArgs(wrapperArgs []string, patchPath string) []string {
	var extra []string
	if match, ok := appserverargs.Find(wrapperArgs); ok && match.Mode == appserverargs.ModeDeepSeek {
		extra = wrapperArgs[match.Index+1:]
	}
	args := acpadapter.DeepSeekBaseACPArgs()
	for i := 0; i < len(extra); i++ {
		trimmed := strings.TrimSpace(extra[i])
		switch {
		case trimmed == "", trimmed == "acp":
			continue
		case trimmed == "--profile" || trimmed == "--patch":
			i++
			continue
		case strings.HasPrefix(trimmed, "--profile=") || strings.HasPrefix(trimmed, "--patch="):
			continue
		default:
			args = append(args, extra[i])
		}
	}
	if patchPath = strings.TrimSpace(patchPath); patchPath != "" {
		args = append(args, "--patch", patchPath)
	}
	return args
}

func (a *App) resolveDeepSeekBinary(env []string) (string, error) {
	return a.resolveACPBinary(
		env,
		"deepseek",
		"deepseek_acp",
		agentproto.ErrCodeDeepSeekBinaryNotFound,
		"wrapper 找不到 DeepSeek Harness (dsh) 可执行文件。",
		func(cfg config.AppConfig) string { return cfg.DeepSeek.BinaryPath },
		config.ResolveDeepSeekBinaryWithStaleFallback,
	)
}
