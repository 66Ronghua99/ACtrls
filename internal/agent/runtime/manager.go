package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/clidesc"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/66Ronghua99/Hydra/internal/version"
)

const (
	defaultStreamThrottle       = 100 * time.Millisecond
	defaultSnapshotSyncInterval = 2 * time.Second
	defaultIdleCheckPeriod      = 60 * time.Second
	defaultCatalogCacheTTL      = 5 * time.Minute
	defaultCancelGraceTimeout   = 10 * time.Second
	isolatedAppDataMaxIdleTTL   = 3 * time.Minute
	maxStreamingBytes           = 512 * 1024
)

// ManagerCallbacks bridges runtime events into watcher.Manager and TunnelClient.
type ManagerCallbacks struct {
	OnSessionUpdated          func(ctx context.Context, agentType, sessionID string)
	OnInteractionRequested    func(ctx context.Context, ev protocol.InteractionRequestedEvent)
	OnInteractionResolved     func(ctx context.Context, ev protocol.InteractionResolvedEvent)
	OnLiveUpdate              func(ctx context.Context, ev protocol.SessionLiveUpdateEvent)
	OnTurnFinished            func(ctx context.Context, agentType, sessionID string, err error)
	Audit                     func(action, status, detail string)
	LookupSessionMeta         func(agentType, sessionID string) (projectName, title string)
	LookupSessionAppDataDir   func(agentType, sessionID string) string
	LookupSessionSeqWatermark func(agentType, sessionID string) (assistantSeq int64, userSeq int64)
	ScanSessionNow            func(ctx context.Context, agentType, sessionID string)
	CheckAdapterStillRunning  func(agentType, sessionID string) bool
}

// SessionOverlay supplies live runtime state to SessionSummary construction.
type SessionOverlay struct {
	RuntimeActive           bool
	Status                  string // authoritative status ("idle" | "running" | "waiting_input" | "error")
	HasExecutedTurn         bool   // true once a turn has started/completed in this runtime session
	PermissionMode          string
	Model                   string
	Effort                  string
	AgentMode               string
	PendingInteractionCount int
	LastActivityAt          int64
	LastTurnStartedAt       int64
	LastError               string
	LastErrorAt             int64
}

type managedSession struct {
	key                        SessionKey
	projectPath                string
	appDataDir                 string
	useBotBroker               bool
	config                     protocol.SessionConfigState
	commands                   []protocol.SlashCommand
	status                     string // "idle" | "running" | "waiting_input" | "error"
	cancelling                 bool
	backgroundRunning          bool
	hasExecutedTurn            bool
	lastTurnStartedAt          int64
	activity                   *protocol.LiveActivity
	lastError                  string
	lastErrorAt                int64
	liveRevision               uint64
	turnFinishedSeq            uint64
	activeTurn                 *activeTurnState
	lastOutcome                *protocol.TurnOutcome
	lastCompletedMarkdown      string
	unpersistedPartialSegments []protocol.LiveSegment
	pendingOrder               []string
	pending                    map[string]protocol.PendingInteraction
	resolving                  map[string]bool
	lastActiveAt               time.Time
	lastStreamEmit             time.Time
	lastSnapshotSync           time.Time
	streamTimer                *time.Timer
	streamDirty                bool
	cancelTimer                *time.Timer
	cancelGen                  uint64
}

func (ms *managedSession) bumpRevision() uint64 {
	ms.liveRevision++
	return ms.liveRevision
}

func (ms *managedSession) stopTimersLocked() {
	if ms.streamTimer != nil {
		ms.streamTimer.Stop()
		ms.streamTimer = nil
	}
	if ms.cancelTimer != nil {
		ms.cancelTimer.Stop()
		ms.cancelTimer = nil
	}
}

func (ms *managedSession) startTurnLocked(turnID string, baseSeq int64) {
	ms.stopTimersLocked()
	ms.backgroundRunning = false
	ms.streamDirty = false
	ms.unpersistedPartialSegments = nil
	ms.lastOutcome = nil
	ms.lastCompletedMarkdown = ""
	ms.activeTurn = &activeTurnState{
		turnID:      turnID,
		turnBaseSeq: baseSeq,
	}
}

func (ms *managedSession) liveEventStatusLocked() string {
	if ms.cancelling {
		return "cancelling"
	}
	if len(ms.pending) > 0 {
		return "waiting_input"
	}
	if ms.status == "" || ms.status == "idle" {
		if ms.backgroundRunning {
			return "background_running"
		}
		return "idle"
	}
	return ms.status
}

type catalogCacheKey struct {
	agentType   string
	projectPath string
}

type catalogCacheEntry struct {
	catalog   *protocol.CLICatalog
	fetchedAt time.Time
}

const catalogCacheMaxEntries = 64

type queuedBrokerEventKind int

const (
	brokerEvStdout queuedBrokerEventKind = iota + 1
	brokerEvStderr
	brokerEvExited
)

type queuedBrokerEvent struct {
	kind       queuedBrokerEventKind
	procID     string
	seq        uint64
	line       []byte
	stderrLine string
	agentType  string
	sessionIDs []string
	exitErr    string
}

type botBrokerState struct {
	dialMu          sync.Mutex
	enabled         bool
	opts            broker.SpawnOptions
	client          *broker.Client
	attachingClient *broker.Client
	clientGen       uint64
	conns           map[string]*jsonrpcConn
	dialHolding     bool
	holdingProcs    map[string]struct{}
	queuedByProc    map[string][]queuedBrokerEvent
}

// Manager coordinates native interactive Drivers, session pools, idle eviction,
// pending human interactions, streaming coalescing, and policy enforcement.
type Manager struct {
	cfg       *config.Config
	state     *store.StateStore
	drivers   map[string]Driver
	callbacks ManagerCallbacks

	nowFunc            func() time.Time
	streamThrottle     time.Duration
	idleCheckPeriod    time.Duration
	catalogCacheTTL    time.Duration
	cancelGraceTimeout time.Duration

	mu           sync.Mutex
	sessions     map[SessionKey]*managedSession
	opening      map[SessionKey]chan struct{}
	catalogCache map[catalogCacheKey]catalogCacheEntry
	stopping     bool

	brokerDialMu          sync.Mutex
	brokerMu              sync.Mutex
	brokerStopping        bool
	brokerDispatchWG      sync.WaitGroup
	brokerEnabled         bool
	brokerOpts            broker.SpawnOptions
	brokerClient          *broker.Client
	brokerAttachingClient *broker.Client
	brokerGen             atomic.Uint64
	brokerClientGen       uint64
	brokerConns           map[string]*jsonrpcConn
	brokerDialHolding     bool
	brokerHoldingProcs    map[string]struct{}
	brokerQueuedByProc    map[string][]queuedBrokerEvent
	botBroker             botBrokerState

	listenersMu                  sync.RWMutex
	activityListeners            []func(key SessionKey, act protocol.LiveActivity)
	turnFinishedListeners        []func(key SessionKey, err error)
	interactionListeners         []func(key SessionKey, item protocol.PendingInteraction)
	interactionResolvedListeners []func(key SessionKey, interactionID string)
	permissionDecisionListeners  []func(key SessionKey, dec PermissionDecision)

	baseCtx    context.Context
	baseCancel context.CancelFunc
	bgWG       sync.WaitGroup
}

func NewManager(
	cfg *config.Config,
	st *store.StateStore,
	driverList []Driver,
	cb ManagerCallbacks,
) *Manager {
	if cfg == nil {
		cfg = &config.Config{}
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	m := &Manager{
		cfg:                cfg,
		state:              st,
		drivers:            make(map[string]Driver),
		callbacks:          cb,
		nowFunc:            time.Now,
		streamThrottle:     defaultStreamThrottle,
		idleCheckPeriod:    defaultIdleCheckPeriod,
		catalogCacheTTL:    defaultCatalogCacheTTL,
		cancelGraceTimeout: defaultCancelGraceTimeout,
		sessions:           make(map[SessionKey]*managedSession),
		opening:            make(map[SessionKey]chan struct{}),
		catalogCache:       make(map[catalogCacheKey]catalogCacheEntry),
		brokerConns:        make(map[string]*jsonrpcConn),
		botBroker: botBrokerState{
			conns: make(map[string]*jsonrpcConn),
		},
		baseCtx:    baseCtx,
		baseCancel: baseCancel,
	}
	for _, d := range driverList {
		if d == nil {
			continue
		}
		name := strings.TrimSpace(d.AgentType())
		if name == "" {
			continue
		}
		d.SetCallbacks(DriverCallbacks{
			OnConfigChanged:        m.handleConfigChanged,
			OnCommandsChanged:      m.handleCommandsChanged,
			OnActivity:             m.handleActivity,
			OnTurnStarted:          m.handleTurnStarted,
			OnContentDelta:         m.handleContentDelta,
			OnSegmentBoundary:      m.handleSegmentBoundary,
			OnInteractionRequested: m.handleInteractionRequested,
			OnInteractionResolved:  m.handleInteractionResolved,
			OnTurnFinished:         m.handleTurnFinished,
			OnReplayDegraded:       m.handleReplayDegraded,
			OnProcessExited:        m.handleProcessExited,
			OnAutoApproved:           m.handleAutoApproved,
			OnPermissionDecision:     m.handlePermissionDecision,
			CheckAdapterStillRunning: m.checkAdapterStillRunning,
		})
		m.drivers[name] = d
	}
	return m
}

func (m *Manager) now() time.Time {
	if m.nowFunc != nil {
		return m.nowFunc()
	}
	return time.Now()
}

// Start runs the background idle eviction loop until ctx is canceled or Shutdown is called.
func (m *Manager) Start(ctx context.Context) {
	period := m.idleCheckPeriod
	if period <= 0 {
		period = defaultIdleCheckPeriod
	}
	m.bgWG.Add(1)
	go func() {
		defer m.bgWG.Done()
		ticker := time.NewTicker(period)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-m.baseCtx.Done():
				return
			case <-ticker.C:
				m.EvictIdleSessions(ctx)
			}
		}
	}()
}

// Shutdown stops background loops, cancels pending stream timers, and shuts down all drivers.
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		return
	}
	m.stopping = true
	for _, ms := range m.sessions {
		ms.stopTimersLocked()
	}
	drivers := make([]Driver, 0, len(m.drivers))
	for _, d := range m.drivers {
		drivers = append(drivers, d)
	}
	m.mu.Unlock()

	m.brokerMu.Lock()
	m.brokerStopping = true
	m.brokerMu.Unlock()
	m.brokerDispatchWG.Wait()

	m.baseCancel()
	m.bgWG.Wait()

	shutCtx := ctx
	if shutCtx == nil {
		var cancel context.CancelFunc
		shutCtx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	for _, d := range drivers {
		_ = d.Shutdown(shutCtx)
	}

	m.brokerMu.Lock()
	m.brokerClientGen = m.brokerGen.Add(1)
	client := m.brokerClient
	m.brokerClient = nil
	m.brokerAttachingClient = nil
	m.brokerConns = make(map[string]*jsonrpcConn)
	m.brokerDialHolding = false
	m.brokerHoldingProcs = nil
	m.brokerQueuedByProc = nil
	m.botBroker.clientGen = m.brokerGen.Add(1)
	botClient := m.botBroker.client
	m.botBroker.client = nil
	m.botBroker.attachingClient = nil
	m.botBroker.conns = make(map[string]*jsonrpcConn)
	m.botBroker.dialHolding = false
	m.botBroker.holdingProcs = nil
	m.botBroker.queuedByProc = nil
	m.brokerMu.Unlock()

	if client != nil {
		_ = client.Close()
	}
	if botClient != nil {
		_ = botClient.Close()
	}
}

// SetBrokerConfig enables detached runtime broker mode and wires broker providers into
// every registered BrokerAttachableDriver (and BotBrokerAwareDriver for the dedicated Bot broker).
func (m *Manager) SetBrokerConfig(opts broker.SpawnOptions) {
	m.brokerMu.Lock()
	m.brokerEnabled = true
	m.brokerOpts = opts
	if m.brokerConns == nil {
		m.brokerConns = make(map[string]*jsonrpcConn)
	}
	if !m.botBroker.enabled {
		m.botBroker.enabled = true
		m.botBroker.opts = broker.SpawnOptions{
			ConfigDir:  opts.ConfigDir,
			Executable: opts.Executable,
			BotMode:    true,
		}
	}
	if m.botBroker.conns == nil {
		m.botBroker.conns = make(map[string]*jsonrpcConn)
	}
	m.brokerMu.Unlock()

	m.mu.Lock()
	drivers := make([]Driver, 0, len(m.drivers))
	for _, d := range m.drivers {
		drivers = append(drivers, d)
	}
	m.mu.Unlock()

	for _, d := range drivers {
		if bad, ok := d.(BrokerAttachableDriver); ok {
			bad.SetBrokerProvider(m.ensureBrokerClient, m.registerBrokerConn, m.unregisterBrokerConn)
		}
		if bba, ok := d.(BotBrokerAwareDriver); ok {
			bba.SetBotBrokerProvider(m.ensureBotBrokerClient, m.registerBotBrokerConn, m.unregisterBotBrokerConn)
		}
	}
}

// SetBotBrokerConfig configures custom SpawnOptions for the dedicated Bot runtime broker
// (defaulting to runtime-broker-bot-v1.sock when SetBrokerConfig is used).
func (m *Manager) SetBotBrokerConfig(opts broker.SpawnOptions) {
	opts.BotMode = true
	m.brokerMu.Lock()
	m.botBroker.enabled = true
	m.botBroker.opts = opts
	if m.botBroker.conns == nil {
		m.botBroker.conns = make(map[string]*jsonrpcConn)
	}
	m.brokerMu.Unlock()

	m.mu.Lock()
	drivers := make([]Driver, 0, len(m.drivers))
	for _, d := range m.drivers {
		drivers = append(drivers, d)
	}
	m.mu.Unlock()

	for _, d := range drivers {
		if bba, ok := d.(BotBrokerAwareDriver); ok {
			bba.SetBotBrokerProvider(m.ensureBotBrokerClient, m.registerBotBrokerConn, m.unregisterBotBrokerConn)
		}
	}
}

func (m *Manager) registerBrokerConn(procID string, conn *jsonrpcConn) {
	if procID == "" || conn == nil {
		return
	}
	m.brokerMu.Lock()
	bc := conn.BrokerClient()
	if bc == nil || (bc != m.brokerClient && bc != m.brokerAttachingClient) {
		m.brokerMu.Unlock()
		if m.isStopping() {
			conn.Detach()
		} else {
			conn.TriggerRemoteExit(fmt.Errorf("runtime broker disconnected"))
		}
		return
	}
	if m.brokerConns == nil {
		m.brokerConns = make(map[string]*jsonrpcConn)
	}
	m.brokerConns[procID] = conn
	m.brokerMu.Unlock()
}

func (m *Manager) unregisterBrokerConn(procID string, conn *jsonrpcConn) {
	if procID == "" {
		return
	}
	m.brokerMu.Lock()
	if cur, ok := m.brokerConns[procID]; ok && (conn == nil || cur == conn) {
		delete(m.brokerConns, procID)
	}
	m.brokerMu.Unlock()
}

func (m *Manager) registerBotBrokerConn(procID string, conn *jsonrpcConn) {
	if procID == "" || conn == nil {
		return
	}
	m.brokerMu.Lock()
	bc := conn.BrokerClient()
	if bc == nil || (bc != m.botBroker.client && bc != m.botBroker.attachingClient) {
		m.brokerMu.Unlock()
		if m.isStopping() {
			conn.Detach()
		} else {
			conn.TriggerRemoteExit(fmt.Errorf("bot runtime broker disconnected"))
		}
		return
	}
	if m.botBroker.conns == nil {
		m.botBroker.conns = make(map[string]*jsonrpcConn)
	}
	m.botBroker.conns[procID] = conn
	m.brokerMu.Unlock()
}

func (m *Manager) unregisterBotBrokerConn(procID string, conn *jsonrpcConn) {
	if procID == "" {
		return
	}
	m.brokerMu.Lock()
	if cur, ok := m.botBroker.conns[procID]; ok && (conn == nil || cur == conn) {
		delete(m.botBroker.conns, procID)
	}
	m.brokerMu.Unlock()
}

func isBrokerUnavailableErr(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}

func (m *Manager) brokerSocketPathLocked() string {
	sockPath := strings.TrimSpace(m.brokerOpts.SocketPath)
	if sockPath == "" {
		sockPath = broker.DefaultSocketPath(m.brokerOpts.ConfigDir)
	}
	return sockPath
}

func (m *Manager) botBrokerSocketPathLocked() string {
	sockPath := strings.TrimSpace(m.botBroker.opts.SocketPath)
	if sockPath == "" {
		cfgDir := m.botBroker.opts.ConfigDir
		if strings.TrimSpace(cfgDir) == "" {
			cfgDir = m.brokerOpts.ConfigDir
		}
		sockPath = broker.DefaultBotSocketPath(cfgDir)
	}
	return sockPath
}

func (m *Manager) isStopping() bool {
	m.mu.Lock()
	stopping := m.stopping
	m.mu.Unlock()
	return stopping
}

func (m *Manager) brokerClientHandlers(gen uint64) broker.ClientHandlers {
	return broker.ClientHandlers{
		ManualAck: true,
		OnStdout: func(procID string, seq uint64, line []byte, _ bool) {
			lineCopy := append([]byte(nil), line...)
			m.brokerMu.Lock()
			if m.brokerClientGen != gen || m.brokerStopping {
				m.brokerMu.Unlock()
				return
			}
			_, holding := m.brokerHoldingProcs[procID]
			if m.brokerDialHolding || holding {
				if m.brokerQueuedByProc == nil {
					m.brokerQueuedByProc = make(map[string][]queuedBrokerEvent)
				}
				m.brokerQueuedByProc[procID] = append(m.brokerQueuedByProc[procID], queuedBrokerEvent{
					kind:   brokerEvStdout,
					procID: procID,
					seq:    seq,
					line:   lineCopy,
				})
				var bypassConn *jsonrpcConn
				if !m.brokerDialHolding && holding {
					if conn := m.brokerConns[procID]; conn != nil && isPostAttachClientResponse(lineCopy, conn.InitialIDFloor()) {
						bypassConn = conn
					}
				}
				m.brokerMu.Unlock()
				if bypassConn != nil {
					// Immediately unblock post-attach synchronous client RPCs (e.g. CancelTurn/CloseSession
					// during startup rehydration) without advancing lastSeq or broker Ack past unreplayed frames.
					bypassConn.InjectIncomingLine(lineCopy)
				}
				return
			}
			conn := m.brokerConns[procID]
			if conn != nil {
				m.brokerDispatchWG.Add(1)
			}
			m.brokerMu.Unlock()
			if conn != nil {
				defer m.brokerDispatchWG.Done()
				if !m.isStopping() && conn.InjectIncomingLineWithSeq(seq, lineCopy) {
					if !m.isStopping() {
						if bc := conn.BrokerClient(); bc != nil {
							bc.RecordAck(procID, seq)
						}
					}
				}
			}
		},
		OnStderr: func(procID, line string) {
			m.brokerMu.Lock()
			if m.brokerClientGen != gen || m.brokerStopping {
				m.brokerMu.Unlock()
				return
			}
			_, holding := m.brokerHoldingProcs[procID]
			if m.brokerDialHolding || holding {
				if m.brokerQueuedByProc == nil {
					m.brokerQueuedByProc = make(map[string][]queuedBrokerEvent)
				}
				m.brokerQueuedByProc[procID] = append(m.brokerQueuedByProc[procID], queuedBrokerEvent{
					kind:       brokerEvStderr,
					procID:     procID,
					stderrLine: line,
				})
				m.brokerMu.Unlock()
				return
			}
			conn := m.brokerConns[procID]
			m.brokerMu.Unlock()
			if conn != nil {
				conn.AppendStderrLine(line)
			}
		},
		OnProcExited: func(procID, agentType string, sessionIDs []string, exitErr string) {
			m.brokerMu.Lock()
			if m.brokerClientGen != gen || m.brokerStopping {
				m.brokerMu.Unlock()
				return
			}
			_, holding := m.brokerHoldingProcs[procID]
			if m.brokerDialHolding || holding {
				if m.brokerQueuedByProc == nil {
					m.brokerQueuedByProc = make(map[string][]queuedBrokerEvent)
				}
				m.brokerQueuedByProc[procID] = append(m.brokerQueuedByProc[procID], queuedBrokerEvent{
					kind:       brokerEvExited,
					procID:     procID,
					agentType:  agentType,
					sessionIDs: append([]string(nil), sessionIDs...),
					exitErr:    exitErr,
				})
				m.brokerMu.Unlock()
				return
			}
			conn := m.brokerConns[procID]
			delete(m.brokerConns, procID)
			m.brokerMu.Unlock()
			if conn != nil {
				var err error = io.EOF
				if msg := strings.TrimSpace(exitErr); msg != "" {
					err = errors.New(msg)
				}
				conn.TriggerRemoteExit(err)
			}
		},
		OnDisconnected: func(err error) {
			m.brokerMu.Lock()
			if m.brokerClientGen != gen || m.brokerStopping {
				m.brokerMu.Unlock()
				return
			}
			// Invalidate gen so a racing Dial/DialOrSpawn cannot cache this already-dead client.
			m.brokerClientGen = m.brokerGen.Add(1)
			m.brokerClient = nil
			m.brokerAttachingClient = nil
			m.brokerDialHolding = false
			m.brokerHoldingProcs = nil
			m.brokerQueuedByProc = nil
			conns := make([]*jsonrpcConn, 0, len(m.brokerConns))
			for procID, conn := range m.brokerConns {
				if conn != nil {
					conns = append(conns, conn)
				}
				delete(m.brokerConns, procID)
			}
			m.brokerMu.Unlock()

			disconnectErr := io.EOF
			if err != nil {
				disconnectErr = fmt.Errorf("runtime broker disconnected: %w", err)
			}
			for _, conn := range conns {
				conn.TriggerRemoteExit(disconnectErr)
			}
		},
	}
}

