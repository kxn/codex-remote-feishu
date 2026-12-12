package wrapper

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/jsonrpcutil"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const relayBootstrapInitializeID = "relay-bootstrap-initialize"

func headlessNotificationOptOutMethods() []string {
	return []string{
		"item/agentMessage/delta",
		"item/plan/delta",
		"item/reasoning/textDelta",
		"item/commandExecution/outputDelta",
		"item/fileChange/outputDelta",
	}
}

func (a *App) bootstrapHeadlessCodex(childStdin io.Writer, childStdout io.Reader, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) (io.Reader, error) {
	initializeFrame, err := a.syntheticInitializeFrame()
	if err != nil || len(initializeFrame) == 0 {
		return childStdout, err
	}

	a.debugf("headless bootstrap: sending initialize: %s", summarizeFrame(initializeFrame))
	if err := writeChildFrameForRuntime(childStdin, initializeFrame, a.runtime, a.debugf, rawLogger, reportProblem); err != nil {
		return nil, err
	}

	reader := bufio.NewReader(childStdout)
	var replay bytes.Buffer
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			logRawFrame(rawLogger, "codex.stdout", "in", line, "", "")
			a.debugf("headless bootstrap: stdout from codex: %s", summarizeFrame(line))
			matched, err := matchBootstrapInitializeResponse(line)
			if err != nil {
				return nil, err
			}
			if matched {
				initializedFrame, err := a.syntheticInitializedFrame()
				if err != nil {
					return nil, err
				}
				a.debugf("headless bootstrap: initialize acknowledged, sending initialized")
				if err := writeChildFrameForRuntime(childStdin, initializedFrame, a.runtime, a.debugf, rawLogger, reportProblem); err != nil {
					return nil, err
				}
				if a.config.CodexTargetPolicyFromConfig && a.config.Backend != agentproto.BackendCodexLive {
					if err := a.captureNativeCodexTarget(reader, childStdin, &replay); err != nil {
						return nil, err
					}
				}
				return io.MultiReader(bytes.NewReader(replay.Bytes()), reader), nil
			}
			replay.Write(line)
		}

		if readErr == nil {
			continue
		}
		if readErr == io.EOF {
			return nil, fmt.Errorf("headless bootstrap: initialize response %q not received before codex stdout closed", relayBootstrapInitializeID)
		}
		return nil, readErr
	}
}

func (a *App) needsSyntheticBootstrap() bool {
	// Daemon-launched hidden clients must complete initialize/initialized
	// themselves before the first thread/start reaches Codex app-server.
	switch {
	case a.config.Backend == agentproto.BackendCodexLive:
		return true
	case state.IsInstanceSource(a.config.Source, state.InstanceSourceHeadless):
		return true
	case strings.EqualFold(strings.TrimSpace(a.config.Source), "cron"):
		return true
	default:
		return false
	}
}

func (a *App) syntheticInitializeFrame() ([]byte, error) {
	if !a.needsSyntheticBootstrap() {
		return nil, nil
	}
	clientName := "Codex Remote Headless"
	if a.config.Backend == agentproto.BackendCodexLive {
		clientName = "Codex Remote Live"
	}
	payload := map[string]any{
		"id":     relayBootstrapInitializeID,
		"method": "initialize",
		"params": map[string]any{
			"clientInfo": map[string]any{
				"name":    clientName,
				"title":   clientName,
				"version": xutil.FirstNonEmpty(a.config.Version, "dev"),
			},
			"capabilities": map[string]any{
				"experimentalApi":           true,
				"optOutNotificationMethods": headlessNotificationOptOutMethods(),
			},
		},
	}
	bytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return append(bytes, '\n'), nil
}

func (a *App) syntheticInitializedFrame() ([]byte, error) {
	if !a.needsSyntheticBootstrap() {
		return nil, nil
	}
	bytes, err := json.Marshal(map[string]any{
		"method": "initialized",
		"params": map[string]any{},
	})
	if err != nil {
		return nil, err
	}
	return append(bytes, '\n'), nil
}

func matchBootstrapInitializeResponse(line []byte) (bool, error) {
	var message map[string]any
	if err := json.Unmarshal(line, &message); err != nil {
		return false, nil
	}
	if lookupStringFromMap(message, "id") != relayBootstrapInitializeID {
		return false, nil
	}
	if errMsg := strings.TrimSpace(jsonrpcutil.ExtractErrorMessage(message)); errMsg != "" {
		return true, fmt.Errorf("headless bootstrap initialize failed: %s", errMsg)
	}
	if _, ok := message["result"]; !ok {
		return true, fmt.Errorf("headless bootstrap initialize response missing result")
	}
	return true, nil
}
