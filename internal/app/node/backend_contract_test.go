package node

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/testkit/nativesession"
)

// A real child process on stdin/stdout exercises the production executor and
// shared ACP translator. It deliberately stays alive after terminal responses.
func init() {
	if os.Getenv("NODE_ACP_HELPER") == "1" {
		TestNodeACPHelperProcess(nil)
		os.Exit(0)
	}
}
func TestNodeACPHelperProcess(t *testing.T) {
	if os.Getenv("NODE_ACP_HELPER") != "1" {
		return
	}
	fixture := nativesession.Fixture{Backend: os.Getenv("NODE_ACP_BACKEND"), Scenario: os.Getenv("NODE_ACP_SCENARIO"), SessionID: os.Getenv("NODE_ACP_SESSION"), Text: "edge result", Marker: os.Getenv("NODE_ACP_STARTED"), RequireStanding: true}
	if fixture.SessionID == "" {
		fixture.SessionID = "edge-session"
	}
	if err := fixture.Run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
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
				t.Setenv("NODE_ACP_BACKEND", backend)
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
