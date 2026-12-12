package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/codexdaemon"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/pathcompare"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	runtimeRequirementStatusPass = "pass"
	runtimeRequirementStatusWarn = "warn"
	runtimeRequirementStatusFail = "fail"
)

var resolveClaudeBinaryForRuntimeRequirements = config.ResolveClaudeBinary
var resolveOpenCodeBinaryForRuntimeRequirements = config.ResolveOpenCodeBinary
var resolveAntigravityBinaryForRuntimeRequirements = config.ResolveAntigravityBinary

type runtimeRequirementsResponse struct {
	Ready                     bool                      `json:"ready"`
	Summary                   string                    `json:"summary"`
	CurrentBinary             string                    `json:"currentBinary,omitempty"`
	CodexRealBinary           string                    `json:"codexRealBinary,omitempty"`
	CodexRealBinarySource     string                    `json:"codexRealBinarySource,omitempty"`
	ResolvedCodexRealBinary   string                    `json:"resolvedCodexRealBinary,omitempty"`
	OpenCodeBinary            string                    `json:"openCodeBinary,omitempty"`
	ResolvedOpenCodeBinary    string                    `json:"resolvedOpenCodeBinary,omitempty"`
	AntigravityBinary         string                    `json:"antigravityBinary,omitempty"`
	ResolvedAntigravityBinary string                    `json:"resolvedAntigravityBinary,omitempty"`
	DeepSeekBinary            string                    `json:"deepSeekBinary,omitempty"`
	ResolvedDeepSeekBinary    string                    `json:"resolvedDeepSeekBinary,omitempty"`
	DeepSeekNodeVersion       string                    `json:"deepSeekNodeVersion,omitempty"`
	DeepSeekNodeSupported     bool                      `json:"deepSeekNodeSupported"`
	LookupMode                string                    `json:"lookupMode,omitempty"`
	Backends                  []backendRuntimeInfo      `json:"backends,omitempty"`
	Checks                    []runtimeRequirementCheck `json:"checks"`
	Notes                     []string                  `json:"notes,omitempty"`
}

type backendRuntimeInfo struct {
	fingerprint         config.BinaryFingerprint
	Backend             string `json:"backend"`
	DisplayName         string `json:"displayName"`
	Available           bool   `json:"available"`
	Mode                string `json:"mode"`
	ConfiguredPath      string `json:"configuredPath,omitempty"`
	StaleConfiguredPath string `json:"staleConfiguredPath,omitempty"`
	EnvKey              string `json:"envKey,omitempty"`
	ResolvedPath        string `json:"resolvedPath,omitempty"`
	RealPath            string `json:"realPath,omitempty"`
	Source              string `json:"source,omitempty"`
	Version             string `json:"version,omitempty"`
	Warning             string `json:"warning,omitempty"`
	Error               string `json:"error,omitempty"`
	RunningManagedCount int    `json:"runningManagedCount,omitempty"`
	StaleIdleCount      int    `json:"staleIdleCount,omitempty"`
	StaleBusyCount      int    `json:"staleBusyCount,omitempty"`
	UpdateHint          string `json:"updateHint,omitempty"`
}

type runtimeRequirementCheck struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	Summary string `json:"summary"`
	Detail  string `json:"detail,omitempty"`
}

