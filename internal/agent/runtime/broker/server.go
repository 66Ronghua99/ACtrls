package broker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/version"
)

const (
	helloReadTimeout   = 5 * time.Second
	connWriteTimeout   = 5 * time.Second
	eventEnqueueWait   = 2 * time.Second
	stdinEnqueueWait   = 200 * time.Millisecond
	eventChannelSize   = 256
	maxEventQueueBytes = 16 * 1024 * 1024
	stdinChannelSize   = 256
)

// Server is a single multiplexed Unix domain socket server that owns detached
// CLI child process groups and preserves stdout/stderr/session state across
// controller reconnects.
type Server struct {
	opts      Options
	startedAt int64

	ensureMu sync.Mutex

	mu             sync.Mutex
	ln             net.Listener
	activeConn     *serverConn
	procs          map[string]*managedProc
	tombstones     []ExitedTombstone
	zeroProcsSince time.Time
	disconnectedAt time.Time
	stopped        bool

	stopCh   chan struct{}
	stopOnce sync.Once
	connWG   sync.WaitGroup
}

// NewServer constructs a broker Server with validated defaults.
func NewServer(opts Options) (*Server, error) {
	opts.ConfigDir = strings.TrimSpace(opts.ConfigDir)
	if opts.ConfigDir == "" {
		opts.ConfigDir = config.DefaultConfigDir()
	}
	opts.SocketPath = strings.TrimSpace(opts.SocketPath)
	opts.LockPath = strings.TrimSpace(opts.LockPath)
	if !opts.BotMode && opts.SocketPath == "" && strings.EqualFold(strings.TrimSpace(os.Getenv(envBrokerRole)), "bot") {
		opts.BotMode = true
	}
	if opts.SocketPath == "" {
		if envSock := strings.TrimSpace(os.Getenv(envBrokerSocket)); envSock != "" {
			opts.SocketPath = envSock
		} else if opts.BotMode {
			opts.SocketPath = DefaultBotSocketPath(opts.ConfigDir)
		} else {
			opts.SocketPath = DefaultSocketPath(opts.ConfigDir)
		}
	}
	if !opts.BotMode && filepath.Clean(opts.SocketPath) == filepath.Clean(DefaultBotSocketPath(opts.ConfigDir)) {
		opts.BotMode = true
	}
	if opts.LockPath == "" {
		if envLock := strings.TrimSpace(os.Getenv(envBrokerLock)); envLock != "" {
			opts.LockPath = envLock
		} else if opts.BotMode {
			opts.LockPath = DefaultBotLockPath(opts.ConfigDir)
		} else {
			opts.LockPath = DefaultLockPath(opts.ConfigDir)
		}
	}
	if opts.IdleExitTTL <= 0 {
		opts.IdleExitTTL = DefaultIdleExitTTL
	}
	if opts.OrphanEvictTTL <= 0 {
		opts.OrphanEvictTTL = DefaultOrphanEvictTTL
	}
	return &Server{
		opts:      opts,
		startedAt: time.Now().Unix(),
		procs:     make(map[string]*managedProc),
		stopCh:    make(chan struct{}),
	}, nil
}

// Serve acquires the exclusive broker lock, binds the 0600 Unix domain socket,
// serves controller connections, and runs the idle/orphan reaper until ctx is
// canceled, Close is called, IdleExitTTL expires with 0 live procs, or KillAll
// requests broker shutdown.
func (s *Server) Serve(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ensureDir0700(filepath.Dir(s.opts.SocketPath)); err != nil {
		return fmt.Errorf("prepare broker socket dir: %w", err)
	}
	if err := ensureDir0700(filepath.Dir(s.opts.LockPath)); err != nil {
		return fmt.Errorf("prepare broker lock dir: %w", err)
	}

	lockFile, err := acquireExclusiveLockFile(s.opts.LockPath, false)
	if err != nil {
		return fmt.Errorf("acquire broker lock %s: %w", s.opts.LockPath, err)
	}
	defer func() {
		_ = funlock(lockFile)
		_ = lockFile.Close()
	}()
	_ = writeLockPID(lockFile, os.Getpid())

	if info, statErr := os.Lstat(s.opts.SocketPath); statErr == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("refusing to overwrite non-socket path %q", s.opts.SocketPath)
		}
		if err := os.Remove(s.opts.SocketPath); err != nil {
			return fmt.Errorf("remove stale broker socket %s: %w", s.opts.SocketPath, err)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("stat broker socket %s: %w", s.opts.SocketPath, statErr)
	}

	ln, err := net.Listen("unix", s.opts.SocketPath)
	if err != nil {
		return fmt.Errorf("listen unix %s: %w", s.opts.SocketPath, err)
	}
	if err := os.Chmod(s.opts.SocketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(s.opts.SocketPath)
		return fmt.Errorf("chmod broker socket %s: %w", s.opts.SocketPath, err)
	}

	now := time.Now()
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		_ = ln.Close()
		_ = os.Remove(s.opts.SocketPath)
		return nil
	}
	s.ln = ln
	s.startedAt = now.Unix()
	s.zeroProcsSince = now
	s.mu.Unlock()

	defer func() {
		_ = ln.Close()
		if info, err := os.Lstat(s.opts.SocketPath); err == nil && info.Mode()&os.ModeSocket != 0 {
			_ = os.Remove(s.opts.SocketPath)
		}
	}()

	// Stop listener whenever ctx cancels or Close/stop triggers.
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			s.triggerStop()
		case <-s.stopCh:
		}
		_ = ln.Close()
	}()

	reaperDone := make(chan struct{})
	go func() {
		defer close(reaperDone)
		s.reaperLoop()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-s.stopCh:
				goto shutdown
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				goto shutdown
			}
			continue
		}
		s.connWG.Add(1)
		go func(c net.Conn) {
			defer s.connWG.Done()
			s.handleConn(c)
		}(conn)
	}

