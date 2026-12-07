package wrapper

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/adapter/claude"
	"github.com/kxn/codex-remote-feishu/internal/claudesessionstore"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
	"github.com/kxn/codex-remote-feishu/internal/pathcompare"
)

type claudeBackendRuntime struct {
	mu                        sync.Mutex
	translator                *claude.Translator
	workspaceRoot             string
	configDir                 string
	initialLaunchResume       *claudeLaunchResumeTarget
	pendingLaunchResume       *claudeLaunchResumeTarget
	pendingRestartCommandID   string
	completedRestartCommandID string
	expectedResumeThread      *claudeLaunchResumeTarget
}

type claudeLaunchResumeTarget struct {
	ThreadID      string
	CWD           string
	Ephemeral     bool
	ForkEphemeral bool
	ReviewerAgent string
}

func newClaudeBackendRuntime(cfg Config) *claudeBackendRuntime {
	runtime := &claudeBackendRuntime{
		translator:    claude.NewTranslator(cfg.InstanceID),
		workspaceRoot: cfg.WorkspaceRoot,
		configDir:     nativeClaudeConfigDir(cfg.ChildEnv),
	}
	if threadID := strings.TrimSpace(cfg.ResumeThreadID); threadID != "" {
		runtime.initialLaunchResume = &claudeLaunchResumeTarget{
			ThreadID: threadID,
			CWD:      pathcanon.Native(cfg.WorkspaceRoot),
		}
	}
	return runtime
}

func (r *claudeBackendRuntime) Backend() agentproto.Backend {
	return agentproto.BackendClaude
}

func (r *claudeBackendRuntime) Capabilities() agentproto.Capabilities {
	return agentproto.DefaultCapabilitiesForBackend(agentproto.BackendClaude)
}

func (r *claudeBackendRuntime) Launch(ctx context.Context, app *App, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) (*childSession, error) {
	if app == nil {
		return nil, nil
	}
	r.mu.Lock()
	resume := r.consumeLaunchResumeTarget()
	resumeThreadID := ""
	if resume != nil {
		resumeThreadID = strings.TrimSpace(resume.ThreadID)
	}
	r.translator.PrepareForChildLaunch(resumeThreadID)
	r.mu.Unlock()
	session, err := app.launchClaudeChildSession(ctx, rawLogger, reportProblem, resume)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if resume != nil {
		copy := *resume
		r.expectedResumeThread = &copy
	} else {
		r.expectedResumeThread = nil
	}
	r.mu.Unlock()
	return session, nil
}

func (r *claudeBackendRuntime) ObserveClient(line []byte) (runtimeObserveResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result, err := r.translator.ObserveClient(line)
	if err != nil {
		return runtimeObserveResult{}, err
	}
	return runtimeObserveResult{
		Events:          result.Events,
		OutboundToChild: result.OutboundToClaude,
		Suppress:        result.Suppress,
	}, nil
}

func (r *claudeBackendRuntime) ObserveServer(line []byte) (runtimeObserveResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result, err := r.translator.ObserveServer(line)
	if err != nil {
		return runtimeObserveResult{}, err
	}
	if r.expectedResumeThread != nil {
		if sessionID := strings.TrimSpace(r.translator.RuntimeStateSnapshot().SessionID); sessionID != "" {
			r.expectedResumeThread = nil
		}
	}
	return runtimeObserveResult{
		Events:                   result.Events,
		OutboundToChild:          result.OutboundToClaude,
		OutboundToParent:         result.OutboundToParent,
		ResolvedCommandResponses: mapClaudeResolvedCommandResponses(result.ResolvedCommandResponses),
		Suppress:                 result.Suppress,
	}, nil
}