func (a *App) handleRuntimeRequirementsDetect(w http.ResponseWriter, r *http.Request) {
	refresh := r != nil && (strings.EqualFold(r.URL.Query().Get("refresh"), "1") || strings.EqualFold(r.URL.Query().Get("refresh"), "true"))
	if refresh {
		a.refreshRuntimeEnvironmentState()
	}
	payload, err := a.buildRuntimeRequirementsResponseWithOptions(true)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "runtime_requirements_detect_failed",
			Message: "failed to detect runtime requirements",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (a *App) refreshRuntimeEnvironmentState() {
	config.InvalidateUserShellEnvCache()
	baseEnv := a.effectiveHeadlessBaseEnv()
	if a.dynamicShellEnvEnabled() {
		syncProcessPATHFromEnv(baseEnv)
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		a.mu.Lock()
		if !a.codexRuntimeCapability.checking {
			a.codexRuntimeCapability.checked = false
			a.codexRuntimeCapability.failedAt = time.Time{}
		}
		if !a.codexNativeConnection.checking {
			a.codexNativeConnection.checked = false
			a.codexNativeConnection.failedAt = time.Time{}
		}
		a.mu.Unlock()
		return
	}
	a.mu.Lock()
	if !a.codexRuntimeCapability.checking {
		a.codexRuntimeCapability.checked = false
		a.codexRuntimeCapability.failedAt = time.Time{}
	}
	if !a.codexNativeConnection.checking {
		a.codexNativeConnection.checked = false
		a.codexNativeConnection.failedAt = time.Time{}
	}
	if a.service != nil {
		avail := resolveAntigravityAvailability(baseEnv, loaded.Config.Antigravity.BinaryPath)
		a.service.SetAntigravityAvailability(avail)
		a.service.MaterializeAntigravityProfiles(buildAntigravityProfileSummaries(loaded.Config, avail))
		a.syncClaudeProfilesCatalogLocked(loaded.Config)
		a.syncOpenCodeProfilesCatalogLocked(loaded.Config)
		a.syncDeepSeekProfilesCatalogLocked(loaded.Config)
	}
	a.mu.Unlock()
}

type runtimeRequirementsBackendUpdateRequest struct {
	BinaryPath *string `json:"binaryPath"`
}

func (a *App) handleRuntimeRequirementsBackendUpdate(w http.ResponseWriter, r *http.Request) {
	rawBackend := strings.TrimSpace(r.PathValue("backend"))
	backend, ok := normalizeRuntimeRequirementBackend(rawBackend)
	if !ok || backend == agentproto.BackendCodexLive {
		msg := "unsupported backend"
		if backend == agentproto.BackendCodexLive {
			msg = "Codex Live 直连本机共享 Codex Daemon，不支持单独修改 CLI 路径"
		}
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "backend_invalid",
			Message: msg,
			Details: rawBackend,
		})
		return
	}

	var req runtimeRequirementsBackendUpdateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request_body",
			Message: "invalid JSON body",
			Details: err.Error(),
		})
		return
	}
	if req.BinaryPath == nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "binary_path_required",
			Message: "binaryPath field is required (empty string resets to follow shell)",
		})
		return
	}
	nextPath := sanitizeConfiguredBinaryPathInput(*req.BinaryPath)
	baseEnv := a.effectiveHeadlessBaseEnv()
	if apiErr := a.validateConfiguredBackendBinaryInput(backend, baseEnv, nextPath); apiErr != nil {
		writeAPIError(w, http.StatusBadRequest, *apiErr)
		return
	}

	if busyReasons := a.collectBackendBusyReasons(backend); len(busyReasons) > 0 {
		writeAPIError(w, http.StatusConflict, apiError{
			Code:    "backend_busy",
			Message: fmt.Sprintf("%s 当前有活动会话或后台任务正在运行，请等待空闲后再修改 CLI 路径", backend),
			Details: strings.Join(busyReasons, "；"),
		})
		return
	}

	a.adminConfigMu.Lock()
	loaded, err := a.loadAdminConfig()
	if err != nil {
		a.adminConfigMu.Unlock()
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}

	switch backend {
	case agentproto.BackendCodex:
		if nextPath == "" {
			loaded.Config.Wrapper.CodexRealBinary = config.DefaultAppConfig().Wrapper.CodexRealBinary
		} else {
			loaded.Config.Wrapper.CodexRealBinary = nextPath
		}
	case agentproto.BackendClaude:
		loaded.Config.Claude.BinaryPath = nextPath
	case agentproto.BackendOpenCode:
		loaded.Config.OpenCode.BinaryPath = nextPath
	case agentproto.BackendAntigravity:
		loaded.Config.Antigravity.BinaryPath = nextPath
	case agentproto.BackendDeepSeek:
		loaded.Config.DeepSeek.BinaryPath = nextPath
	}

	if err := config.WriteAppConfig(loaded.Path, loaded.Config); err != nil {
		a.adminConfigMu.Unlock()
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_write_failed",
			Message: "failed to save config",
			Details: err.Error(),
		})
		return
	}

	if backend == agentproto.BackendCodex {
		a.mu.Lock()
		a.headlessRuntime.CodexRealBinary = strings.TrimSpace(loaded.Config.Wrapper.CodexRealBinary)
		a.mu.Unlock()
	} else if backend == agentproto.BackendAntigravity {
		a.antigravityModels.invalidate()
	}
	a.adminConfigMu.Unlock()

	a.evictIdleBackend(backend)
	a.refreshRuntimeEnvironmentState()
	payload, err := a.buildRuntimeRequirementsResponseWithOptions(true)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "runtime_requirements_detect_failed",
			Message: "failed to detect runtime requirements",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func sanitizeConfiguredBinaryPathInput(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) >= 2 {
		if (trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"') ||
			(trimmed[0] == '\'' && trimmed[len(trimmed)-1] == '\'') {
			trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
		}
	}
	return trimmed
}

func normalizeRuntimeRequirementBackend(raw string) (agentproto.Backend, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "agy" {
		return agentproto.BackendAntigravity, true
	}
	return agentproto.ParseBackend(agentproto.Backend(trimmed))
}

func resolveConfiguredBackendForValidation(backend agentproto.Backend, env []string, candidate string) (config.ResolvedBackendBinary, error) {
	switch backend {
	case agentproto.BackendCodex:
		return config.ResolveCodexBinaryDetailed(env, candidate, nil)
	case agentproto.BackendClaude:
		return config.ResolveClaudeBinaryDetailed(env, candidate)
	case agentproto.BackendOpenCode:
		return config.ResolveOpenCodeBinaryDetailed(env, candidate)
	case agentproto.BackendAntigravity:
		return config.ResolveAntigravityBinaryDetailed(env, candidate)
	case agentproto.BackendDeepSeek:
		return config.ResolveDeepSeekBinaryDetailed(env, candidate)
	default:
		return config.ResolvedBackendBinary{}, fmt.Errorf("unsupported backend %s", backend)
	}
}

