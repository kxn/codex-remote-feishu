package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type exchangeStoreAdapter struct {
	store *exchange.LocalCASStore
}

func (a exchangeStoreAdapter) PutStream(ctx context.Context, in team.ExchangePutInput, r io.Reader) (*team.ExchangeObjectView, error) {
	stored, err := a.store.Put(ctx, exchange.PutMeta{
		ProjectID:      in.ProjectID,
		TaskID:         in.TaskID,
		UploaderNodeID: in.UploaderNodeID,
		UploaderRoleID: in.UploaderRoleID,
		Filename:       in.Filename,
		MimeType:       in.MimeType,
		Scope:          in.Scope,
		Pinned:         in.Pinned,
		TTL:            in.TTL,
	}, r)
	if err != nil {
		if errors.Is(err, exchange.ErrQuotaExceeded) {
			return nil, fmt.Errorf("%w: %v", team.ErrExchangeQuota, err)
		}
		return nil, err
	}
	return toExchangeObjectView(stored), nil
}

func (a exchangeStoreAdapter) OpenStream(ctx context.Context, objectID string) (io.ReadCloser, *team.ExchangeObjectView, error) {
	rc, stored, err := a.store.Open(ctx, objectID)
	if err != nil {
		if errors.Is(err, exchange.ErrNotFound) {
			return nil, nil, team.ErrExchangeNotFound
		}
		return nil, nil, err
	}
	return rc, toExchangeObjectView(stored), nil
}

func (a exchangeStoreAdapter) DeleteObject(ctx context.Context, objectID string) error {
	if err := a.store.Delete(ctx, objectID); err != nil {
		if errors.Is(err, exchange.ErrNotFound) {
			return team.ErrExchangeNotFound
		}
		return err
	}
	return nil
}

func (a exchangeStoreAdapter) PinObject(ctx context.Context, objectID string, pinned bool) (*team.ExchangeObjectView, error) {
	stored, err := a.store.Pin(ctx, objectID, pinned)
	if err != nil {
		if errors.Is(err, exchange.ErrNotFound) {
			return nil, team.ErrExchangeNotFound
		}
		return nil, err
	}
	return toExchangeObjectView(stored), nil
}

func (a exchangeStoreAdapter) ListObjects(ctx context.Context, projectID, scope string, limit int) ([]team.ExchangeObjectView, error) {
	items, err := a.store.List(ctx, projectID, scope, limit)
	if err != nil {
		return nil, err
	}
	out := make([]team.ExchangeObjectView, 0, len(items))
	for i := range items {
		out = append(out, *toExchangeObjectView(&items[i]))
	}
	return out, nil
}

func (a exchangeStoreAdapter) Stats(ctx context.Context) (*team.ExchangeStatsView, error) {
	st, err := a.store.UsageStats(ctx)
	if err != nil {
		return nil, err
	}
	return &team.ExchangeStatsView{
		Driver:        st.Driver,
		UsedBytes:     st.UsedBytes,
		PhysicalBytes: st.PhysicalBytes,
		ObjectCount:   st.ObjectCount,
		QuotaBytes:    st.QuotaBytes,
		WarnPercent:   st.WarnPercent,
		Warning:       st.Warning,
		PercentUsed:   st.PercentUsed,
	}, nil
}

func toExchangeObjectView(m *exchange.StoredObjectMeta) *team.ExchangeObjectView {
	if m == nil {
		return nil
	}
	return &team.ExchangeObjectView{
		ID:        m.ID,
		URI:       m.URI,
		SHA256:    m.SHA256,
		ProjectID: m.ProjectID,
		TaskID:    m.TaskID,
		Filename:  m.Filename,
		MimeType:  m.MimeType,
		SizeBytes: m.SizeBytes,
		Scope:     m.Scope,
		Pinned:    m.Pinned,
		ExpiresAt: m.ExpiresAt,
		CreatedAt: m.CreatedAt,
	}
}

