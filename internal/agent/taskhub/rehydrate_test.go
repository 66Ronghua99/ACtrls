package taskhub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	_ "modernc.org/sqlite"
)

// brokerFakeRuntime extends fakeRuntime with LiveSessionChecker support so tests
// can simulate detached broker sessions surviving across Manager restarts.
type brokerFakeRuntime struct {
	fakeRuntime
	liveMu       sync.Mutex
	liveSessions map[runtime.SessionKey]bool
	closedKeys   []runtime.SessionKey
	cancelled    []runtime.SessionKey
}

func newBrokerFakeRuntime() *brokerFakeRuntime {
	b := &brokerFakeRuntime{
		liveSessions: make(map[runtime.SessionKey]bool),
	}
	b.fakeRuntime.onCreate = func(sessionID, agentType, _, _ string, _ runtime.ConfigPatch) {
		// Note: CreateSession records session live synchronously in our override below.
	}
	return b
}

func (b *brokerFakeRuntime) CreateSession(ctx context.Context, agentType, projectPath string, input runtime.PromptInput, patch runtime.ConfigPatch) (string, *protocol.SessionConfigState, *protocol.RPCError) {
	sid, state, rpcErr := b.fakeRuntime.CreateSession(ctx, agentType, projectPath, input, patch)
	if rpcErr == nil && sid != "" {
		b.liveMu.Lock()
		b.liveSessions[runtime.SessionKey{AgentType: agentType, SessionID: sid}] = true
		b.liveMu.Unlock()
	}
	return sid, state, rpcErr
}

func (b *brokerFakeRuntime) CancelTurn(ctx context.Context, agentType, sessionID string) *protocol.RPCError {
	b.liveMu.Lock()
	b.cancelled = append(b.cancelled, runtime.SessionKey{AgentType: agentType, SessionID: sessionID})
	b.liveMu.Unlock()
	return b.fakeRuntime.CancelTurn(ctx, agentType, sessionID)
}

func (b *brokerFakeRuntime) CloseSession(ctx context.Context, agentType, sessionID string) {
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	b.liveMu.Lock()
	delete(b.liveSessions, key)
	b.closedKeys = append(b.closedKeys, key)
	b.liveMu.Unlock()
	b.fakeRuntime.CloseSession(ctx, agentType, sessionID)
}

func (b *brokerFakeRuntime) HasLiveSession(agentType, sessionID string) bool {
	b.liveMu.Lock()
	defer b.liveMu.Unlock()
	return b.liveSessions[runtime.SessionKey{AgentType: agentType, SessionID: sessionID}]
}

func (b *brokerFakeRuntime) markSessionDead(agentType, sessionID string) {
	b.liveMu.Lock()
	delete(b.liveSessions, runtime.SessionKey{AgentType: agentType, SessionID: sessionID})
	b.liveMu.Unlock()
}

func (b *brokerFakeRuntime) wasClosed(agentType, sessionID string) bool {
	target := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	b.liveMu.Lock()
	defer b.liveMu.Unlock()
	for _, k := range b.closedKeys {
		if k == target {
			return true
		}
	}
	return false
}

func (b *brokerFakeRuntime) closedCount() int {
	b.liveMu.Lock()
	defer b.liveMu.Unlock()
	return len(b.closedKeys)
}

func setupRehydrateBotRepo(t *testing.T, locksYAML string, maxConcurrency, maxRetries, timeoutSec int) string {
	t.Helper()
	repo := initTempGitRepo(t)
	taskTypesYAML := `version: 1
types:
  work.item:
    description: Scoped work item with lock
    fields:
      slot:
        type: string
        required: true
`
	botYAML := fmt.Sprintf(`id: worker-bot
name: Worker Bot
accepts:
  - work.item
emits:
  - finish
runtime:
  cli: agy
  timeout_sec: %d
workspace:
  mode: worktree
permissions:
  cli_permission: workspace-write
  actions:
    emit_tasks: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
budget:
  max_concurrency: %d
  max_retries: %d
  retry_strategy: resume
%s`, timeoutSec, maxConcurrency, maxRetries, locksYAML)

	if err := os.MkdirAll(filepath.Join(repo, ".actrl", "bots", "worker-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".actrl", "task-types.yaml"), []byte(taskTypesYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".actrl", "bots", "worker-bot", "bot.yaml"), []byte(botYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".actrl", "bots", "worker-bot", "SOUL.md"), []byte("Do work cleanly."), 0o600); err != nil {
		t.Fatal(err)
	}
	return repo
}

func waitForRunBound(t *testing.T, st *Store, taskID string) TaskRun {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runs, err := st.ListRuns(context.Background(), taskID)
		if err == nil && len(runs) > 0 {
			r := runs[len(runs)-1]
			if r.SessionID != "" && r.CheckpointJSON != "" {
				return r
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for task %s run to bind session and checkpoint", taskID)
	return TaskRun{}
}

func TestRunCheckpointNeverStoresRawToken(t *testing.T) {
	ctx := context.Background()
	repo := setupRehydrateBotRepo(t, "", 1, 0, 300)
	globalDir := t.TempDir()
	dbPath := filepath.Join(globalDir, "tasks.db")
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rt := newBrokerFakeRuntime()
	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:           globalDir,
		SchedTick:           25 * time.Millisecond,
		SessionDrainTimeout: -1,
	})
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
		t.Fatalf("TrustBot: %v", err)
	}
	mgr.Start(ctx)
	defer mgr.Shutdown()

	task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "work.item",
		Title:       "Checkpoint secret hygiene test",
		ProjectRoot: repo,
		Fields:      map[string]any{"slot": "alpha"},
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	run := waitForRunBound(t, st, task.ID)

	var cp RunCheckpoint
	if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
		t.Fatalf("unmarshal checkpoint_json: %v", err)
	}
	if cp.TokenFile == "" || cp.TokenSHA256 == "" {
		t.Fatalf("expected TokenFile and TokenSHA256 in checkpoint, got %+v", cp)
	}
	rawBytes, err := os.ReadFile(cp.TokenFile)
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	rawToken := strings.TrimSpace(string(rawBytes))
	if !strings.HasPrefix(rawToken, "rtk_") {
		t.Fatalf("unexpected token format: %q", rawToken)
	}
	if cp.TokenSHA256 != sha256Hex(rawToken) {
		t.Fatalf("checkpoint token_sha256 mismatch: got %q want %q", cp.TokenSHA256, sha256Hex(rawToken))
	}
	if strings.Contains(run.CheckpointJSON, rawToken) {
		t.Fatalf("checkpoint_json leaked raw token!")
	}
	if cp.DeadlineUnix <= run.StartedAt {
		t.Fatalf("expected DeadlineUnix > StartedAt, got deadline=%d started=%d", cp.DeadlineUnix, run.StartedAt)
	}

	// Inspect raw SQLite directly across task_runs and task_events to prove raw token is never persisted.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()

	var storedCP string
	if err := rawDB.QueryRow(`SELECT checkpoint_json FROM task_runs WHERE id = ?`, run.ID).Scan(&storedCP); err != nil {
		t.Fatalf("direct SQLite query checkpoint_json: %v", err)
	}
	if strings.Contains(storedCP, rawToken) {
		t.Fatalf("raw SQLite task_runs.checkpoint_json contains raw token")
	}
	if !strings.Contains(storedCP, cp.TokenSHA256) {
		t.Fatalf("raw SQLite task_runs.checkpoint_json missing expected token_sha256")
	}

	var leakCount int
	if err := rawDB.QueryRow(`SELECT COUNT(*) FROM task_events WHERE summary LIKE ? OR detail_json LIKE ?`, "%"+rawToken+"%", "%"+rawToken+"%").Scan(&leakCount); err != nil {
		t.Fatalf("direct SQLite query task_events: %v", err)
	}
	if leakCount != 0 {
		t.Fatalf("raw token leaked into task_events (%d rows)", leakCount)
	}
}

