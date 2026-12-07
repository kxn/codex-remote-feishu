package wrapper

import (
	"context"
	"os"
	"strings"
	"sync"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
)

type deepseekBackendRuntime struct {
	*opencodeBackendRuntime
	patchMu        sync.Mutex
	tempPatchFiles []string
}

func newDeepSeekBackendRuntime(cfg Config) *deepseekBackendRuntime {
	probeDir := state.InternalCatalogProbeWorkspaceDir()
	_ = os.MkdirAll(probeDir, 0o700)
	return &deepseekBackendRuntime{
		opencodeBackendRuntime: &opencodeBackendRuntime{
			translator: acpadapter.NewTranslatorWithOptions(cfg.InstanceID, cfg.WorkspaceRoot, acpadapter.TranslatorOptions{
				Dialect:       acpadapter.DialectDeepSeek,
				ProbeCWD:      probeDir,
				InitialModel:  strings.TrimSpace(cfg.DeepSeekModel),
				InitialEffort: strings.TrimSpace(cfg.DeepSeekEffort),
			}),
		},
	}
}

func (r *deepseekBackendRuntime) Backend() agentproto.Backend {
	return agentproto.BackendDeepSeek
}

func (r *deepseekBackendRuntime) Capabilities() agentproto.Capabilities {
	return agentproto.DefaultCapabilitiesForBackend(agentproto.BackendDeepSeek)
}

func (r *deepseekBackendRuntime) Launch(ctx context.Context, app *App, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) (*childSession, error) {
	if app == nil {
		return nil, nil
	}
	return app.launchDeepSeekChildSession(ctx, rawLogger, reportProblem, r)
}

func (r *deepseekBackendRuntime) PrepareChildRestart(string, agentproto.PromptDispatchPlan, *agentproto.CodexResumePolicy) error {
	if r == nil || r.opencodeBackendRuntime == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.translator != nil {
		r.translator.ResetForChildRestart()
	}
	return nil
}

func (r *deepseekBackendRuntime) trackTempPatchFile(path string) {
	path = strings.TrimSpace(path)
	if r == nil || path == "" {
		return
	}
	r.patchMu.Lock()
	defer r.patchMu.Unlock()
	r.tempPatchFiles = append(r.tempPatchFiles, path)
}

func (r *deepseekBackendRuntime) Cleanup() {
	if r == nil {
		return
	}
	r.patchMu.Lock()
	files := append([]string(nil), r.tempPatchFiles...)
	r.tempPatchFiles = nil
	r.patchMu.Unlock()
	for _, path := range files {
		if strings.TrimSpace(path) != "" {
			_ = os.Remove(path)
		}
	}
}
