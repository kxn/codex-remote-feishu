package wrapper

import (
	"context"
	"strings"
	"sync"
	"time"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/adapter/codex"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
)

type runtimeObserveResult struct {
	Events                   []agentproto.Event
	OutboundToChild          [][]byte
	OutboundToParent         [][]byte
	ResolvedCommandResponses []runtimeResolvedCommandResponse
	Suppress                 bool
}

type runtimeResolvedCommandResponse struct {
	RequestID     string
	RejectMessage string
}

type runtimeCommandPhase struct {
	OutboundToChild   [][]byte
	ResponseGate      *runtimeCommandResponseGate
	Abort             func()
	Cleanup           func(success bool)
	PreserveOnTimeout bool
}

type runtimeCommandResult struct {
	Events  []agentproto.Event
	Phases  []runtimeCommandPhase
	Restart *runtimeCommandRestart
}

type runtimeCommandRestart struct {
	DispatchPlan agentproto.PromptDispatchPlan
}

type runtimeCommandResponseGate struct {
	RequestID      string
	RejectProblem  agentproto.ErrorInfo
	Timeout        time.Duration
	TimeoutProblem agentproto.ErrorInfo
	SuppressFrame  bool
}

type backendRuntime interface {
	Backend() agentproto.Backend
	Capabilities() agentproto.Capabilities
	Launch(context.Context, *App, *debuglog.RawLogger, func(agentproto.ErrorInfo)) (*childSession, error)
	ObserveClient([]byte) (runtimeObserveResult, error)
	ObserveServer([]byte) (runtimeObserveResult, error)
	TranslateCommand(agentproto.Command) (runtimeCommandResult, error)
	PrepareChildRestart(string, agentproto.PromptDispatchPlan, *agentproto.CodexResumePolicy) error
	BuildChildRestartRestoreFrame(string) ([]byte, string, bool, error)
	CancelChildRestartRestore(string)
}

type runtimeDebugLogger interface {
	SetDebugLogger(func(string, ...any))
}

func cleanupBackendRuntime(runtime backendRuntime) {
	if cleanup, ok := runtime.(interface{ Cleanup() }); ok {
		cleanup.Cleanup()
	}
}

func newBackendRuntime(cfg Config) backendRuntime {
	backend, ok := agentproto.ParseBackend(cfg.Backend)
	if !ok {
		return &unsupportedBackendRuntime{backend: agentproto.Backend(strings.TrimSpace(string(cfg.Backend)))}
	}
	switch backend {
	case agentproto.BackendCodexLive:
		return newCodexLiveBackendRuntime(cfg)
	case agentproto.BackendClaude:
		return newClaudeBackendRuntime(cfg)
	case agentproto.BackendOpenCode:
		return &opencodeBackendRuntime{
			translator: acpadapter.NewTranslatorWithOptions(cfg.InstanceID, cfg.WorkspaceRoot, acpadapter.TranslatorOptions{
				Dialect:       acpadapter.DialectOpenCode,
				InitialEffort: strings.TrimSpace(cfg.OpenCodeEffort),
			}),
		}
	case agentproto.BackendAntigravity:
		return newAntigravityBackendRuntime(cfg)
	case agentproto.BackendDeepSeek:
		return newDeepSeekBackendRuntime(cfg)
	default:
		return &codexBackendRuntime{
			translator:   codex.NewTranslator(cfg.InstanceID),
			shellCommand: newShellCommandRuntime(cfg.RuntimePaths.StateDir, cfg.InstanceID),
		}
	}
}

type unsupportedBackendRuntime struct {
	backend agentproto.Backend
}

func (r *unsupportedBackendRuntime) Backend() agentproto.Backend {
	return r.backend
}

func (r *unsupportedBackendRuntime) Capabilities() agentproto.Capabilities {
	return agentproto.Capabilities{}
}

func (r *unsupportedBackendRuntime) Launch(context.Context, *App, *debuglog.RawLogger, func(agentproto.ErrorInfo)) (*childSession, error) {
	return nil, agentproto.ErrorInfo{
		Code:    "backend_unsupported",
		Layer:   "wrapper",
		Stage:   "launch",
		Message: "backend_unsupported",
	}
}

func (r *unsupportedBackendRuntime) ObserveClient([]byte) (runtimeObserveResult, error) {
	return runtimeObserveResult{}, nil
}

func (r *unsupportedBackendRuntime) ObserveServer([]byte) (runtimeObserveResult, error) {
	return runtimeObserveResult{}, nil
}

func (r *unsupportedBackendRuntime) TranslateCommand(command agentproto.Command) (runtimeCommandResult, error) {
	return runtimeCommandResult{}, agentproto.ErrorInfo{
		Code:      "backend_unsupported",
		Layer:     "wrapper",
		Stage:     "translate_command",
		Operation: string(command.Kind),
		Message:   "backend_unsupported",
		CommandID: command.CommandID,
		ThreadID:  command.Target.ThreadID,
		TurnID:    command.Target.TurnID,
	}
}