func (m *Manager) ensureBrokerClient(ctx context.Context) (*broker.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.brokerMu.Lock()
	if m.brokerClient != nil {
		c := m.brokerClient
		m.brokerMu.Unlock()
		return c, nil
	}
	if !m.brokerEnabled {
		m.brokerMu.Unlock()
		return nil, fmt.Errorf("runtime broker is not configured")
	}
	opts := m.brokerOpts
	m.brokerMu.Unlock()

	m.brokerDialMu.Lock()
	defer m.brokerDialMu.Unlock()

	m.brokerMu.Lock()
	if m.brokerClient != nil {
		c := m.brokerClient
		m.brokerMu.Unlock()
		return c, nil
	}
	if !m.brokerEnabled {
		m.brokerMu.Unlock()
		return nil, fmt.Errorf("runtime broker is not configured")
	}
	opts = m.brokerOpts
	m.brokerMu.Unlock()

	m.mu.Lock()
	stopping := m.stopping
	m.mu.Unlock()
	if stopping {
		return nil, fmt.Errorf("runtime manager is stopping")
	}

	gen := m.brokerGen.Add(1)
	m.brokerMu.Lock()
	m.brokerClientGen = gen
	sockPath := m.brokerSocketPathLocked()
	m.brokerMu.Unlock()

	client, welcome, err := broker.DialOrSpawn(ctx, opts, m.brokerClientHandlers(gen))
	if err != nil {
		return nil, err
	}
	ver := version.Current()
	if !m.isStopping() && broker.IsStaleWelcome(welcome, ver.Version, ver.Commit) && len(welcome.Procs) == 0 && len(welcome.ExitedTombstones) == 0 {
		log.Printf("runtime: rolling over idle stale runtime-broker (pid=%d version=%q commit=%q)", welcome.BrokerPID, welcome.BinaryVersion, welcome.BinaryCommit)
		gen = m.brokerGen.Add(1)
		m.brokerMu.Lock()
		m.brokerClientGen = gen
		m.brokerMu.Unlock()
		stopAndCloseStaleBroker(ctx, client, sockPath)
		if m.isStopping() {
			return nil, fmt.Errorf("runtime manager is stopping")
		}
		client, _, err = broker.DialOrSpawn(ctx, opts, m.brokerClientHandlers(gen))
		if err != nil {
			return nil, err
		}
	}

	m.mu.Lock()
	stopping = m.stopping
	m.mu.Unlock()
	m.brokerMu.Lock()
	if stopping || m.brokerClientGen != gen {
		m.brokerMu.Unlock()
		_ = client.Close()
		return nil, fmt.Errorf("runtime broker disconnected during connect")
	}
	m.brokerClient = client
	m.brokerMu.Unlock()
	return client, nil
}

func (m *Manager) botBrokerClientHandlers(gen uint64) broker.ClientHandlers {
	return broker.ClientHandlers{
		ManualAck: true,
		OnStdout: func(procID string, seq uint64, line []byte, _ bool) {
			lineCopy := append([]byte(nil), line...)
			m.brokerMu.Lock()
			if m.botBroker.clientGen != gen || m.brokerStopping {
				m.brokerMu.Unlock()
				return
			}
			_, holding := m.botBroker.holdingProcs[procID]
			if m.botBroker.dialHolding || holding {
				if m.botBroker.queuedByProc == nil {
					m.botBroker.queuedByProc = make(map[string][]queuedBrokerEvent)
				}
				m.botBroker.queuedByProc[procID] = append(m.botBroker.queuedByProc[procID], queuedBrokerEvent{
					kind:   brokerEvStdout,
					procID: procID,
					seq:    seq,
					line:   lineCopy,
				})
				var bypassConn *jsonrpcConn
				if !m.botBroker.dialHolding && holding {
					if conn := m.botBroker.conns[procID]; conn != nil && isPostAttachClientResponse(lineCopy, conn.InitialIDFloor()) {
						bypassConn = conn
					}
				}
				m.brokerMu.Unlock()
				if bypassConn != nil {
					bypassConn.InjectIncomingLine(lineCopy)
				}
				return
			}
			conn := m.botBroker.conns[procID]
			if conn != nil {
				m.brokerDispatchWG.Add(1)
			}
			m.brokerMu.Unlock()
			if conn != nil {
				defer m.brokerDispatchWG.Done()
				if !m.isStopping() && conn.InjectIncomingLineWithSeq(seq, lineCopy) {
					if !m.isStopping() {
						if bc := conn.BrokerClient(); bc != nil {
							bc.RecordAck(procID, seq)
						}
					}
				}
			}
		},
		OnStderr: func(procID, line string) {
			m.brokerMu.Lock()
			if m.botBroker.clientGen != gen || m.brokerStopping {
				m.brokerMu.Unlock()
				return
			}
			_, holding := m.botBroker.holdingProcs[procID]
			if m.botBroker.dialHolding || holding {
				if m.botBroker.queuedByProc == nil {
					m.botBroker.queuedByProc = make(map[string][]queuedBrokerEvent)
				}
				m.botBroker.queuedByProc[procID] = append(m.botBroker.queuedByProc[procID], queuedBrokerEvent{
					kind:       brokerEvStderr,
					procID:     procID,
					stderrLine: line,
				})
				m.brokerMu.Unlock()
				return
			}
			conn := m.botBroker.conns[procID]
			m.brokerMu.Unlock()
			if conn != nil {
				conn.AppendStderrLine(line)
			}
		},
		OnProcExited: func(procID, agentType string, sessionIDs []string, exitErr string) {
			m.brokerMu.Lock()
			if m.botBroker.clientGen != gen || m.brokerStopping {
				m.brokerMu.Unlock()
				return
			}
			_, holding := m.botBroker.holdingProcs[procID]
			if m.botBroker.dialHolding || holding {
				if m.botBroker.queuedByProc == nil {
					m.botBroker.queuedByProc = make(map[string][]queuedBrokerEvent)
				}
				m.botBroker.queuedByProc[procID] = append(m.botBroker.queuedByProc[procID], queuedBrokerEvent{
					kind:       brokerEvExited,
					procID:     procID,
					agentType:  agentType,
					sessionIDs: append([]string(nil), sessionIDs...),
					exitErr:    exitErr,
				})
				m.brokerMu.Unlock()
				return
			}
			conn := m.botBroker.conns[procID]
			delete(m.botBroker.conns, procID)
			m.brokerMu.Unlock()
			if conn != nil {
				var err error = io.EOF
				if msg := strings.TrimSpace(exitErr); msg != "" {
					err = errors.New(msg)
				}
				conn.TriggerRemoteExit(err)
			}
		},
		OnDisconnected: func(err error) {
			m.brokerMu.Lock()
			if m.botBroker.clientGen != gen || m.brokerStopping {
				m.brokerMu.Unlock()
				return
			}
			m.botBroker.clientGen = m.brokerGen.Add(1)
			m.botBroker.client = nil
			m.botBroker.attachingClient = nil
			m.botBroker.dialHolding = false
			m.botBroker.holdingProcs = nil
			m.botBroker.queuedByProc = nil
			conns := make([]*jsonrpcConn, 0, len(m.botBroker.conns))
			for procID, conn := range m.botBroker.conns {
				if conn != nil {
					conns = append(conns, conn)
				}
				delete(m.botBroker.conns, procID)
			}
			m.brokerMu.Unlock()

			disconnectErr := io.EOF
			if err != nil {
				disconnectErr = fmt.Errorf("bot runtime broker disconnected: %w", err)
			}
			for _, conn := range conns {
				conn.TriggerRemoteExit(disconnectErr)
			}
		},
	}
}

func (m *Manager) ensureBotBrokerClient(ctx context.Context) (*broker.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.brokerMu.Lock()
	if m.botBroker.client != nil {
		c := m.botBroker.client
		m.brokerMu.Unlock()
		return c, nil
	}
	if !m.botBroker.enabled {
		m.brokerMu.Unlock()
		return nil, fmt.Errorf("bot runtime broker is not configured")
	}
	opts := m.botBroker.opts
	opts.BotMode = true
	m.brokerMu.Unlock()

	m.botBroker.dialMu.Lock()
	defer m.botBroker.dialMu.Unlock()

	m.brokerMu.Lock()
	if m.botBroker.client != nil {
		c := m.botBroker.client
		m.brokerMu.Unlock()
		return c, nil
	}
	if !m.botBroker.enabled {
		m.brokerMu.Unlock()
		return nil, fmt.Errorf("bot runtime broker is not configured")
	}
	opts = m.botBroker.opts
	opts.BotMode = true
	m.brokerMu.Unlock()

	m.mu.Lock()
	stopping := m.stopping
	m.mu.Unlock()
	if stopping {
		return nil, fmt.Errorf("runtime manager is stopping")
	}

	gen := m.brokerGen.Add(1)
	m.brokerMu.Lock()
	m.botBroker.clientGen = gen
	sockPath := m.botBrokerSocketPathLocked()
	m.brokerMu.Unlock()

	client, welcome, err := broker.DialOrSpawn(ctx, opts, m.botBrokerClientHandlers(gen))
	if err != nil {
		return nil, err
	}
	ver := version.Current()
	if !m.isStopping() && broker.IsStaleWelcome(welcome, ver.Version, ver.Commit) && len(welcome.Procs) == 0 && len(welcome.ExitedTombstones) == 0 {
		log.Printf("runtime: rolling over idle stale bot runtime-broker (pid=%d version=%q commit=%q)", welcome.BrokerPID, welcome.BinaryVersion, welcome.BinaryCommit)
		gen = m.brokerGen.Add(1)
		m.brokerMu.Lock()
		m.botBroker.clientGen = gen
		m.brokerMu.Unlock()
		stopAndCloseStaleBroker(ctx, client, sockPath)
		if m.isStopping() {
			return nil, fmt.Errorf("runtime manager is stopping")
		}
		client, _, err = broker.DialOrSpawn(ctx, opts, m.botBrokerClientHandlers(gen))
		if err != nil {
			return nil, err
		}
	}

	m.mu.Lock()
	stopping = m.stopping
	m.mu.Unlock()
	m.brokerMu.Lock()
	if stopping || m.botBroker.clientGen != gen {
		m.brokerMu.Unlock()
		_ = client.Close()
		return nil, fmt.Errorf("bot runtime broker disconnected during connect")
	}
	m.botBroker.client = client
	m.brokerMu.Unlock()
	return client, nil
}

// AttachExisting dials already-running runtime brokers (both the human broker
// runtime-broker-v1.sock and the dedicated Bot broker runtime-broker-bot-v1.sock)
// WITHOUT spawning new ones, and attaches any live CLI processes and sessions into
// registered drivers and m.sessions without replaying buffered frames yet.
func (m *Manager) AttachExisting(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	humanErr := m.attachExistingHuman(ctx)
	botErr := m.attachExistingBot(ctx)
	if humanErr != nil {
		return humanErr
	}
	return botErr
}

func (m *Manager) attachExistingHuman(ctx context.Context) error {
	m.brokerDialMu.Lock()
	defer m.brokerDialMu.Unlock()

	m.mu.Lock()
	stopping := m.stopping
	m.mu.Unlock()
	if stopping {
		return fmt.Errorf("runtime manager is stopping")
	}

	m.brokerMu.Lock()
	if !m.brokerEnabled || m.brokerClient != nil {
		m.brokerMu.Unlock()
		return nil
	}
	sockPath := m.brokerSocketPathLocked()
	gen := m.brokerGen.Add(1)
	m.brokerClientGen = gen
	m.brokerDialHolding = true
	m.brokerHoldingProcs = make(map[string]struct{})
	m.brokerQueuedByProc = make(map[string][]queuedBrokerEvent)
	m.brokerMu.Unlock()

	client, welcome, err := broker.Dial(ctx, sockPath, m.brokerClientHandlers(gen))
	if err != nil {
		m.brokerMu.Lock()
		if m.brokerClientGen == gen {
			m.brokerDialHolding = false
			m.brokerHoldingProcs = nil
			m.brokerQueuedByProc = nil
		}
		m.brokerMu.Unlock()
		if isBrokerUnavailableErr(err) {
			return nil
		}
		return err
	}

	m.mu.Lock()
	stopping = m.stopping
	m.mu.Unlock()
	ver := version.Current()
	if !stopping && broker.IsStaleWelcome(welcome, ver.Version, ver.Commit) && len(welcome.Procs) == 0 && len(welcome.ExitedTombstones) == 0 {
		m.brokerMu.Lock()
		genValid := m.brokerClientGen == gen
		if genValid {
			m.brokerClientGen = m.brokerGen.Add(1)
			m.brokerDialHolding = false
			m.brokerHoldingProcs = nil
			m.brokerQueuedByProc = nil
		}
		m.brokerMu.Unlock()
		if !genValid {
			_ = client.Close()
			return nil
		}
		log.Printf("runtime: stopping idle stale runtime-broker during attach (pid=%d version=%q commit=%q)", welcome.BrokerPID, welcome.BinaryVersion, welcome.BinaryCommit)
		stopAndCloseStaleBroker(ctx, client, sockPath)
		return nil
	}
	if broker.IsStaleWelcome(welcome, ver.Version, ver.Commit) {
		log.Printf("runtime: attached to older runtime-broker (pid=%d version=%q commit=%q) with %d live proc(s); will roll over once idle", welcome.BrokerPID, welcome.BinaryVersion, welcome.BinaryCommit, len(welcome.Procs))
	}
	m.brokerMu.Lock()
	if stopping || m.brokerClientGen != gen {
		if m.brokerClientGen == gen {
			m.brokerDialHolding = false
			m.brokerHoldingProcs = nil
			m.brokerQueuedByProc = nil
		}
		m.brokerMu.Unlock()
		_ = client.Close()
		return fmt.Errorf("runtime broker disconnected during attach")
	}
	m.brokerAttachingClient = client
	m.brokerMu.Unlock()

	m.mu.Lock()
	drivers := make(map[string]Driver, len(m.drivers))
	for name, d := range m.drivers {
		drivers[name] = d
	}
	m.mu.Unlock()

	now := m.now()
	aborted := false
	var insertedSessions []*managedSession
	for agentType, d := range drivers {
		if aborted {
			break
		}
		m.mu.Lock()
		stopping = m.stopping
		m.mu.Unlock()
		m.brokerMu.Lock()
		genValid := m.brokerClientGen == gen
		m.brokerMu.Unlock()
		if stopping || !genValid {
			aborted = true
			break
		}
		bad, ok := d.(BrokerAttachableDriver)
		if !ok {
			continue
		}
		reattached := bad.AttachFromBroker(client, welcome.Procs, welcome.ExitedTombstones)
		policy := m.policyFor(agentType)
		for _, rs := range reattached {
			sid := strings.TrimSpace(rs.SessionID)
			if sid == "" {
				continue
			}
			m.brokerMu.Lock()
			genValid = m.brokerClientGen == gen
			m.brokerMu.Unlock()
			if !genValid {
				aborted = true
				break
			}
			key := SessionKey{AgentType: agentType, SessionID: sid}
			cfg := m.normalizeSessionConfig(agentType, rs.Config, policy)
			cfg.RuntimeActive = true
			status := "idle"
			var act *protocol.LiveActivity
			if rs.Running {
				status = "running"
				act = &protocol.LiveActivity{
					Phase:     "thinking",
					Label:     "Continuing...",
					UpdatedAt: now.Unix(),
				}
			}
			var activeTurn *activeTurnState
			var liveRev uint64
			if rs.ActiveTurn != nil {
				activeTurn = restoreActiveTurnState(rs.ActiveTurn)
				liveRev = rs.ActiveTurn.LiveRevision
				if activeTurn.turnID == "" && rs.TurnID != "" {
					activeTurn.turnID = rs.TurnID
				}
				if activeTurn.turnBaseSeq == 0 {
					baseSeq, _ := m.lookupSessionSeqWatermark(key)
					activeTurn.turnBaseSeq = baseSeq
				}
			} else if rs.Running || rs.TurnID != "" {
				baseSeq, _ := m.lookupSessionSeqWatermark(key)
				activeTurn = &activeTurnState{
					turnID:      rs.TurnID,
					turnBaseSeq: baseSeq,
				}
			}
			ms := &managedSession{
				key:             key,
				projectPath:     rs.ProjectPath,
				appDataDir:      rs.AppDataDir,
				useBotBroker:    rs.UseBotBroker,
				config:          cfg,
				commands:        cloneSlashCommands(rs.Commands),
				status:          status,
				hasExecutedTurn: rs.Running,
				activity:        act,
				liveRevision:    liveRev,
				activeTurn:      activeTurn,
				pending:         make(map[string]protocol.PendingInteraction),
				resolving:       make(map[string]bool),
				lastActiveAt:    now,
			}
			m.mu.Lock()
			if m.stopping {
				m.mu.Unlock()
				aborted = true
				break
			}
			m.sessions[key] = ms
			insertedSessions = append(insertedSessions, ms)
			m.mu.Unlock()
		}
	}

	m.mu.Lock()
	stopping = m.stopping
	m.mu.Unlock()
	m.brokerMu.Lock()
	m.brokerAttachingClient = nil
	if aborted || stopping || m.brokerClientGen != gen {
		if m.brokerClientGen == gen {
			m.brokerDialHolding = false
			m.brokerHoldingProcs = nil
			m.brokerQueuedByProc = nil
		}
		var orphanConns []*jsonrpcConn
		for procID, conn := range m.brokerConns {
			if conn != nil && conn.BrokerClient() == client {
				orphanConns = append(orphanConns, conn)
				delete(m.brokerConns, procID)
			}
		}
		m.brokerMu.Unlock()

		m.mu.Lock()
		stopping = stopping || m.stopping
		for _, ms := range insertedSessions {
			if cur, ok := m.sessions[ms.key]; ok && cur == ms {
				cur.stopTimersLocked()
				delete(m.sessions, ms.key)
			}
		}
		m.mu.Unlock()

		if stopping {
			for _, conn := range orphanConns {
				conn.Detach()
			}
		} else {
			disconnectErr := fmt.Errorf("runtime broker disconnected during attach")
			for _, conn := range orphanConns {
				conn.TriggerRemoteExit(disconnectErr)
			}
		}
		_ = client.Close()
		return fmt.Errorf("runtime broker disconnected during attach")
	}
	for _, p := range welcome.Procs {
		if m.brokerConns[p.ProcID] != nil {
			m.brokerHoldingProcs[p.ProcID] = struct{}{}
		}
	}
	for procID := range m.brokerQueuedByProc {
		if _, held := m.brokerHoldingProcs[procID]; !held {
			delete(m.brokerQueuedByProc, procID)
		}
	}
	m.brokerDialHolding = false
	m.brokerClient = client
	m.brokerMu.Unlock()
	return nil
}

