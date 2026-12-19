package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/66Ronghua99/Hydra/internal/agent/clidesc"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// CodexDriverOptions configures the native `codex app-server --stdio` driver.
type CodexDriverOptions struct {
	DefaultBinary  string
	Args           []string // defaults to []string{"app-server", "--stdio"}
	ExtraEnv       []string
	EnvProvider    func() []string
	InitTimeout    time.Duration
	RequestTimeout time.Duration
}

type codexPendingReq struct {
	threadID string
	ch       chan InteractionResponse
}

type codexPersistedThread struct {
	ThreadID           string                      `json:"thread_id"`
	ProjectPath        string                      `json:"project_path"`
	PermissionMode     string                      `json:"permission_mode,omitempty"`
	AllowFull          bool                        `json:"allow_full,omitempty"`
	AutoApproveTools   bool                        `json:"auto_approve_tools,omitempty"`
	ToolApprovalMode   string                      `json:"tool_approval_mode,omitempty"`
	Config             protocol.SessionConfigState `json:"config"`
	Commands           []protocol.SlashCommand     `json:"commands,omitempty"`
	ActiveTurn         bool                        `json:"active_turn"`
	ActiveTurnID       string                      `json:"active_turn_id,omitempty"`
	TurnActive         bool                        `json:"turn_active"`
	TurnStartRPCID     int64                       `json:"turn_start_rpc_id,omitempty"`
	PendingCancel      bool                        `json:"pending_cancel,omitempty"`
	CancelledTurnID    string                      `json:"cancelled_turn_id,omitempty"`
	ActiveTurnSnapshot *ActiveTurnSnapshot         `json:"active_turn_snapshot,omitempty"`
}

type codexAttachedState struct {
	procs      []broker.ProcSnapshot
	tombstones []broker.ExitedTombstone
	cursors    map[string]procReplayCursor
	botBroker  bool
}

type codexThreadMeta struct {
	threadID           string
	projectPath        string
	botBroker          bool
	conn               *jsonrpcConn
	permissionMode     string
	allowFull          bool
	autoApproveTools   bool
	toolApprovalMode   string
	config             protocol.SessionConfigState
	commands           []protocol.SlashCommand
	activeTurnID       string
	turnActive         bool
	turnStartRPCID     int64
	turnStartCancel    context.CancelFunc
	pendingCancel      bool
	cancelledTurnID    string
	lastRetryEmit      time.Time
	lastRetryLabel      string
	activeTurnSnapshot  *ActiveTurnSnapshot
	lastSnapshotLiveRev uint64
}

type codexSkillEntry struct {
	Name        string
	Description string
	Path        string
}

type codexSkillCacheEntry struct {
	byName    map[string]codexSkillEntry
	commands  []protocol.SlashCommand
	fetchedAt time.Time
}

const (
	codexCatalogTTL           = 5 * time.Minute
	codexSkillCacheTTL        = 2 * time.Minute
	codexSkillCacheMaxEntries = 64
)

// CodexDriver implements Driver using Codex's official `codex app-server --stdio` JSON-RPC protocol.
type CodexDriver struct {
	opts CodexDriverOptions

	connStartMu           sync.Mutex
	detachMu              sync.RWMutex
	upsertMu              sync.Mutex
	mu                    sync.Mutex
	cb                    DriverCallbacks
	conn                  *jsonrpcConn
	botConn               *jsonrpcConn
	connInUse             int
	botConnInUse          int
	lastUsedAt            time.Time
	botLastUsedAt         time.Time
	threads               map[string]*codexThreadMeta
	pending               map[string]*codexPendingReq
	catalog               *protocol.CLICatalog
	catalogFetchedAt      time.Time
	skillCache            map[string]codexSkillCacheEntry
	brokerEnsureFn        func(ctx context.Context) (*broker.Client, error)
	brokerBotEnsureFn     func(ctx context.Context) (*broker.Client, error)
	brokerRegisterFn      func(procID string, conn *jsonrpcConn)
	brokerUnregisterFn    func(procID string, conn *jsonrpcConn)
	brokerBotRegisterFn   func(procID string, conn *jsonrpcConn)
	brokerBotUnregisterFn func(procID string, conn *jsonrpcConn)
	attachedByClient      map[*broker.Client]codexAttachedState
	detached              bool
	baseCtx               context.Context
	cancel                context.CancelFunc
}

func NewCodexDriver(opts CodexDriverOptions) *CodexDriver {
	if strings.TrimSpace(opts.DefaultBinary) == "" {
		opts.DefaultBinary = "codex"
	}
	if len(opts.Args) == 0 {
		opts.Args = []string{"app-server", "--stdio"}
	}
	if opts.InitTimeout <= 0 {
		opts.InitTimeout = 10 * time.Second
	}
	if opts.RequestTimeout <= 0 {
		opts.RequestTimeout = 30 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &CodexDriver{
		opts:             opts,
		threads:          make(map[string]*codexThreadMeta),
		pending:          make(map[string]*codexPendingReq),
		skillCache:       make(map[string]codexSkillCacheEntry),
		attachedByClient: make(map[*broker.Client]codexAttachedState),
		baseCtx:          ctx,
		cancel:           cancel,
	}
}

func (d *CodexDriver) AgentType() string { return "codex" }

// CachedImageSupport reports Codex app-server image capability without spawning any process.
func (d *CodexDriver) CachedImageSupport() (bool, bool) { return true, true }

func (d *CodexDriver) spawnEnv() []string {
	var extra []string
	if len(d.opts.ExtraEnv) > 0 {
		extra = append(extra, d.opts.ExtraEnv...)
	}
	if d.opts.EnvProvider != nil {
		if dyn := d.opts.EnvProvider(); len(dyn) > 0 {
			extra = append(extra, dyn...)
		}
	}
	return extra
}

func (d *CodexDriver) resolveBinary(policy config.CLIPolicy) string {
	if p := strings.TrimSpace(policy.BinaryPath); p != "" {
		return p
	}
	return d.opts.DefaultBinary
}

func (d *CodexDriver) Available(policy config.CLIPolicy) bool {
	return binaryAvailable(d.resolveBinary(policy))
}

func (d *CodexDriver) SetCallbacks(cb DriverCallbacks) {
	d.mu.Lock()
	d.cb = cb
	d.mu.Unlock()
}

func (d *CodexDriver) SetBrokerProvider(
	ensureFn func(ctx context.Context) (*broker.Client, error),
	registerConnFn func(procID string, conn *jsonrpcConn),
	unregisterConnFn func(procID string, conn *jsonrpcConn),
) {
	d.mu.Lock()
	d.brokerEnsureFn = ensureFn
	d.brokerRegisterFn = registerConnFn
	d.brokerUnregisterFn = unregisterConnFn
	d.mu.Unlock()
}

func (d *CodexDriver) SetBotBrokerProvider(
	ensureBotFn func(ctx context.Context) (*broker.Client, error),
	registerBotConnFn func(procID string, conn *jsonrpcConn),
	unregisterBotConnFn func(procID string, conn *jsonrpcConn),
) {
	d.mu.Lock()
	d.brokerBotEnsureFn = ensureBotFn
	d.brokerBotRegisterFn = registerBotConnFn
	d.brokerBotUnregisterFn = unregisterBotConnFn
	d.mu.Unlock()
}

func (d *CodexDriver) connForMetaLocked(meta *codexThreadMeta) *jsonrpcConn {
	if meta != nil && meta.conn != nil {
		return meta.conn
	}
	if meta != nil && meta.botBroker {
		return d.botConn
	}
	return d.conn
}

func (d *CodexDriver) countThreadsForConnLocked(conn *jsonrpcConn) int {
	if conn == nil {
		return 0
	}
	n := 0
	for _, m := range d.threads {
		if m != nil && d.connForMetaLocked(m) == conn {
			n++
		}
	}
	return n
}

func (d *CodexDriver) snapshotPersistedThreadLocked(meta *codexThreadMeta) (*broker.Client, string, string, json.RawMessage) {
	conn := d.connForMetaLocked(meta)
	if meta == nil || conn == nil || !conn.IsBrokerBacked() {
		return nil, "", "", nil
	}
	client := conn.BrokerClient()
	procID := conn.BrokerProcID()
	if client == nil || procID == "" {
		return nil, "", "", nil
	}
	activeTurn := meta.turnActive || meta.activeTurnID != ""
	var turnSnap *ActiveTurnSnapshot
	if activeTurn && meta.activeTurnSnapshot != nil {
		turnSnap = cloneActiveTurnSnapshot(meta.activeTurnSnapshot)
	}
	persisted := codexPersistedThread{
		ThreadID:           meta.threadID,
		ProjectPath:        meta.projectPath,
		PermissionMode:     meta.permissionMode,
		AllowFull:          meta.allowFull,
		AutoApproveTools:   meta.autoApproveTools,
		ToolApprovalMode:   meta.toolApprovalMode,
		Config:             meta.config,
		Commands:           cloneSlashCommands(meta.commands),
		ActiveTurn:         activeTurn,
		ActiveTurnID:       meta.activeTurnID,
		TurnActive:         meta.turnActive,
		TurnStartRPCID:     meta.turnStartRPCID,
		PendingCancel:      meta.pendingCancel,
		CancelledTurnID:    meta.cancelledTurnID,
		ActiveTurnSnapshot: turnSnap,
	}
	raw, err := json.Marshal(persisted)
	if err != nil {
		return nil, "", "", nil
	}
	return client, procID, meta.threadID, raw
}

// CurrentBrokerSeq returns the completed-dispatch broker sequence number for sessionID.
func (d *CodexDriver) CurrentBrokerSeq(sessionID string) uint64 {
	if strings.TrimSpace(sessionID) == "" {
		return 0
	}
	d.mu.Lock()
	var seq uint64
	if !d.detached {
		if meta, ok := d.threads[sessionID]; ok && meta != nil {
			if conn := d.connForMetaLocked(meta); conn != nil && conn.IsBrokerBacked() {
				seq = conn.AckedSeq()
			}
		}
	}
	d.mu.Unlock()
	return seq
}

// CurrentDispatchBrokerSeq returns the broker sequence number of the frame currently
// being synchronously dispatched for sessionID, or 0 when idle.
func (d *CodexDriver) CurrentDispatchBrokerSeq(sessionID string) uint64 {
	if strings.TrimSpace(sessionID) == "" {
		return 0
	}
	d.mu.Lock()
	var seq uint64
	if !d.detached {
		if meta, ok := d.threads[sessionID]; ok && meta != nil {
			if conn := d.connForMetaLocked(meta); conn != nil && conn.IsBrokerBacked() {
				seq = conn.DispatchingSeq()
			}
		}
	}
	d.mu.Unlock()
	return seq
}

func (d *CodexDriver) syncLatestThreadMeta(threadID string) {
	if strings.TrimSpace(threadID) == "" {
		return
	}
	d.upsertMu.Lock()
	defer d.upsertMu.Unlock()
	var bClient *broker.Client
	var bProcID, bTID string
	var bMeta json.RawMessage
	d.mu.Lock()
	if !d.detached {
		if meta, ok := d.threads[threadID]; ok && meta != nil {
			bClient, bProcID, bTID, bMeta = d.snapshotPersistedThreadLocked(meta)
		}
	}
	d.mu.Unlock()
	syncBrokerUpsert(bClient, bProcID, bTID, bMeta)
}

// SyncActiveTurnSnapshot persists an active turn's live projection and broker replay cursor
// into the broker's in-memory session metadata for hot-reload recovery.
func (d *CodexDriver) SyncActiveTurnSnapshot(sessionID string, snap *ActiveTurnSnapshot) {
	if strings.TrimSpace(sessionID) == "" || snap == nil {
		return
	}
	d.upsertMu.Lock()
	defer d.upsertMu.Unlock()
	var bClient *broker.Client
	var bProcID, bTID string
	var bMeta json.RawMessage
	d.mu.Lock()
	if !d.detached {
		if meta, ok := d.threads[sessionID]; ok && meta != nil && (meta.turnActive || meta.activeTurnID != "") {
			if meta.pendingCancel || (meta.cancelledTurnID != "" && meta.activeTurnID != "" && meta.cancelledTurnID == meta.activeTurnID) {
				d.mu.Unlock()
				return
			}
			if snap.TurnID != "" {
				if meta.cancelledTurnID != "" && snap.TurnID == meta.cancelledTurnID {
					d.mu.Unlock()
					return
				}
				if meta.activeTurnID != "" && snap.TurnID != meta.activeTurnID {
					d.mu.Unlock()
					return
				}
			}
			if meta.activeTurnSnapshot == nil {
				if meta.lastSnapshotLiveRev > 0 && snap.LiveRevision <= meta.lastSnapshotLiveRev {
					d.mu.Unlock()
					return
				}
			} else {
				if snap.LiveRevision < meta.lastSnapshotLiveRev || snap.LiveRevision < meta.activeTurnSnapshot.LiveRevision {
					d.mu.Unlock()
					return
				}
				if snap.LiveRevision == meta.activeTurnSnapshot.LiveRevision && snap.LastAckedBrokerSeq < meta.activeTurnSnapshot.LastAckedBrokerSeq {
					d.mu.Unlock()
					return
				}
			}
			conn := d.connForMetaLocked(meta)
			if conn != nil && conn.IsBrokerBacked() && !conn.IsDetached() {
				cloned := cloneActiveTurnSnapshot(snap)
				cloned.SnapshotDroppedFrames = conn.LastDroppedFrames()
				meta.activeTurnSnapshot = cloned
				if cloned.LiveRevision > meta.lastSnapshotLiveRev {
					meta.lastSnapshotLiveRev = cloned.LiveRevision
				}
				bClient, bProcID, bTID, bMeta = d.snapshotPersistedThreadLocked(meta)
			}
		}
	}
	d.mu.Unlock()
	syncBrokerUpsert(bClient, bProcID, bTID, bMeta)
}

func (d *CodexDriver) isDetached() bool {
	d.mu.Lock()
	det := d.detached
	d.mu.Unlock()
	return det
}

func (d *CodexDriver) ensureConn(ctx context.Context, policy config.CLIPolicy) (*jsonrpcConn, error) {
	return d.ensureConnFor(ctx, policy, false)
}

func (d *CodexDriver) ensureConnFor(ctx context.Context, policy config.CLIPolicy, useBotBroker bool) (*jsonrpcConn, error) {
	conn, release, err := d.acquireConnFor(ctx, policy, useBotBroker)
	if err != nil {
		return nil, err
	}
	release()
	return conn, nil
}

func (d *CodexDriver) acquireConn(ctx context.Context, policy config.CLIPolicy) (*jsonrpcConn, func(), error) {
	return d.acquireConnFor(ctx, policy, false)
}

func (d *CodexDriver) makeReleaseConnFn(useBotBroker bool, conn *jsonrpcConn) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			if conn == nil {
				return
			}
			d.mu.Lock()
			if useBotBroker {
				if d.botConn == conn {
					if d.botConnInUse > 0 {
						d.botConnInUse--
					}
					d.botLastUsedAt = time.Now()
				}
			} else {
				if d.conn == conn {
					if d.connInUse > 0 {
						d.connInUse--
					}
					d.lastUsedAt = time.Now()
				}
			}
			d.mu.Unlock()
		})
	}
}

