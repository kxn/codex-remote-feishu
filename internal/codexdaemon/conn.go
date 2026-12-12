package codexdaemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

const (
	defaultDialTimeout  = 5 * time.Second
	defaultRPCTimeout   = 5 * time.Second
	defaultWriteTimeout = 5 * time.Second
)

// Conn is a thread-safe WebSocket JSON-RPC transport connected to the shared
// Codex app-server daemon.
type Conn struct {
	ws      *websocket.Conn
	cleanup func()

	writeMu sync.Mutex
	readMu  sync.Mutex
	closeMu sync.Mutex
	closed  bool
	nextID  atomic.Int64
}

// Dial opens a WebSocket connection to the shared Codex daemon described by info.
func Dial(ctx context.Context, info DaemonInfo, env []string) (*Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	dialCtx, cancel := context.WithTimeout(ctx, defaultDialTimeout)
	defer cancel()

	if runtime.GOOS != "windows" && strings.TrimSpace(info.SocketPath) != "" {
		socketPath := strings.TrimSpace(info.SocketPath)
		dialer := websocket.Dialer{
			HandshakeTimeout: defaultDialTimeout,
			NetDialContext: func(dCtx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(dCtx, "unix", socketPath)
			},
		}
		ws, _, err := dialer.DialContext(dialCtx, "ws://localhost/", http.Header{})
		if err != nil {
			return nil, fmt.Errorf("connect codex daemon unix socket %s: %w", socketPath, err)
		}
		return &Conn{ws: ws}, nil
	}

	return dialViaProxy(dialCtx, info, env)
}

func dialViaProxy(ctx context.Context, info DaemonInfo, env []string) (*Conn, error) {
	binary := strings.TrimSpace(info.BinaryPath)
	if binary == "" {
		binary = "codex"
	}
	args := []string{"app-server", "proxy"}
	if sock := strings.TrimSpace(info.SocketPath); sock != "" {
		args = append(args, "--sock", sock)
	}
	proxyCtx, proxyCancel := context.WithCancel(context.Background())
	cmd := execlaunch.CommandContextWithEnv(proxyCtx, binary, env, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		proxyCancel()
		return nil, fmt.Errorf("open codex proxy stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		proxyCancel()
		return nil, fmt.Errorf("open codex proxy stdout: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		proxyCancel()
		return nil, fmt.Errorf("start codex app-server proxy: %w", err)
	}

	pipeConn := &stdioNetConn{
		reader: stdout,
		writer: stdin,
		cmd:    cmd,
		cancel: proxyCancel,
	}
	dialer := websocket.Dialer{
		HandshakeTimeout: defaultDialTimeout,
		NetDialContext: func(context.Context, string, string) (net.Conn, error) {
			return pipeConn, nil
		},
	}
	handshakeDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = pipeConn.Close()
		case <-handshakeDone:
		}
	}()
	ws, _, err := dialer.DialContext(ctx, "ws://localhost/", http.Header{})
	close(handshakeDone)
	if err != nil {
		_ = pipeConn.Close()
		errText := strings.TrimSpace(stderr.String())
		if errText != "" {
			return nil, fmt.Errorf("codex proxy websocket handshake failed (%s): %w", errText, err)
		}
		return nil, fmt.Errorf("codex proxy websocket handshake failed: %w", err)
	}
	return &Conn{
		ws: ws,
		cleanup: func() {
			_ = pipeConn.Close()
		},
	}, nil
}

// ReadMessage reads a single JSON-RPC frame from the WebSocket connection.
func (c *Conn) ReadMessage() ([]byte, error) {
	if c == nil || c.ws == nil {
		return nil, io.EOF
	}
	c.readMu.Lock()
	defer c.readMu.Unlock()
	for {
		msgType, payload, err := c.ws.ReadMessage()
		if err != nil {
			return nil, err
		}
		if msgType == websocket.TextMessage || msgType == websocket.BinaryMessage {
			return payload, nil
		}
	}
}

// WriteMessage writes a single JSON-RPC payload as a WebSocket text frame.
func (c *Conn) WriteMessage(payload []byte) error {
	if c == nil || c.ws == nil {
		return io.ErrClosedPipe
	}
	trimmed := bytes.TrimRight(payload, "\r\n")
	if len(trimmed) == 0 {
		return nil
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.ws.SetWriteDeadline(time.Now().Add(defaultWriteTimeout))
	return c.ws.WriteMessage(websocket.TextMessage, trimmed)
}

// Close closes the WebSocket connection and cleans up any proxy process.
func (c *Conn) Close() error {
	if c == nil {
		return nil
	}
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		return nil
	}
	c.closed = true
	c.closeMu.Unlock()

	var firstErr error
	if c.ws != nil {
		c.writeMu.Lock()
		_ = c.ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(200*time.Millisecond))
		c.writeMu.Unlock()
		if err := c.ws.Close(); err != nil {
			firstErr = err
		}
	}
	if c.cleanup != nil {
		c.cleanup()
	}
	return firstErr
}

