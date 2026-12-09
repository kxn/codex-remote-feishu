package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
	"github.com/kxn/codex-remote-feishu/internal/core/netutil"
	"github.com/kxn/codex-remote-feishu/internal/core/relayurl"
	"github.com/kxn/codex-remote-feishu/internal/pathscope"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	currentConfigVersion = 2

	defaultRelayListenHost                   = "127.0.0.1"
	defaultRelayListenPort                   = 9500
	defaultAdminListenHost                   = "127.0.0.1"
	defaultAdminListenPort                   = 9501
	defaultToolListenHost                    = "127.0.0.1"
	defaultToolListenPort                    = 9502
	defaultPprofListenHost                   = "127.0.0.1"
	defaultPprofListenPort                   = 17501
	defaultPreviewRootName                   = "Codex Remote Previews"
	defaultTryCloudflareLaunchTimeoutSeconds = 60
)

type LoadedAppConfig struct {
	Path   string
	Config AppConfig
}

type AppConfig struct {
	Version            int                        `json:"version"`
	Relay              RelaySettings              `json:"relay"`
	Admin              AdminSettings              `json:"admin"`
	Tool               ToolSettings               `json:"tool,omitempty"`
	ExternalAccess     ExternalAccessSettings     `json:"externalAccess,omitempty"`
	NodeHub            NodeHubSettings            `json:"nodeHub,omitempty"`
	Wrapper            WrapperSettings            `json:"wrapper"`
	Codex              CodexSettings              `json:"codex,omitempty"`
	Claude             ClaudeSettings             `json:"claude,omitempty"`
	OpenCode           OpenCodeSettings           `json:"openCode,omitempty"`
	Antigravity        AntigravitySettings        `json:"antigravity,omitempty"`
	DeepSeek           DeepSeekSettings           `json:"deepseek,omitempty"`
	ModelProviders     []ModelProviderConfig      `json:"modelProviders,omitempty"`
	Feishu             FeishuSettings             `json:"feishu"`
	SingleChatDefaults SingleChatDefaultsSettings `json:"singleChatDefaults,omitempty"`
	VisionAssist       VisionAssistSettings       `json:"visionAssist,omitempty"`
	Debug              DebugSettings              `json:"debug"`
	Storage            StorageSettings            `json:"storage,omitempty"`
}

type RelaySettings struct {
	ServerURL  string `json:"serverURL,omitempty"`
	ListenHost string `json:"listenHost,omitempty"`
	ListenPort int    `json:"listenPort,omitempty"`
}

type AdminSettings struct {
	ListenHost      string                  `json:"listenHost,omitempty"`
	ListenPort      int                     `json:"listenPort,omitempty"`
	AutoOpenBrowser *bool                   `json:"autoOpenBrowser,omitempty"`
	Onboarding      AdminOnboardingSettings `json:"onboarding,omitempty"`
}

type AdminOnboardingSettings struct {
	Apps                       map[string]FeishuAppOnboardingState `json:"apps,omitempty"`
	AutostartDecision          *OnboardingDecision                 `json:"autostartDecision,omitempty"`
	VSCodeDecision             *OnboardingDecision                 `json:"vscodeDecision,omitempty"`
	MachineIntegrationReviewed bool                                `json:"machineIntegrationReviewed,omitempty"`
}

type OnboardingDecision struct {
	Value     string     `json:"value,omitempty"`
	DecidedAt *time.Time `json:"decidedAt,omitempty"`
}

type FeishuAppOnboardingState struct {
	AutoConfigDecision *OnboardingDecision `json:"autoConfigDecision,omitempty"`
	MenuDecision       *OnboardingDecision `json:"menuDecision,omitempty"`
}

type ToolSettings struct {
	ListenHost string `json:"listenHost,omitempty"`
	ListenPort int    `json:"listenPort,omitempty"`
}

// VisionAssistSettings 是视觉辅助（describe_image）背后的辅助模型端点配置。
type VisionAssistSettings struct {
	ProviderID string `json:"providerId,omitempty"`
	Protocol   string `json:"protocol,omitempty"`
	BaseURL    string `json:"baseURL,omitempty"`
	APIKey     string `json:"apiKey,omitempty"`
	Model      string `json:"model,omitempty"`
}

