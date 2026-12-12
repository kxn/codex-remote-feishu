package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	codexadapter "github.com/kxn/codex-remote-feishu/internal/adapter/codex"
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/jsonrpcutil"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

const detachedModelCatalogProbeTTL = 60 * time.Second

func detachedProbeKey(backend agentproto.Backend, profileID string) string {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendCodex, agentproto.BackendCodexLive:
		if agentproto.NormalizeBackend(backend) == agentproto.BackendCodexLive {
			return "codex:default"
		}
		return "codex:" + state.NormalizeDesiredCodexProfileID(profileID)
	case agentproto.BackendAntigravity:
		return "antigravity"
	default:
		return ""
	}
}

func (a *App) maybeRefreshDetachedModelCatalogForPage(event eventcontract.Event, appLocked bool) {
	if a == nil || a.service == nil || event.Kind != eventcontract.KindPage || event.PageView == nil || event.PageView.Sealed {
		return
	}
	cmdID := strings.TrimSpace(event.PageView.CommandID)
	if cmdID != control.FeishuCommandModel && cmdID != control.FeishuCommandReasoning {
		return
	}
	if !appLocked {
		a.mu.Lock()
		defer a.mu.Unlock()
	}
	backend, profileID, ok := a.service.DetachedModelCatalogTarget(event.SurfaceSessionID)
	if !ok {
		return
	}
	if a.probeDetachedModelCatalog == nil && strings.TrimSpace(a.headlessRuntime.ConfigPath) == "" && a.admin.loadConfig == nil {
		return
	}
	key := detachedProbeKey(backend, profileID)
	if key == "" {
		return
	}
	if a.detachedModelProbeInFlight == nil {
		a.detachedModelProbeInFlight = map[string]bool{}
	}
	if a.detachedModelProbeInFlight[key] {
		return
	}
	now := time.Now().UTC()
	if fetchedAt := a.detachedModelProbeFetchedAt[key]; !fetchedAt.IsZero() && now.Sub(fetchedAt) < detachedModelCatalogProbeTTL {
		return
	}
	a.detachedModelProbeInFlight[key] = true
	probeHook := a.probeDetachedModelCatalog
	go a.runDetachedModelCatalogProbe(backend, profileID, key, probeHook)
}

func (a *App) runDetachedModelCatalogProbe(
	backend agentproto.Backend,
	profileID string,
	key string,
	probeHook func(context.Context, agentproto.Backend, string) (*agentproto.ModelCatalogSnapshot, error),
) {
	defer func() {
		a.mu.Lock()
		if a.detachedModelProbeInFlight != nil {
			delete(a.detachedModelProbeInFlight, key)
		}
		a.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	var (
		snapshot *agentproto.ModelCatalogSnapshot
		err      error
	)
	if probeHook != nil {
		snapshot, err = probeHook(ctx, backend, profileID)
	} else {
		snapshot, err = a.probeHostDetachedModelCatalog(ctx, backend, profileID)
	}
	if err != nil || snapshot == nil || snapshot.Unsupported || strings.TrimSpace(snapshot.ErrorMessage) != "" || len(snapshot.Entries) == 0 {
		return
	}

	a.mu.Lock()
	if a.detachedModelProbeFetchedAt == nil {
		a.detachedModelProbeFetchedAt = map[string]time.Time{}
	}
	a.detachedModelProbeFetchedAt[key] = time.Now().UTC()
	events := a.service.MaterializeDetachedModelCatalog(backend, profileID, snapshot)
	if len(events) > 0 {
		a.handleUIEventsLocked(context.Background(), events)
	}
	a.mu.Unlock()
}

func (a *App) probeHostDetachedModelCatalog(ctx context.Context, backend agentproto.Backend, profileID string) (*agentproto.ModelCatalogSnapshot, error) {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendCodex, agentproto.BackendCodexLive:
		if agentproto.NormalizeBackend(backend) == agentproto.BackendCodexLive {
			profileID = ""
		}
		return a.probeCodexDetachedModelCatalog(ctx, profileID)
	case agentproto.BackendAntigravity:
		return a.probeAntigravityDetachedModelCatalog(ctx)
	default:
		return nil, nil
	}
}

func (a *App) probeCodexDetachedModelCatalog(ctx context.Context, profileID string) (*agentproto.ModelCatalogSnapshot, error) {
	baseEnv := config.EnsureLoopbackNoProxy(a.effectiveHeadlessBaseEnv())
	a.mu.Lock()
	configuredBinary := strings.TrimSpace(a.headlessRuntime.CodexRealBinary)
	a.mu.Unlock()

	resolved, err := wrapper.ResolveNormalCodexBinaryPreviewWithEnv(baseEnv, configuredBinary)
	if err != nil || strings.TrimSpace(resolved.Path) == "" {
		return nil, fmt.Errorf("codex executable not found: %v", err)
	}
	env, args, err := a.applyCodexHeadlessProfileConfig(baseEnv, []string{"app-server"}, agentproto.BackendCodex, profileID)
	if err != nil {
		return nil, err
	}
	return probeCodexModelsAppServerWithEnv(ctx, resolved.Path, env, args)
}

