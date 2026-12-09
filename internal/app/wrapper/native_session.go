package wrapper

import (
	"context"
	"io"
	"sync"
	"sync/atomic"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
)

// NativeEventSink decouples the provider runtime from its transport. Relay
// clients and Node run projections consume the exact same native events.
type NativeEventSink interface {
	SendEvents([]agentproto.Event) error
}

type NativeSessionOptions struct {
	Events        NativeEventSink
	Stdout        io.Writer
	Stderr        io.Writer
	RawLogger     *debuglog.RawLogger
	ReportProblem func(agentproto.ErrorInfo)
	OnProcess     func(int)
}

type NativeSession struct {
	app        *App
	opts       NativeSessionOptions
	ctx        context.Context
	cancel     context.CancelFunc
	writes     atomic.Value
	restarting atomic.Bool
	commands   chan struct{}
	errCh      chan error
	responses  *commandResponseTracker
	turns      *runtimeTurnTracker
	restartCh  chan restartRequest
	generation childGeneration
	done       chan struct{}
	exitErr    error
	hasChild   bool
	closeOnce  sync.Once
}

func StartNativeSession(ctx context.Context, cfg Config, options NativeSessionOptions) (*NativeSession, error) {
	return New(cfg).startNativeSession(ctx, options)
}

func (a *App) startNativeSession(ctx context.Context, options NativeSessionOptions) (*NativeSession, error) {
	if options.Events == nil {
		options.Events = discardNativeEvents{}
	}
	if options.Stdout == nil {
		options.Stdout = io.Discard
	}
	if options.Stderr == nil {
		options.Stderr = io.Discard
	}
	if options.ReportProblem == nil {
		options.ReportProblem = func(problem agentproto.ErrorInfo) {
			_ = options.Events.SendEvents([]agentproto.Event{agentproto.NewSystemErrorEvent(problem)})
		}
	}
	sessionCtx, cancel := context.WithCancel(ctx)
	s := &NativeSession{app: a, opts: options, ctx: sessionCtx, cancel: cancel, commands: make(chan struct{}, 1), errCh: make(chan error, 8), responses: newCommandResponseTracker(), turns: newRuntimeTurnTracker(), restartCh: make(chan restartRequest, 1), generation: childGeneration{current: 1}, done: make(chan struct{})}
	s.writes.Store(make(chan []byte, 128))
	s.commands <- struct{}{}
	child, err := a.runtime.Launch(sessionCtx, a, options.RawLogger, options.ReportProblem)
	if err != nil {
		cancel()
		cleanupBackendRuntime(a.runtime)
		return nil, err
	}
	s.hasChild = child != nil
	s.startIO(child)
	go s.run(child)
	return s, nil
}

func (s *NativeSession) startIO(child *childSession) {
	if child != nil && child.cmd != nil && child.cmd.Process != nil && s.opts.OnProcess != nil {
		s.opts.OnProcess(child.cmd.Process.Pid)
	}
	startChildSessionIO(s.ctx, child, s.opts.Stdout, s.opts.Stderr, s.currentWriteCh(), s.app.runtime, s.opts.Events, s.responses, s.turns, &s.generation, s.generation.id(), s.errCh, s.app.debugf, s.opts.RawLogger, s.opts.ReportProblem)
}