shutdown:
	s.triggerStop()
	<-watchDone
	<-reaperDone

	// Close active controller connection so its readLoop exits cleanly.
	s.mu.Lock()
	active := s.activeConn
	s.activeConn = nil
	s.mu.Unlock()
	if active != nil {
		active.Close()
	}

	s.connWG.Wait()

	// Terminate any remaining managed child processes.
	s.terminateAllProcs(context.Background())
	return nil
}

// Close initiates a graceful broker shutdown.
func (s *Server) Close() error {
	s.triggerStop()
	return nil
}

func (s *Server) triggerStop() {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.stopped = true
		ln := s.ln
		s.mu.Unlock()
		close(s.stopCh)
		if ln != nil {
			_ = ln.Close()
		}
	})
}

func (s *Server) reaperLoop() {
	minTTL := s.opts.IdleExitTTL
	if s.opts.OrphanEvictTTL < minTTL {
		minTTL = s.opts.OrphanEvictTTL
	}
	tick := minTTL / 4
	if tick < 20*time.Millisecond {
		tick = 20 * time.Millisecond
	}
	if tick > 5*time.Second {
		tick = 5 * time.Second
	}

	ticker := time.NewTicker(tick)
	defer ticker.Stop()

	for {
		select {
		case <-s.stopCh:
			return
		case now := <-ticker.C:
			s.reapOnce(now)
		}
	}
}

func (s *Server) reapOnce(now time.Time) {
	var orphanEvict []*managedProc
	shouldIdleExit := false

	s.mu.Lock()
	if len(s.procs) == 0 {
		if s.activeConn == nil && !s.zeroProcsSince.IsZero() && now.Sub(s.zeroProcsSince) >= s.opts.IdleExitTTL {
			s.stopped = true
			shouldIdleExit = true
		}
	} else if s.activeConn == nil && !s.disconnectedAt.IsZero() && now.Sub(s.disconnectedAt) >= s.opts.OrphanEvictTTL {
		for id, p := range s.procs {
			if !p.hasActiveTurn() {
				sessionIDs, _ := p.exitMetadata()
				p.setIntentionalKill()
				delete(s.procs, id)
				s.recordTombstoneLocked(ExitedTombstone{
					ProcID:     p.procID,
					AgentType:  p.agentType,
					SessionIDs: sessionIDs,
					ExitErr:    "evicted: orphan idle timeout",
					ExitedAt:   now.Unix(),
				})
				orphanEvict = append(orphanEvict, p)
			}
		}
		if len(orphanEvict) > 0 && len(s.procs) == 0 {
			s.zeroProcsSince = now
		}
	}
	s.mu.Unlock()

	if len(orphanEvict) > 0 {
		var wg sync.WaitGroup
		for _, p := range orphanEvict {
			wg.Add(1)
			go func(proc *managedProc) {
				defer wg.Done()
				proc.terminate(context.Background())
			}(p)
		}
		wg.Wait()
	}

	if shouldIdleExit {
		s.triggerStop()
	}
}

func (s *Server) terminateAllProcs(ctx context.Context) {
	s.mu.Lock()
	procs := make([]*managedProc, 0, len(s.procs))
	for id, p := range s.procs {
		p.setIntentionalKill()
		procs = append(procs, p)
		delete(s.procs, id)
	}
	if len(s.procs) == 0 {
		s.zeroProcsSince = time.Now()
	}
	s.mu.Unlock()

	var wg sync.WaitGroup
	for _, p := range procs {
		wg.Add(1)
		go func(proc *managedProc) {
			defer wg.Done()
			proc.terminate(ctx)
		}(p)
	}
	wg.Wait()
}

type queuedEvent struct {
	msg           wireMessage
	size          int
	onUndelivered func()
}

type serverConn struct {
	conn         net.Conn
	writeMu      sync.Mutex
	eventMu      sync.Mutex
	eventBytes   int
	eventsClosed bool
	eventCh      chan queuedEvent
	eventSpaceCh chan struct{}
	done         chan struct{}
	closeOnce    sync.Once
	writerDone   chan struct{}
}

