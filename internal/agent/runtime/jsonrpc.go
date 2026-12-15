package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	maxRPCLineBytes   = 16 * 1024 * 1024
	maxStderrTailSize = 4096
)

// RPCMethodNotFoundError causes jsonrpcConn to reply with standard JSON-RPC -32601.
var ErrRPCMethodNotFound = errors.New("method not found")

// JSONRPCError represents a JSON-RPC 2.0 error object.
type JSONRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *JSONRPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

// ServerRequestHandler handles an incoming server-initiated JSON-RPC request.
// It runs in its own goroutine so it may block awaiting user input without stalling reads.
type ServerRequestHandler func(ctx context.Context, method string, params json.RawMessage) (any, error)

// NotificationHandler handles an incoming JSON-RPC notification (no id).
type NotificationHandler func(method string, params json.RawMessage)

type rpcHandlers struct {
	OnRequest      ServerRequestHandler
	OnNotification NotificationHandler
	OnStderrLine   func(line string)
	OnExit         func(conn *jsonrpcConn, err error)
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *JSONRPCError   `json:"error,omitempty"`
}

type pendingCall struct {
	ch chan rpcEnvelope
}

// jsonrpcConn manages a bidirectional NDJSON JSON-RPC 2.0 connection over a child process's stdio.
type jsonrpcConn struct {
	cmd    *exec.Cmd
	pid    int
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser

	ctx    context.Context
	cancel context.CancelFunc

	writeMu sync.Mutex
	nextID  atomic.Int64

	pendingMu sync.Mutex
	pending   map[int64]*pendingCall
	closed    bool

	stderrMu  sync.Mutex
	stderrBuf bytes.Buffer

	handlers rpcHandlers

	reqWG     sync.WaitGroup
	done      chan struct{}
	exitMu    sync.Mutex
	exitErr   error
	closeOnce sync.Once
}

func startJSONRPCProcess(
	parentCtx context.Context,
	bin string,
	args []string,
	dir string,
	env []string,
	handlers rpcHandlers,
) (*jsonrpcConn, error) {
	if strings.TrimSpace(bin) == "" {
		return nil, fmt.Errorf("binary path is required")
	}
	ctx, cancel := context.WithCancel(parentCtx)
	cmd := exec.Command(bin, args...)
	if strings.TrimSpace(dir) != "" {
		cmd.Dir = dir
	}
	if len(env) > 0 {
		cmd.Env = mergeEnv(os.Environ(), env)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cancel()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		cancel()
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		cancel()
		return nil, fmt.Errorf("start %s: %w", bin, err)
	}

	c := &jsonrpcConn{
		cmd:      cmd,
		pid:      cmd.Process.Pid,
		stdin:    stdin,
		stdout:   stdout,
		stderr:   stderr,
		ctx:      ctx,
		cancel:   cancel,
		pending:  make(map[int64]*pendingCall),
		handlers: handlers,
		done:     make(chan struct{}),
	}

	go c.readStderrLoop()
	go c.readStdoutLoop()

	// Watch parentCtx cancellation to tear down child process cleanly.
	go func() {
		select {
		case <-parentCtx.Done():
			_ = c.Close(context.Background())
		case <-c.done:
		}
	}()

	return c, nil
}

// mergeEnv merges override KEY=VALUE entries onto base, replacing any existing
// entries with the exact same key so child processes never receive duplicate
// environment variable keys (while keeping distinct-case keys like HTTP_PROXY
// and http_proxy intact).
func mergeEnv(base, overrides []string) []string {
	result := make([]string, 0, len(base)+len(overrides))
	indexByKey := make(map[string]int, len(base)+len(overrides))
	apply := func(entries []string) {
		for _, kv := range entries {
			idx := strings.IndexByte(kv, '=')
			if idx <= 0 {
				continue
			}
			key := kv[:idx]
			if pos, exists := indexByKey[key]; exists {
				result[pos] = kv
			} else {
				indexByKey[key] = len(result)
				result = append(result, kv)
			}
		}
	}
	apply(base)
	apply(overrides)
	return result
}

func (c *jsonrpcConn) Done() <-chan struct{} {
	return c.done
}

func (c *jsonrpcConn) Err() error {
	c.exitMu.Lock()
	defer c.exitMu.Unlock()
	return c.exitErr
}

func (c *jsonrpcConn) StderrTail() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	return strings.TrimSpace(c.stderrBuf.String())
}

