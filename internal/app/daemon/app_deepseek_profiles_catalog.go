package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

var (
	resolveDeepSeekBinaryForRuntimeRequirements = config.ResolveDeepSeekBinary
	probeDeepSeekNodeForRuntime                 = probeDeepSeekNodeRequirement
	errDeepSeekProfileNotFound                  = errors.New("deepseek profile not found")
)

func resolveDeepSeekForRequirements(baseEnv []string, configured string) (config.ResolvedBackendBinary, error) {
	if reflect.ValueOf(resolveDeepSeekBinaryForRuntimeRequirements).Pointer() != reflect.ValueOf(config.ResolveDeepSeekBinary).Pointer() {
		resolved, err := resolveDeepSeekBinaryForRuntimeRequirements(baseEnv, configured)
		if err != nil {
			return config.ResolvedBackendBinary{}, err
		}
		return config.ResolvedBackendBinary{
			Path:     resolved,
			RealPath: canonicalExecutablePath(resolved),
			Source:   config.BinarySourceUserShellPATH,
		}, nil
	}
	return config.ResolveDeepSeekBinaryWithStaleFallback(baseEnv, configured)
}

func resolveNodeBinaryInEnv(baseEnv []string) string {
	pathVal := lookupRuntimeEnv(config.SupplementDetachedPATH(baseEnv), "PATH")
	names := []string{"node"}
	if runtime.GOOS == "windows" {
		names = []string{"node.exe", "node.cmd", "node"}
	}
	for _, dir := range filepath.SplitList(pathVal) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		for _, name := range names {
			candidate := filepath.Join(dir, name)
			info, err := os.Stat(candidate)
			if err != nil || info.IsDir() {
				continue
			}
			if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
				continue
			}
			return candidate
		}
	}
	if found, err := exec.LookPath("node"); err == nil && strings.TrimSpace(found) != "" {
		return found
	}
	return ""
}

func probeDeepSeekNodeRequirement(baseEnv []string) (version string, supported bool, errMsg string) {
	effectiveEnv := config.SupplementDetachedPATH(baseEnv)
	nodeBin := resolveNodeBinaryInEnv(effectiveEnv)
	if nodeBin == "" {
		return "", false, fmt.Sprintf("未找到 Node.js 可执行文件，DeepSeek Harness 需要 Node.js >= %s。", config.DeepSeekMinimumNodeRequirement)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := execlaunch.CommandContextWithEnv(ctx, nodeBin, effectiveEnv, "--version")
	cmd.Stdin = nil
	stdout := xutil.NewLimitedUTF8Buffer(256)
	stderr := xutil.NewLimitedUTF8Buffer(256)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return "", false, fmt.Sprintf("执行 node --version 失败：%s", detail)
	}
	raw := parseCLIVersionString(stdout.String() + "\n" + stderr.String())
	if raw == "" {
		return "", false, "无法解析 Node.js 版本号。"
	}
	if !compareNodeSemverAtLeast(raw, 24, 9, 0) {
		return raw, false, fmt.Sprintf("当前 Node.js 版本为 %s，DeepSeek Harness 需要 Node.js >= %s。", raw, config.DeepSeekMinimumNodeRequirement)
	}
	return raw, true, ""
}

func compareNodeSemverAtLeast(version string, minMajor, minMinor, minPatch int) bool {
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(version), "v"))
	if trimmed == "" {
		return false
	}
	if idx := strings.IndexAny(trimmed, "-+"); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) < 2 {
		return false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return false
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return false
	}
	patch := 0
	if len(parts) >= 3 && parts[2] != "" {
		p, err := strconv.Atoi(parts[2])
		if err != nil {
			return false
		}
		patch = p
	}
	if major != minMajor {
		return major > minMajor
	}
	if minor != minMinor {
		return minor > minMinor
	}
	return patch >= minPatch
}

