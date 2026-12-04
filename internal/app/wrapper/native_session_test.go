package wrapper

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/testkit/nativesession"
)

func init() {
	if marker := os.Getenv("WRAPPER_NATIVE_SLEEP"); marker != "" {
		for {
			_ = os.WriteFile(marker, []byte(strconv.FormatInt(time.Now().UnixNano(), 10)), 0600)
			time.Sleep(10 * time.Millisecond)
		}
	}
	if os.Getenv("WRAPPER_NATIVE_FIXTURE") != "1" {
		return
	}
	if marker := os.Getenv("WRAPPER_NATIVE_FAIL_ON_FILE"); marker != "" {
		if _, err := os.Stat(marker); err == nil {
			fmt.Fprintln(os.Stderr, "fixture restart bootstrap failure")
			os.Exit(2)
		}
	}
	for _, arg := range os.Args[1:] {
		if arg == "--help" {
			os.Exit(0)
		}
	}
	if expected := os.Getenv("WRAPPER_NATIVE_EXPECT_HOME"); expected != "" && os.Getenv("CLAUDE_CONFIG_DIR") != expected {
		fmt.Fprintln(os.Stderr, "instance home crossed")
		os.Exit(2)
	}
	if marker := os.Getenv("WRAPPER_NATIVE_DESCENDANT"); marker != "" {
		exe, _ := os.Executable()
		env := config.UpsertEnvValue(os.Environ(), "WRAPPER_NATIVE_SLEEP", marker)
		child := execlaunch.CommandWithEnv(exe, env)
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		_ = os.WriteFile(marker+".pid", []byte(strconv.Itoa(child.Process.Pid)), 0600)
		go child.Wait()
	}
	fixture := nativesession.Fixture{Backend: os.Getenv("WRAPPER_NATIVE_BACKEND"), ObservedProvider: os.Getenv("WRAPPER_NATIVE_OBSERVED_PROVIDER"), Scenario: os.Getenv("WRAPPER_NATIVE_SCENARIO"), SessionID: "thread-1", TracePath: os.Getenv("WRAPPER_NATIVE_TRACE"), Marker: os.Getenv("WRAPPER_NATIVE_MARKER"), RequirePermission: os.Getenv("WRAPPER_NATIVE_REQUIRE_PERMISSION") == "1", ListBarrierPath: os.Getenv("WRAPPER_NATIVE_LIST_BARRIER")}
	if raw := os.Getenv("WRAPPER_NATIVE_CONFIG"); raw != "" {
		_ = json.Unmarshal([]byte(raw), &fixture.Config)
	}
	for i, arg := range os.Args {
		if arg == "--resume" && i+1 < len(os.Args) {
			fixture.SessionID = os.Args[i+1]
		}
	}
	if err := fixture.Run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}

func nativeFixtureConfig(t *testing.T, backend string) Config {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "native-fixture")
	if os.PathSeparator == '\\' {
		target += ".exe"
	}
	in, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
	env := os.Environ()
	for key, value := range map[string]string{"WRAPPER_NATIVE_FIXTURE": "1", "WRAPPER_NATIVE_BACKEND": backend, config.CodexRealBinaryEnv: target, config.ClaudeBinaryEnv: target, config.OpenCodeBinaryEnv: target, config.AntigravityBinaryEnv: target, config.DeepSeekBinaryEnv: target, "DSH_HOME": t.TempDir()} {
		env = config.UpsertEnvValue(env, key, value)
	}
	workspaceRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Backend: agentproto.Backend(backend), InstanceID: "team-native-" + backend, WorkspaceRoot: workspaceRoot, ChildEnv: env, ConfigPath: filepath.Join(t.TempDir(), "absent.json"), ResumeThreadID: "thread-1", Source: "headless", CodexRealBinary: target, Args: []string{"app-server"}, CodexTargetPolicyFromConfig: backend == "codex", OpenCodeRuntimeAccessMode: agentproto.AccessModeFullAccess, AntigravityRuntimeAccessMode: agentproto.AccessModeFullAccess, DeepSeekRuntimeAccessMode: agentproto.AccessModeFullAccess, DeepSeekTeamMode: true}
	return cfg
}

type nativeTestEvents chan []agentproto.Event

