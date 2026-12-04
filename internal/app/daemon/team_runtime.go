package daemon

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/app/codexprofile"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/relayurl"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const defaultTeamCarrierLaunchTimeout = 20 * time.Second

type teamCarrierSlot struct {
	runID                 string
	projectID             string
	roleID                string
	taskID                string
	taskIsolated          bool
	instanceID            string
	carrierInstanceID     string
	backend               agentproto.Backend
	modelProfile          string
	profileFingerprint    string
	worktreePath          string
	worktreeBranch        string
	worktreeInfo          os.FileInfo
	sessionID             string
	turnID                string
	standingPrompt        string
	promptInjectionMode   string
	roleHomeDir           string
	isDirectChat          bool
	dmSink                roleDMRunSink
	tokenFilePath         string
	pid                   int
	connID                uint64
	codexResumePolicy     *agentproto.CodexResumePolicy
	helloCh               chan struct{}
	helloOnce             sync.Once
	idleTimer             *time.Timer
	idle                  bool
	finished              bool
	stopping              bool
	awaitingPrompt        bool
	relayBacked           bool
	remoteBacked          bool
	remoteNodeID          string
	remoteRunID           string
	remoteModelSource     string
	remoteLocalProf       string
	remoteHubProvider     *team.DispatchedModel
	remoteAttachmentPaths map[string]string
	promptCommandID       string
	assistantBuf          strings.Builder
}

// TeamCarrierRuntime bridges team.Coordinator worker runs to daemon-managed
// relay wrappers while keeping all team-* instances isolated from orchestrator.Service.
type TeamCarrierRuntime struct {
	app           *App
	coord         *team.Coordinator
	launchTimeout time.Duration

	mu           sync.Mutex
	relayURL     string
	slots        map[string]*teamCarrierSlot
	carrierSlots map[string]*teamCarrierSlot
	remoteRunIDs map[string]string
	idleSlots    map[string]*teamCarrierSlot
	warmIdleTTL  map[agentproto.Backend]time.Duration
}

func NewTeamCarrierRuntime(app *App, coord *team.Coordinator) *TeamCarrierRuntime {
	return &TeamCarrierRuntime{
		app:           app,
		coord:         coord,
		launchTimeout: defaultTeamCarrierLaunchTimeout,
		slots:         map[string]*teamCarrierSlot{},
		carrierSlots:  map[string]*teamCarrierSlot{},
		remoteRunIDs:  map[string]string{},
		idleSlots:     map[string]*teamCarrierSlot{},
		warmIdleTTL:   defaultWarmIdleTTLMap(),
	}
}

func (r *TeamCarrierRuntime) SetCoordinator(coord *team.Coordinator) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.coord = coord
	r.mu.Unlock()
}

func (r *TeamCarrierRuntime) SetRelayURL(url string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.relayURL = strings.TrimSpace(url)
	r.mu.Unlock()
}

func (r *TeamCarrierRuntime) effectiveRelayURL() string {
	r.mu.Lock()
	url := r.relayURL
	r.mu.Unlock()
	if url != "" {
		return url
	}
	if r.app != nil {
		r.app.listenMu.Lock()
		ln := r.app.relayListener
		r.app.listenMu.Unlock()
		if ln != nil {
			if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && tcpAddr.Port > 0 {
				return fmt.Sprintf("ws://127.0.0.1:%d%s", tcpAddr.Port, relayurl.AgentPath)
			}
			return "ws://" + ln.Addr().String() + relayurl.AgentPath
		}
	}
	return ""
}

func (r *TeamCarrierRuntime) IsBackendUpgradeActive(backend agentproto.Backend) bool {
	if r == nil || r.app == nil {
		return false
	}
	return r.app.isBackendUpgradeActive(backend)
}

func (r *TeamCarrierRuntime) OwnsInstance(instanceID string) bool {
	return strings.HasPrefix(strings.TrimSpace(instanceID), "team-")
}

func (r *TeamCarrierRuntime) Launch(ctx context.Context, req team.CarrierLaunchRequest) (int, error) {
	return r.LaunchWithSink(ctx, req, nil)
}

