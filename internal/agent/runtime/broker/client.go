package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
)

const (
	ackFlushInterval     = 50 * time.Millisecond
	ackFlushBatchCount   = 32
	closeAckFlushTimeout = 200 * time.Millisecond
	defaultSpawnWait     = 10 * time.Second
)

// Client is a multiplexed Unix domain socket client connected to a runtime broker Server.
type Client struct {
	conn     net.Conn
	handlers ClientHandlers

	binaryVersion string
	binaryCommit  string
	capabilities  map[string]struct{}

	writeMu sync.Mutex
	nextReq atomic.Uint64

	pendingMu sync.Mutex
	pending   map[uint64]chan wireMessage
	closed    bool

	ackMu        sync.Mutex
	pendingAcks  map[string]uint64
	unackedCount int
	ackWakeCh    chan struct{}
	ackStopCh    chan struct{}
	ackDoneCh    chan struct{}

	done           chan struct{}
	closedByClient atomic.Bool
	closeOnce      sync.Once
	connCloseOnce  sync.Once
	disconnectOnce sync.Once
}

// IsUnavailableErr reports whether err indicates that no runtime broker is currently listening.
func IsUnavailableErr(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}

// QueryStatus connects to a running broker in read-only mode (without displacing
// the active controller connection or draining exited tombstones) and returns a
// point-in-time BrokerStatus snapshot.
func QueryStatus(ctx context.Context, sockPath string) (*BrokerStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sockPath = strings.TrimSpace(sockPath)
	if sockPath == "" {
		return nil, fmt.Errorf("broker socket path is required")
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(helloReadTimeout))
	}

	helloRaw, err := json.Marshal(helloPayload{
		ProtocolVersion: ProtocolVersion,
		ClientPID:       os.Getpid(),
		ReadOnly:        true,
	})
	if err != nil {
		return nil, err
	}
	if err := writeWireFrame(conn, wireMessage{
		Type:    msgTypeHello,
		ReqID:   1,
		Payload: helloRaw,
	}); err != nil {
		return nil, fmt.Errorf("broker status hello write: %w", err)
	}

	resp, err := readWireFrame(conn)
	if err != nil {
		return nil, fmt.Errorf("broker status read: %w", err)
	}
	if resp.Type != msgTypeResp || resp.ReqID != 1 {
		return nil, fmt.Errorf("unexpected broker status frame type=%q req_id=%d", resp.Type, resp.ReqID)
	}
	if resp.Error != "" {
		return nil, fmt.Errorf("broker status rejected: %s", resp.Error)
	}

	var status BrokerStatus
	if err := json.Unmarshal(resp.Payload, &status); err != nil {
		return nil, fmt.Errorf("decode broker status: %w", err)
	}
	return &status, nil
}

// Dial connects to an existing runtime broker over sockPath, completes the
// hello/welcome handshake, and starts asynchronous event dispatch and ack batching.
func Dial(ctx context.Context, sockPath string, handlers ClientHandlers) (*Client, *WelcomePayload, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sockPath = strings.TrimSpace(sockPath)
	if sockPath == "" {
		return nil, nil, fmt.Errorf("broker socket path is required")
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, nil, err
	}

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(helloReadTimeout))
	}

	helloRaw, err := json.Marshal(helloPayload{
		ProtocolVersion: ProtocolVersion,
		ClientPID:       os.Getpid(),
	})
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	if err := writeWireFrame(conn, wireMessage{
		Type:    msgTypeHello,
		ReqID:   1,
		Payload: helloRaw,
	}); err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("broker hello write: %w", err)
	}

	resp, err := readWireFrame(conn)
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("broker welcome read: %w", err)
	}
	_ = conn.SetDeadline(time.Time{})

	if resp.Type != msgTypeResp || resp.ReqID != 1 {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("unexpected broker handshake frame type=%q req_id=%d", resp.Type, resp.ReqID)
	}
	if resp.Error != "" {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("broker hello rejected: %s", resp.Error)
	}

	var welcome WelcomePayload
	if err := json.Unmarshal(resp.Payload, &welcome); err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("decode broker welcome: %w", err)
	}

	caps := make(map[string]struct{}, len(welcome.Capabilities))
	for _, capName := range welcome.Capabilities {
		if trimmed := strings.TrimSpace(capName); trimmed != "" {
			caps[trimmed] = struct{}{}
		}
	}
	c := &Client{
		conn:          conn,
		handlers:      handlers,
		binaryVersion: welcome.BinaryVersion,
		binaryCommit:  welcome.BinaryCommit,
		capabilities:  caps,
		pending:       make(map[uint64]chan wireMessage),
		pendingAcks:   make(map[string]uint64),
		ackWakeCh:     make(chan struct{}, 1),
		ackStopCh:     make(chan struct{}),
		ackDoneCh:     make(chan struct{}),
		done:          make(chan struct{}),
	}
	c.nextReq.Store(1)

	go c.ackLoop()
	go c.readLoop()

	return c, &welcome, nil
}