func (m *Manager) attachExistingBot(ctx context.Context) error {
	m.botBroker.dialMu.Lock()
	defer m.botBroker.dialMu.Unlock()

	m.mu.Lock()
	stopping := m.stopping
	m.mu.Unlock()
	if stopping {
		return fmt.Errorf("runtime manager is stopping")
	}

	m.brokerMu.Lock()
	if !m.botBroker.enabled || m.botBroker.client != nil {
		m.brokerMu.Unlock()
		return nil
	}
	sockPath := m.botBrokerSocketPathLocked()
	gen := m.brokerGen.Add(1)
	m.botBroker.clientGen = gen
	m.botBroker.dialHolding = true
	m.botBroker.holdingProcs = make(map[string]struct{})
	m.botBroker.queuedByProc = make(map[string][]queuedBrokerEvent)
	m.brokerMu.Unlock()

	client, welcome, err := broker.Dial(ctx, sockPath, m.botBrokerClientHandlers(gen))
	if err != nil {
		m.brokerMu.Lock()
		if m.botBroker.clientGen == gen {
			m.botBroker.dialHolding = false
			m.botBroker.holdingProcs = nil
			m.botBroker.queuedByProc = nil
		}
		m.brokerMu.Unlock()
		if isBrokerUnavailableErr(err) {
			return nil
		}
		return err
	}

	m.mu.Lock()
	stopping = m.stopping
	m.mu.Unlock()
	ver := version.Current()
	if !stopping && broker.IsStaleWelcome(welcome, ver.Version, ver.Commit) && len(welcome.Procs) == 0 && len(welcome.ExitedTombstones) == 0 {
		m.brokerMu.Lock()
		genValid := m.botBroker.clientGen == gen
		if genValid {
			m.botBroker.clientGen = m.brokerGen.Add(1)
			m.botBroker.dialHolding = false
			m.botBroker.holdingProcs = nil
			m.botBroker.queuedByProc = nil
		}
		m.brokerMu.Unlock()
		if !genValid {
			_ = client.Close()
			return nil
		}
		log.Printf("runtime: stopping idle stale bot runtime-broker during attach (pid=%d version=%q commit=%q)", welcome.BrokerPID, welcome.BinaryVersion, welcome.BinaryCommit)
		stopAndCloseStaleBroker(ctx, client, sockPath)
		return nil
	}
	if broker.IsStaleWelcome(welcome, ver.Version, ver.Commit) {
		log.Printf("runtime: attached to older bot runtime-broker (pid=%d version=%q commit=%q) with %d live proc(s); will roll over once idle", welcome.BrokerPID, welcome.BinaryVersion, welcome.BinaryCommit, len(welcome.Procs))
	}
	m.brokerMu.Lock()
	if stopping || m.botBroker.clientGen != gen {
		if m.botBroker.clientGen == gen {
			m.botBroker.dialHolding = false
			m.botBroker.holdingProcs = nil
			m.botBroker.queuedByProc = nil
		}
		m.brokerMu.Unlock()
		_ = client.Close()
		return fmt.Errorf("bot runtime broker disconnected during attach")
	}
	m.botBroker.attachingClient = client
	m.brokerMu.Unlock()

	m.mu.Lock()
	drivers := make(map[string]Driver, len(m.drivers))
	for name, d := range m.drivers {
		drivers[name] = d
	}
	m.mu.Unlock()

	now := m.now()
	aborted := false
	var insertedSessions []*managedSession
	for agentType, d := range drivers {
		if aborted {
			break
		}
		m.mu.Lock()
		stopping = m.stopping
		m.mu.Unlock()
		m.brokerMu.Lock()
		genValid := m.botBroker.clientGen == gen
		m.brokerMu.Unlock()
		if stopping || !genValid {
			aborted = true
			break
		}
		bba, ok := d.(BotBrokerAwareDriver)
		if !ok {
			continue
		}
		reattached := bba.AttachFromBotBroker(client, welcome.Procs, welcome.ExitedTombstones)
		policy := m.policyFor(agentType)
		for _, rs := range reattached {
			sid := strings.TrimSpace(rs.SessionID)
			if sid == "" {
				continue
			}
			m.brokerMu.Lock()
			genValid = m.botBroker.clientGen == gen
			m.brokerMu.Unlock()
			if !genValid {
				aborted = true
				break
			}
			key := SessionKey{AgentType: agentType, SessionID: sid}
			cfg := m.normalizeSessionConfig(agentType, rs.Config, policy)
			cfg.RuntimeActive = true
			status := "idle"
			var act *protocol.LiveActivity
			if rs.Running {
				status = "running"
				act = &protocol.LiveActivity{
					Phase:     "thinking",
					Label:     "Continuing...",
					UpdatedAt: now.Unix(),
				}
			}
			var activeTurn *activeTurnState
			var liveRev uint64
			if rs.ActiveTurn != nil {
				activeTurn = restoreActiveTurnState(rs.ActiveTurn)
				liveRev = rs.ActiveTurn.LiveRevision
				if activeTurn.turnID == "" && rs.TurnID != "" {
					activeTurn.turnID = rs.TurnID
				}
				if activeTurn.turnBaseSeq == 0 {
					baseSeq, _ := m.lookupSessionSeqWatermark(key)
					activeTurn.turnBaseSeq = baseSeq
				}
			} else if rs.Running || rs.TurnID != "" {
				baseSeq, _ := m.lookupSessionSeqWatermark(key)
				activeTurn = &activeTurnState{
					turnID:      rs.TurnID,
					turnBaseSeq: baseSeq,
				}
			}
			ms := &managedSession{
				key:             key,
				projectPath:     rs.ProjectPath,
				appDataDir:      rs.AppDataDir,
				useBotBroker:    rs.UseBotBroker,
				config:          cfg,
				commands:        cloneSlashCommands(rs.Commands),
				status:          status,
				hasExecutedTurn: rs.Running,
				activity:        act,
				liveRevision:    liveRev,
				activeTurn:      activeTurn,
				pending:         make(map[string]protocol.PendingInteraction),
				resolving:       make(map[string]bool),
				lastActiveAt:    now,
			}
			m.mu.Lock()
			if m.stopping {
				m.mu.Unlock()
				aborted = true
				break
			}
			m.sessions[key] = ms
			insertedSessions = append(insertedSessions, ms)
			m.mu.Unlock()
		}
	}

	m.mu.Lock()
	stopping = m.stopping
	m.mu.Unlock()
	m.brokerMu.Lock()
	m.botBroker.attachingClient = nil
	if aborted || stopping || m.botBroker.clientGen != gen {
		if m.botBroker.clientGen == gen {
			m.botBroker.dialHolding = false
			m.botBroker.holdingProcs = nil
			m.botBroker.queuedByProc = nil
		}
		var orphanConns []*jsonrpcConn
		for procID, conn := range m.botBroker.conns {
			if conn != nil && conn.BrokerClient() == client {
				orphanConns = append(orphanConns, conn)
				delete(m.botBroker.conns, procID)
			}
		}
		m.brokerMu.Unlock()

		m.mu.Lock()
		stopping = stopping || m.stopping
		for _, ms := range insertedSessions {
			if cur, ok := m.sessions[ms.key]; ok && cur == ms {
				cur.stopTimersLocked()
				delete(m.sessions, ms.key)
			}
		}
		m.mu.Unlock()

		if stopping {
			for _, conn := range orphanConns {
				conn.Detach()
			}
		} else {
			disconnectErr := fmt.Errorf("bot runtime broker disconnected during attach")
			for _, conn := range orphanConns {
				conn.TriggerRemoteExit(disconnectErr)
			}
		}
		_ = client.Close()
		return fmt.Errorf("bot runtime broker disconnected during attach")
	}
	for _, p := range welcome.Procs {
		if m.botBroker.conns[p.ProcID] != nil {
			m.botBroker.holdingProcs[p.ProcID] = struct{}{}
		}
	}
	for procID := range m.botBroker.queuedByProc {
		if _, held := m.botBroker.holdingProcs[procID]; !held {
			delete(m.botBroker.queuedByProc, procID)
		}
	}
	m.botBroker.dialHolding = false
	m.botBroker.client = client
	m.brokerMu.Unlock()
	return nil
}

// ReplayBuffered replays buffered stdout frames, pending server requests, and tombstones
// from the broker after TaskHub and UI listeners are registered, drains any live events
// queued during attach, and notifies OnSessionUpdated for reattached sessions.
func (m *Manager) ReplayBuffered(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.brokerMu.Lock()
	client := m.brokerClient
	heldProcs := make([]string, 0, len(m.brokerHoldingProcs))
	for procID := range m.brokerHoldingProcs {
		heldProcs = append(heldProcs, procID)
	}
	botClient := m.botBroker.client
	botHeldProcs := make([]string, 0, len(m.botBroker.holdingProcs))
	for procID := range m.botBroker.holdingProcs {
		botHeldProcs = append(botHeldProcs, procID)
	}
	m.brokerMu.Unlock()

	if client != nil || botClient != nil {
		m.mu.Lock()
		drivers := make([]Driver, 0, len(m.drivers))
		for _, d := range m.drivers {
			drivers = append(drivers, d)
		}
		m.mu.Unlock()

		for _, d := range drivers {
			if m.isStopping() {
				return
			}
			if bad, ok := d.(BrokerAttachableDriver); ok {
				if client != nil {
					_ = bad.ReplayFromBroker(ctx, client)
				}
				if botClient != nil {
					_ = bad.ReplayFromBroker(ctx, botClient)
				}
			}
		}
	}

	// Drain any live events that arrived while held, preserving strict FIFO order per procID.
	for _, procID := range heldProcs {
		if m.isStopping() {
			return
		}
		for {
			if m.isStopping() {
				return
			}
			m.brokerMu.Lock()
			queued := m.brokerQueuedByProc[procID]
			if len(queued) == 0 {
				delete(m.brokerQueuedByProc, procID)
				delete(m.brokerHoldingProcs, procID)
				m.brokerMu.Unlock()
				break
			}
			delete(m.brokerQueuedByProc, procID)
			m.brokerMu.Unlock()

			for _, ev := range queued {
				if m.isStopping() {
					return
				}
				m.dispatchQueuedBrokerEvent(ev, false)
			}
		}
	}

	for _, procID := range botHeldProcs {
		if m.isStopping() {
			return
		}
		for {
			if m.isStopping() {
				return
			}
			m.brokerMu.Lock()
			queued := m.botBroker.queuedByProc[procID]
			if len(queued) == 0 {
				delete(m.botBroker.queuedByProc, procID)
				delete(m.botBroker.holdingProcs, procID)
				m.brokerMu.Unlock()
				break
			}
			delete(m.botBroker.queuedByProc, procID)
			m.brokerMu.Unlock()

			for _, ev := range queued {
				if m.isStopping() {
					return
				}
				m.dispatchQueuedBrokerEvent(ev, true)
			}
		}
	}

	if !m.isStopping() && m.callbacks.OnSessionUpdated != nil {
		m.mu.Lock()
		keys := make([]SessionKey, 0, len(m.sessions))
		for k := range m.sessions {
			keys = append(keys, k)
		}
		m.mu.Unlock()
		for _, k := range keys {
			m.callbacks.OnSessionUpdated(ctx, k.AgentType, k.SessionID)
		}
	}
}

func (m *Manager) dispatchQueuedBrokerEvent(ev queuedBrokerEvent, botBroker bool) {
	m.brokerMu.Lock()
	if m.brokerStopping {
		m.brokerMu.Unlock()
		return
	}
	var conn *jsonrpcConn
	if botBroker {
		conn = m.botBroker.conns[ev.procID]
		if ev.kind == brokerEvExited {
			delete(m.botBroker.conns, ev.procID)
		}
	} else {
		conn = m.brokerConns[ev.procID]
		if ev.kind == brokerEvExited {
			delete(m.brokerConns, ev.procID)
		}
	}
	trackDispatch := conn != nil && ev.kind == brokerEvStdout
	if trackDispatch {
		m.brokerDispatchWG.Add(1)
	}
	m.brokerMu.Unlock()
	if trackDispatch {
		defer m.brokerDispatchWG.Done()
	}
	if conn == nil {
		return
	}
	switch ev.kind {
	case brokerEvStdout:
		if !m.isStopping() && conn.InjectIncomingLineWithSeqWaitReady(ev.seq, ev.line) {
			if !m.isStopping() {
				if bc := conn.BrokerClient(); bc != nil {
					bc.RecordAck(ev.procID, ev.seq)
				}
			}
		}
	case brokerEvStderr:
		conn.AppendStderrLine(ev.stderrLine)
	case brokerEvExited:
		var err error = io.EOF
		if msg := strings.TrimSpace(ev.exitErr); msg != "" {
			err = errors.New(msg)
		}
		conn.TriggerRemoteExit(err)
	}
}

// HasLiveSession reports whether agentType/sessionID is currently tracked as an active runtime session.
func (m *Manager) HasLiveSession(agentType, sessionID string) bool {
	if m == nil {
		return false
	}
	key := SessionKey{AgentType: strings.TrimSpace(agentType), SessionID: strings.TrimSpace(sessionID)}
	if key.AgentType == "" || key.SessionID == "" {
		return false
	}
	m.mu.Lock()
	_, ok := m.sessions[key]
	m.mu.Unlock()
	return ok
}

func buildActiveTurnSnapshotLocked(ms *managedSession) *ActiveTurnSnapshot {
	if ms == nil || ms.activeTurn == nil {
		return nil
	}
	snap := ms.activeTurn.snapshot()
	if snap == nil {
		return nil
	}
	snap.LiveRevision = ms.liveRevision
	return snap
}

func (m *Manager) currentDispatchBrokerSeq(key SessionKey) uint64 {
	m.mu.Lock()
	d := m.drivers[key.AgentType]
	m.mu.Unlock()
	if syncer, ok := d.(ActiveTurnSnapshotSyncer); ok {
		return syncer.CurrentDispatchBrokerSeq(key.SessionID)
	}
	return 0
}

func (m *Manager) syncSessionActiveTurnSnapshot(key SessionKey, snap *ActiveTurnSnapshot) {
	if snap == nil {
		return
	}
	m.mu.Lock()
	d := m.drivers[key.AgentType]
	m.mu.Unlock()
	if syncer, ok := d.(ActiveTurnSnapshotSyncer); ok {
		syncer.SyncActiveTurnSnapshot(key.SessionID, snap)
	}
}

func (m *Manager) syncActiveTurnSnapshotsForDetach() {
	m.brokerMu.Lock()
	humanClient := m.brokerClient
	botClient := m.botBroker.client
	humanConns := make(map[string]*jsonrpcConn, len(m.brokerConns))
	for k, c := range m.brokerConns {
		humanConns[k] = c
	}
	botConns := make(map[string]*jsonrpcConn, len(m.botBroker.conns))
	for k, c := range m.botBroker.conns {
		botConns[k] = c
	}
	m.brokerMu.Unlock()

	if humanClient == nil && botClient == nil {
		return
	}

	refreshDropped := func(client *broker.Client, conns map[string]*jsonrpcConn) {
		if client == nil || len(conns) == 0 {
			return
		}
		statusCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		st, err := client.Status(statusCtx)
		cancel()
		if err != nil || st == nil {
			return
		}
		for _, p := range st.Procs {
			if c := conns[p.ProcID]; c != nil {
				c.SetLastDroppedFrames(p.DroppedFrames)
			}
		}
	}
	refreshDropped(humanClient, humanConns)
	refreshDropped(botClient, botConns)

	type pendingSync struct {
		key          SessionKey
		snap         *ActiveTurnSnapshot
		useBotBroker bool
	}
	m.mu.Lock()
	var items []pendingSync
	for key, ms := range m.sessions {
		if ms == nil || ms.activeTurn == nil {
			continue
		}
		if snap := buildActiveTurnSnapshotLocked(ms); snap != nil {
			items = append(items, pendingSync{
				key:          key,
				snap:         snap,
				useBotBroker: ms.useBotBroker,
			})
		}
	}
	drivers := make(map[string]Driver, len(m.drivers))
	for k, d := range m.drivers {
		drivers[k] = d
	}
	m.mu.Unlock()

	if len(items) == 0 {
		return
	}

	syncedHuman := false
	syncedBot := false
	for _, it := range items {
		if syncer, ok := drivers[it.key.AgentType].(ActiveTurnSnapshotSyncer); ok {
			if ackedSeq := syncer.CurrentBrokerSeq(it.key.SessionID); ackedSeq > it.snap.LastAckedBrokerSeq {
				it.snap.LastAckedBrokerSeq = ackedSeq
			}
			syncer.SyncActiveTurnSnapshot(it.key.SessionID, it.snap)
			if it.useBotBroker {
				syncedBot = true
			} else {
				syncedHuman = true
			}
		}
	}

	// Barrier: issue a lightweight synchronous broker.Status round-trip after one-way
	// UpsertSession writes so the broker has strictly applied all active-turn snapshots
	// before client.Close() and before any subsequent AttachExisting dials the broker.
	barrier := func(client *broker.Client) {
		if client == nil {
			return
		}
		bCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_, _ = client.Status(bCtx)
		cancel()
	}
	if syncedHuman {
		barrier(humanClient)
	}
	if syncedBot {
		barrier(botClient)
	}
}

// Detach stops background loops and stream timers, detaches all BrokerAttachableDrivers,
// and closes the broker UDS client connection WITHOUT killing broker-hosted CLI processes.
func (m *Manager) Detach() {
	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		return
	}
	m.stopping = true
	for _, ms := range m.sessions {
		ms.stopTimersLocked()
	}
	drivers := make([]Driver, 0, len(m.drivers))
	for _, d := range m.drivers {
		drivers = append(drivers, d)
	}
	m.mu.Unlock()

	m.brokerMu.Lock()
	m.brokerStopping = true
	m.brokerMu.Unlock()
	m.brokerDispatchWG.Wait()

	m.baseCancel()
	m.bgWG.Wait()

	m.syncActiveTurnSnapshotsForDetach()

	for _, d := range drivers {
		if bad, ok := d.(BrokerAttachableDriver); ok {
			bad.Detach()
		}
	}

	m.brokerMu.Lock()
	m.brokerClientGen = m.brokerGen.Add(1)
	client := m.brokerClient
	m.brokerClient = nil
	m.brokerAttachingClient = nil
	m.brokerConns = make(map[string]*jsonrpcConn)
	m.brokerDialHolding = false
	m.brokerHoldingProcs = nil
	m.brokerQueuedByProc = nil
	m.botBroker.clientGen = m.brokerGen.Add(1)
	botClient := m.botBroker.client
	m.botBroker.client = nil
	m.botBroker.attachingClient = nil
	m.botBroker.conns = make(map[string]*jsonrpcConn)
	m.botBroker.dialHolding = false
	m.botBroker.holdingProcs = nil
	m.botBroker.queuedByProc = nil
	m.brokerMu.Unlock()

	if client != nil {
		_ = client.Close()
	}
	if botClient != nil {
		_ = botClient.Close()
	}
}