func newServerConn(conn net.Conn) *serverConn {
	return &serverConn{
		conn:         conn,
		eventCh:      make(chan queuedEvent, eventChannelSize),
		eventSpaceCh: make(chan struct{}, 1),
		done:         make(chan struct{}),
		writerDone:   make(chan struct{}),
	}
}

func (sc *serverConn) Close() {
	sc.closeOnce.Do(func() {
		sc.eventMu.Lock()
		sc.eventsClosed = true
		sc.eventMu.Unlock()
		close(sc.done)
		_ = sc.conn.Close()
		sc.drainUndeliveredEvents()
	})
}

func (sc *serverConn) signalEventSpace() {
	select {
	case sc.eventSpaceCh <- struct{}{}:
	default:
	}
}

func (sc *serverConn) drainUndeliveredEvents() {
	var undelivered []queuedEvent
	sc.eventMu.Lock()
	for {
		select {
		case ev := <-sc.eventCh:
			sc.eventBytes -= ev.size
			if ev.onUndelivered != nil {
				undelivered = append(undelivered, ev)
			}
		default:
			goto drained
		}
	}
drained:
	if sc.eventBytes < 0 {
		sc.eventBytes = 0
	}
	sc.eventMu.Unlock()

	for _, ev := range undelivered {
		ev.onUndelivered()
	}
}

func (sc *serverConn) closeWrite() {
	sc.writeMu.Lock()
	if cw, ok := sc.conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	sc.writeMu.Unlock()
}

func (sc *serverConn) writeSync(msg wireMessage) error {
	sc.writeMu.Lock()
	_ = sc.conn.SetWriteDeadline(time.Now().Add(connWriteTimeout))
	err := writeWireFrame(sc.conn, msg)
	_ = sc.conn.SetWriteDeadline(time.Time{})
	sc.writeMu.Unlock()
	if err != nil && !isWireEncodeError(err) {
		sc.Close()
	}
	return err
}

func (sc *serverConn) writeResp(reqID uint64, payload any, respErr error) error {
	msg := wireMessage{
		Type:  msgTypeResp,
		ReqID: reqID,
	}
	if respErr != nil {
		msg.Error = respErr.Error()
	} else if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			msg.Error = fmt.Sprintf("marshal response: %v", err)
		} else if len(raw) > MaxFrameBytes-1024 {
			msg.Error = fmt.Sprintf("response payload size %d exceeds max frame size %d", len(raw), MaxFrameBytes)
		} else {
			msg.Payload = raw
		}
	}
	return sc.writeSync(msg)
}

func (sc *serverConn) enqueueEvent(msg wireMessage) bool {
	return sc.enqueueEventWithCallback(msg, nil)
}

func (sc *serverConn) enqueueEventWithCallback(msg wireMessage, onUndelivered func()) bool {
	size := len(msg.Payload) + 64
	ev := queuedEvent{
		msg:           msg,
		size:          size,
		onUndelivered: onUndelivered,
	}

	tryEnqueue := func() (enqueued bool, closed bool) {
		sc.eventMu.Lock()
		defer sc.eventMu.Unlock()
		if sc.eventsClosed {
			return false, true
		}
		// Always allow at least one in-flight event (e.g., a single up-to-16 MiB frame),
		// otherwise enforce maxEventQueueBytes strictly.
		if (sc.eventBytes > 0 && sc.eventBytes+size > maxEventQueueBytes) || len(sc.eventCh) >= cap(sc.eventCh) {
			return false, false
		}
		sc.eventBytes += size
		// Safe non-blocking send: only callers holding sc.eventMu ever send to sc.eventCh,
		// and len(sc.eventCh) < cap(sc.eventCh) was verified under sc.eventMu.
		sc.eventCh <- ev
		return true, false
	}

	deadline := time.Now().Add(eventEnqueueWait)
	for {
		if ok, closed := tryEnqueue(); ok {
			return true
		} else if closed {
			if onUndelivered != nil {
				onUndelivered()
			}
			return false
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			sc.Close()
			if onUndelivered != nil {
				onUndelivered()
			}
			return false
		}

		timer := time.NewTimer(remaining)
		select {
		case <-sc.done:
			timer.Stop()
			if onUndelivered != nil {
				onUndelivered()
			}
			return false
		case <-sc.eventSpaceCh:
			timer.Stop()
		case <-timer.C:
			sc.Close()
			if onUndelivered != nil {
				onUndelivered()
			}
			return false
		}
	}
}

func (sc *serverConn) startEventWriter() {
	go func() {
		defer close(sc.writerDone)
		for {
			select {
			case <-sc.done:
				sc.drainUndeliveredEvents()
				return
			case ev := <-sc.eventCh:
				sc.eventMu.Lock()
				sc.eventBytes -= ev.size
				if sc.eventBytes < 0 {
					sc.eventBytes = 0
				}
				sc.eventMu.Unlock()
				sc.signalEventSpace()

				select {
				case <-sc.done:
					if ev.onUndelivered != nil {
						ev.onUndelivered()
					}
					sc.drainUndeliveredEvents()
					return
				default:
				}

				if err := sc.writeSync(ev.msg); err != nil {
					if ev.onUndelivered != nil {
						ev.onUndelivered()
					}
					if !isWireEncodeError(err) {
						sc.Close()
						sc.drainUndeliveredEvents()
						return
					}
				}
			}
		}
	}()
}