func (r *unsupportedBackendRuntime) PrepareChildRestart(string, agentproto.PromptDispatchPlan, *agentproto.CodexResumePolicy) error {
	return nil
}

func (r *unsupportedBackendRuntime) BuildChildRestartRestoreFrame(string) ([]byte, string, bool, error) {
	return nil, "", false, nil
}

func (r *unsupportedBackendRuntime) CancelChildRestartRestore(string) {}

type opencodeBackendRuntime struct {
	mu         sync.Mutex
	translator *acpadapter.Translator
}

func (r *opencodeBackendRuntime) Backend() agentproto.Backend {
	return agentproto.BackendOpenCode
}

func (r *opencodeBackendRuntime) Capabilities() agentproto.Capabilities {
	return agentproto.DefaultCapabilitiesForBackend(agentproto.BackendOpenCode)
}

func (r *opencodeBackendRuntime) Launch(ctx context.Context, app *App, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) (*childSession, error) {
	if app == nil {
		return nil, nil
	}
	return app.launchOpenCodeChildSession(ctx, rawLogger, reportProblem, r.translator)
}

func (r *opencodeBackendRuntime) ObserveClient(line []byte) (runtimeObserveResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result, err := r.translator.ObserveClient(line)
	if err != nil {
		return runtimeObserveResult{}, err
	}
	return mapOpenCodeObserveResult(result), nil
}

func (r *opencodeBackendRuntime) ObserveServer(line []byte) (runtimeObserveResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result, err := r.translator.ObserveServer(line)
	if err != nil {
		return runtimeObserveResult{}, err
	}
	return mapOpenCodeObserveResult(result), nil
}

func (r *opencodeBackendRuntime) TranslateCommand(command agentproto.Command) (runtimeCommandResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result, err := r.translator.TranslateCommand(command)
	if err != nil {
		return runtimeCommandResult{}, err
	}
	return runtimeCommandResult{
		Events: result.Events,
		Phases: singleRuntimeCommandPhases(result.OutboundToChild),
	}, nil
}

func (r *opencodeBackendRuntime) SetDebugLogger(debugLog func(string, ...any)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.translator != nil {
		r.translator.SetDebugLogger(debugLog)
	}
}

func (r *opencodeBackendRuntime) PrepareChildRestart(string, agentproto.PromptDispatchPlan, *agentproto.CodexResumePolicy) error {
	return nil
}

func (r *opencodeBackendRuntime) BuildChildRestartRestoreFrame(string) ([]byte, string, bool, error) {
	return nil, "", false, nil
}

func (r *opencodeBackendRuntime) CancelChildRestartRestore(string) {}

func mapOpenCodeObserveResult(result acpadapter.Result) runtimeObserveResult {
	return runtimeObserveResult{
		Events:                   result.Events,
		OutboundToChild:          result.OutboundToChild,
		OutboundToParent:         result.OutboundToParent,
		ResolvedCommandResponses: mapOpenCodeResolvedCommandResponses(result.ResolvedCommandResponses),
		Suppress:                 result.Suppress,
	}
}

func mapOpenCodeResolvedCommandResponses(responses []acpadapter.ResolvedCommandResponse) []runtimeResolvedCommandResponse {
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

type codexBackendRuntime struct {
	mu           sync.Mutex
	translator   *codex.Translator
	shellCommand *shellCommandRuntime
}

func (r *codexBackendRuntime) Backend() agentproto.Backend {
	return agentproto.BackendCodex
}

func (r *codexBackendRuntime) Capabilities() agentproto.Capabilities {
	// Legacy undeclared Codex instances omit both flags in DefaultCapabilitiesForBackend;
	// current wrappers declare ModelCatalog and PromptPrediction explicitly.
	capabilities := agentproto.DefaultCapabilitiesForBackend(agentproto.BackendCodex)
	capabilities.ModelCatalog = true
	capabilities.PromptPrediction = true
	return capabilities
}

func (r *codexBackendRuntime) Launch(ctx context.Context, app *App, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) (*childSession, error) {
	if app == nil {
		return nil, nil
	}
	return app.launchCodexChildSession(ctx, rawLogger, reportProblem)
}

func (r *codexBackendRuntime) ObserveClient(line []byte) (runtimeObserveResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result, err := r.translator.ObserveClient(line)
	if err != nil {
		return runtimeObserveResult{}, err
	}
	return runtimeObserveResult{
		Events:          result.Events,
		OutboundToChild: result.OutboundToCodex,
		Suppress:        result.Suppress,
	}, nil
}

func (r *codexBackendRuntime) ObserveServer(line []byte) (runtimeObserveResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result, err := r.translator.ObserveServer(line)
	if err != nil {
		return runtimeObserveResult{}, err
	}
	r.shellCommand.observeEvents(result.Events)
	return runtimeObserveResult{
		Events:           result.Events,
		OutboundToChild:  result.OutboundToCodex,
		OutboundToParent: result.OutboundToParent,
		Suppress:         result.Suppress,
	}, nil
}

func (r *codexBackendRuntime) TranslateCommand(command agentproto.Command) (runtimeCommandResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	translatedCommand := command
	cleanup := func(bool) {}
	if command.Kind == agentproto.CommandThreadShellCommand {
		var err error
		translatedCommand, cleanup, err = r.shellCommand.prepare(command)
		if err != nil {
			return runtimeCommandResult{}, err
		}
	}
	outbound, err := r.translator.TranslateCommand(translatedCommand)
	if err != nil {
		cleanup(false)
		return runtimeCommandResult{}, err
	}
	result := runtimeCommandResult{Phases: singleRuntimeCommandPhases(outbound)}
	if command.Kind == agentproto.CommandTurnSteer && len(result.Phases) > 0 {
		gate, err := newTurnSteerResponseGate(command, outbound[0])
		if err != nil {
			return runtimeCommandResult{}, err
		}
		result.Phases[0].ResponseGate = gate
	}
	if command.Kind == agentproto.CommandThreadShellCommand && len(result.Phases) > 0 {
		gate, err := newShellCommandResponseGate(command, outbound[0])
		if err != nil {
			cleanup(false)
			return runtimeCommandResult{}, err
		}
		result.Phases[0].ResponseGate = gate
		result.Phases[0].Cleanup = cleanup
		result.Phases[0].PreserveOnTimeout = true
	}
	return result, nil
}

func (r *codexBackendRuntime) PrepareChildRestart(_ string, _ agentproto.PromptDispatchPlan, policy *agentproto.CodexResumePolicy) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shellCommand.invalidateDetection()
	r.translator.PrepareChildRestartRestorePolicy(policy)
	return nil
}