func (a *App) buildRuntimeRequirementsResponseWithOptions(includeBackendVersions bool) (runtimeRequirementsResponse, error) {
	generation := a.beginBackendProbe()
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return runtimeRequirementsResponse{}, err
	}
	currentBinary, err := a.currentBinaryPath()
	if err != nil {
		return runtimeRequirementsResponse{}, err
	}
	resp, err := buildRuntimeRequirementsResponseForLoaded(loaded, currentBinary, a.effectiveHeadlessBaseEnv(), includeBackendVersions)
	if err != nil {
		return runtimeRequirementsResponse{}, err
	}
	a.enrichBackendRuntimeInfosWithDrift(resp.Backends, generation)
	return resp, nil
}

func buildRuntimeRequirementsResponseForLoaded(loaded config.LoadedAppConfig, currentBinary string, baseEnv []string, includeBackendVersions bool) (runtimeRequirementsResponse, error) {
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}
	specs := resolveBackendRuntimeSpecs(loaded, baseEnv, "")
	codex, claude := specs[agentproto.BackendCodex], specs[agentproto.BackendClaude]
	openCode, antigravity, deepSeek := specs[agentproto.BackendOpenCode], specs[agentproto.BackendAntigravity], specs[agentproto.BackendDeepSeek]
	codexRealBinary, source := codex.codexSetting, codex.codexSource
	lookupMode := codexBinaryLookupMode(codexRealBinary)
	codexDetailed, resolveErr := codex.Resolved, codex.ResolveErr
	resolvedRealBinary := ""
	if resolveErr == nil && strings.TrimSpace(codexDetailed.Path) != "" {
		resolvedRealBinary = canonicalSymlinkOrClean(codexDetailed.Path)
	}
	deepSeekNodeVersion, deepSeekNodeSupported, deepSeekNodeErr := probeDeepSeekNodeForRuntime(baseEnv)

	checks := make([]runtimeRequirementCheck, 0, 9)
	launcherReady := true
	codexReady := false
	claudeReady := false
	openCodeReady := false
	antigravityReady := false
	deepSeekReady := false
	hasWarn := false

	if strings.TrimSpace(currentBinary) == "" {
		launcherReady = false
		checks = append(checks, runtimeRequirementCheck{
			ID:      "headless_launcher",
			Title:   "服务启动器",
			Status:  runtimeRequirementStatusFail,
			Summary: "当前服务没有可用的 codex-remote 二进制路径。",
		})
	} else if _, err := os.Stat(currentBinary); err != nil {
		launcherReady = false
		checks = append(checks, runtimeRequirementCheck{
			ID:      "headless_launcher",
			Title:   "服务启动器",
			Status:  runtimeRequirementStatusFail,
			Summary: "当前服务记录的 codex-remote 二进制路径不可访问。",
			Detail:  err.Error(),
		})
	} else {
		checks = append(checks, runtimeRequirementCheck{
			ID:      "headless_launcher",
			Title:   "服务启动器",
			Status:  runtimeRequirementStatusPass,
			Summary: "当前服务已经有可用的 codex-remote 启动器。",
			Detail:  currentBinary,
		})
	}

	if strings.TrimSpace(codexRealBinary) == "" {
		checks = append(checks, runtimeRequirementCheck{
			ID:      "real_codex_binary",
			Title:   "Codex 可执行文件",
			Status:  runtimeRequirementStatusFail,
			Summary: "当前服务还没有可用的 Codex 启动路径。",
		})
	} else if resolveErr != nil {
		checks = append(checks, runtimeRequirementCheck{
			ID:      "real_codex_binary",
			Title:   "Codex 可执行文件",
			Status:  runtimeRequirementStatusFail,
			Summary: "当前服务环境下无法解析 Codex 可执行文件。",
			Detail:  resolveErr.Error(),
		})
	} else {
		codexReady = true
		checks = append(checks, runtimeRequirementCheck{
			ID:      "real_codex_binary",
			Title:   "Codex 可执行文件",
			Status:  runtimeRequirementStatusPass,
			Summary: "当前服务环境下可以解析 Codex 可执行文件。",
			Detail:  resolvedRealBinary,
		})
	}

	if strings.TrimSpace(currentBinary) != "" && strings.TrimSpace(resolvedRealBinary) != "" && sameExecutablePath(currentBinary, resolvedRealBinary) {
		codexReady = false
		checks = append(checks, runtimeRequirementCheck{
			ID:      "binary_loop",
			Title:   "Wrapper 启动目标",
			Status:  runtimeRequirementStatusFail,
			Summary: "当前 Codex 路径回指了 codex-remote 自己，会形成递归启动。",
			Detail:  resolvedRealBinary,
		})
	} else if strings.TrimSpace(resolvedRealBinary) != "" {
		checks = append(checks, runtimeRequirementCheck{
			ID:      "binary_loop",
			Title:   "Wrapper 启动目标",
			Status:  runtimeRequirementStatusPass,
			Summary: "wrapper 会启动独立的真实 codex，不会回指当前 codex-remote。",
		})
	}
	var claudeCheck, openCodeCheck, antigravityCheck, deepSeekBinaryCheck runtimeRequirementCheck
	var deepSeekBinaryReady bool
	claudeCheck, claudeReady = checkBackendBinaryRequirement("claude_binary", "Claude 可执行文件", "Claude", claude.Resolved.Path, claude.ResolveErr)
	openCodeCheck, openCodeReady = checkBackendBinaryRequirement("opencode_binary", "OpenCode 可执行文件", "OpenCode", openCode.Resolved.Path, openCode.ResolveErr)
	antigravityCheck, antigravityReady = checkBackendBinaryRequirement("antigravity_binary", "Antigravity 可执行文件", "Antigravity (agy)", antigravity.Resolved.Path, antigravity.ResolveErr)
	deepSeekBinaryCheck, deepSeekBinaryReady = checkBackendBinaryRequirement("deepseek_binary", "DeepSeek Harness 可执行文件", "DeepSeek Harness (dsh)", deepSeek.Resolved.Path, deepSeek.ResolveErr)
	checks = append(checks, claudeCheck, openCodeCheck, antigravityCheck, deepSeekBinaryCheck)
	if deepSeekBinaryReady {
		if deepSeekNodeSupported {
			deepSeekReady = true
			checks = append(checks, runtimeRequirementCheck{
				ID:      "deepseek_node_version",
				Title:   "DeepSeek Harness Node.js 版本",
				Status:  runtimeRequirementStatusPass,
				Summary: fmt.Sprintf("当前 Node.js 版本满足 DeepSeek Harness 运行要求（>= %s）。", config.DeepSeekMinimumNodeRequirement),
				Detail:  deepSeekNodeVersion,
			})
		} else {
			checks = append(checks, runtimeRequirementCheck{
				ID:      "deepseek_node_version",
				Title:   "DeepSeek Harness Node.js 版本",
				Status:  runtimeRequirementStatusFail,
				Summary: xutil.FirstNonEmpty(deepSeekNodeErr, fmt.Sprintf("DeepSeek Harness 需要 Node.js >= %s。", config.DeepSeekMinimumNodeRequirement)),
				Detail:  deepSeekNodeVersion,
			})
		}
	}

	switch lookupMode {
	case "absolute":
		checks = append(checks, runtimeRequirementCheck{
			ID:      "lookup_mode",
			Title:   "二进制定位方式",
			Status:  runtimeRequirementStatusPass,
			Summary: "当前已手动指定 codex 绝对路径；如升级 NVM 或迁移安装目录，请记得同步或恢复跟随 Shell。",
			Detail:  codexRealBinary,
		})
	case "explicit_relative":
		hasWarn = true
		checks = append(checks, runtimeRequirementCheck{
			ID:      "lookup_mode",
			Title:   "二进制定位方式",
			Status:  runtimeRequirementStatusWarn,
			Summary: "当前使用相对路径定位真实 codex，结果会依赖服务的工作目录。",
			Detail:  codexRealBinary,
		})
	case "path_search":
		summary := "当前跟随 Shell PATH 自动定位真实 codex（推荐），若本机存在更新版本的 Codex 自动更新托管包会自动优先使用。"
		detail := codexRealBinary
		if resolveErr == nil && codexDetailed.Source == config.BinarySourceManagedDaemon {
			summary = "当前已自动选用更新版本的 Codex 托管包（managed_daemon），不可用时自动回退到 Shell PATH。"
			if strings.TrimSpace(codexDetailed.Path) != "" {
				detail = codexDetailed.Path
			}
		}
		checks = append(checks, runtimeRequirementCheck{
			ID:      "lookup_mode",
			Title:   "二进制定位方式",
			Status:  runtimeRequirementStatusPass,
			Summary: summary,
			Detail:  detail,
		})
	}

	ordered := make([]backendRuntimeProbeSpec, 0, len(specs))
	for _, b := range allLocalHarnessBackends() {
		ordered = append(ordered, specs[b])
	}
	backends := buildBackendRuntimeInfos(baseEnv, ordered, includeBackendVersions)
	for i := range backends {
		if backends[i].Backend == string(agentproto.BackendDeepSeek) && backends[i].Available && !deepSeekNodeSupported {
			backends[i].Available = false
			backends[i].Error = xutil.FirstNonEmpty(deepSeekNodeErr, fmt.Sprintf("DeepSeek Harness 需要 Node.js >= %s。", config.DeepSeekMinimumNodeRequirement))
		}
	}
	codexLiveInfo := probeCodexLiveBackendRuntimeInfo(baseEnv, resolvedRealBinary, includeBackendVersions)
	backends = append(backends, codexLiveInfo)
	for _, info := range backends {
		if !info.Available || (strings.TrimSpace(info.StaleConfiguredPath) == "" && strings.TrimSpace(info.Warning) == "") {
			continue
		}
		hasWarn = true
		checks = append(checks, runtimeRequirementCheck{
			ID:      info.Backend + "_stale_path",
			Title:   info.DisplayName + " 手动路径已失效",
			Status:  runtimeRequirementStatusWarn,
			Summary: strings.TrimSpace(info.Warning),
			Detail:  strings.TrimSpace(info.StaleConfiguredPath),
		})
	}

	ready := launcherReady && (codexReady || codexLiveInfo.Available || claudeReady || openCodeReady || antigravityReady || deepSeekReady)
	summary := "当前机器已满足基础运行条件，可以继续后面的可选配置。"
	switch {
	case !launcherReady:
		summary = "当前服务缺少可用启动器，请先修复后再继续。"
	case !codexReady && !codexLiveInfo.Available && !claudeReady && !openCodeReady && !antigravityReady && !deepSeekReady:
		summary = "当前机器还不满足基础运行条件，请先保证 Claude、Codex、OpenCode、Antigravity 或 DeepSeek Harness 至少一个可用。"
	case hasWarn:
		summary = "当前机器已满足基础运行条件，但仍有需要注意的配置风险。"
	}

	return runtimeRequirementsResponse{
		Ready:                     ready,
		Summary:                   summary,
		CurrentBinary:             currentBinary,
		CodexRealBinary:           codexRealBinary,
		CodexRealBinarySource:     source,
		ResolvedCodexRealBinary:   resolvedRealBinary,
		OpenCodeBinary:            openCode.ConfiguredPath,
		ResolvedOpenCodeBinary:    openCode.Resolved.Path,
		AntigravityBinary:         antigravity.ConfiguredPath,
		ResolvedAntigravityBinary: antigravity.Resolved.Path,
		DeepSeekBinary:            deepSeek.ConfiguredPath,
		ResolvedDeepSeekBinary:    deepSeek.Resolved.Path,
		DeepSeekNodeVersion:       deepSeekNodeVersion,
		DeepSeekNodeSupported:     deepSeekNodeSupported,
		LookupMode:                lookupMode,
		Backends:                  backends,
		Checks:                    checks,
		Notes: []string{
			"这里只检查基础运行条件，不检查登录状态、账号配置或 provider 凭据。",
		},
	}, nil
}

