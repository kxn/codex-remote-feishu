package backendupgrade

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/codexupgrade"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type Backend = agentproto.Backend

const (
	BackendCodex       Backend = agentproto.BackendCodex
	BackendClaude      Backend = agentproto.BackendClaude
	BackendOpenCode    Backend = agentproto.BackendOpenCode
	BackendAntigravity Backend = agentproto.BackendAntigravity
	BackendDeepSeek    Backend = agentproto.BackendDeepSeek
)

type UpgradeStrategy string

const (
	StrategyNPMGlobal     UpgradeStrategy = "npm_global"
	StrategyCLISelfUpdate UpgradeStrategy = "cli_self_update"
	StrategyVSCodeBundle  UpgradeStrategy = "vscode_bundle"
	StrategyUnsupported   UpgradeStrategy = "unsupported"
)

func NormalizeBackend(raw string) (Backend, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "agy" {
		return BackendAntigravity, true
	}
	if trimmed == "dsh" {
		return BackendDeepSeek, true
	}
	return agentproto.ParseBackend(agentproto.Backend(trimmed))
}

func DisplayName(backend Backend) string {
	switch backend {
	case BackendCodex:
		return "Codex"
	case BackendClaude:
		return "Claude"
	case BackendOpenCode:
		return "OpenCode"
	case BackendAntigravity:
		return "Antigravity"
	case BackendDeepSeek:
		return "DeepSeek Harness"
	default:
		return string(backend)
	}
}

type InspectOptions struct {
	Backend          Backend
	ConfiguredBinary string
	Env              []string
	NPMCommand       string
	LookupLatest     bool
}

type Inspection struct {
	Backend          Backend                    `json:"backend"`
	DisplayName      string                     `json:"displayName"`
	ConfiguredBinary string                     `json:"configuredBinary,omitempty"`
	ResolvedBinary   string                     `json:"resolvedBinary,omitempty"`
	RealBinary       string                     `json:"realBinary,omitempty"`
	PackageRoot      string                     `json:"packageRoot,omitempty"`
	ExtraMatchRoots  []string                   `json:"-"`
	Source           string                     `json:"source,omitempty"`
	CurrentVersion   string                     `json:"currentVersion,omitempty"`
	LatestVersion    string                     `json:"latestVersion,omitempty"`
	TargetVersion    string                     `json:"targetVersion,omitempty"`
	Strategy         UpgradeStrategy            `json:"strategy"`
	CommandSummary   string                     `json:"commandSummary,omitempty"`
	Upgradeable      bool                       `json:"upgradeable"`
	HasUpdate        bool                       `json:"hasUpdate"`
	Problem          string                     `json:"problem,omitempty"`
	NPMCommand       string                     `json:"npmCommand,omitempty"`
	PackageName      string                     `json:"packageName,omitempty"`
	CodexInstall     *codexupgrade.Installation `json:"-"`
}

type RunResult struct {
	BeforeVersion string `json:"beforeVersion,omitempty"`
	AfterVersion  string `json:"afterVersion,omitempty"`
	BeforePath    string `json:"beforePath,omitempty"`
	AfterPath     string `json:"afterPath,omitempty"`
	Changed       bool   `json:"changed"`
	OutputTail    string `json:"outputTail,omitempty"`
}
