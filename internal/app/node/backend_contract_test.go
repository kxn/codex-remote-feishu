package node

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

// A real child process on stdin/stdout exercises the production executor and
// shared ACP translator. It deliberately stays alive after terminal responses.
func TestNodeACPHelperProcess(t *testing.T) {
	if os.Getenv("NODE_ACP_HELPER") != "1" {
		return
	}
	send := func(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }
	reply := func(id any, result any) { send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result}) }
	scenario := os.Getenv("NODE_ACP_SCENARIO")
	var promptID any
	session := "edge-session"
	if previous := os.Getenv("NODE_ACP_SESSION"); previous != "" {
		session = previous
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var request map[string]any
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			os.Exit(4)
		}
		method, _ := request["method"].(string)
		params, _ := request["params"].(map[string]any)
		switch method {
		case "initialize":
			if scenario == "early-exit" {
				os.Exit(0)
			}
			reply(request["id"], map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"loadSession": true, "sessionCapabilities": map[string]any{"resume": map[string]any{}}}})
		case "session/new", "session/resume", "session/load":
			if scenario == "resume" && (method == "session/new" || params["sessionId"] != session) {
				os.Exit(5)
			}
			reply(request["id"], map[string]any{"sessionId": session})
		case "session/prompt":
			promptID = request["id"]
			encoded, _ := json.Marshal(params["prompt"])
			if !strings.Contains(string(encoded), "edge standing guidance") {
				os.Exit(8)
			}
			if scenario == "resume" && !strings.Contains(string(encoded), "standing-instructions-update") {
				os.Exit(9)
			}
			if marker := os.Getenv("NODE_ACP_STARTED"); marker != "" {
				_ = os.WriteFile(marker, []byte("started"), 0600)
			}
			if scenario == "cancel" {
				continue
			}
			if scenario == "failure" {
				send(map[string]any{"jsonrpc": "2.0", "id": promptID, "error": map[string]any{"code": -32000, "message": "provider rejected request"}})
				continue
			}
			send(map[string]any{"jsonrpc": "2.0", "method": "session/request_permission", "id": "permission-1", "params": map[string]any{"sessionId": session, "toolCall": map[string]any{"toolCallId": "write-1", "title": "write file", "kind": "edit"}, "options": helperPermissionOptions(scenario)}})
		case "":
			if request["id"] == "permission-1" {
				result, _ := request["result"].(map[string]any)
				outcome, _ := result["outcome"].(map[string]any)
				expected := "once"
				if scenario == "arbitrary-approval-id" {
					expected = "approve-this-change"
				}
				if scenario == "session-approval-id" {
					expected = "approve-session"
				}
				if outcome["optionId"] != expected {
					os.Exit(6)
				}
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": session, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "edge result"}}}})
				reply(promptID, map[string]any{"stopReason": "end_turn"})
			}
		case "session/cancel":
			os.Exit(0)
		}
	}
	os.Exit(0)
}