func (c *jsonrpcConn) readStderrLoop() {
	const maxStderrLineBytes = 2048
	buf := make([]byte, 4096)
	var lineBuf []byte
	emitLine := func() {
		if c.handlers.OnStderrLine == nil || len(lineBuf) == 0 {
			lineBuf = lineBuf[:0]
			return
		}
		line := strings.TrimSpace(string(lineBuf))
		lineBuf = lineBuf[:0]
		if line != "" {
			c.handlers.OnStderrLine(line)
		}
	}
	for {
		n, err := c.stderr.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			c.stderrMu.Lock()
			c.stderrBuf.Write(chunk)
			if c.stderrBuf.Len() > maxStderrTailSize {
				excess := c.stderrBuf.Len() - maxStderrTailSize
				c.stderrBuf.Next(excess)
			}
			c.stderrMu.Unlock()

			if c.handlers.OnStderrLine != nil {
				for _, b := range chunk {
					if b == '\n' || b == '\r' {
						emitLine()
						continue
					}
					if len(lineBuf) < maxStderrLineBytes {
						lineBuf = append(lineBuf, b)
					}
				}
			}
		}
		if err != nil {
			emitLine()
			return
		}
	}
}

func (c *jsonrpcConn) readStdoutLoop() {
	reader := bufio.NewReaderSize(c.stdout, 64*1024)
	var readErr error
	for {
		line, oversized, err := readLineLimited(reader, maxRPCLineBytes)
		if !oversized && len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && trimmed[0] == '{' {
				c.handleIncomingLine(trimmed)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
	}

	waitErr := c.cmd.Wait()
	finalErr := waitErr
	if finalErr == nil {
		finalErr = readErr
	}
	if finalErr == nil {
		finalErr = io.EOF
	}

	c.exitMu.Lock()
	c.exitErr = finalErr
	c.exitMu.Unlock()

	c.cancel()
	c.failAllPending()
	c.reqWG.Wait()
	close(c.done)

	if c.handlers.OnExit != nil {
		c.handlers.OnExit(c, finalErr)
	}
}

func readLineLimited(r *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var buf []byte
	oversized := false
	for {
		frag, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if !oversized {
				if len(buf)+len(frag) > maxBytes {
					oversized = true
					buf = nil
				} else {
					buf = append(buf, frag...)
				}
			}
			continue
		}
		if !oversized && len(frag) > 0 {
			if len(buf)+len(frag) > maxBytes {
				oversized = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if err != nil {
			return buf, oversized, err
		}
		return buf, oversized, nil
	}
}

func hasNonNullID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func (c *jsonrpcConn) handleIncomingLine(line []byte) {
	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return
	}

	hasID := hasNonNullID(env.ID)
	hasMethod := strings.TrimSpace(env.Method) != ""

	switch {
	case hasMethod && hasID:
		// Server-initiated request: run asynchronously so blocking approvals never stall stdout reads.
		reqID := append(json.RawMessage(nil), env.ID...)
		method := env.Method
		params := append(json.RawMessage(nil), env.Params...)
		c.reqWG.Add(1)
		go func() {
			defer c.reqWG.Done()
			c.handleServerRequest(reqID, method, params)
		}()

	case hasMethod && !hasID:
		// Notification.
		if c.handlers.OnNotification != nil {
			c.handlers.OnNotification(env.Method, env.Params)
		}

	case !hasMethod && hasID:
		// Response to an earlier client Call.
		var id int64
		if err := json.Unmarshal(env.ID, &id); err != nil {
			return
		}
		c.pendingMu.Lock()
		pc, ok := c.pending[id]
		if ok {
			delete(c.pending, id)
		}
		c.pendingMu.Unlock()
		if ok {
			select {
			case pc.ch <- env:
			default:
			}
		}
	}
}

func (c *jsonrpcConn) handleServerRequest(rawID json.RawMessage, method string, params json.RawMessage) {
	if c.handlers.OnRequest == nil {
		_ = c.writeErrorResponse(rawID, -32601, "method not found: "+method)
		return
	}
	res, err := c.handlers.OnRequest(c.ctx, method, params)
	if err != nil {
		if errors.Is(err, ErrRPCMethodNotFound) {
			_ = c.writeErrorResponse(rawID, -32601, "method not found: "+method)
			return
		}
		var rpcErr *JSONRPCError
		if errors.As(err, &rpcErr) {
			_ = c.writeErrorResponse(rawID, rpcErr.Code, rpcErr.Message)
			return
		}
		_ = c.writeErrorResponse(rawID, -32000, err.Error())
		return
	}
	_ = c.writeResultResponse(rawID, res)
}

func (c *jsonrpcConn) writeResultResponse(rawID json.RawMessage, result any) error {
	if result == nil {
		result = map[string]any{}
	}
	resBytes, err := json.Marshal(result)
	if err != nil {
		return err
	}
	frame := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
	}{
		JSONRPC: "2.0",
		ID:      rawID,
		Result:  resBytes,
	}
	return c.writeJSONLine(frame)
}