type backendRuntimeProbeSpec struct {
	codexSetting, codexSource string
	Backend                   string
	DisplayName               string
	EnvOverrideKey            string
	ConfiguredPath            string
	Resolved                  config.ResolvedBackendBinary
	ResolveErr                error
}

func (spec backendRuntimeProbeSpec) fingerprint() config.BinaryFingerprint {
	if spec.ResolveErr != nil || strings.TrimSpace(spec.Resolved.Path) == "" {
		return config.BinaryFingerprint{}
	}
	return config.ComputeBinaryFingerprint(spec.Resolved)
}

// Detection and rotation resolve the same binaries. A targeted refresh skips
// other backends and never launches CLI version probes.
func resolveBackendRuntimeSpecs(loaded config.LoadedAppConfig, env []string, target agentproto.Backend) map[agentproto.Backend]backendRuntimeProbeSpec {
	if len(env) == 0 {
		env = os.Environ()
	}
	backends := allLocalHarnessBackends()
	if target != "" {
		backends = []agentproto.Backend{normalizeDaemonBackend(target)}
	}
	specs := make(map[agentproto.Backend]backendRuntimeProbeSpec, len(backends))
	for _, b := range backends {
		spec := backendRuntimeProbeSpec{Backend: string(b)}
		switch b {
		case agentproto.BackendCodex:
			spec.DisplayName, spec.EnvOverrideKey = "Codex", config.CodexRealBinaryEnv
			spec.codexSetting, spec.codexSource = resolvedCodexRealBinarySettingWithEnv(loaded, env)
			if spec.codexSource != "default" {
				switch strings.ToLower(strings.TrimSpace(spec.codexSetting)) {
				case "codex", "codex.exe", "codex.cmd":
				default:
					spec.ConfiguredPath = spec.codexSetting
				}
			}
			spec.Resolved, spec.ResolveErr = wrapper.ResolveNormalCodexBinaryPreviewWithEnv(env, spec.codexSetting)
			if spec.ResolveErr == nil && strings.TrimSpace(spec.Resolved.Path) != "" {
				if strings.TrimSpace(spec.Resolved.RealPath) == "" {
					spec.Resolved.RealPath = canonicalSymlinkOrClean(spec.Resolved.Path)
				} else {
					spec.Resolved.RealPath = filepath.Clean(spec.Resolved.RealPath)
				}
			}
		case agentproto.BackendClaude:
			spec.DisplayName, spec.EnvOverrideKey = "Claude", config.ClaudeBinaryEnv
			spec.ConfiguredPath = strings.TrimSpace(loaded.Config.Claude.BinaryPath)
			spec.Resolved, spec.ResolveErr = resolveClaudeForRequirements(env, spec.ConfiguredPath)
		case agentproto.BackendOpenCode:
			spec.DisplayName, spec.EnvOverrideKey = "OpenCode", config.OpenCodeBinaryEnv
			spec.ConfiguredPath = strings.TrimSpace(loaded.Config.OpenCode.BinaryPath)
			spec.Resolved, spec.ResolveErr = resolveOpenCodeForRequirements(env, spec.ConfiguredPath)
		case agentproto.BackendAntigravity:
			spec.DisplayName, spec.EnvOverrideKey = "Antigravity", config.AntigravityBinaryEnv
			spec.ConfiguredPath = strings.TrimSpace(loaded.Config.Antigravity.BinaryPath)
			spec.Resolved, spec.ResolveErr = resolveAntigravityForRequirements(env, spec.ConfiguredPath)
		case agentproto.BackendDeepSeek:
			spec.DisplayName, spec.EnvOverrideKey = "DeepSeek Harness", config.DeepSeekConfiguredBinaryEnv
			spec.ConfiguredPath = strings.TrimSpace(loaded.Config.DeepSeek.BinaryPath)
			spec.Resolved, spec.ResolveErr = resolveDeepSeekForRequirements(env, spec.ConfiguredPath)
		}
		specs[b] = spec
	}
	return specs
}