func (r *claudeBackendRuntime) TranslateCommand(command agentproto.Command) (runtimeCommandResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	snapshot := r.translator.RuntimeStateSnapshot()
	snapshot.ConfigDir = r.configDir
	if events, handled, err := claudesessionstore.HandleLocalCommand(command, r.workspaceRoot, snapshot); handled {
		if err != nil {
			return runtimeCommandResult{}, err
		}
		return runtimeCommandResult{Events: events}, nil
	}
	if plan, err := r.restartPlanForCommand(command); err != nil {
		return runtimeCommandResult{}, err
	} else if plan != nil {
		return runtimeCommandResult{Restart: plan}, nil
	}
	outbound, err := r.translator.TranslateCommand(command)
	if err != nil {
		return runtimeCommandResult{}, err
	}
	phases, err := r.newClaudeCommandPhases(command, outbound)
	if err != nil {
		return runtimeCommandResult{}, err
	}
	return runtimeCommandResult{Phases: phases}, nil
}

func mapClaudeResolvedCommandResponses(responses []claude.ResolvedCommandResponse) []runtimeResolvedCommandResponse {
	if len(responses) == 0 {
		return nil
	}
	mapped := make([]runtimeResolvedCommandResponse, 0, len(responses))
	for _, response := range responses {
		requestID := strings.TrimSpace(response.RequestID)
		if requestID == "" {
			continue
		}
		mapped = append(mapped, runtimeResolvedCommandResponse{
			RequestID:     requestID,
			RejectMessage: strings.TrimSpace(response.RejectMessage),
		})
	}
	if len(mapped) == 0 {
		return nil
	}
	return mapped
}

func (r *claudeBackendRuntime) newClaudeCommandPhases(command agentproto.Command, outbound [][]byte) ([]runtimeCommandPhase, error) {
	phases := singleRuntimeCommandPhases(outbound)
	abort := func() {
		r.abortTranslatedCommand(command.CommandID)
	}
	for index := range phases {
		phases[index].Abort = abort
	}
	if command.Kind != agentproto.CommandPromptSend || len(outbound) < 2 {
		return phases, nil
	}
	gate, ok, err := newClaudePermissionModeResponseGate(command, outbound[0])
	if err != nil {
		return nil, err
	}
	if !ok {
		return phases, nil
	}
	phases = []runtimeCommandPhase{{
		OutboundToChild: [][]byte{outbound[0]},
		ResponseGate:    gate,
	}}
	if len(outbound) > 1 {
		phases = append(phases, runtimeCommandPhase{
			OutboundToChild: append([][]byte(nil), outbound[1:]...),
		})
	}
	return phases, nil
}

func (r *claudeBackendRuntime) abortTranslatedCommand(commandID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.translator.AbortCommand(commandID)
}

func newClaudePermissionModeResponseGate(command agentproto.Command, frame []byte) (*runtimeCommandResponseGate, bool, error) {
	var message map[string]any
	if err := json.Unmarshal(frame, &message); err != nil {
		return nil, false, agentproto.ErrorInfo{
			Code:             "invalid_claude_permission_frame",
			Layer:            "wrapper",
			Stage:            "translate_command",
			Operation:        string(command.Kind),
			Message:          "wrapper 无法解析 Claude 权限切换请求。",
			Details:          err.Error(),
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		}
	}
	if strings.TrimSpace(lookupStringFromMap(message, "type")) != "control_request" {
		return nil, false, nil
	}
	request, _ := message["request"].(map[string]any)
	if strings.TrimSpace(lookupStringFromMap(request, "subtype")) != "set_permission_mode" {
		return nil, false, nil
	}
	requestID := strings.TrimSpace(lookupStringFromMap(message, "request_id"))
	if requestID == "" {
		return nil, false, agentproto.ErrorInfo{
			Code:             "missing_command_request_id",
			Layer:            "wrapper",
			Stage:            "translate_command",
			Operation:        string(command.Kind),
			Message:          "wrapper 生成 Claude 权限切换请求时缺少 request id。",
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		}
	}
	return &runtimeCommandResponseGate{
		RequestID: requestID,
		RejectProblem: agentproto.ErrorInfo{
			Code:             "claude_permission_mode_rejected",
			Layer:            "wrapper",
			Stage:            "command_response",
			Operation:        string(command.Kind),
			Message:          "本地 Claude 拒绝了这次权限或 Plan 模式切换。",
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		},
		Timeout: steerCommandResponseTimeout,
		TimeoutProblem: agentproto.ErrorInfo{
			Code:             "claude_permission_mode_response_timeout",
			Layer:            "wrapper",
			Stage:            "command_response",
			Operation:        string(command.Kind),
			Message:          "等待本地 Claude 确认权限或 Plan 模式切换时超时。",
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		},
		SuppressFrame: true,
	}, true, nil
}