func resolveRemoteHubModel(app *App, backend agentproto.Backend, modelSource, modelProfile, hubProviderID string) (*team.DispatchedModel, error) {
	if team.NormalizeModelSource(modelSource) != team.ModelSourceHubDispatch {
		return nil, nil
	}
	if agentproto.NormalizeBackend(backend) == agentproto.BackendAntigravity {
		return nil, fmt.Errorf("%w: antigravity forbids hub_dispatch", team.ErrOAuthDispatchForbidden)
	}
	if app == nil {
		return nil, fmt.Errorf("%w: app unavailable for model resolution", team.ErrOAuthDispatchForbidden)
	}
	loaded, err := app.loadAdminConfig()
	if err != nil {
		return nil, fmt.Errorf("%w: load config: %v", team.ErrOAuthDispatchForbidden, err)
	}
	cfg := loaded.Config
	providerID := strings.TrimSpace(hubProviderID)
	if providerID == "" {
		return nil, fmt.Errorf("%w: missing hubProviderId for hub_dispatch", team.ErrOAuthDispatchForbidden)
	}
	mp, ok := config.FindModelProvider(cfg.ModelProviders, providerID)
	if !ok || strings.TrimSpace(mp.APIKey) == "" {
		return nil, fmt.Errorf("%w: hub provider %q missing or has no API key", team.ErrOAuthDispatchForbidden, providerID)
	}
	modelName := strings.TrimSpace(modelProfile)
	if modelName == "" && len(mp.ExtraModels) > 0 {
		modelName = strings.TrimSpace(mp.ExtraModels[0])
	}
	return &team.DispatchedModel{
		ProviderID: mp.ID,
		Protocol:   mp.Protocol,
		BaseURL:    mp.BaseURL,
		APIKey:     mp.APIKey,
		Model:      modelName,
	}, nil
}