// KillAll terminates all broker-hosted CLI processes (across both human and bot brokers)
// without necessarily spawning a new broker.
func (m *Manager) KillAll(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.brokerMu.Lock()
	client := m.brokerClient
	enabled := m.brokerEnabled
	sockPath := m.brokerSocketPathLocked()
	botClient := m.botBroker.client
	botEnabled := m.botBroker.enabled
	botSockPath := m.botBrokerSocketPathLocked()
	m.brokerMu.Unlock()

	var firstErr error
	if client != nil {
		if err := client.KillAll(ctx, false); err != nil && firstErr == nil {
			firstErr = err
		}
		m.brokerMu.Lock()
		conns := make([]*jsonrpcConn, 0, len(m.brokerConns))
		for procID, conn := range m.brokerConns {
			if conn != nil {
				conns = append(conns, conn)
			}
			delete(m.brokerConns, procID)
		}
		m.brokerDialHolding = false
		m.brokerHoldingProcs = nil
		m.brokerQueuedByProc = nil
		m.brokerMu.Unlock()

		killNotice := fmt.Errorf("runtime process terminated")
		for _, conn := range conns {
			conn.TriggerRemoteExit(killNotice)
		}
	} else if enabled {
		if tmpClient, _, err := broker.Dial(ctx, sockPath, broker.ClientHandlers{}); err != nil {
			if !isBrokerUnavailableErr(err) && firstErr == nil {
				firstErr = err
			}
		} else {
			if err := tmpClient.KillAll(ctx, false); err != nil && firstErr == nil {
				firstErr = err
			}
			_ = tmpClient.Close()
		}
	}

	if botClient != nil {
		if err := botClient.KillAll(ctx, false); err != nil && firstErr == nil {
			firstErr = err
		}
		m.brokerMu.Lock()
		conns := make([]*jsonrpcConn, 0, len(m.botBroker.conns))
		for procID, conn := range m.botBroker.conns {
			if conn != nil {
				conns = append(conns, conn)
			}
			delete(m.botBroker.conns, procID)
		}
		m.botBroker.dialHolding = false
		m.botBroker.holdingProcs = nil
		m.botBroker.queuedByProc = nil
		m.brokerMu.Unlock()

		killNotice := fmt.Errorf("runtime process terminated")
		for _, conn := range conns {
			conn.TriggerRemoteExit(killNotice)
		}
	} else if botEnabled {
		if tmpClient, _, err := broker.Dial(ctx, botSockPath, broker.ClientHandlers{}); err != nil {
			if !isBrokerUnavailableErr(err) && firstErr == nil {
				firstErr = err
			}
		} else {
			if err := tmpClient.KillAll(ctx, false); err != nil && firstErr == nil {
				firstErr = err
			}
			_ = tmpClient.Close()
		}
	}

	return firstErr
}

// HasNativeDriver reports whether agentType has an available, policy-enabled native runtime driver.
func (m *Manager) HasNativeDriver(agentType string) bool {
	if m == nil {
		return false
	}
	policy := m.cfg.CLIPolicies[agentType]
	if policy.DisableNativeRuntime {
		return false
	}
	d, ok := m.drivers[agentType]
	return ok && d.Available(policy)
}

// CachedImageSupport inspects in-memory driver/catalog capabilities for agentType
// without spawning any subprocesses. Returns (supported, known).
func (m *Manager) CachedImageSupport(agentType string) (bool, bool) {
	if m == nil {
		return false, false
	}
	agentType = strings.TrimSpace(agentType)
	if agentType == "" {
		return false, false
	}
	m.mu.Lock()
	d := m.drivers[agentType]
	var cachedCap *protocol.PromptCapabilities
	for k, entry := range m.catalogCache {
		if k.agentType == agentType && entry.catalog != nil && entry.catalog.PromptCapabilities != nil {
			cp := *entry.catalog.PromptCapabilities
			cachedCap = &cp
			break
		}
	}
	m.mu.Unlock()

	if rep, ok := d.(ImageCapabilityReporter); ok {
		if supported, known := rep.CachedImageSupport(); known {
			return supported, true
		}
	}
	if cachedCap != nil {
		return cachedCap.Image, true
	}
	if strings.EqualFold(agentType, "codex") {
		return true, true
	}
	return false, false
}

func (m *Manager) policyFor(agentType string) config.CLIPolicy {
	return m.cfg.CLIPolicies[agentType]
}

func normalizePermissionMode(raw string, policy config.CLIPolicy) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "full-access":
		if policy.AllowFullAccess {
			return "full-access"
		}
		return "default"
	case "read-only":
		return "read-only"
	case "default", "workspace-write", "":
		if v == "" && strings.EqualFold(strings.TrimSpace(policy.DefaultPermission), "full-access") && policy.AllowFullAccess {
			return "full-access"
		}
		return "default"
	default:
		return "default"
	}
}

func (m *Manager) validatePatch(agentType string, patch ConfigPatch) *protocol.RPCError {
	policy := m.policyFor(agentType)
	if patch.PermissionMode != nil {
		pm := strings.ToLower(strings.TrimSpace(*patch.PermissionMode))
		if pm != "" && pm != "default" && pm != "read-only" && pm != "full-access" {
			return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid permission_mode: " + pm}
		}
		if pm == "full-access" && !policy.AllowFullAccess {
			return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "full-access permission mode is disabled by local machine policy"}
		}
	}
	if patch.Model != nil {
		model := strings.TrimSpace(*patch.Model)
		if model != "" {
			if strings.ContainsAny(model, "\x00\r\n") || len(model) > 256 {
				return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid model identifier"}
			}
			if len(policy.AllowedModels) > 0 {
				allowed := false
				for _, am := range policy.AllowedModels {
					if strings.TrimSpace(am) == model {
						allowed = true
						break
					}
				}
				if !allowed {
					return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "model not in local allowed_models policy: " + model}
				}
			}
		}
	}
	if patch.AgentMode != nil {
		mode := strings.TrimSpace(*patch.AgentMode)
		if mode != "" {
			if strings.ContainsAny(mode, "\x00\r\n") || len(mode) > 128 {
				return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid agent_mode identifier"}
			}
			if clidesc.IsPrivilegedAgentMode(agentType, mode) && !policy.AllowFullAccess {
				return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "auto-approval agent_mode is disabled by local machine policy"}
			}
		}
	}
	return nil
}

func filterAllowedModes(agentType string, modes []protocol.ModeOption, allowFull bool) []protocol.ModeOption {
	if allowFull || len(modes) == 0 {
		out := make([]protocol.ModeOption, len(modes))
		copy(out, modes)
		return out
	}
	out := make([]protocol.ModeOption, 0, len(modes))
	for _, m := range modes {
		if !clidesc.IsPrivilegedAgentMode(agentType, m.ID) {
			out = append(out, m)
		}
	}
	return out
}

func filterAllowedModels(models []protocol.ModelOption, allowed []string) []protocol.ModelOption {
	if len(allowed) == 0 {
		out := make([]protocol.ModelOption, len(models))
		copy(out, models)
		return out
	}
	allowSet := make(map[string]bool, len(allowed))
	for _, a := range allowed {
		if t := strings.TrimSpace(a); t != "" {
			allowSet[t] = true
		}
	}
	out := make([]protocol.ModelOption, 0, len(models))
	for _, item := range models {
		if allowSet[item.ID] {
			out = append(out, item)
		}
	}
	return out
}

// ListCatalog queries (with short TTL cache) the CLI's live model/effort/mode/command catalog.
func (m *Manager) ListCatalog(ctx context.Context, agentType, projectPath string) (*protocol.CLICatalog, *protocol.RPCError) {
	agentType = strings.TrimSpace(agentType)
	cleanProject := strings.TrimSpace(projectPath)
	if cleanProject != "" {
		cleanProject = filepath.Clean(cleanProject)
	}
	policy := m.policyFor(agentType)
	defPerm := normalizePermissionMode("", policy)

	if !m.HasNativeDriver(agentType) {
		return &protocol.CLICatalog{
			AgentType:         agentType,
			NativeSupported:   false,
			AllowFullAccess:   policy.AllowFullAccess,
			DefaultPermission: defPerm,
			Models:            []protocol.ModelOption{},
			Diagnostic:        "native interactive runtime is unavailable or disabled for " + agentType,
		}, nil
	}

	cacheKey := catalogCacheKey{agentType: agentType, projectPath: cleanProject}
	m.mu.Lock()
	if cached, ok := m.catalogCache[cacheKey]; ok && m.now().Sub(cached.fetchedAt) < m.catalogCacheTTL {
		cp := cloneCLICatalog(cached.catalog)
		m.mu.Unlock()
		return cp, nil
	}
	d := m.drivers[agentType]
	m.mu.Unlock()

	cat, err := d.ListCatalog(ctx, policy, cleanProject)
	if err != nil {
		return &protocol.CLICatalog{
			AgentType:         agentType,
			NativeSupported:   true,
			AllowFullAccess:   policy.AllowFullAccess,
			DefaultPermission: defPerm,
			Models:            []protocol.ModelOption{},
			Diagnostic:        err.Error(),
		}, nil
	}
	if cat == nil {
		cat = &protocol.CLICatalog{AgentType: agentType}
	}
	cat.AgentType = agentType
	cat.NativeSupported = true
	cat.AllowFullAccess = policy.AllowFullAccess
	cat.DefaultPermission = defPerm
	cat.Models = filterAllowedModels(cat.Models, policy.AllowedModels)
	cat.Modes = filterAllowedModes(agentType, cat.Modes, policy.AllowFullAccess)
	cat.Commands = cloneSlashCommands(cat.Commands)

	m.mu.Lock()
	if len(m.catalogCache) >= catalogCacheMaxEntries {
		now := m.now()
		for k, entry := range m.catalogCache {
			if now.Sub(entry.fetchedAt) >= m.catalogCacheTTL {
				delete(m.catalogCache, k)
			}
		}
		if len(m.catalogCache) >= catalogCacheMaxEntries {
			m.catalogCache = make(map[catalogCacheKey]catalogCacheEntry)
		}
	}
	m.catalogCache[cacheKey] = catalogCacheEntry{catalog: cloneCLICatalog(cat), fetchedAt: m.now()}
	m.mu.Unlock()
	return cat, nil
}

func (m *Manager) persistedPatch(agentType, sessionID string) ConfigPatch {
	if m.state == nil || sessionID == "" {
		return ConfigPatch{}
	}
	st, err := m.state.Get(agentType, sessionID)
	if err != nil || st == nil {
		return ConfigPatch{}
	}
	var p ConfigPatch
	if st.PermissionMode != "" {
		v := st.PermissionMode
		p.PermissionMode = &v
	}
	if st.Model != "" {
		v := st.Model
		p.Model = &v
	}
	if st.Effort != "" {
		v := st.Effort
		p.Effort = &v
	}
	if st.AgentMode != "" {
		v := st.AgentMode
		p.AgentMode = &v
	}
	return p
}

func mergePatches(base, override ConfigPatch) ConfigPatch {
	out := base
	if override.PermissionMode != nil {
		out.PermissionMode = override.PermissionMode
	}
	if override.Model != nil {
		out.Model = override.Model
	}
	if override.Effort != nil {
		out.Effort = override.Effort
	}
	if override.AgentMode != nil {
		out.AgentMode = override.AgentMode
	}
	if override.AutoApproveTools {
		out.AutoApproveTools = true
	}
	if override.ToolApprovalMode != "" {
		out.ToolApprovalMode = override.ToolApprovalMode
	}
	if override.UseBotBroker {
		out.UseBotBroker = true
	}
	if len(override.AdditionalDirs) > 0 {
		out.AdditionalDirs = append([]string(nil), override.AdditionalDirs...)
	}
	return out
}

func (m *Manager) lookupSessionAppDataDir(agentType, sessionID string) string {
	if m.callbacks.LookupSessionAppDataDir == nil || strings.TrimSpace(sessionID) == "" {
		return ""
	}
	dir := strings.TrimSpace(m.callbacks.LookupSessionAppDataDir(agentType, sessionID))
	if dir == "" {
		return ""
	}
	return filepath.Clean(dir)
}

func (m *Manager) persistConfig(agentType, sessionID string, patch ConfigPatch) {
	if m.state == nil || sessionID == "" || patch.IsEmpty() {
		return
	}
	_ = m.state.SetSessionConfig(agentType, sessionID, patch.PermissionMode, patch.Model, patch.Effort, patch.AgentMode)
}

func (m *Manager) normalizeSessionConfig(agentType string, cfg protocol.SessionConfigState, policy config.CLIPolicy) protocol.SessionConfigState {
	cfg.AllowFullAccess = policy.AllowFullAccess
	cfg.PermissionMode = normalizePermissionMode(cfg.PermissionMode, policy)
	cfg.AvailableModels = filterAllowedModels(cfg.AvailableModels, policy.AllowedModels)
	cfg.AvailableAgentModes = filterAllowedModes(agentType, cfg.AvailableAgentModes, policy.AllowFullAccess)
	if !policy.AllowFullAccess && clidesc.IsPrivilegedAgentMode(agentType, cfg.CurrentAgentMode) {
		cfg.CurrentAgentMode = "default"
	}
	if cfg.AvailableModels == nil {
		cfg.AvailableModels = []protocol.ModelOption{}
	}
	return cfg
}

// EnsureSession opens or resumes a native session and returns an error if the driver fails.
func (m *Manager) EnsureSession(ctx context.Context, agentType, sessionID, projectPath string) (*protocol.SessionConfigState, *protocol.RPCError) {
	ms, _, rpcErr := m.ensureOpenSession(ctx, agentType, sessionID, projectPath, ConfigPatch{})
	if rpcErr != nil {
		return nil, rpcErr
	}
	m.mu.Lock()
	cfg := ms.config
	m.mu.Unlock()
	return &cfg, nil
}

func (m *Manager) ensureOpenSession(ctx context.Context, agentType, sessionID, projectPath string, patch ConfigPatch) (*managedSession, Driver, *protocol.RPCError) {
	if !m.HasNativeDriver(agentType) {
		return nil, nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "native interactive runtime unavailable for " + agentType}
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	policy := m.policyFor(agentType)

	// Single-flight open per SessionKey to prevent duplicate resume RPCs/leaks.
	for {
		m.mu.Lock()
		if existing, ok := m.sessions[key]; ok {
			existing.lastActiveAt = m.now()
			d := m.drivers[agentType]
			m.mu.Unlock()
			return existing, d, nil
		}
		if waitCh, inFlight := m.opening[key]; inFlight {
			m.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return nil, nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: ctx.Err().Error()}
			}
		}
		waitCh := make(chan struct{})
		m.opening[key] = waitCh
		d := m.drivers[agentType]
		m.mu.Unlock()

		defer func() {
			m.mu.Lock()
			if ch, ok := m.opening[key]; ok && ch == waitCh {
				delete(m.opening, key)
				close(waitCh)
			}
			m.mu.Unlock()
		}()

		merged := mergePatches(m.persistedPatch(agentType, sessionID), patch)
		if merged.PermissionMode != nil && *merged.PermissionMode == "full-access" && !policy.AllowFullAccess {
			def := "default"
			merged.PermissionMode = &def
		}
		// Re-validate persisted model and agent_mode against current local policy (in case admin tightened rules).
		if merged.Model != nil && m.validatePatch(agentType, ConfigPatch{Model: merged.Model}) != nil {
			merged.Model = nil
		}
		if merged.AgentMode != nil && m.validatePatch(agentType, ConfigPatch{AgentMode: merged.AgentMode}) != nil {
			merged.AgentMode = nil
		}

		appDataDir := m.lookupSessionAppDataDir(agentType, sessionID)
		snap, err := d.OpenSession(ctx, OpenSessionRequest{
			AgentType:    agentType,
			SessionID:    sessionID,
			ProjectPath:  projectPath,
			AppDataDir:   appDataDir,
			CreateNew:    false,
			UseBotBroker: merged.UseBotBroker,
			Patch:        merged,
			Policy:       policy,
		})
		if err != nil {
			return nil, nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}

		cfg := m.normalizeSessionConfig(agentType, snap.Config, policy)
		cfg.RuntimeActive = true

		m.mu.Lock()
		status := "idle"
		if snap.Running {
			status = "running"
		}
		ms := &managedSession{
			key:          key,
			projectPath:  projectPath,
			appDataDir:   appDataDir,
			useBotBroker: merged.UseBotBroker,
			config:       cfg,
			commands:     cloneSlashCommands(snap.Commands),
			status:       status,
			pending:      make(map[string]protocol.PendingInteraction),
			resolving:    make(map[string]bool),
			lastActiveAt: m.now(),
		}
		m.sessions[key] = ms
		m.mu.Unlock()
		return ms, d, nil
	}
}

// GetSessionLiveState returns the live config, status, activity, streaming buffer,
// and pending interactions for warm re-attach. If openIfInactive is true and a native
// driver is available, it opens/resumes the session to discover live model/mode options.
func (m *Manager) GetSessionLiveState(ctx context.Context, agentType, sessionID, projectPath string, openIfInactive bool) (*protocol.SessionLiveState, *protocol.RPCError) {
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	policy := m.policyFor(agentType)

	m.mu.Lock()
	ms, ok := m.sessions[key]
	if ok {
		state := m.snapshotLiveStateLocked(ms)
		m.mu.Unlock()
		return state, nil
	}
	m.mu.Unlock()

	if openIfInactive && projectPath != "" && m.HasNativeDriver(agentType) {
		opened, _, rpcErr := m.ensureOpenSession(ctx, agentType, sessionID, projectPath, ConfigPatch{})
		if rpcErr == nil && opened != nil {
			m.mu.Lock()
			state := m.snapshotLiveStateLocked(opened)
			m.mu.Unlock()
			return state, nil
		}
	}

	// Fallback: return persisted config + catalog models (if available) with runtime_active=false.
	persisted := m.persistedPatch(agentType, sessionID)
	perm := normalizePermissionMode("", policy)
	if persisted.PermissionMode != nil {
		perm = normalizePermissionMode(*persisted.PermissionMode, policy)
	}
	cfg := protocol.SessionConfigState{
		PermissionMode:  perm,
		AllowFullAccess: policy.AllowFullAccess,
		AvailableModels: []protocol.ModelOption{},
		RuntimeActive:   false,
	}
	if persisted.Model != nil {
		cfg.CurrentModel = *persisted.Model
	}
	if persisted.Effort != nil {
		cfg.CurrentEffort = *persisted.Effort
	}
	if persisted.AgentMode != nil {
		cfg.CurrentAgentMode = *persisted.AgentMode
	}
	var fallbackCmds []protocol.SlashCommand
	if m.HasNativeDriver(agentType) {
		if cat, _ := m.ListCatalog(ctx, agentType, projectPath); cat != nil {
			cfg.AvailableModels = cat.Models
			cfg.AvailableEfforts = cat.Efforts
			cfg.AvailableAgentModes = cat.Modes
			if cfg.CurrentModel == "" {
				cfg.CurrentModel = cat.DefaultModel
			}
			if cfg.CurrentEffort == "" {
				cfg.CurrentEffort = cat.DefaultEffort
			}
			if cat.PromptCapabilities != nil {
				cp := *cat.PromptCapabilities
				cfg.PromptCapabilities = &cp
			}
			fallbackCmds = cloneSlashCommands(cat.Commands)
		}
	}
	return &protocol.SessionLiveState{
		AgentType:           agentType,
		SessionID:           sessionID,
		Status:              "idle",
		Config:              cfg,
		PendingInteractions: []protocol.PendingInteraction{},
		AvailableCommands:   fallbackCmds,
	}, nil
}

func (m *Manager) lookupSessionSeqWatermark(key SessionKey) (assistantSeq int64, userSeq int64) {
	m.mu.Lock()
	fn := m.callbacks.LookupSessionSeqWatermark
	m.mu.Unlock()
	if fn != nil {
		return fn(key.AgentType, key.SessionID)
	}
	return 0, 0
}

// SetDefaultWatcherHooks wires fallback LookupSessionSeqWatermark and ScanSessionNow callbacks
// when not already supplied in ManagerCallbacks (invoked automatically by watcher.Manager.SetRuntime).
func (m *Manager) SetDefaultWatcherHooks(
	lookupWatermark func(agentType, sessionID string) (assistantSeq int64, userSeq int64),
	scanSessionNow func(ctx context.Context, agentType, sessionID string),
) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.callbacks.LookupSessionSeqWatermark == nil && lookupWatermark != nil {
		m.callbacks.LookupSessionSeqWatermark = lookupWatermark
	}
	if m.callbacks.ScanSessionNow == nil && scanSessionNow != nil {
		m.callbacks.ScanSessionNow = scanSessionNow
	}
	m.mu.Unlock()
}