func (s *Server) handleConn(raw net.Conn) {
	if err := verifyPeerUID(raw); err != nil {
		_ = raw.Close()
		return
	}

	sc := newServerConn(raw)
	defer sc.Close()

	_ = raw.SetReadDeadline(time.Now().Add(helloReadTimeout))
	firstMsg, err := readWireFrame(raw)
	if err != nil {
		return
	}
	_ = raw.SetReadDeadline(time.Time{})

	if firstMsg.Type != msgTypeHello {
		_ = sc.writeResp(firstMsg.ReqID, nil, fmt.Errorf("expected %q as first frame, got %q", msgTypeHello, firstMsg.Type))
		return
	}
	var hello helloPayload
	if len(firstMsg.Payload) > 0 {
		if err := json.Unmarshal(firstMsg.Payload, &hello); err != nil {
			_ = sc.writeResp(firstMsg.ReqID, nil, fmt.Errorf("invalid hello payload: %w", err))
			return
		}
	}
	if hello.ProtocolVersion != ProtocolVersion {
		_ = sc.writeResp(firstMsg.ReqID, nil, fmt.Errorf("unsupported protocol_version %d (server supports %d)", hello.ProtocolVersion, ProtocolVersion))
		return
	}

	// Read-only status probes return a point-in-time BrokerStatus snapshot without
	// displacing the active controller connection or draining exited tombstones.
	if hello.ReadOnly {
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			_ = sc.writeResp(firstMsg.ReqID, nil, fmt.Errorf("broker shutting down"))
			return
		}
		ver := version.Current()
		status := BrokerStatus{
			ProtocolVersion: ProtocolVersion,
			BrokerPID:       os.Getpid(),
			StartedAt:       s.startedAt,
			BinaryVersion:   ver.Version,
			BinaryCommit:    ver.Commit,
			Capabilities:    CurrentCapabilities(),
			Procs:           s.snapshotProcsLocked(),
		}
		s.mu.Unlock()
		_ = sc.writeResp(firstMsg.ReqID, status, nil)
		return
	}

	// Atomically promote this connection to the single active controller.
	var oldConn *serverConn
	var tombstones []ExitedTombstone
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		_ = sc.writeResp(firstMsg.ReqID, nil, fmt.Errorf("broker shutting down"))
		return
	}
	oldConn = s.activeConn
	s.activeConn = sc
	s.disconnectedAt = time.Time{}
	tombstones = s.tombstones
	s.tombstones = nil
	ver := version.Current()
	welcome := WelcomePayload{
		ProtocolVersion:  ProtocolVersion,
		BrokerPID:        os.Getpid(),
		StartedAt:        s.startedAt,
		BinaryVersion:    ver.Version,
		BinaryCommit:     ver.Commit,
		Capabilities:     CurrentCapabilities(),
		Procs:            s.snapshotProcsLocked(),
		ExitedTombstones: tombstones,
	}
	s.mu.Unlock()

	if oldConn != nil {
		oldConn.Close()
	}

	if err := sc.writeResp(firstMsg.ReqID, welcome, nil); err != nil {
		// Close sc and drain any events queued while welcome was in flight so any
		// queued proc.exited records its ExitedTombstone via onUndelivered.
		sc.Close()
		// Restore undelivered tombstones and clear activeConn if still ours.
		now := time.Now()
		s.mu.Lock()
		if len(tombstones) > 0 {
			combined := append(tombstones, s.tombstones...)
			if len(combined) > maxTombstones {
				combined = combined[len(combined)-maxTombstones:]
			}
			s.tombstones = combined
		}
		if s.activeConn == sc {
			s.activeConn = nil
			s.disconnectedAt = now
			if len(s.procs) == 0 {
				s.zeroProcsSince = now
			}
		}
		s.mu.Unlock()
		return
	}

	sc.startEventWriter()
	defer func() {
		sc.Close()
		<-sc.writerDone
		now := time.Now()
		s.mu.Lock()
		if s.activeConn == sc {
			s.activeConn = nil
			s.disconnectedAt = now
			if len(s.procs) == 0 {
				s.zeroProcsSince = now
			}
		}
		s.mu.Unlock()
	}()

	for {
		msg, err := readWireFrame(raw)
		if err != nil {
			return
		}
		if !s.dispatchMessage(sc, msg) {
			return
		}
	}
}