type ExternalAccessSettings struct {
	ListenHost               string                         `json:"listenHost,omitempty"`
	ListenPort               int                            `json:"listenPort,omitempty"`
	NetworkMode              string                         `json:"networkMode,omitempty"`
	DefaultLinkTTLSeconds    int                            `json:"defaultLinkTTLSeconds,omitempty"`
	DefaultSessionTTLSeconds int                            `json:"defaultSessionTTLSeconds,omitempty"`
	Provider                 ExternalAccessProviderSettings `json:"provider,omitempty"`
}

type ExternalAccessProviderSettings struct {
	Kind          string                `json:"kind,omitempty"`
	LazyStart     *bool                 `json:"lazyStart,omitempty"`
	TryCloudflare TryCloudflareSettings `json:"tryCloudflare,omitempty"`
}

type TryCloudflareSettings struct {
	BinaryPath           string `json:"binaryPath,omitempty"`
	LaunchTimeoutSeconds int    `json:"launchTimeoutSeconds,omitempty"`
	MetricsPort          int    `json:"metricsPort,omitempty"`
	LogPath              string `json:"logPath,omitempty"`
}

type WrapperSettings struct {
	CodexRealBinary string `json:"codexRealBinary,omitempty"`
	NameMode        string `json:"nameMode,omitempty"`
}

type FeishuSettings struct {
	UseSystemProxy bool              `json:"useSystemProxy,omitempty"`
	Apps           []FeishuAppConfig `json:"apps,omitempty"`
}

type FeishuAppConfig struct {
	ID         string     `json:"id,omitempty"`
	Name       string     `json:"name,omitempty"`
	AppID      string     `json:"appId,omitempty"`
	AppSecret  string     `json:"appSecret,omitempty"`
	Enabled    *bool      `json:"enabled,omitempty"`
	VerifiedAt *time.Time `json:"verifiedAt,omitempty"`
}

type DebugSettings struct {
	RelayFlow bool           `json:"relayFlow,omitempty"`
	RelayRaw  bool           `json:"relayRaw,omitempty"`
	Pprof     *PprofSettings `json:"pprof,omitempty"`
}

type PprofSettings struct {
	Enabled    bool   `json:"enabled,omitempty"`
	ListenHost string `json:"listenHost,omitempty"`
	ListenPort int    `json:"listenPort,omitempty"`
}

type StorageSettings struct {
	ImageStagingDir       string `json:"imageStagingDir,omitempty"`
	PreviewStatePath      string `json:"previewStatePath,omitempty"`
	PreviewRootFolderName string `json:"previewRootFolderName,omitempty"`
}

func DefaultConfigPath() string {
	return chooseNonEmpty(
		os.Getenv(UnifiedConfigEnvPath),
		xdgConfigPath("codex-remote", "config.json"),
	)
}

func DefaultAppConfig() AppConfig {
	return AppConfig{
		Version: currentConfigVersion,
		Relay: RelaySettings{
			ServerURL:  defaultRelayServerURL(defaultRelayListenPort),
			ListenHost: defaultRelayListenHost,
			ListenPort: defaultRelayListenPort,
		},
		Admin: AdminSettings{
			ListenHost:      defaultAdminListenHost,
			ListenPort:      defaultAdminListenPort,
			AutoOpenBrowser: xutil.BoolPtr(true),
		},
		Tool: ToolSettings{
			ListenHost: defaultToolListenHost,
			ListenPort: defaultToolListenPort,
		},
		ExternalAccess: ExternalAccessSettings{
			ListenHost:               defaultAdminListenHost,
			ListenPort:               9512,
			NetworkMode:              "wan",
			DefaultLinkTTLSeconds:    600,
			DefaultSessionTTLSeconds: 1800,
			Provider: ExternalAccessProviderSettings{
				Kind:      "trycloudflare",
				LazyStart: xutil.BoolPtr(true),
				TryCloudflare: TryCloudflareSettings{
					LaunchTimeoutSeconds: defaultTryCloudflareLaunchTimeoutSeconds,
				},
			},
		},
		Wrapper: WrapperSettings{
			CodexRealBinary: "codex",
			NameMode:        "workspace_basename",
		},
		NodeHub: DefaultNodeHubSettings(),
		Storage: StorageSettings{
			PreviewRootFolderName: defaultPreviewRootName,
		},
	}
}

