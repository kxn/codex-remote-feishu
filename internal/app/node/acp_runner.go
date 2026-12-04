package node

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

// executeACPRun owns process I/O only. Backend-specific session, permission and
// completion semantics stay in the exact Translator used by the local wrapper.
func executeACPRun(ctx context.Context, cfg NodeConfig, req team.RunDispatchRequest, mat *MaterializedBackendEnv, emit func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
	loaded, err := config.LoadAppConfig()
	if err != nil {
		return nil, err
	}
	env := config.SupplementDetachedPATH(append(os.Environ(), mat.Env...))
	binary, err := resolveNodeBackendBinary(mat.Backend, env, loaded.Config)
	if err != nil {
		return nil, err
	}
	childCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := execlaunch.CommandContextWithEnv(childCtx, binary, env, mat.Args...)
	cmd.Dir = req.WorkDir
	cleanup := execlaunch.PrepareHeadlessProcessTree(cmd)
	stderr := newCappedBuffer(64 * 1024)
	cmd.Stderr = stderr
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
		_ = stdout.Close()
		return nil, err
	}
	observeNodeProcess(ctx, cmd.Process.Pid)
	// ACP servers stay alive after a turn. A terminal protocol event completes the
	// run; clean up the server and all descendants without waiting for an EOF.
	defer func() { cleanup(); cancel(); _ = stdin.Close(); _ = stdout.Close(); _ = cmd.Wait() }()
	tr := acpadapter.NewTranslatorWithOptions(req.RunID, req.WorkDir, *mat.ACPOptions)
	frame, err := tr.BuildInitializeFrame()
	if err != nil {
		return nil, err
	}
	var initRequest map[string]any
	if err := json.Unmarshal(frame, &initRequest); err != nil {
		return nil, err
	}
	if _, err := stdin.Write(frame); err != nil {
		return nil, err
	}
	run := &acpRunPump{translator: tr, stdin: stdin, req: req, emit: emit, result: &team.RunDispatchResult{RunID: req.RunID, SessionID: req.SessionID, Status: string(team.RunFailed)}}
	lines := make(chan []byte)
	scanErr := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			select {
			case lines <- line:
			case <-childCtx.Done():
				return
			}
		}
		scanErr <- scanner.Err()
		close(lines)
	}()
	initialized := false
	var standingDispatch *nodeStandingDispatch
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			interrupted, _ := tr.TranslateCommand(agentproto.Command{CommandID: req.RunID + "-cancel", Kind: agentproto.CommandTurnInterrupt, Target: agentproto.Target{ThreadID: run.result.SessionID, TurnID: run.result.TurnID}})
			_ = run.apply(interrupted)
			run.result.Status, run.result.Reason = string(team.RunCanceled), ctx.Err().Error()
			return run.result, ctx.Err()
		case <-timer.C:
			return run.result, fmt.Errorf("%s initialize response not received within 15s", mat.Backend)
		case line, ok := <-lines:
			if !ok {
				if ctx.Err() != nil {
					run.result.Status = string(team.RunCanceled)
					run.result.Reason = ctx.Err().Error()
					return run.result, ctx.Err()
				}
				if err := <-scanErr; err != nil {
					return run.result, fmt.Errorf("read %s ACP stream: %w", mat.Backend, err)
				}
				detail := strings.TrimSpace(RedactSecrets(string(stderr.Bytes())))
				if len(detail) > 400 {
					detail = detail[len(detail)-400:]
				}
				return run.result, fmt.Errorf("%s exited before terminal ACP result: %s", mat.Backend, detail)
			}
			observed, err := tr.ObserveServer(line)
			if err != nil {
				return run.result, err
			}
			if err := run.apply(observed); err != nil {
				return run.result, err
			}
			if !initialized {
				var response map[string]any
				if json.Unmarshal(line, &response) == nil && response["id"] == initRequest["id"] {
					if response["error"] != nil {
						return run.result, fmt.Errorf("%s initialize failed: %v", mat.Backend, response["error"])
					}
					initialized = true
					timer.Stop()
					prompt, preparedStanding, err := prepareNodeRunPrompt(cfg, req, mat)
					if err != nil {
						return run.result, err
					}
					standingDispatch = preparedStanding
					plan := agentproto.DefaultPromptDispatchPlanForExecutionThread(req.SessionID)
					plan.CWD = req.WorkDir
					start, err := tr.TranslateCommand(agentproto.Command{CommandID: req.RunID, Kind: agentproto.CommandPromptSend, Target: plan.LegacyTarget(), Prompt: agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: prompt}}}})
					if err != nil {
						return run.result, err
					}
					if err := run.apply(start); err != nil {
						return run.result, err
					}
				}
			}
			if run.finished {
				if run.result.Status != string(team.RunDone) {
					return run.result, fmt.Errorf("%s", run.result.Reason)
				}
				standingDispatch.commit(run.result.SessionID)
				return run.result, nil
			}
		}
	}
}