func (s *Server) dispatchMessage(sc *serverConn, msg wireMessage) bool {
	checkResp := func(err error) bool {
		return err == nil || isWireEncodeError(err)
	}

	switch msg.Type {
	case msgTypeProcEnsure:
		var req EnsureProcRequest
		if err := json.Unmarshal(msg.Payload, &req); err != nil {
			return checkResp(sc.writeResp(msg.ReqID, nil, fmt.Errorf("decode proc.ensure: %w", err)))
		}
		snap, err := s.handleEnsureProc(req)
		return checkResp(sc.writeResp(msg.ReqID, snap, err))

	case msgTypeProcSetInit:
		var req setInitResultPayload
		if err := json.Unmarshal(msg.Payload, &req); err != nil {
			return true
		}
		if p := s.getProc(req.ProcID); p != nil {
			p.setInitResult(req.InitResult)
		}

	case msgTypeProcStdin:
		var req stdinPayload
		if err := json.Unmarshal(msg.Payload, &req); err != nil {
			return true
		}
		if p := s.getProc(req.ProcID); p != nil {
			rawLine := []byte(req.Line)
			if len(rawLine) == 0 && len(req.RawLine) > 0 {
				rawLine = req.RawLine
			}
			_ = p.writeStdin(sc.done, rawLine)
		}

	case msgTypeProcReplay:
		var req replayRequestPayload
		if err := json.Unmarshal(msg.Payload, &req); err != nil {
			return checkResp(sc.writeResp(msg.ReqID, nil, fmt.Errorf("decode proc.replay: %w", err)))
		}
		p := s.getProc(req.ProcID)
		if p == nil {
			return checkResp(sc.writeResp(msg.ReqID, nil, fmt.Errorf("unknown proc_id %q", req.ProcID)))
		}
		res := p.buf.ReplaySince(req.AfterSeq)
		return checkResp(sc.writeResp(msg.ReqID, res, nil))

	case msgTypeProcAck:
		var req ackPayload
		if err := json.Unmarshal(msg.Payload, &req); err != nil {
			return true
		}
		if p := s.getProc(req.ProcID); p != nil {
			p.buf.Ack(req.Seq)
		}

	case msgTypeProcUpsertSess:
		var req upsertSessionPayload
		if err := json.Unmarshal(msg.Payload, &req); err != nil {
			return true
		}
		if strings.TrimSpace(req.SessionID) == "" {
			return true
		}
		if p := s.getProc(req.ProcID); p != nil {
			p.upsertSession(req.SessionID, req.Meta)
		}

	case msgTypeProcDeleteSess:
		var req deleteSessionPayload
		if err := json.Unmarshal(msg.Payload, &req); err != nil {
			return true
		}
		if p := s.getProc(req.ProcID); p != nil {
			p.deleteSession(req.SessionID)
		}

	case msgTypeProcKill:
		var req procIDPayload
		if err := json.Unmarshal(msg.Payload, &req); err != nil {
			return checkResp(sc.writeResp(msg.ReqID, nil, fmt.Errorf("decode proc.kill: %w", err)))
		}
		s.connWG.Add(1)
		go func(reqID uint64, procID string) {
			defer s.connWG.Done()
			err := s.handleKillProc(procID)
			_ = sc.writeResp(reqID, map[string]bool{"ok": true}, err)
		}(msg.ReqID, req.ProcID)

	case msgTypeBrokerStatus:
		s.mu.Lock()
		ver := version.Current()
		status := BrokerStatus{
			ProtocolVersion: ProtocolVersion,
			BrokerPID:       os.Getpid(),
			StartedAt:       s.startedAt,
			BinaryVersion:   ver.Version,
			BinaryCommit:    ver.Commit,
			Capabilities:    CurrentCapabilities(),
			Procs:           s.snapshotProcsLocked(),
		}
		s.mu.Unlock()
		return checkResp(sc.writeResp(msg.ReqID, status, nil))

	case msgTypeBrokerKillAll:
		var req killAllPayload
		if len(msg.Payload) > 0 {
			if err := json.Unmarshal(msg.Payload, &req); err != nil {
				return checkResp(sc.writeResp(msg.ReqID, nil, fmt.Errorf("decode broker.kill_all: %w", err)))
			}
		}
		s.connWG.Add(1)
		go func(reqID uint64, stopBroker bool) {
			defer s.connWG.Done()
			s.terminateAllProcs(context.Background())
			_ = sc.writeResp(reqID, map[string]bool{"ok": true}, nil)
			if stopBroker {
				sc.closeWrite()
				s.triggerStop()
			}
		}(msg.ReqID, req.StopBroker)

	default:
		if msg.ReqID > 0 {
			return checkResp(sc.writeResp(msg.ReqID, nil, fmt.Errorf("unknown broker message type %q", msg.Type)))
		}
	}
	return true
}

func (s *Server) getProc(procID string) *managedProc {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.procs[procID]
}

func (s *Server) currentConn() *serverConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeConn
}

func (s *Server) snapshotProcsLocked() []ProcSnapshot {
	if len(s.procs) == 0 {
		return []ProcSnapshot{}
	}
	ids := make([]string, 0, len(s.procs))
	for id := range s.procs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]ProcSnapshot, 0, len(ids))
	for _, id := range ids {
		out = append(out, s.procs[id].snapshot())
	}
	return out
}

