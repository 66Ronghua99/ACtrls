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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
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

// jsonrpcConn manages a bidirectional NDJSON JSON-RPC 2.0 connection over a child process's stdio
// or over a detached runtime broker Unix domain socket client.
type jsonrpcConn struct {
	cmd    *exec.Cmd
	pid    int
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser

	brokerClient      *broker.Client
	brokerProcID      string
	brokerBot         bool
	initialIDFloor    int64
	detached          atomic.Bool
	lastSeq           atomic.Uint64
	ackedSeq          atomic.Uint64
	dispatchingSeq    atomic.Uint64
	lastDroppedFrames atomic.Uint64

	ctx    context.Context
	cancel context.CancelFunc

	writeMu sync.Mutex
	nextID  atomic.Int64

	pendingMu        sync.Mutex
	pending          map[int64]*pendingCall
	activeServerReqs map[string]struct{}
	closed           bool

	stderrMu  sync.Mutex
	stderrBuf bytes.Buffer

	handlers rpcHandlers

	reqWG     sync.WaitGroup
	done      chan struct{}
	termOnce  sync.Once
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
		cmd:              cmd,
		pid:              cmd.Process.Pid,
		stdin:            stdin,
		stdout:           stdout,
		stderr:           stderr,
		ctx:              ctx,
		cancel:           cancel,
		pending:          make(map[int64]*pendingCall),
		activeServerReqs: make(map[string]struct{}),
		handlers:         handlers,
		done:             make(chan struct{}),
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

// newBrokerJSONRPCConn creates a jsonrpcConn backed by a detached broker-managed CLI process.
// nextIDFloor initializes the JSON-RPC ID counter so the next NextID() returns nextIDFloor + 1.
func newBrokerJSONRPCConn(
	parentCtx context.Context,
	client *broker.Client,
	procID, initialStderrTail string,
	nextIDFloor int64,
	handlers rpcHandlers,
) *jsonrpcConn {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if nextIDFloor < 0 {
		nextIDFloor = 0
	}
	ctx, cancel := context.WithCancel(parentCtx)
	c := &jsonrpcConn{
		brokerClient:     client,
		brokerProcID:     procID,
		initialIDFloor:   nextIDFloor,
		ctx:              ctx,
		cancel:           cancel,
		pending:          make(map[int64]*pendingCall),
		activeServerReqs: make(map[string]struct{}),
		handlers:         handlers,
		done:             make(chan struct{}),
	}
	if nextIDFloor > 0 {
		c.nextID.Store(nextIDFloor)
	}
	if tail := strings.TrimSpace(initialStderrTail); tail != "" {
		if len(tail) > maxStderrTailSize {
			tail = tail[len(tail)-maxStderrTailSize:]
		}
		c.stderrBuf.WriteString(tail)
	}
	return c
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

func (c *jsonrpcConn) IsBrokerBacked() bool {
	return c != nil && c.brokerClient != nil
}

func (c *jsonrpcConn) IsBotBroker() bool {
	return c != nil && c.brokerBot
}

func unregisterBrokerConn(conn *jsonrpcConn, humanUnreg, botUnreg func(string, *jsonrpcConn)) {
	if conn == nil || !conn.IsBrokerBacked() {
		return
	}
	if conn.IsBotBroker() {
		if botUnreg != nil {
			botUnreg(conn.BrokerProcID(), conn)
		}
		return
	}
	if humanUnreg != nil {
		humanUnreg(conn.BrokerProcID(), conn)
	}
}

func (c *jsonrpcConn) BrokerClient() *broker.Client {
	if c == nil {
		return nil
	}
	return c.brokerClient
}

func (c *jsonrpcConn) BrokerProcID() string {
	if c == nil {
		return ""
	}
	return c.brokerProcID
}

func (c *jsonrpcConn) InitialIDFloor() int64 {
	if c == nil {
		return 0
	}
	return c.initialIDFloor
}

func (c *jsonrpcConn) IsDetached() bool {
	return c != nil && c.detached.Load()
}

func (c *jsonrpcConn) isDone() bool {
	if c == nil {
		return true
	}
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *jsonrpcConn) LastSeq() uint64 {
	if c == nil {
		return 0
	}
	return c.lastSeq.Load()
}

func (c *jsonrpcConn) AckedSeq() uint64 {
	if c == nil {
		return 0
	}
	return c.ackedSeq.Load()
}

func (c *jsonrpcConn) noteAckedSeq(seq uint64) {
	if c == nil || seq == 0 {
		return
	}
	for {
		cur := c.ackedSeq.Load()
		if seq <= cur {
			return
		}
		if c.ackedSeq.CompareAndSwap(cur, seq) {
			return
		}
	}
}

func (c *jsonrpcConn) LastDroppedFrames() uint64 {
	if c == nil {
		return 0
	}
	return c.lastDroppedFrames.Load()
}

func (c *jsonrpcConn) SetLastDroppedFrames(dropped uint64) {
	if c == nil {
		return
	}
	for {
		cur := c.lastDroppedFrames.Load()
		if dropped <= cur {
			return
		}
		if c.lastDroppedFrames.CompareAndSwap(cur, dropped) {
			return
		}
	}
}

func (c *jsonrpcConn) noteSeq(seq uint64) bool {
	if seq == 0 {
		return true
	}
	for {
		cur := c.lastSeq.Load()
		if seq <= cur {
			return false
		}
		if c.lastSeq.CompareAndSwap(cur, seq) {
			return true
		}
	}
}

func (c *jsonrpcConn) NextID() int64 {
	return c.nextID.Add(1)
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

// AppendStderrLine records a stderr line from a broker-hosted process and notifies OnStderrLine.
func (c *jsonrpcConn) AppendStderrLine(line string) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return
	}
	c.stderrMu.Lock()
	if c.stderrBuf.Len() > 0 {
		c.stderrBuf.WriteByte('\n')
	}
	c.stderrBuf.WriteString(trimmed)
	if c.stderrBuf.Len() > maxStderrTailSize {
		excess := c.stderrBuf.Len() - maxStderrTailSize
		c.stderrBuf.Next(excess)
	}
	c.stderrMu.Unlock()

	if !c.detached.Load() && c.handlers.OnStderrLine != nil {
		c.handlers.OnStderrLine(trimmed)
	}
}

// DispatchingSeq returns the broker sequence number of the frame currently being
// synchronously dispatched on this connection, or 0 when idle.
func (c *jsonrpcConn) DispatchingSeq() uint64 {
	return c.dispatchingSeq.Load()
}

// InjectIncomingLine feeds a single JSON-RPC stdout line received from the broker into dispatch.
func (c *jsonrpcConn) InjectIncomingLine(line []byte) {
	c.injectIncomingLine(line, false)
}

// InjectIncomingLineWaitReady feeds a single JSON-RPC stdout line received from the broker into dispatch,
// waiting until any spawned server-request handler signals that its interaction has been registered.
func (c *jsonrpcConn) InjectIncomingLineWaitReady(line []byte) bool {
	return c.injectIncomingLine(line, true)
}

func (c *jsonrpcConn) injectIncomingLine(line []byte, waitReady bool) bool {
	if c.detached.Load() || c.isDone() {
		return false
	}
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return !c.detached.Load() && !c.isDone()
	}
	return c.handleIncomingLine(trimmed, waitReady)
}