func LoadAppConfig() (LoadedAppConfig, error) {
	return LoadAppConfigAtPath(DefaultConfigPath())
}

func LoadAppConfigAtPath(targetPath string) (LoadedAppConfig, error) {
	targetPath = chooseNonEmpty(targetPath, xdgConfigPath("codex-remote", "config.json"))
	return loadAppConfig(targetPath)
}

func WriteAppConfig(path string, cfg AppConfig) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("config path is required")
	}
	if err := pathscope.EnsureWritePath(path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := ValidateModelProviders(cfg.ModelProviders); err != nil {
		return err
	}
	if err := ValidateCodexAPIProfileRecords(cfg.Codex.Profiles); err != nil {
		return err
	}
	if err := ValidateOpenCodeAPIProfileRecords(cfg.OpenCode.Profiles); err != nil {
		return err
	}
	if err := ValidateAntigravityProfiles(cfg.Antigravity.Profiles); err != nil {
		return err
	}
	if err := ValidateDeepSeekProfiles(cfg.DeepSeek.Profiles); err != nil {
		return err
	}
	if err := ValidateNodeHubSettings(cfg.NodeHub); err != nil {
		return err
	}
	cfg = cfg.normalized()
	cfg.Codex.Providers = nil
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return atomicfile.Write(path, raw, 0o600)
}

func SelectRuntimeFeishuApp(apps []FeishuAppConfig) FeishuAppConfig {
	for _, app := range apps {
		if feishuAppEnabled(app) {
			return app
		}
	}
	if len(apps) > 0 {
		return apps[0]
	}
	return FeishuAppConfig{}
}

func loadAppConfig(targetPath string) (LoadedAppConfig, error) {
	targetPath = strings.TrimSpace(targetPath)
	if targetPath == "" {
		return LoadedAppConfig{}, fmt.Errorf("config path is required")
	}
	if isLegacyConfigFilename(filepath.Base(targetPath)) {
		return LoadedAppConfig{}, unsupportedLegacyConfigPathError(targetPath)
	}

	if fileExists(targetPath) {
		cfg, err := readConfigFile(targetPath)
		if err != nil {
			return LoadedAppConfig{}, err
		}
		return LoadedAppConfig{Path: targetPath, Config: cfg}, nil
	}
	if legacyPaths := detectLegacyConfigFiles(filepath.Dir(targetPath)); len(legacyPaths) > 0 {
		return LoadedAppConfig{}, unsupportedLegacyConfigFilesError(legacyPaths)
	}
	return LoadedAppConfig{Path: targetPath, Config: DefaultAppConfig()}, nil
}

func readConfigFile(path string) (AppConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return AppConfig{}, err
	}
	var cfg AppConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		if isLegacyConfigFilename(filepath.Base(path)) {
			return AppConfig{}, unsupportedLegacyConfigPathError(path)
		}
		return AppConfig{}, fmt.Errorf("parse json config %s: %w", path, err)
	}
	if err := ValidateModelProviders(cfg.ModelProviders); err != nil {
		return AppConfig{}, fmt.Errorf("validate model providers %s: %w", path, err)
	}
	if err := ValidateCodexAPIProfileRecords(cfg.Codex.Profiles); err != nil {
		return AppConfig{}, fmt.Errorf("validate codex profile catalog %s: %w", path, err)
	}
	if err := ValidateOpenCodeAPIProfileRecords(cfg.OpenCode.Profiles); err != nil {
		return AppConfig{}, fmt.Errorf("validate opencode profile catalog %s: %w", path, err)
	}
	if err := ValidateAntigravityProfiles(cfg.Antigravity.Profiles); err != nil {
		return AppConfig{}, fmt.Errorf("validate antigravity profile catalog %s: %w", path, err)
	}
	if err := ValidateDeepSeekProfiles(cfg.DeepSeek.Profiles); err != nil {
		return AppConfig{}, fmt.Errorf("validate deepseek profile catalog %s: %w", path, err)
	}
	if err := ValidateNodeHubSettings(cfg.NodeHub); err != nil {
		return AppConfig{}, fmt.Errorf("validate node hub settings %s: %w", path, err)
	}
	return cfg.normalized(), nil
}