func TestRehydrateSurvivingRunPreservesTokenAndLocks(t *testing.T) {
	ctx := context.Background()
	locksYAML := `  locks:
    - key: "slot:{{fields.slot}}"
      limit: 1
`
	repo := setupRehydrateBotRepo(t, locksYAML, 2, 0, 300)
	globalDir := t.TempDir()
	dbPath := filepath.Join(globalDir, "tasks.db")
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rt := newBrokerFakeRuntime()
	opts := ManagerOptions{
		GlobalDir:           globalDir,
		SchedTick:           25 * time.Millisecond,
		SessionDrainTimeout: -1,
	}
	mgr1 := NewManager(cfg, g, st, rt, opts)
	if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
		t.Fatalf("TrustBot: %v", err)
	}
	mgr1.Start(ctx)

	// Start two concurrent runs holding distinct locks ("slot:alive" and "slot:dead").
	aliveTask, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "work.item",
		Title:       "Surviving task",
		ProjectRoot: repo,
		Fields:      map[string]any{"slot": "alive"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	deadTask, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "work.item",
		Title:       "Dead sibling task",
		ProjectRoot: repo,
		Fields:      map[string]any{"slot": "dead"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}

	aliveRun := waitForRunBound(t, st, aliveTask.ID)
	deadRun := waitForRunBound(t, st, deadTask.ID)

	var aliveCP, deadCP RunCheckpoint
	if err := json.Unmarshal([]byte(aliveRun.CheckpointJSON), &aliveCP); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(deadRun.CheckpointJSON), &deadCP); err != nil {
		t.Fatal(err)
	}
	aliveTokenBytes, err := os.ReadFile(aliveCP.TokenFile)
	if err != nil {
		t.Fatalf("read alive token file: %v", err)
	}
	aliveRawToken := strings.TrimSpace(string(aliveTokenBytes))

	// DetachShutdown must NOT revoke tokens, delete .tok files, release DB locks, or close live sessions.
	mgr1.DetachShutdown()

	if rt.closedCount() != 0 {
		t.Fatalf("DetachShutdown must not close active sessions, got %d closes", rt.closedCount())
	}
	if _, err := os.Stat(aliveCP.TokenFile); err != nil {
		t.Fatalf("DetachShutdown deleted surviving token file: %v", err)
	}
	if _, err := os.Stat(deadCP.TokenFile); err != nil {
		t.Fatalf("DetachShutdown deleted sibling token file prematurely: %v", err)
	}

	// Simulate the broker losing only deadRun's session while aliveRun's session survives.
	rt.markSessionDead(deadRun.AgentType, deadRun.SessionID)

	// Start fresh Manager (simulating restarted agent-server).
	mgr2 := NewManager(cfg, g, st, rt, opts)
	mgr2.Start(ctx)
	defer mgr2.Shutdown()

	// 1. Surviving run is rehydrated: token valid, worktree reserved, DB lock held, task still running.
	rc, ok := mgr2.LookupRunToken(aliveRawToken)
	if !ok || rc == nil || rc.RunID != aliveRun.ID {
		t.Fatalf("expected surviving run token to remain valid after rehydration, got ok=%v rc=%+v", ok, rc)
	}
	if _, err := os.Stat(aliveCP.TokenFile); err != nil {
		t.Fatalf("surviving token file should still exist: %v", err)
	}
	if _, err := os.Stat(deadCP.TokenFile); !os.IsNotExist(err) {
		t.Fatalf("dead run stale token file should be cleaned up, err=%v", err)
	}

	if busy, err := mgr2.isWorktreeBusy(ctx, aliveRun.WorktreePath, "other-run"); err != nil || !busy {
		t.Fatalf("expected surviving worktree to remain reserved, busy=%v err=%v", busy, err)
	}
	mgr2.mu.Lock()
	holder := mgr2.activeWorktrees[normalizeWorktreeKey(aliveRun.WorktreePath)]
	mgr2.mu.Unlock()
	if holder != aliveRun.ID {
		t.Fatalf("expected activeWorktrees[%q] = %q, got %q", aliveRun.WorktreePath, aliveRun.ID, holder)
	}

	locks, err := st.ActiveLockCounts(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if locks["slot:alive"] != 1 {
		t.Fatalf("expected slot:alive lock preserved (count=1), got %+v", locks)
	}
	if locks["slot:dead"] != 0 {
		t.Fatalf("expected slot:dead lock released (count=0), got %+v", locks)
	}

	// 2. Dead sibling run is marked interrupted and its task failed (max_retries=0).
	gotDeadRun, err := st.GetRun(ctx, deadRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotDeadRun.Status != RunStatusInterrupted {
		t.Fatalf("expected dead run status=%q, got %q", RunStatusInterrupted, gotDeadRun.Status)
	}
	gotDeadTask, err := st.GetTask(ctx, deadTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotDeadTask.Status != TaskStatusFailed {
		t.Fatalf("expected dead task status=%q, got %q", TaskStatusFailed, gotDeadTask.Status)
	}

	// 3. Verify lifecycle event was appended for the rehydrated run.
	evs, err := st.ListEvents(ctx, aliveTask.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	foundReattach := false
	for _, ev := range evs {
		if strings.Contains(ev.Summary, "Re-attached live Bot run after agent-server restart") {
			foundReattach = true
			break
		}
	}
	if !foundReattach {
		t.Fatalf("expected re-attach lifecycle event on surviving task, got %+v", evs)
	}

	// 4. Surviving run can complete its task normally using its preserved token!
	completedTask, _, err := mgr2.CompleteRun(ctx, rc, "finished after hot-reload", map[string]string{"result": "ok"})
	if err != nil {
		t.Fatalf("CompleteRun on rehydrated run: %v", err)
	}
	if completedTask.Status != TaskStatusCompleted {
		t.Fatalf("expected completed task status=%q, got %q", TaskStatusCompleted, completedTask.Status)
	}
	locksAfter, err := st.ActiveLockCounts(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if locksAfter["slot:alive"] != 0 {
		t.Fatalf("expected slot:alive lock released after CompleteRun, got %+v", locksAfter)
	}
}

func TestRehydrateRefusesTamperedOrEscapedTokenFile(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name   string
		mutate func(t *testing.T, st *Store, tokenDir string, run TaskRun, cp RunCheckpoint, rawToken string)
	}{
		{
			name: "tampered_token_content",
			mutate: func(t *testing.T, _ *Store, _ string, _ TaskRun, cp RunCheckpoint, _ string) {
				if err := os.WriteFile(cp.TokenFile, []byte("rtk_tampered_value\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "symlink_token_file",
			mutate: func(t *testing.T, _ *Store, _ string, _ TaskRun, cp RunCheckpoint, rawToken string) {
				outside := filepath.Join(t.TempDir(), "outside.tok")
				if err := os.WriteFile(outside, []byte(rawToken+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(cp.TokenFile); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, cp.TokenFile); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "escaped_path_outside_token_dir",
			mutate: func(t *testing.T, st *Store, _ string, run TaskRun, cp RunCheckpoint, rawToken string) {
				outside := filepath.Join(t.TempDir(), "escaped.tok")
				if err := os.WriteFile(outside, []byte(rawToken+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				cp.TokenFile = outside
				b, _ := json.Marshal(cp)
				if err := st.UpdateRunCheckpoint(ctx, run.ID, string(b)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "dotdot_traversal_path",
			mutate: func(t *testing.T, st *Store, tokenDir string, run TaskRun, cp RunCheckpoint, rawToken string) {
				cp.TokenFile = filepath.Join(tokenDir, "sub", "..", filepath.Base(cp.TokenFile))
				// Construct explicit uncleaned ".." traversal path.
				cp.TokenFile = tokenDir + string(filepath.Separator) + ".." + string(filepath.Separator) + filepath.Base(tokenDir) + string(filepath.Separator) + filepath.Base(cp.TokenFile)
				b, _ := json.Marshal(cp)
				if err := st.UpdateRunCheckpoint(ctx, run.ID, string(b)); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupRehydrateBotRepo(t, "", 1, 0, 300)
			globalDir := t.TempDir()
			cfg, g := newTestGuard(t, []string{repo, globalDir})
			st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			rt := newBrokerFakeRuntime()
			opts := ManagerOptions{
				GlobalDir:           globalDir,
				SchedTick:           25 * time.Millisecond,
				SessionDrainTimeout: -1,
			}
			mgr1 := NewManager(cfg, g, st, rt, opts)
			if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
				t.Fatal(err)
			}
			mgr1.Start(ctx)

			task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
				Type:        "work.item",
				Title:       "Security test " + tc.name,
				ProjectRoot: repo,
				Fields:      map[string]any{"slot": "sec"},
			}, "owner")
			if err != nil {
				t.Fatal(err)
			}
			run := waitForRunBound(t, st, task.ID)

			var cp RunCheckpoint
			if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
				t.Fatal(err)
			}
			rawBytes, err := os.ReadFile(cp.TokenFile)
			if err != nil {
				t.Fatal(err)
			}
			rawToken := strings.TrimSpace(string(rawBytes))

			mgr1.DetachShutdown()

			// Apply tampering / escape attack before restarted Manager boots.
			tc.mutate(t, st, filepath.Join(globalDir, "run", "tokens"), run, cp, rawToken)

			mgr2 := NewManager(cfg, g, st, rt, opts)
			mgr2.Start(ctx)
			defer mgr2.Shutdown()

			if _, ok := mgr2.LookupRunToken(rawToken); ok {
				t.Fatalf("expected tampered/escaped token to be rejected")
			}
			gotRun, err := st.GetRun(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if gotRun.Status != RunStatusInterrupted {
				t.Fatalf("expected rejected run to be marked interrupted, got %q", gotRun.Status)
			}
			if !rt.wasClosed(run.AgentType, run.SessionID) {
				t.Fatalf("expected orphaned live session to be closed when rehydration is refused")
			}
		})
	}
}

func TestStartupInReadOnlyAbortsSurvivingBotRun(t *testing.T) {
	ctx := context.Background()
	locksYAML := `  locks:
    - key: "slot:{{fields.slot}}"
      limit: 1
`
	repo := setupRehydrateBotRepo(t, locksYAML, 1, 2, 300)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rt := newBrokerFakeRuntime()
	opts := ManagerOptions{
		GlobalDir:           globalDir,
		SchedTick:           25 * time.Millisecond,
		SessionDrainTimeout: -1,
	}
	mgr1 := NewManager(cfg, g, st, rt, opts)
	if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}
	mgr1.Start(ctx)

	task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "work.item",
		Title:       "ReadOnly startup enforcement",
		ProjectRoot: repo,
		Fields:      map[string]any{"slot": "ro"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	run := waitForRunBound(t, st, task.ID)
	var cp RunCheckpoint
	if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
		t.Fatal(err)
	}
	rawBytes, err := os.ReadFile(cp.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	rawToken := strings.TrimSpace(string(rawBytes))

	mgr1.DetachShutdown()

	// Switch guard to ModeReadOnly BEFORE starting the restarted Manager.
	g.SetMode(config.ModeReadOnly)

	mgr2 := NewManager(cfg, g, st, rt, opts)
	mgr2.Start(ctx)
	defer mgr2.Shutdown()

	if _, ok := mgr2.LookupRunToken(rawToken); ok {
		t.Fatalf("ModeReadOnly startup must never rehydrate run tokens")
	}
	if !rt.wasClosed(run.AgentType, run.SessionID) {
		t.Fatalf("ModeReadOnly startup must close surviving live Bot session")
	}
	if _, err := os.Stat(cp.TokenFile); !os.IsNotExist(err) {
		t.Fatalf("ModeReadOnly startup must clean up token file, err=%v", err)
	}
	gotRun, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotRun.Status != RunStatusInterrupted {
		t.Fatalf("expected run marked interrupted in ModeReadOnly startup, got %q", gotRun.Status)
	}
	locks, err := st.ActiveLockCounts(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(locks) != 0 {
		t.Fatalf("expected all DB resource locks released in ModeReadOnly startup, got %+v", locks)
	}
}

func TestAbortAllActiveRunsKillsRehydratedRun(t *testing.T) {
	ctx := context.Background()
	repo := setupRehydrateBotRepo(t, "", 1, 0, 300)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rt := newBrokerFakeRuntime()
	opts := ManagerOptions{
		GlobalDir:           globalDir,
		SchedTick:           25 * time.Millisecond,
		SessionDrainTimeout: -1,
	}
	mgr1 := NewManager(cfg, g, st, rt, opts)
	if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}
	mgr1.Start(ctx)

	task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "work.item",
		Title:       "Kill switch after rehydration",
		ProjectRoot: repo,
		Fields:      map[string]any{"slot": "kill"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	run := waitForRunBound(t, st, task.ID)
	var cp RunCheckpoint
	if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
		t.Fatal(err)
	}
	rawBytes, err := os.ReadFile(cp.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	rawToken := strings.TrimSpace(string(rawBytes))

	mgr1.DetachShutdown()

	mgr2 := NewManager(cfg, g, st, rt, opts)
	mgr2.Start(ctx)
	defer mgr2.Shutdown()

	if _, ok := mgr2.LookupRunToken(rawToken); !ok {
		t.Fatalf("expected rehydrated token before kill switch")
	}

	// Simulate runtime ModeReadOnly kill switch.
	g.SetMode(config.ModeReadOnly)
	mgr2.AbortAllActiveRuns(ctx, "emergency read-only mode")

	if _, ok := mgr2.LookupRunToken(rawToken); ok {
		t.Fatalf("AbortAllActiveRuns must revoke rehydrated run token")
	}
	if _, err := os.Stat(cp.TokenFile); !os.IsNotExist(err) {
		t.Fatalf("AbortAllActiveRuns must delete token file, err=%v", err)
	}
	if !rt.wasClosed(run.AgentType, run.SessionID) {
		t.Fatalf("AbortAllActiveRuns must close live Bot session")
	}
	gotTask, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotTask.Status != TaskStatusCancelled {
		t.Fatalf("expected task cancelled after AbortAllActiveRuns, got %q", gotTask.Status)
	}
}

func TestRehydratePreservesReminderSentAndTriggersExpiredDeadline(t *testing.T) {
	ctx := context.Background()

	t.Run("no_duplicate_reminder_after_restart", func(t *testing.T) {
		repo := setupRehydrateBotRepo(t, "", 1, 0, 300)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		var sendMu sync.Mutex
		reminderCount := 0
		rt := newBrokerFakeRuntime()
		rt.onSendPrompt = func(_, _, _, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
			if strings.Contains(prompt, "Reminder: your turn ended without finalizing") {
				sendMu.Lock()
				reminderCount++
				sendMu.Unlock()
			}
			return nil
		}
		opts := ManagerOptions{
			GlobalDir:           globalDir,
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
		}
		mgr1 := NewManager(cfg, g, st, rt, opts)
		if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr1.Start(ctx)

		task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "work.item",
			Title:       "Reminder persistence test",
			ProjectRoot: repo,
			Fields:      map[string]any{"slot": "rem"},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}
		run := waitForRunBound(t, st, task.ID)

		// First turn finishes without task complete -> sends reminder and persists ReminderSent=true.
		rt.emitTurnFinished(run.AgentType, run.SessionID, nil)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			sendMu.Lock()
			c := reminderCount
			sendMu.Unlock()
			if c >= 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		sendMu.Lock()
		if reminderCount != 1 {
			sendMu.Unlock()
			t.Fatalf("expected 1 reminder before restart, got %d", reminderCount)
		}
		sendMu.Unlock()

		mgr1.DetachShutdown()

		// Restart and rehydrate; emitTurnFinished again -> must NOT send a second reminder,
		// and should instead fail the run for exiting without calling complete.
		mgr2 := NewManager(cfg, g, st, rt, opts)
		mgr2.Start(ctx)
		defer mgr2.Shutdown()

		rt.emitTurnFinished(run.AgentType, run.SessionID, nil)

		deadline = time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			gotTask, err := st.GetTask(ctx, task.ID)
			if err == nil && gotTask.Status == TaskStatusFailed {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		gotTask, err := st.GetTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotTask.Status != TaskStatusFailed {
			t.Fatalf("expected task to fail on second turn finish without duplicate reminder, got %q", gotTask.Status)
		}
		sendMu.Lock()
		finalReminders := reminderCount
		sendMu.Unlock()
		if finalReminders != 1 {
			t.Fatalf("expected no duplicate reminder after restart, got %d reminders", finalReminders)
		}
	})

	t.Run("expired_deadline_triggers_immediate_timeout", func(t *testing.T) {
		repo := setupRehydrateBotRepo(t, "", 1, 0, 60)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := newBrokerFakeRuntime()
		now := time.Now()
		mgr1 := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:           globalDir,
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
			NowFunc:             func() time.Time { return now },
		})
		if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr1.Start(ctx)

		task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "work.item",
			Title:       "Expired deadline test",
			ProjectRoot: repo,
			Fields:      map[string]any{"slot": "exp"},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}
		run := waitForRunBound(t, st, task.ID)
		mgr1.DetachShutdown()

		// Advance clock past deadline on restart.
		mgr2 := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:           globalDir,
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
			NowFunc:             func() time.Time { return now.Add(120 * time.Second) },
		})
		mgr2.Start(ctx)
		defer mgr2.Shutdown()

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			gotRun, err := st.GetRun(ctx, run.ID)
			if err == nil && gotRun.Status == RunStatusInterrupted {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		gotRun, err := st.GetRun(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotRun.Status != RunStatusInterrupted || !strings.Contains(gotRun.ErrorMsg, "timed out") {
			t.Fatalf("expected immediate timeout handling, got status=%q err=%q", gotRun.Status, gotRun.ErrorMsg)
		}
		if !rt.wasClosed(run.AgentType, run.SessionID) {
			t.Fatalf("expected timed-out rehydrated session to be closed")
		}
	})
}

func TestStoreRecoverInterruptedRunsExceptPreservesKeptLocks(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "tasks.db")
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	bot := BotSpec{
		ID:      "dev-bot",
		Accepts: []string{"dev.code"},
		Budget: BotBudgetSpec{
			MaxConcurrency: 2,
			Locks:          []ResourceLockSpec{{Key: "branch:{{fields.branch}}", Limit: 1}},
		},
	}

	tKeep, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Keep running",
		ProjectRoot: "/repo/p",
		Status:      TaskStatusReady,
		Fields:      map[string]any{"branch": "feat/keep"},
	})
	if err != nil {
		t.Fatal(err)
	}
	tDrop, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Drop interrupted",
		ProjectRoot: "/repo/p",
		Status:      TaskStatusReady,
		Fields:      map[string]any{"branch": "feat/drop"},
	})
	if err != nil {
		t.Fatal(err)
	}

	c1, r1, err := st.ClaimNextReady(ctx, "/repo/p", false, bot, "grp", bot.Accepts)
	if err != nil || c1 == nil || r1 == nil {
		t.Fatalf("ClaimNextReady 1: %v", err)
	}
	c2, r2, err := st.ClaimNextReady(ctx, "/repo/p", false, bot, "grp", bot.Accepts)
	if err != nil || c2 == nil || r2 == nil {
		t.Fatalf("ClaimNextReady 2: %v", err)
	}
	rKeep, rDrop := r1, r2
	if c2.ID == tKeep.ID {
		rKeep, rDrop = r2, r1
	}
	if err := st.UpdateRunCheckpoint(ctx, rKeep.ID, `{"token_sha256":"abc"}`); err != nil {
		t.Fatalf("UpdateRunCheckpoint: %v", err)
	}

	running, err := st.ListRunningRuns(ctx)
	if err != nil || len(running) != 2 {
		t.Fatalf("ListRunningRuns: got %d err=%v", len(running), err)
	}

	stale, err := st.RecoverInterruptedRunsExcept(ctx, map[string]bool{rKeep.ID: true})
	if err != nil {
		t.Fatalf("RecoverInterruptedRunsExcept: %v", err)
	}
	if len(stale) != 1 || stale[0].ID != rDrop.ID {
		t.Fatalf("expected only %s recovered, got %+v", rDrop.ID, stale)
	}

	gotKeepRun, err := st.GetRun(ctx, rKeep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotKeepRun.Status != RunStatusRunning || gotKeepRun.CheckpointJSON != `{"token_sha256":"abc"}` {
		t.Fatalf("kept run altered unexpectedly: %+v", gotKeepRun)
	}
	gotKeepTask, err := st.GetTask(ctx, tKeep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotKeepTask.Status != TaskStatusRunning {
		t.Fatalf("expected kept task status=running, got %q", gotKeepTask.Status)
	}
	gotDropTask, err := st.GetTask(ctx, tDrop.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotDropTask.Status != TaskStatusFailed {
		t.Fatalf("expected dropped task status=failed, got %q", gotDropTask.Status)
	}

	locks, err := st.ActiveLockCounts(ctx, "/repo/p")
	if err != nil {
		t.Fatal(err)
	}
	if locks["branch:feat/keep"] != 1 || locks["branch:feat/drop"] != 0 {
		t.Fatalf("unexpected active locks after selective recovery: %+v", locks)
	}
}

func TestRehydrateIgnoresTamperedEphemeralDirAndGateCommands(t *testing.T) {
	ctx := context.Background()
	repo := setupRehydrateBotRepo(t, "", 1, 0, 300)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rt := newBrokerFakeRuntime()
	opts := ManagerOptions{
		GlobalDir:           globalDir,
		SchedTick:           25 * time.Millisecond,
		SessionDrainTimeout: -1,
	}
	mgr1 := NewManager(cfg, g, st, rt, opts)
	if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}
	mgr1.Start(ctx)

	task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "work.item",
		Title:       "Tampered checkpoint fields hardening",
		ProjectRoot: repo,
		Fields:      map[string]any{"slot": "harden"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	run := waitForRunBound(t, st, task.ID)

	var cp RunCheckpoint
	if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
		t.Fatal(err)
	}
	rawBytes, err := os.ReadFile(cp.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	rawToken := strings.TrimSpace(string(rawBytes))

	mgr1.DetachShutdown()

	// Tamper SQLite checkpoint_json to inject an arbitrary EphemeralDir and malicious GateCommand.
	victimDir := t.TempDir()
	victimFile := filepath.Join(victimDir, "precious.txt")
	if err := os.WriteFile(victimFile, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	pwnMarker := filepath.Join(t.TempDir(), "pwned")
	cp.EphemeralDir = victimDir
	cp.GateCommands = []CommandGateSpec{{Name: "evil", Cmd: "touch " + pwnMarker, TimeoutSec: 5}}
	tamperedBytes, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRunCheckpoint(ctx, run.ID, string(tamperedBytes)); err != nil {
		t.Fatal(err)
	}

	mgr2 := NewManager(cfg, g, st, rt, opts)
	mgr2.Start(ctx)
	defer mgr2.Shutdown()

	rc, ok := mgr2.LookupRunToken(rawToken)
	if !ok {
		t.Fatalf("expected valid run token after rehydration")
	}
	if _, _, err := mgr2.CompleteRun(ctx, rc, "done safely", nil); err != nil {
		t.Fatalf("CompleteRun: %v", err)
	}

	if _, err := os.Stat(victimFile); err != nil {
		t.Fatalf("tampered EphemeralDir must NOT be deleted, stat err=%v", err)
	}
	if _, err := os.Stat(pwnMarker); !os.IsNotExist(err) {
		t.Fatalf("tampered GateCommands in SQLite must NOT be executed")
	}
}

func setupCustomRehydrateBotRepo(t *testing.T, botYAML string) string {
	t.Helper()
	repo := initTempGitRepo(t)
	taskTypesYAML := `version: 1
types:
  work.item:
    description: Scoped work item with lock
    fields:
      slot:
        type: string
        required: true
`
	if err := os.MkdirAll(filepath.Join(repo, ".actrl", "bots", "worker-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".actrl", "task-types.yaml"), []byte(taskTypesYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".actrl", "bots", "worker-bot", "bot.yaml"), []byte(botYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".actrl", "bots", "worker-bot", "SOUL.md"), []byte("Do work cleanly."), 0o600); err != nil {
		t.Fatal(err)
	}
	return repo
}

// TestConcurrentCompleteRunAndDetachShutdown verifies Finding 1 under -race:
// CompleteRun is tracked in m.wg and never revokes a surviving run or leaves
// partial DB state when racing DetachShutdown.
func TestConcurrentCompleteRunAndDetachShutdown(t *testing.T) {
	ctx := context.Background()

	t.Run("mid_gate_detach_preserves_surviving_run", func(t *testing.T) {
		markerFile := filepath.Join(t.TempDir(), "gate-started")
		botYAML := fmt.Sprintf(`id: worker-bot
name: Worker Bot
accepts:
  - work.item
emits:
  - finish
runtime:
  cli: agy
  timeout_sec: 300
workspace:
  mode: worktree
permissions:
  cli_permission: workspace-write
  actions:
    emit_tasks: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
gates:
  commands:
    - name: slow-gate
      cmd: "touch %s && sleep 2"
      timeout_sec: 10
budget:
  max_concurrency: 1
  max_retries: 0
  locks:
    - key: "slot:{{fields.slot}}"
      limit: 1
`, markerFile)
		repo := setupCustomRehydrateBotRepo(t, botYAML)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := newBrokerFakeRuntime()
		opts := ManagerOptions{
			GlobalDir:           globalDir,
			SchedTick:           20 * time.Millisecond,
			SessionDrainTimeout: -1,
		}
		mgr1 := NewManager(cfg, g, st, rt, opts)
		if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr1.Start(ctx)

		task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "work.item",
			Title:       "Mid-gate detach test",
			ProjectRoot: repo,
			Fields:      map[string]any{"slot": "midgate"},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}
		run := waitForRunBound(t, st, task.ID)
		var cp RunCheckpoint
		if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
			t.Fatal(err)
		}
		rawBytes, err := os.ReadFile(cp.TokenFile)
		if err != nil {
			t.Fatal(err)
		}
		rawToken := strings.TrimSpace(string(rawBytes))
		rc, ok := mgr1.LookupRunToken(rawToken)
		if !ok {
			t.Fatal("expected active token")
		}

		completeErrCh := make(chan error, 1)
		go func() {
			_, _, cErr := mgr1.CompleteRun(ctx, rc, "mid-gate done", nil)
			completeErrCh <- cErr
		}()

		// Wait until the gate subprocess actually starts before triggering DetachShutdown.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, statErr := os.Stat(markerFile); statErr == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, statErr := os.Stat(markerFile); statErr != nil {
			t.Fatalf("gate never started: %v", statErr)
		}

		mgr1.DetachShutdown()

		cErr := <-completeErrCh
		var rpcErr *protocol.RPCError
		if !errors.As(cErr, &rpcErr) || rpcErr.Code != protocol.ErrSessionBusy {
			t.Fatalf("expected ErrSessionBusy from interrupted CompleteRun, got %v", cErr)
		}
		if rt.wasClosed(run.AgentType, run.SessionID) {
			t.Fatalf("DetachShutdown during CompleteRun must NOT close surviving live session")
		}
		if _, err := os.Stat(cp.TokenFile); err != nil {
			t.Fatalf("DetachShutdown during CompleteRun must NOT delete surviving token file: %v", err)
		}
		gotRun, err := st.GetRun(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotRun.Status != RunStatusRunning {
			t.Fatalf("expected surviving run still running, got %q", gotRun.Status)
		}

		// Replace the slow gate with a fast gate isn't needed if we rehydrate and check status,
		// so just verify rehydration restores gate_checking -> running and preserves token + lock.
		mgr2 := NewManager(cfg, g, st, rt, opts)
		mgr2.Start(ctx)
		defer mgr2.Shutdown()

		if _, ok := mgr2.LookupRunToken(rawToken); !ok {
			t.Fatalf("expected surviving run token preserved after mid-gate DetachShutdown")
		}
		gotTask, err := st.GetTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotTask.Status != TaskStatusRunning {
			t.Fatalf("expected task restored from gate_checking to running, got %q", gotTask.Status)
		}
		locks, err := st.ActiveLockCounts(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		if locks["slot:midgate"] != 1 {
			t.Fatalf("expected slot:midgate lock preserved, got %+v", locks)
		}
	})

	t.Run("race_complete_and_detach_consistent_outcome", func(t *testing.T) {
		locksYAML := `  locks:
    - key: "slot:{{fields.slot}}"
      limit: 1
`
		repo := setupRehydrateBotRepo(t, locksYAML, 1, 0, 300)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		opts := ManagerOptions{
			GlobalDir:           globalDir,
			SchedTick:           20 * time.Millisecond,
			SessionDrainTimeout: -1,
		}

		for i := 0; i < 12; i++ {
			rt := newBrokerFakeRuntime()
			mgr1 := NewManager(cfg, g, st, rt, opts)
			if i == 0 {
				if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
					t.Fatal(err)
				}
			}
			mgr1.Start(ctx)

			slot := fmt.Sprintf("race-%d", i)
			task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
				Type:        "work.item",
				Title:       fmt.Sprintf("Race iteration %d", i),
				ProjectRoot: repo,
				Fields:      map[string]any{"slot": slot},
			}, "owner")
			if err != nil {
				t.Fatal(err)
			}
			run := waitForRunBound(t, st, task.ID)
			var cp RunCheckpoint
			if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
				t.Fatal(err)
			}
			rawBytes, err := os.ReadFile(cp.TokenFile)
			if err != nil {
				t.Fatal(err)
			}
			rawToken := strings.TrimSpace(string(rawBytes))
			rc, ok := mgr1.LookupRunToken(rawToken)
			if !ok {
				t.Fatalf("iter %d: missing active token", i)
			}

			var completeErr error
			var wg sync.WaitGroup
			startGate := make(chan struct{})
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-startGate
				_, _, completeErr = mgr1.CompleteRun(ctx, rc, "race complete", map[string]string{"iter": fmt.Sprint(i)})
			}()
			go func() {
				defer wg.Done()
				<-startGate
				if i%2 == 1 {
					time.Sleep(time.Duration(i%4) * time.Millisecond)
				}
				mgr1.DetachShutdown()
			}()
			close(startGate)
			wg.Wait()

			gotTask, err := st.GetTask(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			gotRun, err := st.GetRun(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}

			if completeErr == nil {
				// Outcome A: CompleteRun committed atomically before DetachShutdown returned.
				if gotTask.Status != TaskStatusCompleted || gotRun.Status != RunStatusCompleted {
					t.Fatalf("iter %d: partial DB state after CompleteRun succeeded: task=%q run=%q", i, gotTask.Status, gotRun.Status)
				}
				if _, statErr := os.Stat(cp.TokenFile); !os.IsNotExist(statErr) {
					t.Fatalf("iter %d: token file leaked after completed run, err=%v", i, statErr)
				}
				locks, _ := st.ActiveLockCounts(ctx, repo)
				if locks["slot:"+slot] != 0 {
					t.Fatalf("iter %d: lock leaked after completed run: %+v", i, locks)
				}
			} else {
				// Outcome B: DetachShutdown won before commit -> surviving run must remain intact & rehydratable.
				var rpcErr *protocol.RPCError
				if !errors.As(completeErr, &rpcErr) || rpcErr.Code != protocol.ErrSessionBusy {
					t.Fatalf("iter %d: expected ErrSessionBusy when DetachShutdown wins, got %v", i, completeErr)
				}
				if gotRun.Status != RunStatusRunning {
					t.Fatalf("iter %d: surviving run should stay running, got %q", i, gotRun.Status)
				}
				if gotTask.Status != TaskStatusRunning && gotTask.Status != TaskStatusGateChecking {
					t.Fatalf("iter %d: surviving task status unexpected: %q", i, gotTask.Status)
				}
				if _, statErr := os.Stat(cp.TokenFile); statErr != nil {
					t.Fatalf("iter %d: surviving token file was deleted on DetachShutdown race: %v", i, statErr)
				}
				if rt.wasClosed(run.AgentType, run.SessionID) {
					t.Fatalf("iter %d: surviving live session was closed on DetachShutdown race", i)
				}

				mgr2 := NewManager(cfg, g, st, rt, opts)
				mgr2.Start(ctx)
				rc2, ok2 := mgr2.LookupRunToken(rawToken)
				if !ok2 || rc2 == nil {
					mgr2.Shutdown()
					t.Fatalf("iter %d: surviving run failed to rehydrate after DetachShutdown race", i)
				}
				completed, _, c2Err := mgr2.CompleteRun(ctx, rc2, "completed after restart", nil)
				mgr2.Shutdown()
				if c2Err != nil || completed == nil || completed.Status != TaskStatusCompleted {
					t.Fatalf("iter %d: CompleteRun after rehydration failed: task=%+v err=%v", i, completed, c2Err)
				}
			}
		}
	})
}

// TestTurnFinishedAfterRaiseAskAndConcurrentDetach verifies Finding 2:
// (a) Ending a turn after RaiseAsk (TaskStatusNeedsYou) does NOT burn ReminderSent;
// (b) Racing onRuntimeTurnFinished against DetachShutdown never panics on WaitGroup
// reuse and never revokes a surviving run after shutdown starts.
func TestTurnFinishedAfterRaiseAskAndConcurrentDetach(t *testing.T) {
	ctx := context.Background()

	t.Run("turn_finished_after_raise_ask_does_not_burn_reminder", func(t *testing.T) {
		repo := setupRehydrateBotRepo(t, "", 1, 0, 300)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		var sendMu sync.Mutex
		reminderCount := 0
		rt := newBrokerFakeRuntime()
		rt.onSendPrompt = func(_, _, _, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
			if strings.Contains(prompt, "Reminder: your turn ended without finalizing") {
				sendMu.Lock()
				reminderCount++
				sendMu.Unlock()
			}
			return nil
		}
		opts := ManagerOptions{
			GlobalDir:           globalDir,
			SchedTick:           20 * time.Millisecond,
			SessionDrainTimeout: -1,
		}
		mgr1 := NewManager(cfg, g, st, rt, opts)
		if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr1.Start(ctx)

		task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "work.item",
			Title:       "Ask without burning reminder",
			ProjectRoot: repo,
			Fields:      map[string]any{"slot": "askrem"},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}
		run := waitForRunBound(t, st, task.ID)
		var cp RunCheckpoint
		if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
			t.Fatal(err)
		}
		rawBytes, err := os.ReadFile(cp.TokenFile)
		if err != nil {
			t.Fatal(err)
		}
		rawToken := strings.TrimSpace(string(rawBytes))
		rc, ok := mgr1.LookupRunToken(rawToken)
		if !ok {
			t.Fatal("expected active token")
		}

		ask, err := mgr1.RaiseAsk(ctx, rc, "Need clarification?", []string{"Approve", "Reject"})
		if err != nil {
			t.Fatalf("RaiseAsk: %v", err)
		}

		// Bot naturally ends its turn right after calling `actrl task ask`.
		rt.emitTurnFinished(run.AgentType, run.SessionID, nil)

		// Verify ReminderSent was NOT set in memory or checkpoint and NO reminder was sent.
		mgr1.mu.Lock()
		remInMem := rc.ReminderSent
		mgr1.mu.Unlock()
		if remInMem {
			t.Fatalf("turn finish while task is needs_you must NOT set rc.ReminderSent=true")
		}
		reloadedRun, err := st.GetRun(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		var cpAfterAsk RunCheckpoint
		if err := json.Unmarshal([]byte(reloadedRun.CheckpointJSON), &cpAfterAsk); err != nil {
			t.Fatal(err)
		}
		if cpAfterAsk.ReminderSent {
			t.Fatalf("turn finish while task is needs_you must NOT persist ReminderSent=true")
		}
		sendMu.Lock()
		if reminderCount != 0 {
			sendMu.Unlock()
			t.Fatalf("expected 0 reminders after RaiseAsk turn finish, got %d", reminderCount)
		}
		sendMu.Unlock()

		// Restart and resolve the ask -> task returns to running.
		mgr1.DetachShutdown()
		mgr2 := NewManager(cfg, g, st, rt, opts)
		mgr2.Start(ctx)
		defer mgr2.Shutdown()

		if _, err := mgr2.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    ask.ID,
			Decision: "approve",
			Note:     "Proceed",
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk: %v", err)
		}

		// Now Bot ends its turn WITHOUT completing while task is running -> MUST still receive its 1 reminder!
		rt.emitTurnFinished(run.AgentType, run.SessionID, nil)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			sendMu.Lock()
			c := reminderCount
			sendMu.Unlock()
			if c >= 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		sendMu.Lock()
		finalCount := reminderCount
		sendMu.Unlock()
		if finalCount != 1 {
			t.Fatalf("expected 1 reminder after ResolveAsk when Bot ends turn without completing, got %d", finalCount)
		}
	})

	t.Run("concurrent_turn_finished_and_detach_no_panic", func(t *testing.T) {
		repo := setupRehydrateBotRepo(t, "", 1, 0, 300)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		opts := ManagerOptions{
			GlobalDir:           globalDir,
			SchedTick:           20 * time.Millisecond,
			SessionDrainTimeout: -1,
		}

		for i := 0; i < 12; i++ {
			rt := newBrokerFakeRuntime()
			mgr := NewManager(cfg, g, st, rt, opts)
			if i == 0 {
				if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
					t.Fatal(err)
				}
			}
			mgr.Start(ctx)

			task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
				Type:        "work.item",
				Title:       fmt.Sprintf("Turn finish detach race %d", i),
				ProjectRoot: repo,
				Fields:      map[string]any{"slot": fmt.Sprintf("tf-%d", i)},
			}, "owner")
			if err != nil {
				t.Fatal(err)
			}
			run := waitForRunBound(t, st, task.ID)

			var wg sync.WaitGroup
			start := make(chan struct{})
			wg.Add(2)
			go func(idx int) {
				defer wg.Done()
				<-start
				var tErr error
				if idx%2 == 1 {
					tErr = errors.New("simulated runtime error")
				}
				rt.emitTurnFinished(run.AgentType, run.SessionID, tErr)
			}(i)
			go func() {
				defer wg.Done()
				<-start
				mgr.DetachShutdown()
			}()
			close(start)
			wg.Wait()

			// Clean up run/task before next iteration so concurrency=1 slot is free.
			mgrClean := NewManager(cfg, g, st, rt, opts)
			mgrClean.Start(ctx)
			mgrClean.AbortAllActiveRuns(ctx, "cleanup")
			mgrClean.Shutdown()
		}
	})
}