func (c *jsonrpcConn) writeErrorResponse(rawID json.RawMessage, code int, msg string) error {
	frame := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   JSONRPCError    `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      rawID,
		Error:   JSONRPCError{Code: code, Message: msg},
	}
	return c.writeJSONLine(frame)
}

func (c *jsonrpcConn) writeJSONLine(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.stdin.Write(b); err != nil {
		return err
	}
	return nil
}

// Call sends a JSON-RPC request and waits for the matching response or ctx cancellation.
func (c *jsonrpcConn) Call(ctx context.Context, method string, params any, out any) error {
	id := c.nextID.Add(1)
	pc := &pendingCall{ch: make(chan rpcEnvelope, 1)}

	c.pendingMu.Lock()
	if c.closed {
		c.pendingMu.Unlock()
		return fmt.Errorf("jsonrpc connection closed")
	}
	c.pending[id] = pc
	c.pendingMu.Unlock()

	cleanup := func() {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
	}

	req := struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int64  `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params,omitempty"`
	}{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}
	if err := c.writeJSONLine(req); err != nil {
		cleanup()
		return fmt.Errorf("write %s: %w", method, err)
	}

	select {
	case env, ok := <-pc.ch:
		if !ok {
			if tail := c.StderrTail(); tail != "" {
				return fmt.Errorf("%s failed: process exited (%s)", method, tail)
			}
			return fmt.Errorf("%s failed: process exited", method)
		}
		if env.Error != nil {
			return env.Error
		}
		if out != nil && len(env.Result) > 0 && !bytes.Equal(bytes.TrimSpace(env.Result), []byte("null")) {
			if err := json.Unmarshal(env.Result, out); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		cleanup()
		return ctx.Err()
	case <-c.done:
		cleanup()
		if tail := c.StderrTail(); tail != "" {
			return fmt.Errorf("%s failed: process exited (%s)", method, tail)
		}
		return fmt.Errorf("%s failed: process exited", method)
	}
}

// Notify sends a fire-and-forget JSON-RPC notification (without id).
func (c *jsonrpcConn) Notify(method string, params any) error {
	msg := struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  any    `json:"params,omitempty"`
	}{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	return c.writeJSONLine(msg)
}

func (c *jsonrpcConn) failAllPending() {
	c.pendingMu.Lock()
	c.closed = true
	for id, pc := range c.pending {
		close(pc.ch)
		delete(c.pending, id)
	}
	c.pendingMu.Unlock()
}

// Close terminates the child process group gracefully (stdin close -> SIGINT -> SIGTERM -> SIGKILL).
func (c *jsonrpcConn) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		c.cancel()
		c.writeMu.Lock()
		_ = c.stdin.Close()
		c.writeMu.Unlock()

		waitGrace := func(d time.Duration) bool {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-c.done:
				return true
			case <-timer.C:
				return false
			}
		}

		if waitGrace(800 * time.Millisecond) {
			return
		}
		if c.pid > 0 {
			_ = syscall.Kill(-c.pid, syscall.SIGINT)
		}
		if waitGrace(1500 * time.Millisecond) {
			return
		}
		if c.pid > 0 {
			_ = syscall.Kill(-c.pid, syscall.SIGTERM)
		}
		if waitGrace(1500 * time.Millisecond) {
			return
		}
		if c.pid > 0 {
			_ = syscall.Kill(-c.pid, syscall.SIGKILL)
		}
		killTimer := time.NewTimer(2 * time.Second)
		defer killTimer.Stop()
		select {
		case <-c.done:
		case <-ctx.Done():
		case <-killTimer.C:
		}
	})
	return nil
}