func (d *CodexDriver) acquireConnForThread(ctx context.Context, sessionID string, policy config.CLIPolicy) (*jsonrpcConn, func(), error) {
	d.mu.Lock()
	meta := d.threads[sessionID]
	useBot := meta != nil && meta.botBroker
	if meta != nil && meta.conn != nil {
		select {
		case <-meta.conn.Done():
		default:
			c := meta.conn
			if useBot {
				if d.botConn == c {
					d.botConnInUse++
					d.botLastUsedAt = time.Now()
					d.mu.Unlock()
					return c, d.makeReleaseConnFn(true, c), nil
				}
				d.botLastUsedAt = time.Now()
			} else {
				if d.conn == c {
					d.connInUse++
					d.lastUsedAt = time.Now()
					d.mu.Unlock()
					return c, d.makeReleaseConnFn(false, c), nil
				}
				d.lastUsedAt = time.Now()
			}
			d.mu.Unlock()
			return c, func() {}, nil
		}
	}
	d.mu.Unlock()
	return d.acquireConnFor(ctx, policy, useBot)
}

func (d *CodexDriver) slotConnLocked(useBotBroker bool) *jsonrpcConn {
	if useBotBroker {
		return d.botConn
	}
	return d.conn
}

func (d *CodexDriver) setSlotConnLocked(useBotBroker bool, conn *jsonrpcConn, now time.Time) {
	if useBotBroker {
		if d.botConn != conn {
			d.botConnInUse = 0
		}
		d.botConn = conn
		if !now.IsZero() {
			d.botLastUsedAt = now
		}
	} else {
		if d.conn != conn {
			d.connInUse = 0
		}
		d.conn = conn
		if !now.IsZero() {
			d.lastUsedAt = now
		}
	}
}

func (d *CodexDriver) incSlotInUseLocked(useBotBroker bool) {
	if useBotBroker {
		d.botConnInUse++
	} else {
		d.connInUse++
	}
}

func (d *CodexDriver) acquireConnFor(ctx context.Context, policy config.CLIPolicy, useBotBroker bool) (*jsonrpcConn, func(), error) {
	bin := d.resolveBinary(policy)
	d.mu.Lock()
	if d.detached {
		d.mu.Unlock()
		return nil, nil, fmt.Errorf("codex driver detached")
	}
	if d.baseCtx.Err() != nil {
		d.mu.Unlock()
		return nil, nil, d.baseCtx.Err()
	}
	if existing := d.slotConnLocked(useBotBroker); existing != nil {
		select {
		case <-existing.Done():
			d.setSlotConnLocked(useBotBroker, nil, time.Time{})
		default:
			d.setSlotConnLocked(useBotBroker, existing, time.Now())
			d.incSlotInUseLocked(useBotBroker)
			d.mu.Unlock()
			return existing, d.makeReleaseConnFn(useBotBroker, existing), nil
		}
	}
	d.mu.Unlock()

	d.connStartMu.Lock()
	defer d.connStartMu.Unlock()

	d.mu.Lock()
	if d.detached {
		d.mu.Unlock()
		return nil, nil, fmt.Errorf("codex driver detached")
	}
	if d.baseCtx.Err() != nil {
		d.mu.Unlock()
		return nil, nil, d.baseCtx.Err()
	}
	if existing := d.slotConnLocked(useBotBroker); existing != nil {
		select {
		case <-existing.Done():
			d.setSlotConnLocked(useBotBroker, nil, time.Time{})
		default:
			d.setSlotConnLocked(useBotBroker, existing, time.Now())
			d.incSlotInUseLocked(useBotBroker)
			d.mu.Unlock()
			return existing, d.makeReleaseConnFn(useBotBroker, existing), nil
		}
	}
	var ensureFn func(ctx context.Context) (*broker.Client, error)
	var registerFn func(procID string, conn *jsonrpcConn)
	var unregisterFn func(procID string, conn *jsonrpcConn)
	if useBotBroker {
		if d.brokerBotEnsureFn != nil {
			ensureFn = d.brokerBotEnsureFn
			registerFn = d.brokerBotRegisterFn
			unregisterFn = d.brokerBotUnregisterFn
		} else if d.brokerEnsureFn != nil {
			d.mu.Unlock()
			return nil, nil, fmt.Errorf("codex bot runtime broker is not configured")
		}
	} else {
		ensureFn = d.brokerEnsureFn
		registerFn = d.brokerRegisterFn
		unregisterFn = d.brokerUnregisterFn
	}
	d.mu.Unlock()

	handlers := rpcHandlers{
		OnRequest:      d.handleServerRequest,
		OnNotification: d.handleNotification,
		OnStderrLine: func(line string) {
			d.handleStderrLine(useBotBroker, line)
		},
		OnExit: d.handleConnExit,
	}

	var conn *jsonrpcConn
	if ensureFn != nil {
		client, err := ensureFn(ctx)
		if err != nil {
			return nil, nil, err
		}
		procID := broker.ProcID("codex", "")
		snap, err := client.EnsureProc(ctx, broker.EnsureProcRequest{
			ProcID:       procID,
			AgentType:    "codex",
			EnvOverrides: d.spawnEnv(),
		})
		if err != nil {
			return nil, nil, fmt.Errorf("codex broker ensure proc: %w", err)
		}
		conn = newBrokerJSONRPCConn(d.baseCtx, client, snap.ProcID, snap.StderrTail, snap.NextRPCIDFloor, handlers)
		conn.brokerBot = useBotBroker
		if registerFn != nil {
			registerFn(snap.ProcID, conn)
		}
		if len(bytes.TrimSpace(snap.InitResult)) == 0 {
			initCtx, cancel := context.WithTimeout(ctx, d.opts.InitTimeout)
			defer cancel()
			initParams := map[string]any{
				"clientInfo":   map[string]any{"name": "hydra", "version": "0.2.0"},
				"capabilities": map[string]any{"experimentalApi": true},
			}
			var initRes json.RawMessage
			if err := conn.Call(initCtx, "initialize", initParams, &initRes); err != nil {
				if unregisterFn != nil {
					unregisterFn(snap.ProcID, conn)
				}
				_ = conn.Close(context.Background())
				return nil, nil, fmt.Errorf("codex app-server initialize: %w", err)
			}
			_ = conn.Notify("initialized", map[string]any{})
			if len(bytes.TrimSpace(initRes)) == 0 {
				initRes = json.RawMessage("{}")
			}
			_ = client.SetInitResult(snap.ProcID, initRes)
		}
	} else {
		var err error
		conn, err = startJSONRPCProcess(d.baseCtx, bin, d.opts.Args, "", d.spawnEnv(), handlers)
		if err != nil {
			return nil, nil, err
		}

		initCtx, cancel := context.WithTimeout(ctx, d.opts.InitTimeout)
		defer cancel()
		initParams := map[string]any{
			"clientInfo":   map[string]any{"name": "hydra", "version": "0.2.0"},
			"capabilities": map[string]any{"experimentalApi": true},
		}
		var initRes json.RawMessage
		if err := conn.Call(initCtx, "initialize", initParams, &initRes); err != nil {
			_ = conn.Close(context.Background())
			return nil, nil, fmt.Errorf("codex app-server initialize: %w", err)
		}
		_ = conn.Notify("initialized", map[string]any{})
	}

	if conn.isDone() {
		return nil, nil, fmt.Errorf("codex broker connection closed during attach")
	}
	d.mu.Lock()
	if d.detached || d.baseCtx.Err() != nil {
		det := d.detached
		err := d.baseCtx.Err()
		if err == nil {
			err = fmt.Errorf("codex driver detached")
		}
		d.mu.Unlock()
		if unregisterFn != nil && conn.IsBrokerBacked() {
			unregisterFn(conn.BrokerProcID(), conn)
		}
		if det && conn.IsBrokerBacked() {
			conn.Detach()
		} else {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = conn.Close(closeCtx)
			cancel()
		}
		return nil, nil, err
	}
	d.setSlotConnLocked(useBotBroker, conn, time.Now())
	d.incSlotInUseLocked(useBotBroker)
	d.mu.Unlock()
	return conn, d.makeReleaseConnFn(useBotBroker, conn), nil
}

func (d *CodexDriver) handleConnExit(exited *jsonrpcConn, err error) {
	d.mu.Lock()
	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	matchedHuman := false
	matchedBot := false
	if d.conn == exited {
		d.conn = nil
		d.connInUse = 0
		matchedHuman = true
	}
	if d.botConn == exited {
		d.botConn = nil
		d.botConnInUse = 0
		matchedBot = true
	}
	var tids []string
	exitedSet := make(map[string]struct{})
	for tid, meta := range d.threads {
		if meta == nil {
			continue
		}
		slotMatched := (meta.botBroker && matchedBot) || (!meta.botBroker && matchedHuman)
		if meta.conn == exited || (meta.conn == nil && slotMatched) {
			tids = append(tids, tid)
			exitedSet[tid] = struct{}{}
			delete(d.threads, tid)
		}
	}
	for id, pr := range d.pending {
		if _, affected := exitedSet[pr.threadID]; affected {
			close(pr.ch)
			delete(d.pending, id)
		}
	}
	cb := d.cb
	d.mu.Unlock()

	unregisterBrokerConn(exited, humanUnreg, botUnreg)

	if cb.OnProcessExited != nil && len(tids) > 0 {
		cb.OnProcessExited("codex", tids, err)
	}
}

func (d *CodexDriver) handleStderrLine(botBroker bool, line string) {
	label, ok := classifyACPRetryStderr(line)
	if !ok {
		return
	}
	now := time.Now()
	d.mu.Lock()
	cb := d.cb
	if cb.OnActivity == nil {
		d.mu.Unlock()
		return
	}
	var active []*codexThreadMeta
	for _, meta := range d.threads {
		if meta != nil && meta.botBroker == botBroker && (meta.turnActive || meta.activeTurnID != "") && !meta.pendingCancel {
			active = append(active, meta)
		}
	}
	var targets []string
	switch len(active) {
	case 0:
		d.mu.Unlock()
		return
	case 1:
		meta := active[0]
		elapsed := now.Sub(meta.lastRetryEmit)
		if elapsed >= acpStderrRetryMinInterval || (meta.lastRetryLabel != label && elapsed >= acpStderrRetryLabelChange) {
			meta.lastRetryEmit = now
			meta.lastRetryLabel = label
			targets = append(targets, meta.threadID)
		}
	default:
		for _, meta := range active {
			if strings.Contains(line, meta.threadID) || (meta.activeTurnID != "" && strings.Contains(line, meta.activeTurnID)) {
				elapsed := now.Sub(meta.lastRetryEmit)
				if elapsed >= acpStderrRetryMinInterval || (meta.lastRetryLabel != label && elapsed >= acpStderrRetryLabelChange) {
					meta.lastRetryEmit = now
					meta.lastRetryLabel = label
					targets = append(targets, meta.threadID)
				}
			}
		}
	}
	d.mu.Unlock()

	for _, tid := range targets {
		cb.OnActivity(SessionKey{AgentType: "codex", SessionID: tid}, protocol.LiveActivity{
			Phase: "retrying",
			Label: label,
		})
	}
}

func (d *CodexDriver) EvictIdleProcess(ctx context.Context, idleTTL time.Duration) {
	var toClose []*jsonrpcConn
	now := time.Now()
	d.mu.Lock()
	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	if d.conn != nil && d.connInUse == 0 && d.countThreadsForConnLocked(d.conn) == 0 && now.Sub(d.lastUsedAt) >= idleTTL {
		toClose = append(toClose, d.conn)
		d.conn = nil
		d.connInUse = 0
	}
	if d.botConn != nil && d.botConnInUse == 0 && d.countThreadsForConnLocked(d.botConn) == 0 && now.Sub(d.botLastUsedAt) >= idleTTL {
		toClose = append(toClose, d.botConn)
		d.botConn = nil
		d.botConnInUse = 0
	}
	d.mu.Unlock()
	for _, conn := range toClose {
		unregisterBrokerConn(conn, humanUnreg, botUnreg)
		_ = conn.Close(ctx)
	}
}

func (d *CodexDriver) invalidateCatalogLocked() {
	d.catalog = nil
	d.catalogFetchedAt = time.Time{}
	d.skillCache = make(map[string]codexSkillCacheEntry)
}

func (d *CodexDriver) invalidateCatalogCache() {
	d.mu.Lock()
	d.invalidateCatalogLocked()
	d.mu.Unlock()
}

func (d *CodexDriver) countActiveThreadsLocked() int {
	activeThreads := make(map[string]struct{})
	for tid, meta := range d.threads {
		if meta != nil && (meta.turnActive || meta.activeTurnID != "") {
			activeThreads[tid] = struct{}{}
		}
	}
	for _, pr := range d.pending {
		if pr != nil {
			if pr.threadID != "" {
				activeThreads[pr.threadID] = struct{}{}
			} else {
				activeThreads["__pending__"] = struct{}{}
			}
		}
	}
	return len(activeThreads)
}

// RecycleIdle invalidates cached model catalogs/skills and, when no active turns,
// pending interactions, or in-flight RPCs exist, gracefully closes all idle
// Codex app-server connections so the next operation spawns a fresh CLI process.
func (d *CodexDriver) RecycleIdle(ctx context.Context) (bool, int) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !d.connStartMu.TryLock() {
		d.mu.Lock()
		d.invalidateCatalogLocked()
		activeCount := d.countActiveThreadsLocked()
		d.mu.Unlock()
		return false, activeCount
	}

	var toClose []*jsonrpcConn
	d.mu.Lock()
	d.invalidateCatalogLocked()
	if d.detached {
		d.mu.Unlock()
		d.connStartMu.Unlock()
		return false, 0
	}

	if activeCount := d.countActiveThreadsLocked(); activeCount > 0 {
		d.mu.Unlock()
		d.connStartMu.Unlock()
		return false, activeCount
	}
	if d.connInUse > 0 || d.botConnInUse > 0 {
		d.mu.Unlock()
		d.connStartMu.Unlock()
		return false, 0
	}

	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	if d.conn != nil {
		toClose = append(toClose, d.conn)
		d.conn = nil
		d.connInUse = 0
	}
	if d.botConn != nil {
		toClose = append(toClose, d.botConn)
		d.botConn = nil
		d.botConnInUse = 0
	}
	d.threads = make(map[string]*codexThreadMeta)
	d.mu.Unlock()
	d.connStartMu.Unlock()

	for _, conn := range toClose {
		unregisterBrokerConn(conn, humanUnreg, botUnreg)
		_ = conn.Close(ctx)
	}
	return true, 0
}

