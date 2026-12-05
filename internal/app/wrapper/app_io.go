package wrapper

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
)

func stdinLoop(ctx context.Context, stdin io.Reader, writeCh chan<- []byte, runtime backendRuntime, client relayEventSender, errCh chan<- error, debugf func(string, ...any), rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo), overrides ...func([]byte) error) {
	dispatch := func(line []byte) error {
		return forwardParentFrame(ctx, line, writeCh, runtime, client, debugf, rawLogger, reportProblem)
	}
	if len(overrides) > 0 {
		dispatch = overrides[0]
	}
	reader := bufio.NewReader(stdin)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if err := dispatch(line); err != nil {
				select {
				case errCh <- err:
				case <-ctx.Done():
				}
				return
			}
		}
		if err == nil {
			continue
		}
		if err == io.EOF {
			return
		}
		select {
		case errCh <- err:
		case <-ctx.Done():
		}
		return
	}
}

func forwardParentFrame(ctx context.Context, line []byte, writeCh chan<- []byte, runtime backendRuntime, client relayEventSender, debugf func(string, ...any), rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) error {
	forwardOriginal := true
	logRawFrame(rawLogger, "parent.stdin", "in", line, "", "")
	if debugf != nil {
		debugf("stdin from parent: %s", summarizeFrame(line))
	}
	if result, parseErr := runtime.ObserveClient(line); parseErr == nil {
		if debugf != nil && (len(result.Events) > 0 || len(result.OutboundToChild) > 0 || result.Suppress) {
			debugf("stdin observe result: events=%s followups=%d suppress=%t", summarizeEventKinds(result.Events), len(result.OutboundToChild), result.Suppress)
		}
		if sendErr := client.SendEvents(result.Events); sendErr != nil {
			log.Printf("relay send client events failed: %v", sendErr)
			if reportProblem != nil {
				reportProblem(agentproto.ErrorInfoFromError(sendErr, agentproto.ErrorInfo{
					Code:      "relay_send_client_events_failed",
					Layer:     "wrapper",
					Stage:     "forward_client_events",
					Operation: "parent.stdin",
					Message:   "wrapper 无法把本地客户端事件发送到 relay。",
					Retryable: true,
				}))
			}
		}
		forwardOriginal = !result.Suppress
	} else {
		if debugf != nil {
			debugf("stdin observe parse failed: err=%v preview=%q", parseErr, previewRawLine(line))
		}
		if reportProblem != nil {
			reportProblem(agentproto.ErrorInfo{
				Code:      "stdin_parse_failed",
				Layer:     "wrapper",
				Stage:     "observe_parent_stdin",
				Operation: "parent.stdin",
				Message:   "wrapper 无法解析上游传来的 JSON-RPC 帧。",
				Details:   fmt.Sprintf("%v; frame=%q", parseErr, previewRawLine(line)),
			})
		}
	}
	if forwardOriginal {
		select {
		case writeCh <- line:
			if debugf != nil {
				debugf("stdin forwarded to child: %s", summarizeFrame(line))
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	} else if debugf != nil {
		debugf("stdin suppressed before codex: %s", summarizeFrame(line))
	}
	return nil
}

func stdoutLoop(ctx context.Context, childStdout io.Reader, parentStdout io.Writer, writeCh chan<- []byte, runtime backendRuntime, client relayEventSender, commandResponses *commandResponseTracker, turnTracker *runtimeTurnTracker, activeGeneration *childGeneration, generation int64, errCh chan<- error, debugf func(string, ...any), rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo), done chan<- struct{}) {
	defer close(done)
	reader := bufio.NewReader(childStdout)
	coalescer := newRelayEventCoalescer(nil, 0, 0)
	sendRelayEvents := func(events []agentproto.Event) {
		if len(events) == 0 {
			return
		}
		if sendErr := client.SendEvents(events); sendErr != nil {
			log.Printf("relay send server events failed: %v", sendErr)
			if reportProblem != nil {
				reportProblem(agentproto.ErrorInfoFromError(sendErr, agentproto.ErrorInfo{
					Code:      "relay_send_server_events_failed",
					Layer:     "wrapper",
					Stage:     "forward_server_events",
					Operation: runtimeStdoutOperation(runtime),
					Message:   fmt.Sprintf("wrapper 无法把 %s 事件发送到 relay。", runtimeDisplayName(runtime)),
					Retryable: true,
				}))
			}
		}
	}
	defer func() { activeGeneration.observe(generation, func() { sendRelayEvents(coalescer.Flush()) }) }()
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			logRawFrame(rawLogger, "codex.stdout", "in", line, "", "")
			if debugf != nil {
				debugf("stdout from child: %s", summarizeFrame(line))
			}
			var result runtimeObserveResult
			var parseErr error
			var suppressCommandResponse bool
			observed := activeGeneration.observe(generation, func() {
				_, suppressCommandResponse = commandResponses.ResolveFrame(line)
				result, parseErr = runtime.ObserveServer(line)
				if parseErr == nil {
					for _, resolved := range result.ResolvedCommandResponses {
						if _, suppress := commandResponses.ResolveRequestID(resolved.RequestID, resolved.RejectMessage); suppress {
							suppressCommandResponse = true
						}
					}
					if debugf != nil {
						debugf(
							"stdout observe result: events=%s followups=%d frames=%s suppress=%t",
							summarizeEventKinds(result.Events),
							len(result.OutboundToChild),
							summarizeFrames(result.OutboundToChild),
							result.Suppress,
						)
					}
					turnTracker.ObserveEvents(result.Events)
					sendRelayEvents(coalescer.Push(result.Events))
				} else {
					if debugf != nil {
						debugf("stdout observe parse failed: err=%v preview=%q", parseErr, previewRawLine(line))
					}
					if reportProblem != nil {
						reportProblem(agentproto.ErrorInfo{
							Code:      "stdout_parse_failed",
							Layer:     "wrapper",
							Stage:     runtimeStdoutObserveStage(runtime),
							Operation: runtimeStdoutOperation(runtime),
							Message:   fmt.Sprintf("wrapper 无法解析 %s 子进程输出的 JSON-RPC 帧。", runtimeDisplayName(runtime)),
							Details:   fmt.Sprintf("%v; frame=%q", parseErr, previewRawLine(line)),
						})
					}
				}

			})
			if !observed {
				continue
			}
			if parseErr == nil {
				for _, followup := range result.OutboundToChild {
					select {
					case writeCh <- followup:
						if debugf != nil {
							debugf("stdout queued followup to child: %s", summarizeFrame(followup))
						}
					case <-ctx.Done():
						return
					}
				}
				if !result.Suppress && !suppressCommandResponse {
					if _, writeErr := parentStdout.Write(line); writeErr != nil {
						if reportProblem != nil {
							reportProblem(agentproto.ErrorInfoFromError(writeErr, agentproto.ErrorInfo{
								Code:      "write_parent_stdout_failed",
								Layer:     "wrapper",
								Stage:     "write_parent_stdout",
								Operation: "parent.stdout",
								Message:   runtimeWriteParentStdoutMessage(runtime, false),
							}))
						}
						select {
						case errCh <- writeErr:
						case <-ctx.Done():
						}
						return
					}
				}
				for _, parentFrame := range result.OutboundToParent {
					if len(parentFrame) == 0 {
						continue
					}
					if _, writeErr := parentStdout.Write(parentFrame); writeErr != nil {
						if reportProblem != nil {
							reportProblem(agentproto.ErrorInfoFromError(writeErr, agentproto.ErrorInfo{
								Code:      "write_parent_stdout_failed",
								Layer:     "wrapper",
								Stage:     "write_parent_stdout",
								Operation: "parent.stdout",
								Message:   runtimeWriteParentStdoutMessage(runtime, true),
							}))
						}
						select {
						case errCh <- writeErr:
						case <-ctx.Done():
						}
						return
					}
				}
			} else {
				if suppressCommandResponse {
					continue
				}
				if _, writeErr := parentStdout.Write(line); writeErr != nil {
					if reportProblem != nil {
						reportProblem(agentproto.ErrorInfoFromError(writeErr, agentproto.ErrorInfo{
							Code:      "write_parent_stdout_failed",
							Layer:     "wrapper",
							Stage:     "write_parent_stdout",
							Operation: "parent.stdout",
							Message:   runtimeWriteParentStdoutMessage(runtime, false),
						}))
					}
					select {
					case errCh <- writeErr:
					case <-ctx.Done():
					}
					return
				}
			}
		}
		if err == nil {
			continue
		}
		if err == io.EOF {
			return
		}
		if ctx.Err() != nil || strings.Contains(err.Error(), "file already closed") {
			return
		}
		select {
		case errCh <- err:
		case <-ctx.Done():
		}
		return
	}
}