// InjectIncomingLineWithSeq deduplicates sequenced broker frames and feeds new frames into dispatch.
// It returns true when the frame was newly accepted and dispatched.
func (c *jsonrpcConn) InjectIncomingLineWithSeq(seq uint64, line []byte) bool {
	return c.injectIncomingLineWithSeq(seq, line, false)
}

// InjectIncomingLineWithSeqWaitReady deduplicates sequenced broker frames, dispatches them,
// and waits for any spawned server-request handler to finish registering its PendingInteraction.
func (c *jsonrpcConn) InjectIncomingLineWithSeqWaitReady(seq uint64, line []byte) bool {
	return c.injectIncomingLineWithSeq(seq, line, true)
}

func (c *jsonrpcConn) injectIncomingLineWithSeq(seq uint64, line []byte, waitReady bool) bool {
	if c.detached.Load() || c.isDone() {
		return false
	}
	if seq > 0 && !c.noteSeq(seq) {
		return false
	}
	if seq > 0 {
		c.dispatchingSeq.Store(seq)
		defer c.dispatchingSeq.Store(0)
	}
	if !c.injectIncomingLine(line, waitReady) {
		return false
	}
	if c.detached.Load() || c.isDone() {
		return false
	}
	if seq > 0 {
		c.noteAckedSeq(seq)
	}
	return true
}

// isPostAttachClientResponse reports whether line is a JSON-RPC response (no method)
// whose numeric integer id is strictly greater than floor.
func isPostAttachClientResponse(line []byte, floor int64) bool {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var hdr struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(trimmed, &hdr) != nil {
		return false
	}
	if strings.TrimSpace(hdr.Method) != "" || !hasNonNullID(hdr.ID) {
		return false
	}
	idRaw := bytes.TrimSpace(hdr.ID)
	if len(idRaw) == 0 || idRaw[0] == '"' {
		return false
	}
	id, err := strconv.ParseInt(string(idRaw), 10, 64)
	if err != nil {
		return false
	}
	return id > floor
}