func (c nativeTestEvents) SendEvents(events []agentproto.Event) error { c <- events; return nil }
func nativeTestPrompt(id, thread, cwd string) agentproto.Command {
	return agentproto.Command{CommandID: id, Kind: agentproto.CommandPromptSend, Origin: agentproto.Origin{Surface: "native-test:" + id}, Target: agentproto.Target{ThreadID: thread, CWD: cwd}, Overrides: agentproto.PromptOverrides{AccessMode: agentproto.AccessModeFullAccess}, Prompt: agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "complete the ordinary task"}}}}
}
func nativeApprove(event agentproto.Event) agentproto.Command {
	return agentproto.Command{CommandID: "approve-" + event.RequestID, Kind: agentproto.CommandRequestRespond, Target: agentproto.Target{ThreadID: event.ThreadID, TurnID: event.TurnID}, Request: agentproto.Request{RequestID: event.RequestID, Response: map[string]any{"decision": "accept", "approved": true}}}
}

// This runs the public editor/relay entry, not a test replacement executor. Its
// child is exactly the fixture also used by Node's five backend contracts.
func TestAppRunUsesSharedNativeFixture(t *testing.T) {
	for _, backend := range []string{"codex", "claude", "opencode", "antigravity", "deepseek"} {
		t.Run(backend, func(t *testing.T) {
			cfg := nativeFixtureConfig(t, backend)
			server, events, _, stdout, stderr, done := startWrapperRuntimeTestApp(t, cfg)
			deadline := time.After(5 * time.Second)
			for {
				select {
				case batch := <-events:
					for _, event := range batch {
						if event.RequestID != "" && event.Kind == agentproto.EventRequestStarted {
							if err := server.SendCommand(cfg.InstanceID, nativeApprove(event)); err != nil {
								t.Fatal(err)
							}
						}
						if event.Kind == agentproto.EventTurnCompleted {
							if event.Status != "completed" {
								t.Fatalf("terminal=%+v", event)
							}
							return
						}
					}
				case err := <-done:
					t.Fatalf("early exit: %v stderr=%s stdout=%s", err, stderr.String(), stdout.String())
				case <-deadline:
					t.Fatalf("no completed turn stderr=%s stdout=%s", stderr.String(), stdout.String())
				}
			}
		})
	}
}

