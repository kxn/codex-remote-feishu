package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestPrepareRunIsolatesParallelProjectState(t *testing.T) {
	cfg := NodeConfig{NodeID: "edge", StateDir: t.TempDir()}
	prepare := func(runID, projectID, prompt, token string) *team.PrepareRunResult {
		t.Helper()
		res, err := PrepareRunContext(context.Background(), cfg, team.PrepareRunRequest{RunID: runID, ProjectID: projectID, RoleID: "developer", Backend: "codex", Mode: "dm", StandingPrompt: prompt, TaskToken: token})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	a := prepare("run-a", "project-a", "PROJECT_A_ONLY", "token-a")
	b := prepare("run-b", "project-b", "PROJECT_B_ONLY", "token-b")
	if a.RoleHome != b.RoleHome {
		t.Fatal("long-lived role home must survive across projects")
	}
	if a.RuntimeDir == b.RuntimeDir || a.TeamHome == b.TeamHome || a.TokenFilePath == b.TokenFilePath {
		t.Fatal("run and project state must be isolated")
	}
	for _, tc := range []struct {
		res           *team.PrepareRunResult
		prompt, token string
	}{{a, "PROJECT_A_ONLY", "token-a"}, {b, "PROJECT_B_ONLY", "token-b"}} {
		body, err := os.ReadFile(tc.res.StandingPromptPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), tc.prompt) {
			t.Fatalf("wrong project prompt: %s", body)
		}
		body, err = os.ReadFile(tc.res.TokenFilePath)
		if err != nil || strings.TrimSpace(string(body)) != tc.token {
			t.Fatalf("wrong run token: %s, %v", body, err)
		}
		if _, err = os.Stat(filepath.Join(tc.res.TeamHome, "MEMORY.md")); err != nil {
			t.Fatalf("project memory missing: %v", err)
		}
	}
}

func TestTeamctlShimKeepsSandboxAuthAndQuotesRunPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell launcher contract")
	}
	bin := t.TempDir()
	tokenPath := filepath.Join(bin, "run's-$token")
	sentinel := filepath.Join(bin, "unexpected")
	cfg := NodeConfig{NodeID: "edge", NodeSecret: "secret'$(touch " + sentinel + ")", HubBaseURL: "http://example.invalid"}
	if err := writeTeamctlWrapperShim(bin, cfg, cfg.HubBaseURL, tokenPath); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(bin, "teamctl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	index := strings.LastIndex(text, "exec ")
	if index < 0 {
		t.Fatal("launcher missing exec")
	}
	text = text[:index] + "printf '%s\\n' \"$TEAMCTL_TOKEN_FILE\"\n"
	if err = os.WriteFile(path, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(bin, "sandbox-preserved-auth")
	cmd := exec.Command("/bin/sh", path)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TEAMCTL_AUTH_FILE=" + authPath}
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != authPath {
		t.Fatalf("sandbox auth selected wrong run: %q, %v", out, err)
	}
	if _, err = os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatal("node setting was evaluated as shell code")
	}
	cmd = exec.Command("/bin/sh", path)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	out, err = cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != tokenPath {
		t.Fatalf("run path was not quoted literally: %q, %v", out, err)
	}
}

func TestPrepareRunMaterializesNodeLocalProjectHome(t *testing.T) {
	cfg := NodeConfig{NodeID: "edge", StateDir: t.TempDir()}
	foreignHome := filepath.Join(t.TempDir(), "hub-project-notes")
	prompt := team.BuildStandingPrompt(team.Project{ID: "p"}, team.Role{ID: "dev", NodeID: "edge"}, nil, foreignHome)
	res, err := PrepareRunContext(context.Background(), cfg, team.PrepareRunRequest{RunID: "run-home", ProjectID: "p", RoleID: "dev", Backend: "codex", Mode: "dm", StandingPrompt: prompt})
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(res.StandingPromptPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), foreignHome) || !strings.Contains(string(body), res.TeamHome) {
		t.Fatalf("project home wasn't localized: %s", body)
	}
}

func TestPrepareRunPreservesExistingNodeProjectNotes(t *testing.T) {
	cfg := NodeConfig{NodeID: "edge", StateDir: t.TempDir()}
	home := filepath.Join(cfg.StateDir, "projects", "project", "developer")
	if err := os.MkdirAll(home, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "MEMORY.md"), []byte("# MEMORY.md\nExisting project decision must survive upgrade\n"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := PrepareRunContext(context.Background(), cfg, team.PrepareRunRequest{RunID: "notes-run", ProjectID: "project", RoleID: "developer", Backend: "codex", Mode: "dm"})
	if err != nil {
		t.Fatal(err)
	}
	if res.TeamHome != home || !strings.Contains(res.StartupMemory, "Existing project decision must survive upgrade") {
		t.Fatalf("node project notes were orphaned by layout changes: %+v", res)
	}
}