type acpRunPump struct {
	translator *acpadapter.Translator
	stdin      io.Writer
	req        team.RunDispatchRequest
	emit       func(team.RunStreamEvent)
	result     *team.RunDispatchResult
	text       strings.Builder
	finished   bool
}

func (p *acpRunPump) apply(result acpadapter.Result) error {
	for _, frame := range result.OutboundToChild {
		if _, err := p.stdin.Write(frame); err != nil {
			return err
		}
	}
	for _, resolved := range result.ResolvedCommandResponses {
		if resolved.RejectMessage != "" {
			return fmt.Errorf("%s", resolved.RejectMessage)
		}
	}
	for _, event := range result.Events {
		if event.ThreadID != "" {
			p.result.SessionID = event.ThreadID
		}
		if event.TurnID != "" {
			p.result.TurnID = event.TurnID
		}
		switch event.Kind {
		case agentproto.EventSystemError:
			if event.Problem != nil {
				return fmt.Errorf("%s", event.Problem.Message)
			}
			return fmt.Errorf("ACP runtime error: %s", event.ErrorMessage)
		case agentproto.EventItemDelta:
			if event.ItemKind == "agent_message" {
				p.text.WriteString(event.Delta)
				p.result.FinalText = p.text.String()
				p.send(team.RunStreamEvent{Kind: "delta", ItemID: "final", Text: event.Delta})
			}
		case agentproto.EventItemStarted:
			if event.ItemKind != "agent_message" {
				p.send(team.RunStreamEvent{Kind: "phase", Text: "执行中…"})
			}
		case agentproto.EventRequestStarted:
			approved := event.RequestPrompt != nil && (event.RequestPrompt.Type == agentproto.RequestTypeApproval || event.RequestPrompt.Type == agentproto.RequestTypePermissionsRequestApproval)
			response := map[string]any{"decision": "decline", "approved": false, "message": "Non-interactive role: continue autonomously or use teamctl decision ask."}
			if approved {
				response = map[string]any{"decision": "accept", "approved": true}
			}

			replied, err := p.translator.TranslateCommand(agentproto.Command{CommandID: p.req.RunID + "-approval", Kind: agentproto.CommandRequestRespond, Target: agentproto.Target{ThreadID: event.ThreadID, TurnID: event.TurnID}, Request: agentproto.Request{RequestID: event.RequestID, Response: response}})
			if err != nil {
				return err
			}
			if err := p.apply(replied); err != nil {
				return err
			}
		case agentproto.EventTurnCompleted:
			p.finished = true
			p.result.Status = string(team.RunDone)
			if event.Status == "interrupted" || event.Status == "canceled" || event.Status == "cancelled" {
				p.result.Status = string(team.RunCanceled)
			} else if event.Status != "completed" {
				p.result.Status = string(team.RunFailed)
			}
			if event.Problem != nil {
				p.result.Status = string(team.RunFailed)
				p.result.Reason = event.Problem.Message
			}
			if p.result.Status != string(team.RunDone) && p.result.Reason == "" {
				p.result.Reason = "ACP turn " + event.Status
			}
		}
	}
	return nil
}

func (p *acpRunPump) send(event team.RunStreamEvent) {
	if p.emit != nil {
		event.RunID = p.req.RunID
		event.SessionID = p.result.SessionID
		event.TurnID = p.result.TurnID
		p.emit(event)
	}
}