func (r *TeamCarrierRuntime) launchRemoteSlot(ctx context.Context, req team.CarrierLaunchRequest, backend agentproto.Backend, sink roleDMRunSink) (int, error) {
	nodeID := team.NormalizeNodeID(req.NodeID)
	nh := r.app.activeNodeHub()
	if nh == nil || !nh.Registry().IsOnline(nodeID) {
		return 0, fmt.Errorf("%w: %s", team.ErrNodeOffline, nodeID)
	}

	modelSource := team.NormalizeModelSource(req.ModelSource)
	dispatchedModel, err := resolveRemoteHubModel(r.app, backend, modelSource, req.ModelProfile, req.HubProviderID)
	if err != nil {
		return 0, err
	}

	var kitItems []team.RoleKitSyncItem
	if stateDir := strings.TrimSpace(r.app.snapshotHeadlessRuntime().Paths.StateDir); stateDir != "" {
		kitItems = collectRoleKitSyncManifest(team.RoleHomeDir(stateDir, req.RoleID))
	}

	var memDelta []team.MemorySyncItem
	var roleName, roleToken string
	workspaceKind := "non_git"
	workspacePath := strings.TrimSpace(req.WorktreePath)
	worktreeBranch := strings.TrimSpace(req.GitBranch)
	var seedObjectID string
	var inboundAttachments []team.InboundAttachmentRef

	tr := r.app.activeTeamRuntime()
	if tr != nil && tr.Store != nil {
		if roleRow, rErr := tr.Store.GetRole(ctx, req.RoleID); rErr == nil {
			roleName = roleRow.Name
		}
		memDelta = collectMemorySyncDelta(ctx, tr.Store, req.ProjectID, req.RoleID)
		if !req.IsDirectChat && strings.TrimSpace(req.ProjectID) != "" {
			if proj, pErr := tr.Store.GetProject(ctx, req.ProjectID); pErr == nil {
				synced := false
				if team.NormalizeNodeID(proj.PrimaryWorkspaceNodeID) == team.LocalNodeID && strings.TrimSpace(proj.WorkspaceRoot) != "" {
					if isLocalDirGitRepo(ctx, proj.WorkspaceRoot) && nh.GitRelay() != nil {
						if bareDir, bErr := nh.GitRelay().EnsureBareRepo(ctx, proj.ID); bErr == nil {
							if headSHA, sErr := nh.GitRelay().SeedLocalRepoToRelay(ctx, proj.WorkspaceRoot, bareDir); sErr == nil {
								workspaceKind = "git"
								workspacePath = ""
								synced = true
								if proj.GitRelayBareDir != bareDir {
									_, _ = tr.Store.UpdateProjectWorkspaceBinding(ctx, proj.ID, team.ProjectWorkspaceBinding{
										WorkspaceRoot:          proj.WorkspaceRoot,
										RepoOrigin:             proj.RepoOrigin,
										PrimaryWorkspaceNodeID: team.LocalNodeID,
										WorkspaceKind:          "git",
										GitRelayBareDir:        bareDir,
										HeadSHA:                headSHA,
									})
								}
							}
						}
					} else if strings.TrimSpace(proj.SeedObjectID) == "" && tr.Exchange != nil {
						if objID, seedErr := seedLocalNonGitToExchange(ctx, tr.Exchange, proj.ID, proj.WorkspaceRoot); seedErr == nil && objID != "" {
							seedObjectID = objID
							workspaceKind = "non_git"
							workspacePath = ""
							synced = true
							_, _ = tr.Store.UpdateProjectWorkspaceBinding(ctx, proj.ID, team.ProjectWorkspaceBinding{
								WorkspaceRoot:          proj.WorkspaceRoot,
								RepoOrigin:             proj.RepoOrigin,
								PrimaryWorkspaceNodeID: team.LocalNodeID,
								WorkspaceKind:          "non_git",
								SeedObjectID:           objID,
							})
						}
					}
				}
				if !synced {
					if strings.TrimSpace(proj.GitRelayBareDir) != "" {
						workspaceKind = "git"
						workspacePath = ""
					} else if strings.TrimSpace(proj.SeedObjectID) != "" {
						workspaceKind = "non_git"
						seedObjectID = strings.TrimSpace(proj.SeedObjectID)
						workspacePath = ""
					}
				}
			}
		}
		if strings.TrimSpace(req.AttachmentsJSON) != "" && tr.Exchange != nil {
			atts, attErr := StageInboundAttachmentsToExchange(ctx, tr.Exchange, req.ProjectID, req.TaskID, req.RoleID, req.AttachmentsJSON)
			if attErr != nil {
				return 0, attErr
			}
			inboundAttachments = atts
		}
	}
	roleToken = strings.TrimSpace(req.ToolToken)
	if roleToken == "" {
		roleToken = strings.TrimSpace(req.RunID)
	}

	standingSum := sha256.Sum256([]byte(strings.TrimSpace(req.StandingPrompt)))
	prepReq := &team.PrepareRunRequest{
		ProjectID:            req.ProjectID,
		TaskID:               req.TaskID,
		Mode:                 modeLabelForDM(req.IsDirectChat),
		RoleID:               req.RoleID,
		RoleName:             roleName,
		Backend:              string(backend),
		ModelSource:          modelSource,
		LocalProfileName:     strings.TrimSpace(req.LocalProfileName),
		HubProvider:          dispatchedModel,
		StandingPrompt:       req.StandingPrompt,
		StandingPromptSHA256: hex.EncodeToString(standingSum[:]),
		RoleKitSyncManifest:  kitItems,
		MemorySyncDelta:      memDelta,
		WorkspaceKind:        workspaceKind,
		WorkspacePath:        workspacePath,
		WorktreeBranch:       worktreeBranch,
		SeedObjectID:         seedObjectID,
		InboundAttachments:   inboundAttachments,
		RoleToken:            roleToken,
		TaskToken:            strings.TrimSpace(req.ToolToken),
		HubTeamAPIURL:        nh.BaseURL(),
		PreviousSessionID:    strings.TrimSpace(req.SessionID),
		PreviousSessionNode:  strings.TrimSpace(req.PreviousSessionNode),
	}

	provider := nodehub.NewRemoteNodeProvider(nodeID, nh.Registry(), nh.BaseURL())
	prepRes, err := provider.PrepareRunContext(ctx, prepReq)
	if err != nil {
		return 0, err
	}

	if prepRes.WorkDir != "" && tr != nil && tr.Store != nil {
		_ = tr.Store.UpdateRunWorktree(ctx, req.RunID, prepRes.WorkDir)
	}
	if !req.IsDirectChat && prepRes.WorkDir != "" && tr != nil && tr.Store != nil {
		if strings.TrimSpace(req.TaskID) != "" && req.TaskIsolated {
			_ = tr.Store.UpdateTaskWorkspace(ctx, req.TaskID, prepRes.WorkDir, worktreeBranch)
		} else if strings.TrimSpace(req.ProjectID) != "" && strings.TrimSpace(req.RoleID) != "" {
			_ = tr.Store.UpdateMemberSessionAndWorktree(ctx, req.ProjectID, req.RoleID, "", prepRes.WorkDir)
			if strings.TrimSpace(req.TaskID) != "" {
				_ = tr.Store.UpdateTaskWorkspace(ctx, req.TaskID, prepRes.WorkDir, worktreeBranch)
			}
		}
	}

	slot := &teamCarrierSlot{
		runID:                 req.RunID,
		projectID:             req.ProjectID,
		roleID:                req.RoleID,
		taskID:                req.TaskID,
		taskIsolated:          req.TaskIsolated,
		instanceID:            req.InstanceID,
		carrierInstanceID:     req.InstanceID,
		backend:               backend,
		modelProfile:          req.ModelProfile,
		worktreePath:          prepRes.WorkDir,
		worktreeBranch:        worktreeBranch,
		roleHomeDir:           prepRes.RoleHome,
		tokenFilePath:         prepRes.TokenFilePath,
		sessionID:             prepRes.EffectiveSessionID,
		standingPrompt:        req.StandingPrompt,
		isDirectChat:          req.IsDirectChat,
		dmSink:                sink,
		remoteBacked:          true,
		remoteNodeID:          nodeID,
		remoteRunID:           req.RunID,
		remoteModelSource:     modelSource,
		remoteLocalProf:       strings.TrimSpace(req.LocalProfileName),
		remoteHubProvider:     dispatchedModel,
		remoteAttachmentPaths: prepRes.AttachmentPaths,
		helloCh:               make(chan struct{}),
	}
	slot.helloOnce.Do(func() { close(slot.helloCh) })

	r.mu.Lock()
	r.slots[req.InstanceID] = slot
	if r.carrierSlots == nil {
		r.carrierSlots = map[string]*teamCarrierSlot{}
	}
	r.carrierSlots[req.InstanceID] = slot
	if r.remoteRunIDs == nil {
		r.remoteRunIDs = map[string]string{}
	}
	r.remoteRunIDs[req.RunID] = req.InstanceID
	r.mu.Unlock()

	return 0, nil
}

