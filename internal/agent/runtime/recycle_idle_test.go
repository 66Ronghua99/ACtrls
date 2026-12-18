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