func probeCodexModelsAppServerWithEnv(parentCtx context.Context, binaryPath string, env, args []string) (*agentproto.ModelCatalogSnapshot, error) {
	ctx, cancel := context.WithTimeout(parentCtx, 12*time.Second)
	defer cancel()

	probeDir := state.InternalCatalogProbeWorkspaceDir()
	if err := os.MkdirAll(probeDir, 0o755); err != nil {
		probeDir = os.TempDir()
	}

	cmd := execlaunch.CommandContextWithEnv(ctx, binaryPath, env, args...)
	cmd.Dir = probeDir

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}
	defer func() {
		_ = stdin.Close()
		cancel()
		_ = cmd.Wait()
	}()

	type readLine struct {
		msg map[string]any
		err error
	}
	lines := make(chan readLine, 16)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			text := strings.TrimSpace(scanner.Text())
			if text == "" {
				continue
			}
			var msg map[string]any
			if json.Unmarshal([]byte(text), &msg) == nil {
				lines <- readLine{msg: msg}
			}
		}
		if scanErr := scanner.Err(); scanErr != nil {
			lines <- readLine{err: scanErr}
		}
	}()

	writeMsg := func(payload map[string]any) error {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		_, err = stdin.Write(append(encoded, '\n'))
		return err
	}
	waitRPC := func(wantID string) (map[string]any, error) {
		for {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case item, ok := <-lines:
				if !ok {
					return nil, io.EOF
				}
				if item.err != nil {
					return nil, item.err
				}
				id, _ := item.msg["id"].(string)
				if id != wantID {
					continue
				}
				if errMsg := strings.TrimSpace(jsonrpcutil.ExtractErrorMessage(item.msg)); errMsg != "" {
					return nil, ioErrorString(errMsg)
				}
				result, _ := item.msg["result"].(map[string]any)
				return result, nil
			}
		}
	}

	if err := writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      "probe-init-1",
		"method":  "initialize",
		"params": map[string]any{
			"clientInfo":   map[string]any{"name": "codex-remote-detached-probe", "version": "1.0"},
			"capabilities": map[string]any{"experimentalApi": true},
		},
	}); err != nil {
		return nil, err
	}
	if _, err := waitRPC("probe-init-1"); err != nil {
		return nil, err
	}
	if err := writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"method":  "initialized",
		"params":  map[string]any{},
	}); err != nil {
		return nil, err
	}
	if err := writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      "probe-model-list-1",
		"method":  "model/list",
		"params":  map[string]any{"includeHidden": false, "limit": 50},
	}); err != nil {
		return nil, err
	}
	result, err := waitRPC("probe-model-list-1")
	if err != nil {
		return nil, err
	}
	snapshot := codexadapter.ParseModelCatalogSnapshot(result, false)
	return &snapshot, nil
}

func (a *App) probeAntigravityDetachedModelCatalog(ctx context.Context) (*agentproto.ModelCatalogSnapshot, error) {
	configuredBinary := ""
	if loaded, err := a.loadAdminConfig(); err == nil {
		configuredBinary = strings.TrimSpace(loaded.Config.Antigravity.BinaryPath)
	}
	baseEnv := a.effectiveHeadlessBaseEnv()
	resolvedBinary, resolveErr := resolveAntigravityForRequirements(baseEnv, configuredBinary)
	binaryPath := strings.TrimSpace(resolvedBinary.Path)
	if resolveErr != nil || binaryPath == "" {
		return nil, fmt.Errorf("antigravity executable not found: %v", resolveErr)
	}
	var (
		resp antigravityModelsResponse
		err  error
	)
	a.mu.Lock()
	probeHook := a.admin.probeAntigravityModels
	a.mu.Unlock()
	if probeHook != nil {
		resp, err = probeHook(ctx, binaryPath)
	} else {
		resp, err = probeAntigravityModelsACPWithEnv(ctx, binaryPath, antigravityModelsProbeEnv(baseEnv))
	}
	if err != nil || !resp.Available || len(resp.Models) == 0 {
		return nil, err
	}
	entries := make([]agentproto.ModelCatalogEntry, 0, len(resp.Models))
	for _, item := range resp.Models {
		efforts := make([]agentproto.ReasoningEffortOption, 0, len(item.Efforts))
		for _, eff := range item.Efforts {
			efforts = append(efforts, agentproto.ReasoningEffortOption{ReasoningEffort: eff})
		}
		entries = append(entries, agentproto.ModelCatalogEntry{
			ID:                        item.ID,
			Model:                     item.ID,
			DisplayName:               item.Name,
			Description:               item.Description,
			IsDefault:                 resp.DefaultModel != "" && strings.EqualFold(item.ID, resp.DefaultModel),
			SupportedReasoningEfforts: efforts,
		})
	}
	return &agentproto.ModelCatalogSnapshot{
		Entries:     entries,
		RefreshedAt: time.Now().UTC(),
	}, nil
}
