package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/testkit/nativesession"
)

func init() {
	if os.Getenv("NODE_CLI_HELPER") == "1" {
		TestNodeCLIHelperProcess(nil)
		os.Exit(0)
	}
}
func TestNodeCLIHelperProcess(t *testing.T) {
	if os.Getenv("NODE_CLI_HELPER") != "1" {
		return
	}
	fixture := nativesession.Fixture{Backend: os.Getenv("NODE_CLI_BACKEND"), Scenario: os.Getenv("NODE_CLI_SCENARIO"), Text: "native result", RequirePermission: true}
	if fixture.Scenario == "resume" {
		fixture.SessionID = "existing-session"
	}
	if err := fixture.Run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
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
					if err != nil || result == nil || result.Status != string(team.RunDone) || result.SessionID != map[bool]string{true: "existing-session", false: "native-session"}[scenario == "resume"] || result.FinalText != "native result" {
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

				if scenario == "no-terminal" && (result.FinalText != "native result" || result.SessionID == "" || !strings.HasPrefix(result.Reason, "runtime_exit_before_turn_completed:")) {
					t.Fatalf("missing terminal lost recovery state: %+v", result)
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