// RegisterPendingCall pre-registers a waiter for a JSON-RPC response matching id (used on re-attach).
func (c *jsonrpcConn) RegisterPendingCall(id int64) (<-chan rpcEnvelope, func()) {
	pc := &pendingCall{ch: make(chan rpcEnvelope, 1)}
	c.pendingMu.Lock()
	if c.closed {
		c.pendingMu.Unlock()
		close(pc.ch)
		return pc.ch, func() {}
	}
	c.pending[id] = pc
	c.pendingMu.Unlock()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			c.pendingMu.Lock()
			if cur, ok := c.pending[id]; ok && cur == pc {
				delete(c.pending, id)
			}
			c.pendingMu.Unlock()
		})
	}
	return pc.ch, cleanup
}

// TriggerRemoteExit transitions a broker-backed connection into exited state and fires OnExit.
func (c *jsonrpcConn) TriggerRemoteExit(err error) {
	if c.detached.Load() {
		return
	}
	if err == nil {
		err = io.EOF
	}
	c.finishRemote(err, true)
}

// Detach stops local goroutines and closes c.done WITHOUT killing the remote CLI process
// and WITHOUT firing OnExit as a crash.
func (c *jsonrpcConn) Detach() {
	c.detached.Store(true)
	c.finishRemote(nil, false)
}

func (c *jsonrpcConn) finishRemote(err error, emitExit bool) {
	ran := false
	c.termOnce.Do(func() {
		ran = true
		if err != nil {
			c.exitMu.Lock()
			c.exitErr = err
			c.exitMu.Unlock()
		}
		c.cancel()
		c.failAllPending()
		c.reqWG.Wait()
		close(c.done)
	})
	if ran && emitExit && !c.detached.Load() && c.handlers.OnExit != nil {
		c.handlers.OnExit(c, err)
	}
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
				c.handleIncomingLine(trimmed, false)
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

	c.finishRemote(finalErr, true)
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

func canonicalJSONID(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			if norm, err := json.Marshal(s); err == nil {
				return string(norm)
			}
		}
	}
	if trimmed[0] != '"' {
		if n, err := strconv.ParseInt(string(trimmed), 10, 64); err == nil {
			return strconv.FormatInt(n, 10)
		}
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, trimmed); err == nil {
		return compacted.String()
	}
	return string(trimmed)
}

func (c *jsonrpcConn) handleIncomingLine(line []byte, waitReady bool) bool {
	if c.detached.Load() || c.isDone() {
		return false
	}
	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return !c.detached.Load() && !c.isDone()
	}

	hasID := hasNonNullID(env.ID)
	hasMethod := strings.TrimSpace(env.Method) != ""

	switch {
	case hasMethod && hasID:
		// Server-initiated request: run asynchronously so blocking approvals never stall stdout reads.
		reqID := append(json.RawMessage(nil), env.ID...)
		reqKey := canonicalJSONID(reqID)
		method := env.Method
		params := append(json.RawMessage(nil), env.Params...)
		c.pendingMu.Lock()
		if c.closed || c.detached.Load() {
			c.pendingMu.Unlock()
			return false
		}
		if reqKey != "" {
			if _, dup := c.activeServerReqs[reqKey]; dup {
				c.pendingMu.Unlock()
				return true
			}
			c.activeServerReqs[reqKey] = struct{}{}
		}
		c.reqWG.Add(1)
		c.pendingMu.Unlock()

		var readyCh chan struct{}
		var markReady func()
		if waitReady {
			readyCh = make(chan struct{})
			var readyOnce sync.Once
			markReady = func() {
				readyOnce.Do(func() {
					close(readyCh)
				})
			}
		}

		go func() {
			defer func() {
				if markReady != nil {
					markReady()
				}
				if reqKey != "" {
					c.pendingMu.Lock()
					delete(c.activeServerReqs, reqKey)
					c.pendingMu.Unlock()
				}
				c.reqWG.Done()
			}()
			c.handleServerRequest(reqID, method, params, markReady)
		}()
		if waitReady {
			select {
			case <-readyCh:
			case <-c.done:
			}
		}
		return !c.detached.Load()

	case hasMethod && !hasID:
		// Notification.
		if c.detached.Load() {
			return false
		}
		if c.handlers.OnNotification != nil {
			c.handlers.OnNotification(env.Method, env.Params)
		}
		return !c.detached.Load() && !c.isDone()

	case !hasMethod && hasID:
		// Response to an earlier client Call.
		var id int64
		if err := json.Unmarshal(env.ID, &id); err != nil {
			return !c.detached.Load() && !c.isDone()
		}
		c.pendingMu.Lock()
		if c.closed || c.detached.Load() {
			c.pendingMu.Unlock()
			return false
		}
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
		return !c.detached.Load() && !c.isDone()
	}
	return !c.detached.Load() && !c.isDone()
}