func (r *codexBackendRuntime) Cleanup() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shellCommand.cleanupCurrentRuntime()
}

func (r *codexBackendRuntime) BuildChildRestartRestoreFrame(commandID string) ([]byte, string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.translator.BuildChildRestartRestoreFrame(commandID)
}

func (r *codexBackendRuntime) CancelChildRestartRestore(requestID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.translator.CancelChildRestartRestore(requestID)
}

func (r *codexBackendRuntime) SetDebugLogger(debugLog func(string, ...any)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.translator.SetDebugLogger(debugLog)
}

func singleRuntimeCommandPhases(outbound [][]byte) []runtimeCommandPhase {
	if len(outbound) == 0 {
		return nil
	}
	return []runtimeCommandPhase{{
		OutboundToChild: append([][]byte(nil), outbound...),
	}}
}

func newTurnSteerResponseGate(command agentproto.Command, frame []byte) (*runtimeCommandResponseGate, error) {
	requestID := lookupStringFromRawFrame(frame, "id")
	if strings.TrimSpace(requestID) == "" {
		return nil, agentproto.ErrorInfo{
			Code:             "missing_command_request_id",
			Layer:            "wrapper",
			Stage:            "translate_command",
			Operation:        string(command.Kind),
			Message:          "wrapper 生成追加输入请求时缺少 request id。",
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		}
	}
	return &runtimeCommandResponseGate{
		RequestID: requestID,
		RejectProblem: agentproto.ErrorInfo{
			Code:             "steer_rejected",
			Layer:            "wrapper",
			Stage:            "command_response",
			Operation:        string(command.Kind),
			Message:          "本地 Codex 拒绝了这次追加输入。",
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		},
		Timeout: steerCommandResponseTimeout,
		TimeoutProblem: agentproto.ErrorInfo{
			Code:             "steer_response_timeout",
			Layer:            "wrapper",
			Stage:            "command_response",
			Operation:        string(command.Kind),
			Message:          "等待本地 Codex 确认追加输入时超时。",
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		},
		SuppressFrame: true,
	}, nil
}

func newShellCommandResponseGate(command agentproto.Command, frame []byte) (*runtimeCommandResponseGate, error) {
	requestID := lookupStringFromRawFrame(frame, "id")
	if strings.TrimSpace(requestID) == "" {
		return nil, agentproto.ErrorInfo{
			Code:      "missing_command_request_id",
			Layer:     "wrapper",
			Stage:     "translate_command",
			Operation: string(command.Kind),
			Message:   "wrapper 生成 shell command 请求时缺少 request id。",
			CommandID: command.CommandID,
			ThreadID:  command.Target.ThreadID,
			TurnID:    command.Target.TurnID,
		}
	}
	return &runtimeCommandResponseGate{
		RequestID: requestID,
		RejectProblem: agentproto.ErrorInfo{
			Code:             "shell_command_rejected",
			Layer:            "wrapper",
			Stage:            "command_response",
			Operation:        string(command.Kind),
			Message:          "本地 Codex 拒绝了这次 shell command。",
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		},
		Timeout: steerCommandResponseTimeout,
		TimeoutProblem: agentproto.ErrorInfo{
			Code:             "shell_command_response_timeout",
			Layer:            "wrapper",
			Stage:            "command_response",
			Operation:        string(command.Kind),
			Message:          "等待本地 Codex 确认 shell command 时超时，结果未知。",
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		},
		SuppressFrame: true,
	}, nil
}