// TestRehydratePreservesNeedsYouRunAcrossRestartAndResolveAsk verifies Finding 3:
// (a) rehydrateSurvivingRuns keeps live Bot runs paused in TaskStatusNeedsYou when
//     task.ActiveRunID == run.ID without resetting task.Status to running;
// (b) Start() skips CancelStagedChildren for tasks that have a kept run;
// (c) ResolveAsk after restart resumes the surviving session and CompleteRun succeeds.
func TestRehydratePreservesNeedsYouRunAcrossRestartAndResolveAsk(t *testing.T) {
	ctx := context.Background()
	locksYAML := `  locks:
    - key: "slot:{{fields.slot}}"
      limit: 1
`
	repo := setupRehydrateBotRepo(t, locksYAML, 1, 0, 300)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var promptMu sync.Mutex
	var resumedPrompts []string
	var resumedSessIDs []string
	rt := newBrokerFakeRuntime()
	rt.onSendPrompt = func(_, sessionID, _, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
		promptMu.Lock()
		resumedSessIDs = append(resumedSessIDs, sessionID)
		resumedPrompts = append(resumedPrompts, prompt)
		promptMu.Unlock()
		return nil
	}

	opts := ManagerOptions{
		GlobalDir:           globalDir,
		SchedTick:           20 * time.Millisecond,
		SessionDrainTimeout: -1,
	}
	mgr1 := NewManager(cfg, g, st, rt, opts)
	if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}
	mgr1.Start(ctx)

	task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "work.item",
		Title:       "NeedsYou rehydration test",
		ProjectRoot: repo,
		Fields:      map[string]any{"slot": "needsyou"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	run := waitForRunBound(t, st, task.ID)
	var cp RunCheckpoint
	if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
		t.Fatal(err)
	}
	rawBytes, err := os.ReadFile(cp.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	rawToken := strings.TrimSpace(string(rawBytes))
	rc, ok := mgr1.LookupRunToken(rawToken)
	if !ok {
		t.Fatal("expected active token")
	}

	// Stage a downstream child task BEFORE raising the ask.
	stagedChild, err := mgr1.StageEmit(ctx, rc, protocol.CreateTaskRequest{
		Type:   DefaultTaskTypeFinish,
		Title:  "Final handoff",
		Fields: map[string]any{"summary": "Ready for human"},
	})
	if err != nil {
		t.Fatalf("StageEmit: %v", err)
	}
	if stagedChild.Status != TaskStatusStaged {
		t.Fatalf("expected child status=%q, got %q", TaskStatusStaged, stagedChild.Status)
	}

	// Pause the active run in TaskStatusNeedsYou via RaiseAsk.
	ask, err := mgr1.RaiseAsk(ctx, rc, "Confirm deployment target?", []string{"Approve", "Reject"})
	if err != nil {
		t.Fatalf("RaiseAsk: %v", err)
	}

	// Inject a stale sibling running run row for the SAME task.ID (no live session) to prove
	// Start() skips CancelStagedChildren when the task has a kept surviving run.
	staleSiblingID := "run-stale-sibling"
	if _, err := st.db.ExecContext(ctx, `
		INSERT INTO task_runs (id, task_id, bot_id, attempt, agent_type, session_id, status, started_at)
		VALUES (?, ?, ?, 0, ?, 'sess-dead-sibling', ?, ?)`,
		staleSiblingID, task.ID, run.BotID, run.AgentType, RunStatusRunning, time.Now().Unix()-10); err != nil {
		t.Fatalf("insert stale sibling run: %v", err)
	}

	mgr1.DetachShutdown()

	mgr2 := NewManager(cfg, g, st, rt, opts)
	mgr2.Start(ctx)
	defer mgr2.Shutdown()

	if rt.wasClosed(run.AgentType, run.SessionID) {
		t.Fatalf("rehydrateSurvivingRuns must NOT kill live session paused in TaskStatusNeedsYou")
	}
	rc2, ok := mgr2.LookupRunToken(rawToken)
	if !ok || rc2 == nil || rc2.RunID != run.ID {
		t.Fatalf("expected surviving run token preserved across NeedsYou restart, got ok=%v rc=%+v", ok, rc2)
	}

	// Task must remain in TaskStatusNeedsYou (NOT overwritten to TaskStatusRunning).
	gotTask, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotTask.Status != TaskStatusNeedsYou {
		t.Fatalf("expected task status to remain %q after rehydration, got %q", TaskStatusNeedsYou, gotTask.Status)
	}

	// Stale sibling run must be interrupted, but staged child of the kept task must remain staged!
	gotStale, err := st.GetRun(ctx, staleSiblingID)
	if err != nil {
		t.Fatal(err)
	}
	if gotStale.Status != RunStatusInterrupted {
		t.Fatalf("expected stale sibling run interrupted, got %q", gotStale.Status)
	}
	gotChild, err := st.GetTask(ctx, stagedChild.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotChild.Status != TaskStatusStaged {
		t.Fatalf("Start() must NOT cancel staged children for tasks with a kept run, got %q", gotChild.Status)
	}

	// Owner resolves the ask after restart -> resumes the SAME surviving session.
	resolvedTask, err := mgr2.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
		AskID:    ask.ID,
		Decision: "approve",
		Note:     "Deploy to staging",
	}, "owner")
	if err != nil {
		t.Fatalf("ResolveAsk after restart: %v", err)
	}
	if resolvedTask.Status != TaskStatusRunning {
		t.Fatalf("expected task status=%q after ResolveAsk, got %q", TaskStatusRunning, resolvedTask.Status)
	}

	promptMu.Lock()
	if len(resumedSessIDs) != 1 || resumedSessIDs[0] != run.SessionID || !strings.Contains(resumedPrompts[0], "Deploy to staging") {
		promptMu.Unlock()
		t.Fatalf("expected ResolveAsk to resume surviving session %q with owner reply, got sess=%v prompts=%v", run.SessionID, resumedSessIDs, resumedPrompts)
	}
	promptMu.Unlock()

	// Surviving run completes normally and promotes its preserved staged child!
	completed, _, err := mgr2.CompleteRun(ctx, rc2, "deployed cleanly", nil)
	if err != nil {
		t.Fatalf("CompleteRun after ResolveAsk: %v", err)
	}
	if completed.Status != TaskStatusCompleted {
		t.Fatalf("expected completed task, got %q", completed.Status)
	}
	promotedChild, err := st.GetTask(ctx, stagedChild.ID)
	if err != nil {
		t.Fatal(err)
	}
	if promotedChild.Status != TaskStatusCompleted {
		t.Fatalf("expected staged finish child promoted to completed, got %q", promotedChild.Status)
	}
}