func buildBackendRuntimeInfos(baseEnv []string, specs []backendRuntimeProbeSpec, includeBackendVersions bool) []backendRuntimeInfo {
	out := make([]backendRuntimeInfo, len(specs))
	var wg sync.WaitGroup
	for i, spec := range specs {
		mode, envKey := backendResolutionMode(baseEnv, spec)
		info := backendRuntimeInfo{
			Backend:             spec.Backend,
			DisplayName:         spec.DisplayName,
			Available:           spec.ResolveErr == nil && strings.TrimSpace(spec.Resolved.Path) != "",
			Mode:                mode,
			ConfiguredPath:      strings.TrimSpace(spec.ConfiguredPath),
			StaleConfiguredPath: strings.TrimSpace(spec.Resolved.StaleConfiguredPath),
			EnvKey:              strings.TrimSpace(envKey),
			ResolvedPath:        strings.TrimSpace(spec.Resolved.Path),
			RealPath:            strings.TrimSpace(spec.Resolved.RealPath),
			Source:              string(spec.Resolved.Source),
			Warning:             strings.TrimSpace(spec.Resolved.FallbackWarning),
			Error:               errorDetail(spec.ResolveErr),
			UpdateHint:          backendUpdateHint(spec.Backend),
		}
		if info.RealPath == "" && info.ResolvedPath != "" {
			info.RealPath = canonicalSymlinkOrClean(info.ResolvedPath)
		}
		if info.Available {
			info.fingerprint = spec.fingerprint()
		}
		out[i] = info
		if info.Available && includeBackendVersions {
			idx := i
			binaryPath := info.ResolvedPath
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
				defer cancel()
				out[idx].Version = probeCLIVersionString(ctx, binaryPath, baseEnv)
			}()
		}
	}
	wg.Wait()
	return out
}