// HasCapability reports whether the connected broker advertised capability cap
// in its WelcomePayload handshake.
func (c *Client) HasCapability(cap string) bool {
	if c == nil || cap == "" {
		return false
	}
	_, ok := c.capabilities[cap]
	return ok
}

// BinaryVersion returns the connected broker's advertised binary version.
func (c *Client) BinaryVersion() string {
	if c == nil {
		return ""
	}
	return c.binaryVersion
}

// BinaryCommit returns the connected broker's advertised binary commit.
func (c *Client) BinaryCommit() string {
	if c == nil {
		return ""
	}
	return c.binaryCommit
}

// IsStale reports whether the connected broker is running an older binary that
// lacks current capabilities or mismatches the current agent-server build.
func (c *Client) IsStale(curVersion, curCommit string) bool {
	if c == nil {
		return false
	}
	return isStaleBrokerIdentity(c.binaryVersion, c.binaryCommit, c.HasCapability, curVersion, curCommit)
}

// WaitUnavailable polls sockPath until the broker stops accepting connections
// or timeout/ctx expires, returning true once the socket is unavailable.
func WaitUnavailable(ctx context.Context, sockPath string, timeout time.Duration) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	backoff := 15 * time.Millisecond
	for {
		probeCtx, probeCancel := context.WithTimeout(waitCtx, 200*time.Millisecond)
		_, err := QueryStatus(probeCtx, sockPath)
		probeCancel()
		if err != nil && IsUnavailableErr(err) {
			return true
		}
		timer := time.NewTimer(backoff)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		if backoff < 100*time.Millisecond {
			backoff += 15 * time.Millisecond
		}
	}
}