func (s *NativeSession) run(child *childSession) {
	defer close(s.done)
	defer cleanupBackendRuntime(s.app.runtime)
	defer s.cancel()
	for {
		var wait <-chan error
		if child != nil {
			wait = child.waitErr
		}
		select {
		case err := <-wait:
			waitForSessionStdoutStopped(child, wrapperChildWaitTimeout)
			closeChildSessionPipes(child)
			emitRuntimeExitReconciliation(s.opts.Events, s.turns, err, s.opts.ReportProblem)
			s.exitErr = err
			return
		case err := <-s.errCh:
			stopChildSession(child, s.app.debugf)
			waitForSessionStdoutStopped(child, wrapperChildWaitTimeout)
			emitRuntimeExitReconciliation(s.opts.Events, s.turns, err, s.opts.ReportProblem)
			s.exitErr = err
			return
		case request := <-s.restartCh:
			s.restarting.Store(true)
			generation := s.generation.id() + 1
			nextWrites := make(chan []byte, 128)
			next, err := s.app.restartChildSession(s.ctx, request, child, s.opts.Stdout, s.opts.Stderr, nextWrites, s.opts.Events, s.responses, s.turns, &s.generation, generation, s.errCh, s.opts.RawLogger, s.opts.ReportProblem)
			if next != nil {
				s.writes.Store(nextWrites)
				child = next
				if next.cmd != nil && next.cmd.Process != nil && s.opts.OnProcess != nil {
					s.opts.OnProcess(next.cmd.Process.Pid)
				}
			}
			s.restarting.Store(false)
			// A rejected Prepare leaves the current child usable. Once Prepare
			// advances the generation, the old child has been stopped: launch or
			// restore failure must close this session rather than admit dead writes.
			terminalRestartFailure := err != nil && s.generation.id() == generation
			if terminalRestartFailure {
				stopChildSession(child, s.app.debugf)
				emitRuntimeExitReconciliation(s.opts.Events, s.turns, err, s.opts.ReportProblem)
				s.exitErr = err
			}
			request.ResultCh <- err
			close(request.ResultCh)
			if terminalRestartFailure {
				return
			}
		case <-s.ctx.Done():
			stopChildSession(child, s.app.debugf)
			s.exitErr = s.ctx.Err()
			return
		}
	}
}

func (s *NativeSession) Send(ctx context.Context, command agentproto.Command) error {
	select {
	case <-s.done:
		return s.exitError()
	default:
	}
	commandCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	defer cancel()
	if err := s.acquireCommand(commandCtx); err != nil {
		return err
	}
	defer s.releaseCommand()
	return s.app.dispatchNativeCommand(commandCtx, command, s.hasChild, s.currentWriteCh, s.restartCh, s.opts.Events, s.responses, s.turns)
}

func (s *NativeSession) ForwardInput(ctx context.Context, stdin io.Reader) {
	stdinLoop(ctx, stdin, nil, s.app.runtime, s.opts.Events, s.errCh, s.app.debugf, s.opts.RawLogger, s.opts.ReportProblem, func(line []byte) error {
		if err := s.acquireCommand(ctx); err != nil {
			return err
		}
		defer s.releaseCommand()
		return forwardParentFrame(ctx, line, s.currentWriteCh(), s.app.runtime, s.opts.Events, s.app.debugf, s.opts.RawLogger, s.opts.ReportProblem)
	})
}
func (s *NativeSession) Done() <-chan struct{} { return s.done }
func (s *NativeSession) Err() error            { <-s.done; return s.exitErr }
func (s *NativeSession) Hello() agentproto.Hello {
	if s == nil || s.app == nil {
		return agentproto.Hello{}
	}
	return s.app.relayHello()
}
func (s *NativeSession) exitError() error {
	if s.exitErr != nil {
		return s.exitErr
	}
	return io.EOF
}
func (s *NativeSession) Close(ctx context.Context) error {
	s.closeOnce.Do(s.cancel)
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type discardNativeEvents struct{}

func (discardNativeEvents) SendEvents([]agentproto.Event) error { return nil }

func (s *NativeSession) currentWriteCh() chan []byte { return s.writes.Load().(chan []byte) }
func (s *NativeSession) acquireCommand(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ctx.Done():
		return s.ctx.Err()
	case <-s.commands:
		if s.restarting.Load() {
			s.releaseCommand()
			return context.Canceled
		}
		if err := ctx.Err(); err != nil {
			s.releaseCommand()
			return err
		}
		if err := s.ctx.Err(); err != nil {
			s.releaseCommand()
			return err
		}
		return nil
	}
}
func (s *NativeSession) releaseCommand() { s.commands <- struct{}{} }