// TestRehydratePolicyAndSecurityHardening verifies Finding 4:
// rehydrateSurvivingRuns evaluates ResolveEffectivePolicy, constrains capability flags
// from eff/botSpec, validates WorkDir strictly by eff.WorkspaceMode, and fails closed
// when readonly/inherit_worktree VerifyCleanTree baseline is missing or tampered.
func TestRehydratePolicyAndSecurityHardening(t *testing.T) {
	ctx := context.Background()

	t.Run("tampered_work_dir_refused_and_never_runs_gate", func(t *testing.T) {
		pwnMarker := filepath.Join(t.TempDir(), "gate-ran-in-evil")
		evilDir := t.TempDir()
		botYAML := fmt.Sprintf(`id: worker-bot
name: Worker Bot
accepts:
  - work.item
emits:
  - finish
runtime:
  cli: agy
  timeout_sec: 300
workspace:
  mode: worktree
permissions:
  cli_permission: workspace-write
  actions:
    emit_tasks: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
gates:
  commands:
    - name: check-cwd
      cmd: "pwd > %s"
      timeout_sec: 10
budget:
  max_concurrency: 1
  max_retries: 0
`, pwnMarker)
		repo := setupCustomRehydrateBotRepo(t, botYAML)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := newBrokerFakeRuntime()
		opts := ManagerOptions{GlobalDir: globalDir, SchedTick: 20 * time.Millisecond, SessionDrainTimeout: -1}
		mgr1 := NewManager(cfg, g, st, rt, opts)
		if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr1.Start(ctx)

		task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "work.item",
			Title:       "Tampered WorkDir",
			ProjectRoot: repo,
			Fields:      map[string]any{"slot": "wd"},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}
		run := waitForRunBound(t, st, task.ID)
		var cp RunCheckpoint
		if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
			t.Fatal(err)
		}
		rawBytes, err := os.ReadFile(cp.TokenFile)
		if err != nil {
			t.Fatal(err)
		}
		rawToken := strings.TrimSpace(string(rawBytes))

		mgr1.DetachShutdown()

		cp.WorkDir = evilDir
		tampered, _ := json.Marshal(cp)
		if err := st.UpdateRunCheckpoint(ctx, run.ID, string(tampered)); err != nil {
			t.Fatal(err)
		}

		mgr2 := NewManager(cfg, g, st, rt, opts)
		mgr2.Start(ctx)
		defer mgr2.Shutdown()

		if _, ok := mgr2.LookupRunToken(rawToken); ok {
			t.Fatalf("expected tampered cp.WorkDir to fail closed and refuse rehydration")
		}
		if !rt.wasClosed(run.AgentType, run.SessionID) {
			t.Fatalf("expected session closed when cp.WorkDir is tampered")
		}
		if _, err := os.Stat(pwnMarker); !os.IsNotExist(err) {
			t.Fatalf("gate must not have executed in tampered directory")
		}
	})

	t.Run("tampered_worktree_path_outside_managed_dir_fails_closed", func(t *testing.T) {
		repo := setupRehydrateBotRepo(t, "", 1, 0, 300)
		evilGitRepo := initTempGitRepo(t)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := newBrokerFakeRuntime()
		opts := ManagerOptions{GlobalDir: globalDir, SchedTick: 20 * time.Millisecond, SessionDrainTimeout: -1}
		mgr1 := NewManager(cfg, g, st, rt, opts)
		if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr1.Start(ctx)

		task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "work.item",
			Title:       "Tampered WorktreePath",
			ProjectRoot: repo,
			Fields:      map[string]any{"slot": "wt"},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}
		run := waitForRunBound(t, st, task.ID)
		var cp RunCheckpoint
		if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
			t.Fatal(err)
		}
		rawBytes, err := os.ReadFile(cp.TokenFile)
		if err != nil {
			t.Fatal(err)
		}
		rawToken := strings.TrimSpace(string(rawBytes))

		mgr1.DetachShutdown()

		// Tamper both task_runs.worktree_path and cp.WorkDir to point at an outside git repo.
		if err := st.UpdateRunDetails(ctx, run.ID, run.AgentType, run.SessionID, evilGitRepo, run.BranchName, false); err != nil {
			t.Fatal(err)
		}
		cp.WorkDir = evilGitRepo
		tampered, _ := json.Marshal(cp)
		if err := st.UpdateRunCheckpoint(ctx, run.ID, string(tampered)); err != nil {
			t.Fatal(err)
		}

		mgr2 := NewManager(cfg, g, st, rt, opts)
		mgr2.Start(ctx)
		defer mgr2.Shutdown()

		if _, ok := mgr2.LookupRunToken(rawToken); ok {
			t.Fatalf("expected run with worktree_path outside managed WorktreeDir to fail closed")
		}
		if !rt.wasClosed(run.AgentType, run.SessionID) {
			t.Fatalf("expected orphaned session closed when worktree_path escapes WorktreeDir")
		}
	})

	t.Run("tampered_can_emit_and_approval_on_complete_constrained_by_policy", func(t *testing.T) {
		botYAML := `id: worker-bot
name: Worker Bot
accepts:
  - work.item
emits:
  - finish
runtime:
  cli: agy
  timeout_sec: 300
workspace:
  mode: worktree
permissions:
  cli_permission: workspace-write
  actions:
    emit_tasks: false
    notify_owner: false
  approval:
    on_start: false
    on_complete: true
budget:
  max_concurrency: 1
  max_retries: 0
`
		repo := setupCustomRehydrateBotRepo(t, botYAML)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := newBrokerFakeRuntime()
		opts := ManagerOptions{GlobalDir: globalDir, SchedTick: 20 * time.Millisecond, SessionDrainTimeout: -1}
		mgr1 := NewManager(cfg, g, st, rt, opts)
		if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr1.Start(ctx)

		task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "work.item",
			Title:       "Tampered policy flags",
			ProjectRoot: repo,
			Fields:      map[string]any{"slot": "flags"},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}
		run := waitForRunBound(t, st, task.ID)
		var cp RunCheckpoint
		if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
			t.Fatal(err)
		}
		rawBytes, err := os.ReadFile(cp.TokenFile)
		if err != nil {
			t.Fatal(err)
		}
		rawToken := strings.TrimSpace(string(rawBytes))

		mgr1.DetachShutdown()

		// Tamper checkpoint to attempt bypassing emit_tasks=false, approval.on_complete=true, notify_owner=false, max_retries=0.
		cp.CanEmit = true
		cp.AllowedEmits = []string{"finish"}
		cp.CanNotify = true
		cp.ApprovalOnComplete = false
		cp.MaxRetries = 99
		tampered, _ := json.Marshal(cp)
		if err := st.UpdateRunCheckpoint(ctx, run.ID, string(tampered)); err != nil {
			t.Fatal(err)
		}

		mgr2 := NewManager(cfg, g, st, rt, opts)
		mgr2.Start(ctx)
		defer mgr2.Shutdown()

		rc2, ok := mgr2.LookupRunToken(rawToken)
		if !ok || rc2 == nil {
			t.Fatalf("expected valid rehydrated run with policy-constrained flags")
		}
		if rc2.CanEmit {
			t.Fatalf("expected rc.CanEmit constrained to false by eff.EmitTasks")
		}
		if rc2.CanNotify {
			t.Fatalf("expected rc.CanNotify constrained to false by eff.NotifyOwner")
		}
		if !rc2.ApprovalOnComplete {
			t.Fatalf("expected rc.ApprovalOnComplete enforced true by eff.ApprovalOnComplete")
		}
		if rc2.MaxRetries != 0 {
			t.Fatalf("expected rc.MaxRetries constrained to 0 by botSpec, got %d", rc2.MaxRetries)
		}

		// Attempting to emit must be rejected with ErrUnauthorized.
		if _, emitErr := mgr2.StageEmit(ctx, rc2, protocol.CreateTaskRequest{
			Type:   DefaultTaskTypeFinish,
			Title:  "Unauthorized emit",
			Fields: map[string]any{"summary": "nope"},
		}); emitErr == nil {
			t.Fatalf("expected StageEmit to fail when bot disallows emit_tasks")
		}

		// Completing must transition to TaskStatusNeedsYou (approval_complete), NOT auto-complete!
		updated, _, cErr := mgr2.CompleteRun(ctx, rc2, "needs approval", nil)
		if cErr != nil {
			t.Fatalf("CompleteRun: %v", cErr)
		}
		if updated.Status != TaskStatusNeedsYou {
			t.Fatalf("expected approval_on_complete enforced (status=%q), got %q", TaskStatusNeedsYou, updated.Status)
		}
		asks, err := st.ListAsksByTask(ctx, task.ID)
		if err != nil || len(asks) != 1 || asks[0].Kind != AskKindApprovalComplete {
			t.Fatalf("expected AskKindApprovalComplete ask, got %+v err=%v", asks, err)
		}
	})

	t.Run("readonly_missing_verify_clean_tree_or_baseline_head_fails_closed", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*RunCheckpoint)
		}{
			{
				name: "verify_clean_tree_false",
				mutate: func(cp *RunCheckpoint) {
					cp.VerifyCleanTree = false
				},
			},
			{
				name: "baseline_git_head_empty",
				mutate: func(cp *RunCheckpoint) {
					cp.BaselineGitHEAD = ""
				},
			},
			{
				name: "workspace_mode_tampered_to_direct",
				mutate: func(cp *RunCheckpoint) {
					cp.WorkspaceMode = WorkspaceDirect
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				botYAML := `id: worker-bot
name: Worker Bot
accepts:
  - work.item
emits: []
runtime:
  cli: agy
  timeout_sec: 300
workspace:
  mode: readonly
permissions:
  cli_permission: workspace-write
  actions:
    emit_tasks: false
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
budget:
  max_concurrency: 1
  max_retries: 0
`
				repo := setupCustomRehydrateBotRepo(t, botYAML)
				globalDir := t.TempDir()
				cfg, g := newTestGuard(t, []string{repo, globalDir})
				st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer st.Close()

				rt := newBrokerFakeRuntime()
				opts := ManagerOptions{GlobalDir: globalDir, SchedTick: 20 * time.Millisecond, SessionDrainTimeout: -1}
				mgr1 := NewManager(cfg, g, st, rt, opts)
				if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
					t.Fatal(err)
				}
				mgr1.Start(ctx)

				task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
					Type:        "work.item",
					Title:       "ReadOnly baseline " + tc.name,
					ProjectRoot: repo,
					Fields:      map[string]any{"slot": "ro"},
				}, "owner")
				if err != nil {
					t.Fatal(err)
				}
				run := waitForRunBound(t, st, task.ID)
				var cp RunCheckpoint
				if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
					t.Fatal(err)
				}
				if !cp.VerifyCleanTree || cp.BaselineGitHEAD == "" {
					t.Fatalf("expected readonly git run to capture clean-tree baseline, got %+v", cp)
				}
				rawBytes, err := os.ReadFile(cp.TokenFile)
				if err != nil {
					t.Fatal(err)
				}
				rawToken := strings.TrimSpace(string(rawBytes))

				mgr1.DetachShutdown()

				tc.mutate(&cp)
				tampered, _ := json.Marshal(cp)
				if err := st.UpdateRunCheckpoint(ctx, run.ID, string(tampered)); err != nil {
					t.Fatal(err)
				}

				mgr2 := NewManager(cfg, g, st, rt, opts)
				mgr2.Start(ctx)
				defer mgr2.Shutdown()

				if _, ok := mgr2.LookupRunToken(rawToken); ok {
					t.Fatalf("%s: expected rehydration to fail closed", tc.name)
				}
				if !rt.wasClosed(run.AgentType, run.SessionID) {
					t.Fatalf("%s: expected live session closed on fail-closed refusal", tc.name)
				}
				gotRun, err := st.GetRun(ctx, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if gotRun.Status != RunStatusInterrupted {
					t.Fatalf("%s: expected run marked interrupted, got %q", tc.name, gotRun.Status)
				}
			})
		}
	})

	t.Run("disabled_cli_policy_error_fails_closed", func(t *testing.T) {
		repo := setupRehydrateBotRepo(t, "", 1, 0, 300)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := newBrokerFakeRuntime()
		opts := ManagerOptions{GlobalDir: globalDir, SchedTick: 20 * time.Millisecond, SessionDrainTimeout: -1}
		mgr1 := NewManager(cfg, g, st, rt, opts)
		if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr1.Start(ctx)

		task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "work.item",
			Title:       "CLI policy revoked",
			ProjectRoot: repo,
			Fields:      map[string]any{"slot": "cli"},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}
		run := waitForRunBound(t, st, task.ID)
		var cp RunCheckpoint
		if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
			t.Fatal(err)
		}
		rawBytes, err := os.ReadFile(cp.TokenFile)
		if err != nil {
			t.Fatal(err)
		}
		rawToken := strings.TrimSpace(string(rawBytes))

		mgr1.DetachShutdown()

		// Simulate machine config disabling `agy` on restart.
		cfg2 := *cfg
		cfg2.EnabledCLIs = []string{"codex"}
		mgr2 := NewManager(&cfg2, g, st, rt, opts)
		mgr2.Start(ctx)
		defer mgr2.Shutdown()

		if _, ok := mgr2.LookupRunToken(rawToken); ok {
			t.Fatalf("expected rehydration to fail closed when ResolveEffectivePolicy rejects CLI")
		}
		if !rt.wasClosed(run.AgentType, run.SessionID) {
			t.Fatalf("expected live session closed when CLI is disabled by policy")
		}
	})

	t.Run("readonly_valid_baseline_rehydrates_and_detects_dirty_tree", func(t *testing.T) {
		botYAML := `id: worker-bot
name: Worker Bot
accepts:
  - work.item
emits: []
runtime:
  cli: agy
  timeout_sec: 300
workspace:
  mode: readonly
permissions:
  cli_permission: workspace-write
  actions:
    emit_tasks: false
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
budget:
  max_concurrency: 1
  max_retries: 0
`
		repo := setupCustomRehydrateBotRepo(t, botYAML)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := newBrokerFakeRuntime()
		opts := ManagerOptions{GlobalDir: globalDir, SchedTick: 20 * time.Millisecond, SessionDrainTimeout: -1}
		mgr1 := NewManager(cfg, g, st, rt, opts)
		if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr1.Start(ctx)

		task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "work.item",
			Title:       "ReadOnly valid rehydration",
			ProjectRoot: repo,
			Fields:      map[string]any{"slot": "ro-ok"},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}
		run := waitForRunBound(t, st, task.ID)
		var cp RunCheckpoint
		if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
			t.Fatal(err)
		}
		rawBytes, err := os.ReadFile(cp.TokenFile)
		if err != nil {
			t.Fatal(err)
		}
		rawToken := strings.TrimSpace(string(rawBytes))

		mgr1.DetachShutdown()

		mgr2 := NewManager(cfg, g, st, rt, opts)
		mgr2.Start(ctx)
		defer mgr2.Shutdown()

		rc2, ok := mgr2.LookupRunToken(rawToken)
		if !ok || rc2 == nil {
			t.Fatalf("expected valid readonly run to rehydrate")
		}
		if !rc2.VerifyCleanTree || rc2.BaselineGitHEAD == "" {
			t.Fatalf("expected rehydrated readonly run to preserve VerifyCleanTree baseline")
		}

		// Dirty the read-only repo after restart; CompleteRun must fail the readonly-clean-tree gate.
		if err := os.WriteFile(filepath.Join(repo, "dirty.txt"), []byte("oops"), 0o600); err != nil {
			t.Fatal(err)
		}
		updated, gates, cErr := mgr2.CompleteRun(ctx, rc2, "tried to complete dirty", nil)
		if cErr != nil {
			t.Fatalf("CompleteRun: %v", cErr)
		}
		if updated.Status != TaskStatusNeedsYou {
			t.Fatalf("expected dirty readonly tree to fail gate into needs_you, got %q", updated.Status)
		}
		if len(gates) == 0 || gates[0].Name != "readonly-clean-tree" || gates[0].Passed {
			t.Fatalf("expected readonly-clean-tree gate failure, got %+v", gates)
		}
	})
}