func (s *Server) handleEnsureProc(req EnsureProcRequest) (*ProcSnapshot, error) {
	s.ensureMu.Lock()
	defer s.ensureMu.Unlock()

	resolved, err := resolveSpawnSpec(s.opts.ConfigDir, s.opts.GeminiDir, req)
	if err != nil {
		return nil, err
	}
	if s.opts.BotMode {
		runSock := DefaultRunSocketPath(s.opts.ConfigDir)
		resolved.EnvOverrides = mergeEnv(resolved.EnvOverrides, []string{
			"HYDRA_SOCK=" + runSock,
			"ACTRL_SOCK=" + runSock,
		})
	}
	if defaultEnv := defaultAgentEnvOverrides(resolved.AgentType, os.Environ(), resolved.EnvOverrides); len(defaultEnv) > 0 {
		resolved.EnvOverrides = mergeEnv(defaultEnv, resolved.EnvOverrides)
	}

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil, fmt.Errorf("broker is shutting down")
	}
	if existing := s.procs[resolved.ProcID]; existing != nil {
		select {
		case <-existing.done:
			delete(s.procs, resolved.ProcID)
		default:
			snap := existing.snapshot()
			s.mu.Unlock()
			return &snap, nil
		}
	}
	s.mu.Unlock()

	proc, err := startManagedProc(resolved)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		proc.setIntentionalKill()
		proc.startIO(s)
		proc.terminate(context.Background())
		return nil, fmt.Errorf("broker is shutting down")
	}
	s.procs[resolved.ProcID] = proc
	s.zeroProcsSince = time.Time{}
	snap := proc.snapshot()
	s.mu.Unlock()

	proc.startIO(s)
	return &snap, nil
}

func (s *Server) handleKillProc(procID string) error {
	s.mu.Lock()
	p := s.procs[procID]
	if p != nil {
		p.setIntentionalKill()
		delete(s.procs, procID)
		if len(s.procs) == 0 {
			s.zeroProcsSince = time.Now()
		}
	}
	s.mu.Unlock()

	if p == nil {
		return nil
	}
	p.terminate(context.Background())
	return nil
}