func codexBuiltInCommands() []protocol.SlashCommand {
	return []protocol.SlashCommand{
		{
			Name:        "compact",
			Description: "Compact conversation history to free context window",
			Kind:        "command",
		},
		{
			Name:        "review",
			Description: "Run code review (uncommitted changes by default, or custom instructions)",
			InputHint:   "[instructions]",
			Kind:        "command",
		},
	}
}

func combineCodexCommands(skills []protocol.SlashCommand) []protocol.SlashCommand {
	builtIns := codexBuiltInCommands()
	seen := make(map[string]struct{}, len(builtIns)+len(skills))
	out := make([]protocol.SlashCommand, 0, len(builtIns)+len(skills))
	for _, cmd := range builtIns {
		seen[cmd.Name] = struct{}{}
		out = append(out, cmd)
	}
	for _, sk := range skills {
		if _, dup := seen[sk.Name]; dup {
			continue
		}
		seen[sk.Name] = struct{}{}
		out = append(out, sk)
	}
	return out
}

func normalizeCodexSkillCacheKey(projectPath string) string {
	p := strings.TrimSpace(projectPath)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func (d *CodexDriver) getProjectSkills(ctx context.Context, conn *jsonrpcConn, projectPath string) (map[string]codexSkillEntry, []protocol.SlashCommand, error) {
	key := normalizeCodexSkillCacheKey(projectPath)

	d.mu.Lock()
	if cached, ok := d.skillCache[key]; ok && time.Since(cached.fetchedAt) < codexSkillCacheTTL {
		byName := make(map[string]codexSkillEntry, len(cached.byName))
		for k, v := range cached.byName {
			byName[k] = v
		}
		cmds := cloneSlashCommands(cached.commands)
		d.mu.Unlock()
		return byName, cmds, nil
	}
	d.mu.Unlock()

	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()

	params := map[string]any{}
	if key != "" {
		params["cwds"] = []string{key}
	}

	var res struct {
		Data []struct {
			CWD    string `json:"cwd"`
			Skills []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Path        string `json:"path"`
				Enabled     bool   `json:"enabled"`
				Interface   *struct {
					DisplayName      string `json:"displayName"`
					ShortDescription string `json:"shortDescription"`
				} `json:"interface"`
			} `json:"skills"`
		} `json:"data"`
	}
	if err := conn.Call(callCtx, "skills/list", params, &res); err != nil {
		return nil, nil, fmt.Errorf("codex skills/list: %w", err)
	}

	byName := make(map[string]codexSkillEntry)
	cmds := make([]protocol.SlashCommand, 0)
	for _, bucket := range res.Data {
		for _, s := range bucket.Skills {
			if len(cmds) >= maxSlashCommands {
				break
			}
			if !s.Enabled {
				continue
			}
			name := strings.TrimPrefix(strings.TrimSpace(s.Name), "/")
			name = strings.TrimPrefix(name, "$")
			path := strings.TrimSpace(s.Path)
			if !isValidSlashCommandName(name) || path == "" {
				continue
			}
			if _, dup := byName[name]; dup {
				continue
			}
			desc := ""
			if s.Interface != nil && strings.TrimSpace(s.Interface.ShortDescription) != "" {
				desc = truncateRunes(s.Interface.ShortDescription, maxSlashDescRunes)
			} else {
				desc = truncateRunes(s.Description, maxSlashDescRunes)
			}
			byName[name] = codexSkillEntry{
				Name:        name,
				Description: desc,
				Path:        path,
			}
			cmds = append(cmds, protocol.SlashCommand{
				Name:        name,
				Description: desc,
				Kind:        "skill",
			})
		}
	}

	d.mu.Lock()
	if len(d.skillCache) >= codexSkillCacheMaxEntries {
		now := time.Now()
		for k, entry := range d.skillCache {
			if now.Sub(entry.fetchedAt) >= codexSkillCacheTTL {
				delete(d.skillCache, k)
			}
		}
		if len(d.skillCache) >= codexSkillCacheMaxEntries {
			d.skillCache = make(map[string]codexSkillCacheEntry)
		}
	}
	cachedByName := make(map[string]codexSkillEntry, len(byName))
	for k, v := range byName {
		cachedByName[k] = v
	}
	d.skillCache[key] = codexSkillCacheEntry{
		byName:    cachedByName,
		commands:  cloneSlashCommands(cmds),
		fetchedAt: time.Now(),
	}
	d.mu.Unlock()

	return byName, cmds, nil
}

func cloneCLICatalog(cat *protocol.CLICatalog) *protocol.CLICatalog {
	if cat == nil {
		return nil
	}
	cp := *cat
	if len(cat.Models) > 0 {
		cp.Models = append([]protocol.ModelOption(nil), cat.Models...)
	}
	if len(cat.Efforts) > 0 {
		cp.Efforts = append([]string(nil), cat.Efforts...)
	}
	if len(cat.Modes) > 0 {
		cp.Modes = append([]protocol.ModeOption(nil), cat.Modes...)
	}
	if len(cat.Commands) > 0 {
		cp.Commands = cloneSlashCommands(cat.Commands)
	}
	if cat.PromptCapabilities != nil {
		pc := *cat.PromptCapabilities
		cp.PromptCapabilities = &pc
	}
	return &cp
}

func (d *CodexDriver) ListCatalog(ctx context.Context, policy config.CLIPolicy, projectPath string) (*protocol.CLICatalog, error) {
	conn, releaseConn, err := d.acquireConn(ctx, policy)
	if err != nil {
		return nil, err
	}
	defer releaseConn()
	return d.listCatalogOnConn(ctx, conn, projectPath)
}

func (d *CodexDriver) listCatalogOnConn(ctx context.Context, conn *jsonrpcConn, projectPath string) (*protocol.CLICatalog, error) {

	d.mu.Lock()
	var cached *protocol.CLICatalog
	if d.catalog != nil && len(d.catalog.Models) > 0 && time.Since(d.catalogFetchedAt) < codexCatalogTTL {
		cached = cloneCLICatalog(d.catalog)
	}
	d.mu.Unlock()

	var cat *protocol.CLICatalog
	if cached != nil && len(cached.Models) > 0 {
		cat = cached
	} else {
		callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
		defer cancel()

		var res struct {
			Data []struct {
				ID                        string `json:"id"`
				Model                     string `json:"model"`
				DisplayName               string `json:"displayName"`
				Hidden                    bool   `json:"hidden"`
				IsDefault                 bool   `json:"isDefault"`
				DefaultReasoningEffort    string `json:"defaultReasoningEffort"`
				SupportedReasoningEfforts []struct {
					ReasoningEffort string `json:"reasoningEffort"`
				} `json:"supportedReasoningEfforts"`
			} `json:"data"`
		}
		if err := conn.Call(callCtx, "model/list", map[string]any{"limit": 100}, &res); err != nil {
			return nil, fmt.Errorf("codex model/list: %w", err)
		}

		models := make([]protocol.ModelOption, 0, len(res.Data))
		var defaultModel, defaultEffort string
		var defaultEfforts []string
		for _, item := range res.Data {
			if item.Hidden {
				continue
			}
			id := strings.TrimSpace(item.Model)
			if id == "" {
				id = strings.TrimSpace(item.ID)
			}
			name := strings.TrimSpace(item.DisplayName)
			if name == "" {
				name = id
			}
			efforts := make([]string, 0, len(item.SupportedReasoningEfforts))
			for _, e := range item.SupportedReasoningEfforts {
				if ev := strings.TrimSpace(e.ReasoningEffort); ev != "" {
					efforts = append(efforts, ev)
				}
			}
			models = append(models, protocol.ModelOption{
				ID:               id,
				Name:             name,
				SupportedEfforts: efforts,
				DefaultEffort:    item.DefaultReasoningEffort,
				IsDefault:        item.IsDefault,
			})
			if item.IsDefault || defaultModel == "" {
				defaultModel = id
				defaultEffort = item.DefaultReasoningEffort
				defaultEfforts = efforts
			}
		}

		cat = &protocol.CLICatalog{
			AgentType:          "codex",
			NativeSupported:    true,
			DefaultModel:       defaultModel,
			DefaultEffort:      defaultEffort,
			Models:             models,
			Efforts:            defaultEfforts,
			PromptCapabilities: &protocol.PromptCapabilities{Image: true, EmbeddedContext: true},
		}
		d.mu.Lock()
		d.catalog = cloneCLICatalog(cat)
		d.catalogFetchedAt = time.Now()
		d.mu.Unlock()
	}

	_, skillCmds, _ := d.getProjectSkills(ctx, conn, projectPath)
	cat.Commands = combineCodexCommands(skillCmds)
	return cloneCLICatalog(cat), nil
}

func codexPolicyArgs(permMode string, allowFull bool, autoApproveTools bool) (approvalPolicy string, sandboxMode string, sandboxPolicy map[string]any) {
	mode := ToolApprovalNone
	if autoApproveTools {
		mode = ToolApprovalAll
	}
	return codexPolicyArgsForMode(permMode, allowFull, mode)
}

func codexPolicyArgsForMode(permMode string, allowFull bool, toolApprovalMode string) (approvalPolicy string, sandboxMode string, sandboxPolicy map[string]any) {
	if permMode == "read-only" {
		return "on-request", "read-only", map[string]any{"type": "readOnly"}
	}
	if permMode == "full-access" && allowFull {
		return "never", "danger-full-access", map[string]any{"type": "dangerFullAccess"}
	}
	if toolApprovalMode == ToolApprovalAll {
		return "never", "workspace-write", map[string]any{"type": "workspaceWrite"}
	}
	return "on-request", "workspace-write", map[string]any{"type": "workspaceWrite"}
}

func effortsForCodexModel(models []protocol.ModelOption, modelID string) []string {
	for _, m := range models {
		if m.ID == modelID && len(m.SupportedEfforts) > 0 {
			return append([]string(nil), m.SupportedEfforts...)
		}
	}
	if len(models) > 0 && len(models[0].SupportedEfforts) > 0 {
		return append([]string(nil), models[0].SupportedEfforts...)
	}
	return []string{"low", "medium", "high", "xhigh"}
}

func (d *CodexDriver) OpenSession(ctx context.Context, req OpenSessionRequest) (*ActiveSessionSnapshot, error) {
	conn, releaseConn, err := d.acquireConnFor(ctx, req.Policy, req.UseBotBroker)
	if err != nil {
		return nil, err
	}
	defer releaseConn()
	d.mu.Lock()
	var cat *protocol.CLICatalog
	if d.catalog != nil && len(d.catalog.Models) > 0 && time.Since(d.catalogFetchedAt) < codexCatalogTTL {
		cat = cloneCLICatalog(d.catalog)
	}
	d.mu.Unlock()
	if cat == nil || len(cat.Models) == 0 {
		cat, _ = d.listCatalogOnConn(ctx, conn, req.ProjectPath)
	}
	var models []protocol.ModelOption
	if cat != nil && len(cat.Models) > 0 {
		models = append([]protocol.ModelOption(nil), cat.Models...)
	}

	permMode := normalizePermissionMode("", req.Policy)
	if req.Patch.PermissionMode != nil {
		permMode = normalizePermissionMode(*req.Patch.PermissionMode, req.Policy)
	}
	toolApprovalMode := req.Patch.EffectiveToolApprovalMode()
	approvalPolicy, sandboxMode, _ := codexPolicyArgsForMode(permMode, req.Policy.AllowFullAccess, toolApprovalMode)

	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()

	var res struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Model           string `json:"model"`
		ReasoningEffort string `json:"reasoningEffort"`
	}

	if req.CreateNew || strings.TrimSpace(req.SessionID) == "" {
		params := map[string]any{
			"cwd":            req.ProjectPath,
			"approvalPolicy": approvalPolicy,
			"sandbox":        sandboxMode,
		}
		if req.Patch.Model != nil && strings.TrimSpace(*req.Patch.Model) != "" {
			params["model"] = strings.TrimSpace(*req.Patch.Model)
		}
		if err := conn.Call(callCtx, "thread/start", params, &res); err != nil {
			return nil, fmt.Errorf("codex thread/start: %w", err)
		}
	} else {
		params := map[string]any{
			"threadId":       req.SessionID,
			"cwd":            req.ProjectPath,
			"approvalPolicy": approvalPolicy,
			"sandbox":        sandboxMode,
		}
		if req.Patch.Model != nil && strings.TrimSpace(*req.Patch.Model) != "" {
			params["model"] = strings.TrimSpace(*req.Patch.Model)
		}
		if err := conn.Call(callCtx, "thread/resume", params, &res); err != nil {
			return nil, fmt.Errorf("codex thread/resume: %w", err)
		}
		if res.Thread.ID == "" {
			res.Thread.ID = req.SessionID
		}
	}

	tid := strings.TrimSpace(res.Thread.ID)
	if tid == "" {
		return nil, fmt.Errorf("codex app-server returned empty thread id")
	}

	curModel := strings.TrimSpace(res.Model)
	if req.Patch.Model != nil && strings.TrimSpace(*req.Patch.Model) != "" {
		curModel = strings.TrimSpace(*req.Patch.Model)
	}
	if curModel == "" && cat != nil {
		curModel = cat.DefaultModel
	}
	curEffort := strings.TrimSpace(res.ReasoningEffort)
	if req.Patch.Effort != nil && strings.TrimSpace(*req.Patch.Effort) != "" {
		curEffort = strings.TrimSpace(*req.Patch.Effort)
	}
	if curEffort == "" && cat != nil {
		curEffort = cat.DefaultEffort
	}

	cfg := protocol.SessionConfigState{
		PermissionMode:     permMode,
		AllowFullAccess:    req.Policy.AllowFullAccess,
		CurrentModel:       curModel,
		AvailableModels:    models,
		CurrentEffort:      curEffort,
		AvailableEfforts:   effortsForCodexModel(models, curModel),
		PromptCapabilities: &protocol.PromptCapabilities{Image: true, EmbeddedContext: true},
		RuntimeActive:      true,
	}

	d.mu.Lock()
	meta := &codexThreadMeta{
		threadID:         tid,
		projectPath:      req.ProjectPath,
		botBroker:        req.UseBotBroker,
		conn:             conn,
		permissionMode:   permMode,
		allowFull:        req.Policy.AllowFullAccess,
		autoApproveTools: req.Patch.AutoApproveTools,
		toolApprovalMode: toolApprovalMode,
		config:           cfg,
	}
	d.threads[tid] = meta
	d.mu.Unlock()
	d.syncLatestThreadMeta(tid)

	if req.Patch.Effort != nil && strings.TrimSpace(*req.Patch.Effort) != "" {
		_, _ = d.UpdateConfig(ctx, tid, ConfigPatch{Effort: req.Patch.Effort}, req.Policy)
	}

	_, skillCmds, _ := d.getProjectSkills(ctx, conn, req.ProjectPath)
	cmds := combineCodexCommands(skillCmds)
	d.mu.Lock()
	updatedCmds := false
	if cur, exists := d.threads[tid]; exists && cur == meta {
		cur.commands = cloneSlashCommands(cmds)
		updatedCmds = true
	}
	d.mu.Unlock()
	if updatedCmds {
		d.syncLatestThreadMeta(tid)
	}

	return &ActiveSessionSnapshot{
		SessionID: tid,
		Config:    cfg,
		Commands:  cmds,
		Running:   false,
	}, nil
}

