package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestNodeStandingRefreshTracksProjectTaskAndSession(t *testing.T) {
	for _, backend := range []string{"opencode", "deepseek", "antigravity"} {
		t.Run(backend, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "standing.md")
			write := func(text string) {
				if err := os.WriteFile(path, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("role guidance v1")
			req := team.RunDispatchRequest{RoleHome: root, ProjectID: "p1", TaskID: "task1", SessionID: "session-A", Prompt: "continue work"}
			mat := &MaterializedBackendEnv{Backend: backend, StandingPromptPath: path}
			cfg := NodeConfig{NodeID: "node1"}
			first, dispatch, err := prepareNodeRunPrompt(cfg, req, mat)
			if err != nil || !strings.Contains(first, "<standing-instructions-update>") {
				t.Fatalf("unknown resumed session did not refresh: %s %v", first, err)
			}
			// Merely building/dispatching the request never acknowledges a new hash.
			again, _, _ := prepareNodeRunPrompt(cfg, req, mat)
			if !strings.Contains(again, "role guidance v1") {
				t.Fatal("failed dispatch advanced ledger")
			}
			dispatch.commit(req.SessionID)
			unchanged, _, _ := prepareNodeRunPrompt(cfg, req, mat)
			if unchanged != req.Prompt {
				t.Fatal("unchanged session refreshed repeatedly")
			}
			req.TaskID = "task2"
			other, otherDispatch, _ := prepareNodeRunPrompt(cfg, req, mat)
			if !strings.Contains(other, "role guidance v1") {
				t.Fatal("task sessions shared ledger")
			}
			otherDispatch.commit(req.SessionID)
			req.TaskID = "task1"
			write("role guidance v2")
			changed, changedDispatch, _ := prepareNodeRunPrompt(cfg, req, mat)
			if !strings.Contains(changed, "role guidance v2") {
				t.Fatal("standing update lost on resumed session")
			}
			changedDispatch.commit(req.SessionID)
			req.ProjectID = "p2"
			differentProject, _, _ := prepareNodeRunPrompt(cfg, req, mat)
			if !strings.Contains(differentProject, "role guidance v2") {
				t.Fatal("projects shared ledger")
			}
			req.ProjectID = "p1"
			req.SessionID = "session-B"
			differentSession, _, _ := prepareNodeRunPrompt(cfg, req, mat)
			if !strings.Contains(differentSession, "role guidance v2") {
				t.Fatal("native sessions shared ledger")
			}
		})
	}
	for _, backend := range []string{"codex", "claude"} {
		t.Run(backend+"/native-channel-no-double-inject", func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "standing.md")
			if err := os.WriteFile(path, []byte("native standing guidance"), 0600); err != nil {
				t.Fatal(err)
			}
			for _, sessionID := range []string{"", "existing-session"} {
				req := team.RunDispatchRequest{RoleHome: root, ProjectID: "p1", SessionID: sessionID, Prompt: "user task"}
				got, _, err := prepareNodeRunPrompt(NodeConfig{NodeID: "node1"}, req, &MaterializedBackendEnv{Backend: backend, StandingPromptPath: path})
				if err != nil {
					t.Fatal(err)
				}
				if got != "user task" {
					t.Fatalf("backend=%s session=%q duplicated standing prompt into user prompt: %q", backend, sessionID, got)
				}
			}
		})
	}
}