func TestNativeSessionCodexTargetPolicyAndExplicitPriority(t *testing.T) {
	cfg := nativeFixtureConfig(t, "codex")
	trace := filepath.Join(t.TempDir(), "trace.jsonl")
	cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "WRAPPER_NATIVE_TRACE", trace)
	cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "WRAPPER_NATIVE_CONFIG", `{"model_provider":"target-provider","model":"target-model","review_model":"target-review","model_reasoning_effort":"high","model_context_window":1000000,"model_auto_compact_token_limit":900000,"developer_instructions":"profile instructions"}`)
	cfg.CodexTargetInstructions = "role standing"
	events := make(nativeTestEvents, 64)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	session, err := StartNativeSession(ctx, cfg, NativeSessionOptions{Events: events})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	if err = session.Send(ctx, nativeTestPrompt("first", "thread-1", cfg.WorkspaceRoot)); err != nil {
		t.Fatal(err)
	}
	waitNativeCompleted(t, ctx, events)
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	var resume, turn map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
		var frame map[string]any
		if json.Unmarshal([]byte(line), &frame) != nil {
			continue
		}
		params, _ := frame["params"].(map[string]any)
		if frame["method"] == "thread/resume" {
			resume = params
		}
		if frame["method"] == "turn/start" {
			turn = params
		}
	}
	if resume["modelProvider"] != "target-provider" || resume["model"] != "target-model" {
		t.Fatalf("target not restored: %#v", resume)
	}
	encoded, _ := json.Marshal(resume)
	for _, want := range []string{"1000000", "900000", "profile instructions", "role standing"} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("missing %s in resume: %s", want, encoded)
		}
	}
	if turn["approvalPolicy"] != "never" {
		t.Fatalf("full access not applied: %#v", turn)
	}
	explicit := &agentproto.CodexResumePolicy{ModelProviderID: "explicit-provider"}
	cmd := nativeTestPrompt("explicit", "thread-1", cfg.WorkspaceRoot)
	cmd.CodexResume = explicit
	if got := session.app.applyNativeCodexTarget(cmd); got.CodexResume != explicit {
		t.Fatal("explicit orchestrator policy was replaced")
	}
}
func waitNativeCompleted(t *testing.T, ctx context.Context, events <-chan []agentproto.Event) {
	t.Helper()
	for {
		select {
		case batch := <-events:
			for _, event := range batch {
				if event.Kind == agentproto.EventTurnCompleted {
					if event.Status != "completed" {
						t.Fatalf("terminal=%+v", event)
					}
					return
				}
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestNativeConfigReadUsesBootstrapDeadline(t *testing.T) {
	cfg := nativeFixtureConfig(t, "codex")
	cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "WRAPPER_NATIVE_SCENARIO", "silent-config")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := StartNativeSession(ctx, cfg, NativeSessionOptions{})
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("config/read not bounded by bootstrap context: %v (%s)", err, time.Since(start))
	}
}

func TestNativeClaudeInstancesKeepOwnEnvironmentAndHistory(t *testing.T) {
	configs := []Config{nativeFixtureConfig(t, "claude"), nativeFixtureConfig(t, "claude")}
	for i := range configs {
		home := t.TempDir()
		configs[i].ChildEnv = config.UpsertEnvValue(configs[i].ChildEnv, "CLAUDE_CONFIG_DIR", home)
		configs[i].ChildEnv = config.UpsertEnvValue(configs[i].ChildEnv, "WRAPPER_NATIVE_EXPECT_HOME", home)
		configs[i].ChildEnv = config.UpsertEnvValue(configs[i].ChildEnv, "WRAPPER_NATIVE_REQUIRE_PERMISSION", "1")
		text := fmt.Sprintf("private-history-%d", i)
		writeWrapperClaudeSessionFile(t, home, configs[i].WorkspaceRoot, "thread-1", []map[string]any{
			{"type": "system", "cwd": configs[i].WorkspaceRoot, "session_id": "thread-1"},
			{"type": "user", "timestamp": "2026-04-28T11:01:00Z", "promptId": "prompt-1", "message": map[string]any{"role": "user", "content": text}},
		})
	}
	var wg sync.WaitGroup
	for i, cfg := range configs {
		wg.Add(1)
		go func(i int, cfg Config) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			events := make(nativeTestEvents, 64)
			session, err := StartNativeSession(ctx, cfg, NativeSessionOptions{Events: events})
			if err != nil {
				t.Error(err)
				return
			}
			defer session.Close(context.Background())
			if err = session.Send(ctx, nativeTestPrompt("prompt", "thread-1", cfg.WorkspaceRoot)); err != nil {
				t.Error(err)
				return
			}
			waitNativeCompleted(t, ctx, events)
			if err = session.Send(ctx, agentproto.Command{CommandID: "history", Kind: agentproto.CommandThreadHistoryRead, Target: agentproto.Target{ThreadID: "thread-1"}}); err != nil {
				t.Error(err)
				return
			}
			for {
				select {
				case batch := <-events:
					for _, event := range batch {
						if event.Kind == agentproto.EventThreadHistoryRead {
							encoded, _ := json.Marshal(event.ThreadHistory)
							want := fmt.Sprintf("private-history-%d", i)
							other := fmt.Sprintf("private-history-%d", 1-i)
							if !strings.Contains(string(encoded), want) || strings.Contains(string(encoded), other) {
								t.Errorf("instance %d history crossed: %s", i, encoded)
							}
							return
						}
					}
				case <-ctx.Done():
					t.Error(ctx.Err())
					return
				}
			}
		}(i, cfg)
	}
	wg.Wait()
}

func TestNativeSessionReapsBackgroundDescendantAfterTerminal(t *testing.T) {
	cfg := nativeFixtureConfig(t, "codex")
	marker := filepath.Join(t.TempDir(), "heartbeat")
	cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "WRAPPER_NATIVE_DESCENDANT", marker)
	events := make(nativeTestEvents, 64)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	session, err := StartNativeSession(ctx, cfg, NativeSessionOptions{Events: events})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = session.Close(context.Background())
		if raw, e := os.ReadFile(marker + ".pid"); e == nil {
			pid, _ := strconv.Atoi(string(raw))
			if process, e := os.FindProcess(pid); e == nil {
				_ = process.Kill()
			}
		}
	})
	if err = session.Send(ctx, nativeTestPrompt("prompt", "thread-1", cfg.WorkspaceRoot)); err != nil {
		t.Fatal(err)
	}
	waitNativeCompleted(t, ctx, events)
	for {
		if _, err = os.Stat(marker); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("descendant never started")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	if err = session.Close(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	before, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	after, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("background descendant outlived native session")
	}
}