// DialOrSpawn connects to a running broker if present, or atomically spawns a
// detached `<Executable> runtime-broker --config-dir <ConfigDir>` process
// serialized via LockPath and dials it once ready.
func DialOrSpawn(ctx context.Context, spawnOpts SpawnOptions, handlers ClientHandlers) (*Client, *WelcomePayload, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfgDir := strings.TrimSpace(spawnOpts.ConfigDir)
	if cfgDir == "" {
		cfgDir = config.DefaultConfigDir()
	}
	sockPath := strings.TrimSpace(spawnOpts.SocketPath)
	if sockPath == "" {
		if spawnOpts.BotMode {
			sockPath = DefaultBotSocketPath(cfgDir)
		} else {
			sockPath = DefaultSocketPath(cfgDir)
		}
	}
	lockPath := strings.TrimSpace(spawnOpts.LockPath)
	if lockPath == "" {
		if spawnOpts.BotMode {
			lockPath = DefaultBotLockPath(cfgDir)
		} else {
			lockPath = DefaultLockPath(cfgDir)
		}
	}
	botMode := spawnOpts.BotMode || filepath.Clean(sockPath) == filepath.Clean(DefaultBotSocketPath(cfgDir))

	// Fast path: broker is already running.
	if client, welcome, err := Dial(ctx, sockPath, handlers); err == nil {
		return client, welcome, nil
	}

	exe := strings.TrimSpace(spawnOpts.Executable)
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return nil, nil, fmt.Errorf("resolve current executable: %w", err)
		}
	}

	if err := ensureDir0700(filepath.Dir(lockPath)); err != nil {
		return nil, nil, fmt.Errorf("prepare broker lock dir: %w", err)
	}

	// Serialize concurrent DialOrSpawn callers using a dedicated spawn lock so we
	// never block the spawned broker from acquiring LockPath itself.
	spawnLockPath := lockPath + ".spawn"
	spawnLock, err := acquireExclusiveLockCtx(ctx, spawnLockPath)
	if err != nil {
		return nil, nil, fmt.Errorf("acquire broker spawn lock: %w", err)
	}
	defer func() {
		_ = funlock(spawnLock)
		_ = spawnLock.Close()
	}()

	// Re-check after acquiring spawn lock in case another caller just started it.
	if client, welcome, err := Dial(ctx, sockPath, handlers); err == nil {
		return client, welcome, nil
	}

	// Check whether a broker already holds LockPath and is still binding the socket.
	brokerAlreadyStarting := false
	if probe, err := acquireExclusiveLockFile(lockPath, false); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			brokerAlreadyStarting = true
		} else {
			return nil, nil, fmt.Errorf("probe broker lock %s: %w", lockPath, err)
		}
	} else {
		_ = funlock(probe)
		_ = probe.Close()
	}

	logName := "runtime-broker.log"
	if botMode {
		logName = "runtime-broker-bot.log"
	}
	logPath := filepath.Join(cfgDir, "logs", logName)
	if !brokerAlreadyStarting {
		if err := spawnDetachedBroker(exe, cfgDir, sockPath, lockPath, logPath, botMode); err != nil {
			return nil, nil, err
		}
	}

	waitCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		waitCtx, cancel = context.WithTimeout(ctx, defaultSpawnWait)
		defer cancel()
	}

	backoff := 25 * time.Millisecond
	var lastErr error
	for {
		client, welcome, err := Dial(waitCtx, sockPath, handlers)
		if err == nil {
			return client, welcome, nil
		}
		lastErr = err

		timer := time.NewTimer(backoff)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			return nil, nil, fmt.Errorf("timed out waiting for runtime-broker (%s): %w (last dial error: %v)", logPath, waitCtx.Err(), lastErr)
		case <-timer.C:
		}
		if backoff < 150*time.Millisecond {
			backoff += 25 * time.Millisecond
		}
	}
}

