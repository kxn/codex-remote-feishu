package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

func TestNodeCLIHelperProcess(t *testing.T) {
	if os.Getenv("NODE_CLI_HELPER") != "1" {
		return
	}
	args := strings.Join(os.Args, " ")
	backend := os.Getenv("NODE_CLI_BACKEND")
	scenario := os.Getenv("NODE_CLI_SCENARIO")
	if scenario == "resume" && !strings.Contains(args, "standing-instructions-update") {
		os.Exit(8)
	}
	if backend == "codex" && !strings.Contains(args, "edge standing guidance") {
		os.Exit(9)
	}
	send := func(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }
	if backend == "codex" {
		if !strings.Contains(args, " exec ") || !strings.Contains(args, "--json") {
			os.Exit(4)
		}
		if scenario == "resume" && !strings.Contains(args, "resume") {
			os.Exit(5)
		}
		send(map[string]any{"type": "thread.started", "thread_id": "native-session"})
	} else {
		if !strings.Contains(args, "-p --dangerously-skip-permissions --output-format stream-json --verbose") || strings.Contains(args, "--profile") {
			os.Exit(6)
		}
		if scenario == "resume" && !strings.Contains(args, "--resume existing-session") {
			os.Exit(7)
		}
	}
	switch scenario {
	case "cancel":
		for {
			time.Sleep(time.Second)
		}
	case "no-terminal":
		os.Exit(0)
	case "failure":
		if backend == "codex" {
			send(map[string]any{"type": "turn.failed", "error": map[string]any{"message": "quota exhausted"}})
		} else {
			send(map[string]any{"type": "result", "is_error": true, "result": "quota exhausted"})
		}
	default:
		if backend == "codex" {
			send(map[string]any{"type": "item.completed", "item": map[string]any{"type": "agent_message", "text": "native result"}})
			send(map[string]any{"type": "turn.completed"})
		} else {
			send(map[string]any{"type": "result", "session_id": "native-session", "is_error": false, "result": "native result"})
		}
	}
	os.Exit(0)
}

func TestCLIBackendExecutionContracts(t *testing.T) {
	exe := copyNodeBackendFixture(t)
	t.Setenv("NODE_CLI_HELPER", "1")
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv(config.CodexRealBinaryEnv, exe)
	t.Setenv(config.ClaudeBinaryEnv, exe)
	for _, backend := range []string{"codex", "claude"} {
		for _, scenario := range []string{"success", "resume", "failure", "no-terminal", "cancel"} {
			t.Run(backend+"/"+scenario, func(t *testing.T) {
				t.Setenv("NODE_CLI_BACKEND", backend)
				t.Setenv("NODE_CLI_SCENARIO", scenario)
				dir := t.TempDir()
				req := team.RunDispatchRequest{RunID: "cli-contract", Backend: backend, RoleHome: dir, RuntimeDir: filepath.Join(dir, "run"), WorkDir: dir, ModelSource: team.ModelSourceNodeLocal, Prompt: "perform the task"}
				req.StandingPromptPath = filepath.Join(dir, "standing-prompt.md")
				if err := os.WriteFile(req.StandingPromptPath, []byte("edge standing guidance"), 0600); err != nil {
					t.Fatal(err)
				}
				if scenario == "resume" {
					req.SessionID = "existing-session"
				}
				mat, err := MaterializeRunBackendConfig(req)
				if err != nil {
					t.Fatal(err)
				}
				mat.Args = append([]string{"-test.run=^TestNodeCLIHelperProcess$", "--"}, mat.Args...)
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				childPID := 0
				ctx = context.WithValue(ctx, nodeProcessObserverKey{}, func(pid int) { childPID = pid })
				if scenario == "cancel" {
					time.AfterFunc(80*time.Millisecond, cancel)
				}
				result, err := defaultCLIRunExecutor(ctx, NodeConfig{StateDir: dir}, req, mat, nil)
				if childPID <= 0 {
					t.Fatal("missing managed child PID")
				}
				if scenario == "success" || scenario == "resume" {
					if err != nil || result == nil || result.Status != string(team.RunDone) || result.SessionID != "native-session" || result.FinalText != "native result" {
						t.Fatalf("result=%+v err=%v", result, err)
					}

					req.SessionID = result.SessionID
					repeated, _, err := prepareNodeRunPrompt(NodeConfig{StateDir: dir}, req, mat)
					if err != nil || repeated != req.Prompt {
						t.Fatalf("successful CLI dispatch did not commit standing ledger: %v", err)
					}
				} else if scenario == "cancel" {
					if err == nil || result == nil || result.Status != string(team.RunCanceled) {
						t.Fatalf("cancel result=%+v err=%v", result, err)
					}
				} else if err == nil || result == nil || result.Status != string(team.RunFailed) {
					t.Fatalf("failure result=%+v err=%v", result, err)
				}
				if scenario != "success" && scenario != "resume" {
					if _, err := os.Stat(filepath.Join(dir, "standing-prompts")); err == nil {
						t.Fatal("failed CLI turn advanced standing ledger")
					}
				}

			})
		}
	}
}