func (r *TeamCarrierRuntime) sendRemotePrompt(ctx context.Context, slot *teamCarrierSlot, sessionID, cwd, prompt string) (string, error) {
	nh := r.app.activeNodeHub()
	if nh == nil || !nh.Registry().IsOnline(slot.remoteNodeID) {
		return "", fmt.Errorf("%w: %s", team.ErrNodeOffline, slot.remoteNodeID)
	}
	effSession := strings.TrimSpace(sessionID)
	if slot.sessionID == "" {
		// Force cleared session when PrepareRunContext invalidated cross-node session.
		effSession = ""
	}
	workDir := slot.worktreePath
	if workDir == "" {
		workDir = strings.TrimSpace(cwd)
	}
	effPrompt := RewritePromptAttachmentPaths(prompt, slot.remoteAttachmentPaths)
	provider := nodehub.NewRemoteNodeProvider(slot.remoteNodeID, nh.Registry(), nh.BaseURL())
	_, err := provider.EnsureSlotAndRun(ctx, &team.RunDispatchRequest{
		RunID:          slot.remoteRunID,
		ProjectID:      slot.projectID,
		TaskID:         slot.taskID,
		RoleID:         slot.roleID,
		Backend:        string(slot.backend),
		Prompt:         effPrompt,
		WorkDir:        workDir,
		RoleHome:       slot.roleHomeDir,
		SessionID:      effSession,
		ModelSource:    slot.remoteModelSource,
		LocalProf:      slot.remoteLocalProf,
		HubProvider:    slot.remoteHubProvider,
		WorktreeBranch: slot.worktreeBranch,
		TokenFilePath:  slot.tokenFilePath,
	}, nil)
	if err != nil {
		return "", err
	}
	return slot.remoteRunID, nil
}

