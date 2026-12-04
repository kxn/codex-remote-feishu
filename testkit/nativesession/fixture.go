// Package nativesession provides real-stdio provider fixtures shared by the
// wrapper and Edge Node entry tests. It never replaces their production runtime.
package nativesession

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

type Fixture struct {
	Backend           string
	ObservedProvider  string
	Scenario          string
	SessionID         string
	Text              string
	Marker            string
	RequireStanding   bool
	RequirePermission bool
	ListBarrierPath   string
	Validate          func(map[string]any) error
	TracePath         string
	Config            map[string]any
}

func (f Fixture) Run(stdin io.Reader, stdout io.Writer) error {
	if f.SessionID == "" {
		f.SessionID = "native-session"
	}
	if f.Text == "" {
		f.Text = "native result"
	}
	if f.Config == nil {
		f.Config = map[string]any{"model_provider": "native-provider", "model": "native-model", "model_reasoning_effort": "high", "model_context_window": float64(272000), "model_auto_compact_token_limit": float64(244800)}
	}
	send := func(value any) { _ = json.NewEncoder(stdout).Encode(value) }
	reply := func(id any, value any) { send(map[string]any{"jsonrpc": "2.0", "id": id, "result": value}) }
	control := func(id any) {
		send(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": map[string]any{"commands": []any{}}}})
	}
	permissionReady := !f.RequirePermission
	var promptID any
	turnID := "native-turn"
	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	complete := func() {
		switch f.Backend {
		case "codex":
			if f.Scenario == "failure" {
				send(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": f.SessionID, "turn": map[string]any{"id": turnID, "status": "failed", "error": map[string]any{"message": "quota exhausted"}}}})
				return
			}
			send(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": f.SessionID, "turnId": turnID, "item": map[string]any{"id": "answer", "type": "agentMessage", "text": f.Text}}})
			if f.Scenario != "no-terminal" {
				send(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": f.SessionID, "turn": map[string]any{"id": turnID, "status": "completed"}}})
			}
		case "claude":
			if f.Scenario != "failure" {
				send(map[string]any{"type": "assistant", "session_id": f.SessionID, "message": map[string]any{"id": "answer", "role": "assistant", "content": []any{map[string]any{"type": "text", "text": f.Text}}}})
			}
			if f.Scenario != "no-terminal" {
				send(map[string]any{"type": "result", "session_id": f.SessionID, "is_error": f.Scenario == "failure", "result": map[bool]string{true: "quota exhausted", false: f.Text}[f.Scenario == "failure"], "subtype": map[bool]string{true: "error_during_execution", false: "success"}[f.Scenario == "failure"]})
			}
		default:
			if f.Scenario == "failure" {
				send(map[string]any{"jsonrpc": "2.0", "id": promptID, "error": map[string]any{"code": -32000, "message": "quota exhausted"}})
				return
			}
			send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": f.SessionID, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": f.Text}}}})
			if f.Scenario != "no-terminal" {
				reply(promptID, map[string]any{"stopReason": "end_turn"})
			}
		}
	}
	for scanner.Scan() {
		raw := append([]byte(nil), scanner.Bytes()...)
		var frame map[string]any
		if err := json.Unmarshal(raw, &frame); err != nil {
			return err
		}
		if f.TracePath != "" {
			file, err := os.OpenFile(f.TracePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			_, _ = file.Write(append(raw, '\n'))
			_ = file.Close()
		}
		method, _ := frame["method"].(string)
		params, _ := frame["params"].(map[string]any)
		if f.Backend == "claude" {
			if frame["type"] == "control_request" {
				request, _ := frame["request"].(map[string]any)
				if request["subtype"] == "initialize" {
					if f.Scenario == "early-exit" {
						return nil
					}
					control(frame["request_id"])
					send(map[string]any{"type": "system", "subtype": "init", "session_id": f.SessionID, "model": "native-model", "cwd": mustCWD(), "permissionMode": "default"})
				} else if request["subtype"] == "set_permission_mode" {
					permissionReady = true
					control(frame["request_id"])
				} else {
					control(frame["request_id"])
				}
				continue
			}
			if frame["type"] != "user" {
				continue
			}
			if !permissionReady {
				return fmt.Errorf("Claude prompt arrived before permission ACK")
			}
			if f.Validate != nil {
				if err := f.Validate(frame); err != nil {
					return err
				}
			}
			if f.Marker != "" {
				_ = os.WriteFile(f.Marker, []byte("started"), 0600)
			}
			if f.Scenario == "cancel" {
				continue
			}
			complete()
			if f.Scenario == "no-terminal" {
				return nil
			}
			continue
		}
		switch method {
		case "initialize":
			if f.Scenario == "early-exit" {
				return nil
			}
			reply(frame["id"], map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"loadSession": true, "sessionCapabilities": map[string]any{"resume": map[string]any{}}}})
		case "initialized":
		case "fixture/block":
			if f.Marker != "" {
				_ = os.WriteFile(f.Marker, []byte("blocked"), 0600)
			}
			for {
				time.Sleep(time.Hour)
			}
		case "thread/list":
			if f.ListBarrierPath != "" {
				deadline := time.Now().Add(5 * time.Second)
				for {
					if _, err := os.Stat(f.ListBarrierPath); err == nil {
						break
					}
					if time.Now().After(deadline) {
						return fmt.Errorf("thread/list barrier timed out")
					}
					time.Sleep(time.Millisecond)
				}
			}
			reply(frame["id"], map[string]any{"data": []any{map[string]any{"id": f.SessionID, "cwd": mustCWD(), "name": "fixture thread", "preview": "fixture", "state": "idle"}}})
		case "config/read":
			if f.Scenario == "silent-config" {
				continue
			}
			reply(frame["id"], map[string]any{"config": f.Config})
		case "thread/start", "thread/resume":
			if session, _ := params["threadId"].(string); session != "" {
				f.SessionID = session
			}
			thread := map[string]any{"id": f.SessionID, "cwd": mustCWD(), "modelProvider": f.Config["model_provider"], "model": f.Config["model"], "config": map[string]any{"model_reasoning_effort": "high"}}
			if f.ObservedProvider != "" {
				thread["modelProvider"] = f.ObservedProvider
			}
			reply(frame["id"], map[string]any{"thread": thread})
			send(map[string]any{"method": "thread/started", "params": map[string]any{"thread": thread}})
		case "session/new", "session/resume", "session/load":
			if session, _ := params["sessionId"].(string); session != "" {
				f.SessionID = session
			}
			reply(frame["id"], map[string]any{"sessionId": f.SessionID})
		case "session/set_config_option", "session/set_mode":
			reply(frame["id"], map[string]any{})
		case "turn/start", "session/prompt":
			if f.Validate != nil {
				if err := f.Validate(frame); err != nil {
					return err
				}
			}
			if f.RequireStanding {
				encoded, _ := json.Marshal(params)
				if !strings.Contains(string(encoded), "edge standing guidance") {
					return fmt.Errorf("standing instructions missing")
				}
			}
			if f.Marker != "" {
				_ = os.WriteFile(f.Marker, []byte("started"), 0600)
			}
			promptID = frame["id"]
			if f.Backend == "codex" {
				reply(promptID, map[string]any{"turn": map[string]any{"id": turnID}})
				send(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": f.SessionID, "turn": map[string]any{"id": turnID}}})
			}
			if f.Scenario == "cancel" {
				continue
			}
			if f.Scenario == "failure" || f.Backend == "codex" {
				complete()
				if f.Scenario == "no-terminal" {
					return nil
				}
				continue
			}
			id, kind := "once", "allow_once"
			if f.Scenario == "arbitrary-approval-id" {
				id = "approve-this-change"
			}
			if f.Scenario == "session-approval-id" {
				id, kind = "approve-session", "allow_always"
			}
			send(map[string]any{"jsonrpc": "2.0", "id": "permission-1", "method": "session/request_permission", "params": map[string]any{"sessionId": f.SessionID, "toolCall": map[string]any{"toolCallId": "write", "kind": "edit"}, "options": []any{map[string]any{"optionId": "deny-this", "kind": "reject_once"}, map[string]any{"optionId": id, "kind": kind}}}})
		case "":
			if frame["id"] == "permission-1" {
				result, _ := frame["result"].(map[string]any)
				outcome, _ := result["outcome"].(map[string]any)
				want := "once"
				if f.Scenario == "arbitrary-approval-id" {
					want = "approve-this-change"
				}
				if f.Scenario == "session-approval-id" {
					want = "approve-session"
				}
				if outcome["optionId"] != want {
					return fmt.Errorf("wrong permission option: %v", outcome)
				}
				complete()
				if f.Scenario == "no-terminal" {
					return nil
				}
			}
		case "turn/interrupt", "session/cancel":
			return nil
		}
	}
	return scanner.Err()
}
func mustCWD() string { cwd, _ := os.Getwd(); return cwd }