func (d *CodexDriver) resolveTurnID(ctx context.Context, conn *jsonrpcConn, sessionID, explicitTurnID string, userTurnIndex int) (string, error) {
	if tid := strings.TrimSpace(explicitTurnID); tid != "" {
		return tid, nil
	}
	if userTurnIndex < 0 {
		return "", nil
	}
	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()

	var turnsListRes struct {
		Turns []struct {
			ID string `json:"id"`
		} `json:"turns"`
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := conn.Call(callCtx, "thread/turns/list", map[string]any{"threadId": sessionID}, &turnsListRes); err == nil {
		turns := turnsListRes.Turns
		if len(turns) == 0 {
			turns = turnsListRes.Data
		}
		if userTurnIndex < len(turns) && strings.TrimSpace(turns[userTurnIndex].ID) != "" {
			return strings.TrimSpace(turns[userTurnIndex].ID), nil
		}
	}

	var readRes struct {
		Thread struct {
			Turns []struct {
				ID string `json:"id"`
			} `json:"turns"`
		} `json:"thread"`
	}
	if err := conn.Call(callCtx, "thread/read", map[string]any{"threadId": sessionID, "includeTurns": true}, &readRes); err == nil {
		if userTurnIndex < len(readRes.Thread.Turns) && strings.TrimSpace(readRes.Thread.Turns[userTurnIndex].ID) != "" {
			return strings.TrimSpace(readRes.Thread.Turns[userTurnIndex].ID), nil
		}
	}
	return "", fmt.Errorf("could not resolve codex turn id for turn index %d", userTurnIndex)
}

// RevertSession natively truncates Codex durable conversation history to before the target turn.
func (d *CodexDriver) RevertSession(ctx context.Context, sessionID, projectPath, beforeTurnID string, userTurnIndex int, policy config.CLIPolicy) error {
	conn, releaseConn, err := d.acquireConnForThread(ctx, sessionID, policy)
	if err != nil {
		return err
	}
	defer releaseConn()
	resolvedID, err := d.resolveTurnID(ctx, conn, sessionID, beforeTurnID, userTurnIndex)
	if err != nil {
		return err
	}
	if resolvedID == "" {
		return fmt.Errorf("codex revert requires beforeTurnId")
	}

	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()

	var res json.RawMessage
	if err := conn.Call(callCtx, "thread/revert", map[string]any{
		"threadId":     sessionID,
		"beforeTurnId": resolvedID,
	}, &res); err != nil {
		return fmt.Errorf("codex thread/revert: %w", err)
	}
	return nil
}

func (d *CodexDriver) SupportsMidHistoryFork() bool { return true }

// ForkSession natively forks a Codex thread at the current tail (userTurnIndex < 0 && lastTurnID == "")
// or inclusively through a historical turn (lastTurnId).
func (d *CodexDriver) ForkSession(ctx context.Context, sessionID, projectPath, lastTurnID string, userTurnIndex int, policy config.CLIPolicy) (string, error) {
	conn, releaseConn, err := d.acquireConnForThread(ctx, sessionID, policy)
	if err != nil {
		return "", err
	}
	defer releaseConn()
	params := map[string]any{
		"threadId": sessionID,
	}
	if strings.TrimSpace(projectPath) != "" {
		params["cwd"] = projectPath
	}
	if strings.TrimSpace(lastTurnID) != "" || userTurnIndex >= 0 {
		resolvedID, err := d.resolveTurnID(ctx, conn, sessionID, lastTurnID, userTurnIndex)
		if err != nil {
			return "", err
		}
		if resolvedID != "" {
			params["lastTurnId"] = resolvedID
		}
	}

	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()

	var res struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Model           string `json:"model"`
		ReasoningEffort string `json:"reasoningEffort"`
	}
	if err := conn.Call(callCtx, "thread/fork", params, &res); err != nil {
		return "", fmt.Errorf("codex thread/fork: %w", err)
	}
	newID := strings.TrimSpace(res.Thread.ID)
	if newID == "" {
		return "", fmt.Errorf("codex thread/fork returned empty thread id")
	}
	// Do not insert an unowned d.threads[newID] entry here: callers open the forked thread via
	// OpenSession (thread/resume) when attaching, preventing idle-eviction and memory leaks for
	// forks that are never opened.
	return newID, nil
}

func (d *CodexDriver) UpdateConfig(ctx context.Context, sessionID string, patch ConfigPatch, policy config.CLIPolicy) (*protocol.SessionConfigState, error) {
	conn, releaseConn, err := d.acquireConnForThread(ctx, sessionID, policy)
	if err != nil {
		return nil, err
	}
	defer releaseConn()

	d.mu.Lock()
	meta, ok := d.threads[sessionID]
	if !ok {
		d.mu.Unlock()
		return nil, fmt.Errorf("codex thread %q not open", sessionID)
	}
	nextPerm := meta.permissionMode
	if patch.PermissionMode != nil {
		nextPerm = normalizePermissionMode(*patch.PermissionMode, policy)
	}
	nextAutoApprove := meta.autoApproveTools || patch.AutoApproveTools
	nextToolMode := meta.toolApprovalMode
	if m := patch.EffectiveToolApprovalMode(); m != ToolApprovalNone {
		nextToolMode = m
	} else if nextAutoApprove {
		nextToolMode = ToolApprovalAll
	}
	nextModel := meta.config.CurrentModel
	if patch.Model != nil && strings.TrimSpace(*patch.Model) != "" {
		nextModel = strings.TrimSpace(*patch.Model)
	}
	models := meta.config.AvailableModels
	nextEffort := meta.config.CurrentEffort
	if patch.Effort != nil && strings.TrimSpace(*patch.Effort) != "" {
		nextEffort = strings.TrimSpace(*patch.Effort)
	} else if patch.Model != nil && nextModel != meta.config.CurrentModel {
		// Reset effort if the newly selected model does not support the previous effort.
		nextEffort = reconcileCodexEffort(models, nextModel, nextEffort)
	}
	d.mu.Unlock()

	approvalPolicy, _, sandboxPolicy := codexPolicyArgsForMode(nextPerm, policy.AllowFullAccess, nextToolMode)
	params := map[string]any{
		"threadId": sessionID,
	}
	if patch.Model != nil && nextModel != "" {
		params["model"] = nextModel
	}
	if nextEffort != "" && (patch.Effort != nil || patch.Model != nil) {
		params["effort"] = nextEffort
	}
	if patch.PermissionMode != nil || patch.AutoApproveTools || patch.ToolApprovalMode != "" {
		params["approvalPolicy"] = approvalPolicy
		params["sandboxPolicy"] = sandboxPolicy
	}

	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()
	if len(params) > 1 {
		if err := conn.Call(callCtx, "thread/settings/update", params, nil); err != nil {
			// Stable codex app-server versions may not implement experimental thread/settings/update;
			// turn/start carries model, effort, approvalPolicy, and sandboxPolicy on every turn.
			var rpcErr *JSONRPCError
			if !errors.As(err, &rpcErr) || rpcErr.Code != -32601 {
				return nil, fmt.Errorf("codex thread/settings/update: %w", err)
			}
		}
	}

	d.mu.Lock()
	meta, ok = d.threads[sessionID]
	if !ok {
		d.mu.Unlock()
		return nil, fmt.Errorf("codex thread %q closed", sessionID)
	}
	meta.permissionMode = nextPerm
	meta.allowFull = policy.AllowFullAccess
	meta.autoApproveTools = nextAutoApprove
	meta.toolApprovalMode = nextToolMode
	meta.config.PermissionMode = nextPerm
	meta.config.AllowFullAccess = policy.AllowFullAccess
	meta.config.CurrentModel = nextModel
	meta.config.CurrentEffort = nextEffort
	meta.config.AvailableEfforts = effortsForCodexModel(models, nextModel)
	out := meta.config
	d.mu.Unlock()
	d.syncLatestThreadMeta(sessionID)
	return &out, nil
}

func (d *CodexDriver) SendPrompt(ctx context.Context, sessionID string, input PromptInput, patch *ConfigPatch, policy config.CLIPolicy) error {
	if !input.HasContent() {
		return fmt.Errorf("prompt text or attachments required")
	}
	conn, releaseConn, err := d.acquireConnForThread(ctx, sessionID, policy)
	if err != nil {
		return err
	}
	defer releaseConn()

	d.mu.Lock()
	meta, ok := d.threads[sessionID]
	if !ok {
		d.mu.Unlock()
		return fmt.Errorf("codex thread %q not open", sessionID)
	}
	projectPath := meta.projectPath
	permMode := meta.permissionMode
	toolApprovalMode := meta.toolApprovalMode
	if toolApprovalMode == ToolApprovalNone && meta.autoApproveTools {
		toolApprovalMode = ToolApprovalAll
	}
	model := meta.config.CurrentModel
	effort := meta.config.CurrentEffort
	if patch != nil {
		if patch.PermissionMode != nil {
			permMode = normalizePermissionMode(*patch.PermissionMode, policy)
		}
		if m := patch.EffectiveToolApprovalMode(); m != ToolApprovalNone {
			toolApprovalMode = m
		}
		if patch.Model != nil && strings.TrimSpace(*patch.Model) != "" {
			model = strings.TrimSpace(*patch.Model)
		}
		if patch.Effort != nil && strings.TrimSpace(*patch.Effort) != "" {
			effort = strings.TrimSpace(*patch.Effort)
		}
	}
	d.mu.Unlock()

	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()

	// Handle Codex built-in slash RPC commands (/compact, /review).
	if cmdName, cmdArgs, isSlash := parseLeadingSlashCommand(input.Text); isSlash {
		switch strings.ToLower(cmdName) {
		case "compact":
			if cmdArgs != "" || len(input.Images) > 0 || len(input.Files) > 0 {
				return &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: "/compact does not accept arguments or attachments in Codex",
				}
			}
			if err := d.callTurnStart(callCtx, conn, sessionID, "thread/compact/start", map[string]any{"threadId": sessionID}, nil); err != nil {
				return err
			}
			return nil
		case "review":
			if len(input.Images) > 0 || len(input.Files) > 0 {
				return &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: "/review does not accept attachments in Codex",
				}
			}
			target := map[string]any{"type": "uncommittedChanges"}
			if cmdArgs != "" {
				target = map[string]any{
					"type":         "custom",
					"instructions": cmdArgs,
				}
			}
			var revRes struct {
				Turn struct {
					ID string `json:"id"`
				} `json:"turn"`
			}
			if err := d.callTurnStart(callCtx, conn, sessionID, "review/start", map[string]any{
				"threadId": sessionID,
				"delivery": "inline",
				"target":   target,
			}, &revRes); err != nil {
				return err
			}
			if revRes.Turn.ID != "" {
				d.setActiveTurnID(sessionID, revRes.Turn.ID)
			}
			return nil
		}
	}

	effectiveInput := input
	var matchedSkills []codexSkillEntry
	if mayReferenceCodexSkill(input.Text) {
		if byName, _, skErr := d.getProjectSkills(ctx, conn, projectPath); skErr == nil && len(byName) > 0 {
			effectiveInput.Text, matchedSkills = resolveCodexSkillsInText(input.Text, byName)
		}
	}

	approvalPolicy, _, sandboxPolicy := codexPolicyArgsForMode(permMode, policy.AllowFullAccess, toolApprovalMode)
	if patch != nil && len(patch.AdditionalDirs) > 0 && sandboxPolicy["type"] == "workspaceWrite" {
		roots := make([]string, len(patch.AdditionalDirs))
		copy(roots, patch.AdditionalDirs)
		sandboxPolicy["writableRoots"] = roots
	}
	params := map[string]any{
		"threadId":       sessionID,
		"input":          buildCodexInputItems(effectiveInput, matchedSkills),
		"approvalPolicy": approvalPolicy,
		"sandboxPolicy":  sandboxPolicy,
	}
	if model != "" {
		params["model"] = model
	}
	if effort != "" {
		params["effort"] = effort
	}

	var res struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := d.callTurnStart(callCtx, conn, sessionID, "turn/start", params, &res); err != nil {
		return err
	}

	if res.Turn.ID != "" {
		d.setActiveTurnID(sessionID, res.Turn.ID)
	}
	return nil
}

func (d *CodexDriver) callTurnStart(ctx context.Context, conn *jsonrpcConn, sessionID, method string, params any, out any) error {
	// Serialize markTurnStarting (UpsertSession) + stdin write against Detach() so we
	// never persist a phantom active_turn=true without writing the request to stdin.
	d.detachMu.RLock()
	if d.isDetached() || conn.IsDetached() {
		d.detachMu.RUnlock()
		return fmt.Errorf("codex %s: codex driver detached", method)
	}
	rpcID := conn.NextID()
	if !d.markTurnStarting(sessionID, rpcID) {
		d.detachMu.RUnlock()
		return fmt.Errorf("codex %s: codex thread %q not open", method, sessionID)
	}
	ch, cleanup, err := conn.sendRequestWithID(rpcID, method, params)
	if err != nil {
		if !conn.IsDetached() && !d.isDetached() {
			d.clearTurnStartingOnError(sessionID, rpcID)
		}
		d.detachMu.RUnlock()
		return fmt.Errorf("codex %s: %w", method, err)
	}
	d.detachMu.RUnlock()

	if err := conn.waitResponse(ctx, method, ch, cleanup, out); err != nil {
		if !conn.IsDetached() && !d.isDetached() {
			d.clearTurnStartingOnError(sessionID, rpcID)
		}
		return fmt.Errorf("codex %s: %w", method, err)
	}
	d.clearTurnStartRPCID(sessionID, rpcID)
	return nil
}