func TestACPBackendExecutionContracts(t *testing.T) {
	exe := copyNodeBackendFixture(t)
	t.Setenv("NODE_ACP_HELPER", "1")
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv("DSH_HOME", t.TempDir())
	for _, backend := range []string{"opencode", "antigravity", "deepseek"} {
		for _, scenario := range []string{"success", "resume", "arbitrary-approval-id", "session-approval-id", "failure", "early-exit", "cancel"} {
			t.Run(backend+"/"+scenario, func(t *testing.T) {
				t.Setenv("NODE_ACP_SCENARIO", scenario)
				for _, key := range []string{config.OpenCodeBinaryEnv, config.AntigravityBinaryEnv, config.DeepSeekBinaryEnv} {
					t.Setenv(key, exe)
				}
				dir := t.TempDir()
				req := team.RunDispatchRequest{RunID: "contract-" + scenario, Backend: backend, RoleHome: dir, RuntimeDir: filepath.Join(dir, "run"), WorkDir: dir, ModelSource: team.ModelSourceNodeLocal, Prompt: "perform the assigned task"}
				req.StandingPromptPath = filepath.Join(dir, "standing-prompt.md")
				if err := os.WriteFile(req.StandingPromptPath, []byte("edge standing guidance"), 0600); err != nil {
					t.Fatal(err)
				}
				if scenario == "resume" {
					req.SessionID = "existing-session"
					t.Setenv("NODE_ACP_SESSION", req.SessionID)
				}
				mat, err := MaterializeRunBackendConfig(req)
				if err != nil {
					t.Fatal(err)
				}
				// Test binary transport prefix; all production-generated backend arguments
				// remain intact and the production binary resolver selects this executable.
				mat.Args = append([]string{"-test.run=^TestNodeACPHelperProcess$", "--"}, mat.Args...)
				started := filepath.Join(dir, "started")
				t.Setenv("NODE_ACP_STARTED", started)
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if scenario == "cancel" {
					go func() {
						for ctx.Err() == nil {
							if _, err := os.Stat(started); err == nil {
								cancel()
								return
							}
							time.Sleep(time.Millisecond)
						}
					}()
				}
				result, err := defaultCLIRunExecutor(ctx, NodeConfig{StateDir: dir}, req, mat, nil)
				switch scenario {
				case "success", "resume", "arbitrary-approval-id", "session-approval-id":
					if err != nil || result == nil || result.Status != string(team.RunDone) || result.FinalText != "edge result" {
						t.Fatalf("result=%+v err=%v", result, err)
					}
					wantSession := "edge-session"
					if scenario == "resume" {
						wantSession = req.SessionID
					}
					if result.SessionID != wantSession {
						t.Fatalf("session=%s want=%s", result.SessionID, wantSession)
					}
					req.SessionID = result.SessionID
					repeated, _, err := prepareNodeRunPrompt(NodeConfig{StateDir: dir}, req, mat)
					if err != nil || repeated != req.Prompt {
						t.Fatalf("successful dispatch did not commit standing ledger: %v", err)
					}

				case "cancel":
					if err == nil || result == nil || result.Status != string(team.RunCanceled) {
						t.Fatalf("cancel result=%+v err=%v", result, err)
					}
				default:
					if err == nil || result != nil && result.Status == string(team.RunDone) {
						t.Fatalf("failure result=%+v err=%v", result, err)
					}
				}
				if scenario == "failure" || scenario == "early-exit" || scenario == "cancel" {
					if _, err := os.Stat(filepath.Join(dir, "standing-prompts")); err == nil {
						t.Fatal("failed ACP turn advanced standing ledger")
					}
				}

			})
		}
	}
}

func TestStructuredFailureExitZero(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("POSIX stdout fixture")
	}
	for _, backend := range []string{"codex", "claude"} {
		t.Run(backend, func(t *testing.T) {
			frame := `{"type":"turn.failed","error":{"message":"quota exhausted"}}`
			if backend == "claude" {
				frame = `{"type":"result","is_error":true,"result":"quota exhausted"}`
			}
			mat := &MaterializedBackendEnv{Backend: backend, Binary: "sh", Args: []string{"-c", fmt.Sprintf("printf '%%s\\n' '%s'", frame)}}
			result, err := defaultCLIRunExecutor(context.Background(), NodeConfig{StateDir: t.TempDir()}, team.RunDispatchRequest{RunID: "failed", WorkDir: t.TempDir()}, mat, nil)
			if err == nil || result.Status != string(team.RunFailed) || !strings.Contains(result.Reason, "quota exhausted") {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
	}
}

func copyNodeBackendFixture(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(t.TempDir(), "backend-fixture")
	if os.PathSeparator == '\\' {
		copied += ".exe"
	}
	source, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	dest, err := os.OpenFile(copied, os.O_CREATE|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(dest, source)
	_ = source.Close()
	_ = dest.Close()
	if copyErr != nil {
		t.Fatal(copyErr)
	}
	exe = copied
	return exe
}

func helperPermissionOptions(scenario string) []any {
	id, kind := "once", "allow_once"
	if scenario == "arbitrary-approval-id" {
		id = "approve-this-change"
	}
	if scenario == "session-approval-id" {
		id = "approve-session"
		kind = "allow_always"
	}
	return []any{map[string]any{"optionId": "reject-this-request", "kind": "reject_once", "name": "Reject"}, map[string]any{"optionId": id, "kind": kind, "name": "Approve"}}
}