// Initialize performs the Codex app-server initialize/initialized handshake.
func (c *Conn) Initialize(ctx context.Context, clientName, version string) error {
	if strings.TrimSpace(clientName) == "" {
		clientName = "codex-remote-feishu"
	}
	if strings.TrimSpace(version) == "" {
		version = "dev"
	}
	params := map[string]any{
		"clientInfo": map[string]any{
			"name":    clientName,
			"title":   clientName,
			"version": version,
		},
		"capabilities": map[string]any{
			"experimentalApi": true,
		},
	}
	if _, err := c.Call(ctx, "initialize", params); err != nil {
		return fmt.Errorf("codex daemon initialize: %w", err)
	}
	notif, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "initialized",
		"params":  map[string]any{},
	})
	if err != nil {
		return err
	}
	return c.WriteMessage(notif)
}

// Call executes a single synchronous JSON-RPC request on a dedicated short-lived
// control connection, discarding unrelated server notifications while waiting
// for the matching response ID.
func (c *Conn) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if c == nil || c.ws == nil {
		return nil, io.ErrClosedPipe
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultRPCTimeout)
		defer cancel()
	}
	reqID := fmt.Sprintf("cd-%d", c.nextID.Add(1))
	frame, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, err
	}
	if err := c.WriteMessage(frame); err != nil {
		return nil, err
	}

	if deadline, ok := ctx.Deadline(); ok {
		_ = c.ws.SetReadDeadline(deadline)
		defer func() { _ = c.ws.SetReadDeadline(time.Time{}) }()
	}
	callDone := make(chan struct{})
	defer close(callDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = c.Close()
		case <-callDone:
		}
	}()

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, err := c.ReadMessage()
		if err != nil {
			return nil, err
		}
		var env struct {
			ID     any             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		if fmt.Sprint(env.ID) != reqID {
			continue
		}
		if env.Error != nil {
			return nil, fmt.Errorf("%s (code=%d)", env.Error.Message, env.Error.Code)
		}
		return env.Result, nil
	}
}

// LineBridge wraps a Conn into line-delimited io.Reader and io.WriteCloser pipes
// compatible with wrapper.childSession.
type LineBridge struct {
	Stdout io.ReadCloser
	Stdin  io.WriteCloser
	Exited chan struct{}
	WaitCh chan error
}

// NewLineBridge bridges WS frames from conn into newline-delimited JSON lines.
func (c *Conn) NewLineBridge() *LineBridge {
	stdoutR, stdoutW := io.Pipe()
	stdinR, stdinW := io.Pipe()
	exited := make(chan struct{})
	waitCh := make(chan error, 1)

	var finishOnce sync.Once
	finish := func(err error) {
		finishOnce.Do(func() {
			_ = stdoutW.Close()
			_ = stdinR.Close()
			_ = c.Close()
			waitCh <- err
			close(exited)
		})
	}

	// Read from WS -> write newline-terminated JSON frames into stdoutW.
	go func() {
		for {
			payload, err := c.ReadMessage()
			if err != nil {
				finish(err)
				return
			}
			line := append(bytes.TrimRight(payload, "\r\n"), '\n')
			if _, wErr := stdoutW.Write(line); wErr != nil {
				finish(wErr)
				return
			}
		}
	}()

	// Read lines from stdinR -> send as WS text frames.
	// Do not close the underlying WebSocket when stdinR reaches EOF (e.g.
	// during wrapper teardown before cleanupTree runs), so cleanupTree can
	// still send a final thread/unsubscribe frame before closing conn.
	go func() {
		scanner := bufio.NewScanner(stdinR)
		scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}
			if err := c.WriteMessage(line); err != nil {
				finish(err)
				return
			}
		}
		if err := scanner.Err(); err != nil {
			finish(err)
		}
	}()

	return &LineBridge{
		Stdout: stdoutR,
		Stdin:  stdinW,
		Exited: exited,
		WaitCh: waitCh,
	}
}

type stdioNetConn struct {
	reader  io.ReadCloser
	writer  io.WriteCloser
	cmd     *exec.Cmd
	cancel  context.CancelFunc
	closeMu sync.Once
}

func (s *stdioNetConn) Read(p []byte) (int, error)  { return s.reader.Read(p) }
func (s *stdioNetConn) Write(p []byte) (int, error) { return s.writer.Write(p) }
func (s *stdioNetConn) Close() error {
	var err error
	s.closeMu.Do(func() {
		_ = s.writer.Close()
		_ = s.reader.Close()
		if s.cancel != nil {
			s.cancel()
		}
		if s.cmd != nil {
			err = s.cmd.Wait()
		}
	})
	return err
}
func (s *stdioNetConn) LocalAddr() net.Addr                { return dummyAddr("stdio-local") }
func (s *stdioNetConn) RemoteAddr() net.Addr               { return dummyAddr("stdio-remote") }
func (s *stdioNetConn) SetDeadline(t time.Time) error      { return nil }
func (s *stdioNetConn) SetReadDeadline(t time.Time) error  { return nil }
func (s *stdioNetConn) SetWriteDeadline(t time.Time) error { return nil }

type dummyAddr string

func (d dummyAddr) Network() string { return string(d) }
func (d dummyAddr) String() string  { return string(d) }