func runtimeStdoutObserveStage(runtime backendRuntime) string {
	return "observe_" + string(runtimeBackend(runtime)) + "_stdout"
}

func runtimeStdoutOperation(runtime backendRuntime) string {
	return string(runtimeBackend(runtime)) + ".stdout"
}

func runtimeStdinOperation(runtime backendRuntime) string {
	return string(runtimeBackend(runtime)) + ".stdin"
}

func runtimeDisplayName(runtime backendRuntime) string {
	return agentproto.BackendDisplayName(runtimeBackend(runtime))
}

func runtimeWriteParentStdoutMessage(runtime backendRuntime, merged bool) string {
	if merged {
		return fmt.Sprintf("wrapper 无法把合并后的 %s 输出回传给上游客户端。", runtimeDisplayName(runtime))
	}
	return fmt.Sprintf("wrapper 无法把 %s 输出回传给上游客户端。", runtimeDisplayName(runtime))
}

func runtimeWriteStdinCode(runtime backendRuntime) string {
	return "write_" + string(runtimeBackend(runtime)) + "_stdin_failed"
}

func runtimeWriteStdinStage(runtime backendRuntime) string {
	return "write_" + string(runtimeBackend(runtime)) + "_stdin"
}

func runtimeBackend(runtime backendRuntime) agentproto.Backend {
	if runtime == nil {
		return agentproto.BackendCodex
	}
	return agentproto.NormalizeBackend(runtime.Backend())
}