func (d *CodexDriver) markTurnStarting(threadID string, rpcID int64) bool {
	var prevCancel context.CancelFunc
	ok := false
	d.mu.Lock()
	if !d.detached {
		if cur, exists := d.threads[threadID]; exists {
			prevCancel = cur.turnStartCancel
			cur.turnStartCancel = nil
			cur.turnActive = true
			cur.activeTurnID = ""
			cur.turnStartRPCID = rpcID
			cur.pendingCancel = false
			cur.cancelledTurnID = ""
			cur.activeTurnSnapshot = nil
			ok = true
		}
	}
	d.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}
	if ok {
		d.syncLatestThreadMeta(threadID)
	}
	return ok
}

func (d *CodexDriver) clearTurnStartRPCID(threadID string, rpcID int64) {
	var cancelFn context.CancelFunc
	updated := false
	d.mu.Lock()
	if cur, exists := d.threads[threadID]; exists && cur.turnStartRPCID == rpcID {
		cur.turnStartRPCID = 0
		cancelFn = cur.turnStartCancel
		cur.turnStartCancel = nil
		updated = true
	}
	d.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
	if updated {
		d.syncLatestThreadMeta(threadID)
	}
}

func (d *CodexDriver) clearTurnStartingOnError(threadID string, rpcID int64) {
	var finishPending bool
	var cb DriverCallbacks
	var cancelFn context.CancelFunc
	updated := false
	d.mu.Lock()
	if cur, exists := d.threads[threadID]; exists && cur.activeTurnID == "" && (rpcID == 0 || cur.turnStartRPCID == rpcID) {
		cur.turnActive = false
		cur.turnStartRPCID = 0
		cur.activeTurnSnapshot = nil
		cancelFn = cur.turnStartCancel
		cur.turnStartCancel = nil
		if cur.pendingCancel {
			cur.pendingCancel = false
			finishPending = true
			cb = d.cb
		}
		updated = true
	}
	d.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
	if updated {
		d.syncLatestThreadMeta(threadID)
	}
	if finishPending && cb.OnTurnFinished != nil {
		cb.OnTurnFinished(SessionKey{AgentType: "codex", SessionID: threadID}, protocol.TurnOutcome{
			State:      "cancelled",
			StopReason: "cancelled",
		})
	}
}

func (d *CodexDriver) setActiveTurnID(threadID, turnID string) {
	d.setActiveTurnIDForRPC(threadID, turnID, 0)
}

func (d *CodexDriver) setActiveTurnIDForRPC(threadID, turnID string, expectedRPCID int64) {
	var interruptConn *jsonrpcConn
	var notifyStarted bool
	var cb DriverCallbacks
	var cancelFn context.CancelFunc
	updated := false
	d.mu.Lock()
	if cur, exists := d.threads[threadID]; exists {
		if expectedRPCID > 0 && cur.turnStartRPCID != expectedRPCID {
			d.mu.Unlock()
			return
		}
		cur.turnStartRPCID = 0
		cancelFn = cur.turnStartCancel
		cur.turnStartCancel = nil
		if cur.pendingCancel {
			cur.pendingCancel = false
			cur.cancelledTurnID = turnID
			cur.activeTurnID = ""
			cur.turnActive = false
			cur.activeTurnSnapshot = nil
			interruptConn = d.connForMetaLocked(cur)
		} else if cur.turnActive && (cur.cancelledTurnID == "" || cur.cancelledTurnID != turnID) {
			if cur.activeTurnID != turnID {
				cur.activeTurnID = turnID
				notifyStarted = true
				cb = d.cb
			}
		}
		updated = true
	}
	d.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
	if updated {
		d.syncLatestThreadMeta(threadID)
	}
	if notifyStarted && cb.OnTurnStarted != nil {
		cb.OnTurnStarted(SessionKey{AgentType: "codex", SessionID: threadID}, turnID)
	}
	if interruptConn != nil {
		go d.sendTurnInterrupt(interruptConn, threadID, turnID)
	}
}

func (d *CodexDriver) sendTurnInterrupt(conn *jsonrpcConn, threadID, turnID string) {
	cCtx, cancel := context.WithTimeout(d.baseCtx, 5*time.Second)
	defer cancel()
	if err := conn.Call(cCtx, "turn/interrupt", map[string]any{
		"threadId": threadID,
		"turnId":   turnID,
	}, nil); err != nil {
		d.mu.Lock()
		cb := d.cb
		stillCancelled := false
		if cur, ok := d.threads[threadID]; ok && cur.cancelledTurnID == turnID && !cur.turnActive {
			cur.cancelledTurnID = ""
			stillCancelled = true
		}
		d.mu.Unlock()
		if stillCancelled {
			d.syncLatestThreadMeta(threadID)
		}
		if stillCancelled && cb.OnTurnFinished != nil {
			cb.OnTurnFinished(SessionKey{AgentType: "codex", SessionID: threadID}, protocol.TurnOutcome{
				TurnID:     turnID,
				State:      "cancelled",
				StopReason: "cancelled",
			})
		}
	}
}

func (d *CodexDriver) shouldSuppressTurnNotification(threadID, turnID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	meta, ok := d.threads[threadID]
	if !ok {
		return false
	}
	if meta.pendingCancel || (!meta.turnActive && meta.activeTurnID == "") {
		return true
	}
	if meta.cancelledTurnID != "" && (turnID == "" || meta.cancelledTurnID == turnID) {
		return true
	}
	if turnID != "" && meta.activeTurnID != "" && meta.activeTurnID != turnID {
		return true
	}
	return false
}

func parseLeadingSlashCommand(text string) (name string, args string, ok bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return "", "", false
	}
	rest := trimmed[1:]
	if rest == "" {
		return "", "", false
	}
	sepIdx := strings.IndexFunc(rest, unicode.IsSpace)
	if sepIdx < 0 {
		return rest, "", true
	}
	if sepIdx == 0 {
		return "", "", false
	}
	return rest[:sepIdx], strings.TrimSpace(rest[sepIdx:]), true
}

func mayReferenceCodexSkill(text string) bool {
	trimmed := strings.TrimSpace(text)
	return strings.HasPrefix(trimmed, "/") || strings.ContainsRune(text, '$')
}

func resolveCodexSkillsInText(text string, byName map[string]codexSkillEntry) (string, []codexSkillEntry) {
	if len(byName) == 0 || strings.TrimSpace(text) == "" {
		return text, nil
	}
	outText := text
	seen := make(map[string]struct{})
	var matched []codexSkillEntry
	addSkill := func(entry codexSkillEntry) {
		if _, dup := seen[entry.Name]; dup {
			return
		}
		seen[entry.Name] = struct{}{}
		matched = append(matched, entry)
	}

	// If text starts with /<known-skill>, rewrite leading slash to native $<skill>.
	leadIdx := strings.IndexFunc(outText, func(r rune) bool { return !unicode.IsSpace(r) })
	if leadIdx >= 0 && outText[leadIdx] == '/' {
		afterSlash := outText[leadIdx+1:]
		tokenEnd := strings.IndexFunc(afterSlash, unicode.IsSpace)
		var token string
		if tokenEnd < 0 {
			token = afterSlash
		} else {
			token = afterSlash[:tokenEnd]
		}
		if entry, ok := byName[token]; ok {
			outText = outText[:leadIdx] + "$" + afterSlash
			addSkill(entry)
		}
	}

	// Scan for $<known-skill> tokens at string start or after whitespace.
	for i := 0; i < len(outText); i++ {
		if outText[i] != '$' {
			continue
		}
		if i > 0 {
			prevRune, _ := utf8.DecodeLastRuneInString(outText[:i])
			if !unicode.IsSpace(prevRune) {
				continue
			}
		}
		rest := outText[i+1:]
		end := strings.IndexFunc(rest, unicode.IsSpace)
		var token string
		if end < 0 {
			token = rest
		} else {
			token = rest[:end]
		}
		// Strip trailing punctuation like comma/period so "$brainstorming," still matches.
		cleanToken := strings.TrimRight(token, ".,;:!?)]}\"'")
		if entry, ok := byName[cleanToken]; ok {
			addSkill(entry)
		}
	}

	return outText, matched
}

func buildCodexInputItems(input PromptInput, skills []codexSkillEntry) []map[string]any {
	items := make([]map[string]any, 0, 1+len(input.Images)+len(input.Files)+len(skills))
	if strings.TrimSpace(input.Text) != "" {
		items = append(items, map[string]any{
			"type": "text",
			"text": input.Text,
		})
	}
	for _, sk := range skills {
		items = append(items, map[string]any{
			"type": "skill",
			"name": sk.Name,
			"path": sk.Path,
		})
	}
	for _, img := range input.Images {
		items = append(items, map[string]any{
			"type": "image",
			"url":  "data:" + img.MIMEType + ";base64," + img.DataBase64,
		})
	}
	for _, f := range input.Files {
		if f.Mode == "embedded" {
			items = append(items, map[string]any{
				"type": "text",
				"text": formatCodexEmbeddedFile(f),
			})
		} else {
			items = append(items, map[string]any{
				"type": "mention",
				"name": f.RelPath,
				"path": f.AbsPath,
			})
		}
	}
	return items
}

func escapeXMLAttr(s string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		`"`, "&quot;",
		"<", "&lt;",
		">", "&gt;",
	).Replace(s)
}

func formatCodexEmbeddedFile(f ResolvedFile) string {
	var header strings.Builder
	header.WriteString("<file path=\"")
	header.WriteString(escapeXMLAttr(f.RelPath))
	header.WriteString("\"")
	if f.StartLine > 0 {
		if f.EndLine > f.StartLine {
			fmt.Fprintf(&header, " lines=\"%d-%d\"", f.StartLine, f.EndLine)
		} else {
			fmt.Fprintf(&header, " lines=\"%d\"", f.StartLine)
		}
	}
	header.WriteString(">\n")
	header.WriteString(f.Content)
	if !strings.HasSuffix(f.Content, "\n") {
		header.WriteByte('\n')
	}
	header.WriteString("</file>")
	return header.String()
}

func (d *CodexDriver) RespondInteraction(_ context.Context, _ string, resp InteractionResponse) error {
	d.mu.Lock()
	pr, ok := d.pending[resp.InteractionID]
	if ok {
		delete(d.pending, resp.InteractionID)
	}
	d.mu.Unlock()
	if !ok {
		return fmt.Errorf("interaction %q not pending", resp.InteractionID)
	}
	select {
	case pr.ch <- resp:
		return nil
	default:
		return fmt.Errorf("interaction %q already answered", resp.InteractionID)
	}
}

func (d *CodexDriver) CancelTurn(ctx context.Context, sessionID string) error {
	d.mu.Lock()
	var conn *jsonrpcConn
	turnID := ""
	pendingStartCancel := false
	hasThread := false
	var turnStartCancelFn context.CancelFunc
	if meta, ok := d.threads[sessionID]; ok {
		hasThread = true
		conn = d.connForMetaLocked(meta)
		turnID = meta.activeTurnID
		if turnID == "" && meta.turnActive && conn != nil {
			meta.pendingCancel = true
			pendingStartCancel = true
		} else {
			meta.turnStartRPCID = 0
			turnStartCancelFn = meta.turnStartCancel
			meta.turnStartCancel = nil
		}
		meta.activeTurnID = ""
		meta.turnActive = false
		meta.activeTurnSnapshot = nil
		if turnID != "" {
			meta.cancelledTurnID = turnID
		}
	} else {
		conn = d.conn
	}
	for id, pr := range d.pending {
		if pr.threadID == sessionID {
			delete(d.pending, id)
			close(pr.ch)
		}
	}
	cb := d.cb
	d.mu.Unlock()
	if turnStartCancelFn != nil {
		turnStartCancelFn()
	}
	if hasThread {
		d.syncLatestThreadMeta(sessionID)
	}
	if conn == nil || (turnID == "" && !pendingStartCancel) {
		if cb.OnTurnFinished != nil {
			cb.OnTurnFinished(SessionKey{AgentType: "codex", SessionID: sessionID}, protocol.TurnOutcome{
				State:      "cancelled",
				StopReason: "cancelled",
			})
		}
		return nil
	}
	if pendingStartCancel {
		// turn/start (or review/start) is still in flight; turn/interrupt will be issued
		// as soon as setActiveTurnID or turn/started receives the turn ID.
		return nil
	}
	cCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return conn.Call(cCtx, "turn/interrupt", map[string]any{
		"threadId": sessionID,
		"turnId":   turnID,
	}, nil)
}

func (d *CodexDriver) CloseSession(ctx context.Context, sessionID string) error {
	d.mu.Lock()
	meta := d.threads[sessionID]
	conn := d.connForMetaLocked(meta)
	var turnStartCancelFn context.CancelFunc
	if meta != nil && meta.turnStartCancel != nil {
		turnStartCancelFn = meta.turnStartCancel
		meta.turnStartCancel = nil
	}
	delete(d.threads, sessionID)
	for id, pr := range d.pending {
		if pr.threadID == sessionID {
			delete(d.pending, id)
			close(pr.ch)
		}
	}
	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	d.mu.Unlock()
	if turnStartCancelFn != nil {
		turnStartCancelFn()
	}

	if conn != nil {
		if conn.IsBrokerBacked() {
			if bc := conn.BrokerClient(); bc != nil {
				_ = bc.DeleteSession(conn.BrokerProcID(), sessionID)
			}
		}
		cCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = conn.Call(cCtx, "thread/unsubscribe", map[string]any{"threadId": sessionID}, nil)
		cancel()

		d.mu.Lock()
		shouldClose := false
		if d.conn == conn && d.connInUse == 0 && d.countThreadsForConnLocked(conn) == 0 {
			d.conn = nil
			d.connInUse = 0
			shouldClose = true
		} else if d.botConn == conn && d.botConnInUse == 0 && d.countThreadsForConnLocked(conn) == 0 {
			d.botConn = nil
			d.botConnInUse = 0
			shouldClose = true
		}
		d.mu.Unlock()
		if shouldClose {
			unregisterBrokerConn(conn, humanUnreg, botUnreg)
			_ = conn.Close(ctx)
		}
	}
	return nil
}