// SlotWorkDir returns the resolved working directory for an active carrier slot.
func (r *TeamCarrierRuntime) SlotWorkDir(instanceID string) string {
	if r == nil || strings.TrimSpace(instanceID) == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if slot := r.slots[instanceID]; slot != nil {
		return slot.worktreePath
	}
	return ""
}

func (r *TeamCarrierRuntime) cancelRemoteSlot(ctx context.Context, slot *teamCarrierSlot, reason string) error {
	if r == nil || r.app == nil || slot == nil {
		return nil
	}
	nh := r.app.activeNodeHub()
	if nh == nil || !nh.Registry().IsOnline(slot.remoteNodeID) {
		return nil
	}
	provider := nodehub.NewRemoteNodeProvider(slot.remoteNodeID, nh.Registry(), nh.BaseURL())
	cancelCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return provider.CancelRun(cancelCtx, slot.remoteRunID, reason)
}

func (r *TeamCarrierRuntime) HandleRemoteStreamEvent(nodeID string, ev team.RunStreamEvent) {
	if r == nil || strings.TrimSpace(ev.RunID) == "" {
		return
	}
	r.mu.Lock()
	instID := r.remoteRunIDs[ev.RunID]
	slot := r.slots[instID]
	if slot == nil || slot.finished || slot.remoteNodeID != team.NormalizeNodeID(nodeID) {
		r.mu.Unlock()
		return
	}
	if strings.TrimSpace(ev.SessionID) != "" {
		slot.sessionID = strings.TrimSpace(ev.SessionID)
	}
	dmSink := slot.dmSink
	if ev.Kind == "exit" {
		slot.finished = true
		slot.dmSink = nil
		delete(r.slots, slot.instanceID)
		delete(r.carrierSlots, slot.carrierInstanceID)
		delete(r.remoteRunIDs, ev.RunID)
	}
	r.mu.Unlock()

	ctx := context.Background()
	switch ev.Kind {
	case "phase":
		if dmSink != nil {
			dmSink.OnPhase(ev.Text)
		} else if coord := r.getCoordinator(); coord != nil {
			coord.RecordRunPhase(ev.RunID, ev.Text)
			coord.RecordRunActivity(ev.RunID, false, false)
		}
	case "delta":
		if dmSink != nil {
			dmSink.OnAssistantDelta(ev.ItemID, ev.Text)
		} else if coord := r.getCoordinator(); coord != nil && strings.TrimSpace(ev.Text) != "" {
			coord.RecordRunEvent(ev.RunID, "", "", false, true)
		}
	case "final":
		if dmSink != nil {
			dmSink.OnAssistantItemCompleted(ev.ItemID, ev.Text)
		} else if coord := r.getCoordinator(); coord != nil && strings.TrimSpace(ev.Text) != "" {
			coord.RecordRunEvent(ev.RunID, "", "", false, true)
		}
	case "exit":
		status := team.RunStatus(strings.TrimSpace(ev.Status))
		if !team.IsTerminalRunStatus(status) {
			status = team.RunDone
		}
		reason := strings.TrimSpace(ev.Reason)
		if status == team.RunDone && reason == "" {
			reason = "completed"
		}
		if dmSink != nil {
			dmSink.OnCompleted(ctx, ev.SessionID, status, reason)
		} else if coord := r.getCoordinator(); coord != nil {
			_ = coord.HandleCarrierTurnCompleted(ctx, ev.RunID, ev.SessionID, status, reason)
		}
	}
}

