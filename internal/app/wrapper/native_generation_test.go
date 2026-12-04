package wrapper

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestGenerationResetWaitsForObservedFrameAndFencesLateFrames(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	gate := childGeneration{current: 1}
	entered, release := make(chan struct{}), make(chan struct{})
	var observations atomic.Int32
	var reset atomic.Bool
	runtime := stdoutTestRuntime{backend: agentproto.BackendCodex, observeServer: func([]byte) (runtimeObserveResult, error) {
		observations.Add(1)
		close(entered)
		<-release
		if reset.Load() {
			t.Error("old frame mutated reset native runtime")
		}
		return runtimeObserveResult{Events: []agentproto.Event{{Kind: agentproto.EventTurnStarted, ThreadID: "old-thread", TurnID: "old-turn"}}}, nil
	}}
	reader, writer := io.Pipe()
	defer reader.Close()
	done := make(chan struct{})
	errors := make(chan error, 2)
	events := make(nativeTestEvents, 8)
	go stdoutLoop(ctx, reader, io.Discard, make(chan []byte, 2), runtime, events, newCommandResponseTracker(), newRuntimeTurnTracker(), &gate, 1, errors, nil, nil, nil, done)
	if _, err := writer.Write([]byte("old-frame\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if gate.mu.TryLock() {
		gate.mu.Unlock()
		t.Fatal("ObserveServer is outside generation read gate")
	}
	prepared := make(chan error, 1)
	go func() { prepared <- gate.prepare(2, func() error { reset.Store(true); return nil }) }()
	close(release)
	select {
	case err := <-prepared:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("reset deadlocked waiting for completed frame")
	}
	// The callback would panic on a second entry, proving a late old-generation
	// frame cannot reach the runtime after Prepare reset it.
	if _, err := writer.Write([]byte("late-old-frame\n")); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if observations.Load() != 1 {
		t.Fatalf("observations=%d", observations.Load())
	}
}

type barrierNativeWriter struct{ entered, release chan struct{} }

func (w barrierNativeWriter) Write(p []byte) (int, error) {
	close(w.entered)
	<-w.release
	return len(p), nil
}
func TestGenerationGateDoesNotCoverParentPipeIO(t *testing.T) {
	gate := childGeneration{current: 1}
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go stdoutLoop(ctx, strings.NewReader("frame\n"), barrierNativeWriter{entered, release}, make(chan []byte, 1), stdoutTestRuntime{}, make(nativeTestEvents, 2), newCommandResponseTracker(), newRuntimeTurnTracker(), &gate, 1, make(chan error, 1), nil, nil, nil, done)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	reset := make(chan error, 1)
	go func() { reset <- gate.prepare(2, func() error { return nil }) }()
	select {
	case err := <-reset:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(time.Second):
		t.Error("parent pipe IO prevented restart Prepare")
	}
	close(release)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

type barrierPrepareRuntime struct {
	backendRuntime
	entered chan struct{}
	release <-chan struct{}
}

func (r barrierPrepareRuntime) PrepareChildRestart(id string, plan agentproto.PromptDispatchPlan, policy *agentproto.CodexResumePolicy) error {
	close(r.entered)
	<-r.release
	return r.backendRuntime.PrepareChildRestart(id, plan, policy)
}
func TestNativeRestartSeparatesOldQueueAndRetainsWaitingParentInput(t *testing.T) {
	cfg := nativeFixtureConfig(t, "codex")
	dir := t.TempDir()
	marker := filepath.Join(dir, "blocked")
	trace := filepath.Join(dir, "trace")
	cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "WRAPPER_NATIVE_MARKER", marker)
	cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "WRAPPER_NATIVE_TRACE", trace)
	app := New(cfg)
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	app.runtime = barrierPrepareRuntime{app.runtime, entered, release}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	events := make(nativeTestEvents, 64)
	session, err := app.startNativeSession(ctx, NativeSessionOptions{Events: events})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { releaseOnce.Do(func() { close(release) }); _ = session.Close(context.Background()) }()
	oldQueue := session.currentWriteCh()
	oldQueue <- []byte("{\"method\":\"fixture/block\"}\n")
	waitNativeFile(t, ctx, marker, "blocked")
	// Stop the old writer in a real pipe write, then leave another frame queued.
	oldQueue <- []byte("{\"method\":\"old-bulk\",\"padding\":\"" + strings.Repeat("x", 512*1024) + "\"}\n")
	oldQueue <- []byte("{\"method\":\"stale-old-queue-marker\"}\n")
	restarted := make(chan error, 1)
	go func() {
		restarted <- session.Send(ctx, agentproto.Command{CommandID: "restart", Kind: agentproto.CommandProcessChildRestart})
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	parentDone := make(chan struct{})
	go func() {
		session.ForwardInput(ctx, strings.NewReader("{\"id\":\"fresh\",\"method\":\"fresh-parent-after-restart\"}\n"))
		close(parentDone)
	}()
	releaseOnce.Do(func() { close(release) })
	select {
	case err := <-restarted:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-parentDone:
	case <-ctx.Done():
		t.Fatal("waiting parent input was stranded")
	}
	if session.currentWriteCh() == oldQueue {
		t.Fatal("replacement child reused old-generation queue")
	}
	waitNativeFile(t, ctx, trace, "fresh-parent-after-restart")
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "stale-old-queue-marker") || strings.Contains(string(raw), "old-bulk") {
		t.Fatal("old-generation pending frames reached replacement child")
	}
	if err = session.Send(ctx, nativeTestPrompt("continue", "thread-1", cfg.WorkspaceRoot)); err != nil {
		t.Fatal(err)
	}
	waitNativeCompleted(t, ctx, events)
}
func waitNativeFile(t *testing.T, ctx context.Context, path, needle string) {
	t.Helper()
	for {
		raw, _ := os.ReadFile(path)
		if strings.Contains(string(raw), needle) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting %s in %s: %v", needle, path, ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}

func TestGenerationGateDoesNotCoverBlockedFollowupQueue(t *testing.T) {
	gate := childGeneration{current: 1}
	parsed := make(chan struct{})
	done := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	runtime := stdoutTestRuntime{observeServer: func([]byte) (runtimeObserveResult, error) {
		close(parsed)
		return runtimeObserveResult{OutboundToChild: [][]byte{[]byte("followup")}}, nil
	}}
	// An unbuffered queue without a writer deterministically blocks provider IO.
	go stdoutLoop(ctx, strings.NewReader("frame\n"), io.Discard, make(chan []byte), runtime, make(nativeTestEvents, 2), newCommandResponseTracker(), newRuntimeTurnTracker(), &gate, 1, make(chan error, 1), nil, nil, nil, done)
	select {
	case <-parsed:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	reset := make(chan error, 1)
	go func() { reset <- gate.prepare(2, func() error { return nil }) }()
	select {
	case err := <-reset:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked followup queue prevented restart Prepare")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("old generation followup did not cancel")
	}
}
