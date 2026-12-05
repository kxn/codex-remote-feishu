package node

import (
	"context"
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type nodeNativeSink struct {
	ctx    context.Context
	events chan []agentproto.Event
}

func (s nodeNativeSink) SendEvents(events []agentproto.Event) error {
	select {
	case s.events <- events:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

func defaultCLIRunExecutor(ctx context.Context, cfg NodeConfig, req team.RunDispatchRequest, mat *MaterializedBackendEnv, emit func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
	nativeCfg, err := nodeNativeConfig(req, mat)
	if err != nil {
		return nil, err
	}
	prompt, standing, err := prepareNodeRunPrompt(cfg, req, mat)
	if err != nil {
		return nil, err
	}
	eventCtx, eventCancel := context.WithCancel(ctx)
	defer eventCancel()
	sink := nodeNativeSink{ctx: eventCtx, events: make(chan []agentproto.Event, 64)}
	native, err := wrapper.StartNativeSession(ctx, nativeCfg, wrapper.NativeSessionOptions{Events: sink, Stderr: nodeRunLogWriter{cfg: cfg, runID: req.RunID}, OnProcess: func(pid int) { observeNodeProcess(ctx, pid) }})
	if err != nil {
		return nil, err
	}
	defer func() { eventCancel(); _ = native.Close(context.Background()) }()
	plan := agentproto.DefaultPromptDispatchPlanForExecutionThread(req.SessionID)
	plan.CWD = req.WorkDir
	command := agentproto.Command{CommandID: req.RunID, Kind: agentproto.CommandPromptSend, Origin: agentproto.Origin{Surface: "node-run:" + req.RunID, UserID: req.RoleID}, Target: plan.LegacyTarget(), Overrides: agentproto.PromptOverrides{AccessMode: agentproto.AccessModeFullAccess}, Prompt: agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: prompt}}}}
	errors := make(chan error, 8)
	dispatch := func(command agentproto.Command) {
		go func() {
			if err := native.Send(ctx, command); err != nil {
				select {
				case errors <- err:
				case <-eventCtx.Done():
				}
			}
		}()
	}
	dispatch(command)
	projection := newNativeRunProjection(req, emit)
	for {
		select {
		case <-ctx.Done():
			projection.result.Status = string(team.RunCanceled)
			projection.result.Reason = ctx.Err().Error()
			return projection.result, ctx.Err()
		case err := <-errors:
			if err != nil {
				for {
					select {
					case events := <-sink.events:
						for _, event := range events {
							projection.observe(event)
						}
					default:
						goto errDrained
					}
				}
			errDrained:
				if projection.finished {
					if projection.result.Status == string(team.RunDone) {
						standing.commit(projection.result.SessionID)
						return projection.result, nil
					}
					return projection.result, fmt.Errorf("%s", projection.result.Reason)
				}
				return projection.fail(err)
			}
		case events := <-sink.events:
			for _, event := range events {
				if request := projection.observe(event); request != nil {
					dispatch(*request)
				}
				if projection.finished {
					if projection.result.Status != string(team.RunDone) {
						return projection.result, fmt.Errorf("%s", projection.result.Reason)
					}
					standing.commit(projection.result.SessionID)
					return projection.result, nil
				}
			}
		case <-native.Done():
			// Drain native events delivered before child exit/reconciliation. Channel
			// ordering preserves protocol ownership and never uses thread timing.
			for !projection.finished {
				select {
				case events := <-sink.events:
					for _, event := range events {
						projection.observe(event)
						if projection.finished {
							break
						}
					}
				default:
					goto drained
				}
			}
		drained:
			if projection.finished {
				if projection.result.Status == string(team.RunDone) {
					standing.commit(projection.result.SessionID)
					return projection.result, nil
				}
				return projection.result, fmt.Errorf("%s", projection.result.Reason)
			}
			if ctx.Err() != nil {
				projection.result.Status = string(team.RunCanceled)
				projection.result.Reason = ctx.Err().Error()
				return projection.result, ctx.Err()
			}
			return projection.fail(fmt.Errorf("runtime_exit_before_turn_completed: native runtime exited before terminal result: %v", native.Err()))
		}
	}
}

type nodeRunLogWriter struct {
	cfg   NodeConfig
	runID string
}

func (w nodeRunLogWriter) Write(raw []byte) (int, error) {
	if text := strings.TrimSpace(string(raw)); text != "" {
		appendNodeRunLog(w.cfg.StateDir, w.runID, "[stderr] "+text)
	}
	return len(raw), nil
}