func (r *claudeBackendRuntime) PrepareChildRestart(commandID string, dispatchPlan agentproto.PromptDispatchPlan, _ *agentproto.CodexResumePolicy) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	resume, err := r.resolveLaunchResumeTarget(dispatchPlan)
	if err != nil {
		return err
	}
	r.pendingLaunchResume = resume
	r.pendingRestartCommandID = strings.TrimSpace(commandID)
	return nil
}

func (r *claudeBackendRuntime) BuildChildRestartRestoreFrame(commandID string) ([]byte, string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.translator.BuildChildRestartRestoreFrame(commandID)
}

func (r *claudeBackendRuntime) CancelChildRestartRestore(requestID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.translator.CancelChildRestartRestore(requestID)
}

func (r *claudeBackendRuntime) SetDebugLogger(debugLog func(string, ...any)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.translator.SetDebugLogger(debugLog)
}

func (r *claudeBackendRuntime) restartPlanForCommand(command agentproto.Command) (*runtimeCommandRestart, error) {
	if command.Kind != agentproto.CommandPromptSend {
		return nil, nil
	}
	if commandID := strings.TrimSpace(command.CommandID); commandID != "" && commandID == r.completedRestartCommandID {
		r.completedRestartCommandID = ""
		return nil, nil
	}
	dispatchPlan := agentproto.PromptDispatchPlanFromTarget(command.Target)
	if dispatchPlan.ExecutionMode == agentproto.PromptExecutionModeForkEphemeral {
		sourceThreadID := strings.TrimSpace(dispatchPlan.SourceThreadID)
		if sourceThreadID == "" {
			return nil, nil
		}
		resume, found, err := r.lookupForkSourceTarget(dispatchPlan)
		if err != nil {
			return nil, err
		}
		if !found || resume == nil {
			return nil, nil
		}
		dispatchPlan.SourceThreadID = resume.ThreadID
		if strings.TrimSpace(dispatchPlan.CWD) == "" {
			dispatchPlan.CWD = resume.CWD
		}
		return &runtimeCommandRestart{DispatchPlan: dispatchPlan}, nil
	}
	targetThreadID := strings.TrimSpace(dispatchPlan.ExecutionThreadID)
	current := r.currentResumeTarget()
	if dispatchPlan.ExecutionMode == agentproto.PromptExecutionModeStartEphemeral {
		if strings.TrimSpace(dispatchPlan.CWD) == "" {
			if current != nil && strings.TrimSpace(current.CWD) != "" {
				dispatchPlan.CWD = strings.TrimSpace(current.CWD)
			} else {
				dispatchPlan.CWD = strings.TrimSpace(r.workspaceRoot)
			}
		}
		return &runtimeCommandRestart{DispatchPlan: dispatchPlan}, nil
	}
	if dispatchPlan.ExecutionMode == agentproto.PromptExecutionModeStartNew && targetThreadID == "" {
		if current == nil || strings.TrimSpace(current.ThreadID) == "" {
			return nil, nil
		}
		if strings.TrimSpace(dispatchPlan.CWD) == "" {
			dispatchPlan.CWD = strings.TrimSpace(current.CWD)
			if dispatchPlan.CWD == "" {
				dispatchPlan.CWD = strings.TrimSpace(r.workspaceRoot)
			}
		}
		return &runtimeCommandRestart{DispatchPlan: dispatchPlan}, nil
	}
	if targetThreadID == "" {
		return nil, nil
	}
	if current != nil && strings.EqualFold(strings.TrimSpace(current.ThreadID), targetThreadID) {
		return nil, nil
	}
	resume, found, err := r.lookupStoredResumeTarget(dispatchPlan)
	if err != nil {
		return nil, err
	}
	if !found || resume == nil {
		return nil, nil
	}
	dispatchPlan.ExecutionThreadID = resume.ThreadID
	if strings.TrimSpace(dispatchPlan.CWD) == "" {
		dispatchPlan.CWD = resume.CWD
	}
	return &runtimeCommandRestart{DispatchPlan: dispatchPlan}, nil
}

