package agentproto

import "strings"

type Backend string

const (
	BackendCodex       Backend = "codex"
	BackendCodexLive   Backend = "codex-live"
	BackendClaude      Backend = "claude"
	BackendOpenCode    Backend = "opencode"
	BackendAntigravity Backend = "antigravity"
	BackendDeepSeek    Backend = "deepseek"
)

func NormalizeBackend(value Backend) Backend {
	switch strings.ToLower(strings.TrimSpace(string(value))) {
	case string(BackendCodexLive), "codex_live", "codexlive", "live":
		return BackendCodexLive
	case string(BackendClaude):
		return BackendClaude
	case string(BackendOpenCode):
		return BackendOpenCode
	case string(BackendAntigravity), "agy":
		return BackendAntigravity
	case string(BackendDeepSeek), "dsh":
		return BackendDeepSeek
	default:
		return BackendCodex
	}
}

func ParseBackend(value Backend) (Backend, bool) {
	switch strings.ToLower(strings.TrimSpace(string(value))) {
	case "":
		return BackendCodex, true
	case string(BackendCodex):
		return BackendCodex, true
	case string(BackendCodexLive), "codex_live", "codexlive", "live":
		return BackendCodexLive, true
	case string(BackendClaude):
		return BackendClaude, true
	case string(BackendOpenCode):
		return BackendOpenCode, true
	case string(BackendAntigravity), "agy":
		return BackendAntigravity, true
	case string(BackendDeepSeek), "dsh":
		return BackendDeepSeek, true
	default:
		return "", false
	}
}

func BackendDisplayName(backend Backend) string {
	switch NormalizeBackend(backend) {
	case BackendCodexLive:
		return "Codex Live"
	case BackendClaude:
		return "Claude"
	case BackendOpenCode:
		return "OpenCode"
	case BackendAntigravity:
		return "Antigravity"
	case BackendDeepSeek:
		return "DeepSeek Harness"
	default:
		return "Codex"
	}
}

func DefaultCapabilitiesForBackend(backend Backend) Capabilities {
	switch NormalizeBackend(backend) {
	case BackendCodexLive:
		return Capabilities{
			ThreadsRefresh:     true,
			TurnSteer:          true,
			ThreadShellCommand: true,
			RequestRespond:     true,
			SessionCatalog:     true,
			ModelCatalog:       true,
			ResumeByThreadID:   true,
			PromptPrediction:   true,
		}
	case BackendClaude:
		return Capabilities{
			ThreadsRefresh:       true,
			TurnSteer:            true,
			RequestRespond:       true,
			SessionCatalog:       true,
			ResumeByThreadID:     true,
			RequiresCWDForResume: true,
		}
	case BackendOpenCode:
		return Capabilities{
			ThreadsRefresh:       true,
			RequestRespond:       true,
			SessionCatalog:       true,
			ResumeByThreadID:     true,
			RequiresCWDForResume: true,
		}
	case BackendAntigravity:
		return Capabilities{
			ThreadsRefresh:       true,
			TurnSteer:            true,
			RequestRespond:       true,
			SessionCatalog:       true,
			ModelCatalog:         true,
			ResumeByThreadID:     true,
			RequiresCWDForResume: true,
		}
	case BackendDeepSeek:
		return Capabilities{
			ThreadsRefresh:       true,
			RequestRespond:       true,
			SessionCatalog:       true,
			ModelCatalog:         true,
			ResumeByThreadID:     true,
			RequiresCWDForResume: true,
		}
	default:
		// Legacy undeclared Codex wrappers predate ModelCatalog and PromptPrediction;
		// current wrappers declare both via CapabilitiesDeclared=true.
		return Capabilities{
			ThreadsRefresh:     true,
			TurnSteer:          true,
			ThreadShellCommand: true,
			RequestRespond:     true,
			ResumeByThreadID:   true,
			VSCodeMode:         true,
		}
	}
}

func EffectiveCapabilitiesForBackend(backend Backend, caps Capabilities) Capabilities {
	base := DefaultCapabilitiesForBackend(backend)
	if caps.ThreadsRefresh {
		base.ThreadsRefresh = true
	}
	if caps.TurnSteer {
		base.TurnSteer = true
	}
	if caps.ThreadShellCommand {
		base.ThreadShellCommand = true
	}
	if caps.RequestRespond {
		base.RequestRespond = true
	}
	if caps.SessionCatalog {
		base.SessionCatalog = true
	}
	if caps.ModelCatalog {
		base.ModelCatalog = true
	}
	if caps.ResumeByThreadID {
		base.ResumeByThreadID = true
	}
	if caps.RequiresCWDForResume {
		base.RequiresCWDForResume = true
	}
	if caps.PromptPrediction {
		base.PromptPrediction = true
	}
	if caps.VSCodeMode {
		base.VSCodeMode = true
	}
	return base
}

func EffectiveHelloBackend(hello Hello) Backend {
	if backend, ok := ParseBackend(hello.Instance.Backend); ok {
		return backend
	}
	return Backend(strings.TrimSpace(string(hello.Instance.Backend)))
}

func EffectiveHelloCapabilities(hello Hello) Capabilities {
	if hello.CapabilitiesDeclared {
		return hello.Capabilities
	}
	if backend, ok := ParseBackend(hello.Instance.Backend); ok {
		return EffectiveCapabilitiesForBackend(backend, hello.Capabilities)
	}
	return hello.Capabilities
}