func (r *TeamCarrierRuntime) LaunchWithSink(ctx context.Context, req team.CarrierLaunchRequest, sink roleDMRunSink) (int, error) {
	if r == nil || r.app == nil {
		return 0, fmt.Errorf("team carrier runtime is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	instanceID := strings.TrimSpace(req.InstanceID)
	if instanceID == "" {
		return 0, fmt.Errorf("team carrier launch requires instance id")
	}
	backend, ok := agentproto.ParseBackend(req.Backend)
	if !ok {
		backend = agentproto.BackendCodex
	}
	if team.NormalizeNodeID(req.NodeID) != team.LocalNodeID {
		return r.launchRemoteSlot(ctx, req, backend, sink)
	}
	if r.app.isBackendUpgradeActive(backend) {
		return 0, fmt.Errorf("%w: %s", team.ErrBackendUpgradeInProgress, backend)
	}

	if warmPID, reused := r.tryAcquireWarmSlot(req, backend, sink); reused {
		return warmPID, nil
	}

	slot := &teamCarrierSlot{
		runID:              req.RunID,
		projectID:          req.ProjectID,
		roleID:             req.RoleID,
		taskID:             req.TaskID,
		taskIsolated:       req.TaskIsolated,
		instanceID:         instanceID,
		carrierInstanceID:  instanceID,
		backend:            backend,
		modelProfile:       req.ModelProfile,
		profileFingerprint: teamProfileFingerprint(r.app, backend, req.ModelProfile),
		worktreePath:       req.WorktreePath,
		worktreeInfo:       statOptionalDir(req.WorktreePath),
		sessionID:          strings.TrimSpace(req.SessionID),
		standingPrompt:     req.StandingPrompt,
		roleHomeDir:        strings.TrimSpace(req.RoleHomeDir),
		isDirectChat:       req.IsDirectChat,
		dmSink:             sink,
		tokenFilePath:      strings.TrimSpace(req.TokenFilePath),
		helloCh:            make(chan struct{}),
	}
	r.mu.Lock()
	r.slots[instanceID] = slot
	if r.carrierSlots == nil {
		r.carrierSlots = map[string]*teamCarrierSlot{}
	}
	r.carrierSlots[instanceID] = slot
	r.mu.Unlock()

	cleanupSlot := func() {
		r.mu.Lock()
		if r.slots[instanceID] == slot {
			delete(r.slots, instanceID)
		}
		if r.carrierSlots[instanceID] == slot {
			delete(r.carrierSlots, instanceID)
		}
		r.mu.Unlock()
	}

	cfg := r.app.snapshotHeadlessRuntime()
	env := r.app.effectiveHeadlessBaseEnv()
	env = config.UpsertEnvValue(env, config.CodexRemoteInstanceIDEnv, instanceID)
	env = config.UpsertEnvValue(env, "CODEX_REMOTE_INSTANCE_SOURCE", "headless")
	env = config.UpsertEnvValue(env, "CODEX_REMOTE_INSTANCE_MANAGED", "1")
	env = config.UpsertEnvValue(env, "CODEX_REMOTE_LIFETIME", "daemon-owned")
	env = config.UpsertEnvValue(env, "CODEX_REMOTE_INSTANCE_BACKEND", string(backend))
	env = config.UpsertEnvValue(env, "CODEX_REMOTE_INSTANCE_DISPLAY_NAME", "team-"+strings.TrimSpace(req.RoleID))
	env = config.UpsertEnvValue(env, "CODEX_REMOTE_TEAM_PROJECT_ID", req.ProjectID)
	env = config.UpsertEnvValue(env, "CODEX_REMOTE_TEAM_ROLE_ID", req.RoleID)
	env = config.UpsertEnvValue(env, "CODEX_REMOTE_TEAM_RUN_ID", req.RunID)
	if relayURL := r.effectiveRelayURL(); relayURL != "" {
		env = config.UpsertEnvValue(env, config.RelayServerURLEnv, relayURL)
	}
	env = applyTeamControlEnv(env, backend, req)
	if strings.TrimSpace(req.SessionID) != "" {
		env = config.UpsertEnvValue(env, config.ResumeThreadIDEnv, strings.TrimSpace(req.SessionID))
	}

	workDir := strings.TrimSpace(req.WorktreePath)
	if workDir == "" {
		workDir = strings.TrimSpace(cfg.Paths.StateDir)
	}
	if err := validateHeadlessWorkDir(workDir); err != nil {
		cleanupSlot()
		return 0, err
	}

	launchArgs := append([]string{}, cfg.LaunchArgs...)
	switch backend {
	case agentproto.BackendCodex:
		profileID := state.NormalizeBackendProfileID(backend, req.ModelProfile)
		env = config.UpsertEnvValue(env, config.CodexRuntimeProfileIDEnv, profileID)
		projectedEnv, projectedArgs, projection, projErr := r.app.applyCodexHeadlessProfileConfigWithProjection(env, launchArgs, backend, profileID)
		if projErr != nil {
			if !state.IsDefaultBackendProfileID(backend, req.ModelProfile) {
				cleanupSlot()
				return 0, fmt.Errorf("prepare codex team profile %q: %w", profileID, projErr)
			}
			log.Printf("team carrier launch using fallback codex env (profile=%s): %v", profileID, projErr)
			slot.codexResumePolicy = buildTeamCodexResumePolicy(nil, req.StandingPrompt)
		} else {
			env = projectedEnv
			launchArgs = projectedArgs
			slot.codexResumePolicy = buildTeamCodexResumePolicy(projection, req.StandingPrompt)
		}
		if runtime.GOOS != "windows" {
			launchArgs = append(launchArgs, "-c", "allow_login_shell=false")
		}
	case agentproto.BackendClaude:
		profileID := state.NormalizeBackendProfileID(backend, req.ModelProfile)
		env = config.UpsertEnvValue(env, config.ClaudeRuntimeProfileIDEnv, profileID)
		projectedEnv, settings, projErr := r.app.applyClaudeHeadlessProfileEnv(env, backend, profileID)
		if projErr != nil {
			if !state.IsDefaultBackendProfileID(backend, req.ModelProfile) {
				cleanupSlot()
				return 0, fmt.Errorf("prepare claude team profile %q: %w", profileID, projErr)
			}
			log.Printf("team carrier launch using fallback claude env (profile=%s): %v", profileID, projErr)
		} else {
			env = projectedEnv
			if !settings.Empty() {
				if raw, mErr := config.MarshalClaudeRuntimeSettings(settings); mErr == nil {
					env = config.UpsertEnvValue(env, config.ClaudeRuntimeSettingsJSONEnv, raw)
				}
			}
		}
		env = config.UpsertEnvValue(env, "CLAUDE_CODE_DISABLE_AUTO_MEMORY", "1")
		env = mergeTeamClaudeAppendSystemPrompt(env, req.StandingPrompt)
	case agentproto.BackendOpenCode:
		profileID := state.NormalizeBackendProfileID(backend, req.ModelProfile)
		env = config.UpsertEnvValue(env, config.OpenCodeRuntimeProfileIDEnv, profileID)
		projectedEnv, projectedArgs, projErr := r.app.applyOpenCodeHeadlessProfileConfig(env, launchArgs, backend, instanceID, profileID, workDir)
		if projErr != nil {
			if !state.IsDefaultBackendProfileID(backend, req.ModelProfile) {
				cleanupSlot()
				return 0, fmt.Errorf("prepare opencode team profile %q: %w", profileID, projErr)
			}
			log.Printf("team carrier launch using fallback opencode env (profile=%s): %v", profileID, projErr)
		} else {
			env = projectedEnv
			launchArgs = projectedArgs
		}
	case agentproto.BackendAntigravity:
		preparedEnv, promptMode, prepErr := prepareAntigravityTeamLaunch(r.app, env, cfg.Paths.StateDir, req)
		if prepErr != nil {
			cleanupSlot()
			return 0, prepErr
		}
		r.mu.Lock()
		slot.promptInjectionMode = promptMode
		r.mu.Unlock()
		env = preparedEnv
	case agentproto.BackendDeepSeek:
		preparedEnv, prepErr := prepareDeepSeekTeamLaunchEnv(r.app, env, req)
		if prepErr != nil {
			cleanupSlot()
			return 0, prepErr
		}
		env = preparedEnv
	}

	if r.app.isBackendUpgradeActive(backend) {
		cleanupSlot()
		return 0, fmt.Errorf("%w: %s", team.ErrBackendUpgradeInProgress, backend)
	}

	pid, err := r.app.startHeadless(relayruntime.HeadlessLaunchOptions{
		BinaryPath: cfg.BinaryPath,
		ConfigPath: cfg.ConfigPath,
		Env:        env,
		Paths:      cfg.Paths,
		WorkDir:    workDir,
		InstanceID: instanceID,
		LaunchMode: headlessLaunchModeForBackend(backend),
		Args:       launchArgs,
	})
	if err != nil {
		cleanupSlot()
		return 0, err
	}
	if r.app.isBackendUpgradeActive(backend) {
		cleanupSlot()
		if pid > 0 && r.app.stopProcess != nil {
			_ = r.app.stopProcess(pid, cfg.KillGrace)
		}
		return 0, fmt.Errorf("%w: %s", team.ErrBackendUpgradeInProgress, backend)
	}

	r.mu.Lock()
	slot.pid = pid
	r.mu.Unlock()

	timeout := r.launchTimeout
	if timeout <= 0 {
		timeout = defaultTeamCarrierLaunchTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-slot.helloCh:
		r.mu.Lock()
		stoppedOrDone := slot.stopping || slot.finished
		r.mu.Unlock()
		if stoppedOrDone {
			return 0, fmt.Errorf("team carrier %s stopped during launch", instanceID)
		}
		return pid, nil
	case <-ctx.Done():
		_ = r.Stop(context.Background(), instanceID, pid, time.Second)
		return 0, ctx.Err()
	case <-timer.C:
		_ = r.Stop(context.Background(), instanceID, pid, time.Second)
		return 0, fmt.Errorf("team carrier %s hello timed out after %s", instanceID, timeout)
	}
}

func (r *TeamCarrierRuntime) SendPrompt(ctx context.Context, instanceID, sessionID, cwd, prompt string) (string, error) {
	if r == nil || r.app == nil {
		return "", fmt.Errorf("team carrier runtime is not initialized")
	}
	_ = ctx
	var remoteSlot *teamCarrierSlot
	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	var roleID, projectID string
	var codexPolicy *agentproto.CodexResumePolicy
	targetWSID := instanceID
	if slot != nil {
		if slot.remoteBacked {
			remoteSlot = slot
		}
		roleID = slot.roleID
		projectID = slot.projectID
		if slot.carrierInstanceID != "" {
			targetWSID = slot.carrierInstanceID
		}
		if strings.TrimSpace(sessionID) == "" {
			sessionID = slot.sessionID
		}
		if slot.backend == agentproto.BackendCodex && slot.codexResumePolicy != nil {
			codexPolicy = agentproto.CloneCodexResumePolicy(slot.codexResumePolicy)
		}
	}
	r.mu.Unlock()
	if remoteSlot != nil {
		return r.sendRemotePrompt(ctx, remoteSlot, sessionID, cwd, prompt)
	}

	plan := agentproto.DefaultPromptDispatchPlanForExecutionThread(sessionID)
	plan.CWD = strings.TrimSpace(cwd)
	cmdID := team.NewID("tcmd")
	r.mu.Lock()
	if cur := r.lookupSlotLocked(instanceID); cur != nil {
		cur.promptCommandID = cmdID
		cur.awaitingPrompt = false
	}
	r.mu.Unlock()
	cmd := agentproto.Command{
		CommandID: cmdID,
		IssuedAt:  time.Now().UTC(),
		Kind:      agentproto.CommandPromptSend,
		Origin: agentproto.Origin{
			Surface: "team:" + strings.TrimSpace(projectID),
			UserID:  roleID,
			ChatID:  projectID,
		},
		Target:      plan.LegacyTarget(),
		CodexResume: codexPolicy,
		Overrides: agentproto.PromptOverrides{
			AccessMode: agentproto.AccessModeFullAccess,
		},
		Prompt: agentproto.Prompt{
			Inputs: []agentproto.Input{{
				Type: agentproto.InputText,
				Text: prompt,
			}},
		},
	}
	if err := r.app.SendCarrierCommand(targetWSID, cmd); err != nil {
		return "", err
	}
	return cmdID, nil
}

func (r *TeamCarrierRuntime) Interrupt(ctx context.Context, instanceID, sessionID, turnID string) error {
	if r == nil || r.app == nil {
		return nil
	}
	_ = ctx
	var remoteSlot *teamCarrierSlot
	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	var roleID, projectID string
	targetWSID := instanceID
	if slot != nil {
		if slot.remoteBacked {
			remoteSlot = slot
		}
		roleID = slot.roleID
		projectID = slot.projectID
		if slot.carrierInstanceID != "" {
			targetWSID = slot.carrierInstanceID
		}
		if strings.TrimSpace(sessionID) == "" {
			sessionID = slot.sessionID
		}
		if strings.TrimSpace(turnID) == "" {
			turnID = slot.turnID
		}
	}
	r.mu.Unlock()
	if remoteSlot != nil {
		return r.cancelRemoteSlot(ctx, remoteSlot, "interrupt")
	}

	return r.app.SendCarrierCommand(targetWSID, agentproto.Command{
		CommandID: team.NewID("tintr"),
		IssuedAt:  time.Now().UTC(),
		Kind:      agentproto.CommandTurnInterrupt,
		Origin: agentproto.Origin{
			Surface: "team:" + strings.TrimSpace(projectID),
			UserID:  roleID,
			ChatID:  projectID,
		},
		Target: agentproto.Target{
			ThreadID:               strings.TrimSpace(sessionID),
			TurnID:                 strings.TrimSpace(turnID),
			UseActiveTurnIfOmitted: true,
		},
	})
}

func (r *TeamCarrierRuntime) Stop(ctx context.Context, instanceID string, pid int, grace time.Duration) error {
	if r == nil || r.app == nil {
		return nil
	}
	_ = ctx
	var remoteSlot *teamCarrierSlot
	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	var connID uint64
	targetWSID := instanceID
	if slot != nil {
		if slot.remoteBacked {
			remoteSlot = slot
			delete(r.remoteRunIDs, slot.remoteRunID)
		}
		slot.stopping = true
		slot.finished = true
		slot.idle = false
		if slot.idleTimer != nil {
			slot.idleTimer.Stop()
			slot.idleTimer = nil
		}
		connID = slot.connID
		if pid <= 0 {
			pid = slot.pid
		}
		if slot.carrierInstanceID != "" {
			targetWSID = slot.carrierInstanceID
		}
		slot.helloOnce.Do(func() { close(slot.helloCh) })
		delete(r.slots, slot.instanceID)
		delete(r.carrierSlots, slot.carrierInstanceID)
		r.deleteIdleSlotIfMatchedLocked(slot)
	}
	r.mu.Unlock()
	if remoteSlot != nil {
		return r.cancelRemoteSlot(ctx, remoteSlot, "stop")
	}

	if connID != 0 {
		_ = r.app.SendCarrierCommand(targetWSID, agentproto.Command{
			CommandID: team.NewID("texit"),
			IssuedAt:  time.Now().UTC(),
			Kind:      agentproto.CommandProcessExit,
		})
		_ = r.app.CloseCarrierConnection(targetWSID, connID)
	}
	if pid > 0 && r.app.stopProcess != nil {
		if grace <= 0 {
			grace = time.Second
		}
		return r.app.stopProcess(pid, grace)
	}
	return nil
}

func (r *TeamCarrierRuntime) OnCarrierHello(_ context.Context, meta relayws.ConnectionMeta, hello agentproto.Hello) {
	instanceID := strings.TrimSpace(hello.Instance.InstanceID)
	relayBacked := r.app != nil && r.app.hasCarrierConnection(instanceID, meta.ConnectionID)
	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	if slot != nil {
		slot.connID = meta.ConnectionID
		slot.relayBacked = relayBacked
		slot.helloOnce.Do(func() { close(slot.helloCh) })
	}
	r.mu.Unlock()
}

func (r *TeamCarrierRuntime) OnCarrierEvents(ctx context.Context, meta relayws.ConnectionMeta, instanceID string, events []agentproto.Event) {
	if len(events) == 0 {
		return
	}
	coord := r.getCoordinator()
	for _, ev := range events {
		switch ev.Kind {
		case agentproto.EventThreadsSnapshot:
			if len(ev.Threads) > 0 {
				r.mu.Lock()
				if slot := r.lookupSlotLocked(instanceID); slot != nil && r.sameConnLocked(slot, meta.ConnectionID) && slot.sessionID == "" {
					for _, th := range ev.Threads {
						if tid := strings.TrimSpace(th.ThreadID); tid != "" {
							slot.sessionID = tid
							break
						}
					}
				}
				r.mu.Unlock()
			}

		case agentproto.EventThreadDiscovered, agentproto.EventThreadFocused:
			if tid := strings.TrimSpace(ev.ThreadID); tid != "" {
				r.mu.Lock()
				if slot := r.lookupSlotLocked(instanceID); slot != nil && r.sameConnLocked(slot, meta.ConnectionID) {
					slot.sessionID = tid
				}
				r.mu.Unlock()
			}

		case agentproto.EventTurnStarted:
			r.mu.Lock()
			slot := r.lookupSlotLocked(instanceID)
			if slot == nil || slot.finished || !r.sameConnLocked(slot, meta.ConnectionID) {
				r.mu.Unlock()
				continue
			}
			if tid := strings.TrimSpace(ev.ThreadID); tid != "" {
				slot.sessionID = tid
			}
			if turnID := strings.TrimSpace(ev.TurnID); turnID != "" {
				slot.turnID = turnID
			}
			runID, sessionID, turnID := slot.runID, slot.sessionID, slot.turnID
			r.mu.Unlock()
			if coord != nil && coord.Store() != nil && runID != "" {
				_ = coord.Store().MarkRunRunning(ctx, runID, sessionID, turnID)
			}

		case agentproto.EventRequestStarted:
			r.handleCarrierRequestStarted(meta.ConnectionID, instanceID, ev)

		case agentproto.EventItemStarted:
			r.observeItemStarted(ctx, meta.ConnectionID, instanceID, coord, ev)

		case agentproto.EventItemDelta:
			r.observeItemCommandIntent(ctx, meta.ConnectionID, instanceID, coord, ev)
			r.observeItemDelta(meta.ConnectionID, instanceID, ev)

		case agentproto.EventItemCompleted:
			r.observeItemCompleted(meta.ConnectionID, instanceID, coord, ev)

		case agentproto.EventThreadTokenUsageUpdated:
			r.observeTokenUsage(meta.ConnectionID, instanceID, coord, ev)

		case agentproto.EventTurnCompleted:
			r.mu.Lock()
			slot := r.lookupSlotLocked(instanceID)
			evTurnID := strings.TrimSpace(ev.TurnID)
			ignoreTurn := slot == nil || slot.finished || !r.sameConnLocked(slot, meta.ConnectionID) || slot.awaitingPrompt ||
				(evTurnID != "" && strings.TrimSpace(slot.turnID) != "" && evTurnID != strings.TrimSpace(slot.turnID))
			r.mu.Unlock()
			if ignoreTurn {
				continue
			}
			status := mapCarrierTurnStatus(ev.Status, xutil.FirstNonEmpty(ev.ErrorMessage, problemErrorText(ev.Problem)))
			reason := formatCarrierErrorReason(ev.ErrorMessage, ev.Problem, ev.Status)
			if reason == "" {
				reason = "completed"
			}
			r.finishSlotFromEvent(ctx, meta.ConnectionID, instanceID, strings.TrimSpace(ev.ThreadID), status, reason)

		case agentproto.EventSystemError:
			r.mu.Lock()
			slot := r.lookupSlotLocked(instanceID)
			ignoreErr := slot == nil || slot.finished || !r.sameConnLocked(slot, meta.ConnectionID) || slot.awaitingPrompt
			r.mu.Unlock()
			if ignoreErr {
				continue
			}
			reason := formatCarrierErrorReason(ev.ErrorMessage, ev.Problem, "")
			if reason == "" {
				continue
			}
			r.finishSlotFromEvent(ctx, meta.ConnectionID, instanceID, strings.TrimSpace(ev.ThreadID), team.RunFailed, reason)
		}
	}
}

func (r *TeamCarrierRuntime) OnCarrierCommandAck(ctx context.Context, meta relayws.ConnectionMeta, instanceID string, ack agentproto.CommandAck) {
	if ack.Accepted {
		return
	}
	cmdID := strings.TrimSpace(ack.CommandID)
	if strings.HasPrefix(cmdID, "tsteer") || strings.HasPrefix(cmdID, "tintr") {
		log.Printf("team carrier %s ignoring non-fatal command ack failure for %s: %s", instanceID, cmdID, strings.TrimSpace(ack.Error))
		return
	}
	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	if slot != nil && !r.sameConnLocked(slot, meta.ConnectionID) {
		r.mu.Unlock()
		return
	}
	if slot != nil && slot.promptCommandID != "" && cmdID != "" && cmdID != slot.promptCommandID {
		r.mu.Unlock()
		log.Printf("team carrier %s ignoring stale command ack failure (%s != %s): %s", instanceID, cmdID, slot.promptCommandID, strings.TrimSpace(ack.Error))
		return
	}
	r.mu.Unlock()
	reason := strings.TrimSpace(ack.Error)
	if reason == "" {
		reason = "command rejected"
	}
	r.finishSlotFromEvent(ctx, meta.ConnectionID, instanceID, "", team.RunFailed, "command_rejected: "+reason)
}

func (r *TeamCarrierRuntime) OnCarrierDisconnect(ctx context.Context, meta relayws.ConnectionMeta, instanceID string) {
	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	if slot == nil || !r.sameConnLocked(slot, meta.ConnectionID) {
		r.mu.Unlock()
		return
	}
	if slot.idle {
		if slot.idleTimer != nil {
			slot.idleTimer.Stop()
			slot.idleTimer = nil
		}
		r.deleteIdleSlotIfMatchedLocked(slot)
		delete(r.carrierSlots, slot.carrierInstanceID)
		slot.idle = false
		slot.finished = true
		r.mu.Unlock()
		return
	}
	if slot.finished || slot.stopping {
		r.mu.Unlock()
		return
	}
	activeID := slot.instanceID
	dmSink := slot.dmSink
	sessionID := slot.sessionID
	slot.dmSink = nil
	slot.finished = true
	delete(r.slots, slot.instanceID)
	delete(r.carrierSlots, slot.carrierInstanceID)
	r.mu.Unlock()

	if dmSink != nil {
		dmSink.OnCompleted(ctx, sessionID, team.RunFailed, "carrier_disconnected")
	} else if coord := r.getCoordinator(); coord != nil && activeID != "" {
		_ = coord.HandleCarrierDisconnect(ctx, activeID)
	}
}

func (r *TeamCarrierRuntime) finishSlotFromEvent(ctx context.Context, connID uint64, instanceID, threadID string, status team.RunStatus, reason string) {
	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	if slot == nil || slot.finished || !r.sameConnLocked(slot, connID) {
		r.mu.Unlock()
		return
	}
	if threadID == "" {
		threadID = slot.sessionID
	} else {
		slot.sessionID = threadID
	}
	runID := slot.runID
	pid := slot.pid
	savedConnID := slot.connID
	dmSink := slot.dmSink
	slot.dmSink = nil
	slot.finished = true
	carrierID := slot.carrierInstanceID
	if carrierID == "" {
		carrierID = slot.instanceID
	}
	delete(r.slots, slot.instanceID)
	ttl := r.warmTTLForBackendLocked(slot.backend)
	canWarm := status == team.RunDone && !slot.stopping && (slot.tokenFilePath != "" || slot.isDirectChat) && savedConnID != 0 && ttl > 0 && (r.app == nil || !r.app.isBackendUpgradeActive(slot.backend))
	if !canWarm {
		delete(r.carrierSlots, carrierID)
	}
	r.mu.Unlock()

	if dmSink != nil {
		dmSink.OnCompleted(ctx, threadID, status, reason)
	} else if coord := r.getCoordinator(); coord != nil && runID != "" {
		_ = coord.HandleCarrierTurnCompleted(ctx, runID, threadID, status, reason)
	}

	var evicted *teamCarrierSlot
	shouldCleanupCurrent := !canWarm
	if canWarm {
		r.mu.Lock()
		stillEligible := !slot.stopping && !slot.idle &&
			(r.app == nil || !r.app.isBackendUpgradeActive(slot.backend)) &&
			(!slot.relayBacked || r.app == nil || r.app.hasCarrierConnection(carrierID, savedConnID))
		if stillEligible {
			evicted = r.parkSlotLocked(slot, ttl)
			shouldCleanupCurrent = false
		} else {
			delete(r.carrierSlots, carrierID)
			shouldCleanupCurrent = true
		}
		r.mu.Unlock()
	}
	if evicted != nil {
		go r.cleanupFinishedCarrier(evicted.carrierInstanceID, evicted.connID, evicted.pid)
	}
	if shouldCleanupCurrent {
		go r.cleanupFinishedCarrier(carrierID, savedConnID, pid)
	}
}

func (r *TeamCarrierRuntime) cleanupFinishedCarrier(instanceID string, connID uint64, pid int) {
	r.cleanupCarrierWithGrace(instanceID, connID, pid, time.Second)
}

func (r *TeamCarrierRuntime) sameConnLocked(slot *teamCarrierSlot, connID uint64) bool {
	if slot == nil {
		return false
	}
	return connID == 0 || slot.connID == 0 || slot.connID == connID
}

func (r *TeamCarrierRuntime) getCoordinator() *team.Coordinator {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.coord
}

func problemErrorText(problem *agentproto.ErrorInfo) string {
	if problem == nil {
		return ""
	}
	return xutil.FirstNonEmpty(strings.TrimSpace(problem.Message), strings.TrimSpace(problem.Code))
}

func formatCarrierErrorReason(errMsg string, problem *agentproto.ErrorInfo, fallback string) string {
	var problemMsg, code string
	if problem != nil {
		problemMsg = strings.TrimSpace(problem.Message)
		code = strings.TrimSpace(problem.Code)
	}
	msg := xutil.FirstNonEmpty(strings.TrimSpace(errMsg), problemMsg)
	if code != "" {
		switch {
		case msg == "":
			return code
		case !strings.Contains(strings.ToLower(msg), strings.ToLower(code)):
			return code + ": " + msg
		}
	}
	if msg != "" {
		return msg
	}
	return strings.TrimSpace(fallback)
}

func mapCarrierTurnStatus(rawStatus, errorMessage string) team.RunStatus {
	if strings.TrimSpace(errorMessage) != "" {
		return team.RunFailed
	}
	switch strings.ToLower(strings.TrimSpace(rawStatus)) {
	case "failed", "error":
		return team.RunFailed
	case "interrupted", "canceled", "cancelled":
		return team.RunCanceled
	default:
		return team.RunDone
	}
}

func (r *TeamCarrierRuntime) handleCarrierRequestStarted(connID uint64, instanceID string, ev agentproto.Event) {
	reqID := strings.TrimSpace(ev.RequestID)
	if r == nil || r.app == nil || reqID == "" {
		return
	}
	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	if slot == nil || slot.finished || !r.sameConnLocked(slot, connID) {
		r.mu.Unlock()
		return
	}
	targetWSID := slot.carrierInstanceID
	if targetWSID == "" {
		targetWSID = instanceID
	}
	projectID := slot.projectID
	roleID := slot.roleID
	isDirectChat := slot.isDirectChat
	threadID := strings.TrimSpace(ev.ThreadID)
	if threadID == "" {
		threadID = slot.sessionID
	}
	turnID := strings.TrimSpace(ev.TurnID)
	if turnID == "" {
		turnID = slot.turnID
	}
	r.mu.Unlock()

	response := map[string]any{
		"type":     "approval",
		"decision": "accept",
		"approved": true,
		"optionId": selectTeamAllowOptionID(ev.RequestPrompt),
	}
	if ev.RequestPrompt != nil {
		switch ev.RequestPrompt.Type {
		case agentproto.RequestTypeRequestUserInput,
			agentproto.RequestTypeUnsupportedServerRequest,
			agentproto.RequestTypeToolCallback,
			agentproto.RequestTypeMCPServerElicitation:
			declineMsg := "Non-interactive team role: please continue autonomously or use `teamctl decision ask` if human confirmation is strictly required."
			if isDirectChat {
				declineMsg = "Non-interactive role chat: please reply directly in your assistant message if user input is needed."
			}
			response = map[string]any{
				"type":     "approval",
				"decision": "decline",
				"approved": false,
				"optionId": "reject",
				"message":  declineMsg,
			}
		}
	}

	_ = r.app.SendCarrierCommand(targetWSID, agentproto.Command{
		CommandID: team.NewID("treq"),
		IssuedAt:  time.Now().UTC(),
		Kind:      agentproto.CommandRequestRespond,
		Origin: agentproto.Origin{
			Surface: "team:" + strings.TrimSpace(projectID),
			UserID:  roleID,
			ChatID:  projectID,
		},
		Target: agentproto.Target{
			ThreadID: threadID,
			TurnID:   turnID,
		},
		Request: agentproto.Request{
			RequestID: reqID,
			Response:  response,
		},
	})
}

func selectTeamAllowOptionID(prompt *agentproto.RequestPrompt) string {
	if prompt == nil || len(prompt.Options) == 0 {
		return "once"
	}
	for _, opt := range prompt.Options {
		id := strings.ToLower(strings.TrimSpace(opt.OptionID))
		if strings.Contains(id, "always") || strings.Contains(id, "allow") || strings.Contains(id, "once") || strings.Contains(id, "accept") {
			return opt.OptionID
		}
	}
	return strings.TrimSpace(prompt.Options[0].OptionID)
}

func buildTeamCodexResumePolicy(projection *codexprofile.RuntimeProjection, standingPrompt string) *agentproto.CodexResumePolicy {
	standingPrompt = strings.TrimSpace(standingPrompt)
	if projection != nil {
		thread := projection.Thread
		thread.DeveloperInstruction = mergeStandingInstruction(thread.DeveloperInstruction, standingPrompt)
		if policy := orchestrator.CodexResumePolicyFromContract(&projection.Connection, &thread); policy != nil {
			return policy
		}
	}
	if standingPrompt == "" {
		return nil
	}
	return agentproto.NormalizeCodexResumePolicy(&agentproto.CodexResumePolicy{
		Mode:                  agentproto.CodexResumeApplyTargetProfile,
		InheritNativeProvider: true,
		ConnectionContractID:  "team-native-fallback",
		ThreadPolicyID:        "team-standing",
		ModelMode:             agentproto.CodexThreadValueDefault,
		ReviewModelMode:       agentproto.CodexReviewModelConfig,
		ReasoningMode:         agentproto.CodexThreadValueDefault,
		DeveloperInstruction:  standingPrompt,
	})
}

func mergeTeamClaudeAppendSystemPrompt(env []string, standingPrompt string) []string {
	return mergeTeamAppendSystemPrompt(env, config.ClaudeAppendSystemPromptEnv, standingPrompt)
}

func mergeTeamAppendSystemPrompt(env []string, envKey, standingPrompt string) []string {
	standingPrompt = strings.TrimSpace(standingPrompt)
	if standingPrompt == "" {
		return env
	}
	existing := lookupTeamEnvValue(env, envKey)
	merged := mergeStandingInstruction(existing, standingPrompt)
	return config.UpsertEnvValue(env, envKey, merged)
}

func mergeStandingInstruction(base, standing string) string {
	base = strings.TrimSpace(base)
	standing = strings.TrimSpace(standing)
	switch {
	case base == "":
		return standing
	case standing == "":
		return base
	default:
		return base + "\n\n" + standing
	}
}

func lookupTeamEnvValue(env []string, key string) string {
	prefix := key + "="
	val := ""
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			val = strings.TrimPrefix(entry, prefix)
		}
	}
	return strings.TrimSpace(val)
}