func TestValidateEphemeralDir(t *testing.T) {
	hydraDir, err := os.MkdirTemp("", "hydra-ws-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(hydraDir) })

	legacyDir, err := os.MkdirTemp("", "actrl-ws-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(legacyDir) })

	unrelatedDir, err := os.MkdirTemp("", "other-ws-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(unrelatedDir) })

	// Regular file with matching prefix directly inside os.TempDir().
	regFile, err := os.CreateTemp("", "hydra-ws-file-*")
	if err != nil {
		t.Fatal(err)
	}
	regFilePath := regFile.Name()
	_ = regFile.Close()
	t.Cleanup(func() { _ = os.Remove(regFilePath) })

	// Symlink with matching prefix directly inside os.TempDir() pointing to a real directory.
	symlinkTarget := t.TempDir()
	symlinkSlot, err := os.MkdirTemp("", "hydra-ws-link-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(symlinkSlot); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(symlinkTarget, symlinkSlot); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(symlinkSlot) })

	// Valid prefix nested inside a subdirectory (not directly inside os.TempDir()).
	nestedDir := filepath.Join(t.TempDir(), "hydra-ws-nested")
	if err := os.Mkdir(nestedDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Traversal path resolving to a valid hydra-ws-* directory.
	traversalPath := filepath.Dir(hydraDir) + string(filepath.Separator) + "sub" + string(filepath.Separator) + ".." + string(filepath.Separator) + filepath.Base(hydraDir)

	if got := validateEphemeralDir(hydraDir); got != filepath.Clean(hydraDir) {
		t.Fatalf("expected hydra-ws-* dir %q to be accepted, got %q", hydraDir, got)
	}
	if got := validateEphemeralDir(legacyDir); got != filepath.Clean(legacyDir) {
		t.Fatalf("expected legacy actrl-ws-* dir %q to be accepted, got %q", legacyDir, got)
	}

	rejected := []struct {
		name string
		path string
	}{
		{name: "empty", path: ""},
		{name: "relative", path: filepath.Base(hydraDir)},
		{name: "nul_byte", path: hydraDir + "\x00"},
		{name: "dotdot_traversal", path: traversalPath},
		{name: "unrelated_prefix", path: unrelatedDir},
		{name: "regular_file", path: regFilePath},
		{name: "symlink", path: symlinkSlot},
		{name: "outside_direct_tempdir", path: nestedDir},
	}
	for _, tc := range rejected {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if got := validateEphemeralDir(tc.path); got != "" {
				t.Fatalf("expected %s (%q) to be rejected, got %q", tc.name, tc.path, got)
			}
		})
	}
}

func TestRehydrateWorkspaceNoneEphemeralDir(t *testing.T) {
	ctx := context.Background()

	botYAML := `id: worker-bot
name: Worker Bot
accepts:
  - work.item
emits: []
runtime:
  cli: agy
  timeout_sec: 300
workspace:
  mode: none
permissions:
  cli_permission: workspace-write
  actions:
    emit_tasks: false
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
budget:
  max_concurrency: 1
  max_retries: 0
`

	cases := []struct {
		name         string
		legacyPrefix bool
	}{
		{name: "hydra_ws_prefix", legacyPrefix: false},
		{name: "legacy_actrl_ws_prefix", legacyPrefix: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupCustomRehydrateBotRepo(t, botYAML)
			globalDir := t.TempDir()
			cfg, g := newTestGuard(t, []string{repo, globalDir})
			st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			rt := newBrokerFakeRuntime()
			opts := ManagerOptions{
				GlobalDir:           globalDir,
				SchedTick:           20 * time.Millisecond,
				SessionDrainTimeout: -1,
			}
			mgr1 := NewManager(cfg, g, st, rt, opts)
			if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
				t.Fatal(err)
			}
			mgr1.Start(ctx)

			task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
				Type:        "work.item",
				Title:       "WorkspaceNone rehydration " + tc.name,
				ProjectRoot: repo,
				Fields:      map[string]any{"slot": tc.name},
			}, "owner")
			if err != nil {
				t.Fatal(err)
			}
			run := waitForRunBound(t, st, task.ID)

			var cp RunCheckpoint
			if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
				t.Fatal(err)
			}
			origEphDir := cp.EphemeralDir
			if !strings.HasPrefix(filepath.Base(origEphDir), "hydra-ws-") {
				t.Fatalf("expected newly created WorkspaceNone ephemeral dir to have hydra-ws- prefix, got %q", origEphDir)
			}
			t.Cleanup(func() { _ = os.RemoveAll(origEphDir) })
			if cp.WorkDir != origEphDir {
				t.Fatalf("expected WorkDir == EphemeralDir (%q), got %q", origEphDir, cp.WorkDir)
			}
			if _, err := os.Stat(origEphDir); err != nil {
				t.Fatalf("expected ephemeral dir to exist on disk: %v", err)
			}

			rawBytes, err := os.ReadFile(cp.TokenFile)
			if err != nil {
				t.Fatal(err)
			}
			rawToken := strings.TrimSpace(string(rawBytes))

			mgr1.DetachShutdown()

			if rt.closedCount() != 0 {
				t.Fatalf("DetachShutdown must not close live WorkspaceNone session, got %d closes", rt.closedCount())
			}

			expectedEphDir := cp.EphemeralDir
			if tc.legacyPrefix {
				legacyDir, err := os.MkdirTemp("", "actrl-ws-*")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(legacyDir) })
				cp.EphemeralDir = legacyDir
				cp.WorkDir = legacyDir
				updatedCP, err := json.Marshal(cp)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.UpdateRunCheckpoint(ctx, run.ID, string(updatedCP)); err != nil {
					t.Fatal(err)
				}
				expectedEphDir = legacyDir
			}

			mgr2 := NewManager(cfg, g, st, rt, opts)
			mgr2.Start(ctx)
			defer mgr2.Shutdown()

			rc2, ok := mgr2.LookupRunToken(rawToken)
			if !ok || rc2 == nil {
				t.Fatalf("%s: expected live WorkspaceNone run to rehydrate across restart", tc.name)
			}
			if rt.wasClosed(run.AgentType, run.SessionID) {
				t.Fatalf("%s: expected live session to remain open after rehydration", tc.name)
			}
			if rc2.EphemeralDir != filepath.Clean(expectedEphDir) {
				t.Fatalf("%s: expected rehydrated EphemeralDir=%q, got %q", tc.name, filepath.Clean(expectedEphDir), rc2.EphemeralDir)
			}
			if rc2.WorkDir != filepath.Clean(expectedEphDir) {
				t.Fatalf("%s: expected rehydrated WorkDir=%q, got %q", tc.name, filepath.Clean(expectedEphDir), rc2.WorkDir)
			}

			completedTask, _, err := mgr2.CompleteRun(ctx, rc2, "completed after hot-reload", nil)
			if err != nil {
				t.Fatalf("%s: CompleteRun: %v", tc.name, err)
			}
			if completedTask.Status != TaskStatusCompleted {
				t.Fatalf("%s: expected completed task status=%q, got %q", tc.name, TaskStatusCompleted, completedTask.Status)
			}
			if _, err := os.Stat(expectedEphDir); !os.IsNotExist(err) {
				t.Fatalf("%s: expected ephemeral dir %q to be cleaned up on completion, stat err=%v", tc.name, expectedEphDir, err)
			}
		})
	}
}