// SetCheckAdapterStillRunning wires a fallback callback reporting whether an adapter
// with out-of-band background run state (e.g. agy) still shows the session running on disk.
func (m *Manager) SetCheckAdapterStillRunning(fn func(agentType, sessionID string) bool) {
	if m == nil || fn == nil {
		return
	}
	m.mu.Lock()
	if m.callbacks.CheckAdapterStillRunning == nil {
		m.callbacks.CheckAdapterStillRunning = fn
	}
	m.mu.Unlock()
}

func (m *Manager) checkAdapterStillRunning(key SessionKey) bool {
	if !clidesc.HasBackgroundRunState(key.AgentType) {
		return false
	}
	m.mu.Lock()
	fn := m.callbacks.CheckAdapterStillRunning
	m.mu.Unlock()
	if fn == nil {
		return false
	}
	return fn(key.AgentType, key.SessionID)
}

// HasPendingInteraction reports whether the given runtime session currently holds
// an open pending interaction with interactionID.
func (m *Manager) HasPendingInteraction(agentType, sessionID, interactionID string) bool {
	if m == nil {
		return false
	}
	interactionID = strings.TrimSpace(interactionID)
	if interactionID == "" {
		return false
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	defer m.mu.Unlock()
	ms, ok := m.sessions[key]
	if !ok || ms == nil {
		return false
	}
	_, exists := ms.pending[interactionID]
	return exists
}

// PendingInteractions returns a snapshot of all currently open pending interactions
// for the given runtime session, preserving their arrival order.
func (m *Manager) PendingInteractions(agentType, sessionID string) []protocol.PendingInteraction {
	if m == nil {
		return nil
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	defer m.mu.Unlock()
	ms, ok := m.sessions[key]
	if !ok || ms == nil || len(ms.pendingOrder) == 0 {
		return nil
	}
	out := make([]protocol.PendingInteraction, 0, len(ms.pendingOrder))
	for _, id := range ms.pendingOrder {
		if item, exists := ms.pending[id]; exists {
			out = append(out, item)
		}
	}
	return out
}

// LastTurnOutcome returns the most recent completed TurnOutcome recorded for a runtime session.
func (m *Manager) LastTurnOutcome(agentType, sessionID string) (protocol.TurnOutcome, bool) {
	if m == nil {
		return protocol.TurnOutcome{}, false
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	defer m.mu.Unlock()
	ms, ok := m.sessions[key]
	if !ok || ms == nil || ms.lastOutcome == nil {
		return protocol.TurnOutcome{}, false
	}
	return *ms.lastOutcome, true
}

// LastCompletedMarkdown returns the sealed assistant Markdown captured from the
// most recent turn of a managed session (or the in-flight active turn if still running).
// Kept strictly in agent-server memory.
func (m *Manager) LastCompletedMarkdown(agentType, sessionID string) string {
	if m == nil {
		return ""
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	defer m.mu.Unlock()
	ms, ok := m.sessions[key]
	if !ok || ms == nil {
		return ""
	}
	if ms.activeTurn != nil {
		if md := strings.TrimSpace(joinLiveSegmentsMarkdown(ms.activeTurn.segments)); md != "" {
			return md
		}
	}
	return strings.TrimSpace(ms.lastCompletedMarkdown)
}

// FinishBackgroundWakeup seals and completes a synthetic reactive-wakeup turn
// ("wakeup-*") or settles a silent "background_running" projection back to "idle"
// once the underlying adapter leaves its background running state.
func (m *Manager) FinishBackgroundWakeup(agentType, sessionID string) {
	if m == nil {
		return
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	var turnID string
	var emitIdle bool
	var idleEv protocol.SessionLiveUpdateEvent

	m.mu.Lock()
	ms, ok := m.sessions[key]
	if !ok || m.stopping || ms == nil || ms.cancelling || len(ms.pending) > 0 {
		m.mu.Unlock()
		return
	}
	if ms.activeTurn != nil && strings.HasPrefix(ms.activeTurn.turnID, "wakeup-") {
		turnID = ms.activeTurn.turnID
	} else if ms.activeTurn == nil && ms.backgroundRunning && (ms.status == "idle" || ms.status == "") {
		now := m.now()
		ms.backgroundRunning = false
		ms.lastActiveAt = now
		ms.bumpRevision()
		idleEv = m.buildLiveUpdateEventLocked(ms, false, nil)
		idleEv.Activity = &protocol.LiveActivity{Phase: "idle", Label: "", UpdatedAt: now.Unix()}
		emitIdle = true
	} else {
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()

	if turnID != "" {
		m.handleTurnFinished(key, protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "completed",
			OccurredAt: m.now().Unix(),
		})
		return
	}
	if emitIdle {
		if m.callbacks.OnLiveUpdate != nil {
			m.callbacks.OnLiveUpdate(m.baseCtx, idleEv)
		}
		if m.callbacks.OnSessionUpdated != nil {
			m.callbacks.OnSessionUpdated(m.baseCtx, key.AgentType, key.SessionID)
		}
	}
}

func (m *Manager) buildLiveUpdateEventLocked(ms *managedSession, resetStream bool, outcome *protocol.TurnOutcome) protocol.SessionLiveUpdateEvent {
	var act *protocol.LiveActivity
	if ms.activity != nil {
		cp := *ms.activity
		act = &cp
	}
	ev := protocol.SessionLiveUpdateEvent{
		MachineID:                  m.cfg.MachineID,
		AgentType:                  ms.key.AgentType,
		SessionID:                  ms.key.SessionID,
		Activity:                   act,
		ResetStream:                resetStream,
		LiveRevision:               ms.liveRevision,
		Status:                     ms.liveEventStatusLocked(),
		UnpersistedPartialSegments: cloneLiveSegments(ms.unpersistedPartialSegments),
	}
	if ms.activeTurn != nil {
		ev.TurnID = ms.activeTurn.turnID
		ev.TurnBaseSeq = ms.activeTurn.turnBaseSeq
		ev.LiveSegments = cloneLiveSegments(ms.activeTurn.segments)
		ev.StreamingMarkdown = joinLiveSegmentsMarkdown(ms.activeTurn.segments)
		ev.StreamTruncated = ms.activeTurn.truncated
		ev.StreamDegraded = ms.activeTurn.degraded
		ev.StreamDegradedReason = ms.activeTurn.degradedReason
	}
	if outcome != nil {
		cp := *outcome
		ev.Outcome = &cp
	}
	return ev
}

func (m *Manager) snapshotLiveStateLocked(ms *managedSession) *protocol.SessionLiveState {
	pending := make([]protocol.PendingInteraction, 0, len(ms.pendingOrder))
	for _, id := range ms.pendingOrder {
		if item, ok := ms.pending[id]; ok {
			pending = append(pending, item)
		}
	}
	var act *protocol.LiveActivity
	if ms.activity != nil {
		cp := *ms.activity
		act = &cp
	}
	state := &protocol.SessionLiveState{
		AgentType:                  ms.key.AgentType,
		SessionID:                  ms.key.SessionID,
		Status:                     ms.liveEventStatusLocked(),
		Config:                     ms.config,
		Activity:                   act,
		PendingInteractions:        pending,
		AvailableCommands:          cloneSlashCommands(ms.commands),
		LastError:                  ms.lastError,
		LastErrorAt:                ms.lastErrorAt,
		LiveRevision:               ms.liveRevision,
		UnpersistedPartialSegments: cloneLiveSegments(ms.unpersistedPartialSegments),
	}
	if ms.activeTurn != nil {
		state.TurnID = ms.activeTurn.turnID
		state.TurnBaseSeq = ms.activeTurn.turnBaseSeq
		state.LiveSegments = cloneLiveSegments(ms.activeTurn.segments)
		state.StreamingMarkdown = joinLiveSegmentsMarkdown(ms.activeTurn.segments)
		state.StreamTruncated = ms.activeTurn.truncated
		state.StreamDegraded = ms.activeTurn.degraded
		state.StreamDegradedReason = ms.activeTurn.degradedReason
	}
	if ms.lastOutcome != nil {
		cp := *ms.lastOutcome
		state.LastOutcome = &cp
	}
	return state
}

// CreateSession opens a brand-new native interactive session and sends its initial prompt.
func (m *Manager) CreateSession(ctx context.Context, agentType, projectPath string, input PromptInput, patch ConfigPatch) (string, *protocol.SessionConfigState, *protocol.RPCError) {
	if !input.HasContent() {
		return "", nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "prompt text or attachments required"}
	}
	if rpcErr := m.validatePatch(agentType, patch); rpcErr != nil {
		return "", nil, rpcErr
	}
	if !m.HasNativeDriver(agentType) {
		return "", nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "native interactive runtime unavailable for " + agentType}
	}
	policy := m.policyFor(agentType)
	m.mu.Lock()
	d := m.drivers[agentType]
	m.mu.Unlock()

	snap, err := d.OpenSession(ctx, OpenSessionRequest{
		AgentType:    agentType,
		ProjectPath:  projectPath,
		CreateNew:    true,
		UseBotBroker: patch.UseBotBroker,
		Patch:        patch,
		Policy:       policy,
	})
	if err != nil {
		return "", nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	sessionID := strings.TrimSpace(snap.SessionID)
	if sessionID == "" {
		return "", nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "driver returned empty session_id"}
	}

	cfg := m.normalizeSessionConfig(agentType, snap.Config, policy)
	cfg.RuntimeActive = true
	key := SessionKey{AgentType: agentType, SessionID: sessionID}

	baseSeq, _ := m.lookupSessionSeqWatermark(key)
	createNow := m.now()
	m.mu.Lock()
	ms := &managedSession{
		key:               key,
		projectPath:       projectPath,
		useBotBroker:      patch.UseBotBroker,
		config:            cfg,
		commands:          cloneSlashCommands(snap.Commands),
		status:            "running",
		hasExecutedTurn:   true,
		lastTurnStartedAt: createNow.Unix(),
		liveRevision:      1,
		activeTurn: &activeTurnState{
			turnBaseSeq: baseSeq,
		},
		pending:      make(map[string]protocol.PendingInteraction),
		resolving:    make(map[string]bool),
		lastActiveAt: createNow,
		activity: &protocol.LiveActivity{
			Phase:     "thinking",
			Label:     "Starting...",
			UpdatedAt: createNow.Unix(),
		},
	}
	m.sessions[key] = ms
	m.mu.Unlock()

	effectivePersist := patch
	if effectivePersist.PermissionMode == nil && cfg.PermissionMode != "" {
		v := cfg.PermissionMode
		effectivePersist.PermissionMode = &v
	}
	if effectivePersist.Model == nil && cfg.CurrentModel != "" {
		v := cfg.CurrentModel
		effectivePersist.Model = &v
	}
	if effectivePersist.Effort == nil && cfg.CurrentEffort != "" {
		v := cfg.CurrentEffort
		effectivePersist.Effort = &v
	}
	if effectivePersist.AgentMode == nil && cfg.CurrentAgentMode != "" {
		v := cfg.CurrentAgentMode
		effectivePersist.AgentMode = &v
	}
	m.persistConfig(agentType, sessionID, effectivePersist)

	if err := d.SendPrompt(ctx, sessionID, input, &patch, policy); err != nil {
		m.mu.Lock()
		if cur, ok := m.sessions[key]; ok {
			cur.stopTimersLocked()
			delete(m.sessions, key)
		}
		m.mu.Unlock()
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = d.CloseSession(closeCtx, sessionID)
		cancel()
		var rpcErr *protocol.RPCError
		if errors.As(err, &rpcErr) && rpcErr != nil {
			return "", nil, rpcErr
		}
		return "", nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	if m.callbacks.OnSessionUpdated != nil {
		m.callbacks.OnSessionUpdated(ctx, agentType, sessionID)
	}
	return sessionID, &cfg, nil
}

// SupportsNativeRevert reports whether agentType's driver supports native in-place conversation truncation.
func (m *Manager) SupportsNativeRevert(agentType string) bool {
	d, ok := m.drivers[agentType]
	if !ok {
		return false
	}
	_, ok = d.(RevertableDriver)
	return ok
}

// CloseSession cleanly closes an open native session and removes it from the runtime pool.
func (m *Manager) CloseSession(ctx context.Context, agentType, sessionID string) {
	d, ok := m.drivers[agentType]
	if !ok {
		return
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	if ms, exists := m.sessions[key]; exists {
		ms.stopTimersLocked()
		delete(m.sessions, key)
	}
	m.mu.Unlock()
	closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_ = d.CloseSession(closeCtx, sessionID)
}

// OpenNewEmptySession opens a fresh interactive session without immediately sending a prompt.
// Used by ACP lazy in-place rebind and mid-history seeded forks.
func (m *Manager) OpenNewEmptySession(ctx context.Context, agentType, projectPath string, patch ConfigPatch) (string, *protocol.SessionConfigState, *protocol.RPCError) {
	if rpcErr := m.validatePatch(agentType, patch); rpcErr != nil {
		return "", nil, rpcErr
	}
	d, ok := m.drivers[agentType]
	if !ok {
		return "", nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "native runtime not registered for " + agentType}
	}
	policy := m.policyFor(agentType)
	if !d.Available(policy) {
		return "", nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "cli binary not available for " + agentType}
	}
	if patch.PermissionMode == nil {
		defPerm := normalizePermissionMode("", policy)
		patch.PermissionMode = &defPerm
	}
	snap, err := d.OpenSession(ctx, OpenSessionRequest{
		AgentType:    agentType,
		ProjectPath:  projectPath,
		CreateNew:    true,
		UseBotBroker: patch.UseBotBroker,
		Patch:        patch,
		Policy:       policy,
	})
	if err != nil {
		return "", nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	sessionID := strings.TrimSpace(snap.SessionID)
	if sessionID == "" {
		return "", nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "driver returned empty session id"}
	}
	cfg := m.normalizeSessionConfig(agentType, snap.Config, policy)
	cfg.RuntimeActive = true

	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	m.sessions[key] = &managedSession{
		key:          key,
		projectPath:  projectPath,
		useBotBroker: patch.UseBotBroker,
		config:       cfg,
		commands:     cloneSlashCommands(snap.Commands),
		status:       "idle",
		pending:      make(map[string]protocol.PendingInteraction),
		resolving:    make(map[string]bool),
		lastActiveAt: m.now(),
	}
	m.mu.Unlock()

	m.persistConfig(agentType, sessionID, patch)
	return sessionID, &cfg, nil
}

// RevertSession invokes native in-place history truncation on drivers implementing RevertableDriver.
func (m *Manager) RevertSession(ctx context.Context, agentType, sessionID, projectPath, beforeTurnID string, userTurnIndex int) *protocol.RPCError {
	d, ok := m.drivers[agentType]
	if !ok {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "native runtime not registered for " + agentType}
	}
	rd, ok := d.(RevertableDriver)
	if !ok {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: agentType + " does not support native session revert"}
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	if cur, exists := m.sessions[key]; exists {
		if cur.status == "running" || cur.status == "waiting_input" || len(cur.pending) > 0 {
			m.mu.Unlock()
			return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "cannot revert while session is running or awaiting input"}
		}
	}
	m.mu.Unlock()

	policy := m.policyFor(agentType)
	if err := rd.RevertSession(ctx, sessionID, projectPath, beforeTurnID, userTurnIndex, policy); err != nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	m.mu.Lock()
	if cur, exists := m.sessions[key]; exists {
		cur.stopTimersLocked()
		cur.status = "idle"
		cur.cancelling = false
		cur.backgroundRunning = false
		cur.activity = nil
		cur.lastError = ""
		cur.lastErrorAt = 0
		cur.activeTurn = nil
		cur.lastOutcome = nil
		cur.unpersistedPartialSegments = nil
		cur.bumpRevision()
		cur.lastActiveAt = m.now()
	}
	m.mu.Unlock()
	return nil
}

// ForkSession invokes native ForkableDriver (`thread/fork` or ACP `session/fork`).
// When midHistory is true and the driver does not support mid-history native forking,
// it returns ("", false, nil) so the caller can fall back to a context-seeded fork.
func (m *Manager) ForkSession(ctx context.Context, agentType, sessionID, projectPath, lastTurnID string, userTurnIndex int, midHistory bool) (string, bool, *protocol.RPCError) {
	d, ok := m.drivers[agentType]
	if !ok {
		return "", false, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "native runtime not registered for " + agentType}
	}
	fd, ok := d.(ForkableDriver)
	if !ok {
		return "", false, nil
	}
	if midHistory && !fd.SupportsMidHistoryFork() {
		return "", false, nil
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	if cur, exists := m.sessions[key]; exists {
		if cur.status == "running" || cur.status == "waiting_input" || len(cur.pending) > 0 {
			m.mu.Unlock()
			return "", false, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "cannot fork while session is running or awaiting input"}
		}
	}
	m.mu.Unlock()

	policy := m.policyFor(agentType)
	newID, err := fd.ForkSession(ctx, sessionID, projectPath, lastTurnID, userTurnIndex, policy)
	if err != nil {
		return "", false, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	return newID, true, nil
}

// SendPrompt dispatches a user prompt to an existing session via its native driver.
func (m *Manager) SendPrompt(ctx context.Context, agentType, sessionID, projectPath string, input PromptInput, patch ConfigPatch) *protocol.RPCError {
	if !input.HasContent() {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "prompt text or attachments required"}
	}
	if rpcErr := m.validatePatch(agentType, patch); rpcErr != nil {
		return rpcErr
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}

	m.mu.Lock()
	if cur, ok := m.sessions[key]; ok {
		if cur.status == "waiting_input" || len(cur.pending) > 0 {
			m.mu.Unlock()
			return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is waiting for interaction response; answer or abort first"}
		}
		if cur.status == "running" {
			m.mu.Unlock()
			return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running"}
		}
	}
	m.mu.Unlock()

	ms, d, rpcErr := m.ensureOpenSession(ctx, agentType, sessionID, projectPath, patch)
	if rpcErr != nil {
		return rpcErr
	}

	policy := m.policyFor(agentType)
	if !patch.IsEmpty() {
		updatedCfg, err := d.UpdateConfig(ctx, sessionID, patch, policy)
		if err != nil {
			return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		if updatedCfg != nil {
			norm := m.normalizeSessionConfig(agentType, *updatedCfg, policy)
			norm.RuntimeActive = true
			m.mu.Lock()
			ms.config = norm
			m.mu.Unlock()
		}
		m.persistConfig(agentType, sessionID, patch)
	}

	baseSeq, _ := m.lookupSessionSeqWatermark(key)
	m.mu.Lock()
	if ms.status == "waiting_input" || len(ms.pending) > 0 {
		m.mu.Unlock()
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is waiting for interaction response; answer or abort first"}
	}
	if ms.status == "running" {
		m.mu.Unlock()
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running"}
	}
	sendNow := m.now()
	prevTurnStartedAt := ms.lastTurnStartedAt
	prevBackgroundRunning := ms.backgroundRunning
	ms.status = "running"
	ms.cancelling = false
	ms.hasExecutedTurn = true
	ms.lastTurnStartedAt = sendNow.Unix()
	ms.lastError = ""
	ms.lastErrorAt = 0
	ms.startTurnLocked("", baseSeq)
	ms.lastActiveAt = sendNow
	ms.activity = &protocol.LiveActivity{
		Phase:     "thinking",
		Label:     "Thinking...",
		UpdatedAt: sendNow.Unix(),
	}
	ms.bumpRevision()
	startEv := m.buildLiveUpdateEventLocked(ms, true, nil)
	m.mu.Unlock()

	if err := d.SendPrompt(ctx, sessionID, input, &patch, policy); err != nil {
		var rpcErr *protocol.RPCError
		isBadReq := errors.As(err, &rpcErr) && rpcErr != nil && rpcErr.Code == protocol.ErrBadRequest
		var errMsg string
		var errAt int64
		var errEv protocol.SessionLiveUpdateEvent
		m.mu.Lock()
		ms.stopTimersLocked()
		ms.activeTurn = nil
		if isBadReq {
			ms.status = "idle"
			ms.lastTurnStartedAt = prevTurnStartedAt
			ms.backgroundRunning = prevBackgroundRunning
			ms.lastError = ""
			ms.lastErrorAt = 0
		} else {
			ms.status = "error"
			errMsg = protocol.SanitizeErrorSummary(err.Error())
			if errMsg == "" {
				errMsg = "Failed to send prompt"
			}
			errAt = m.now().Unix()
			ms.lastError = errMsg
			ms.lastErrorAt = errAt
			oc := protocol.TurnOutcome{
				State:      "error",
				Error:      errMsg,
				OccurredAt: errAt,
			}
			ms.lastOutcome = &oc
		}
		ms.cancelling = false
		ms.activity = nil
		ms.bumpRevision()
		if !isBadReq {
			errEv = m.buildLiveUpdateEventLocked(ms, true, ms.lastOutcome)
			errEv.Activity = &protocol.LiveActivity{Phase: "error", Label: errMsg, UpdatedAt: errAt}
		}
		m.mu.Unlock()
		if !isBadReq {
			if m.callbacks.OnLiveUpdate != nil {
				m.callbacks.OnLiveUpdate(ctx, errEv)
			}
			if m.callbacks.OnSessionUpdated != nil {
				m.callbacks.OnSessionUpdated(ctx, agentType, sessionID)
			}
		}
		if errors.As(err, &rpcErr) && rpcErr != nil {
			return rpcErr
		}
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	if m.callbacks.OnSessionUpdated != nil {
		m.callbacks.OnSessionUpdated(ctx, agentType, sessionID)
	}
	if m.callbacks.OnLiveUpdate != nil {
		emitStart := false
		m.mu.Lock()
		if !m.stopping {
			if cur, ok := m.sessions[key]; ok && cur == ms && cur.liveRevision == startEv.LiveRevision {
				emitStart = true
			}
		}
		m.mu.Unlock()
		if emitStart {
			m.callbacks.OnLiveUpdate(ctx, startEv)
		}
	}
	return nil
}

// SetSessionConfig updates a session's permission_mode, model, effort, or agent_mode live without restart.
func (m *Manager) SetSessionConfig(ctx context.Context, agentType, sessionID, projectPath string, patch ConfigPatch) (*protocol.SessionConfigState, *protocol.RPCError) {
	if rpcErr := m.validatePatch(agentType, patch); rpcErr != nil {
		return nil, rpcErr
	}
	policy := m.policyFor(agentType)

	if !m.HasNativeDriver(agentType) {
		m.persistConfig(agentType, sessionID, patch)
		state, rpcErr := m.GetSessionLiveState(ctx, agentType, sessionID, projectPath, false)
		if rpcErr != nil {
			return nil, rpcErr
		}
		if m.callbacks.OnSessionUpdated != nil {
			m.callbacks.OnSessionUpdated(ctx, agentType, sessionID)
		}
		return &state.Config, nil
	}

	ms, d, rpcErr := m.ensureOpenSession(ctx, agentType, sessionID, projectPath, patch)
	if rpcErr != nil {
		return nil, rpcErr
	}

	updatedCfg, err := d.UpdateConfig(ctx, sessionID, patch, policy)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	var norm protocol.SessionConfigState
	m.mu.Lock()
	if updatedCfg != nil {
		norm = m.normalizeSessionConfig(agentType, *updatedCfg, policy)
	} else {
		norm = m.normalizeSessionConfig(agentType, ms.config, policy)
	}
	norm.RuntimeActive = true
	ms.config = norm
	ms.lastActiveAt = m.now()
	m.mu.Unlock()

	m.persistConfig(agentType, sessionID, patch)
	if m.callbacks.OnSessionUpdated != nil {
		m.callbacks.OnSessionUpdated(ctx, agentType, sessionID)
	}
	return &norm, nil
}

// RespondInteraction resolves a pending approval or ask_user_question interaction atomically.
func (m *Manager) RespondInteraction(ctx context.Context, agentType, sessionID string, resp InteractionResponse) *protocol.RPCError {
	resp.InteractionID = strings.TrimSpace(resp.InteractionID)
	if resp.InteractionID == "" {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "interaction_id is required"}
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}

	m.mu.Lock()
	ms, ok := m.sessions[key]
	if !ok {
		m.mu.Unlock()
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "no active runtime session"}
	}
	if _, exists := ms.pending[resp.InteractionID]; !exists || ms.resolving[resp.InteractionID] {
		m.mu.Unlock()
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "interaction already resolved or expired"}
	}
	ms.resolving[resp.InteractionID] = true
	d := m.drivers[agentType]
	m.mu.Unlock()

	if err := d.RespondInteraction(ctx, sessionID, resp); err != nil {
		m.mu.Lock()
		delete(ms.resolving, resp.InteractionID)
		m.mu.Unlock()
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	m.markInteractionResolved(ctx, key, resp.InteractionID)
	return nil
}