func (s *Server) onProcExited(p *managedProc, exitErrStr string) {
	sessionIDs, intentional := p.exitMetadata()
	tombstone := ExitedTombstone{
		ProcID:     p.procID,
		AgentType:  p.agentType,
		SessionIDs: sessionIDs,
		ExitErr:    exitErrStr,
		ExitedAt:   time.Now().Unix(),
	}

	s.mu.Lock()
	if s.procs[p.procID] == p {
		delete(s.procs, p.procID)
		if len(s.procs) == 0 {
			s.zeroProcsSince = time.Now()
		}
	}
	sc := s.activeConn
	if intentional {
		s.mu.Unlock()
		return
	}
	if sc == nil {
		s.recordTombstoneLocked(tombstone)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	payload, err := json.Marshal(procExitedEventPayload{
		ProcID:     p.procID,
		AgentType:  p.agentType,
		SessionIDs: sessionIDs,
		ExitErr:    exitErrStr,
	})
	if err != nil {
		s.recordTombstone(tombstone)
		return
	}
	sc.enqueueEventWithCallback(wireMessage{
		Type:    msgTypeEventProcExited,
		Payload: payload,
	}, func() {
		s.recordTombstone(tombstone)
	})
}

func (s *Server) recordTombstone(ts ExitedTombstone) {
	s.mu.Lock()
	s.recordTombstoneLocked(ts)
	s.mu.Unlock()
}

func (s *Server) recordTombstoneLocked(ts ExitedTombstone) {
	s.tombstones = append(s.tombstones, ts)
	if len(s.tombstones) > maxTombstones {
		s.tombstones = s.tombstones[len(s.tombstones)-maxTombstones:]
	}
}

type managedProc struct {
	procID     string
	agentType  string
	appDataDir string
	binary     string

	cmd       *exec.Cmd
	pid       int
	startedAt int64
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	stderr    io.ReadCloser

	buf *tieredBuffer

	stdinCh       chan []byte
	stdinStopCh   chan struct{}
	stdinStopOnce sync.Once
	stderrDone    chan struct{}
	done          chan struct{}
	killOnce      sync.Once

	mu              sync.Mutex
	initResult      json.RawMessage
	sessions        map[string]json.RawMessage
	stderrBuf       bytes.Buffer
	intentionalKill bool
}

func startManagedProc(spec resolvedSpawnSpec) (*managedProc, error) {
	cmd := exec.Command(spec.Binary, spec.Args...)
	if len(spec.EnvOverrides) > 0 {
		cmd.Env = mergeEnv(os.Environ(), spec.EnvOverrides)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, fmt.Errorf("start %s: %w", spec.Binary, err)
	}

	return &managedProc{
		procID:      spec.ProcID,
		agentType:   spec.AgentType,
		appDataDir:  spec.AppDataDir,
		binary:      spec.Binary,
		cmd:         cmd,
		pid:         cmd.Process.Pid,
		startedAt:   time.Now().Unix(),
		stdin:       stdin,
		stdout:      stdout,
		stderr:      stderr,
		buf:         newTieredBuffer(DefaultRingMaxBytes, DefaultRingMaxFrames, DefaultMaxSingleRingBytes, DefaultCriticalMaxFrames, DefaultPendingMaxReqs),
		stdinCh:     make(chan []byte, stdinChannelSize),
		stdinStopCh: make(chan struct{}),
		stderrDone:  make(chan struct{}),
		done:        make(chan struct{}),
		sessions:    make(map[string]json.RawMessage),
	}, nil
}

func (p *managedProc) startIO(s *Server) {
	go p.stdinLoop()
	go p.stderrLoop(s)
	go p.stdoutLoop(s)
}

func (p *managedProc) stopStdin() {
	p.stdinStopOnce.Do(func() {
		close(p.stdinStopCh)
	})
}

func (p *managedProc) writeStdin(cancelCh <-chan struct{}, line []byte) error {
	trimmed := bytes.TrimRight(line, "\r\n")
	copied := make([]byte, len(trimmed))
	copy(copied, trimmed)

	select {
	case <-p.done:
		return fmt.Errorf("process %s exited", p.procID)
	case <-p.stdinStopCh:
		return fmt.Errorf("process %s closing", p.procID)
	case <-cancelCh:
		return fmt.Errorf("controller disconnected")
	default:
	}

	select {
	case <-p.done:
		return fmt.Errorf("process %s exited", p.procID)
	case <-p.stdinStopCh:
		return fmt.Errorf("process %s closing", p.procID)
	case <-cancelCh:
		return fmt.Errorf("controller disconnected")
	case p.stdinCh <- copied:
		p.buf.NoteClientStdin(copied)
		return nil
	default:
	}

	timer := time.NewTimer(stdinEnqueueWait)
	defer timer.Stop()
	select {
	case <-p.done:
		return fmt.Errorf("process %s exited", p.procID)
	case <-p.stdinStopCh:
		return fmt.Errorf("process %s closing", p.procID)
	case <-cancelCh:
		return fmt.Errorf("controller disconnected")
	case p.stdinCh <- copied:
		p.buf.NoteClientStdin(copied)
		return nil
	case <-timer.C:
		return fmt.Errorf("process %s stdin queue full", p.procID)
	}
}

func (p *managedProc) stdinLoop() {
	defer func() {
		_ = p.stdin.Close()
	}()
	for {
		select {
		case <-p.done:
			return
		case <-p.stdinStopCh:
			return
		case line := <-p.stdinCh:
			out := make([]byte, len(line)+1)
			copy(out, line)
			out[len(line)] = '\n'
			if _, err := p.stdin.Write(out); err != nil {
				return
			}
		}
	}
}

func (p *managedProc) stderrLoop(s *Server) {
	defer close(p.stderrDone)
	buf := make([]byte, 4096)
	var lineBuf []byte
	emitLine := func() {
		if len(lineBuf) == 0 {
			return
		}
		line := strings.TrimSpace(string(lineBuf))
		lineBuf = lineBuf[:0]
		if line == "" {
			return
		}
		sc := s.currentConn()
		if sc == nil {
			return
		}
		payload, err := json.Marshal(stderrEventPayload{
			ProcID: p.procID,
			Line:   line,
		})
		if err != nil {
			return
		}
		sc.enqueueEvent(wireMessage{
			Type:    msgTypeEventStderr,
			Payload: payload,
		})
	}
	for {
		n, err := p.stderr.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			p.mu.Lock()
			p.stderrBuf.Write(chunk)
			if p.stderrBuf.Len() > maxStderrTailBytes {
				excess := p.stderrBuf.Len() - maxStderrTailBytes
				p.stderrBuf.Next(excess)
			}
			p.mu.Unlock()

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
		if err != nil {
			emitLine()
			return
		}
	}
}

func (p *managedProc) stdoutLoop(s *Server) {
	reader := bufio.NewReaderSize(p.stdout, 64*1024)
	var readErr error
	for {
		line, oversized, err := readLineLimited(reader, maxChildRPCLineBytes)
		if !oversized && len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && trimmed[0] == '{' && json.Valid(trimmed) {
				frame := p.buf.AppendStdout(trimmed)
				if sc := s.currentConn(); sc != nil {
					payload, mErr := json.Marshal(stdoutEventPayload{
						ProcID: p.procID,
						Seq:    frame.Seq,
						Line:   frame.Line,
					})
					if mErr == nil {
						sc.enqueueEvent(wireMessage{
							Type:    msgTypeEventStdout,
							Payload: payload,
						})
					}
				}
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
	}

	<-p.stderrDone
	waitErr := p.cmd.Wait()

	p.stopStdin()
	close(p.done)

	var exitErrStr string
	switch {
	case waitErr != nil:
		exitErrStr = waitErr.Error()
	case readErr != nil:
		exitErrStr = readErr.Error()
	default:
		exitErrStr = "eof"
	}

	s.onProcExited(p, exitErrStr)
}

func (p *managedProc) setInitResult(raw json.RawMessage) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && !json.Valid(trimmed) {
		return
	}
	p.mu.Lock()
	p.initResult = cloneRaw(trimmed)
	p.mu.Unlock()
}

func (p *managedProc) upsertSession(sessionID string, meta json.RawMessage) {
	trimmed := bytes.TrimSpace(meta)
	if len(trimmed) == 0 {
		trimmed = json.RawMessage("{}")
	}
	if !json.Valid(trimmed) {
		return
	}
	p.mu.Lock()
	p.sessions[sessionID] = cloneRaw(trimmed)
	p.mu.Unlock()
}

func (p *managedProc) deleteSession(sessionID string) {
	p.mu.Lock()
	delete(p.sessions, sessionID)
	p.mu.Unlock()
}

func (p *managedProc) setIntentionalKill() {
	p.mu.Lock()
	p.intentionalKill = true
	p.mu.Unlock()
}

func (p *managedProc) hasActiveTurn() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, raw := range p.sessions {
		if len(raw) == 0 {
			continue
		}
		var meta struct {
			ActiveTurn bool `json:"active_turn"`
		}
		if err := json.Unmarshal(raw, &meta); err == nil && meta.ActiveTurn {
			return true
		}
	}
	return false
}