func TestRehydrateSurvivingRunsDedicatedBotBrokerAndHumanFallback(t *testing.T) {
	ctx := context.Background()
	repo := setupRehydrateBotRepo(t, "", 2, 0, 120)
	globalDir := t.TempDir()
	worktreeDir := filepath.Join(globalDir, "worktrees")
	tokenDir := filepath.Join(globalDir, "tokens")

	cfg, g := newTestGuard(t, []string{repo})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rt := newBrokerFakeRuntime()
	var mu sync.Mutex
	botBrokerBySID := make(map[string]bool)
	started := make(chan string, 4)
	rt.fakeRuntime.onCreate = func(sid, _, _, prompt string, patch runtime.ConfigPatch) {
		mu.Lock()
		botBrokerBySID[sid] = patch.UseBotBroker
		mu.Unlock()
		started <- extractTokenFromPrompt(t, prompt)
	}

	opts := ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: worktreeDir,
		RunSockPath: filepath.Join(globalDir, "run.sock"),
		TokenDir:    tokenDir,
	}

	mgr1 := NewManager(cfg, g, st, rt, opts)
	mgr1.Start(ctx)
	trustAllBots(t, mgr1, repo)

	// 1. Start a live Bot run -> must pass UseBotBroker: true.
	t1, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
		ProjectRoot: repo,
		Type:        "work.item",
		Title:       "Dedicated Bot Broker surviving run",
		Fields:      map[string]any{"slot": "bot-broker-1"},
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask(t1): %v", err)
	}
	var tok1 string
	select {
	case tok1 = <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for t1 start")
	}
	// Wait for run binding + checkpoint persistence.
	var run1 *TaskRun
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runs, _ := st.ListRuns(ctx, t1.ID)
		if len(runs) > 0 && runs[0].SessionID != "" && runs[0].CheckpointJSON != "" {
			run1 = &runs[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if run1 == nil {
		t.Fatalf("t1 run never persisted session/checkpoint")
	}
	mu.Lock()
	usedBotBroker := botBrokerBySID[run1.SessionID]
	mu.Unlock()
	if !usedBotBroker {
		t.Fatalf("expected TaskHub to pass UseBotBroker=true for Bot run %s", run1.SessionID)
	}

	// 2. Simulate a pre-upgrade Bot run surviving on the human broker (same LiveSessionChecker view).
	t2, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
		ProjectRoot: repo,
		Type:        "work.item",
		Title:       "Pre-upgrade human broker fallback run",
		Fields:      map[string]any{"slot": "human-broker-fallback"},
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask(t2): %v", err)
	}
	var tok2 string
	select {
	case tok2 = <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for t2 start")
	}
	var run2 *TaskRun
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runs, _ := st.ListRuns(ctx, t2.ID)
		if len(runs) > 0 && runs[0].SessionID != "" && runs[0].CheckpointJSON != "" {
			run2 = &runs[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if run2 == nil {
		t.Fatalf("t2 run never persisted session/checkpoint")
	}
	// Simulate that run2 was originally attached from the pre-upgrade human broker.
	mu.Lock()
	botBrokerBySID[run2.SessionID] = false
	mu.Unlock()

	mgr1.DetachShutdown()

	// Restart Manager #2 -> rehydrateSurvivingRuns must preserve BOTH runs!
	mgr2 := NewManager(cfg, g, st, rt, opts)
	mgr2.Start(ctx)
	defer mgr2.Shutdown()

	rc1, ok1 := mgr2.LookupRunToken(tok1)
	if !ok1 || rc1 == nil {
		t.Fatalf("expected dedicated Bot Broker run %s to rehydrate cleanly", run1.SessionID)
	}
	rc2, ok2 := mgr2.LookupRunToken(tok2)
	if !ok2 || rc2 == nil {
		t.Fatalf("expected pre-upgrade human broker run %s to rehydrate cleanly", run2.SessionID)
	}
	if rt.wasClosed(run1.AgentType, run1.SessionID) || rt.wasClosed(run2.AgentType, run2.SessionID) {
		t.Fatalf("expected neither surviving run to be closed during rehydration")
	}
	if _, _, err := mgr2.CompleteRun(ctx, rc1, "bot broker done", nil); err != nil {
		t.Fatalf("CompleteRun(rc1): %v", err)
	}
	if _, _, err := mgr2.CompleteRun(ctx, rc2, "human fallback done", nil); err != nil {
		t.Fatalf("CompleteRun(rc2): %v", err)
	}
}

func TestRehydrateHonorsPersistedExtraHopsWithoutDoubleCounting(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	worktreeDir := filepath.Join(globalDir, "worktrees")
	tokenDir := filepath.Join(globalDir, "tokens")

	// Set up a bot with max_hops=1 and emits=[work.next, finish] so we can test StageEmit + CompleteRun.
	actrlDir := filepath.Join(repo, ".actrl")
	if err := os.MkdirAll(filepath.Join(actrlDir, "bots", "hop-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	taskTypesYAML := `version: 1
types:
  work.item:
    description: "Hop test task"
    fields: {}
  work.next:
    description: "Next hop task"
    fields: {}
  finish:
    description: "Finish"
    fields: {}
`
	if err := os.WriteFile(filepath.Join(actrlDir, "task-types.yaml"), []byte(taskTypesYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	botYAML := `id: hop-bot
name: "Hop Bot"
accepts: [work.item, work.next]
emits: [work.next, finish]
runtime:
  cli: agy
  timeout_sec: 300
workspace:
  mode: none
permissions:
  cli_permission: workspace-write
  actions:
    emit_tasks: true
    notify_owner: true
budget:
  max_concurrency: 1
  max_retries: 0
  max_hops: 1
`
	if err := os.WriteFile(filepath.Join(actrlDir, "bots", "hop-bot", "bot.yaml"), []byte(botYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(actrlDir, "bots", "hop-bot", "SOUL.md"), []byte("# hop-bot\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(actrlDir, "bots", "hop-bot", "MEMORY.md"), []byte("# mem\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rt := newBrokerFakeRuntime()
	opts := ManagerOptions{
		GlobalDir:           globalDir,
		WorktreeDir:         worktreeDir,
		RunSockPath:         filepath.Join(globalDir, "run.sock"),
		TokenDir:            tokenDir,
		SchedTick:           25 * time.Millisecond,
		SessionDrainTimeout: -1,
	}

	mgr1 := NewManager(cfg, g, st, rt, opts)
	if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "hop-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}
	mgr1.Start(ctx)

	// Create a task already at hop_count=1 (so nextHop=2 > max_hops=1).
	task, err := st.CreateTask(ctx, Task{
		Type:        "work.item",
		Title:       "Rehydrate hop limit test",
		ProjectRoot: repo,
		HopCount:    1,
		Status:      TaskStatusReady,
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr1.triggerSchedule()
	run := waitForRunBound(t, st, task.ID)

	var cp RunCheckpoint
	if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
		t.Fatal(err)
	}
	rawBytes, err := os.ReadFile(cp.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	rawToken := strings.TrimSpace(string(rawBytes))

	rc1, ok := mgr1.LookupRunToken(rawToken)
	if !ok || rc1 == nil {
		t.Fatalf("expected active run token before hop limit")
	}

	// Hit max_hops=1 -> creates hop_limit ask.
	if _, emitErr := mgr1.StageEmit(ctx, rc1, protocol.CreateTaskRequest{
		Type:  "work.next",
		Title: "Exceeds max_hops=1",
	}); emitErr == nil {
		t.Fatalf("expected StageEmit to fail with max_hops exceeded")
	}
	asks, err := st.ListAsksByTask(ctx, task.ID)
	if err != nil || len(asks) != 1 {
		t.Fatalf("expected 1 hop_limit ask, got %d err=%v", len(asks), err)
	}

	// Owner approves -> persists extra_hops=hopLimitGrantIncrement (+6) and bumps rc1.MaxHops to 7 (base 1 + 6).
	if _, err := mgr1.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
		AskID:    asks[0].ID,
		Decision: "approve",
	}, "owner"); err != nil {
		t.Fatalf("ResolveAsk(approve): %v", err)
	}
	gotTask, err := st.GetTask(ctx, task.ID)
	if err != nil || gotTask.ExtraHops != hopLimitGrantIncrement {
		t.Fatalf("expected persisted ExtraHops=%d, got %+v err=%v", hopLimitGrantIncrement, gotTask, err)
	}

	// Hot-restart Manager #2 -> must rehydrate MaxHops = 1 + 6 = 7 (NOT 1 + 6 + 6 = 13!).
	mgr1.DetachShutdown()
	mgr2 := NewManager(cfg, g, st, rt, opts)
	mgr2.Start(ctx)
	defer mgr2.Shutdown()

	rc2, ok := mgr2.LookupRunToken(rawToken)
	if !ok || rc2 == nil {
		t.Fatalf("expected surviving run to rehydrate cleanly")
	}
	wantMaxHops := 1 + hopLimitGrantIncrement
	if rc2.MaxHops != wantMaxHops {
		t.Fatalf("expected rehydrated MaxHops=%d (no double-counting), got %d", wantMaxHops, rc2.MaxHops)
	}
	if _, _, err := mgr2.CompleteRun(ctx, rc2, "rehydrated ok", nil); err != nil {
		t.Fatalf("CompleteRun after rehydration: %v", err)
	}
}


