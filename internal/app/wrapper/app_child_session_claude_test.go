package wrapper

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
)

func TestResolveClaudeBinaryKeepsExplicitEnvPath(t *testing.T) {
	claudeDir := t.TempDir()
	claudePath := filepath.Join(claudeDir, executableNameForWrapperTest("claude-custom"))
	writeWrapperExecutableForTest(t, claudePath)

	t.Setenv(config.ClaudeBinaryEnv, claudePath)
	app := &App{}
	if got := app.resolveClaudeBinary(); normalizeExecutablePathForWrapperTest(t, got) != normalizeExecutablePathForWrapperTest(t, claudePath) {
		t.Fatalf("resolveClaudeBinary() = %q, want path equivalent to %q", got, claudePath)
	}
}

func TestBuildClaudeChildLaunchReviewForkUsesReviewerReadOnlyContract(t *testing.T) {
	workspaceRoot := t.TempDir()
	app := &App{config: Config{WorkspaceRoot: workspaceRoot}}

	args, _ := app.buildClaudeChildLaunch(&claudeLaunchResumeTarget{
		ThreadID:      "parent-session-1",
		CWD:           workspaceRoot,
		ForkEphemeral: true,
		ReviewerAgent: "reviewer",
	})

	assertArgPair(t, args, "--resume", "parent-session-1")
	assertContainsArg(t, args, "--no-session-persistence")
	assertContainsArg(t, args, "--fork-session")
	assertArgPair(t, args, "--agent", "reviewer")
	assertArgPairContains(t, args, "--agents", `"reviewer"`)
	assertArgPair(t, args, "--tools", "Read,Glob,Grep")
	assertArgPair(t, args, "--disallowedTools", "Edit,Write,MultiEdit,NotebookEdit,Task,Bash")
	assertArgPair(t, args, "--permission-mode", "plan")
	if containsArg(args, "--allow-dangerously-skip-permissions") {
		t.Fatalf("review fork args must not skip permissions: %v", args)
	}
}

func TestBuildClaudeChildLaunchNormalResumeDoesNotUseReviewForkFlags(t *testing.T) {
	workspaceRoot := t.TempDir()
	app := &App{config: Config{WorkspaceRoot: workspaceRoot}}

	args, _ := app.buildClaudeChildLaunch(&claudeLaunchResumeTarget{
		ThreadID: "parent-session-1",
		CWD:      workspaceRoot,
	})

	assertArgPair(t, args, "--resume", "parent-session-1")
	assertContainsArg(t, args, "--allow-dangerously-skip-permissions")
	assertNotContainsArg(t, args, "--no-session-persistence")
	assertNotContainsArg(t, args, "--fork-session")
	assertNotContainsArg(t, args, "--agent")
	assertNotContainsArg(t, args, "--tools")
	assertNotContainsArg(t, args, "--disallowedTools")
	assertNotContainsArg(t, args, "--permission-mode")
}

func normalizeExecutablePathForWrapperTest(t *testing.T, path string) string {
	t.Helper()
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return filepath.Clean(path)
}

func assertArgPair(t *testing.T, args []string, key string, want string) {
	t.Helper()
	for i := 0; i+1 < len(args); i++ {
		if args[i] == key {
			if args[i+1] != want {
				t.Fatalf("%s arg value = %q, want %q in args %v", key, args[i+1], want, args)
			}
			return
		}
	}
	t.Fatalf("missing %s %q in args %v", key, want, args)
}

func assertArgPairContains(t *testing.T, args []string, key string, want string) {
	t.Helper()
	for i := 0; i+1 < len(args); i++ {
		if args[i] == key {
			if !strings.Contains(args[i+1], want) {
				t.Fatalf("%s arg value = %q, want substring %q in args %v", key, args[i+1], want, args)
			}
			return
		}
	}
	t.Fatalf("missing %s value containing %q in args %v", key, want, args)
}

func assertContainsArg(t *testing.T, args []string, want string) {
	t.Helper()
	if !containsArg(args, want) {
		t.Fatalf("missing arg %q in args %v", want, args)
	}
}

func assertNotContainsArg(t *testing.T, args []string, unwanted string) {
	t.Helper()
	if containsArg(args, unwanted) {
		t.Fatalf("unexpected arg %q in args %v", unwanted, args)
	}
}

func writeWrapperExecutableForTest(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", filepath.Dir(path), err)
	}
	content := []byte("#!/bin/sh\nexit 0\n")
	if runtime.GOOS == "windows" {
		content = []byte("echo off\r\n")
	}
	if err := os.WriteFile(path, content, 0o755); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
}