func reconcileCodexEffort(models []protocol.ModelOption, modelID, current string) string {
	for _, m := range models {
		if m.ID == modelID {
			for _, e := range m.SupportedEfforts {
				if e == current {
					return current
				}
			}
			return m.DefaultEffort
		}
	}
	return current
}

func (d *CodexDriver) Shutdown(ctx context.Context) error {
	d.cancel()
	d.mu.Lock()
	var conns []*jsonrpcConn
	if d.conn != nil {
		conns = append(conns, d.conn)
		d.conn = nil
		d.connInUse = 0
	}
	if d.botConn != nil {
		conns = append(conns, d.botConn)
		d.botConn = nil
		d.botConnInUse = 0
	}
	for id, pr := range d.pending {
		delete(d.pending, id)
		close(pr.ch)
	}
	d.threads = make(map[string]*codexThreadMeta)
	d.attachedByClient = make(map[*broker.Client]codexAttachedState)
	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	d.mu.Unlock()
	var firstErr error
	for _, conn := range conns {
		unregisterBrokerConn(conn, humanUnreg, botUnreg)
		if err := conn.Close(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// AttachFromBroker reconstructs the live Codex app-server connection and thread metadata
// from a running human broker without replaying buffered frames yet.
func (d *CodexDriver) AttachFromBroker(client *broker.Client, procs []broker.ProcSnapshot, tombstones []broker.ExitedTombstone) []ReattachedSession {
	return d.attachFromBroker(client, procs, tombstones, false)
}

// AttachFromBotBroker reconstructs the live Codex app-server connection and thread metadata
// from the dedicated Bot runtime broker without replaying buffered frames yet.
func (d *CodexDriver) AttachFromBotBroker(client *broker.Client, procs []broker.ProcSnapshot, tombstones []broker.ExitedTombstone) []ReattachedSession {
	return d.attachFromBroker(client, procs, tombstones, true)
}

func (d *CodexDriver) attachFromBroker(client *broker.Client, procs []broker.ProcSnapshot, tombstones []broker.ExitedTombstone, botBroker bool) []ReattachedSession {
	if client == nil {
		return nil
	}

	var matchedProcs []broker.ProcSnapshot
	for _, p := range procs {
		if p.AgentType != "codex" {
			continue
		}
		if len(bytes.TrimSpace(p.InitResult)) == 0 && len(p.Sessions) == 0 {
			continue
		}
		matchedProcs = append(matchedProcs, p)
	}
	var matchedTombstones []broker.ExitedTombstone
	for _, ts := range tombstones {
		if ts.AgentType == "codex" {
			matchedTombstones = append(matchedTombstones, ts)
		}
	}

	type connReg struct {
		procID string
		conn   *jsonrpcConn
	}
	type pendingTurnStartWait struct {
		waitCtx  context.Context
		conn     *jsonrpcConn
		threadID string
		rpcID    int64
		ch       <-chan rpcEnvelope
		cleanup  func()
	}
	var regs []connReg
	var oldConns []*jsonrpcConn
	var waits []pendingTurnStartWait
	var reattached []ReattachedSession

	d.mu.Lock()
	if d.detached || d.baseCtx.Err() != nil {
		d.mu.Unlock()
		return nil
	}
	registerFn := d.brokerRegisterFn
	if botBroker {
		registerFn = d.brokerBotRegisterFn
	}
	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	if d.attachedByClient == nil {
		d.attachedByClient = make(map[*broker.Client]codexAttachedState)
	}
	for c, st := range d.attachedByClient {
		if st.botBroker == botBroker {
			delete(d.attachedByClient, c)
		}
	}

	cursors := make(map[string]procReplayCursor, len(matchedProcs))
	now := time.Now()
	for _, snap := range matchedProcs {
		conn := newBrokerJSONRPCConn(d.baseCtx, client, snap.ProcID, snap.StderrTail, snap.NextRPCIDFloor, rpcHandlers{
			OnRequest:      d.handleServerRequest,
			OnNotification: d.handleNotification,
			OnStderrLine: func(line string) {
				d.handleStderrLine(botBroker, line)
			},
			OnExit: d.handleConnExit,
		})
		conn.brokerBot = botBroker
		conn.SetLastDroppedFrames(snap.DroppedFrames)
		if prev := d.slotConnLocked(botBroker); prev != nil {
			oldConns = append(oldConns, prev)
		}
		d.setSlotConnLocked(botBroker, conn, now)
		regs = append(regs, connReg{procID: snap.ProcID, conn: conn})

		var procActiveThreadIDs []string
		var procActiveSnapshots []*ActiveTurnSnapshot
		for tid, rawMeta := range snap.Sessions {
			var pt codexPersistedThread
			if len(rawMeta) > 0 && json.Unmarshal(rawMeta, &pt) != nil {
				continue
			}
			if strings.TrimSpace(pt.ThreadID) == "" {
				pt.ThreadID = tid
			}
			if strings.TrimSpace(pt.ThreadID) == "" {
				continue
			}
			cfg := pt.Config
			cfg.RuntimeActive = true
			cmds := cloneSlashCommands(pt.Commands)
			if len(cmds) == 0 {
				cmds = combineCodexCommands(nil)
			}
			turnActive := pt.TurnActive || pt.ActiveTurn || pt.ActiveTurnID != ""
			var restoredTurnSnap *ActiveTurnSnapshot
			var restoredLiveRev uint64
			if turnActive && pt.ActiveTurnSnapshot != nil {
				restoredTurnSnap = cloneActiveTurnSnapshot(pt.ActiveTurnSnapshot)
				restoredLiveRev = restoredTurnSnap.LiveRevision
			}
			meta := &codexThreadMeta{
				threadID:            pt.ThreadID,
				projectPath:         pt.ProjectPath,
				botBroker:           botBroker,
				conn:                conn,
				permissionMode:      pt.PermissionMode,
				allowFull:           pt.AllowFull,
				autoApproveTools:    pt.AutoApproveTools,
				toolApprovalMode:    pt.ToolApprovalMode,
				config:              cfg,
				commands:            cmds,
				activeTurnID:        pt.ActiveTurnID,
				turnActive:          turnActive,
				turnStartRPCID:      pt.TurnStartRPCID,
				pendingCancel:       pt.PendingCancel,
				cancelledTurnID:     pt.CancelledTurnID,
				activeTurnSnapshot:  restoredTurnSnap,
				lastSnapshotLiveRev: restoredLiveRev,
			}
			d.threads[meta.threadID] = meta
			if len(cfg.AvailableModels) > 0 && d.catalog == nil {
				d.catalog = catalogFromSessionConfig("codex", cfg)
				d.catalogFetchedAt = now
			}
			if turnActive {
				procActiveThreadIDs = append(procActiveThreadIDs, meta.threadID)
				procActiveSnapshots = append(procActiveSnapshots, restoredTurnSnap)
			}
			if (meta.turnActive || meta.pendingCancel) && meta.turnStartRPCID > 0 && meta.activeTurnID == "" {
				waitCtx, waitCancel := context.WithCancel(d.baseCtx)
				meta.turnStartCancel = waitCancel
				ch, cleanup := conn.RegisterPendingCall(meta.turnStartRPCID)
				waits = append(waits, pendingTurnStartWait{
					waitCtx:  waitCtx,
					conn:     conn,
					threadID: meta.threadID,
					rpcID:    meta.turnStartRPCID,
					ch:       ch,
					cleanup:  cleanup,
				})
			}
			reattached = append(reattached, ReattachedSession{
				SessionID:    meta.threadID,
				ProjectPath:  meta.projectPath,
				UseBotBroker: botBroker,
				Config:       meta.config,
				Commands:     cloneSlashCommands(meta.commands),
				Running:      turnActive,
				TurnID:       meta.activeTurnID,
				ActiveTurn:   cloneActiveTurnSnapshot(restoredTurnSnap),
			})
		}
		cursor := buildProcReplayCursor(procActiveThreadIDs, procActiveSnapshots)
		if cursor.afterSeq > 0 {
			conn.noteSeq(cursor.afterSeq)
			conn.noteAckedSeq(cursor.afterSeq)
		}
		cursors[snap.ProcID] = cursor
	}
	d.attachedByClient[client] = codexAttachedState{
		procs:      append([]broker.ProcSnapshot(nil), matchedProcs...),
		tombstones: append([]broker.ExitedTombstone(nil), matchedTombstones...),
		cursors:    cursors,
		botBroker:  botBroker,
	}
	d.mu.Unlock()

	for _, oldConn := range oldConns {
		if oldConn.IsBrokerBacked() {
			unregisterBrokerConn(oldConn, humanUnreg, botUnreg)
			oldConn.Detach()
		} else {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = oldConn.Close(closeCtx)
			cancel()
		}
	}
	for _, w := range waits {
		go d.waitReattachedTurnStartResponse(w.waitCtx, w.conn, w.threadID, w.rpcID, w.ch, w.cleanup)
	}
	if registerFn != nil {
		for _, r := range regs {
			registerFn(r.procID, r.conn)
		}
	}
	return reattached
}

func (d *CodexDriver) waitReattachedTurnStartResponse(
	waitCtx context.Context,
	conn *jsonrpcConn,
	threadID string,
	rpcID int64,
	ch <-chan rpcEnvelope,
	cleanup func(),
) {
	defer cleanup()
	select {
	case env, ok := <-ch:
		if !ok || conn.IsDetached() || d.isDetached() {
			return
		}
		if env.Error != nil {
			var cb DriverCallbacks
			var emitError, emitCancelled bool
			updated := false
			d.mu.Lock()
			if !d.detached {
				if cur, exists := d.threads[threadID]; exists && cur.turnStartRPCID == rpcID && cur.activeTurnID == "" {
					wasPendingCancel := cur.pendingCancel
					wasActive := cur.turnActive
					cur.turnActive = false
					cur.turnStartRPCID = 0
					cur.activeTurnSnapshot = nil
					cur.pendingCancel = false
					if cur.turnStartCancel != nil {
						cur.turnStartCancel()
						cur.turnStartCancel = nil
					}
					updated = true
					cb = d.cb
					if wasPendingCancel {
						emitCancelled = true
					} else if wasActive {
						emitError = true
					}
				}
			}
			d.mu.Unlock()
			if updated {
				d.syncLatestThreadMeta(threadID)
			}
			if cb.OnTurnFinished != nil {
				if emitCancelled {
					cb.OnTurnFinished(SessionKey{AgentType: "codex", SessionID: threadID}, protocol.TurnOutcome{
						State:      "cancelled",
						StopReason: "cancelled",
					})
				} else if emitError {
					cb.OnTurnFinished(SessionKey{AgentType: "codex", SessionID: threadID}, protocol.TurnOutcome{
						State: "error",
						Error: env.Error.Error(),
					})
				}
			}
			return
		}
		var res struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		_ = json.Unmarshal(env.Result, &res)
		if tid := strings.TrimSpace(res.Turn.ID); tid != "" {
			d.setActiveTurnIDForRPC(threadID, tid, rpcID)
		} else {
			d.clearTurnStartRPCID(threadID, rpcID)
		}
	case <-conn.Done():
	case <-waitCtx.Done():
	case <-d.baseCtx.Done():
	}
}

// ReplayFromBroker replays buffered Codex notifications, unanswered approval requests,
// and exited process tombstones after all runtime Manager / TaskHub listeners are registered.
func (d *CodexDriver) ReplayFromBroker(ctx context.Context, client *broker.Client) error {
	if client == nil {
		return nil
	}
	d.mu.Lock()
	state := d.attachedByClient[client]
	delete(d.attachedByClient, client)
	procs := state.procs
	tombstones := state.tombstones
	botBroker := state.botBroker
	cb := d.cb
	d.mu.Unlock()

	var firstErr error
	for _, snap := range procs {
		if d.isDetached() {
			break
		}
		d.mu.Lock()
		var conn *jsonrpcConn
		if slot := d.slotConnLocked(botBroker); slot != nil && slot.BrokerProcID() == snap.ProcID && slot.BrokerClient() == client {
			conn = slot
		}
		d.mu.Unlock()
		if conn == nil || conn.IsDetached() || d.isDetached() || conn.isDone() {
			continue
		}

		cursor := state.cursors[snap.ProcID]
		res, err := client.Replay(ctx, snap.ProcID, cursor.afterSeq)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if conn.IsDetached() || d.isDetached() || conn.isDone() {
			break
		}
		conn.SetLastDroppedFrames(res.DroppedFrames)

		if deltaDropped, reason := detectReplayDegradation(cursor, res); deltaDropped > 0 && cb.OnReplayDegraded != nil {
			for _, tid := range cursor.activeSessionIDs {
				if conn.IsDetached() || d.isDetached() || conn.isDone() {
					break
				}
				cb.OnReplayDegraded(SessionKey{AgentType: "codex", SessionID: tid}, deltaDropped, reason)
			}
		}

		pendingReqIDs := make(map[string]struct{}, len(res.PendingServerRequests))
		for _, req := range res.PendingServerRequests {
			if key := canonicalJSONID(req.RawID); key != "" {
				pendingReqIDs[key] = struct{}{}
			}
		}

		seenReqIDs := make(map[string]struct{})
		var ackedSeq uint64
		for _, f := range res.Frames {
			if conn.IsDetached() || d.isDetached() || conn.isDone() {
				break
			}
			if key := serverRequestIDKeyFromLine(f.Line); key != "" {
				if _, stillPending := pendingReqIDs[key]; !stillPending {
					if !conn.IsDetached() && !d.isDetached() && !conn.isDone() && conn.noteSeq(f.Seq) {
						conn.noteAckedSeq(f.Seq)
						if f.Seq > ackedSeq {
							ackedSeq = f.Seq
						}
					}
					continue
				}
				seenReqIDs[key] = struct{}{}
			}
			if tid := notificationSessionIDFromLine(f.Line); tid != "" {
				if floor := cursor.sessionReplayFloor[tid]; floor > 0 && f.Seq > 0 && f.Seq <= floor {
					if !conn.IsDetached() && !d.isDetached() && !conn.isDone() && conn.noteSeq(f.Seq) {
						conn.noteAckedSeq(f.Seq)
						if f.Seq > ackedSeq {
							ackedSeq = f.Seq
						}
					}
					continue
				}
			}
			if conn.InjectIncomingLineWithSeqWaitReady(f.Seq, f.Line) && !conn.IsDetached() && !d.isDetached() && !conn.isDone() {
				if f.Seq > ackedSeq {
					ackedSeq = f.Seq
				}
			}
		}
		for _, req := range res.PendingServerRequests {
			if conn.IsDetached() || d.isDetached() || conn.isDone() {
				break
			}
			key := canonicalJSONID(req.RawID)
			if key != "" {
				if _, seen := seenReqIDs[key]; seen {
					continue
				}
			}
			rawLine := pendingServerRequestRawLine(req)
			if len(rawLine) > 0 {
				conn.InjectIncomingLineWaitReady(rawLine)
			}
		}
		if ackedSeq > 0 && !conn.IsDetached() && !d.isDetached() && !conn.isDone() {
			_ = client.Ack(snap.ProcID, ackedSeq)
		}
	}

	if !d.isDetached() && cb.OnProcessExited != nil {
		for _, ts := range tombstones {
			if d.isDetached() {
				break
			}
			if len(ts.SessionIDs) == 0 {
				continue
			}
			var exitErr error = io.EOF
			if msg := strings.TrimSpace(ts.ExitErr); msg != "" {
				exitErr = errors.New(msg)
			}
			cb.OnProcessExited("codex", ts.SessionIDs, exitErr)
		}
	}
	return firstErr
}

// Detach disconnects the broker-backed Codex connections without terminating the detached CLI processes.
func (d *CodexDriver) Detach() {
	// Wait for any in-flight SendPrompt (markTurnStarting + stdin write) to complete
	// before flipping detached so no phantom active_turn=true can be persisted.
	d.detachMu.Lock()
	d.mu.Lock()
	d.detached = true
	var conns []*jsonrpcConn
	if d.conn != nil {
		if d.conn.IsBrokerBacked() {
			d.conn.detached.Store(true)
		}
		conns = append(conns, d.conn)
		d.conn = nil
		d.connInUse = 0
	}
	if d.botConn != nil {
		if d.botConn.IsBrokerBacked() {
			d.botConn.detached.Store(true)
		}
		conns = append(conns, d.botConn)
		d.botConn = nil
		d.botConnInUse = 0
	}
	var turnStartCancels []context.CancelFunc
	for _, meta := range d.threads {
		if meta != nil && meta.turnStartCancel != nil {
			turnStartCancels = append(turnStartCancels, meta.turnStartCancel)
			meta.turnStartCancel = nil
		}
	}
	d.threads = make(map[string]*codexThreadMeta)
	d.attachedByClient = make(map[*broker.Client]codexAttachedState)
	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	d.mu.Unlock()
	d.detachMu.Unlock()

	for _, conn := range conns {
		if conn.IsBrokerBacked() {
			unregisterBrokerConn(conn, humanUnreg, botUnreg)
			conn.Detach()
		} else {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = conn.Close(closeCtx)
			cancel()
		}
	}
	for _, cancel := range turnStartCancels {
		cancel()
	}
	d.cancel()

	d.mu.Lock()
	for id, pr := range d.pending {
		delete(d.pending, id)
		close(pr.ch)
	}
	d.mu.Unlock()
}

// --- Incoming Codex App-Server Notifications & Server Requests ---

func extractCodexTurnError(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '{' {
		var obj struct {
			Message           string          `json:"message"`
			AdditionalDetails string          `json:"additionalDetails"`
			AdditionalSnake   string          `json:"additional_details"`
			CodexErrorInfo    json.RawMessage `json:"codexErrorInfo"`
		}
		if json.Unmarshal(trimmed, &obj) == nil {
			msg := strings.TrimSpace(obj.Message)
			extra := strings.TrimSpace(firstNonEmpty(obj.AdditionalDetails, obj.AdditionalSnake))
			info := protocol.ExtractSanitizedError(obj.CodexErrorInfo)
			combined := msg
			if extra != "" {
				if combined == "" {
					combined = extra
				} else if !strings.Contains(combined, extra) {
					combined = combined + ": " + extra
				}
			}
			if combined == "" {
				combined = info
			} else if info != "" && !strings.Contains(combined, info) {
				combined = combined + " (" + info + ")"
			}
			if clean := protocol.SanitizeErrorSummary(combined); clean != "" {
				return clean
			}
		}
	}
	return protocol.ExtractSanitizedError(trimmed)
}

func classifyCodexTurnOutcome(turnID, status string, rawErr json.RawMessage, wasCancelled bool) protocol.TurnOutcome {
	normStatus := strings.ToLower(strings.TrimSpace(status))
	errMsg := extractCodexTurnError(rawErr)
	if wasCancelled || normStatus == "cancelled" || normStatus == "canceled" {
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "cancelled",
			StopReason: "cancelled",
		}
	}
	switch normStatus {
	case "", "completed":
		if errMsg != "" {
			return protocol.TurnOutcome{
				TurnID:     turnID,
				State:      "error",
				StopReason: "turn_error",
				Error:      errMsg,
			}
		}
		return protocol.TurnOutcome{
			TurnID: turnID,
			State:  "completed",
		}
	case "interrupted":
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "interrupted",
			StopReason: "interrupted",
			Error:      errMsg,
		}
	case "incomplete", "max_tokens":
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "truncated",
			StopReason: normStatus,
			Error:      errMsg,
		}
	case "failed", "error":
		if errMsg == "" {
			errMsg = "turn failed"
		}
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "error",
			StopReason: normStatus,
			Error:      errMsg,
		}
	default:
		if errMsg == "" {
			errMsg = fmt.Sprintf("turn ended with status %s", normStatus)
		}
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "error",
			StopReason: normStatus,
			Error:      errMsg,
		}
	}
}