func (r *claudeBackendRuntime) resolveLaunchResumeTarget(dispatchPlan agentproto.PromptDispatchPlan) (*claudeLaunchResumeTarget, error) {
	dispatchPlan = agentproto.NormalizePromptDispatchPlan(dispatchPlan)
	if dispatchPlan.ExecutionMode == agentproto.PromptExecutionModeForkEphemeral {
		resume, found, err := r.lookupForkSourceTarget(dispatchPlan)
		if err != nil {
			return nil, err
		}
		if !found || resume == nil {
			return nil, agentproto.ErrorInfo{
				Code:      "claude_fork_source_thread_not_found",
				Layer:     "wrapper",
				Stage:     "prepare_child_restart",
				Operation: string(agentproto.CommandPromptSend),
				Message:   "目标 Claude 会话当前不可 fork，当前不能直接从这个会话创建临时分支。",
				ThreadID:  strings.TrimSpace(dispatchPlan.SourceThreadID),
			}
		}
		resume.Ephemeral = true
		resume.ForkEphemeral = true
		if dispatchPlan.Purpose == agentproto.PromptPurposeReview {
			resume.ReviewerAgent = "reviewer"
		}
		return resume, nil
	}
	threadID := strings.TrimSpace(dispatchPlan.ExecutionThreadID)
	cwd := strings.TrimSpace(dispatchPlan.CWD)
	if dispatchPlan.ExecutionMode == agentproto.PromptExecutionModeStartEphemeral {
		if cwd == "" {
			cwd = strings.TrimSpace(r.workspaceRoot)
		}
		return &claudeLaunchResumeTarget{
			CWD:       cwd,
			Ephemeral: true,
		}, nil
	}
	if threadID == "" {
		if dispatchPlan.ExecutionMode == agentproto.PromptExecutionModeStartNew {
			return nil, nil
		}
		current := r.currentResumeTarget()
		if current == nil || strings.TrimSpace(current.ThreadID) == "" {
			return nil, nil
		}
		copy := *current
		return &copy, nil
	}
	resume, found, err := r.lookupStoredResumeTarget(dispatchPlan)
	if err != nil {
		return nil, err
	}
	if !found || resume == nil {
		return nil, agentproto.ErrorInfo{
			Code:      "claude_resume_thread_not_found",
			Layer:     "wrapper",
			Stage:     "prepare_child_restart",
			Operation: string(agentproto.CommandPromptSend),
			Message:   "目标 Claude 会话当前不可恢复，当前不能直接切回这个会话。",
			ThreadID:  threadID,
		}
	}
	if cwd == "" {
		cwd = resume.CWD
	}
	return &claudeLaunchResumeTarget{
		ThreadID: threadID,
		CWD:      cwd,
	}, nil
}