type serverRequestIDContextKey struct{}

func withServerRequestID(ctx context.Context, rawID json.RawMessage) context.Context {
	if len(rawID) == 0 {
		return ctx
	}
	cp := append(json.RawMessage(nil), rawID...)
	return context.WithValue(ctx, serverRequestIDContextKey{}, cp)
}

func serverRequestIDFromContext(ctx context.Context) json.RawMessage {
	if ctx == nil {
		return nil
	}
	raw, _ := ctx.Value(serverRequestIDContextKey{}).(json.RawMessage)
	if len(raw) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

type serverRequestReadyContextKey struct{}

func withServerRequestReady(ctx context.Context, ready func()) context.Context {
	if ready == nil {
		return ctx
	}
	return context.WithValue(ctx, serverRequestReadyContextKey{}, ready)
}

func signalServerRequestReady(ctx context.Context) {
	if ctx == nil {
		return
	}
	if ready, ok := ctx.Value(serverRequestReadyContextKey{}).(func()); ok && ready != nil {
		ready()
	}
}

func (c *jsonrpcConn) handleServerRequest(rawID json.RawMessage, method string, params json.RawMessage, markReady func()) {
	if c.detached.Load() {
		return
	}
	if c.handlers.OnRequest == nil {
		_ = c.writeErrorResponse(rawID, -32601, "method not found: "+method)
		return
	}
	reqCtx := withServerRequestReady(withServerRequestID(c.ctx, rawID), markReady)
	res, err := c.handlers.OnRequest(reqCtx, method, params)
	if c.detached.Load() {
		return
	}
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
	if c.detached.Load() {
		return fmt.Errorf("jsonrpc connection detached")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if c.brokerClient != nil {
		select {
		case <-c.done:
			return fmt.Errorf("jsonrpc connection closed")
		default:
		}
		return c.brokerClient.SendStdin(c.brokerProcID, b)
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
	return c.CallWithID(ctx, c.NextID(), method, params, out)
}

// sendRequestWithID registers a pending call for id and synchronously writes the JSON-RPC
// request line, returning the response channel and cleanup callback.
func (c *jsonrpcConn) sendRequestWithID(id int64, method string, params any) (<-chan rpcEnvelope, func(), error) {
	pc := &pendingCall{ch: make(chan rpcEnvelope, 1)}

	c.pendingMu.Lock()
	if c.closed {
		c.pendingMu.Unlock()
		return nil, nil, fmt.Errorf("jsonrpc connection closed")
	}
	c.pending[id] = pc
	c.pendingMu.Unlock()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			c.pendingMu.Lock()
			if cur, ok := c.pending[id]; ok && cur == pc {
				delete(c.pending, id)
			}
			c.pendingMu.Unlock()
		})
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
		return nil, nil, fmt.Errorf("write %s: %w", method, err)
	}
	return pc.ch, cleanup, nil
}

// CallWithID sends a JSON-RPC request using an explicit caller-allocated id and waits for the matching response.
func (c *jsonrpcConn) CallWithID(ctx context.Context, id int64, method string, params any, out any) error {
	ch, cleanup, err := c.sendRequestWithID(id, method, params)
	if err != nil {
		return err
	}
	return c.waitResponse(ctx, method, ch, cleanup, out)
}

func (c *jsonrpcConn) waitResponse(ctx context.Context, method string, ch <-chan rpcEnvelope, cleanup func(), out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case env, ok := <-ch:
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

// Close terminates the child process group gracefully (stdin close -> SIGINT -> SIGTERM -> SIGKILL),
// or asks the detached runtime broker to kill the managed process when broker-backed.
func (c *jsonrpcConn) Close(ctx context.Context) error {
	if c.brokerClient != nil {
		if c.detached.Load() {
			return nil
		}
		select {
		case <-c.done:
			return nil
		default:
		}
		var killErr error
		c.closeOnce.Do(func() {
			c.cancel()
			killCtx := ctx
			var cancel context.CancelFunc
			if killCtx == nil {
				killCtx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
			} else if _, hasDeadline := killCtx.Deadline(); !hasDeadline {
				killCtx, cancel = context.WithTimeout(killCtx, 5*time.Second)
				defer cancel()
			}
			killErr = c.brokerClient.KillProc(killCtx, c.brokerProcID)
			c.finishRemote(io.EOF, true)
		})
		return killErr
	}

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