func formatCodexCommand(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return strings.TrimSpace(s)
	}
	var parts []string
	if json.Unmarshal(trimmed, &parts) == nil {
		clean := make([]string, 0, len(parts))
		for _, part := range parts {
			if t := strings.TrimSpace(part); t != "" {
				clean = append(clean, t)
			}
		}
		return strings.Join(clean, " ")
	}
	return ""
}

func (d *CodexDriver) handleNotification(method string, params json.RawMessage) {
	d.mu.Lock()
	cb := d.cb
	d.mu.Unlock()

	switch method {
	case "item/agentMessage/delta":
		var p struct {
			ThreadID string `json:"threadId"`
			TurnID   string `json:"turnId"`
			ItemID   string `json:"itemId"`
			Delta    string `json:"delta"`
		}
		if json.Unmarshal(params, &p) == nil && p.ThreadID != "" && p.Delta != "" {
			if d.shouldSuppressTurnNotification(p.ThreadID, p.TurnID) {
				return
			}
			if cb.OnContentDelta != nil {
				cb.OnContentDelta(SessionKey{AgentType: "codex", SessionID: p.ThreadID}, p.TurnID, strings.TrimSpace(p.ItemID), p.Delta)
			}
		}

	case "item/started":
		var p struct {
			ThreadID string `json:"threadId"`
			TurnID   string `json:"turnId"`
			Item     struct {
				ID      string          `json:"id"`
				Type    string          `json:"type"`
				Command json.RawMessage `json:"command"`
			} `json:"item"`
		}
		if json.Unmarshal(params, &p) == nil && p.ThreadID != "" {
			if d.shouldSuppressTurnNotification(p.ThreadID, p.TurnID) {
				return
			}
			key := SessionKey{AgentType: "codex", SessionID: p.ThreadID}
			itemID := strings.TrimSpace(p.Item.ID)
			switch p.Item.Type {
			case "commandExecution":
				if cb.OnSegmentBoundary != nil {
					cb.OnSegmentBoundary(key, p.TurnID, itemID, "tool_call")
				}
				if cb.OnActivity != nil {
					label := "Running command..."
					if cmd := formatCodexCommand(p.Item.Command); cmd != "" {
						if len([]rune(cmd)) > 64 {
							cmd = string([]rune(cmd)[:64]) + "..."
						}
						label = "Running: " + cmd
					}
					cb.OnActivity(key, protocol.LiveActivity{Phase: "tool", Label: label})
				}
			case "fileChange":
				if cb.OnSegmentBoundary != nil {
					cb.OnSegmentBoundary(key, p.TurnID, itemID, "tool_call")
				}
				if cb.OnActivity != nil {
					cb.OnActivity(key, protocol.LiveActivity{Phase: "tool", Label: "Editing files..."})
				}
			case "reasoning":
				if cb.OnActivity != nil {
					cb.OnActivity(key, protocol.LiveActivity{Phase: "thinking", Label: "Thinking..."})
				}
			case "mcpToolCall":
				if cb.OnSegmentBoundary != nil {
					cb.OnSegmentBoundary(key, p.TurnID, itemID, "tool_call")
				}
				if cb.OnActivity != nil {
					cb.OnActivity(key, protocol.LiveActivity{Phase: "tool", Label: "Calling tool..."})
				}
			case "contextCompaction":
				if cb.OnSegmentBoundary != nil {
					cb.OnSegmentBoundary(key, p.TurnID, itemID, "tool_call")
				}
				if cb.OnActivity != nil {
					cb.OnActivity(key, protocol.LiveActivity{Phase: "thinking", Label: "Compacting context..."})
				}
			case "enteredReviewMode":
				if cb.OnActivity != nil {
					cb.OnActivity(key, protocol.LiveActivity{Phase: "thinking", Label: "Running code review..."})
				}
			}
		}

	case "item/completed":
		var p struct {
			ThreadID string `json:"threadId"`
			TurnID   string `json:"turnId"`
			Item     struct {
				ID   string `json:"id"`
				Type string `json:"type"`
			} `json:"item"`
		}
		if json.Unmarshal(params, &p) == nil && p.ThreadID != "" {
			if d.shouldSuppressTurnNotification(p.ThreadID, p.TurnID) {
				return
			}
			key := SessionKey{AgentType: "codex", SessionID: p.ThreadID}
			switch p.Item.Type {
			case "agentMessage":
				if cb.OnSegmentBoundary != nil {
					cb.OnSegmentBoundary(key, p.TurnID, strings.TrimSpace(p.Item.ID), "item_completed")
				}
			case "commandExecution", "fileChange", "mcpToolCall", "contextCompaction", "enteredReviewMode":
				if cb.OnActivity != nil {
					cb.OnActivity(key, protocol.LiveActivity{Phase: "thinking", Label: "Thinking..."})
				}
			}
		}

	case "turn/started":
		var p struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(params, &p) == nil && p.ThreadID != "" {
			var interruptConn *jsonrpcConn
			var notifyStarted bool
			var turnStartCancelFn context.CancelFunc
			updated := false
			d.mu.Lock()
			if cur, ok := d.threads[p.ThreadID]; ok && p.Turn.ID != "" {
				cur.turnStartRPCID = 0
				turnStartCancelFn = cur.turnStartCancel
				cur.turnStartCancel = nil
				if cur.pendingCancel {
					cur.pendingCancel = false
					cur.cancelledTurnID = p.Turn.ID
					cur.activeTurnID = ""
					cur.turnActive = false
					cur.activeTurnSnapshot = nil
					interruptConn = d.connForMetaLocked(cur)
				} else if cur.cancelledTurnID != p.Turn.ID {
					prevTurnID := cur.activeTurnID
					cur.turnActive = true
					cur.activeTurnID = p.Turn.ID
					cur.cancelledTurnID = ""
					notifyStarted = prevTurnID != p.Turn.ID
				}
				updated = true
			}
			d.mu.Unlock()
			if turnStartCancelFn != nil {
				turnStartCancelFn()
			}
			if updated {
				d.syncLatestThreadMeta(p.ThreadID)
			}
			if notifyStarted && cb.OnTurnStarted != nil {
				cb.OnTurnStarted(SessionKey{AgentType: "codex", SessionID: p.ThreadID}, p.Turn.ID)
			}
			if interruptConn != nil {
				go d.sendTurnInterrupt(interruptConn, p.ThreadID, p.Turn.ID)
			}
		}

	case "error":
		var p struct {
			ThreadID       string          `json:"threadId"`
			ThreadIDSnake  string          `json:"thread_id"`
			TurnID         string          `json:"turnId"`
			TurnIDSnake    string          `json:"turn_id"`
			WillRetry      *bool           `json:"willRetry"`
			WillRetrySnake *bool           `json:"will_retry"`
			Message        string          `json:"message"`
			Error          json.RawMessage `json:"error"`
		}
		if json.Unmarshal(params, &p) == nil && cb.OnActivity != nil {
			tid := strings.TrimSpace(firstNonEmpty(p.ThreadID, p.ThreadIDSnake))
			if tid == "" {
				return
			}
			if d.shouldSuppressTurnNotification(tid, strings.TrimSpace(firstNonEmpty(p.TurnID, p.TurnIDSnake))) {
				return
			}
			willRetry := false
			if p.WillRetry != nil {
				willRetry = *p.WillRetry
			} else if p.WillRetrySnake != nil {
				willRetry = *p.WillRetrySnake
			}
			detail := protocol.ExtractSanitizedError(p.Error, p.Message)
			phase := "error"
			label := detail
			if willRetry {
				phase = "retrying"
				label = formatRetryActivityLabel(detail)
			} else if label == "" {
				label = "Agent encountered an error"
			}
			cb.OnActivity(SessionKey{AgentType: "codex", SessionID: tid}, protocol.LiveActivity{
				Phase: phase,
				Label: label,
			})
		}

	case "turn/completed":
		var p struct {
			ThreadID      string `json:"threadId"`
			ThreadIDSnake string `json:"thread_id"`
			Turn          struct {
				ID     string          `json:"id"`
				Status string          `json:"status"`
				Error  json.RawMessage `json:"error"`
			} `json:"turn"`
		}
		if json.Unmarshal(params, &p) == nil {
			tid := strings.TrimSpace(firstNonEmpty(p.ThreadID, p.ThreadIDSnake))
			if tid == "" {
				return
			}
			turnID := strings.TrimSpace(p.Turn.ID)
			updated := false
			d.mu.Lock()
			wasCancelled := false
			isCurrent := false
			if cur, ok := d.threads[tid]; ok {
				isCurrent = cur.activeTurnID == "" || turnID == "" || cur.activeTurnID == turnID
				if !isCurrent {
					if cur.cancelledTurnID != "" && cur.cancelledTurnID == turnID {
						cur.cancelledTurnID = ""
						updated = true
					}
				} else {
					if cur.pendingCancel {
						wasCancelled = true
						cur.pendingCancel = false
						cur.cancelledTurnID = ""
					} else if cur.cancelledTurnID != "" && (turnID == "" || cur.cancelledTurnID == turnID) {
						wasCancelled = true
						cur.cancelledTurnID = ""
					}
					cur.activeTurnID = ""
					cur.turnActive = false
					cur.turnStartRPCID = 0
					cur.activeTurnSnapshot = nil
					if cur.turnStartCancel != nil {
						cur.turnStartCancel()
						cur.turnStartCancel = nil
					}
					updated = true
				}
			}
			d.mu.Unlock()
			if updated {
				d.syncLatestThreadMeta(tid)
			}
			if !isCurrent {
				return
			}
			if cb.OnTurnFinished != nil {
				outcome := classifyCodexTurnOutcome(turnID, p.Turn.Status, p.Turn.Error, wasCancelled)
				cb.OnTurnFinished(SessionKey{AgentType: "codex", SessionID: tid}, outcome)
			}
		}

	case "turn/failed":
		var p struct {
			ThreadID      string          `json:"threadId"`
			ThreadIDSnake string          `json:"thread_id"`
			TurnID        string          `json:"turnId"`
			TurnIDSnake   string          `json:"turn_id"`
			Message       string          `json:"message"`
			Reason        string          `json:"reason"`
			Error         json.RawMessage `json:"error"`
			Turn          struct {
				ID    string          `json:"id"`
				Error json.RawMessage `json:"error"`
			} `json:"turn"`
		}
		if json.Unmarshal(params, &p) == nil {
			tid := strings.TrimSpace(firstNonEmpty(p.ThreadID, p.ThreadIDSnake))
			if tid == "" {
				return
			}
			turnID := strings.TrimSpace(firstNonEmpty(p.Turn.ID, p.TurnID, p.TurnIDSnake))
			updated := false
			d.mu.Lock()
			wasCancelled := false
			isCurrent := false
			if cur, ok := d.threads[tid]; ok {
				isCurrent = cur.activeTurnID == "" || turnID == "" || cur.activeTurnID == turnID
				if !isCurrent {
					if cur.cancelledTurnID != "" && cur.cancelledTurnID == turnID {
						cur.cancelledTurnID = ""
						updated = true
					}
				} else {
					if cur.pendingCancel {
						wasCancelled = true
						cur.pendingCancel = false
						cur.cancelledTurnID = ""
					} else if cur.cancelledTurnID != "" && (turnID == "" || cur.cancelledTurnID == turnID) {
						wasCancelled = true
						cur.cancelledTurnID = ""
					}
					cur.activeTurnID = ""
					cur.turnActive = false
					cur.turnStartRPCID = 0
					cur.activeTurnSnapshot = nil
					if cur.turnStartCancel != nil {
						cur.turnStartCancel()
						cur.turnStartCancel = nil
					}
					updated = true
				}
			}
			d.mu.Unlock()
			if updated {
				d.syncLatestThreadMeta(tid)
			}
			if !isCurrent {
				return
			}
			if cb.OnTurnFinished != nil {
				if wasCancelled {
					cb.OnTurnFinished(SessionKey{AgentType: "codex", SessionID: tid}, protocol.TurnOutcome{
						TurnID:     turnID,
						State:      "cancelled",
						StopReason: "cancelled",
					})
					return
				}
				errMsg := firstNonEmpty(
					extractCodexTurnError(p.Turn.Error),
					extractCodexTurnError(p.Error),
					protocol.ExtractSanitizedError(nil, p.Message, p.Reason),
					"turn failed",
				)
				cb.OnTurnFinished(SessionKey{AgentType: "codex", SessionID: tid}, protocol.TurnOutcome{
					TurnID:     turnID,
					State:      "error",
					StopReason: "turn_failed",
					Error:      errMsg,
				})
			}
		}
	}
}