// CancelTurn aborts an active turn and clears any pending interactions on that session.
func (m *Manager) CancelTurn(ctx context.Context, agentType, sessionID string) *protocol.RPCError {
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	now := m.now()
	nowUnix := now.Unix()
	var d Driver
	var pendingIDs []string
	var liveEv protocol.SessionLiveUpdateEvent
	var rev uint64
	var liveStatus string

	m.mu.Lock()
	ms, ok := m.sessions[key]
	if !ok {
		m.mu.Unlock()
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "no active runtime session"}
	}
	d = m.drivers[agentType]
	pendingIDs = append([]string(nil), ms.pendingOrder...)
	ms.pendingOrder = nil
	ms.pending = make(map[string]protocol.PendingInteraction)
	ms.resolving = make(map[string]bool)
	ms.activity = nil
	ms.lastError = ""
	ms.lastErrorAt = 0
	ms.unpersistedPartialSegments = nil
	ms.backgroundRunning = false
	ms.stopTimersLocked()
	ms.streamDirty = false
	var activeTurnID string
	if ms.activeTurn != nil {
		activeTurnID = ms.activeTurn.turnID
		ms.activeTurn.sealAllSegments(nowUnix)
		ms.activeTurn = nil
	}
	var startWatchdog bool
	var cancelGen uint64
	if ms.status == "waiting_input" {
		ms.status = "idle"
		ms.cancelling = false
		oc := protocol.TurnOutcome{
			TurnID:     activeTurnID,
			State:      "cancelled",
			StopReason: "cancelled",
			OccurredAt: nowUnix,
		}
		ms.lastOutcome = &oc
	} else if ms.status == "running" {
		ms.cancelling = true
		ms.cancelGen++
		cancelGen = ms.cancelGen
		startWatchdog = true
	}
	rev = ms.bumpRevision()
	liveStatus = ms.liveEventStatusLocked()
	ms.lastActiveAt = now
	liveEv = m.buildLiveUpdateEventLocked(ms, true, ms.lastOutcome)
	liveEv.Activity = &protocol.LiveActivity{Phase: "idle", Label: "", UpdatedAt: nowUnix}
	if startWatchdog && !m.stopping {
		timeout := m.cancelGraceTimeout
		if timeout <= 0 {
			timeout = defaultCancelGraceTimeout
		}
		ms.cancelTimer = time.AfterFunc(timeout, func() {
			m.onCancelWatchdogFired(key, activeTurnID, cancelGen)
		})
	}
	m.mu.Unlock()

	for _, id := range pendingIDs {
		if m.callbacks.OnInteractionResolved != nil {
			m.callbacks.OnInteractionResolved(ctx, protocol.InteractionResolvedEvent{
				MachineID:     m.cfg.MachineID,
				AgentType:     agentType,
				SessionID:     sessionID,
				InteractionID: id,
				LiveRevision:  rev,
				Status:        liveStatus,
			})
		}
		m.notifyInteractionResolvedListeners(key, id)
	}
	if m.callbacks.OnLiveUpdate != nil {
		m.callbacks.OnLiveUpdate(ctx, liveEv)
	}

	if err := d.CancelTurn(ctx, sessionID); err != nil {
		var emitErrReset bool
		var errResetEv protocol.SessionLiveUpdateEvent
		m.mu.Lock()
		if cur, exists := m.sessions[key]; exists {
			if cur.cancelTimer != nil {
				cur.cancelTimer.Stop()
				cur.cancelTimer = nil
			}
			cur.status = "idle"
			cur.cancelling = false
			cur.backgroundRunning = false
			cur.bumpRevision()
			errResetEv = m.buildLiveUpdateEventLocked(cur, true, cur.lastOutcome)
			errResetEv.Activity = &protocol.LiveActivity{Phase: "idle", Label: "", UpdatedAt: m.now().Unix()}
			emitErrReset = true
		}
		m.mu.Unlock()
		if emitErrReset && m.callbacks.OnLiveUpdate != nil {
			m.callbacks.OnLiveUpdate(ctx, errResetEv)
		}
		if m.callbacks.OnSessionUpdated != nil {
			m.callbacks.OnSessionUpdated(ctx, agentType, sessionID)
		}
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	if m.callbacks.OnSessionUpdated != nil {
		m.callbacks.OnSessionUpdated(ctx, agentType, sessionID)
	}
	return nil
}

func (m *Manager) onCancelWatchdogFired(key SessionKey, turnID string, expectedGen uint64) {
	m.mu.Lock()
	ms, ok := m.sessions[key]
	if !ok || m.stopping || !ms.cancelling || ms.cancelGen != expectedGen {
		m.mu.Unlock()
		return
	}
	ms.cancelTimer = nil
	m.mu.Unlock()

	m.handleTurnFinished(key, protocol.TurnOutcome{
		TurnID:     turnID,
		State:      "cancelled",
		StopReason: "cancel_timeout",
		OccurredAt: m.now().Unix(),
	})
}