func lookupRuntimeEnv(env []string, key string) string {
	if runtime.GOOS == "windows" {
		return envutil.LookupFoldOrEmpty(env, key)
	}
	return envutil.LookupOrEmpty(env, key)
}

func backendResolutionMode(baseEnv []string, spec backendRuntimeProbeSpec) (string, string) {
	if envKey := strings.TrimSpace(spec.Resolved.EnvKey); envKey != "" {
		return "env_override", envKey
	}
	if spec.EnvOverrideKey != "" && strings.TrimSpace(lookupRuntimeEnv(baseEnv, spec.EnvOverrideKey)) != "" {
		return "env_override", spec.EnvOverrideKey
	}
	if spec.Backend == string(agentproto.BackendAntigravity) {
		for _, k := range []string{config.AntigravityConfiguredBinaryEnv, config.AntigravityBinaryEnv, config.AntigravityAltBinaryEnv} {
			if strings.TrimSpace(lookupRuntimeEnv(baseEnv, k)) != "" {
				return "env_override", k
			}
		}
	}
	if spec.Backend == string(agentproto.BackendDeepSeek) {
		for _, k := range []string{config.DeepSeekConfiguredBinaryEnv, config.DeepSeekBinaryEnv, config.DeepSeekAltBinaryEnv} {
			if strings.TrimSpace(lookupRuntimeEnv(baseEnv, k)) != "" {
				return "env_override", k
			}
		}
	}
	if spec.Resolved.Source == config.BinarySourceEnvOverride {
		return "env_override", spec.EnvOverrideKey
	}
	if spec.Resolved.Source == config.BinarySourceConfigOverride || strings.TrimSpace(spec.ConfiguredPath) != "" {
		return "manual_config", ""
	}
	return "follow_shell", ""
}