func writeLoop(ctx context.Context, childStdin io.WriteCloser, writeCh <-chan []byte, runtime backendRuntime, errCh chan<- error, debugf func(string, ...any), rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo), done chan<- struct{}) {
	defer childStdin.Close()
	defer close(done)
	for {
		select {
		case <-ctx.Done():
			return
		case line := <-writeCh:
			if len(line) == 0 {
				continue
			}
			if err := writeChildFrameForRuntime(childStdin, line, runtime, debugf, rawLogger, reportProblem, ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				select {
				case errCh <- err:
				case <-ctx.Done():
				}
				return
			}
		}
	}
}

func writeChildFrameForRuntime(childStdin io.Writer, line []byte, runtime backendRuntime, debugf func(string, ...any), rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo), contexts ...context.Context) error {
	if len(line) == 0 {
		return nil
	}
	if debugf != nil {
		debugf("write to child: %s", summarizeFrame(line))
	}
	logRawFrame(rawLogger, "codex.stdin", "out", line, "", "")
	if _, err := childStdin.Write(line); err != nil {
		if len(contexts) > 0 && contexts[0].Err() != nil {
			return contexts[0].Err()
		}
		if reportProblem != nil {
			reportProblem(agentproto.ErrorInfoFromError(err, agentproto.ErrorInfo{
				Code:      runtimeWriteStdinCode(runtime),
				Layer:     "wrapper",
				Stage:     runtimeWriteStdinStage(runtime),
				Operation: runtimeStdinOperation(runtime),
				Message:   fmt.Sprintf("wrapper 无法继续向 %s 子进程写入数据。", runtimeDisplayName(runtime)),
			}))
		}
		return err
	}
	return nil
}

func logRawFrame(rawLogger *debuglog.RawLogger, channel, direction string, payload []byte, envelopeType, commandID string) {
	if rawLogger == nil {
		return
	}
	rawLogger.Log(debuglog.RawEntry{
		Channel:      channel,
		Direction:    direction,
		EnvelopeType: envelopeType,
		CommandID:    commandID,
		Frame:        payload,
	})
}

func streamCopy(ctx context.Context, src io.Reader, dst io.Writer, errCh chan<- error, done chan<- struct{}) {
	defer close(done)
	if _, err := io.Copy(dst, src); err != nil && ctx.Err() == nil && !strings.Contains(err.Error(), "file already closed") {
		select {
		case errCh <- err:
		case <-ctx.Done():
		}
	}
}