// ClearSessionError clears terminal error state on an open runtime session,
// transitioning status from "error" to "idle" and clearing lastError, lastErrorAt,
// and any error LiveActivity. Active "running" or "waiting_input" sessions are
// never interrupted or modified. Returns the previous lastErrorAt (if any) and
// whether error state was cleared.
func (m *Manager) ClearSessionError(ctx context.Context, agentType, sessionID string) (int64, bool) {
	if m == nil {
		return 0, false
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	var prevErrAt int64
	var cleared bool
	var emitLive bool
	var liveEv protocol.SessionLiveUpdateEvent
	nowUnix := m.now().Unix()

	m.mu.Lock()
	if ms, ok := m.sessions[key]; ok && ms != nil {
		if ms.status != "running" && ms.status != "waiting_input" && len(ms.pending) == 0 {
			hadErrActivity := ms.activity != nil && ms.activity.Phase == "error"
			hadPartial := len(ms.unpersistedPartialSegments) > 0
			if ms.status == "error" || ms.lastError != "" || ms.lastErrorAt > 0 || hadErrActivity || hadPartial {
				prevErrAt = ms.lastErrorAt
				if ms.status == "error" {
					ms.status = "idle"
				}
				ms.lastError = ""
				ms.lastErrorAt = 0
				ms.unpersistedPartialSegments = nil
				if hadErrActivity {
					ms.activity = nil
				}
				emitLive = hadErrActivity || hadPartial
				ms.bumpRevision()
				if emitLive {
					liveEv = m.buildLiveUpdateEventLocked(ms, false, ms.lastOutcome)
					liveEv.Activity = &protocol.LiveActivity{Phase: "idle", Label: "", UpdatedAt: nowUnix}
				}
				cleared = true
			}
		}
	}
	stopping := m.stopping
	m.mu.Unlock()

	if emitLive && !stopping && m.callbacks.OnLiveUpdate != nil {
		evCtx := ctx
		if evCtx == nil {
			evCtx = m.baseCtx
		}
		m.callbacks.OnLiveUpdate(evCtx, liveEv)
	}
	return prevErrAt, cleared
}

// OverlaySummary returns live runtime status, config, and pending interaction counts for a session.
func (m *Manager) OverlaySummary(agentType, sessionID string) (SessionOverlay, bool) {
	if m == nil {
		return SessionOverlay{}, false
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	defer m.mu.Unlock()
	ms, ok := m.sessions[key]
	if !ok {
		return SessionOverlay{}, false
	}
	status := ms.status
	if len(ms.pending) > 0 {
		status = "waiting_input"
	} else if status == "" {
		status = "idle"
	}
	var lastActivityAt int64
	if ms.activity != nil && ms.activity.UpdatedAt > 0 {
		lastActivityAt = ms.activity.UpdatedAt
	} else if !ms.lastActiveAt.IsZero() {
		lastActivityAt = ms.lastActiveAt.Unix()
	}
	return SessionOverlay{
		RuntimeActive:           true,
		Status:                  status,
		HasExecutedTurn:         ms.hasExecutedTurn,
		PermissionMode:          ms.config.PermissionMode,
		Model:                   ms.config.CurrentModel,
		Effort:                  ms.config.CurrentEffort,
		AgentMode:               ms.config.CurrentAgentMode,
		PendingInteractionCount: len(ms.pending),
		LastActivityAt:          lastActivityAt,
		LastTurnStartedAt:       ms.lastTurnStartedAt,
		LastError:               ms.lastError,
		LastErrorAt:             ms.lastErrorAt,
	}, true
}

// IsSessionWaitingInput reports whether a session currently has unanswered blocking interactions.
func (m *Manager) IsSessionWaitingInput(agentType, sessionID string) bool {
	if m == nil {
		return false
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	defer m.mu.Unlock()
	ms, ok := m.sessions[key]
	if !ok {
		return false
	}
	return ms.status == "waiting_input" || len(ms.pending) > 0
}

// ActiveTurnOwnership reports whether the native runtime currently owns live assistant
// streaming output for (agentType, sessionID). When active && suppressMidTurnAssistant
// (true whenever the active turn is healthy: not degraded and not truncated), watcher's
// ReadMessages suppresses uncommitted mid-turn assistant messages with seq > turnBaseSeq.
func (m *Manager) ActiveTurnOwnership(agentType, sessionID string) (active bool, turnBaseSeq int64, suppressMidTurnAssistant bool) {
	if m == nil {
		return false, 0, false
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	defer m.mu.Unlock()
	ms, ok := m.sessions[key]
	if !ok || ms == nil || ms.activeTurn == nil {
		return false, 0, false
	}
	if ms.cancelling || (ms.status != "running" && ms.status != "waiting_input") {
		return false, 0, false
	}
	healthy := !ms.activeTurn.degraded && !ms.activeTurn.truncated
	return true, ms.activeTurn.turnBaseSeq, healthy
}

// IsSessionBusy reports whether a session has an active turn or pending interaction in the native runtime.
func (m *Manager) IsSessionBusy(agentType, sessionID string) bool {
	if m == nil {
		return false
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	defer m.mu.Unlock()
	ms, ok := m.sessions[key]
	if !ok {
		return false
	}
	return ms.status == "running" || ms.status == "waiting_input" || len(ms.pending) > 0
}

// TurnFinishedSeq returns a monotonic counter incremented under m.mu each time a
// session transitions out of busy in handleTurnFinished before listeners run.
func (m *Manager) TurnFinishedSeq(agentType, sessionID string) uint64 {
	if m == nil {
		return 0
	}
	key := SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	defer m.mu.Unlock()
	ms, ok := m.sessions[key]
	if !ok {
		return 0
	}
	return ms.turnFinishedSeq
}

// RunningProjectPaths returns the project paths of all sessions currently running
// or awaiting input in the native runtime.
func (m *Manager) RunningProjectPaths() []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var paths []string
	seen := make(map[string]struct{})
	for _, ms := range m.sessions {
		if ms == nil || ms.projectPath == "" {
			continue
		}
		if ms.status == "running" || ms.status == "waiting_input" || len(ms.pending) > 0 {
			clean := filepath.Clean(ms.projectPath)
			if _, ok := seen[clean]; !ok {
				seen[clean] = struct{}{}
				paths = append(paths, clean)
			}
		}
	}
	return paths
}

// EvictIdleSessions closes idle native sessions whose inactivity exceeds RuntimeIdleEvictSec.
func (m *Manager) EvictIdleSessions(ctx context.Context) int {
	ttl := time.Duration(m.cfg.EffectiveRuntimeIdleEvictSec()) * time.Second
	now := m.now()

	type victim struct {
		key    SessionKey
		driver Driver
	}
	var victims []victim

	m.mu.Lock()
	for key, ms := range m.sessions {
		if ms.status == "running" || ms.status == "waiting_input" || ms.backgroundRunning || len(ms.pending) > 0 {
			continue
		}
		effectiveTTL := ttl
		if ms.appDataDir != "" && effectiveTTL > isolatedAppDataMaxIdleTTL {
			effectiveTTL = isolatedAppDataMaxIdleTTL
		}
		if now.Sub(ms.lastActiveAt) < effectiveTTL {
			continue
		}
		ms.stopTimersLocked()
		victims = append(victims, victim{key: key, driver: m.drivers[key.AgentType]})
		delete(m.sessions, key)
	}
	m.mu.Unlock()

	for _, v := range victims {
		if v.driver != nil {
			closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = v.driver.CloseSession(closeCtx, v.key.SessionID)
			cancel()
		}
		if m.callbacks.Audit != nil {
			m.callbacks.Audit("runtime_idle_evict", "ok", fmt.Sprintf("agent=%s session=%s", v.key.AgentType, v.key.SessionID))
		}
	}

	// Reap idle zero-session runtime processes (e.g. spawned by ListCatalog) after 60s.
	m.mu.Lock()
	allDrivers := make([]Driver, 0, len(m.drivers))
	for _, d := range m.drivers {
		allDrivers = append(allDrivers, d)
	}
	m.mu.Unlock()
	for _, d := range allDrivers {
		d.EvictIdleProcess(ctx, 60*time.Second)
	}
	m.rolloverIdleStaleBrokers(ctx)
	return len(victims)
}

type catalogInvalidatorDriver interface {
	invalidateCatalogCache()
}

// HasActiveTurns reports whether agentType currently has any running/waiting
// managed sessions or in-flight session open handoffs.
func (m *Manager) HasActiveTurns(agentType string) bool {
	agentType = strings.TrimSpace(agentType)
	if agentType == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, ms := range m.sessions {
		if key.AgentType != agentType || ms == nil {
			continue
		}
		if ms.status == "running" || ms.status == "waiting_input" || len(ms.pending) > 0 {
			return true
		}
	}
	for key := range m.opening {
		if key.AgentType == agentType {
			return true
		}
	}
	return false
}

// RecycleIdleDriver invalidates cached catalog entries for agentType and, if the
// registered driver implements IdleRecyclableDriver and has no active turns,
// gracefully recycles its idle CLI processes and clears idle managed session state.
func (m *Manager) RecycleIdleDriver(ctx context.Context, agentType string) (bool, int) {
	if ctx == nil {
		ctx = context.Background()
	}
	agentType = strings.TrimSpace(agentType)
	if agentType == "" {
		return false, 0
	}

	m.mu.Lock()
	for k := range m.catalogCache {
		if k.agentType == agentType {
			delete(m.catalogCache, k)
		}
	}
	drv := m.drivers[agentType]
	busyManaged := 0
	for key, ms := range m.sessions {
		if key.AgentType != agentType || ms == nil {
			continue
		}
		if ms.status == "running" || ms.status == "waiting_input" || len(ms.pending) > 0 {
			busyManaged++
		}
	}
	openingCount := 0
	for key := range m.opening {
		if key.AgentType == agentType {
			openingCount++
		}
	}
	m.mu.Unlock()

	if drv == nil {
		return false, 0
	}
	if busyManaged > 0 || openingCount > 0 {
		if inv, ok := drv.(catalogInvalidatorDriver); ok {
			inv.invalidateCatalogCache()
		}
		return false, busyManaged
	}
	recyclable, ok := drv.(IdleRecyclableDriver)
	if !ok {
		return false, 0
	}
	recycled, activeTurns := recyclable.RecycleIdle(ctx)
	if recycled {
		m.mu.Lock()
		for key, ms := range m.sessions {
			if key.AgentType != agentType {
				continue
			}
			if ms.status == "running" || ms.status == "waiting_input" || len(ms.pending) > 0 {
				continue
			}
			ms.stopTimersLocked()
			delete(m.sessions, key)
		}
		m.mu.Unlock()
		m.rolloverIdleStaleBrokers(ctx)
	}
	return recycled, activeTurns
}

const (
	staleBrokerKillTimeout = 2 * time.Second
	staleBrokerWaitTimeout = 2 * time.Second
)

func stopAndCloseStaleBroker(ctx context.Context, client *broker.Client, sockPath string) {
	if client == nil {
		return
	}
	killCtx, cancel := context.WithTimeout(ctx, staleBrokerKillTimeout)
	_ = client.KillAll(killCtx, true)
	cancel()
	_ = client.Close()
	if strings.TrimSpace(sockPath) != "" {
		_ = broker.WaitUnavailable(ctx, sockPath, staleBrokerWaitTimeout)
	}
}

func (m *Manager) rolloverIdleStaleBrokers(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.rolloverIdleStaleHumanBroker(ctx)
	m.rolloverIdleStaleBotBroker(ctx)
}

func (m *Manager) rolloverIdleStaleHumanBroker(ctx context.Context) {
	ver := version.Current()
	m.brokerMu.Lock()
	if m.brokerClient == nil || !m.brokerClient.IsStale(ver.Version, ver.Commit) || len(m.brokerConns) > 0 {
		m.brokerMu.Unlock()
		return
	}
	m.brokerMu.Unlock()

	m.brokerDialMu.Lock()
	defer m.brokerDialMu.Unlock()

	m.mu.Lock()
	busy := m.stopping || len(m.opening) > 0
	m.mu.Unlock()
	if busy {
		return
	}

	m.brokerMu.Lock()
	client := m.brokerClient
	if client == nil || !client.IsStale(ver.Version, ver.Commit) || len(m.brokerConns) > 0 {
		m.brokerMu.Unlock()
		return
	}
	sockPath := m.brokerSocketPathLocked()
	m.brokerMu.Unlock()

	statusCtx, cancel := context.WithTimeout(ctx, time.Second)
	status, err := client.Status(statusCtx)
	cancel()
	if err != nil || status == nil || len(status.Procs) > 0 {
		return
	}

	m.mu.Lock()
	busy = m.stopping || len(m.opening) > 0
	m.mu.Unlock()
	if busy {
		return
	}

	m.brokerMu.Lock()
	if m.brokerClient != client || len(m.brokerConns) > 0 {
		m.brokerMu.Unlock()
		return
	}
	m.brokerClientGen = m.brokerGen.Add(1)
	m.brokerClient = nil
	m.brokerMu.Unlock()

	log.Printf("runtime: rolling over now-idle stale runtime-broker (version=%q commit=%q)", client.BinaryVersion(), client.BinaryCommit())
	stopAndCloseStaleBroker(ctx, client, sockPath)
}

func (m *Manager) rolloverIdleStaleBotBroker(ctx context.Context) {
	ver := version.Current()
	m.brokerMu.Lock()
	if m.botBroker.client == nil || !m.botBroker.client.IsStale(ver.Version, ver.Commit) || len(m.botBroker.conns) > 0 {
		m.brokerMu.Unlock()
		return
	}
	m.brokerMu.Unlock()

	m.botBroker.dialMu.Lock()
	defer m.botBroker.dialMu.Unlock()

	m.mu.Lock()
	busy := m.stopping || len(m.opening) > 0
	m.mu.Unlock()
	if busy {
		return
	}

	m.brokerMu.Lock()
	client := m.botBroker.client
	if client == nil || !client.IsStale(ver.Version, ver.Commit) || len(m.botBroker.conns) > 0 {
		m.brokerMu.Unlock()
		return
	}
	sockPath := m.botBrokerSocketPathLocked()
	m.brokerMu.Unlock()

	statusCtx, cancel := context.WithTimeout(ctx, time.Second)
	status, err := client.Status(statusCtx)
	cancel()
	if err != nil || status == nil || len(status.Procs) > 0 {
		return
	}

	m.mu.Lock()
	busy = m.stopping || len(m.opening) > 0
	m.mu.Unlock()
	if busy {
		return
	}

	m.brokerMu.Lock()
	if m.botBroker.client != client || len(m.botBroker.conns) > 0 {
		m.brokerMu.Unlock()
		return
	}
	m.botBroker.clientGen = m.brokerGen.Add(1)
	m.botBroker.client = nil
	m.brokerMu.Unlock()

	log.Printf("runtime: rolling over now-idle stale bot runtime-broker (version=%q commit=%q)", client.BinaryVersion(), client.BinaryCommit())
	stopAndCloseStaleBroker(ctx, client, sockPath)
}

func (m *Manager) handleAutoApproved(key SessionKey, title, optionID string) {
	if m.callbacks.Audit != nil {
		m.callbacks.Audit("runtime_auto_approve", "ok", fmt.Sprintf("agent=%s session=%s option=%s tool=%q", key.AgentType, key.SessionID, optionID, title))
	}
}

func (m *Manager) handlePermissionDecision(key SessionKey, dec PermissionDecision) {
	if m.callbacks.Audit != nil {
		m.callbacks.Audit("runtime_permission_decision", dec.Verdict, fmt.Sprintf("agent=%s session=%s tool=%q kind=%s option=%s reason=%q", key.AgentType, key.SessionID, dec.ToolTitle, dec.ToolKind, dec.OptionID, dec.Reason))
	}
	m.listenersMu.RLock()
	listeners := make([]func(SessionKey, PermissionDecision), len(m.permissionDecisionListeners))
	copy(listeners, m.permissionDecisionListeners)
	m.listenersMu.RUnlock()
	for _, fn := range listeners {
		fn(key, dec)
	}
}

// --- Driver callbacks ---

func (m *Manager) handleConfigChanged(key SessionKey, cfg protocol.SessionConfigState) {
	policy := m.policyFor(key.AgentType)
	norm := m.normalizeSessionConfig(key.AgentType, cfg, policy)
	norm.RuntimeActive = true
	m.mu.Lock()
	if ms, ok := m.sessions[key]; ok {
		ms.config = norm
		ms.lastActiveAt = m.now()
	}
	m.mu.Unlock()
	if m.callbacks.OnSessionUpdated != nil {
		m.callbacks.OnSessionUpdated(m.baseCtx, key.AgentType, key.SessionID)
	}
}

func (m *Manager) handleCommandsChanged(key SessionKey, commands []protocol.SlashCommand) {
	copied := cloneSlashCommands(commands)
	var emit bool
	var rev uint64
	var status string
	m.mu.Lock()
	sessProj := ""
	if ms, ok := m.sessions[key]; ok {
		ms.commands = copied
		ms.lastActiveAt = m.now()
		if p := strings.TrimSpace(ms.projectPath); p != "" {
			sessProj = filepath.Clean(p)
		}
		rev = ms.bumpRevision()
		status = ms.liveEventStatusLocked()
		emit = true
	}
	// Refresh matching catalog cache entries (global or same project) without cross-contaminating other projects.
	for ck, entry := range m.catalogCache {
		if ck.agentType == key.AgentType && (ck.projectPath == "" || ck.projectPath == sessProj) && entry.catalog != nil && len(copied) > 0 {
			updated := cloneCLICatalog(entry.catalog)
			updated.Commands = cloneSlashCommands(copied)
			m.catalogCache[ck] = catalogCacheEntry{catalog: updated, fetchedAt: entry.fetchedAt}
		}
	}
	m.mu.Unlock()

	if emit && m.callbacks.OnLiveUpdate != nil {
		m.callbacks.OnLiveUpdate(m.baseCtx, protocol.SessionLiveUpdateEvent{
			MachineID:         m.cfg.MachineID,
			AgentType:         key.AgentType,
			SessionID:         key.SessionID,
			AvailableCommands: cloneSlashCommands(copied),
			LiveRevision:      rev,
			Status:            status,
		})
	}
}

func (ms *managedSession) suppressLiveUpdates() bool {
	return ms == nil || ms.cancelling || ms.status == "idle" || ms.status == "" || ms.status == "error"
}

func (m *Manager) handleActivity(key SessionKey, act protocol.LiveActivity) {
	if act.UpdatedAt == 0 {
		act.UpdatedAt = m.now().Unix()
	}
	var emit bool
	var promoted bool
	var ev protocol.SessionLiveUpdateEvent

	m.mu.Lock()
	ms, ok := m.sessions[key]
	if !ok {
		m.mu.Unlock()
		return
	}
	if ms.suppressLiveUpdates() {
		canTryWakeup := !ms.cancelling && (ms.status == "idle" || ms.status == "") && clidesc.HasBackgroundRunState(key.AgentType)
		m.mu.Unlock()
		if !canTryWakeup || !m.checkAdapterStillRunning(key) {
			return
		}
		baseSeq, _ := m.lookupSessionSeqWatermark(key)
		m.mu.Lock()
		ms, ok = m.sessions[key]
		if !ok || ms.cancelling {
			m.mu.Unlock()
			return
		}
		if ms.suppressLiveUpdates() {
			if ms.status != "idle" && ms.status != "" {
				m.mu.Unlock()
				return
			}
			ms.status = "running"
			ms.hasExecutedTurn = true
			if ms.activeTurn == nil {
				ms.startTurnLocked(fmt.Sprintf("wakeup-%d", m.now().UnixNano()), baseSeq)
			}
			promoted = true
		}
	}
	cp := act
	ms.activity = &cp
	ms.lastActiveAt = m.now()
	ms.bumpRevision()
	ev = m.buildLiveUpdateEventLocked(ms, false, nil)
	emit = true
	m.mu.Unlock()

	if emit && m.callbacks.OnLiveUpdate != nil {
		m.callbacks.OnLiveUpdate(m.baseCtx, ev)
	}
	if promoted && m.callbacks.OnSessionUpdated != nil {
		m.callbacks.OnSessionUpdated(m.baseCtx, key.AgentType, key.SessionID)
	}

	m.listenersMu.RLock()
	listeners := make([]func(SessionKey, protocol.LiveActivity), len(m.activityListeners))
	copy(listeners, m.activityListeners)
	m.listenersMu.RUnlock()
	for _, fn := range listeners {
		fn(key, act)
	}

	if promoted && !m.checkAdapterStillRunning(key) {
		m.FinishBackgroundWakeup(key.AgentType, key.SessionID)
	}
}

// AddActivityListener registers a callback invoked on every driver LiveActivity event.
func (m *Manager) AddActivityListener(fn func(key SessionKey, act protocol.LiveActivity)) {
	if fn == nil {
		return
	}
	m.listenersMu.Lock()
	m.activityListeners = append(m.activityListeners, fn)
	m.listenersMu.Unlock()
}

// AddTurnFinishedListener registers a callback invoked whenever a native session turn completes.
func (m *Manager) AddTurnFinishedListener(fn func(key SessionKey, err error)) {
	if fn == nil {
		return
	}
	m.listenersMu.Lock()
	m.turnFinishedListeners = append(m.turnFinishedListeners, fn)
	m.listenersMu.Unlock()
}

// AddInteractionRequestedListener registers a callback invoked whenever a native session pauses for human approval/input.
func (m *Manager) AddInteractionRequestedListener(fn func(key SessionKey, item protocol.PendingInteraction)) {
	if fn == nil {
		return
	}
	m.listenersMu.Lock()
	m.interactionListeners = append(m.interactionListeners, fn)
	m.listenersMu.Unlock()
}

// AddInteractionResolvedListener registers a callback invoked whenever a pending runtime interaction is resolved or cleared.
func (m *Manager) AddInteractionResolvedListener(fn func(key SessionKey, interactionID string)) {
	if fn == nil {
		return
	}
	m.listenersMu.Lock()
	m.interactionResolvedListeners = append(m.interactionResolvedListeners, fn)
	m.listenersMu.Unlock()
}

func (m *Manager) notifyInteractionResolvedListeners(key SessionKey, interactionID string) {
	m.listenersMu.RLock()
	listeners := make([]func(SessionKey, string), len(m.interactionResolvedListeners))
	copy(listeners, m.interactionResolvedListeners)
	m.listenersMu.RUnlock()
	for _, fn := range listeners {
		fn(key, interactionID)
	}
}

// AddPermissionDecisionListener registers a callback invoked whenever a driver makes a permission decision
// (auto_approved, escalated, or cancelled).
func (m *Manager) AddPermissionDecisionListener(fn func(key SessionKey, dec PermissionDecision)) {
	if fn == nil {
		return
	}
	m.listenersMu.Lock()
	m.permissionDecisionListeners = append(m.permissionDecisionListeners, fn)
	m.listenersMu.Unlock()
}

func (m *Manager) handleTurnStarted(key SessionKey, turnID string) {
	baseSeq, _ := m.lookupSessionSeqWatermark(key)
	var emit bool
	var ev protocol.SessionLiveUpdateEvent
	var snap *ActiveTurnSnapshot

	m.mu.Lock()
	ms, ok := m.sessions[key]
	if !ok || ms.cancelling {
		m.mu.Unlock()
		return
	}
	newTurn := false
	if ms.activeTurn == nil {
		ms.startTurnLocked(turnID, baseSeq)
		newTurn = true
	} else if turnID != "" && ms.activeTurn.turnID == "" {
		ms.activeTurn.turnID = turnID
	} else if turnID != "" && ms.activeTurn.turnID != turnID {
		ms.startTurnLocked(turnID, baseSeq)
		newTurn = true
	}
	if ms.status != "waiting_input" {
		ms.status = "running"
	}
	now := m.now()
	ms.backgroundRunning = false
	ms.hasExecutedTurn = true
	if newTurn || ms.lastTurnStartedAt == 0 {
		ms.lastTurnStartedAt = now.Unix()
	}
	ms.lastActiveAt = now
	ms.bumpRevision()
	ev = m.buildLiveUpdateEventLocked(ms, false, nil)
	snap = buildActiveTurnSnapshotLocked(ms)
	ms.lastSnapshotSync = now
	emit = true
	m.mu.Unlock()

	if snap != nil {
		m.syncSessionActiveTurnSnapshot(key, snap)
	}
	if emit && m.callbacks.OnLiveUpdate != nil {
		m.callbacks.OnLiveUpdate(m.baseCtx, ev)
	}
}

func (m *Manager) handleContentDelta(key SessionKey, turnID, segmentID, delta string) {
	if delta == "" {
		return
	}
	dispatchSeq := m.currentDispatchBrokerSeq(key)
	var emitNow bool
	var promoted bool
	var ev protocol.SessionLiveUpdateEvent
	var snap *ActiveTurnSnapshot

	// Look up watermark lazily only if activeTurn needs to be initialized.
	m.mu.Lock()
	ms, ok := m.sessions[key]
	if !ok {
		m.mu.Unlock()
		return
	}
	suppressed := ms.suppressLiveUpdates()
	canTryWakeup := suppressed && !ms.cancelling && (ms.status == "idle" || ms.status == "") && clidesc.HasBackgroundRunState(key.AgentType)
	needWatermark := canTryWakeup || ms.activeTurn == nil || (turnID != "" && ms.activeTurn.turnID != "" && ms.activeTurn.turnID != turnID)
	m.mu.Unlock()

	if suppressed {
		if !canTryWakeup || !m.checkAdapterStillRunning(key) {
			return
		}
	}

	var baseSeq int64
	if needWatermark {
		baseSeq, _ = m.lookupSessionSeqWatermark(key)
	}

	m.mu.Lock()
	ms, ok = m.sessions[key]
	if !ok || ms.cancelling {
		m.mu.Unlock()
		return
	}
	if ms.suppressLiveUpdates() {
		if !canTryWakeup || (ms.status != "idle" && ms.status != "") {
			m.mu.Unlock()
			return
		}
		ms.status = "running"
		ms.hasExecutedTurn = true
		turnID = fmt.Sprintf("wakeup-%d", m.now().UnixNano())
		ms.startTurnLocked(turnID, baseSeq)
		promoted = true
	} else if ms.activeTurn == nil {
		ms.startTurnLocked(turnID, baseSeq)
	} else if turnID != "" && ms.activeTurn.turnID != "" && ms.activeTurn.turnID != turnID {
		ms.startTurnLocked(turnID, baseSeq)
	} else if turnID != "" && ms.activeTurn.turnID == "" {
		ms.activeTurn.turnID = turnID
	}

	now := m.now()
	nowUnix := now.Unix()
	if dispatchSeq > ms.activeTurn.lastBrokerSeq {
		ms.activeTurn.lastBrokerSeq = dispatchSeq
	}
	changed := ms.activeTurn.appendDelta(segmentID, delta, nowUnix)
	if !changed {
		m.mu.Unlock()
		if promoted {
			if m.callbacks.OnSessionUpdated != nil {
				m.callbacks.OnSessionUpdated(m.baseCtx, key.AgentType, key.SessionID)
			}
			if !m.checkAdapterStillRunning(key) {
				m.FinishBackgroundWakeup(key.AgentType, key.SessionID)
			}
		}
		return
	}
	ms.lastActiveAt = now
	ms.activity = &protocol.LiveActivity{
		Phase:     "streaming",
		Label:     "Responding...",
		UpdatedAt: nowUnix,
	}
	throttle := m.streamThrottle
	if throttle <= 0 {
		throttle = defaultStreamThrottle
	}
	if now.Sub(ms.lastStreamEmit) >= throttle || ms.activeTurn.truncated {
		ms.lastStreamEmit = now
		ms.streamDirty = false
		if ms.streamTimer != nil {
			ms.streamTimer.Stop()
			ms.streamTimer = nil
		}
		ms.bumpRevision()
		ev = m.buildLiveUpdateEventLocked(ms, false, nil)
		emitNow = true
	} else {
		ms.streamDirty = true
		if ms.streamTimer == nil && !m.stopping {
			wait := throttle - now.Sub(ms.lastStreamEmit)
			ms.streamTimer = time.AfterFunc(wait, func() {
				m.flushStreamingDelta(key)
			})
		}
	}
	if !ms.useBotBroker && !m.stopping && now.Sub(ms.lastSnapshotSync) >= defaultSnapshotSyncInterval {
		snap = buildActiveTurnSnapshotLocked(ms)
		ms.lastSnapshotSync = now
	}
	m.mu.Unlock()

	if snap != nil {
		m.syncSessionActiveTurnSnapshot(key, snap)
	}
	if emitNow && m.callbacks.OnLiveUpdate != nil {
		m.callbacks.OnLiveUpdate(m.baseCtx, ev)
	}
	if promoted {
		if m.callbacks.OnSessionUpdated != nil {
			m.callbacks.OnSessionUpdated(m.baseCtx, key.AgentType, key.SessionID)
		}
		if !m.checkAdapterStillRunning(key) {
			m.FinishBackgroundWakeup(key.AgentType, key.SessionID)
		}
	}
}

func (m *Manager) handleSegmentBoundary(key SessionKey, turnID, segmentID, _ string) {
	dispatchSeq := m.currentDispatchBrokerSeq(key)
	var emitNow bool
	var ev protocol.SessionLiveUpdateEvent
	var snap *ActiveTurnSnapshot

	m.mu.Lock()
	ms, ok := m.sessions[key]
	if !ok || ms.suppressLiveUpdates() || ms.activeTurn == nil {
		m.mu.Unlock()
		return
	}
	if turnID != "" && ms.activeTurn.turnID != "" && ms.activeTurn.turnID != turnID {
		m.mu.Unlock()
		return
	}
	now := m.now()
	if dispatchSeq > ms.activeTurn.lastBrokerSeq {
		ms.activeTurn.lastBrokerSeq = dispatchSeq
	}
	sealed := ms.activeTurn.sealActiveSegment(segmentID, now.Unix())
	if sealed || ms.streamDirty {
		if ms.streamTimer != nil {
			ms.streamTimer.Stop()
			ms.streamTimer = nil
		}
		ms.streamDirty = false
		ms.lastStreamEmit = now
		ms.lastActiveAt = now
		ms.bumpRevision()
		ev = m.buildLiveUpdateEventLocked(ms, false, nil)
		emitNow = true
	}
	if sealed && !m.stopping {
		snap = buildActiveTurnSnapshotLocked(ms)
		ms.lastSnapshotSync = now
	}
	m.mu.Unlock()

	if snap != nil {
		m.syncSessionActiveTurnSnapshot(key, snap)
	}
	if emitNow && m.callbacks.OnLiveUpdate != nil {
		m.callbacks.OnLiveUpdate(m.baseCtx, ev)
	}
}

func (m *Manager) handleReplayDegraded(key SessionKey, droppedFrames uint64, reason string) {
	var emitNow bool
	var ev protocol.SessionLiveUpdateEvent

	m.mu.Lock()
	ms, ok := m.sessions[key]
	if !ok || m.stopping {
		m.mu.Unlock()
		return
	}
	if ms.activeTurn == nil && (ms.status == "running" || ms.status == "waiting_input") {
		ms.activeTurn = &activeTurnState{}
	}
	if ms.activeTurn != nil {
		ms.activeTurn.degraded = true
		if strings.TrimSpace(reason) == "" {
			reason = fmt.Sprintf("replay degraded (%d dropped frames)", droppedFrames)
		}
		ms.activeTurn.degradedReason = reason
		ms.lastActiveAt = m.now()
		ms.bumpRevision()
		ev = m.buildLiveUpdateEventLocked(ms, false, nil)
		emitNow = true
	}
	scanSessionNow := m.callbacks.ScanSessionNow
	m.mu.Unlock()

	if emitNow && m.callbacks.OnLiveUpdate != nil {
		m.callbacks.OnLiveUpdate(m.baseCtx, ev)
	}
	if emitNow && scanSessionNow != nil {
		scanCtx, cancel := context.WithTimeout(m.baseCtx, time.Second)
		scanSessionNow(scanCtx, key.AgentType, key.SessionID)
		cancel()
	}
}

func (m *Manager) flushStreamingDelta(key SessionKey) {
	var emitNow bool
	var ev protocol.SessionLiveUpdateEvent

	m.mu.Lock()
	ms, ok := m.sessions[key]
	if ok {
		ms.streamTimer = nil
		if ms.streamDirty && !m.stopping && !ms.suppressLiveUpdates() {
			ms.streamDirty = false
			ms.lastStreamEmit = m.now()
			ms.bumpRevision()
			ev = m.buildLiveUpdateEventLocked(ms, false, nil)
			emitNow = true
		} else {
			ms.streamDirty = false
		}
	}
	m.mu.Unlock()

	if emitNow && m.callbacks.OnLiveUpdate != nil {
		m.callbacks.OnLiveUpdate(m.baseCtx, ev)
	}
}

func (m *Manager) handleInteractionRequested(key SessionKey, item protocol.PendingInteraction) {
	now := m.now()
	nowUnix := now.Unix()
	item.MachineID = m.cfg.MachineID
	item.AgentType = key.AgentType
	item.SessionID = key.SessionID
	if item.CreatedAt == 0 {
		item.CreatedAt = nowUnix
	}

	var liveEv protocol.SessionLiveUpdateEvent
	var rev uint64
	var snap *ActiveTurnSnapshot

	m.mu.Lock()
	ms, ok := m.sessions[key]
	if !ok || ms.cancelling {
		m.mu.Unlock()
		return
	}
	// Flush any pending throttled deltas and seal the active streaming segment before pausing.
	if ms.streamTimer != nil {
		ms.streamTimer.Stop()
		ms.streamTimer = nil
	}
	ms.streamDirty = false
	ms.lastStreamEmit = now
	if ms.activeTurn != nil {
		ms.activeTurn.sealAllSegments(nowUnix)
	}
	if _, dup := ms.pending[item.InteractionID]; !dup {
		ms.pendingOrder = append(ms.pendingOrder, item.InteractionID)
	}
	ms.pending[item.InteractionID] = item
	ms.status = "waiting_input"
	ms.lastActiveAt = now
	ms.activity = &protocol.LiveActivity{
		Phase:     "waiting_input",
		Label:     "Waiting for your response",
		UpdatedAt: nowUnix,
	}
	rev = ms.bumpRevision()
	liveEv = m.buildLiveUpdateEventLocked(ms, false, nil)
	if !m.stopping {
		snap = buildActiveTurnSnapshotLocked(ms)
		if snap != nil {
			ms.lastSnapshotSync = now
		}
	}
	m.mu.Unlock()

	if snap != nil {
		m.syncSessionActiveTurnSnapshot(key, snap)
	}
	if m.callbacks.OnLiveUpdate != nil {
		m.callbacks.OnLiveUpdate(m.baseCtx, liveEv)
	}

	var projName, sessTitle string
	if m.callbacks.LookupSessionMeta != nil {
		projName, sessTitle = m.callbacks.LookupSessionMeta(key.AgentType, key.SessionID)
	}
	if m.callbacks.OnInteractionRequested != nil {
		m.callbacks.OnInteractionRequested(m.baseCtx, protocol.InteractionRequestedEvent{
			PendingInteraction: item,
			MachineName:        m.cfg.MachineName,
			ProjectName:        projName,
			SessionTitle:       sessTitle,
			Notify:             true,
			LiveRevision:       rev,
			Status:             "waiting_input",
		})
	}
	if m.callbacks.OnSessionUpdated != nil {
		m.callbacks.OnSessionUpdated(m.baseCtx, key.AgentType, key.SessionID)
	}

	m.listenersMu.RLock()
	listeners := make([]func(SessionKey, protocol.PendingInteraction), len(m.interactionListeners))
	copy(listeners, m.interactionListeners)
	m.listenersMu.RUnlock()
	for _, fn := range listeners {
		fn(key, item)
	}
}

func (m *Manager) handleInteractionResolved(key SessionKey, interactionID string) {
	m.markInteractionResolved(m.baseCtx, key, interactionID)
}

func (m *Manager) markInteractionResolved(ctx context.Context, key SessionKey, interactionID string) {
	var existed bool
	var emitLive bool
	var liveEv protocol.SessionLiveUpdateEvent
	var rev uint64
	var nextStatus string
	var snap *ActiveTurnSnapshot
	m.mu.Lock()
	if ms, ok := m.sessions[key]; ok {
		if _, found := ms.pending[interactionID]; found {
			delete(ms.pending, interactionID)
			delete(ms.resolving, interactionID)
			kept := ms.pendingOrder[:0]
			for _, id := range ms.pendingOrder {
				if id != interactionID {
					kept = append(kept, id)
				}
			}
			ms.pendingOrder = kept
			existed = true
		}
		if len(ms.pending) == 0 && ms.status == "waiting_input" {
			ms.status = "running"
			act := protocol.LiveActivity{
				Phase:     "thinking",
				Label:     "Continuing...",
				UpdatedAt: m.now().Unix(),
			}
			ms.activity = &act
			emitLive = true
		}
		now := m.now()
		ms.lastActiveAt = now
		if existed {
			rev = ms.bumpRevision()
			nextStatus = ms.liveEventStatusLocked()
			if emitLive {
				liveEv = m.buildLiveUpdateEventLocked(ms, false, nil)
			}
			if !m.stopping {
				snap = buildActiveTurnSnapshotLocked(ms)
				if snap != nil {
					ms.lastSnapshotSync = now
				}
			}
		}
	}
	m.mu.Unlock()

	if snap != nil {
		m.syncSessionActiveTurnSnapshot(key, snap)
	}
	if existed {
		if m.callbacks.OnInteractionResolved != nil {
			m.callbacks.OnInteractionResolved(ctx, protocol.InteractionResolvedEvent{
				MachineID:     m.cfg.MachineID,
				AgentType:     key.AgentType,
				SessionID:     key.SessionID,
				InteractionID: interactionID,
				LiveRevision:  rev,
				Status:        nextStatus,
			})
		}
		m.notifyInteractionResolvedListeners(key, interactionID)
		if emitLive && m.callbacks.OnLiveUpdate != nil {
			m.callbacks.OnLiveUpdate(ctx, liveEv)
		}
		if m.callbacks.OnSessionUpdated != nil {
			m.callbacks.OnSessionUpdated(ctx, key.AgentType, key.SessionID)
		}
	}
}

func (m *Manager) handleTurnFinished(key SessionKey, outcome protocol.TurnOutcome) {
	now := m.now()
	nowUnix := now.Unix()
	if outcome.OccurredAt == 0 {
		outcome.OccurredAt = nowUnix
	}

	var existed, stopping, ignored bool
	var wasCancelling bool
	var cancelGen uint64
	var turnRef *activeTurnState
	var turnBaseSeq int64
	var clonedSegs []protocol.LiveSegment
	var hasFlushEv bool
	var flushEv protocol.SessionLiveUpdateEvent
	var scanSessionNow func(ctx context.Context, agentType, sessionID string)

	m.mu.Lock()
	stopping = m.stopping
	scanSessionNow = m.callbacks.ScanSessionNow
	if ms, ok := m.sessions[key]; ok && !stopping {
		existed = true
		if outcome.TurnID != "" && ms.activeTurn != nil && ms.activeTurn.turnID != "" && ms.activeTurn.turnID != outcome.TurnID {
			ignored = true
		} else if !ms.cancelling && ms.activeTurn == nil && ms.status != "running" && ms.status != "waiting_input" {
			ignored = true
		} else {
			ms.stopTimersLocked()
			wasCancelling = ms.cancelling
			cancelGen = ms.cancelGen
			turnRef = ms.activeTurn
			if ms.activeTurn != nil {
				ms.activeTurn.sealAllSegments(nowUnix)
				turnBaseSeq = ms.activeTurn.turnBaseSeq
				clonedSegs = cloneLiveSegments(ms.activeTurn.segments)
				if outcome.TurnID == "" {
					outcome.TurnID = ms.activeTurn.turnID
				}
				if outcome.State == "" && outcome.Error == "" && ms.activeTurn.truncated {
					outcome.State = "truncated"
				} else if outcome.State == "completed" && ms.activeTurn.truncated {
					outcome.State = "truncated"
				}
			}
			if ms.streamDirty && !wasCancelling && len(clonedSegs) > 0 {
				ms.bumpRevision()
				flushEv = m.buildLiveUpdateEventLocked(ms, false, nil)
				hasFlushEv = true
			}
			ms.streamDirty = false
		}
	}
	m.mu.Unlock()

	if !existed || stopping || ignored {
		return
	}
	if hasFlushEv && m.callbacks.OnLiveUpdate != nil {
		m.callbacks.OnLiveUpdate(m.baseCtx, flushEv)
	}

	if wasCancelling {
		outcome.State = "cancelled"
		if outcome.StopReason == "" {
			outcome.StopReason = "cancelled"
		}
		outcome.Error = ""
	} else {
		if outcome.State == "" {
			if outcome.Error != "" {
				outcome.State = "error"
			} else {
				outcome.State = "completed"
			}
		}
		if outcome.Error != "" {
			outcome.Error = protocol.SanitizeErrorSummary(outcome.Error)
		}
	}

	// Targeted single-session rescan before releasing activeTurn ownership so disk
	// transcript state is up-to-date and we can detect unpersisted partial output.
	if scanSessionNow != nil {
		scanCtx, cancel := context.WithTimeout(m.baseCtx, time.Second)
		scanSessionNow(scanCtx, key.AgentType, key.SessionID)
		cancel()
	}

	keepUnpersisted := false
	if isAbnormalOutcomeState(outcome.State) && len(clonedSegs) > 0 {
		latestAssistantSeq, _ := m.lookupSessionSeqWatermark(key)
		if latestAssistantSeq <= turnBaseSeq {
			keepUnpersisted = true
		}
	}

	bgStillRunning := !wasCancelling &&
		outcome.State != "cancelled" &&
		outcome.State != "error" &&
		outcome.State != "interrupted" &&
		!strings.HasPrefix(outcome.TurnID, "wakeup-") &&
		clidesc.HasBackgroundRunState(key.AgentType) &&
		m.checkAdapterStillRunning(key)

	var clearedIDs []string
	var resetEv protocol.SessionLiveUpdateEvent
	var rev uint64
	var finalStatus string
	var turnErr error

	m.mu.Lock()
	stopping = m.stopping
	ms, ok := m.sessions[key]
	if !ok || stopping {
		m.mu.Unlock()
		return
	}
	// If a brand-new turn started or another finish/cancel raced while ScanSessionNow was running, do not clobber it.
	if ms.activeTurn != turnRef {
		m.mu.Unlock()
		return
	}
	if wasCancelling && (!ms.cancelling || ms.cancelGen != cancelGen) {
		m.mu.Unlock()
		return
	}
	if !wasCancelling && turnRef == nil && ms.status != "running" && ms.status != "waiting_input" {
		m.mu.Unlock()
		return
	}
	ms.stopTimersLocked()
	ms.streamDirty = false
	ms.activeTurn = nil
	ms.hasExecutedTurn = true
	ms.turnFinishedSeq++
	ms.cancelling = false
	ms.backgroundRunning = bgStillRunning
	ocCopy := outcome
	ms.lastOutcome = &ocCopy
	if len(clonedSegs) > 0 {
		ms.lastCompletedMarkdown = strings.TrimSpace(joinLiveSegmentsMarkdown(clonedSegs))
	} else {
		ms.lastCompletedMarkdown = ""
	}
	if keepUnpersisted {
		ms.unpersistedPartialSegments = clonedSegs
	} else {
		ms.unpersistedPartialSegments = nil
	}

	var liveAct *protocol.LiveActivity
	if !wasCancelling && (outcome.State == "error" || outcome.State == "interrupted") {
		errMsg := outcome.Error
		if errMsg == "" {
			errMsg = "Agent turn failed"
		}
		ms.status = "error"
		ms.backgroundRunning = false
		ms.lastError = errMsg
		ms.lastErrorAt = nowUnix
		act := protocol.LiveActivity{Phase: "error", Label: errMsg, UpdatedAt: nowUnix}
		ms.activity = &act
		cp := act
		liveAct = &cp
		turnErr = errors.New(errMsg)
	} else {
		ms.status = "idle"
		ms.lastError = ""
		ms.lastErrorAt = 0
		ms.activity = nil
		if !bgStillRunning {
			liveAct = &protocol.LiveActivity{Phase: "idle", Label: "", UpdatedAt: nowUnix}
		}
	}
	clearedIDs = append(clearedIDs, ms.pendingOrder...)
	ms.pendingOrder = nil
	ms.pending = make(map[string]protocol.PendingInteraction)
	ms.resolving = make(map[string]bool)
	ms.lastActiveAt = now
	rev = ms.bumpRevision()
	finalStatus = ms.liveEventStatusLocked()
	resetEv = m.buildLiveUpdateEventLocked(ms, true, &ocCopy)
	resetEv.Activity = liveAct
	m.mu.Unlock()

	for _, id := range clearedIDs {
		if m.callbacks.OnInteractionResolved != nil {
			m.callbacks.OnInteractionResolved(m.baseCtx, protocol.InteractionResolvedEvent{
				MachineID:     m.cfg.MachineID,
				AgentType:     key.AgentType,
				SessionID:     key.SessionID,
				InteractionID: id,
				LiveRevision:  rev,
				Status:        finalStatus,
			})
		}
		m.notifyInteractionResolvedListeners(key, id)
	}
	if m.callbacks.OnLiveUpdate != nil {
		m.callbacks.OnLiveUpdate(m.baseCtx, resetEv)
	}
	if m.callbacks.OnTurnFinished != nil {
		m.callbacks.OnTurnFinished(m.baseCtx, key.AgentType, key.SessionID, turnErr)
	}
	if m.callbacks.OnSessionUpdated != nil {
		m.callbacks.OnSessionUpdated(m.baseCtx, key.AgentType, key.SessionID)
	}

	m.listenersMu.RLock()
	turnListeners := make([]func(SessionKey, error), len(m.turnFinishedListeners))
	copy(turnListeners, m.turnFinishedListeners)
	m.listenersMu.RUnlock()
	for _, fn := range turnListeners {
		fn(key, turnErr)
	}

	if bgStillRunning && !m.checkAdapterStillRunning(key) {
		m.FinishBackgroundWakeup(key.AgentType, key.SessionID)
	}
}

func (m *Manager) handleProcessExited(agentType string, sessionIDs []string, err error) {
	type cleared struct {
		key        SessionKey
		wasActive  bool
		pendingIDs []string
		rev        uint64
		turnID     string
	}
	var affected []cleared

	m.mu.Lock()
	stopping := m.stopping
	targetSet := make(map[string]bool, len(sessionIDs))
	for _, sid := range sessionIDs {
		targetSet[sid] = true
	}
	for key, ms := range m.sessions {
		if key.AgentType != agentType {
			continue
		}
		if len(targetSet) > 0 && !targetSet[key.SessionID] {
			continue
		}
		ms.stopTimersLocked()
		wasActive := ms.status == "running" || ms.status == "waiting_input" || len(ms.pending) > 0
		var tid string
		if ms.activeTurn != nil {
			tid = ms.activeTurn.turnID
		}
		rev := ms.bumpRevision()
		affected = append(affected, cleared{
			key:        key,
			wasActive:  wasActive,
			pendingIDs: append([]string(nil), ms.pendingOrder...),
			rev:        rev,
			turnID:     tid,
		})
		delete(m.sessions, key)
	}
	m.mu.Unlock()

	if stopping {
		return
	}
	nowUnix := m.now().Unix()
	exitErr := err
	if exitErr == nil {
		exitErr = fmt.Errorf("%s runtime process exited unexpectedly", agentType)
	}
	sanitizedExit := protocol.SanitizeErrorSummary(exitErr.Error())
	if sanitizedExit == "" {
		sanitizedExit = fmt.Sprintf("%s runtime process exited unexpectedly", agentType)
	}
	for _, a := range affected {
		status := "idle"
		var oc *protocol.TurnOutcome
		if a.wasActive {
			status = "error"
			oc = &protocol.TurnOutcome{
				TurnID:     a.turnID,
				State:      "interrupted",
				Error:      sanitizedExit,
				OccurredAt: nowUnix,
			}
		}
		for _, id := range a.pendingIDs {
			if m.callbacks.OnInteractionResolved != nil {
				m.callbacks.OnInteractionResolved(m.baseCtx, protocol.InteractionResolvedEvent{
					MachineID:     m.cfg.MachineID,
					AgentType:     a.key.AgentType,
					SessionID:     a.key.SessionID,
					InteractionID: id,
					LiveRevision:  a.rev,
					Status:        status,
				})
			}
			m.notifyInteractionResolvedListeners(a.key, id)
		}
		if m.callbacks.OnLiveUpdate != nil {
			act := &protocol.LiveActivity{Phase: "idle", Label: "", UpdatedAt: nowUnix}
			if a.wasActive {
				act = &protocol.LiveActivity{Phase: "error", Label: sanitizedExit, UpdatedAt: nowUnix}
			}
			m.callbacks.OnLiveUpdate(m.baseCtx, protocol.SessionLiveUpdateEvent{
				MachineID:    m.cfg.MachineID,
				AgentType:    a.key.AgentType,
				SessionID:    a.key.SessionID,
				Activity:     act,
				ResetStream:  true,
				LiveRevision: a.rev,
				Status:       status,
				Outcome:      oc,
			})
		}
		if a.wasActive && m.callbacks.OnTurnFinished != nil {
			m.callbacks.OnTurnFinished(m.baseCtx, a.key.AgentType, a.key.SessionID, exitErr)
		}
		if m.callbacks.OnSessionUpdated != nil {
			m.callbacks.OnSessionUpdated(m.baseCtx, a.key.AgentType, a.key.SessionID)
		}
	}
	if err != nil && m.callbacks.Audit != nil {
		m.callbacks.Audit("runtime_process_exit", "error", fmt.Sprintf("agent=%s err=%v", agentType, err))
	}
}