func (r *claudeBackendRuntime) lookupForkSourceTarget(dispatchPlan agentproto.PromptDispatchPlan) (*claudeLaunchResumeTarget, bool, error) {
	dispatchPlan = agentproto.NormalizePromptDispatchPlan(dispatchPlan)
	sourceThreadID := strings.TrimSpace(dispatchPlan.SourceThreadID)
	if sourceThreadID == "" {
		return nil, false, nil
	}
	sourcePlan := dispatchPlan
	sourcePlan.ExecutionMode = agentproto.PromptExecutionModeResumeExisting
	sourcePlan.ExecutionThreadID = sourceThreadID
	sourcePlan.SourceThreadID = ""
	return r.lookupStoredResumeTarget(sourcePlan)
}

func (r *claudeBackendRuntime) lookupStoredResumeTarget(dispatchPlan agentproto.PromptDispatchPlan) (*claudeLaunchResumeTarget, bool, error) {
	dispatchPlan = agentproto.NormalizePromptDispatchPlan(dispatchPlan)
	threadID := strings.TrimSpace(dispatchPlan.ExecutionThreadID)
	if threadID == "" {
		return nil, false, nil
	}
	cwd := strings.TrimSpace(dispatchPlan.CWD)
	if meta, err := claudesessionstore.ResolveResumeSession(r.workspaceRoot, threadID, r.configDir); err != nil {
		return nil, false, agentproto.ErrorInfo{
			Code:      "claude_resume_workspace_mismatch",
			Layer:     "wrapper",
			Stage:     "prepare_child_restart",
			Operation: string(agentproto.CommandPromptSend),
			Message:   "目标 Claude 会话不属于当前工作区，当前不能直接恢复到这个会话。",
			Details:   err.Error(),
			ThreadID:  threadID,
		}
	} else if meta == nil {
		return nil, false, nil
	} else if meta != nil && strings.TrimSpace(meta.CWD) != "" {
		cwd = strings.TrimSpace(meta.CWD)
	}
	if cwd == "" {
		cwd = strings.TrimSpace(r.workspaceRoot)
	}
	if strings.TrimSpace(cwd) != "" && strings.TrimSpace(r.workspaceRoot) != "" &&
		!pathcompare.SameCleanPlatformPath(cwd, r.workspaceRoot) {
		return nil, false, agentproto.ErrorInfo{
			Code:      "claude_resume_workspace_mismatch",
			Layer:     "wrapper",
			Stage:     "prepare_child_restart",
			Operation: string(agentproto.CommandPromptSend),
			Message:   "目标 Claude 会话不属于当前工作区，当前不能直接恢复到这个会话。",
			Details:   "target cwd does not match wrapper workspace root",
			ThreadID:  threadID,
		}
	}
	return &claudeLaunchResumeTarget{
		ThreadID: threadID,
		CWD:      cwd,
	}, true, nil
}

func (r *claudeBackendRuntime) consumeLaunchResumeTarget() *claudeLaunchResumeTarget {
	if r == nil {
		return nil
	}
	if r.pendingLaunchResume != nil {
		resume := r.pendingLaunchResume
		r.pendingLaunchResume = nil
		r.completedRestartCommandID = r.pendingRestartCommandID
		r.pendingRestartCommandID = ""
		return resume
	}
	if r.initialLaunchResume != nil {
		resume := r.initialLaunchResume
		r.initialLaunchResume = nil
		return resume
	}
	return nil
}

func (r *claudeBackendRuntime) currentResumeTarget() *claudeLaunchResumeTarget {
	if r == nil {
		return nil
	}
	if r.expectedResumeThread != nil {
		copy := *r.expectedResumeThread
		return &copy
	}
	runtime := r.translator.RuntimeStateSnapshot()
	if strings.TrimSpace(runtime.SessionID) == "" {
		return nil
	}
	return &claudeLaunchResumeTarget{
		ThreadID: strings.TrimSpace(runtime.SessionID),
		CWD:      strings.TrimSpace(runtime.CWD),
	}
}

func nativeClaudeConfigDir(env []string) string {
	if len(env) == 0 {
		return ""
	}
	if dir := envutil.LookupPlatformOrEmpty(env, "CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	home := config.HomeDirFromEnv(env)
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".claude")
}