func probeDeepSeekNativeConfigured(baseEnv []string, configuredHomeDir string) bool {
	if strings.TrimSpace(lookupRuntimeEnv(baseEnv, "DEEPSEEK_API_KEY")) != "" {
		return true
	}
	homeDir := config.ResolveDeepSeekHomeDir(baseEnv, configuredHomeDir)
	if homeDir == "" {
		return false
	}
	candidates := []string{
		filepath.Join(homeDir, ".credentials.yaml"),
		filepath.Join(homeDir, "settings.yml"),
		filepath.Join(homeDir, "profiles", "acp", "cordis.patch.yml"),
		filepath.Join(homeDir, "profiles", "acp", "settings.yml"),
		filepath.Join(homeDir, "profiles", "web", "cordis.patch.yml"),
		filepath.Join(homeDir, "profiles", "web", "settings.yml"),
	}
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func resolveDeepSeekAvailability(baseEnv []string, settings config.DeepSeekSettings) state.DeepSeekAvailability {
	resolved, err := resolveDeepSeekForRequirements(baseEnv, strings.TrimSpace(settings.BinaryPath))
	nodeVersion, nodeSupported, nodeErr := probeDeepSeekNodeForRuntime(baseEnv)
	avail := state.DeepSeekAvailability{
		Checked:        true,
		BinaryResolved: err == nil && strings.TrimSpace(resolved.Path) != "",
		BinaryPath:     strings.TrimSpace(resolved.Path),
		NodeVersion:    strings.TrimSpace(nodeVersion),
		NodeSupported:  nodeSupported,
	}
	switch {
	case err != nil:
		avail.ErrorMessage = err.Error()
	case !nodeSupported:
		avail.ErrorMessage = xutil.FirstNonEmpty(strings.TrimSpace(nodeErr), fmt.Sprintf("DeepSeek Harness 需要 Node.js >= %s", config.DeepSeekMinimumNodeRequirement))
	}
	return avail
}

func deepSeekProfileStatus(baseEnv []string, cfg config.AppConfig, profile config.DeepSeekProfile) (bool, string) {
	if profile.BuiltIn {
		if !probeDeepSeekNativeConfigured(baseEnv, cfg.DeepSeek.HomeDir) {
			return false, "deepseek_native_unconfigured"
		}
		return true, ""
	}
	expanded, _, providerStatus := config.ExpandDeepSeekProfile(cfg, profile.DeepSeekProfileConfig)
	if config.NormalizeDeepSeekSourceKind(expanded.SourceKind) == config.DeepSeekSourceKindNative {
		if !probeDeepSeekNativeConfigured(baseEnv, cfg.DeepSeek.HomeDir) {
			return false, "deepseek_native_unconfigured"
		}
		return true, ""
	}
	if providerStatus != "" {
		return false, providerStatus
	}
	providerType := config.NormalizeDeepSeekProviderType(expanded.ProviderType)
	if providerType == "" {
		return false, "profile_definition_incomplete"
	}
	if (providerType == config.DeepSeekProviderOpenAICompatible || providerType == config.DeepSeekProviderAnthropicCompatible) &&
		(strings.TrimSpace(expanded.BaseURL) == "" || strings.TrimSpace(expanded.Model) == "") {
		return false, "profile_definition_incomplete"
	}
	return true, ""
}

func buildDeepSeekProfileSummaries(cfg config.AppConfig, baseEnv []string) []state.DeepSeekProfileSummary {
	profiles := config.ListDeepSeekProfiles(cfg)
	out := make([]state.DeepSeekProfileSummary, 0, len(profiles))
	for _, profile := range profiles {
		expanded := profile.DeepSeekProfileConfig
		var provider *config.ModelProviderConfig
		if !profile.BuiltIn {
			expanded, provider, _ = config.ExpandDeepSeekProfile(cfg, profile.DeepSeekProfileConfig)
		}
		var providerName, providerProtocol string
		if provider != nil {
			providerName = provider.Name
			providerProtocol = provider.Protocol
		}
		available, statusCode := deepSeekProfileStatus(baseEnv, cfg, profile)
		out = append(out, state.DeepSeekProfileSummary{
			ID:               strings.TrimSpace(expanded.ID),
			Name:             strings.TrimSpace(expanded.Name),
			SourceKind:       strings.TrimSpace(expanded.SourceKind),
			ProviderID:       strings.TrimSpace(expanded.ProviderID),
			ProviderName:     providerName,
			ProviderProtocol: providerProtocol,
			ProviderType:     strings.TrimSpace(expanded.ProviderType),
			BaseURL:          strings.TrimSpace(expanded.BaseURL),
			Model:            strings.TrimSpace(expanded.Model),
			ReasoningEffort:  strings.TrimSpace(expanded.ReasoningEffort),
			VisionSupported:  expanded.VisionSupported,
			ContextWindow:    expanded.ContextWindow,
			MaxOutputTokens:  expanded.MaxOutputTokens,
			StatusCode:       statusCode,
			Available:        available,
			BuiltIn:          profile.BuiltIn,
			Editable:         !profile.BuiltIn,
			Deletable:        !profile.BuiltIn,
			HasAPIKey:        strings.TrimSpace(expanded.APIKey) != "",
		})
	}
	return out
}

func (a *App) syncDeepSeekProfilesCatalogLocked(cfg config.AppConfig) {
	if a == nil || a.service == nil {
		return
	}
	baseEnv := a.effectiveHeadlessBaseEnvLocked()
	avail := resolveDeepSeekAvailability(baseEnv, cfg.DeepSeek)
	a.service.MaterializeDeepSeekAvailability(avail)
	a.service.MaterializeDeepSeekProfiles(buildDeepSeekProfileSummaries(cfg, baseEnv))
}

func (a *App) syncDeepSeekProfilesCatalogFromConfig() {
	if a == nil {
		return
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		log.Printf("load deepseek profiles catalog failed: err=%v", err)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncDeepSeekProfilesCatalogLocked(loaded.Config)
}

func (a *App) applyDeepSeekHeadlessLaunchEnv(baseEnv []string, command control.DaemonCommand) ([]string, error) {
	env := append([]string{}, baseEnv...)
	env = envutil.Remove(env, config.DeepSeekRuntimeAccessModeEnv)
	env = envutil.Remove(env, config.DeepSeekLaunchJSONEnv)
	env = envutil.Remove(env, config.DeepSeekTeamModeEnv)
	profileID := state.NormalizeDeepSeekProfileID(command.DeepSeekProfileID)
	env = config.UpsertEnvValue(env, config.DeepSeekRuntimeProfileIDEnv, profileID)

	accessMode := state.NormalizeDeepSeekRuntimeAccessMode(command.DeepSeekRuntimeAccessMode)
	if accessMode != "" {
		env = config.UpsertEnvValue(env, config.DeepSeekRuntimeAccessModeEnv, accessMode)
	}

	if a != nil {
		if loaded, err := a.loadAdminConfig(); err == nil {
			if homeDir := strings.TrimSpace(loaded.Config.DeepSeek.HomeDir); homeDir != "" {
				env = config.UpsertEnvValue(env, config.DeepSeekConfiguredHomeDirEnv, homeDir)
			}
			if !config.IsBuiltInDeepSeekProfileID(profileID) {
				if _, status, ok := config.ResolveDeepSeekProfileWithStatus(loaded.Config, profileID); !ok {
					return nil, fmt.Errorf("%w: %s", errDeepSeekProfileNotFound, profileID)
				} else if status != "" {
					return nil, fmt.Errorf("deepseek_profile_prepare_failed: profile %s unavailable (%s)", profileID, status)
				}
			}
		} else if !config.IsBuiltInDeepSeekProfileID(profileID) && agentproto.NormalizeBackend(command.Backend) == agentproto.BackendDeepSeek {
			return nil, fmt.Errorf("load config for deepseek profile %s: %w", profileID, err)
		}
	}

	if accessMode == "plan" {
		rawSpec, err := json.Marshal(wrapper.DeepSeekLaunchSpec{DenyEscalation: true})
		if err != nil {
			return nil, err
		}
		env = config.UpsertEnvValue(env, config.DeepSeekLaunchJSONEnv, string(rawSpec))
	}
	return env, nil
}
