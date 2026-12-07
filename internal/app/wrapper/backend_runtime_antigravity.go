package wrapper

import (
	"context"
	"os"
	"strings"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
)

type antigravityBackendRuntime struct {
	*opencodeBackendRuntime
}

func newAntigravityBackendRuntime(cfg Config) *antigravityBackendRuntime {
	promptMode := config.EffectiveAntigravityPromptInjectionMode(nil, cfg.AntigravityPromptInjectionMode)
	appendPrompt := ""
	if promptMode == config.AntigravityPromptInjectionAppend {
		appendPrompt = strings.TrimSpace(cfg.AntigravityAppendPrompt)
	}
	probeDir := state.InternalCatalogProbeWorkspaceDir()
	_ = os.MkdirAll(probeDir, 0o700)
	return &antigravityBackendRuntime{
		opencodeBackendRuntime: &opencodeBackendRuntime{
			translator: acpadapter.NewTranslatorWithOptions(cfg.InstanceID, cfg.WorkspaceRoot, acpadapter.TranslatorOptions{
				Dialect:             acpadapter.DialectAntigravity,
				ProbeCWD:            probeDir,
				PromptInjectionMode: promptMode,
				AppendSystemPrompt:  appendPrompt,
				InitialModel:        strings.TrimSpace(cfg.AntigravityModel),
				InitialEffort:       strings.TrimSpace(cfg.AntigravityEffort),
				InitialMode:         antigravityInitialACPMode(cfg.AntigravityRuntimeAccessMode),
			}),
		},
	}
}

func antigravityInitialACPMode(accessMode string) string {
	switch state.NormalizeAntigravityRuntimeAccessMode(accessMode) {
	case agentproto.AccessModeAcceptEdits:
		return "accept-edits"
	case agentproto.AccessModeAuto:
		return "auto"
	case "plan":
		return "plan"
	default:
		return "default"
	}
}

func (r *antigravityBackendRuntime) Backend() agentproto.Backend {
	return agentproto.BackendAntigravity
}

func (r *antigravityBackendRuntime) Capabilities() agentproto.Capabilities {
	return agentproto.DefaultCapabilitiesForBackend(agentproto.BackendAntigravity)
}

func (r *antigravityBackendRuntime) Launch(ctx context.Context, app *App, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) (*childSession, error) {
	if app == nil {
		return nil, nil
	}
	return app.launchAntigravityChildSession(ctx, rawLogger, reportProblem, r.translator)
}