func detectLegacyConfigFiles(dir string) []string {
	dir = strings.TrimSpace(dir)
	if dir == "" || dir == "." {
		return nil
	}
	candidates := []string{
		filepath.Join(dir, "config.env"),
		filepath.Join(dir, "wrapper.env"),
		filepath.Join(dir, "services.env"),
	}
	found := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if fileExists(candidate) {
			found = append(found, candidate)
		}
	}
	return found
}

func isLegacyConfigFilename(name string) bool {
	switch strings.TrimSpace(name) {
	case "config.env", "wrapper.env", "services.env":
		return true
	default:
		return false
	}
}

func unsupportedLegacyConfigPathError(path string) error {
	return fmt.Errorf("legacy env config file %s is no longer supported; move settings into config.json", filepath.Clean(path))
}

func unsupportedLegacyConfigFilesError(paths []string) error {
	cleaned := make([]string, 0, len(paths))
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		cleaned = append(cleaned, filepath.Clean(path))
	}
	return fmt.Errorf("legacy env config files are no longer supported; remove or migrate them to config.json: %s", strings.Join(cleaned, ", "))
}

func chooseInt(value string, fallback int) int {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func defaultRelayServerURL(port int) string {
	if port <= 0 {
		port = defaultRelayListenPort
	}
	return fmt.Sprintf("ws://127.0.0.1:%d%s", port, relayurl.AgentPath)
}

func feishuAppEnabled(app FeishuAppConfig) bool {
	return app.Enabled == nil || *app.Enabled
}

func (cfg AppConfig) normalized() AppConfig {
	defaults := DefaultAppConfig()

	if cfg.Version <= 0 {
		cfg.Version = defaults.Version
	}

	if strings.TrimSpace(cfg.Relay.ListenHost) == "" {
		cfg.Relay.ListenHost = defaults.Relay.ListenHost
	}
	if cfg.Relay.ListenPort <= 0 {
		cfg.Relay.ListenPort = defaults.Relay.ListenPort
	}
	if strings.TrimSpace(cfg.Relay.ServerURL) == "" {
		cfg.Relay.ServerURL = defaultRelayServerURL(cfg.Relay.ListenPort)
	}

	if strings.TrimSpace(cfg.Admin.ListenHost) == "" {
		cfg.Admin.ListenHost = defaults.Admin.ListenHost
	}
	if cfg.Admin.ListenPort <= 0 {
		cfg.Admin.ListenPort = defaults.Admin.ListenPort
	}
	if cfg.Admin.AutoOpenBrowser == nil {
		cfg.Admin.AutoOpenBrowser = xutil.BoolPtr(*defaults.Admin.AutoOpenBrowser)
	}

	if strings.TrimSpace(cfg.Tool.ListenHost) == "" {
		cfg.Tool.ListenHost = defaults.Tool.ListenHost
	}
	if cfg.Tool.ListenPort <= 0 {
		cfg.Tool.ListenPort = defaults.Tool.ListenPort
	}

	if strings.TrimSpace(cfg.ExternalAccess.ListenHost) == "" {
		cfg.ExternalAccess.ListenHost = defaults.ExternalAccess.ListenHost
	}
	if cfg.ExternalAccess.ListenPort <= 0 {
		cfg.ExternalAccess.ListenPort = defaults.ExternalAccess.ListenPort
	}
	cfg.ExternalAccess.NetworkMode = normalizeExternalAccessNetworkMode(cfg.ExternalAccess.NetworkMode)
	if cfg.ExternalAccess.NetworkMode == "" {
		cfg.ExternalAccess.NetworkMode = defaults.ExternalAccess.NetworkMode
	}
	if cfg.ExternalAccess.DefaultLinkTTLSeconds <= 0 {
		cfg.ExternalAccess.DefaultLinkTTLSeconds = defaults.ExternalAccess.DefaultLinkTTLSeconds
	}
	if cfg.ExternalAccess.DefaultSessionTTLSeconds <= 0 {
		cfg.ExternalAccess.DefaultSessionTTLSeconds = defaults.ExternalAccess.DefaultSessionTTLSeconds
	}
	if strings.TrimSpace(cfg.ExternalAccess.Provider.Kind) == "" {
		cfg.ExternalAccess.Provider.Kind = defaults.ExternalAccess.Provider.Kind
	}
	if cfg.ExternalAccess.Provider.LazyStart == nil {
		cfg.ExternalAccess.Provider.LazyStart = xutil.BoolPtr(*defaults.ExternalAccess.Provider.LazyStart)
	}
	if cfg.ExternalAccess.Provider.TryCloudflare.LaunchTimeoutSeconds <= 0 {
		cfg.ExternalAccess.Provider.TryCloudflare.LaunchTimeoutSeconds = defaults.ExternalAccess.Provider.TryCloudflare.LaunchTimeoutSeconds
	}

	if strings.TrimSpace(cfg.Wrapper.CodexRealBinary) == "" {
		cfg.Wrapper.CodexRealBinary = defaults.Wrapper.CodexRealBinary
	}
	if strings.TrimSpace(cfg.Wrapper.NameMode) == "" {
		cfg.Wrapper.NameMode = defaults.Wrapper.NameMode
	}

	cfg.ModelProviders = NormalizeModelProviders(cfg.ModelProviders)
	cfg.Codex.Providers = NormalizeLegacyCodexProviders(cfg.Codex.Providers)
	cfg.Codex.Profiles = NormalizeCodexAPIProfileRecords(cfg.Codex.Profiles)
	cfg.Claude.BinaryPath = strings.TrimSpace(cfg.Claude.BinaryPath)
	cfg.Claude.Profiles = NormalizeClaudeProfiles(cfg.Claude.Profiles)
	cfg.OpenCode.BinaryPath = strings.TrimSpace(cfg.OpenCode.BinaryPath)
	cfg.OpenCode.Profiles = NormalizeOpenCodeAPIProfileRecords(cfg.OpenCode.Profiles)
	cfg.Antigravity.BinaryPath = strings.TrimSpace(cfg.Antigravity.BinaryPath)
	cfg.Antigravity.StateDBPath = strings.TrimSpace(cfg.Antigravity.StateDBPath)
	cfg.Antigravity.PromptInjectionMode = NormalizeAntigravityPromptInjectionMode(cfg.Antigravity.PromptInjectionMode)
	cfg.Antigravity.Profiles = NormalizeAntigravityProfiles(cfg.Antigravity.Profiles)
	cfg.DeepSeek.BinaryPath = strings.TrimSpace(cfg.DeepSeek.BinaryPath)
	cfg.DeepSeek.HomeDir = strings.TrimSpace(cfg.DeepSeek.HomeDir)
	cfg.DeepSeek.Profiles = NormalizeDeepSeekProfiles(cfg.DeepSeek.Profiles)

	if cfg.Debug.Pprof != nil {
		normalized := cfg.Debug.Pprof.normalized()
		if normalized.isZero() {
			cfg.Debug.Pprof = nil
		} else {
			cfg.Debug.Pprof = &normalized
		}
	}

	if strings.TrimSpace(cfg.Storage.PreviewRootFolderName) == "" {
		cfg.Storage.PreviewRootFolderName = defaults.Storage.PreviewRootFolderName
	}
	cfg.NodeHub = cfg.NodeHub.normalized()
	cfg.SingleChatDefaults = cfg.SingleChatDefaults.normalized()

	return cfg
}

func normalizeExternalAccessNetworkMode(value string) string {
	mode := strings.ToLower(strings.TrimSpace(value))
	switch {
	case mode == "":
		return ""
	case mode == "wan", mode == "local":
		return mode
	case strings.HasPrefix(mode, "lan:"):
		host := strings.TrimSpace(strings.TrimPrefix(mode, "lan:"))
		if netutil.IsLANHost(host) {
			return "lan:" + host
		}
	}
	return "local"
}

func (cfg PprofSettings) normalized() PprofSettings {
	if !cfg.Enabled {
		return cfg
	}
	if strings.TrimSpace(cfg.ListenHost) == "" {
		cfg.ListenHost = defaultPprofListenHost
	}
	if cfg.ListenPort <= 0 {
		cfg.ListenPort = defaultPprofListenPort
	}
	return cfg
}

func (cfg PprofSettings) isZero() bool {
	return !cfg.Enabled && strings.TrimSpace(cfg.ListenHost) == "" && cfg.ListenPort <= 0
}
