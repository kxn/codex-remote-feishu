package wrapper

import (
	"context"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

// dispatchNativeCommand is the single command path for relay and Edge sessions,
// including Claude permission-mode ACK gates and child restart/retranslation.
func (a *App) dispatchNativeCommand(ctx context.Context, command agentproto.Command, hasChild bool, writeCh func() chan []byte, restartCh chan<- restartRequest, client relayEventSender, commandResponses *commandResponseTracker, turnTracker *runtimeTurnTracker) error {
	command = a.applyNativeCodexTarget(command)
	if command.Kind == agentproto.CommandProcessChildRestart {
		a.debugf("relay child restart command received: command=%s", command.CommandID)
		if !hasChild {
			return agentproto.ErrorInfo{
				Code:      "child_restart_not_supported",
				Layer:     "wrapper",
				Stage:     "restart_child_launch",
				Operation: string(agentproto.CommandProcessChildRestart),
				Message:   "当前 backend 没有可重启的 provider child。",
				CommandID: command.CommandID,
			}
		}
		request := restartRequest{
			CommandID:   command.CommandID,
			CodexResume: agentproto.CloneCodexResumePolicy(command.CodexResume),
			EmitEvent:   true,
			ResultCh:    make(chan error, 1),
		}
		select {
		case restartCh <- request:
		case <-ctx.Done():
			return ctx.Err()
		}
		return waitNativeRestartResult(ctx, request.ResultCh)
	}
	a.debugf(
		"relay command received: command=%s kind=%s thread=%s turn=%s cwd=%s surface=%s inputs=%d",
		command.CommandID,
		command.Kind,
		command.Target.ThreadID,
		command.Target.TurnID,
		command.Target.CWD,
		xutil.FirstNonEmpty(command.Origin.Surface, command.Origin.ChatID),
		len(command.Prompt.Inputs),
	)
	result, err := a.runtime.TranslateCommand(command)
	if err != nil {
		a.debugf("relay command translation failed: command=%s err=%v", command.CommandID, err)
		if problem, ok := err.(agentproto.ErrorInfo); ok {
			return problem.Normalize()
		}
		return agentproto.ErrorInfo{
			Code:             "translate_command_failed",
			Layer:            "wrapper",
			Stage:            "translate_command",
			Operation:        string(command.Kind),
			Message:          "wrapper 无法把 relay 命令转换成当前 backend 的 provider 请求。",
			Details:          err.Error(),
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		}
	}
	if result.Restart != nil {
		if !hasChild {
			return agentproto.ErrorInfo{
				Code:             "child_restart_not_supported",
				Layer:            "wrapper",
				Stage:            "prepare_child_restart",
				Operation:        string(command.Kind),
				Message:          "当前 Claude runtime 无法在不重启 child 的情况下切换到目标会话。",
				SurfaceSessionID: command.Origin.Surface,
				CommandID:        command.CommandID,
				ThreadID:         command.Target.ThreadID,
				TurnID:           command.Target.TurnID,
			}
		}
		request := restartRequest{
			CommandID:    command.CommandID,
			DispatchPlan: &result.Restart.DispatchPlan,
			EmitEvent:    false,
			ResultCh:     make(chan error, 1),
		}
		select {
		case restartCh <- request:
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := waitNativeRestartResult(ctx, request.ResultCh); err != nil {
			return err
		}
		result, err = a.runtime.TranslateCommand(command)
		if err != nil {
			if problem, ok := err.(agentproto.ErrorInfo); ok {
				return problem.Normalize()
			}
			return agentproto.ErrorInfo{
				Code:             "translate_command_failed",
				Layer:            "wrapper",
				Stage:            "translate_command",
				Operation:        string(command.Kind),
				Message:          "wrapper 无法把 relay 命令转换成当前 backend 的 provider 请求。",
				Details:          err.Error(),
				SurfaceSessionID: command.Origin.Surface,
				CommandID:        command.CommandID,
				ThreadID:         command.Target.ThreadID,
				TurnID:           command.Target.TurnID,
			}
		}
		if result.Restart != nil {
			return agentproto.ErrorInfo{
				Code:             "command_restart_not_converged",
				Layer:            "wrapper",
				Stage:            "translate_command",
				Operation:        string(command.Kind),
				Message:          "Claude 会话切换后仍未收敛到目标会话，当前无法继续发送请求。",
				SurfaceSessionID: command.Origin.Surface,
				CommandID:        command.CommandID,
				ThreadID:         command.Target.ThreadID,
				TurnID:           command.Target.TurnID,
			}
		}
	}
	a.debugf(
		"relay command translated: command=%s events=%s phases=%d frames=%s",
		command.CommandID,
		summarizeEventKinds(result.Events),
		len(result.Phases),
		summarizeFrames(flattenRuntimeCommandPhaseFrames(result.Phases)),
	)
	turnTracker.ObserveEvents(result.Events)
	if len(result.Events) != 0 {
		if sendErr := client.SendEvents(result.Events); sendErr != nil {
			return agentproto.ErrorInfoFromError(sendErr, agentproto.ErrorInfo{
				Code:             "relay_send_local_command_events_failed",
				Layer:            "wrapper",
				Stage:            "translate_command",
				Operation:        string(command.Kind),
				Message:          "wrapper 无法把 Claude 本地 catalog/history 事件发送到 relay。",
				Retryable:        true,
				SurfaceSessionID: command.Origin.Surface,
				CommandID:        command.CommandID,
				ThreadID:         command.Target.ThreadID,
				TurnID:           command.Target.TurnID,
			})
		}
	}
	if err := executeCommandPhases(ctx, writeCh(), commandResponses, command.CommandID, result.Phases, a.debugf); err != nil {
		return err
	}
	turnTracker.ObserveCommand(command)
	return nil
}

func waitNativeRestartResult(ctx context.Context, result <-chan error) error {
	select {
	case err := <-result:
		if err == nil {
			return ctx.Err()
		}
		return err
	case <-ctx.Done():
		// The session publishes the precise restart failure before canceling its
		// lifetime. Preserve that result when both channels become ready together.
		select {
		case err := <-result:
			if err == nil {
				return ctx.Err()
			}
			return err
		default:
			return ctx.Err()
		}
	}
}