func (d *CodexDriver) handleServerRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "item/commandExecution/requestApproval":
		return d.handleCommandApproval(ctx, params)
	case "item/fileChange/requestApproval":
		return d.handleFileChangeApproval(ctx, params)
	case "item/permissions/requestApproval":
		return d.handlePermissionsApproval(ctx, params)
	case "item/tool/requestUserInput":
		return d.handleRequestUserInput(ctx, params)
	default:
		return nil, ErrRPCMethodNotFound
	}
}

func (d *CodexDriver) waitInteraction(ctx context.Context, threadID string, item protocol.PendingInteraction) (InteractionResponse, bool) {
	interactionID := DeterministicInteractionID("codex", threadID, serverRequestIDFromContext(ctx))
	item.InteractionID = interactionID
	item.AgentType = "codex"
	item.SessionID = threadID
	item.CreatedAt = time.Now().Unix()

	ch := make(chan InteractionResponse, 1)
	d.mu.Lock()
	if meta, ok := d.threads[threadID]; !ok || meta.pendingCancel || (!meta.turnActive && meta.activeTurnID == "") {
		d.mu.Unlock()
		return InteractionResponse{}, false
	}
	d.pending[interactionID] = &codexPendingReq{
		threadID: threadID,
		ch:       ch,
	}
	cb := d.cb
	d.mu.Unlock()

	answered := false
	defer func() {
		d.mu.Lock()
		delete(d.pending, interactionID)
		resolveCB := d.cb.OnInteractionResolved
		detached := d.detached
		d.mu.Unlock()
		if !answered && !detached && resolveCB != nil {
			resolveCB(SessionKey{AgentType: "codex", SessionID: threadID}, interactionID)
		}
	}()

	if cb.OnInteractionRequested != nil {
		cb.OnInteractionRequested(SessionKey{AgentType: "codex", SessionID: threadID}, item)
	}
	signalServerRequestReady(ctx)

	select {
	case resp, ok := <-ch:
		if ok {
			answered = true
		}
		return resp, ok
	case <-ctx.Done():
		return InteractionResponse{}, false
	}
}

func (d *CodexDriver) emitPermissionDecision(threadID, toolTitle, toolKind, verdict, optionID, reason string) {
	d.mu.Lock()
	cb := d.cb
	d.mu.Unlock()
	if cb.OnPermissionDecision != nil {
		cb.OnPermissionDecision(SessionKey{AgentType: "codex", SessionID: threadID}, PermissionDecision{
			ToolTitle: toolTitle,
			ToolKind:  toolKind,
			Verdict:   verdict,
			OptionID:  optionID,
			Reason:    reason,
		})
	}
}

func (d *CodexDriver) handleCommandApproval(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		ThreadID string          `json:"threadId"`
		Command  json.RawMessage `json:"command"`
		CWD      string          `json:"cwd"`
		Reason   string          `json:"reason"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	cmdSummary := formatCodexCommand(p.Command)
	item := protocol.PendingInteraction{
		Kind:    "approval",
		Title:   "Approve command execution",
		Summary: cmdSummary,
		Detail:  strings.TrimSpace(firstNonEmpty(p.Reason, p.CWD)),
		Options: []protocol.InteractionOption{
			{ID: "accept", Label: "Allow once", Style: "primary", Scope: clidesc.ClassifyOptionScope("codex", "accept", "")},
			{ID: "acceptForSession", Label: "Allow for session", Style: "secondary", Scope: clidesc.ClassifyOptionScope("codex", "acceptForSession", "")},
			{ID: "decline", Label: "Decline", Style: "danger", Scope: clidesc.ClassifyOptionScope("codex", "decline", "")},
		},
	}
	d.emitPermissionDecision(p.ThreadID, firstNonEmpty(cmdSummary, item.Title), "command", "escalated", "", "user_approval_required")
	resp, ok := d.waitInteraction(ctx, p.ThreadID, item)
	if !ok {
		d.emitPermissionDecision(p.ThreadID, firstNonEmpty(cmdSummary, item.Title), "command", "cancelled", "", "interaction_cancelled")
		return map[string]any{"decision": "cancel"}, nil
	}
	decision := strings.TrimSpace(resp.Decision)
	if decision != "accept" && decision != "acceptForSession" && decision != "decline" && decision != "cancel" {
		decision = "decline"
	}
	return map[string]any{"decision": decision}, nil
}

func (d *CodexDriver) handleFileChangeApproval(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		ThreadID  string   `json:"threadId"`
		GrantRoot string   `json:"grantRoot"`
		Reason    string   `json:"reason"`
		Files     []string `json:"files"`
		FilePaths []string `json:"filePaths"`
		Paths     []string `json:"paths"`
		Changes   []struct {
			Path string `json:"path"`
		} `json:"changes"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	summary := strings.TrimSpace(firstNonEmpty(p.GrantRoot, p.Reason, "Apply proposed workspace file edits"))
	seenPaths := make(map[string]struct{})
	var changedPaths []string
	addPath := func(path string) {
		trimmed := strings.TrimSpace(path)
		if trimmed == "" {
			return
		}
		if _, dup := seenPaths[trimmed]; dup {
			return
		}
		seenPaths[trimmed] = struct{}{}
		changedPaths = append(changedPaths, trimmed)
	}
	for _, f := range p.Files {
		addPath(f)
	}
	for _, f := range p.FilePaths {
		addPath(f)
	}
	for _, f := range p.Paths {
		addPath(f)
	}
	for _, ch := range p.Changes {
		addPath(ch.Path)
	}
	var detailParts []string
	if reason := strings.TrimSpace(p.Reason); reason != "" && reason != summary {
		detailParts = append(detailParts, reason)
	}
	if len(changedPaths) > 0 {
		detailParts = append(detailParts, strings.Join(changedPaths, "\n"))
	}
	item := protocol.PendingInteraction{
		Kind:    "approval",
		Title:   "Approve file changes",
		Summary: summary,
		Detail:  strings.Join(detailParts, "\n"),
		Options: []protocol.InteractionOption{
			{ID: "accept", Label: "Allow once", Style: "primary", Scope: clidesc.ClassifyOptionScope("codex", "accept", "")},
			{ID: "acceptForSession", Label: "Allow for session", Style: "secondary", Scope: clidesc.ClassifyOptionScope("codex", "acceptForSession", "")},
			{ID: "decline", Label: "Decline", Style: "danger", Scope: clidesc.ClassifyOptionScope("codex", "decline", "")},
		},
	}
	d.emitPermissionDecision(p.ThreadID, summary, "file_change", "escalated", "", "user_approval_required")
	resp, ok := d.waitInteraction(ctx, p.ThreadID, item)
	if !ok {
		d.emitPermissionDecision(p.ThreadID, summary, "file_change", "cancelled", "", "interaction_cancelled")
		return map[string]any{"decision": "cancel"}, nil
	}
	decision := strings.TrimSpace(resp.Decision)
	if decision != "accept" && decision != "acceptForSession" && decision != "decline" && decision != "cancel" {
		decision = "decline"
	}
	return map[string]any{"decision": decision}, nil
}

func (d *CodexDriver) handlePermissionsApproval(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		ThreadID    string          `json:"threadId"`
		Reason      string          `json:"reason"`
		Permissions json.RawMessage `json:"permissions"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	summary := strings.TrimSpace(p.Reason)
	if summary == "" {
		summary = strings.TrimSpace(string(p.Permissions))
	}
	item := protocol.PendingInteraction{
		Kind:    "approval",
		Title:   "Approve additional permissions",
		Summary: summary,
		Options: []protocol.InteractionOption{
			{ID: "turn", Label: "Allow for turn", Style: "primary", Scope: clidesc.ClassifyOptionScope("codex", "turn", "")},
			{ID: "session", Label: "Allow for session", Style: "secondary", Scope: clidesc.ClassifyOptionScope("codex", "session", "")},
			{ID: "decline", Label: "Decline", Style: "danger", Scope: clidesc.ClassifyOptionScope("codex", "decline", "")},
		},
	}
	d.emitPermissionDecision(p.ThreadID, firstNonEmpty(summary, item.Title), "permissions", "escalated", "", "user_approval_required")
	resp, ok := d.waitInteraction(ctx, p.ThreadID, item)
	decision := strings.TrimSpace(resp.Decision)
	if !ok || (decision != "turn" && decision != "session") {
		if !ok {
			d.emitPermissionDecision(p.ThreadID, firstNonEmpty(summary, item.Title), "permissions", "cancelled", "", "interaction_cancelled")
		} else {
			reason := "user_declined"
			if decision != "decline" && decision != "cancel" {
				reason = "invalid_decision_denied"
			}
			d.emitPermissionDecision(p.ThreadID, firstNonEmpty(summary, item.Title), "permissions", "cancelled", decision, reason)
		}
		return map[string]any{"permissions": map[string]any{}, "scope": "turn"}, nil
	}
	var granted map[string]any = map[string]any{}
	trimmedPerms := bytes.TrimSpace(p.Permissions)
	if len(trimmedPerms) > 0 && !bytes.Equal(trimmedPerms, []byte("null")) {
		var parsed map[string]any
		if json.Unmarshal(trimmedPerms, &parsed) == nil && parsed != nil {
			granted = parsed
		}
	}
	return map[string]any{"permissions": granted, "scope": decision}, nil
}

func (d *CodexDriver) handleRequestUserInput(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		ThreadID  string `json:"threadId"`
		Questions []struct {
			ID       string `json:"id"`
			Header   string `json:"header"`
			Question string `json:"question"`
			IsOther  bool   `json:"isOther"`
			Options  []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}

	questions := make([]protocol.InteractionQuestion, 0, len(p.Questions))
	for _, q := range p.Questions {
		opts := make([]protocol.InteractionOption, 0, len(q.Options))
		for _, o := range q.Options {
			opts = append(opts, protocol.InteractionOption{
				ID:          o.Label,
				Label:       o.Label,
				Description: o.Description,
			})
		}
		questions = append(questions, protocol.InteractionQuestion{
			ID:              q.ID,
			Header:          q.Header,
			Prompt:          q.Question,
			AllowCustomText: q.IsOther || len(opts) == 0,
			Options:         opts,
		})
	}
	title := "Agent question"
	if len(questions) > 0 && questions[0].Header != "" {
		title = questions[0].Header
	}
	item := protocol.PendingInteraction{
		Kind:      "question",
		Title:     title,
		Questions: questions,
	}
	resp, ok := d.waitInteraction(ctx, p.ThreadID, item)
	if !ok {
		return map[string]any{"answers": map[string]any{}}, nil
	}

	answers := make(map[string]map[string][]string, len(questions))
	for _, q := range questions {
		var vals []string
		if selected, exists := resp.Answers[q.ID]; exists {
			for _, s := range selected {
				if t := strings.TrimSpace(s); t != "" {
					vals = append(vals, t)
				}
			}
		}
		if custom := strings.TrimSpace(resp.CustomTexts[q.ID]); custom != "" {
			vals = append(vals, custom)
		}
		if vals == nil {
			vals = []string{}
		}
		answers[q.ID] = map[string][]string{"answers": vals}
	}
	return map[string]any{"answers": answers}, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