func probeCLIVersionString(ctx context.Context, binaryPath string, baseEnv []string) string {
	binaryPath = strings.TrimSpace(binaryPath)
	if binaryPath == "" {
		return ""
	}
	cmd := execlaunch.CommandContextWithEnv(ctx, binaryPath, baseEnv, "--version")
	cmd.Stdin = nil
	stdout := xutil.NewLimitedUTF8Buffer(512)
	stderr := xutil.NewLimitedUTF8Buffer(512)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return ""
	}
	return parseCLIVersionString(stdout.String() + "\n" + stderr.String())
}

func parseCLIVersionString(raw string) string {
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		for _, field := range strings.Fields(line) {
			candidate := strings.TrimPrefix(strings.Trim(field, "(),[]"), "v")
			if looksLikeVersionToken(candidate) {
				return candidate
			}
		}
		return line
	}
	return ""
}

func looksLikeVersionToken(token string) bool {
	if len(token) < 3 || token[0] < '0' || token[0] > '9' {
		return false
	}
	return strings.Count(token, ".") >= 1
}

func resolveClaudeForRequirements(baseEnv []string, configured string) (config.ResolvedBackendBinary, error) {
	if reflect.ValueOf(resolveClaudeBinaryForRuntimeRequirements).Pointer() != reflect.ValueOf(config.ResolveClaudeBinary).Pointer() {
		resolved, err := resolveClaudeBinaryForRuntimeRequirements(baseEnv)
		if err != nil {
			return config.ResolvedBackendBinary{}, err
		}
		return config.ResolvedBackendBinary{
			Path:     resolved,
			RealPath: canonicalExecutablePath(resolved),
			Source:   config.BinarySourceUserShellPATH,
		}, nil
	}
	return config.ResolveClaudeBinaryWithStaleFallback(baseEnv, configured)
}

func resolveOpenCodeForRequirements(baseEnv []string, configured string) (config.ResolvedBackendBinary, error) {
	if reflect.ValueOf(resolveOpenCodeBinaryForRuntimeRequirements).Pointer() != reflect.ValueOf(config.ResolveOpenCodeBinary).Pointer() {
		resolved, err := resolveOpenCodeBinaryForRuntimeRequirements(baseEnv, configured)
		if err != nil {
			return config.ResolvedBackendBinary{}, err
		}
		return config.ResolvedBackendBinary{
			Path:     resolved,
			RealPath: canonicalExecutablePath(resolved),
			Source:   config.BinarySourceUserShellPATH,
		}, nil
	}
	return config.ResolveOpenCodeBinaryWithStaleFallback(baseEnv, configured)
}

func resolveAntigravityForRequirements(baseEnv []string, configured string) (config.ResolvedBackendBinary, error) {
	if reflect.ValueOf(resolveAntigravityBinaryForRuntimeRequirements).Pointer() != reflect.ValueOf(config.ResolveAntigravityBinary).Pointer() {
		resolved, err := resolveAntigravityBinaryForRuntimeRequirements(baseEnv, configured)
		if err != nil {
			return config.ResolvedBackendBinary{}, err
		}
		return config.ResolvedBackendBinary{
			Path:     resolved,
			RealPath: canonicalExecutablePath(resolved),
			Source:   config.BinarySourceUserShellPATH,
		}, nil
	}
	return config.ResolveAntigravityBinaryWithStaleFallback(baseEnv, configured)
}

func (a *App) validateConfiguredBackendBinaryInput(backend agentproto.Backend, baseEnv []string, nextPath string) *apiError {
	if nextPath == "" {
		return nil
	}
	if !filepath.IsAbs(nextPath) {
		return &apiError{
			Code:    "binary_path_relative",
			Message: "指定的 CLI 路径必须是绝对路径",
			Details: nextPath,
		}
	}
	resolved, err := resolveConfiguredBackendForValidation(backend, baseEnv, nextPath)
	if errors.Is(err, config.ErrSelfExecutableLoop) {
		return &apiError{
			Code:    "binary_path_self_loop",
			Message: "指定的 CLI 路径指向当前 codex-remote 本身，会形成递归启动",
			Details: err.Error(),
		}
	}
	if err != nil {
		return &apiError{
			Code:    "binary_path_invalid",
			Message: "指定的 CLI 路径不可执行或不存在",
			Details: err.Error(),
		}
	}
	if currentBinary, binErr := a.currentBinaryPath(); binErr == nil && strings.TrimSpace(currentBinary) != "" &&
		(sameExecutablePath(currentBinary, resolved.Path) || sameExecutablePath(currentBinary, resolved.RealPath)) {
		return &apiError{
			Code:    "binary_path_self_loop",
			Message: "指定的 CLI 路径指向当前 codex-remote 本身，会形成递归启动",
			Details: resolved.Path,
		}
	}
	if backend == agentproto.BackendCodex {
		if wrapper.LooksLikeVSCodeBundleCodexPath(resolved.Path) || wrapper.LooksLikeVSCodeBundleCodexPath(resolved.RealPath) {
			return &apiError{
				Code:    "binary_path_vscode_bundle",
				Message: "不能把独立 Codex 路径手动指向 VS Code 扩展内置二进制",
				Details: resolved.Path,
			}
		}
		if wrapper.LooksLikeLegacyManagedCodexPath(nextPath) || wrapper.LooksLikeLegacyManagedCodexPath(resolved.Path) || wrapper.LooksLikeLegacyManagedCodexPath(resolved.RealPath) {
			return &apiError{
				Code:    "binary_path_legacy_managed",
				Message: "不能把独立 Codex 路径手动指向已废弃的托管运行时目录",
				Details: nextPath,
			}
		}
	}
	return nil
}

