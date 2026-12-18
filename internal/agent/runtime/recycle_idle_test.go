package runtime

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func newTestIdleConn() (*jsonrpcConn, *io.PipeReader) {
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	conn := &jsonrpcConn{
		stdin:  pw,
		ctx:    ctx,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	go func() {
		_, _ = io.Copy(io.Discard, pr)
		close(conn.done)
	}()
	return conn, pr
}

func TestACPDriverRecycleIdle(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
	defer drv.Shutdown(context.Background())

	var _ IdleRecyclableDriver = drv

	conn1, pr1 := newTestIdleConn()
	defer pr1.Close()

	// Seed catalog, idle conn, and active turn.
	drv.mu.Lock()
	drv.catalog = &protocol.CLICatalog{AgentType: "agy", Models: []protocol.ModelOption{{ID: "m1", Name: "M1"}}}
	drv.catalogFetchedAt = time.Now()
	drv.conns[acpConnKey{dirKey: "", botBroker: false}] = &acpConnEntry{conn: conn1, lastUsedAt: time.Now()}
	drv.sessions["s-active"] = &acpSessionMeta{sessionID: "s-active", conn: conn1, activeTurn: true}
	drv.mu.Unlock()

	// 1. Active turn must NOT be disturbed, but catalog MUST be invalidated.
	recycled, activeTurns := drv.RecycleIdle(context.Background())
	if recycled || activeTurns != 1 {
		t.Fatalf("expected (false, 1) with active turn, got (%v, %d)", recycled, activeTurns)
	}
	drv.mu.Lock()
	if drv.catalog != nil {
		drv.mu.Unlock()
		t.Fatalf("expected catalog invalidated even when active turn prevents recycle")
	}
	if len(drv.conns) != 1 || len(drv.sessions) != 1 {
		drv.mu.Unlock()
		t.Fatalf("expected active connection and session preserved, got conns=%d sessions=%d", len(drv.conns), len(drv.sessions))
	}
	// Mark turn idle, but add a pending interaction.
	drv.sessions["s-active"].activeTurn = false
	drv.pending["int-1"] = &acpPendingReq{sessionID: "s-active", ch: make(chan InteractionResponse, 1)}
	drv.mu.Unlock()

	// 2. Pending interaction must prevent recycle.
	recycled, activeTurns = drv.RecycleIdle(context.Background())
	if recycled || activeTurns != 1 {
		t.Fatalf("expected (false, 1) with pending interaction, got (%v, %d)", recycled, activeTurns)
	}

	// 3. inUse > 0 must prevent recycle even with 0 active turns.
	drv.mu.Lock()
	delete(drv.pending, "int-1")
	drv.conns[acpConnKey{dirKey: "", botBroker: false}].inUse = 1
	drv.mu.Unlock()

	recycled, activeTurns = drv.RecycleIdle(context.Background())
	if recycled || activeTurns != 0 {
		t.Fatalf("expected (false, 0) while conn inUse > 0, got (%v, %d)", recycled, activeTurns)
	}

	// 4. Fully idle driver closes connections and clears state.
	drv.mu.Lock()
	drv.conns[acpConnKey{dirKey: "", botBroker: false}].inUse = 0
	drv.catalog = &protocol.CLICatalog{AgentType: "agy"}
	drv.mu.Unlock()

	recycled, activeTurns = drv.RecycleIdle(context.Background())
	if !recycled || activeTurns != 0 {
		t.Fatalf("expected (true, 0) when idle, got (%v, %d)", recycled, activeTurns)
	}
	select {
	case <-conn1.done:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected idle ACP connection to be closed")
	}
	drv.mu.Lock()
	if drv.catalog != nil || len(drv.conns) != 0 || len(drv.sessions) != 0 {
		drv.mu.Unlock()
		t.Fatalf("expected driver state cleared after recycle")
	}
	drv.mu.Unlock()
}

func TestCodexDriverRecycleIdle(t *testing.T) {
	drv := NewCodexDriver(CodexDriverOptions{DefaultBinary: "codex"})
	defer drv.Shutdown(context.Background())

	var _ IdleRecyclableDriver = drv

	connHuman, prHuman := newTestIdleConn()
	defer prHuman.Close()
	connBot, prBot := newTestIdleConn()
	defer prBot.Close()

	drv.mu.Lock()
	drv.catalog = &protocol.CLICatalog{AgentType: "codex", Models: []protocol.ModelOption{{ID: "gpt-5", Name: "GPT-5"}}}
	drv.catalogFetchedAt = time.Now()
	drv.skillCache["/proj"] = codexSkillCacheEntry{fetchedAt: time.Now()}
	drv.conn = connHuman
	drv.botConn = connBot
	drv.threads["t-1"] = &codexThreadMeta{threadID: "t-1", conn: connHuman, turnActive: true, activeTurnID: "turn-1"}
	drv.mu.Unlock()

	// 1. Active turn prevents recycle while invalidating catalog & skill cache.
	recycled, activeTurns := drv.RecycleIdle(context.Background())
	if recycled || activeTurns != 1 {
		t.Fatalf("expected (false, 1) with active codex turn, got (%v, %d)", recycled, activeTurns)
	}
	drv.mu.Lock()
	if drv.catalog != nil || len(drv.skillCache) != 0 {
		drv.mu.Unlock()
		t.Fatalf("expected catalog and skillCache invalidated")
	}
	if drv.conn == nil || drv.botConn == nil {
		drv.mu.Unlock()
		t.Fatalf("expected codex connections preserved during active turn")
	}
	drv.threads["t-1"].turnActive = false
	drv.threads["t-1"].activeTurnID = ""
	drv.connInUse = 1
	drv.mu.Unlock()

	// 2. connInUse > 0 prevents recycle.
	recycled, activeTurns = drv.RecycleIdle(context.Background())
	if recycled || activeTurns != 0 {
		t.Fatalf("expected (false, 0) while connInUse > 0, got (%v, %d)", recycled, activeTurns)
	}

	// 3. Fully idle closes both human and bot connections and clears threads.
	drv.mu.Lock()
	drv.connInUse = 0
	drv.mu.Unlock()

	recycled, activeTurns = drv.RecycleIdle(context.Background())
	if !recycled || activeTurns != 0 {
		t.Fatalf("expected (true, 0) when idle, got (%v, %d)", recycled, activeTurns)
	}
	for name, c := range map[string]*jsonrpcConn{"human": connHuman, "bot": connBot} {
		select {
		case <-c.done:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected idle codex %s connection to be closed", name)
		}
	}
	drv.mu.Lock()
	if drv.conn != nil || drv.botConn != nil || len(drv.threads) != 0 {
		drv.mu.Unlock()
		t.Fatalf("expected codex driver state cleared after recycle")
	}
	drv.mu.Unlock()
}

func TestManagerRecycleIdleDriver(t *testing.T) {
	agyDrv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
	codexDrv := NewCodexDriver(CodexDriverOptions{DefaultBinary: "codex"})
	mgr := NewManager(&config.Config{}, nil, []Driver{agyDrv, codexDrv}, ManagerCallbacks{})
	defer mgr.Shutdown(context.Background())

	connAgy, prAgy := newTestIdleConn()
	defer prAgy.Close()
	agyDrv.mu.Lock()
	agyDrv.conns[acpConnKey{}] = &acpConnEntry{conn: connAgy, lastUsedAt: time.Now()}
	agyDrv.sessions["s-idle"] = &acpSessionMeta{sessionID: "s-idle", conn: connAgy, activeTurn: false}
	agyDrv.mu.Unlock()

	mgr.mu.Lock()
	mgr.catalogCache[catalogCacheKey{agentType: "agy", projectPath: "/p"}] = catalogCacheEntry{
		catalog:   &protocol.CLICatalog{AgentType: "agy"},
		fetchedAt: time.Now(),
	}
	mgr.catalogCache[catalogCacheKey{agentType: "codex", projectPath: "/p"}] = catalogCacheEntry{
		catalog:   &protocol.CLICatalog{AgentType: "codex"},
		fetchedAt: time.Now(),
	}
	mgr.sessions[SessionKey{AgentType: "agy", SessionID: "s-idle"}] = &managedSession{
		key:    SessionKey{AgentType: "agy", SessionID: "s-idle"},
		status: "idle",
	}
	mgr.sessions[SessionKey{AgentType: "codex", SessionID: "c-idle"}] = &managedSession{
		key:    SessionKey{AgentType: "codex", SessionID: "c-idle"},
		status: "idle",
	}
	mgr.mu.Unlock()

	// Unknown agent returns (false, 0).
	if recycled, turns := mgr.RecycleIdleDriver(context.Background(), "nonexistent"); recycled || turns != 0 {
		t.Fatalf("expected (false, 0) for unknown agent, got (%v, %d)", recycled, turns)
	}

	// Recycling agy clears agy catalogCache + idle agy managedSession while preserving codex.
	recycled, turns := mgr.RecycleIdleDriver(context.Background(), "agy")
	if !recycled || turns != 0 {
		t.Fatalf("expected agy recycle (true, 0), got (%v, %d)", recycled, turns)
	}
	select {
	case <-connAgy.done:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected agy connection closed by Manager.RecycleIdleDriver")
	}

	mgr.mu.Lock()
	_, agyCatStillCached := mgr.catalogCache[catalogCacheKey{agentType: "agy", projectPath: "/p"}]
	_, codexCatStillCached := mgr.catalogCache[catalogCacheKey{agentType: "codex", projectPath: "/p"}]
	_, agySessExists := mgr.sessions[SessionKey{AgentType: "agy", SessionID: "s-idle"}]
	_, codexSessExists := mgr.sessions[SessionKey{AgentType: "codex", SessionID: "c-idle"}]
	mgr.mu.Unlock()

	if agyCatStillCached {
		t.Fatalf("expected agy catalogCache cleared")
	}
	if !codexCatStillCached {
		t.Fatalf("expected codex catalogCache preserved")
	}
	if agySessExists {
		t.Fatalf("expected idle agy managedSession cleared after recycle")
	}
	if !codexSessExists {
		t.Fatalf("expected codex managedSession preserved")
	}
}

func TestManagerRecycleIdleDriverDefersBusyAndOpeningHandoff(t *testing.T) {
	agyDrv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
	codexDrv := NewCodexDriver(CodexDriverOptions{DefaultBinary: "codex"})
	mgr := NewManager(&config.Config{}, nil, []Driver{agyDrv, codexDrv}, ManagerCallbacks{})
	defer mgr.Shutdown(context.Background())

	connAgy, prAgy := newTestIdleConn()
	defer prAgy.Close()
	agyDrv.mu.Lock()
	agyDrv.conns[acpConnKey{}] = &acpConnEntry{conn: connAgy, lastUsedAt: time.Now()}
	agyDrv.sessions["s-handoff"] = &acpSessionMeta{sessionID: "s-handoff", conn: connAgy, activeTurn: false}
	agyDrv.catalog = &protocol.CLICatalog{AgentType: "agy", Models: []protocol.ModelOption{{ID: "m1", Name: "M1"}}}
	agyDrv.catalogFetchedAt = time.Now()
	agyDrv.mu.Unlock()

	mgr.mu.Lock()
	mgr.catalogCache[catalogCacheKey{agentType: "agy", projectPath: "/p"}] = catalogCacheEntry{
		catalog:   &protocol.CLICatalog{AgentType: "agy"},
		fetchedAt: time.Now(),
	}
	// Simulate CreateSession / SendPrompt handoff: managedSession is "running" while driver activeTurn is still false.
	mgr.sessions[SessionKey{AgentType: "agy", SessionID: "s-handoff"}] = &managedSession{
		key:    SessionKey{AgentType: "agy", SessionID: "s-handoff"},
		status: "running",
	}
	mgr.sessions[SessionKey{AgentType: "agy", SessionID: "s-wait"}] = &managedSession{
		key:    SessionKey{AgentType: "agy", SessionID: "s-wait"},
		status: "waiting_input",
	}
	mgr.mu.Unlock()

	recycled, busy := mgr.RecycleIdleDriver(context.Background(), "agy")
	if recycled || busy != 2 {
		t.Fatalf("expected (false, 2) during busy handoff, got (%v, %d)", recycled, busy)
	}
	select {
	case <-connAgy.done:
		t.Fatalf("expected agy connection preserved during busy managed handoff")
	default:
	}
	agyDrv.mu.Lock()
	if agyDrv.catalog != nil || !agyDrv.catalogFetchedAt.IsZero() {
		agyDrv.mu.Unlock()
		t.Fatalf("expected driver catalog invalidated even when Manager defers recycle")
	}
	if len(agyDrv.conns) != 1 || len(agyDrv.sessions) != 1 {
		agyDrv.mu.Unlock()
		t.Fatalf("expected driver conn/session preserved, got conns=%d sessions=%d", len(agyDrv.conns), len(agyDrv.sessions))
	}
	agyDrv.mu.Unlock()
	mgr.mu.Lock()
	if _, ok := mgr.catalogCache[catalogCacheKey{agentType: "agy", projectPath: "/p"}]; ok {
		mgr.mu.Unlock()
		t.Fatalf("expected manager catalogCache invalidated even when deferred")
	}
	// Clear running/waiting_input, add an in-flight m.opening entry.
	mgr.sessions[SessionKey{AgentType: "agy", SessionID: "s-handoff"}].status = "idle"
	mgr.sessions[SessionKey{AgentType: "agy", SessionID: "s-wait"}].status = "idle"
	mgr.opening[SessionKey{AgentType: "agy", SessionID: "s-opening"}] = make(chan struct{})
	mgr.catalogCache[catalogCacheKey{agentType: "agy", projectPath: "/p"}] = catalogCacheEntry{
		catalog:   &protocol.CLICatalog{AgentType: "agy"},
		fetchedAt: time.Now(),
	}
	mgr.mu.Unlock()

	agyDrv.mu.Lock()
	agyDrv.catalog = &protocol.CLICatalog{AgentType: "agy", Models: []protocol.ModelOption{{ID: "m2", Name: "M2"}}}
	agyDrv.catalogFetchedAt = time.Now()
	agyDrv.mu.Unlock()

	recycled, busy = mgr.RecycleIdleDriver(context.Background(), "agy")
	if recycled || busy != 0 {
		t.Fatalf("expected (false, 0) while m.opening has in-flight open, got (%v, %d)", recycled, busy)
	}
	select {
	case <-connAgy.done:
		t.Fatalf("expected agy connection preserved while m.opening is active")
	default:
	}
	agyDrv.mu.Lock()
	if agyDrv.catalog != nil {
		agyDrv.mu.Unlock()
		t.Fatalf("expected driver catalog invalidated when deferred by m.opening")
	}
	agyDrv.mu.Unlock()

	// Also verify Codex skillCache + catalog invalidation when deferred by Manager.
	connCodex, prCodex := newTestIdleConn()
	defer prCodex.Close()
	codexDrv.mu.Lock()
	codexDrv.conn = connCodex
	codexDrv.catalog = &protocol.CLICatalog{AgentType: "codex", Models: []protocol.ModelOption{{ID: "gpt-5", Name: "GPT-5"}}}
	codexDrv.catalogFetchedAt = time.Now()
	codexDrv.skillCache["/p"] = codexSkillCacheEntry{fetchedAt: time.Now()}
	codexDrv.mu.Unlock()

	mgr.mu.Lock()
	mgr.sessions[SessionKey{AgentType: "codex", SessionID: "c-pending"}] = &managedSession{
		key:    SessionKey{AgentType: "codex", SessionID: "c-pending"},
		status: "idle",
		pending: map[string]protocol.PendingInteraction{
			"int-1": {InteractionID: "int-1"},
		},
	}
	mgr.mu.Unlock()

	recycled, busy = mgr.RecycleIdleDriver(context.Background(), "codex")
	if recycled || busy != 1 {
		t.Fatalf("expected (false, 1) for codex pending interaction, got (%v, %d)", recycled, busy)
	}
	codexDrv.mu.Lock()
	if codexDrv.catalog != nil || len(codexDrv.skillCache) != 0 || codexDrv.conn == nil {
		codexDrv.mu.Unlock()
		t.Fatalf("expected codex catalog/skillCache invalidated and conn preserved")
	}
	codexDrv.mu.Unlock()

	// Once m.opening clears, agy recycles cleanly.
	mgr.mu.Lock()
	delete(mgr.opening, SessionKey{AgentType: "agy", SessionID: "s-opening"})
	mgr.mu.Unlock()

	recycled, busy = mgr.RecycleIdleDriver(context.Background(), "agy")
	if !recycled || busy != 0 {
		t.Fatalf("expected (true, 0) once handoff/opening cleared, got (%v, %d)", recycled, busy)
	}
	select {
	case <-connAgy.done:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected agy connection closed after becoming idle")
	}
}

func TestACPDriverRecycleIdleConnStartMuAndDetached(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
	defer drv.Shutdown(context.Background())

	drv.mu.Lock()
	drv.catalog = &protocol.CLICatalog{AgentType: "agy", Models: []protocol.ModelOption{{ID: "m1", Name: "M1"}}}
	drv.catalogFetchedAt = time.Now()
	drv.mu.Unlock()

	// 1. In-flight connection spawn holding connStartMu must defer non-blockingly and invalidate catalog.
	drv.connStartMu.Lock()
	done := make(chan struct {
		recycled bool
		active   int
	}, 1)
	go func() {
		r, a := drv.RecycleIdle(context.Background())
		done <- struct {
			recycled bool
			active   int
		}{r, a}
	}()
	select {
	case res := <-done:
		if res.recycled || res.active != 0 {
			drv.connStartMu.Unlock()
			t.Fatalf("expected (false, 0) while connStartMu held, got (%v, %d)", res.recycled, res.active)
		}
	case <-time.After(1 * time.Second):
		drv.connStartMu.Unlock()
		t.Fatalf("RecycleIdle blocked while connStartMu was held")
	}
	drv.connStartMu.Unlock()

	drv.mu.Lock()
	if drv.catalog != nil || !drv.catalogFetchedAt.IsZero() {
		drv.mu.Unlock()
		t.Fatalf("expected ACP catalog invalidated when connStartMu held")
	}
	// 2. Detached driver must return (false, 0) and invalidate catalog.
	drv.detached = true
	drv.catalog = &protocol.CLICatalog{AgentType: "agy", Models: []protocol.ModelOption{{ID: "m2", Name: "M2"}}}
	drv.catalogFetchedAt = time.Now()
	drv.mu.Unlock()

	recycled, active := drv.RecycleIdle(context.Background())
	if recycled || active != 0 {
		t.Fatalf("expected (false, 0) when ACP driver detached, got (%v, %d)", recycled, active)
	}
	drv.mu.Lock()
	if drv.catalog != nil || !drv.catalogFetchedAt.IsZero() {
		drv.mu.Unlock()
		t.Fatalf("expected ACP catalog invalidated when detached")
	}
	drv.mu.Unlock()
}

func TestCodexDriverRecycleIdleConnStartMuAndDetached(t *testing.T) {
	drv := NewCodexDriver(CodexDriverOptions{DefaultBinary: "codex"})
	defer drv.Shutdown(context.Background())

	drv.mu.Lock()
	drv.catalog = &protocol.CLICatalog{AgentType: "codex", Models: []protocol.ModelOption{{ID: "gpt-5", Name: "GPT-5"}}}
	drv.catalogFetchedAt = time.Now()
	drv.skillCache["/proj"] = codexSkillCacheEntry{fetchedAt: time.Now()}
	drv.mu.Unlock()

	// 1. In-flight connection spawn holding connStartMu must defer non-blockingly and invalidate caches.
	drv.connStartMu.Lock()
	done := make(chan struct {
		recycled bool
		active   int
	}, 1)
	go func() {
		r, a := drv.RecycleIdle(context.Background())
		done <- struct {
			recycled bool
			active   int
		}{r, a}
	}()
	select {
	case res := <-done:
		if res.recycled || res.active != 0 {
			drv.connStartMu.Unlock()
			t.Fatalf("expected (false, 0) while connStartMu held, got (%v, %d)", res.recycled, res.active)
		}
	case <-time.After(1 * time.Second):
		drv.connStartMu.Unlock()
		t.Fatalf("RecycleIdle blocked while connStartMu was held")
	}
	drv.connStartMu.Unlock()

	drv.mu.Lock()
	if drv.catalog != nil || !drv.catalogFetchedAt.IsZero() || len(drv.skillCache) != 0 {
		drv.mu.Unlock()
		t.Fatalf("expected Codex catalog and skillCache invalidated when connStartMu held")
	}
	// 2. Detached driver must return (false, 0) and invalidate caches.
	drv.detached = true
	drv.catalog = &protocol.CLICatalog{AgentType: "codex", Models: []protocol.ModelOption{{ID: "gpt-5", Name: "GPT-5"}}}
	drv.catalogFetchedAt = time.Now()
	drv.skillCache["/proj"] = codexSkillCacheEntry{fetchedAt: time.Now()}
	drv.mu.Unlock()

	recycled, active := drv.RecycleIdle(context.Background())
	if recycled || active != 0 {
		t.Fatalf("expected (false, 0) when Codex driver detached, got (%v, %d)", recycled, active)
	}
	drv.mu.Lock()
	if drv.catalog != nil || !drv.catalogFetchedAt.IsZero() || len(drv.skillCache) != 0 {
		drv.mu.Unlock()
		t.Fatalf("expected Codex catalog and skillCache invalidated when detached")
	}
	drv.mu.Unlock()
}