func acquireExclusiveLockCtx(ctx context.Context, path string) (*os.File, error) {
	for {
		f, err := acquireExclusiveLockFile(path, false)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return nil, err
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func spawnDetachedBroker(exe, cfgDir, sockPath, lockPath, logPath string, botMode bool) error {
	if err := ensureDir0700(filepath.Dir(logPath)); err != nil {
		return fmt.Errorf("prepare broker log dir: %w", err)
	}
	logFile, err := openNoFollow0600(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND)
	if err != nil {
		return fmt.Errorf("open broker log file %s: %w", logPath, err)
	}

	cmd := exec.Command(exe, "runtime-broker", "--config-dir", cfgDir)
	var envOverrides []string
	if botMode {
		runSock := DefaultRunSocketPath(cfgDir)
		envOverrides = append(envOverrides,
			envBrokerRole+"=bot",
			"HYDRA_SOCK="+runSock,
			"ACTRL_SOCK="+runSock,
		)
	} else {
		envOverrides = append(envOverrides, envBrokerRole+"=human")
	}
	defaultSock := DefaultSocketPath(cfgDir)
	defaultLock := DefaultLockPath(cfgDir)
	if botMode {
		defaultSock = DefaultBotSocketPath(cfgDir)
		defaultLock = DefaultBotLockPath(cfgDir)
	}
	if filepath.Clean(sockPath) != filepath.Clean(defaultSock) {
		envOverrides = append(envOverrides, envBrokerSocket+"="+sockPath)
	} else {
		envOverrides = append(envOverrides, envBrokerSocket+"=")
	}
	if filepath.Clean(lockPath) != filepath.Clean(defaultLock) {
		envOverrides = append(envOverrides, envBrokerLock+"="+lockPath)
	} else {
		envOverrides = append(envOverrides, envBrokerLock+"=")
	}
	cmd.Env = mergeEnv(os.Environ(), envOverrides)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	startErr := cmd.Start()
	_ = logFile.Close()
	if startErr != nil {
		return fmt.Errorf("spawn runtime-broker %s: %w", exe, startErr)
	}
	// Reap the detached child asynchronously if it exits while this parent is still
	// alive so it never becomes a <defunct> zombie; if this parent exits first,
	// Setsid detaches the broker and the OS reparents it to init/PID 1.
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}

// EnsureProc ensures a broker-managed CLI process matching req is running.
func (c *Client) EnsureProc(ctx context.Context, req EnsureProcRequest) (*ProcSnapshot, error) {
	var snap ProcSnapshot
	if err := c.call(ctx, msgTypeProcEnsure, req, &snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

// SetInitResult caches the JSON-RPC initialize result on the broker for reconnects.
func (c *Client) SetInitResult(procID string, initResult json.RawMessage) error {
	trimmed := bytes.TrimSpace(initResult)
	if len(trimmed) > 0 && !json.Valid(trimmed) {
		return fmt.Errorf("initResult must be valid JSON")
	}
	return c.sendOneWay(msgTypeProcSetInit, setInitResultPayload{
		ProcID:     procID,
		InitResult: cloneRaw(trimmed),
	})
}

// SendStdin forwards a single JSON-RPC line to the managed child process's stdin.
func (c *Client) SendStdin(procID string, line []byte) error {
	trimmed := bytes.TrimRight(line, "\r\n")
	payload := stdinPayload{ProcID: procID}
	if len(trimmed) > 0 && json.Valid(trimmed) {
		payload.Line = cloneRaw(trimmed)
	} else {
		payload.RawLine = append([]byte(nil), trimmed...)
	}
	return c.sendOneWay(msgTypeProcStdin, payload)
}

// Replay requests buffered stdout frames after afterSeq and all unanswered server requests.
func (c *Client) Replay(ctx context.Context, procID string, afterSeq uint64) (*ReplayResult, error) {
	var res ReplayResult
	if err := c.call(ctx, msgTypeProcReplay, replayRequestPayload{
		ProcID:   procID,
		AfterSeq: afterSeq,
	}, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// Ack immediately acknowledges all buffered frames up to seq for procID.
func (c *Client) Ack(procID string, seq uint64) error {
	if seq == 0 {
		return nil
	}
	c.ackMu.Lock()
	if cur, ok := c.pendingAcks[procID]; ok && cur <= seq {
		delete(c.pendingAcks, procID)
	}
	c.ackMu.Unlock()

	return c.sendOneWay(msgTypeProcAck, ackPayload{
		ProcID: procID,
		Seq:    seq,
	})
}

// UpsertSession records or updates session metadata on the broker for reconnect recovery.
func (c *Client) UpsertSession(procID, sessionID string, meta json.RawMessage) error {
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("session_id is required")
	}
	trimmed := bytes.TrimSpace(meta)
	if len(trimmed) == 0 {
		trimmed = json.RawMessage("{}")
	}
	if !json.Valid(trimmed) {
		return fmt.Errorf("session meta must be valid JSON")
	}
	return c.sendOneWay(msgTypeProcUpsertSess, upsertSessionPayload{
		ProcID:    procID,
		SessionID: sessionID,
		Meta:      cloneRaw(trimmed),
	})
}

// DeleteSession removes tracked session metadata from the broker.
func (c *Client) DeleteSession(procID, sessionID string) error {
	return c.sendOneWay(msgTypeProcDeleteSess, deleteSessionPayload{
		ProcID:    procID,
		SessionID: sessionID,
	})
}

// KillProc terminates a single broker-managed CLI process group.
func (c *Client) KillProc(ctx context.Context, procID string) error {
	return c.call(ctx, msgTypeProcKill, procIDPayload{ProcID: procID}, nil)
}

// Status returns the current broker status and snapshots of all live processes.
func (c *Client) Status(ctx context.Context) (*BrokerStatus, error) {
	var status BrokerStatus
	if err := c.call(ctx, msgTypeBrokerStatus, nil, &status); err != nil {
		return nil, err
	}
	return &status, nil
}

// KillAll terminates all managed CLI process groups and optionally stops the broker itself.
func (c *Client) KillAll(ctx context.Context, stopBroker bool) error {
	return c.call(ctx, msgTypeBrokerKillAll, killAllPayload{StopBroker: stopBroker}, nil)
}

// Close detaches the UDS client connection only; it never kills broker-managed CLI processes.
func (c *Client) Close() error {
	var closeErr error
	c.closeOnce.Do(func() {
		c.closedByClient.Store(true)
		close(c.ackStopCh)
		<-c.ackDoneCh
		c.flushAcksWithTimeout(closeAckFlushTimeout)
		c.failAllPending()
		closeErr = c.closeConn()
	})
	return closeErr
}

func (c *Client) closeConn() error {
	var err error
	c.connCloseOnce.Do(func() {
		err = c.conn.Close()
	})
	return err
}

func (c *Client) call(ctx context.Context, msgType string, payload any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var rawPayload json.RawMessage
	if payload != nil {
		var err error
		rawPayload, err = json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("marshal %s: %w", msgType, err)
		}
	}

	reqID := c.nextReq.Add(1)
	ch := make(chan wireMessage, 1)

	c.pendingMu.Lock()
	if c.closed {
		c.pendingMu.Unlock()
		return fmt.Errorf("broker client closed")
	}
	c.pending[reqID] = ch
	c.pendingMu.Unlock()

	cleanup := func() {
		c.pendingMu.Lock()
		delete(c.pending, reqID)
		c.pendingMu.Unlock()
	}

	if err := c.writeFrame(wireMessage{
		Type:    msgType,
		ReqID:   reqID,
		Payload: rawPayload,
	}); err != nil {
		cleanup()
		return err
	}

	// Wait on ch directly instead of racing against c.done: readLoop always
	// calls failAllPending() (closing every unanswered pending channel) before
	// closing c.done, so a response delivered right before EOF (e.g.
	// broker.kill_all with stop_broker=true) must never be shadowed by c.done.
	select {
	case resp, ok := <-ch:
		if !ok {
			return fmt.Errorf("broker connection closed during %s", msgType)
		}
		if resp.Error != "" {
			return errors.New(resp.Error)
		}
		if out != nil && len(resp.Payload) > 0 && !bytes.Equal(bytes.TrimSpace(resp.Payload), []byte("null")) {
			if err := json.Unmarshal(resp.Payload, out); err != nil {
				return fmt.Errorf("decode %s response: %w", msgType, err)
			}
		}
		return nil
	case <-ctx.Done():
		cleanup()
		return ctx.Err()
	}
}

func (c *Client) sendOneWay(msgType string, payload any) error {
	var rawPayload json.RawMessage
	if payload != nil {
		var err error
		rawPayload, err = json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("marshal %s: %w", msgType, err)
		}
	}
	return c.writeFrame(wireMessage{
		Type:    msgType,
		Payload: rawPayload,
	})
}

func (c *Client) writeFrame(msg wireMessage) error {
	return c.writeFrameWithTimeout(msg, connWriteTimeout)
}

func (c *Client) writeFrameWithTimeout(msg wireMessage, timeout time.Duration) error {
	c.writeMu.Lock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(timeout))
	err := writeWireFrame(c.conn, msg)
	_ = c.conn.SetWriteDeadline(time.Time{})
	c.writeMu.Unlock()
	if err != nil && !isWireEncodeError(err) {
		_ = c.closeConn()
	}
	return err
}

// RecordAck schedules a batched acknowledgement up to seq for procID.
// Callers using ClientHandlers.ManualAck must invoke RecordAck (or Ack) once a
// received stdout frame has actually been dispatched.
func (c *Client) RecordAck(procID string, seq uint64) {
	c.recordBatchedAck(procID, seq)
}

func (c *Client) recordBatchedAck(procID string, seq uint64) {
	if strings.TrimSpace(procID) == "" || seq == 0 {
		return
	}
	c.ackMu.Lock()
	if seq > c.pendingAcks[procID] {
		c.pendingAcks[procID] = seq
	}
	c.unackedCount++
	shouldWake := c.unackedCount >= ackFlushBatchCount
	c.ackMu.Unlock()

	if shouldWake {
		select {
		case c.ackWakeCh <- struct{}{}:
		default:
		}
	}
}

func (c *Client) ackLoop() {
	defer close(c.ackDoneCh)
	ticker := time.NewTicker(ackFlushInterval)
	defer ticker.Stop()

	for {
		select {
		case <-c.ackStopCh:
			return
		case <-c.done:
			return
		case <-ticker.C:
			c.flushAcksBestEffort()
		case <-c.ackWakeCh:
			c.flushAcksBestEffort()
		}
	}
}

func (c *Client) flushAcksBestEffort() {
	c.flushAcksWithTimeout(connWriteTimeout)
}

func (c *Client) flushAcksWithTimeout(timeout time.Duration) {
	c.ackMu.Lock()
	if len(c.pendingAcks) == 0 {
		c.unackedCount = 0
		c.ackMu.Unlock()
		return
	}
	batch := c.pendingAcks
	c.pendingAcks = make(map[string]uint64)
	c.unackedCount = 0
	c.ackMu.Unlock()

	for procID, seq := range batch {
		if seq == 0 {
			continue
		}
		rawPayload, err := json.Marshal(ackPayload{
			ProcID: procID,
			Seq:    seq,
		})
		if err != nil {
			continue
		}
		if err := c.writeFrameWithTimeout(wireMessage{
			Type:    msgTypeProcAck,
			Payload: rawPayload,
		}, timeout); err != nil {
			return
		}
	}
}

func (c *Client) readLoop() {
	var readErr error
	for {
		msg, err := readWireFrame(c.conn)
		if err != nil {
			readErr = err
			break
		}
		switch msg.Type {
		case msgTypeResp:
			c.pendingMu.Lock()
			ch, ok := c.pending[msg.ReqID]
			if ok {
				delete(c.pending, msg.ReqID)
			}
			c.pendingMu.Unlock()
			if ok {
				ch <- msg
			}

		case msgTypeEventStdout:
			var ev stdoutEventPayload
			if err := json.Unmarshal(msg.Payload, &ev); err == nil {
				if c.handlers.OnStdout != nil {
					c.handlers.OnStdout(ev.ProcID, ev.Seq, append([]byte(nil), ev.Line...), ev.Replayed)
				}
				if !c.handlers.ManualAck {
					c.recordBatchedAck(ev.ProcID, ev.Seq)
				}
			}

		case msgTypeEventStderr:
			var ev stderrEventPayload
			if err := json.Unmarshal(msg.Payload, &ev); err == nil {
				if c.handlers.OnStderr != nil {
					c.handlers.OnStderr(ev.ProcID, ev.Line)
				}
			}

		case msgTypeEventProcExited:
			var ev procExitedEventPayload
			if err := json.Unmarshal(msg.Payload, &ev); err == nil {
				if c.handlers.OnProcExited != nil {
					c.handlers.OnProcExited(ev.ProcID, ev.AgentType, ev.SessionIDs, ev.ExitErr)
				}
			}
		}
	}

	c.failAllPending()
	close(c.done)

	if !c.closedByClient.Load() && c.handlers.OnDisconnected != nil {
		c.disconnectOnce.Do(func() {
			c.handlers.OnDisconnected(readErr)
		})
	}
}

func (c *Client) failAllPending() {
	c.pendingMu.Lock()
	c.closed = true
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.pendingMu.Unlock()
}