func checkBackendBinaryRequirement(id, title, subject, resolved string, resolveErr error) (runtimeRequirementCheck, bool) {
	if resolveErr != nil || strings.TrimSpace(resolved) == "" {
		return runtimeRequirementCheck{
			ID:      id,
			Title:   title,
			Status:  runtimeRequirementStatusFail,
			Summary: "当前服务环境下无法解析 " + subject + " 可执行文件。",
			Detail:  errorDetail(resolveErr),
		}, false
	}
	return runtimeRequirementCheck{
		ID:      id,
		Title:   title,
		Status:  runtimeRequirementStatusPass,
		Summary: "当前服务环境下可以解析 " + subject + " 可执行文件。",
		Detail:  resolved,
	}, true
}

func errorDetail(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func resolvedCodexRealBinarySettingWithEnv(loaded config.LoadedAppConfig, baseEnv []string) (string, string) {
	if value := strings.TrimSpace(lookupRuntimeEnv(baseEnv, config.CodexRealBinaryEnv)); value != "" {
		return value, "env_override"
	}
	if value := strings.TrimSpace(loaded.Config.Wrapper.CodexRealBinary); value != "" {
		return value, "config"
	}
	return config.DefaultAppConfig().Wrapper.CodexRealBinary, "default"
}

func codexBinaryLookupMode(value string) string {
	trimmed := strings.TrimSpace(value)
	switch {
	case trimmed == "":
		return ""
	case filepath.IsAbs(trimmed):
		return "absolute"
	case strings.Contains(trimmed, "/") || strings.Contains(trimmed, `\`):
		return "explicit_relative"
	default:
		return "path_search"
	}
}

func canonicalSymlinkOrClean(path string) string {
	return canonicalExecutablePath(path)
}

func canonicalExecutablePath(path string) string {
	path = filepath.Clean(strings.TrimSpace(path))
	if path == "" {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil && strings.TrimSpace(resolved) != "" {
		path = resolved
	}
	return filepath.Clean(path)
}

func sameExecutablePath(left, right string) bool {
	left = canonicalExecutablePath(left)
	right = canonicalExecutablePath(right)
	return pathcompare.SameCleanPlatformPath(left, right)
}

func probeCodexLiveBackendRuntimeInfo(baseEnv []string, codexBinary string, allowSubprocess bool) backendRuntimeInfo {
	info := backendRuntimeInfo{
		Backend:     string(agentproto.BackendCodexLive),
		DisplayName: "Codex Live",
		Mode:        "shared_daemon",
		Source:      "codex_daemon",
		UpdateHint:  "直连本机共享 Codex Daemon（复用 Codex CLI 二进制与宿主机 ~/.codex，无需单独配置路径）。",
	}
	var (
		res codexdaemon.DaemonInfo
		err error
	)
	if allowSubprocess {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		res, err = codexdaemon.Probe(ctx, codexBinary, baseEnv)
	} else if sock := strings.TrimSpace(lookupRuntimeEnv(baseEnv, codexdaemon.SocketOverrideEnv)); sock != "" {
		res = codexdaemon.DaemonInfo{Running: true, SocketPath: sock}
	}
	info.Available = res.Running
	info.ResolvedPath = strings.TrimSpace(res.SocketPath)
	info.Version = xutil.FirstNonEmpty(strings.TrimSpace(res.AppServerVersion), strings.TrimSpace(res.CLIVersion))
	if !info.Available {
		errText := ""
		if err != nil {
			errText = err.Error()
		}
		info.Error = xutil.FirstNonEmpty(
			strings.TrimSpace(res.Reason),
			strings.TrimSpace(errText),
			"未检测到运行中的 Codex Daemon，请先启动 Codex Desktop / VS Code 或运行 `codex app-server daemon start`。",
		)
	}
	return info
}