func (p *managedProc) exitMetadata() ([]string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ids := make([]string, 0, len(p.sessions))
	for id := range p.sessions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, p.intentionalKill
}

func (p *managedProc) snapshot() ProcSnapshot {
	st := p.buf.stats()

	p.mu.Lock()
	initCopy := cloneRaw(p.initResult)
	stderrTail := strings.TrimSpace(p.stderrBuf.String())
	var sessionsCopy map[string]json.RawMessage
	if len(p.sessions) > 0 {
		sessionsCopy = make(map[string]json.RawMessage, len(p.sessions))
		for id, meta := range p.sessions {
			sessionsCopy[id] = cloneRaw(meta)
		}
	}
	p.mu.Unlock()

	return ProcSnapshot{
		ProcID:                p.procID,
		AgentType:             p.agentType,
		AppDataDir:            p.appDataDir,
		Binary:                p.binary,
		PID:                   p.pid,
		StartedAt:             p.startedAt,
		InitResult:            initCopy,
		NextRPCIDFloor:        st.nextRPCIDFloor,
		Sessions:              sessionsCopy,
		PendingServerRequests: st.pending,
		StderrTail:            stderrTail,
		BufferStartSeq:        st.startSeq,
		BufferEndSeq:          st.endSeq,
		DroppedFrames:         st.droppedFrames,
		BufferedBytes:         st.bufferedBytes,
		BufferedFrames:        st.bufferedFrames,
	}
}

func (p *managedProc) terminate(ctx context.Context) {
	p.killOnce.Do(func() {
		p.stopStdin()

		waitGrace := func(d time.Duration) bool {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-p.done:
				return true
			case <-timer.C:
				return false
			}
		}

		if waitGrace(800 * time.Millisecond) {
			return
		}
		if p.pid > 0 {
			_ = syscall.Kill(-p.pid, syscall.SIGINT)
		}
		if waitGrace(1500 * time.Millisecond) {
			return
		}
		if p.pid > 0 {
			_ = syscall.Kill(-p.pid, syscall.SIGTERM)
		}
		if waitGrace(1500 * time.Millisecond) {
			return
		}
		if p.pid > 0 {
			_ = syscall.Kill(-p.pid, syscall.SIGKILL)
		}
		killTimer := time.NewTimer(2 * time.Second)
		defer killTimer.Stop()
		select {
		case <-p.done:
		case <-ctx.Done():
		case <-killTimer.C:
		}
	})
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

func isSharedTempDir(clean string) bool {
	switch clean {
	case "/", ".", "/tmp", "/private/tmp", "/var/tmp", "/private/var/tmp", filepath.Clean(os.TempDir()):
		return true
	default:
		return false
	}
}

func ensureDir0700(dir string) error {
	clean := filepath.Clean(dir)
	if info, err := os.Lstat(clean); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if isSharedTempDir(clean) {
				return nil
			}
			return fmt.Errorf("refusing to use symlinked directory %q", clean)
		}
		if !info.IsDir() {
			return fmt.Errorf("path %q exists and is not a directory", clean)
		}
		if !isSharedTempDir(clean) {
			if err := os.Chmod(clean, 0o700); err != nil {
				return err
			}
		}
		return nil
	}
	if err := os.MkdirAll(clean, 0o700); err != nil {
		return err
	}
	if !isSharedTempDir(clean) {
		if err := os.Chmod(clean, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func acquireExclusiveLockFile(path string, blocking bool) (*os.File, error) {
	f, err := openNoFollow0600(path, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, err
	}
	if err := flockExclusive(f, blocking); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func writeLockPID(f *os.File, pid int) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(f, "%d\n", pid); err != nil {
		return err
	}
	return f.Sync()
}