type rejectNativeRestartRuntime struct{ backendRuntime }

func (rejectNativeRestartRuntime) PrepareChildRestart(string, agentproto.PromptDispatchPlan, *agentproto.CodexResumePolicy) error {
	return fmt.Errorf("test restart rejected before replacing child")
}
func TestNativeRejectedRestartKeepsCurrentChildObservable(t *testing.T) {
	cfg := nativeFixtureConfig(t, "codex")
	app := New(cfg)
	app.runtime = rejectNativeRestartRuntime{app.runtime}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	events := make(nativeTestEvents, 64)
	session, err := app.startNativeSession(ctx, NativeSessionOptions{Events: events})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	if err = session.Send(ctx, agentproto.Command{CommandID: "reject", Kind: agentproto.CommandProcessChildRestart}); err == nil {
		t.Fatal("expected prepare failure")
	}
	if err = session.Send(ctx, nativeTestPrompt("still-live", "thread-1", cfg.WorkspaceRoot)); err != nil {
		t.Fatal(err)
	}
	waitNativeCompleted(t, ctx, events)
}

func TestNativeClaudeStoredSessionSwitchRestartsAndRetranslates(t *testing.T) {
	cfg := nativeFixtureConfig(t, "claude")
	home := t.TempDir()
	cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "CLAUDE_CONFIG_DIR", home)
	cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "WRAPPER_NATIVE_REQUIRE_PERMISSION", "1")
	writeWrapperClaudeSessionFile(t, home, cfg.WorkspaceRoot, "second-session", []map[string]any{{"type": "system", "cwd": cfg.WorkspaceRoot, "session_id": "second-session"}, {"type": "user", "message": map[string]any{"role": "user", "content": "previous task"}}})
	processes := make(chan int, 4)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	events := make(nativeTestEvents, 64)
	session, err := StartNativeSession(ctx, cfg, NativeSessionOptions{Events: events, OnProcess: func(pid int) { processes <- pid }})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	if err = session.Send(ctx, nativeTestPrompt("first", "thread-1", cfg.WorkspaceRoot)); err != nil {
		t.Fatal(err)
	}
	waitNativeCompleted(t, ctx, events)
	if err = session.Send(ctx, nativeTestPrompt("switch", "second-session", cfg.WorkspaceRoot)); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case batch := <-events:
			for _, event := range batch {
				if event.Kind == agentproto.EventTurnCompleted {
					if event.Status != "completed" || event.ThreadID != "second-session" {
						t.Fatalf("session switch failed: %+v", event)
					}
					if len(processes) != 2 {
						t.Fatal("stored-session switch did not replace native child")
					}
					return
				}
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestNativeCodexObservedProviderMismatchKeepsProtocolEvidence(t *testing.T) {
	cfg := nativeFixtureConfig(t, "codex")
	cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "WRAPPER_NATIVE_OBSERVED_PROVIDER", "different-provider")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	events := make(nativeTestEvents, 64)
	session, err := StartNativeSession(ctx, cfg, NativeSessionOptions{Events: events})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	if err = session.Send(ctx, nativeTestPrompt("mismatch", "thread-1", cfg.WorkspaceRoot)); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case batch := <-events:
			for _, event := range batch {
				if event.Problem != nil && event.Problem.Code == "codex_protocol_incomplete" {
					if event.CodexEffectiveThread != nil {
						t.Fatal("requested provider substituted for observed provider")
					}
					return
				}
				if event.Kind == agentproto.EventTurnCompleted {
					t.Fatalf("provider mismatch was accepted: %+v", event)
				}
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