func executableNameForWrapperTest(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func TestClaudePromptSuggestionsGatingForLaunchAndInitialize(t *testing.T) {
	origSupportFn := claudeSupportsPromptSuggestionsFn
	defer func() { claudeSupportsPromptSuggestionsFn = origSupportFn }()

	workspaceRoot := t.TempDir()

	claudeSupportsPromptSuggestionsFn = func(string) bool { return true }
	normalApp := &App{config: Config{InstanceID: "inst-claude-1", WorkspaceRoot: workspaceRoot}}
	args, _ := normalApp.buildClaudeChildLaunch(&claudeLaunchResumeTarget{ThreadID: "t-1", CWD: workspaceRoot})
	assertContainsArg(t, args, "--prompt-suggestions")

	frameBytes, err := normalApp.claudeBootstrapInitializeFrameWithOptions(normalApp.claudePromptSuggestionsEligible(nil) && claudeSupportsPromptSuggestionsFn("claude"))
	if err != nil {
		t.Fatalf("claudeBootstrapInitializeFrameWithOptions: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(frameBytes, &payload); err != nil {
		t.Fatalf("unmarshal initialize frame: %v", err)
	}
	req, _ := payload["request"].(map[string]any)
	if req["promptSuggestions"] != true {
		t.Fatalf("expected promptSuggestions=true for normal Claude instance, got %#v", req["promptSuggestions"])
	}

	teamApp := &App{config: Config{InstanceID: "team-worker-1", WorkspaceRoot: workspaceRoot}}
	teamArgs, _ := teamApp.buildClaudeChildLaunch(&claudeLaunchResumeTarget{ThreadID: "t-1", CWD: workspaceRoot})
	assertNotContainsArg(t, teamArgs, "--prompt-suggestions")

	teamFrame, err := teamApp.claudeBootstrapInitializeFrame()
	if err != nil {
		t.Fatalf("team claudeBootstrapInitializeFrame: %v", err)
	}
	var teamPayload map[string]any
	_ = json.Unmarshal(teamFrame, &teamPayload)
	teamReq, _ := teamPayload["request"].(map[string]any)
	if _, exists := teamReq["promptSuggestions"]; exists {
		t.Fatalf("team instance must not set promptSuggestions in initialize frame: %#v", teamReq)
	}

	forkArgs, _ := normalApp.buildClaudeChildLaunch(&claudeLaunchResumeTarget{
		ThreadID:      "t-1",
		CWD:           workspaceRoot,
		ForkEphemeral: true,
		ReviewerAgent: "reviewer",
	})
	assertNotContainsArg(t, forkArgs, "--prompt-suggestions")
	if normalApp.claudePromptSuggestionsEligible(&claudeLaunchResumeTarget{ForkEphemeral: true}) {
		t.Fatal("ForkEphemeral resume must not be eligible for prompt suggestions")
	}
	if normalApp.claudePromptSuggestionsEligible(&claudeLaunchResumeTarget{Ephemeral: true}) {
		t.Fatal("Ephemeral launch must not be eligible for prompt suggestions")
	}
	ephemeralArgs, _ := normalApp.buildClaudeChildLaunch(&claudeLaunchResumeTarget{
		CWD:       workspaceRoot,
		Ephemeral: true,
	})
	assertContainsArg(t, ephemeralArgs, "--no-session-persistence")
	assertNotContainsArg(t, ephemeralArgs, "--resume")
	assertNotContainsArg(t, ephemeralArgs, "--fork-session")
	assertNotContainsArg(t, ephemeralArgs, "--prompt-suggestions")

	claudeSupportsPromptSuggestionsFn = func(string) bool { return false }
	unsupportedArgs, _ := normalApp.buildClaudeChildLaunch(&claudeLaunchResumeTarget{ThreadID: "t-1", CWD: workspaceRoot})
	assertNotContainsArg(t, unsupportedArgs, "--prompt-suggestions")
	unsupportedFrame, err := normalApp.claudeBootstrapInitializeFrameWithOptions(false)
	if err != nil {
		t.Fatalf("unsupported claudeBootstrapInitializeFrameWithOptions: %v", err)
	}
	var unsupportedPayload map[string]any
	_ = json.Unmarshal(unsupportedFrame, &unsupportedPayload)
	unsupportedReq, _ := unsupportedPayload["request"].(map[string]any)
	if _, exists := unsupportedReq["promptSuggestions"]; exists {
		t.Fatalf("unsupported binary must not set promptSuggestions: %#v", unsupportedReq)
	}
}

func TestBuildClaudeChildLaunchAppendsExistingAdditionalDirsDeduplicated(t *testing.T) {
	roleHome := t.TempDir()
	missingDir := filepath.Join(roleHome, "does-not-exist")
	t.Setenv(config.ClaudeAdditionalDirsEnv, strings.Join([]string{roleHome, missingDir, roleHome}, string(filepath.ListSeparator)))

	app := &App{config: Config{WorkspaceRoot: t.TempDir()}}
	args, _ := app.buildClaudeChildLaunch(nil)

	addDirCount := 0
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--add-dir" {
			if args[i+1] != filepath.Clean(roleHome) {
				t.Fatalf("unexpected --add-dir target %q in %v", args[i+1], args)
			}
			addDirCount++
		}
	}
	if addDirCount != 1 {
		t.Fatalf("expected exactly 1 --add-dir for %q, got %d in %v", roleHome, addDirCount, args)
	}
}