func (r *TeamCarrierRuntime) HandleRemoteNodeOffline(nodeID string) {
	if r == nil {
		return
	}
	targetNode := team.NormalizeNodeID(nodeID)
	var affected []*teamCarrierSlot

	r.mu.Lock()
	for id, slot := range r.slots {
		if slot != nil && slot.remoteBacked && slot.remoteNodeID == targetNode && !slot.finished {
			slot.finished = true
			affected = append(affected, slot)
			delete(r.slots, id)
			delete(r.carrierSlots, slot.carrierInstanceID)
			delete(r.remoteRunIDs, slot.remoteRunID)
		}
	}
	r.mu.Unlock()

	ctx := context.Background()
	for _, slot := range affected {
		if slot.dmSink != nil {
			slot.dmSink.OnCompleted(ctx, slot.sessionID, team.RunFailed, "node_disconnected")
		} else if coord := r.getCoordinator(); coord != nil && slot.remoteRunID != "" {
			_ = coord.HandleCarrierTurnCompleted(ctx, slot.remoteRunID, slot.sessionID, team.RunFailed, "node_disconnected")
		}
	}
}

func modeLabelForDM(isDM bool) string {
	if isDM {
		return "dm"
	}
	return "team"
}

func collectRoleKitSyncManifest(roleHome string) []team.RoleKitSyncItem {
	if strings.TrimSpace(roleHome) == "" {
		return nil
	}
	var items []team.RoleKitSyncItem
	for _, spec := range []struct {
		dir  string
		kind string
	}{
		{dir: "skills", kind: "skill"},
		{dir: "bin", kind: "tool"},
	} {
		subRoot := filepath.Join(roleHome, spec.dir)
		_ = filepath.WalkDir(subRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d == nil || d.IsDir() || len(items) >= 64 {
				return nil
			}
			rel, relErr := filepath.Rel(roleHome, p)
			if relErr != nil {
				return nil
			}
			raw, rErr := os.ReadFile(p)
			if rErr != nil || len(raw) > 256*1024 {
				return nil
			}
			sum := sha256.Sum256(raw)
			var mode uint32 = 0o644
			if info, iErr := d.Info(); iErr == nil {
				mode = uint32(info.Mode().Perm())
			}
			items = append(items, team.RoleKitSyncItem{
				Kind:    spec.kind,
				Name:    d.Name(),
				RelPath: filepath.ToSlash(rel),
				SHA256:  hex.EncodeToString(sum[:]),
				Content: raw,
				Mode:    mode,
			})
			return nil
		})
	}
	return items
}

func collectMemorySyncDelta(ctx context.Context, store *team.Store, projectID, roleID string) []team.MemorySyncItem {
	if store == nil {
		return nil
	}
	var out []team.MemorySyncItem
	for _, q := range []struct {
		scope   team.MemoryScope
		scopeID string
	}{
		{team.MemoryScopeGlobal, "global"},
		{team.MemoryScopeRole, roleID},
		{team.MemoryScopeProject, projectID},
	} {
		if q.scopeID == "" {
			continue
		}
		mems, err := store.ListActiveMemories(ctx, q.scope, q.scopeID, "")
		if err != nil {
			continue
		}
		for _, m := range mems {
			out = append(out, team.MemorySyncItem{
				Scope:   string(m.Scope),
				ScopeID: m.ScopeID,
				Key:     m.Key,
				Content: m.Content,
				Version: m.Version,
			})
		}
	}
	return out
}
