package watcher

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/adapters/agy"
	"github.com/66Ronghua99/Hydra/internal/agent/adapters/codex"
	"github.com/66Ronghua99/Hydra/internal/agent/adapters/kimi"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/agent/tmux"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/fsnotify/fsnotify"
	_ "modernc.org/sqlite"
)

type recordedEvent struct {
	action  string
	payload any
}

type eventRecorder struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (r *eventRecorder) emit(_ context.Context, action string, payload any) error {
	r.mu.Lock()
	r.events = append(r.events, recordedEvent{action: action, payload: payload})
	r.mu.Unlock()
	return nil
}

func (r *eventRecorder) snapshot() []recordedEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]recordedEvent, len(r.events))
	copy(out, r.events)
	return out
}

func (r *eventRecorder) countAction(action string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, ev := range r.events {
		if ev.action == action {
			n++
		}
	}
	return n
}

func (r *eventRecorder) reset() {
	r.mu.Lock()
	r.events = nil
	r.mu.Unlock()
}

type mockSpawnCall struct {
	SessionName string
	WindowName  string
	WorkDir     string
	Bin         string
	Args        []string
	PaneID      string
}

type mockTmux struct {
	mu          sync.Mutex
	unavailable bool
	panes       []tmux.PaneInfo
	listCalls   int
	sentPrompt  []string
	sentKeys    []string
	spawns      []mockSpawnCall
	killed      []string
	tailOutput  string
	nextPaneNum int
}

func (m *mockTmux) Available() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.unavailable
}

func (m *mockTmux) setPanes(panes []tmux.PaneInfo) {
	m.mu.Lock()
	m.panes = append([]tmux.PaneInfo(nil), panes...)
	m.mu.Unlock()
}

func (m *mockTmux) ListPanes(ctx context.Context) ([]tmux.PaneInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listCalls++
	out := make([]tmux.PaneInfo, len(m.panes))
	copy(out, m.panes)
	return out, nil
}

func (m *mockTmux) SendPrompt(_ context.Context, paneID, text string) error {
	m.mu.Lock()
	m.sentPrompt = append(m.sentPrompt, paneID+":"+text)
	m.mu.Unlock()
	return nil
}

func (m *mockTmux) SendQuickKey(_ context.Context, paneID, key string) error {
	m.mu.Lock()
	m.sentKeys = append(m.sentKeys, paneID+":"+key)
	m.mu.Unlock()
	return nil
}

func (m *mockTmux) CaptureTail(_ context.Context, _ string, _ int) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tailOutput != "" {
		return m.tailOutput, nil
	}
	return "ready>\n", nil
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open for append: %v", err)
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		_ = f.Close()
		t.Fatalf("append line: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close appended file: %v", err)
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func newTestCodexManager(t *testing.T, sessDir, projDir string, tb TmuxBridge, rec *eventRecorder) (*Manager, *store.StateStore, *config.Config) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open state store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := &config.Config{
		MachineID:        "m1",
		MachineName:      "linux-1",
		AllowedRoots:     []string{projDir},
		EnabledCLIs:      []string{"codex"},
		IdleThresholdSec: 120,
		GraceWindowSec:   1,
	}
	mgr := NewManager(cfg, st, tb, []adapters.AgentAdapter{codex.New(sessDir, "codex")}, rec.emit)
	// Disable host macOS HID polling in unit tests for deterministic behavior.
	mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 0, false }
	return mgr, st, cfg
}

func TestWatcherBaselineReasoningRemoteReplyAndRule1(t *testing.T) {
	sessDir := t.TempDir()
	projDir := t.TempDir()
	fpath := filepath.Join(sessDir, "rollout-1.jsonl")
	initial := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"s1","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Hi"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Old answer"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fpath, []byte(initial), 0o644); err != nil {
		t.Fatalf("write initial fixture: %v", err)
	}

	rec := &eventRecorder{}
	mgr, st, _ := newTestCodexManager(t, sessDir, projDir, &mockTmux{}, rec)

	// 1. Initial baseline scan -> zero unread, zero notifications.
	mgr.scanAll(context.Background(), true)
	list, err := mgr.ListSessions(context.Background())
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(list) != 1 || list[0].HasUnread {
		t.Fatalf("baseline must not mark unread: %+v", list)
	}
	if got := rec.snapshot(); len(got) != 0 {
		t.Fatalf("baseline must emit 0 events, got %+v", got)
	}

	// 2. Appending reasoning/tool lines -> zero unread, zero notifications.
	appendLine(t, fpath, `{"type":"response_item","payload":{"type":"reasoning","summary":[{"type":"summary_text","text":"hidden thoughts"}]}}`)
	appendLine(t, fpath, `{"type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"ls"}}`)
	appendLine(t, fpath, `{"type":"response_item","payload":{"type":"function_call_output","output":"file.txt"}}`)
	mgr.scanAll(context.Background(), false)

	list, _ = mgr.ListSessions(context.Background())
	if len(list) != 1 || list[0].HasUnread {
		t.Fatalf("reasoning/tool lines must not mark unread: %+v", list)
	}
	if got := rec.snapshot(); len(got) != 0 {
		t.Fatalf("reasoning/tool lines must emit 0 events, got %+v", got)
	}

	// 3. Remote-origin reply -> marks unread + emits session.updated & session.turn_completed + resets origin.
	if err := st.MarkRemoteOrigin("codex", "s1", true); err != nil {
		t.Fatalf("MarkRemoteOrigin: %v", err)
	}
	appendLine(t, fpath, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"New completed reply"}]}}`)
	mgr.scanAll(context.Background(), false)

	if rec.countAction("session.turn_completed") != 1 {
		t.Fatalf("expected 1 session.turn_completed, got %+v", rec.snapshot())
	}
	if rec.countAction("session.updated") < 1 {
		t.Fatalf("expected at least 1 session.updated, got %+v", rec.snapshot())
	}
	for _, ev := range rec.snapshot() {
		if ev.action == "session.updated" {
			summary, ok := ev.payload.(protocol.SessionSummary)
			if !ok || !summary.HasUnread || summary.SessionID != "s1" {
				t.Fatalf("unexpected session.updated payload: %#v", ev.payload)
			}
		}
		if ev.action == "session.turn_completed" {
			tcEv, ok := ev.payload.(protocol.TurnCompletedEvent)
			if !ok || !tcEv.Notify || tcEv.SessionID != "s1" || tcEv.Preview != "New completed reply" {
				t.Fatalf("unexpected session.turn_completed payload: %#v", ev.payload)
			}
		}
	}
	curSt, err := st.Get("codex", "s1")
	if err != nil || curSt == nil {
		t.Fatalf("state Get: %v", err)
	}
	if curSt.LastOrigin != "local" {
		t.Fatalf("expected LastOrigin reset to local after remote notify, got %q", curSt.LastOrigin)
	}
	if !curSt.HasUnread() {
		t.Fatalf("expected session to be unread after remote reply")
	}

	// 4. Rule 1: appending a new user turn clears prior unread automatically without notifying.
	rec.reset()
	appendLine(t, fpath, `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Follow-up local question"}]}}`)
	mgr.scanAll(context.Background(), false)

	list, _ = mgr.ListSessions(context.Background())
	if len(list) != 1 || list[0].HasUnread {
		t.Fatalf("Rule 1 should clear prior unread after new user turn: %+v", list)
	}
	if rec.countAction("session.turn_completed") != 0 {
		t.Fatalf("new user turn must not emit session.turn_completed, got %+v", rec.snapshot())
	}
}

func TestWatcherGraceWindowLiveTmuxPresence(t *testing.T) {
	t.Run("notifies when idle persists after grace", func(t *testing.T) {
		sessDir := t.TempDir()
		projDir := t.TempDir()
		fpath := filepath.Join(sessDir, "rollout-grace-notify.jsonl")
		if err := os.WriteFile(fpath, []byte(
			`{"type":"session_meta","payload":{"session_id":"g1","cwd":"`+projDir+`"}}`+"\n"+
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"start"}]}}`+"\n",
		), 0o644); err != nil {
			t.Fatal(err)
		}

		mt := &mockTmux{}
		mt.setPanes([]tmux.PaneInfo{{
			PaneID:         "%1",
			SessionName:    "dev",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			Attached:       true,
			ClientIdleSec:  5, // active (< 120s) -> enters grace window
		}})
		rec := &eventRecorder{}
		mgr, _, _ := newTestCodexManager(t, sessDir, projDir, mt, rec)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		mgr.scanAll(ctx, true)

		appendLine(t, fpath, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done while user stepped away"}]}}`)
		mgr.scanAll(ctx, false)
		// Duplicate scan while grace timer is running must not spawn duplicate grace notifications.
		mgr.scanAll(ctx, false)

		if rec.countAction("session.turn_completed") != 0 {
			t.Fatalf("must wait for grace window before notifying, got %+v", rec.snapshot())
		}

		// Simulate idle increasing during grace window (no local typing).
		mt.setPanes([]tmux.PaneInfo{{
			PaneID:         "%1",
			SessionName:    "dev",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			Attached:       true,
			ClientIdleSec:  7,
		}})

		waitForCondition(t, 3*time.Second, func() bool {
			return rec.countAction("session.turn_completed") == 1
		}, "grace window turn_completed notification")

		// Ensure no duplicate notification arrives.
		time.Sleep(150 * time.Millisecond)
		if got := rec.countAction("session.turn_completed"); got != 1 {
			t.Fatalf("expected exactly 1 turn_completed after duplicate scans, got %d", got)
		}
	})

	t.Run("auto-reads when live tmux activity observed during grace", func(t *testing.T) {
		sessDir := t.TempDir()
		projDir := t.TempDir()
		fpath := filepath.Join(sessDir, "rollout-grace-active.jsonl")
		if err := os.WriteFile(fpath, []byte(
			`{"type":"session_meta","payload":{"session_id":"g2","cwd":"`+projDir+`"}}`+"\n"+
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"start"}]}}`+"\n",
		), 0o644); err != nil {
			t.Fatal(err)
		}

		mt := &mockTmux{}
		mt.setPanes([]tmux.PaneInfo{{
			PaneID:         "%2",
			SessionName:    "dev",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			Attached:       true,
			ClientIdleSec:  10,
		}})
		rec := &eventRecorder{}
		mgr, st, _ := newTestCodexManager(t, sessDir, projDir, mt, rec)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		mgr.scanAll(ctx, true)

		appendLine(t, fpath, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done while user actively typing"}]}}`)
		mgr.scanAll(ctx, false)

		// User types in tmux during the grace window -> ClientIdleSec resets to 0.
		mt.setPanes([]tmux.PaneInfo{{
			PaneID:         "%2",
			SessionName:    "dev",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			Attached:       true,
			ClientIdleSec:  0,
		}})

		waitForCondition(t, 3*time.Second, func() bool {
			cur, err := st.Get("codex", "g2")
			return err == nil && cur != nil && !cur.HasUnread()
		}, "auto-read after live tmux keyboard activity")

		if got := rec.countAction("session.turn_completed"); got != 0 {
			t.Fatalf("active local tmux typing must auto-read with 0 turn_completed, got %d", got)
		}
	})

	t.Run("cancels grace timer cleanly on ctx cancel without notifying", func(t *testing.T) {
		sessDir := t.TempDir()
		projDir := t.TempDir()
		fpath := filepath.Join(sessDir, "rollout-grace-cancel.jsonl")
		if err := os.WriteFile(fpath, []byte(
			`{"type":"session_meta","payload":{"session_id":"g3","cwd":"`+projDir+`"}}`+"\n"+
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"start"}]}}`+"\n",
		), 0o644); err != nil {
			t.Fatal(err)
		}

		mt := &mockTmux{}
		mt.setPanes([]tmux.PaneInfo{{
			PaneID:         "%3",
			SessionName:    "dev",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			Attached:       true,
			ClientIdleSec:  5,
		}})
		rec := &eventRecorder{}
		mgr, _, cfg := newTestCodexManager(t, sessDir, projDir, mt, rec)
		cfg.GraceWindowSec = 10

		ctx, cancel := context.WithCancel(context.Background())
		mgr.scanAll(ctx, true)

		appendLine(t, fpath, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Cancelled grace reply"}]}}`)
		mgr.scanAll(ctx, false)

		// Cancel context immediately while grace timer is pending.
		cancel()
		mgr.graceWG.Wait()

		if got := rec.countAction("session.turn_completed"); got != 0 {
			t.Fatalf("cancelled grace timer must not emit turn_completed, got %d", got)
		}
	})

	t.Run("skips notification if already marked read before grace expires", func(t *testing.T) {
		sessDir := t.TempDir()
		projDir := t.TempDir()
		fpath := filepath.Join(sessDir, "rollout-grace-read.jsonl")
		if err := os.WriteFile(fpath, []byte(
			`{"type":"session_meta","payload":{"session_id":"g4","cwd":"`+projDir+`"}}`+"\n"+
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"start"}]}}`+"\n",
		), 0o644); err != nil {
			t.Fatal(err)
		}

		mt := &mockTmux{}
		mt.setPanes([]tmux.PaneInfo{{
			PaneID:         "%4",
			SessionName:    "dev",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			Attached:       true,
			ClientIdleSec:  5,
		}})
		rec := &eventRecorder{}
		mgr, st, _ := newTestCodexManager(t, sessDir, projDir, mt, rec)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		mgr.scanAll(ctx, true)

		appendLine(t, fpath, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Read before grace ends"}]}}`)
		mgr.scanAll(ctx, false)

		// User marks read remotely while grace timer is sleeping, and tmux becomes idle.
		if err := st.MarkRead("codex", "g4", 2); err != nil {
			t.Fatal(err)
		}
		mt.setPanes([]tmux.PaneInfo{{
			PaneID:         "%4",
			SessionName:    "dev",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			Attached:       true,
			ClientIdleSec:  50,
		}})

		mgr.graceWG.Wait()
		if got := rec.countAction("session.turn_completed"); got != 0 {
			t.Fatalf("already-read session must not notify after grace, got %d", got)
		}
	})
}

func TestWatcherReadMessagesPagination(t *testing.T) {
	sessDir := t.TempDir()
	projDir := t.TempDir()
	fpath := filepath.Join(sessDir, "rollout-page.jsonl")
	content := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"p1","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"m1"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"m2"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"m3"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"m4"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"m5"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fpath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr, _, _ := newTestCodexManager(t, sessDir, projDir, &mockTmux{}, &eventRecorder{})
	mgr.scanAll(context.Background(), true)

	// Last 2 messages overall.
	msgs, err := mgr.ReadMessages(context.Background(), "codex", "p1", 0, 2)
	if err != nil {
		t.Fatalf("ReadMessages: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Seq != 4 || msgs[1].Seq != 5 {
		t.Fatalf("expected seqs [4,5], got %+v", msgs)
	}

	// Before seq 4, limit 2 -> seqs [2, 3].
	msgs, err = mgr.ReadMessages(context.Background(), "codex", "p1", 4, 2)
	if err != nil {
		t.Fatalf("ReadMessages beforeSeq: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Seq != 2 || msgs[1].Seq != 3 {
		t.Fatalf("expected seqs [2,3], got %+v", msgs)
	}

	// Before seq 1 -> empty non-nil slice.
	msgs, err = mgr.ReadMessages(context.Background(), "codex", "p1", 1, 10)
	if err != nil {
		t.Fatalf("ReadMessages empty: %v", err)
	}
	if msgs == nil || len(msgs) != 0 {
		t.Fatalf("expected non-nil empty slice, got %#v", msgs)
	}

	// Unknown session -> empty non-nil slice.
	msgs, err = mgr.ReadMessages(context.Background(), "codex", "missing", 0, 10)
	if err != nil || msgs == nil || len(msgs) != 0 {
		t.Fatalf("expected non-nil empty slice for missing session, got %#v err=%v", msgs, err)
	}

	// Deleted transcript file -> empty non-nil slice (no error).
	if err := os.Remove(fpath); err != nil {
		t.Fatal(err)
	}
	msgs, err = mgr.ReadMessages(context.Background(), "codex", "p1", 0, 10)
	if err != nil || msgs == nil || len(msgs) != 0 {
		t.Fatalf("expected non-nil empty slice when file deleted, got %#v err=%v", msgs, err)
	}
}

func TestWatcherSendPromptBusyLockAndAbort(t *testing.T) {
	sessDir := t.TempDir()
	projDir := t.TempDir()
	fpath := filepath.Join(sessDir, "rollout-run.jsonl")
	if err := os.WriteFile(fpath, []byte(
		`{"type":"session_meta","payload":{"session_id":"r1","cwd":"`+projDir+`"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"init"}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	// Helper script that sleeps until signalled so we can test busy lock, RPC ctx independence, and abort.
	binPath := filepath.Join(t.TempDir(), "fake-codex.sh")
	script := "#!/bin/sh\nsleep 30\n"
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:        "m1",
		MachineName:      "linux-1",
		AllowedRoots:     []string{projDir},
		EnabledCLIs:      []string{"codex"},
		IdleThresholdSec: 120,
		GraceWindowSec:   1,
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(sessDir, binPath)}, rec.emit)
	defer mgr.Stop()
	mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 0, false }

	mgr.scanAll(context.Background(), true)

	// SendPrompt with a short-lived RPC context that cancels right after SendPrompt returns.
	rpcCtx, rpcCancel := context.WithCancel(context.Background())
	if _, rpcErr := mgr.SendPrompt(rpcCtx, "codex", "r1", "continue work", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt failed: %v", rpcErr)
	}
	rpcCancel()

	// Process must remain alive past the cancelled RPC context!
	time.Sleep(100 * time.Millisecond)
	key := mgr.runs.Key("codex", "r1")
	if !mgr.runs.IsRunning(key) {
		t.Fatalf("managed run was killed when short-lived RPC context cancelled")
	}

	// Second SendPrompt while running must fail with ErrSessionBusy.
	_, busyErr := mgr.SendPrompt(context.Background(), "codex", "r1", "concurrent prompt", nil, runtime.ConfigPatch{})
	if busyErr == nil || busyErr.Code != protocol.ErrSessionBusy {
		t.Fatalf("expected ErrSessionBusy, got %+v", busyErr)
	}

	// AbortSession must terminate the running process cleanly.
	if abortErr := mgr.AbortSession(context.Background(), "codex", "r1"); abortErr != nil {
		t.Fatalf("AbortSession failed: %v", abortErr)
	}
	waitForCondition(t, 5*time.Second, func() bool {
		return !mgr.runs.IsRunning(key)
	}, "managed run to stop after AbortSession")
	// Drain the managed run's onExit callback (which invokes scanAll) before
	// mutating cfg.AllowedRoots so it cannot race on cfg or evict the cached session.
	mgr.bgWG.Wait()

	// Disallowed project root must be rejected even if cached.
	cfg.AllowedRoots = []string{t.TempDir()}
	_, forbidErr := mgr.SendPrompt(context.Background(), "codex", "r1", "blocked", nil, runtime.ConfigPatch{})
	if forbidErr == nil || forbidErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ErrPathForbidden for project outside allowed_roots, got %+v", forbidErr)
	}
}

func TestWatcherStartNestedFSNotifyLiveAppendAndCleanShutdown(t *testing.T) {
	sessDir := t.TempDir()
	projDir := t.TempDir()

	// Pre-existing nested directory (depth 3: 2026/12/02).
	nestedExisting := filepath.Join(sessDir, "2026", "12", "02")
	if err := os.MkdirAll(nestedExisting, 0o755); err != nil {
		t.Fatal(err)
	}
	existingFile := filepath.Join(nestedExisting, "rollout-existing.jsonl")
	if err := os.WriteFile(existingFile, []byte(
		`{"type":"session_meta","payload":{"session_id":"s-exist","cwd":"`+projDir+`"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Hello"}]}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Baseline reply"}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	binPath := filepath.Join(t.TempDir(), "fake-codex-bg.sh")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:        "m1",
		MachineName:      "linux-1",
		AllowedRoots:     []string{projDir},
		EnabledCLIs:      []string{"codex"},
		IdleThresholdSec: 120,
		GraceWindowSec:   1,
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(sessDir, binPath)}, rec.emit)
	mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 0, false }
	mgr.debounceInterval = 80 * time.Millisecond
	mgr.fallbackInterval = 10 * time.Second // force detection via fsnotify, not ticker

	ctx, cancel := context.WithCancel(context.Background())
	startDone := make(chan error, 1)
	go func() {
		startDone <- mgr.Start(ctx)
	}()

	// Wait for initial baseline scan to populate the existing session without unread/notifications.
	waitForCondition(t, 3*time.Second, func() bool {
		mgr.mu.RLock()
		_, ok := mgr.sessions[mgr.runs.Key("codex", "s-exist")]
		mgr.mu.RUnlock()
		return ok
	}, "initial baseline discovery of s-exist")

	if got := rec.snapshot(); len(got) != 0 {
		t.Fatalf("baseline Start must emit 0 events, got %+v", got)
	}

	// Append a live reply to the existing nested transcript -> fsnotify must detect it!
	appendLine(t, existingFile, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Live fsnotify append"}]}}`)

	waitForCondition(t, 3*time.Second, func() bool {
		return rec.countAction("session.turn_completed") >= 1
	}, "fsnotify detection of live append in nested directory")

	// Create a brand new nested directory after Start -> fsnotify.Create must add it and detect writes!
	nestedNew := filepath.Join(sessDir, "2026", "12", "03")
	if err := os.MkdirAll(nestedNew, 0o755); err != nil {
		t.Fatal(err)
	}
	newFile := filepath.Join(nestedNew, "rollout-new.jsonl")
	if err := os.WriteFile(newFile, []byte(
		`{"type":"session_meta","payload":{"session_id":"s-new","cwd":"`+projDir+`"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"New nested"}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	waitForCondition(t, 3*time.Second, func() bool {
		mgr.mu.RLock()
		_, ok := mgr.sessions[mgr.runs.Key("codex", "s-new")]
		mgr.mu.RUnlock()
		return ok
	}, "fsnotify discovery of newly created nested subdir session")

	// Append assistant reply inside the newly created nested subdir.
	prevCount := rec.countAction("session.turn_completed")
	appendLine(t, newFile, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Reply in brand new subdir"}]}}`)
	waitForCondition(t, 3*time.Second, func() bool {
		return rec.countAction("session.turn_completed") > prevCount
	}, "fsnotify detection of append inside newly created nested subdir")

	// Start a managed background run so shutdown verifies AbortAll cleans up child processes.
	if _, rpcErr := mgr.SendPrompt(context.Background(), "codex", "s-new", "long task", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt during Start: %v", rpcErr)
	}
	runKey := mgr.runs.Key("codex", "s-new")
	if !mgr.runs.IsRunning(runKey) {
		t.Fatalf("expected managed run to be active before shutdown")
	}

	// Cancel context -> Start must abort active runs and return cleanly.
	cancel()
	select {
	case err := <-startDone:
		if err != context.Canceled {
			t.Fatalf("expected context.Canceled from Start, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("Start did not shut down cleanly")
	}

	if mgr.runs.IsRunning(runKey) {
		t.Fatalf("expected all managed runs to be aborted on shutdown")
	}
}

func TestWatcherPrunesDisappearedSessionsAndTmuxRouting(t *testing.T) {
	sessDir := t.TempDir()
	projDir := t.TempDir()
	fpath := filepath.Join(sessDir, "rollout-tmux.jsonl")
	if err := os.WriteFile(fpath, []byte(
		`{"type":"session_meta","payload":{"session_id":"t1","cwd":"`+projDir+`"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	mt := &mockTmux{}
	mt.setPanes([]tmux.PaneInfo{{
		PaneID:         "%9",
		SessionName:    "work",
		CurrentCommand: "codex",
		CurrentPath:    projDir,
		Attached:       true,
		ClientIdleSec:  2,
	}})
	rec := &eventRecorder{}
	mgr, _, _ := newTestCodexManager(t, sessDir, projDir, mt, rec)

	// Calling ListSessions before Start must still run initial baseline without unread flood.
	list, err := mgr.ListSessions(context.Background())
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(list) != 1 || list[0].HasUnread || list[0].ControlMode != "local_tmux" || list[0].PaneID != "%9" {
		t.Fatalf("unexpected baseline tmux session: %+v", list)
	}
	if len(rec.snapshot()) != 0 {
		t.Fatalf("expected 0 events on first ListSessions baseline, got %+v", rec.snapshot())
	}

	// SendPrompt and AbortSession route through TmuxBridge for local_tmux sessions.
	if _, rpcErr := mgr.SendPrompt(context.Background(), "codex", "t1", "run tests", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("tmux SendPrompt: %v", rpcErr)
	}
	if rpcErr := mgr.AbortSession(context.Background(), "codex", "t1"); rpcErr != nil {
		t.Fatalf("tmux AbortSession: %v", rpcErr)
	}
	mt.mu.Lock()
	gotPrompts := append([]string(nil), mt.sentPrompt...)
	gotKeys := append([]string(nil), mt.sentKeys...)
	mt.mu.Unlock()
	if len(gotPrompts) != 1 || gotPrompts[0] != "%9:run tests" {
		t.Fatalf("expected tmux SendPrompt to %%9, got %v", gotPrompts)
	}
	if len(gotKeys) != 1 || gotKeys[0] != "%9:C-c" {
		t.Fatalf("expected tmux AbortSession C-c to %%9, got %v", gotKeys)
	}

	// Removing transcript from disk prunes session on next scan.
	if err := os.Remove(fpath); err != nil {
		t.Fatal(err)
	}
	mgr.TriggerScan(context.Background())
	list, err = mgr.ListSessions(context.Background())
	if err != nil {
		t.Fatalf("ListSessions after remove: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("expected disappeared session to be pruned, got %+v", list)
	}
}

func TestWatcherCreateSessionUsesLifecycleContext(t *testing.T) {
	sessDir := t.TempDir()
	projDir := t.TempDir()
	binPath := filepath.Join(t.TempDir(), "fake-codex-new.sh")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m1",
		MachineName:  "linux-1",
		AllowedRoots: []string{projDir},
		EnabledCLIs:  []string{"codex"},
	}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(sessDir, binPath)}, nil)
	mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 0, false }

	// Reject disallowed root.
	if _, rpcErr := mgr.CreateSession(context.Background(), "codex", t.TempDir(), "hello", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ErrPathForbidden, got %+v", rpcErr)
	}

	// CreateSession with short-lived RPC ctx must keep running after RPC ctx cancels.
	rpcCtx, rpcCancel := context.WithCancel(context.Background())
	summary, rpcErr := mgr.CreateSession(rpcCtx, "codex", projDir, "start task", nil, runtime.ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("CreateSession failed: %v", rpcErr)
	}
	rpcCancel()

	if summary == nil || summary.Status != "running" || summary.ControlMode != "managed" || summary.SessionID == "" {
		t.Fatalf("unexpected CreateSession summary: %+v", summary)
	}
	time.Sleep(100 * time.Millisecond)
	tmpKey := mgr.runs.Key("codex", summary.SessionID)
	if !mgr.runs.IsRunning(tmpKey) {
		t.Fatalf("CreateSession managed run died when RPC ctx cancelled")
	}

	if abortErr := mgr.AbortSession(context.Background(), "codex", summary.SessionID); abortErr != nil {
		t.Fatalf("AbortSession(pendingID) failed: %v", abortErr)
	}
	waitForCondition(t, 5*time.Second, func() bool {
		return !mgr.runs.IsRunning(tmpKey)
	}, "pending create run to stop after AbortSession")
}

func TestWatcherStaleTmuxPaneTOCTOU(t *testing.T) {
	sessDir := t.TempDir()
	projDir := t.TempDir()
	fpath := filepath.Join(sessDir, "rollout-stale-tmux.jsonl")
	if err := os.WriteFile(fpath, []byte(
		`{"type":"session_meta","payload":{"session_id":"st1","cwd":"`+projDir+`"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	// Name fake binary "codex" so adapter.BinaryName() == "codex".
	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "codex")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mt := &mockTmux{}
	mt.setPanes([]tmux.PaneInfo{{
		PaneID:         "%10",
		SessionName:    "dev",
		CurrentCommand: "codex",
		CurrentPath:    projDir,
		Attached:       true,
		ClientIdleSec:  2,
	}})

	cfg := &config.Config{
		MachineID:        "m1",
		MachineName:      "linux-1",
		AllowedRoots:     []string{projDir},
		EnabledCLIs:      []string{"codex"},
		IdleThresholdSec: 120,
		GraceWindowSec:   1,
	}
	mgr := NewManager(cfg, st, mt, []adapters.AgentAdapter{codex.New(sessDir, binPath)}, nil)
	mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 0, false }

	mgr.scanAll(context.Background(), true)

	// User exits codex CLI -> pane %10 now runs zsh!
	mt.setPanes([]tmux.PaneInfo{{
		PaneID:         "%10",
		SessionName:    "dev",
		CurrentCommand: "zsh",
		CurrentPath:    projDir,
		Attached:       true,
		ClientIdleSec:  0,
	}})

	// 1. AbortSession MUST NOT send C-c to zsh; must return ErrNotFound.
	abortErr := mgr.AbortSession(context.Background(), "codex", "st1")
	if abortErr == nil || abortErr.Code != protocol.ErrNotFound {
		t.Fatalf("expected ErrNotFound when pane switched to zsh, got %+v", abortErr)
	}
	mt.mu.Lock()
	gotKeys := append([]string(nil), mt.sentKeys...)
	mt.mu.Unlock()
	if len(gotKeys) != 0 {
		t.Fatalf("AbortSession must never send keys to zsh pane, got %v", gotKeys)
	}

	// Re-associate pane %10 with codex, then switch it to zsh before SendPrompt.
	mt.setPanes([]tmux.PaneInfo{{
		PaneID:         "%10",
		SessionName:    "dev",
		CurrentCommand: "codex",
		CurrentPath:    projDir,
		Attached:       true,
		ClientIdleSec:  2,
	}})
	mgr.scanAll(context.Background(), false)

	mt.setPanes([]tmux.PaneInfo{{
		PaneID:         "%10",
		SessionName:    "dev",
		CurrentCommand: "zsh",
		CurrentPath:    projDir,
		Attached:       true,
		ClientIdleSec:  0,
	}})

	// 2. SendPrompt MUST NOT paste into zsh; must fall back cleanly to managed RunFollowUp.
	if _, rpcErr := mgr.SendPrompt(context.Background(), "codex", "st1", "rm -rf /not-for-shell", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt fallback to managed failed: %+v", rpcErr)
	}
	mt.mu.Lock()
	gotPrompts := append([]string(nil), mt.sentPrompt...)
	mt.mu.Unlock()
	if len(gotPrompts) != 0 {
		t.Fatalf("SendPrompt must never paste into zsh pane, got %v", gotPrompts)
	}
	runKey := mgr.runs.Key("codex", "st1")
	if !mgr.runs.IsRunning(runKey) {
		t.Fatalf("expected SendPrompt fallback to start managed run")
	}
	if rpcErr := mgr.AbortSession(context.Background(), "codex", "st1"); rpcErr != nil {
		t.Fatalf("AbortSession on managed fallback run failed: %+v", rpcErr)
	}
	waitForCondition(t, 5*time.Second, func() bool {
		return !mgr.runs.IsRunning(runKey)
	}, "managed fallback run to exit")

	// 3. Pane still running codex but moved to a disallowed directory -> SendPrompt fails closed.
	disallowedDir := t.TempDir()
	mt.setPanes([]tmux.PaneInfo{{
		PaneID:         "%10",
		SessionName:    "dev",
		CurrentCommand: "codex",
		CurrentPath:    projDir,
		Attached:       true,
		ClientIdleSec:  2,
	}})
	mgr.scanAll(context.Background(), false)

	mt.setPanes([]tmux.PaneInfo{{
		PaneID:         "%10",
		SessionName:    "dev",
		CurrentCommand: "codex",
		CurrentPath:    disallowedDir,
		Attached:       true,
		ClientIdleSec:  2,
	}})
	_, forbidErr := mgr.SendPrompt(context.Background(), "codex", "st1", "blocked", nil, runtime.ConfigPatch{})
	if forbidErr == nil || forbidErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ErrPathForbidden when live tmux pane path is disallowed, got %+v", forbidErr)
	}

	// 4. Empty ProjectPath in cached session must be rejected by SendPrompt.
	mgr.mu.Lock()
	cs := mgr.sessions[runKey]
	cs.rec.ProjectPath = ""
	cs.rec.Status = "idle"
	mgr.sessions[runKey] = cs
	mgr.mu.Unlock()

	_, emptyPathErr := mgr.SendPrompt(context.Background(), "codex", "st1", "blocked empty path", nil, runtime.ConfigPatch{})
	if emptyPathErr == nil || emptyPathErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ErrPathForbidden for empty ProjectPath, got %+v", emptyPathErr)
	}
}

func TestWatcherSendPromptCancelsActiveGraceTimer(t *testing.T) {
	sessDir := t.TempDir()
	projDir := t.TempDir()
	fpath := filepath.Join(sessDir, "rollout-grace-sendprompt.jsonl")
	if err := os.WriteFile(fpath, []byte(
		`{"type":"session_meta","payload":{"session_id":"gc1","cwd":"`+projDir+`"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"start"}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	mt := &mockTmux{}
	mt.setPanes([]tmux.PaneInfo{{
		PaneID:         "%11",
		SessionName:    "dev",
		CurrentCommand: "codex",
		CurrentPath:    projDir,
		Attached:       true,
		ClientIdleSec:  5,
	}})
	rec := &eventRecorder{}
	mgr, _, cfg := newTestCodexManager(t, sessDir, projDir, mt, rec)
	cfg.GraceWindowSec = 2

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.scanAll(ctx, true)

	// Assistant replies -> enters 2s grace window.
	appendLine(t, fpath, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"First reply"}]}}`)
	mgr.scanAll(ctx, false)

	// Simulate user stepping away (would notify if grace timer were allowed to expire).
	mt.setPanes([]tmux.PaneInfo{{
		PaneID:         "%11",
		SessionName:    "dev",
		CurrentCommand: "codex",
		CurrentPath:    projDir,
		Attached:       true,
		ClientIdleSec:  40,
	}})

	// SendPrompt must cancel the active grace timer immediately.
	start := time.Now()
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "gc1", "follow up", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt failed: %+v", rpcErr)
	}
	mgr.graceWG.Wait()
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("expected SendPrompt to cancel grace timer immediately, waited %v", elapsed)
	}
	if got := rec.countAction("session.turn_completed"); got != 0 {
		t.Fatalf("cancelled grace timer must not emit stale turn_completed, got %d", got)
	}
}

func TestWatcherGraceWindowLastContentSeqAlignment(t *testing.T) {
	t.Run("mark read at LastContentSeq suppresses grace even when LatestAssistantSeq is higher", func(t *testing.T) {
		sessDir := t.TempDir()
		projDir := t.TempDir()
		fpath := filepath.Join(sessDir, "rollout-seq-align-read.jsonl")
		if err := os.WriteFile(fpath, []byte(
			`{"type":"session_meta","payload":{"session_id":"seq1","cwd":"`+projDir+`"}}`+"\n"+
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"start"}]}}`+"\n",
		), 0o644); err != nil {
			t.Fatal(err)
		}

		mt := &mockTmux{}
		mt.setPanes([]tmux.PaneInfo{{
			PaneID:         "%20",
			SessionName:    "dev",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			Attached:       true,
			ClientIdleSec:  5,
		}})
		rec := &eventRecorder{}
		mgr, st, _ := newTestCodexManager(t, sessDir, projDir, mt, rec)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		mgr.scanAll(ctx, true)

		// Advance LastContentSeq to 2 while status is running, then append duplicate assistant
		// text at seq 3 so rec.LatestAssistantSeq == 3 while st.LastContentSeq remains 2.
		key := mgr.runs.Key("codex", "seq1")
		appendLine(t, fpath, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Repeated reply"}]}}`)
		if _, _, err := st.SyncSessionBaselineOrUpdate("codex", "seq1", 2, "Repeated reply", 1, false, 0); err != nil {
			t.Fatal(err)
		}
		mgr.mu.Lock()
		cs := mgr.sessions[key]
		cs.rec.Status = "running"
		mgr.sessions[key] = cs
		mgr.mu.Unlock()

		appendLine(t, fpath, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Repeated reply"}]}}`)
		mgr.scanAll(ctx, false)

		curSt, err := st.Get("codex", "seq1")
		if err != nil || curSt == nil || curSt.LastContentSeq != 2 {
			t.Fatalf("expected LastContentSeq=2 while LatestAssistantSeq=3, got %+v err=%v", curSt, err)
		}

		// Mark read at LastContentSeq (2) before grace expires; tmux becomes idle.
		if err := st.MarkRead("codex", "seq1", 2); err != nil {
			t.Fatal(err)
		}
		mt.setPanes([]tmux.PaneInfo{{
			PaneID:         "%20",
			SessionName:    "dev",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			Attached:       true,
			ClientIdleSec:  50,
		}})

		mgr.graceWG.Wait()
		if got := rec.countAction("session.turn_completed"); got != 0 {
			t.Fatalf("MarkRead at LastContentSeq=2 must suppress grace notification, got %d", got)
		}
	})

	t.Run("auto-read marks LastContentSeq without overshooting or clobbering newer turn", func(t *testing.T) {
		sessDir := t.TempDir()
		projDir := t.TempDir()
		fpath := filepath.Join(sessDir, "rollout-seq-align-auto.jsonl")
		if err := os.WriteFile(fpath, []byte(
			`{"type":"session_meta","payload":{"session_id":"seq2","cwd":"`+projDir+`"}}`+"\n"+
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"start"}]}}`+"\n",
		), 0o644); err != nil {
			t.Fatal(err)
		}

		mt := &mockTmux{}
		mt.setPanes([]tmux.PaneInfo{{
			PaneID:         "%21",
			SessionName:    "dev",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			Attached:       true,
			ClientIdleSec:  10,
		}})
		rec := &eventRecorder{}
		mgr, st, _ := newTestCodexManager(t, sessDir, projDir, mt, rec)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		mgr.scanAll(ctx, true)

		key := mgr.runs.Key("codex", "seq2")
		appendLine(t, fpath, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Repeated reply"}]}}`)
		if _, _, err := st.SyncSessionBaselineOrUpdate("codex", "seq2", 2, "Repeated reply", 1, false, 0); err != nil {
			t.Fatal(err)
		}
		mgr.mu.Lock()
		cs := mgr.sessions[key]
		cs.rec.Status = "running"
		mgr.sessions[key] = cs
		mgr.mu.Unlock()

		appendLine(t, fpath, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Repeated reply"}]}}`)
		mgr.scanAll(ctx, false)

		// User types locally during grace -> DecisionAutoRead should advance LastReadSeq to targetSeq=2 (NOT 3).
		mt.setPanes([]tmux.PaneInfo{{
			PaneID:         "%21",
			SessionName:    "dev",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			Attached:       true,
			ClientIdleSec:  0,
		}})
		mgr.graceWG.Wait()

		curSt, err := st.Get("codex", "seq2")
		if err != nil || curSt == nil {
			t.Fatalf("state Get: %v", err)
		}
		if curSt.LastReadSeq != 2 {
			t.Fatalf("expected auto-read LastReadSeq=2 (LastContentSeq), got %d", curSt.LastReadSeq)
		}
		if got := rec.countAction("session.turn_completed"); got != 0 {
			t.Fatalf("expected 0 turn_completed on auto-read, got %d", got)
		}
	})
}

func TestWatcherCreateSessionConcurrentAndRemoteOriginCorrelation(t *testing.T) {
	t.Run("concurrent CreateSession calls in same project do not collide", func(t *testing.T) {
		sessDir := t.TempDir()
		projDir := t.TempDir()
		binPath := filepath.Join(t.TempDir(), "fake-codex-concurrent.sh")
		if err := os.WriteFile(binPath, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		cfg := &config.Config{
			MachineID:    "m1",
			MachineName:  "linux-1",
			AllowedRoots: []string{projDir},
			EnabledCLIs:  []string{"codex"},
		}
		mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(sessDir, binPath)}, nil)
		mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 0, false }
		defer mgr.runs.AbortAll()

		s1, err1 := mgr.CreateSession(context.Background(), "codex", projDir, "task 1", nil, runtime.ConfigPatch{})
		if err1 != nil {
			t.Fatalf("first CreateSession failed: %+v", err1)
		}
		s2, err2 := mgr.CreateSession(context.Background(), "codex", projDir, "task 2", nil, runtime.ConfigPatch{})
		if err2 != nil {
			t.Fatalf("second concurrent CreateSession failed: %+v", err2)
		}
		if s1.SessionID == "" || s2.SessionID == "" || s1.SessionID == s2.SessionID {
			t.Fatalf("expected distinct non-empty pending session IDs, got %q and %q", s1.SessionID, s2.SessionID)
		}

		k1 := mgr.runs.Key("codex", s1.SessionID)
		k2 := mgr.runs.Key("codex", s2.SessionID)
		if !mgr.runs.IsRunning(k1) || !mgr.runs.IsRunning(k2) {
			t.Fatalf("expected both concurrent CreateSession runs to be active")
		}

		// Aborting s1 must leave s2 running.
		if abortErr := mgr.AbortSession(context.Background(), "codex", s1.SessionID); abortErr != nil {
			t.Fatalf("AbortSession(s1): %+v", abortErr)
		}
		waitForCondition(t, 5*time.Second, func() bool {
			return !mgr.runs.IsRunning(k1)
		}, "first concurrent CreateSession run to stop")
		if !mgr.runs.IsRunning(k2) {
			t.Fatalf("aborting s1 must not stop s2")
		}
	})

	t.Run("newly discovered session from CreateSession is marked remote-origin and notifies immediately", func(t *testing.T) {
		sessDir := t.TempDir()
		projDir := t.TempDir()
		newTranscript := filepath.Join(sessDir, "rollout-created.jsonl")

		binPath := filepath.Join(t.TempDir(), "fake-codex-writer.sh")
		script := "#!/bin/sh\n" +
			"cat <<'EOF' > '" + newTranscript + "'\n" +
			`{"type":"session_meta","payload":{"session_id":"created-1","cwd":"` + projDir + `"}}` + "\n" +
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"build feature"}]}}` + "\n" +
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Feature built"}]}}` + "\n" +
			"EOF\n"
		if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		cfg := &config.Config{
			MachineID:        "m1",
			MachineName:      "linux-1",
			AllowedRoots:     []string{projDir},
			EnabledCLIs:      []string{"codex"},
			IdleThresholdSec: 120,
			GraceWindowSec:   30, // long grace window: local sessions would NOT notify immediately
		}
		rec := &eventRecorder{}
		mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(sessDir, binPath)}, rec.emit)
		// Active local desktop: local-origin sessions would enter the 30s grace window!
		mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 2, true }

		mgr.InitBaseline(context.Background())

		if _, rpcErr := mgr.CreateSession(context.Background(), "codex", projDir, "build feature", nil, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatalf("CreateSession failed: %+v", rpcErr)
		}

		// Remote-origin correlation must trigger immediate DecisionNotifyNow (well under 30s grace).
		waitForCondition(t, 3*time.Second, func() bool {
			return rec.countAction("session.turn_completed") == 1
		}, "immediate turn_completed for remote CreateSession")

		var gotEv *protocol.TurnCompletedEvent
		for _, ev := range rec.snapshot() {
			if ev.action == "session.turn_completed" {
				if tc, ok := ev.payload.(protocol.TurnCompletedEvent); ok {
					gotEv = &tc
				}
			}
		}
		if gotEv == nil || gotEv.SessionID != "created-1" || !gotEv.Notify || gotEv.Preview != "Feature built" {
			t.Fatalf("unexpected turn_completed event: %+v", gotEv)
		}
	})
}

func TestWatcherReadMessagesRejectsSymlinkSwapOutsideWatchRoots(t *testing.T) {
	sessDir := t.TempDir()
	projDir := t.TempDir()
	fpath := filepath.Join(sessDir, "rollout-symlink.jsonl")
	if err := os.WriteFile(fpath, []byte(
		`{"type":"session_meta","payload":{"session_id":"sym1","cwd":"`+projDir+`"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"safe reply"}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr, _, cfg := newTestCodexManager(t, sessDir, projDir, &mockTmux{}, &eventRecorder{})
	mgr.scanAll(context.Background(), true)

	// Sanity check: readable before swap.
	msgs, err := mgr.ReadMessages(context.Background(), "codex", "sym1", 0, 10)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("expected 2 messages before swap, got len=%d err=%v", len(msgs), err)
	}

	// Post-Discover symlink swap pointing to a file outside WatchRoots().
	outsideFile := filepath.Join(t.TempDir(), "secret.jsonl")
	if err := os.WriteFile(outsideFile, []byte(
		`{"type":"session_meta","payload":{"session_id":"sym1","cwd":"`+projDir+`"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"TOP SECRET"}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(fpath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, fpath); err != nil {
		t.Fatal(err)
	}

	msgs, err = mgr.ReadMessages(context.Background(), "codex", "sym1", 0, 10)
	if err == nil || len(msgs) != 0 {
		t.Fatalf("expected ReadMessages to reject symlink outside WatchRoots, got msgs=%+v err=%v", msgs, err)
	}

	// Restore valid file and verify ProjectPath outside AllowedRoots is also rejected.
	if err := os.Remove(fpath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fpath, []byte(
		`{"type":"session_meta","payload":{"session_id":"sym1","cwd":"`+projDir+`"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.AllowedRoots = []string{t.TempDir()}
	msgs, err = mgr.ReadMessages(context.Background(), "codex", "sym1", 0, 10)
	if err == nil || len(msgs) != 0 {
		t.Fatalf("expected ReadMessages to reject project outside AllowedRoots, got msgs=%+v err=%v", msgs, err)
	}
}

func TestHelperSIGINTProcess(t *testing.T) {
	if os.Getenv("ACTRLS_WATCHER_SIGINT_HELPER") != "1" {
		return
	}
	markerFile := os.Getenv("ACTRLS_WATCHER_SIGINT_MARKER")
	readyFile := os.Getenv("ACTRLS_WATCHER_SIGINT_READY")
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	if readyFile != "" {
		_ = os.WriteFile(readyFile, []byte("ready\n"), 0o644)
	}
	sig := <-sigCh
	if markerFile != "" {
		if sig == syscall.SIGINT {
			_ = os.WriteFile(markerFile, []byte("sigint\n"), 0o644)
		} else {
			_ = os.WriteFile(markerFile, []byte(sig.String()+"\n"), 0o644)
		}
	}
	os.Exit(0)
}

func TestWatcherPreStartRunSurvivesAndShutdownSendsGracefulSIGINT(t *testing.T) {
	sessDir := t.TempDir()
	projDir := t.TempDir()
	tmpDir := t.TempDir()
	readyFile := filepath.Join(tmpDir, "ready.log")
	markerFile := filepath.Join(tmpDir, "signal.log")

	testBin, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	// Wrapper invokes this Go test binary in helper mode so SIGINT handling is
	// deterministic across macOS/Linux without /bin/sh trap quirks.
	binPath := filepath.Join(tmpDir, "fake-codex-sigint.sh")
	script := "#!/bin/sh\n" +
		"export ACTRLS_WATCHER_SIGINT_HELPER=1\n" +
		"export ACTRLS_WATCHER_SIGINT_READY='" + readyFile + "'\n" +
		"export ACTRLS_WATCHER_SIGINT_MARKER='" + markerFile + "'\n" +
		"exec '" + testBin + "' -test.run=^TestHelperSIGINTProcess$\n"
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m1",
		MachineName:  "linux-1",
		AllowedRoots: []string{projDir},
		EnabledCLIs:  []string{"codex"},
	}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(sessDir, binPath)}, nil)
	mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 0, false }

	// Launch a managed run BEFORE Start(ctx) is invoked.
	summary, rpcErr := mgr.CreateSession(context.Background(), "codex", projDir, "pre-start run", nil, runtime.ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("pre-Start CreateSession failed: %+v", rpcErr)
	}
	runKey := mgr.runs.Key("codex", summary.SessionID)

	// Wait until the helper process has installed its SIGINT handler.
	waitForCondition(t, 3*time.Second, func() bool {
		_, statErr := os.Stat(readyFile)
		return statErr == nil
	}, "SIGINT helper ready")

	ctx, cancel := context.WithCancel(context.Background())
	startDone := make(chan error, 1)
	go func() {
		startDone <- mgr.Start(ctx)
	}()

	// Calling Start(ctx) must NOT cancel baseCtx or kill the pre-Start managed run!
	time.Sleep(150 * time.Millisecond)
	if !mgr.runs.IsRunning(runKey) {
		t.Fatalf("Start(ctx) killed a managed run launched before Start")
	}

	// Cancelling Start's ctx must run AbortAll() (delivering graceful SIGINT to -pgid)
	// BEFORE cancelling baseCtx.
	cancel()
	select {
	case err := <-startDone:
		if err != context.Canceled {
			t.Fatalf("expected context.Canceled from Start, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("Start did not shut down cleanly")
	}

	data, err := os.ReadFile(markerFile)
	if err != nil {
		t.Fatalf("expected graceful SIGINT marker file, read error: %v", err)
	}
	if strings.TrimSpace(string(data)) != "sigint" {
		t.Fatalf("expected marker 'sigint', got %q", strings.TrimSpace(string(data)))
	}
}

func TestWatcherSyncAndResyncPrunesDeletedDirs(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "2026", "12")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	fw, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer fw.Close()

	roots := []string{filepath.Clean(root)}
	watched := make(map[string]struct{})
	addWatchTreeWithFilter(fw, root, roots, watched, nil)

	cleanSub := filepath.Clean(sub)
	if _, ok := watched[cleanSub]; !ok {
		t.Fatalf("expected %s to be watched", cleanSub)
	}

	// Remove subdir and verify syncWatchTreesWithFilter prunes the dead entry.
	if err := os.RemoveAll(filepath.Join(root, "2026")); err != nil {
		t.Fatal(err)
	}
	syncWatchTreesWithFilter(fw, roots, watched, nil)
	if _, ok := watched[cleanSub]; ok {
		t.Fatalf("expected deleted dir %s to be pruned from watched map", cleanSub)
	}
	if _, ok := watched[filepath.Clean(root)]; !ok {
		t.Fatalf("expected existing root %s to remain watched", root)
	}

	// Recreate subdir and verify resyncWatchTreesWithFilter re-adds it cleanly.
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	resyncWatchTreesWithFilter(fw, roots, watched, nil)
	if _, ok := watched[cleanSub]; !ok {
		t.Fatalf("expected recreated dir %s to be re-watched after resync", cleanSub)
	}
}

func TestWatcherAutomatedSuppressionEverRemoteExemptionAndPinned(t *testing.T) {
	sessDir := t.TempDir()
	projDir := t.TempDir()
	rec := &eventRecorder{}
	mgr, st, _ := newTestCodexManager(t, sessDir, projDir, &mockTmux{}, rec)
	ctx := context.Background()

	// Initial empty baseline.
	mgr.scanAll(ctx, true)

	// 1. A2A codex review subagent session arrives after startup -> must stay IsAutomated=true,
	// HasUnread=false, Status=idle, and emit zero session.turn_completed notifications.
	reviewPath := filepath.Join(sessDir, "rollout-a2a.jsonl")
	if err := os.WriteFile(reviewPath, []byte(
		`{"type":"session_meta","payload":{"id":"a2a-1","cwd":"`+projDir+`","originator":"codex_exec","source":{"subagent":"review"}}}`+"\n"+
			`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Review diff"}]}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"No issues"}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Remote ACtrls-initiated codex_exec session (ever_remote=true) -> must be exempted
	// from IsAutomated, trigger HasUnread=true + turn_completed, and carry Pinned=true.
	if err := st.MarkRemoteOrigin("codex", "remote-exec-1", true); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPinned("codex", "remote-exec-1", true); err != nil {
		t.Fatal(err)
	}
	remotePath := filepath.Join(sessDir, "rollout-remote.jsonl")
	if err := os.WriteFile(remotePath, []byte(
		`{"type":"session_meta","payload":{"id":"remote-exec-1","cwd":"`+projDir+`","originator":"codex_exec","source":"exec"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Run migrations"}]}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Migrations complete"}]}}`+"\n"+
			`{"type":"event_msg","payload":{"type":"task_complete"}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr.scanAll(ctx, false)

	list, err := mgr.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	byID := make(map[string]protocol.SessionSummary, len(list))
	for _, s := range list {
		byID[s.SessionID] = s
	}

	a2a := byID["a2a-1"]
	if !a2a.IsAutomated || a2a.HasUnread || a2a.Status != "idle" {
		t.Fatalf("expected A2A session automated/read/idle, got %+v", a2a)
	}

	rem := byID["remote-exec-1"]
	if rem.IsAutomated || !rem.HasUnread || !rem.Pinned {
		t.Fatalf("expected remote-exec session human/unread/pinned, got %+v", rem)
	}

	if got := rec.countAction("session.turn_completed"); got != 1 {
		t.Fatalf("expected exactly 1 turn_completed (only for remote-exec-1), got %d", got)
	}
}

func TestWatcherTmuxPaneDoesNotHijackOtherOrRemoteSessions(t *testing.T) {
	sessDir := t.TempDir()
	projDir := t.TempDir()
	outLog := filepath.Join(t.TempDir(), "followup.log")

	// Fake CLI binary that logs follow-up invocations so we verify SendPrompt uses managed CLI instead of tmux.
	fakeCLI := filepath.Join(t.TempDir(), "codex")
	script := "#!/bin/sh\necho \"$*\" >> " + outLog + "\n"
	if err := os.WriteFile(fakeCLI, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	oldPath := filepath.Join(sessDir, "rollout-old.jsonl")
	newPath := filepath.Join(sessDir, "rollout-new.jsonl")
	remotePath := filepath.Join(sessDir, "rollout-remote.jsonl")

	writeCodex := func(p, id, text string, mtime time.Time) {
		content := `{"type":"session_meta","payload":{"session_id":"` + id + `","cwd":"` + projDir + `"}}` + "\n" +
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}}` + "\n" +
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}}` + "\n"
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, mtime, mtime)
	}

	now := time.Now()
	writeCodex(oldPath, "sess-old", "old reply", now.Add(-2*time.Hour))
	writeCodex(newPath, "sess-local-newest", "local reply", now.Add(-10*time.Minute))
	writeCodex(remotePath, "sess-remote-created", "option 1 or 2", now)

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.MarkCreatedRemotely("codex", "sess-remote-created"); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		MachineID:        "m1",
		MachineName:      "mac-mini",
		AllowedRoots:     []string{projDir},
		EnabledCLIs:      []string{"codex"},
		IdleThresholdSec: 120,
		GraceWindowSec:   1,
	}

	// Case 1: Pane %2 explicitly bound to sess-old (like `agy --conversation=c5e92523`).
	mt := &mockTmux{}
	mt.setPanes([]tmux.PaneInfo{{
		PaneID:         "%2",
		SessionName:    "ac",
		CurrentCommand: "codex",
		CurrentPath:    projDir,
		Attached:       true,
		ClientIdleSec:  5,
		BoundSessionID: "sess-old",
	}})

	mgr := NewManager(cfg, st, mt, []adapters.AgentAdapter{codex.New(sessDir, fakeCLI)}, nil)
	mgr.scanAll(context.Background(), true)

	list, err := mgr.ListSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]protocol.SessionSummary, len(list))
	for _, s := range list {
		byID[s.SessionID] = s
	}
	if byID["sess-old"].ControlMode != "local_tmux" || byID["sess-old"].PaneID != "%2" {
		t.Fatalf("explicitly bound sess-old must attach to %%2, got %+v", byID["sess-old"])
	}
	if byID["sess-remote-created"].ControlMode != "managed" || byID["sess-remote-created"].PaneID != "" {
		t.Fatalf("remote-created session must stay managed, got %+v", byID["sess-remote-created"])
	}
	if byID["sess-local-newest"].ControlMode != "managed" || byID["sess-local-newest"].PaneID != "" {
		t.Fatalf("other local session must NOT share pane %%2, got %+v", byID["sess-local-newest"])
	}

	// Sending a prompt to sess-remote-created MUST use managed CLI, NEVER tmux pane %2!
	if _, rpcErr := mgr.SendPrompt(context.Background(), "codex", "sess-remote-created", "按照方案一", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt to sess-remote-created failed: %+v", rpcErr)
	}
	waitForCondition(t, 3*time.Second, func() bool {
		b, err := os.ReadFile(outLog)
		return err == nil && strings.Contains(string(b), "sess-remote-created")
	}, "managed RunFollowUp to execute for sess-remote-created")

	mt.mu.Lock()
	gotPrompts := append([]string(nil), mt.sentPrompt...)
	mt.mu.Unlock()
	if len(gotPrompts) != 0 {
		t.Fatalf("expected 0 tmux prompts injected into %%2, got %v", gotPrompts)
	}

	// Case 2: Unbound pane %9 (BoundSessionID == "") binds 1-to-1 ONLY to sess-local-newest,
	// NEVER to sess-remote-created or sess-old.
	mt.setPanes([]tmux.PaneInfo{{
		PaneID:         "%9",
		SessionName:    "dev",
		CurrentCommand: "codex",
		CurrentPath:    projDir,
		Attached:       true,
		ClientIdleSec:  5,
	}})
	mgr.scanAll(context.Background(), false)
	list2, err := mgr.ListSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byID2 := make(map[string]protocol.SessionSummary, len(list2))
	for _, s := range list2 {
		byID2[s.SessionID] = s
	}
	if byID2["sess-local-newest"].ControlMode != "local_tmux" || byID2["sess-local-newest"].PaneID != "%9" {
		t.Fatalf("unbound pane %%9 should bind to newest local session, got %+v", byID2["sess-local-newest"])
	}
	if byID2["sess-remote-created"].ControlMode != "managed" || byID2["sess-remote-created"].PaneID != "" {
		t.Fatalf("remote-created session must NEVER be hijacked by unbound pane, got %+v", byID2["sess-remote-created"])
	}
	if byID2["sess-old"].ControlMode != "managed" || byID2["sess-old"].PaneID != "" {
		t.Fatalf("older local session must NOT share pane %%9, got %+v", byID2["sess-old"])
	}
}

func TestWatcherCreateSessionValidatesDirectoryAndSensitivePath(t *testing.T) {
	base := t.TempDir()
	projDir := filepath.Join(base, "real-proj")
	sshDir := filepath.Join(base, ".ssh")
	for _, d := range []string{projDir, sshDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkToSSH := filepath.Join(base, "ssh-link")
	if err := os.Symlink(sshDir, linkToSSH); err != nil {
		t.Fatal(err)
	}
	linkToProj := filepath.Join(base, "proj-link")
	if err := os.Symlink(projDir, linkToProj); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(base, "notes.txt")
	if err := os.WriteFile(filePath, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m_root_create",
		AllowedRoots: config.DefaultAllowedRoots(),
		EnabledCLIs:  []string{"codex"},
	}
	ad := codex.New(t.TempDir(), "true")
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{ad}, nil)

	if _, rpcErr := mgr.CreateSession(context.Background(), "codex", ".", "hi", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for relative path, got %+v", rpcErr)
	}
	if _, rpcErr := mgr.CreateSession(context.Background(), "codex", sshDir, "hi", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for .ssh, got %+v", rpcErr)
	}
	if _, rpcErr := mgr.CreateSession(context.Background(), "codex", linkToSSH, "hi", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for symlink to .ssh, got %+v", rpcErr)
	}
	if _, rpcErr := mgr.CreateSession(context.Background(), "codex", filePath, "hi", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for non-dir file, got %+v", rpcErr)
	}
	if _, rpcErr := mgr.CreateSession(context.Background(), "codex", filepath.Join(base, "missing-dir"), "hi", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrNotFound {
		t.Fatalf("expected ERR_NOT_FOUND for missing dir, got %+v", rpcErr)
	}

	// Symlink to allowed project directory canonicalizes ProjectPath and sets RunningSince.
	realProj, err := filepath.EvalSymlinks(projDir)
	if err != nil {
		t.Fatal(err)
	}
	summary, rpcErr := mgr.CreateSession(context.Background(), "codex", linkToProj, "hello", nil, runtime.ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("CreateSession(linkToProj) failed: %+v", rpcErr)
	}
	if summary.ProjectPath != realProj {
		t.Fatalf("expected canonical ProjectPath=%q, got %q", realProj, summary.ProjectPath)
	}
	if summary.RunningSince <= 0 {
		t.Fatalf("expected RunningSince > 0 on pending CreateSession summary, got %d", summary.RunningSince)
	}
}

func TestWatcherAgyExtraDBWatchAndKimiSameStepAppendAndMarkReadNotify(t *testing.T) {
	base := t.TempDir()
	projDir := filepath.Join(base, "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Setup agy brain dir + conversation_summaries.db in parent dir + noisy steps/ dir.
	agyParent := filepath.Join(base, "agy-home")
	brainRoot := filepath.Join(agyParent, "brain")
	logsDir := filepath.Join(brainRoot, "conv-1", ".system_generated", "logs")
	stepsDir := filepath.Join(brainRoot, "conv-1", ".system_generated", "steps", "1")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stepsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tp := filepath.Join(logsDir, "transcript.jsonl")
	if err := os.WriteFile(tp, []byte(`{"type":"USER_INPUT","content":"Check status","created_at":"2026-12-12T10:00:00Z"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(agyParent, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		PRAGMA journal_mode=WAL;
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			workspace_uris TEXT NOT NULL DEFAULT '[]',
			status TEXT NOT NULL DEFAULT '',
			parent_conversation_id TEXT NOT NULL DEFAULT '',
			nesting_depth INTEGER NOT NULL DEFAULT 0,
			last_modified_time TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO conversation_summaries VALUES
			('conv-1', 'Status Test', '["file://` + filepath.ToSlash(projDir) + `"]', 'CASCADE_RUN_STATUS_IDLE', '', 0, '2026-12-12 10:00:00+00:00');
	`); err != nil {
		t.Fatal(err)
	}

	// Setup kimi session dir.
	kimiBase := filepath.Join(base, "kimi-home")
	kimiSessDir := filepath.Join(kimiBase, "sessions", "wd1", "s1")
	kimiWireDir := filepath.Join(kimiSessDir, "agents", "main")
	if err := os.MkdirAll(kimiWireDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kimiBase, "session_index.jsonl"),
		[]byte(`{"sessionId":"k-1","workDir":"`+projDir+`","sessionDir":"`+kimiSessDir+`"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	kimiWire := filepath.Join(kimiWireDir, "wire.jsonl")
	if err := os.WriteFile(kimiWire, []byte(
		`{"type":"turn.prompt","time":1700000001,"input":[{"type":"text","text":"Hi kimi"}]}`+"\n"+
			`{"type":"context.append_loop_event","time":1700000002,"event":{"type":"content.part","stepUuid":"step-1","part":{"type":"text","text":"Part one."}}}`+"\n"+
			`{"type":"turn.end","time":1700000003}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(base, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rec := &eventRecorder{}
	cfg := &config.Config{
		MachineID:        "m1",
		MachineName:      "mac",
		AllowedRoots:     []string{projDir},
		EnabledCLIs:      []string{"agy", "kimi-code"},
		IdleThresholdSec: 120,
		GraceWindowSec:   1,
	}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{
		agy.New(brainRoot, "agy"),
		kimi.New(kimiBase, "kimi"),
	}, rec.emit)
	mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 0, false }
	mgr.debounceInterval = 60 * time.Millisecond
	mgr.fallbackInterval = 15 * time.Second // force fsnotify, never wait for fallback ticker

	// Verify stepsDir is pruned by shouldWatchDir.
	if mgr.shouldWatchDir(filepath.Clean(stepsDir)) {
		t.Fatalf("expected agy steps dir %q to be pruned from watch tree", stepsDir)
	}

	ctx, cancel := context.WithCancel(context.Background())
	startDone := make(chan error, 1)
	go func() { startDone <- mgr.Start(ctx) }()
	defer func() {
		cancel()
		<-startDone
	}()

	waitForCondition(t, 3*time.Second, func() bool {
		_, okAgy := mgr.getCachedSession("agy:conv-1")
		_, okKimi := mgr.getCachedSession("kimi-code:k-1")
		return okAgy && okKimi
	}, "initial agy and kimi baseline discovery")

	// 1. Update conversation_summaries.db status IDLE -> RUNNING (without touching transcript.jsonl).
	if _, err := db.Exec(`UPDATE conversation_summaries SET status = 'CASCADE_RUN_STATUS_RUNNING', last_modified_time = ? WHERE conversation_id = 'conv-1'`,
		time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 3*time.Second, func() bool {
		for _, ev := range rec.snapshot() {
			if ev.action == "session.updated" {
				if sum, ok := ev.payload.(protocol.SessionSummary); ok && sum.AgentType == "agy" && sum.SessionID == "conv-1" && sum.Status == "running" {
					return true
				}
			}
		}
		return false
	}, "fsnotify detection of agy conversation_summaries.db status=running")

	// 2. Append second chunk to kimi-code with SAME stepUuid -> must emit session.updated with new ContentHash and HasUnread=true.
	appendLine(t, kimiWire, `{"type":"context.append_loop_event","time":1700000004,"event":{"type":"content.part","stepUuid":"step-1","part":{"type":"text","text":"Final paragraph."}}}`)
	var kimiHash string
	waitForCondition(t, 3*time.Second, func() bool {
		for _, ev := range rec.snapshot() {
			if ev.action == "session.updated" {
				if sum, ok := ev.payload.(protocol.SessionSummary); ok && sum.AgentType == "kimi-code" && sum.SessionID == "k-1" && sum.HasUnread && strings.Contains(sum.Preview, "Final paragraph.") {
					kimiHash = sum.ContentHash
					return true
				}
			}
		}
		return false
	}, "kimi-code same-step append emitting session.updated with HasUnread=true")
	if kimiHash == "" {
		t.Fatalf("expected non-empty ContentHash in SessionSummary")
	}

	// 3. MarkRead + NotifySessionStateChanged must emit session.updated with HasUnread=false.
	rec.reset()
	if err := st.MarkRead("kimi-code", "k-1", 2); err != nil {
		t.Fatal(err)
	}
	if !mgr.NotifySessionStateChanged(ctx, "kimi-code", "k-1") {
		t.Fatalf("expected NotifySessionStateChanged to return true for cached session")
	}
	waitForCondition(t, 2*time.Second, func() bool {
		for _, ev := range rec.snapshot() {
			if ev.action == "session.updated" {
				if sum, ok := ev.payload.(protocol.SessionSummary); ok && sum.AgentType == "kimi-code" && sum.SessionID == "k-1" && !sum.HasUnread {
					return true
				}
			}
		}
		return false
	}, "NotifySessionStateChanged emitting session.updated with HasUnread=false")
}

type stubNativeDriver struct {
	agent   string
	mu      sync.Mutex
	cb      runtime.DriverCallbacks
	prompts []string
	inputs  []runtime.PromptInput
	cfg     protocol.SessionConfigState
}

func (s *stubNativeDriver) AgentType() string                    { return s.agent }
func (s *stubNativeDriver) Available(_ config.CLIPolicy) bool    { return true }
func (s *stubNativeDriver) SetCallbacks(cb runtime.DriverCallbacks) { s.mu.Lock(); s.cb = cb; s.mu.Unlock() }
func (s *stubNativeDriver) ListCatalog(_ context.Context, _ config.CLIPolicy, _ string) (*protocol.CLICatalog, error) {
	return &protocol.CLICatalog{
		AgentType:       s.agent,
		NativeSupported: true,
		DefaultModel:    "gpt-6.2-sol",
		Models:          []protocol.ModelOption{{ID: "gpt-6.2-sol", Name: "GPT-6.2-Sol"}},
	}, nil
}
func (s *stubNativeDriver) OpenSession(_ context.Context, req runtime.OpenSessionRequest) (*runtime.ActiveSessionSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sid := req.SessionID
	if sid == "" {
		sid = "native-created-1"
	}
	s.cfg = protocol.SessionConfigState{
		PermissionMode:  "default",
		CurrentModel:    "gpt-6.2-sol",
		AvailableModels: []protocol.ModelOption{{ID: "gpt-6.2-sol", Name: "GPT-6.2-Sol"}},
		RuntimeActive:   true,
	}
	if req.Patch.PermissionMode != nil {
		s.cfg.PermissionMode = *req.Patch.PermissionMode
	}
	return &runtime.ActiveSessionSnapshot{SessionID: sid, Config: s.cfg}, nil
}
func (s *stubNativeDriver) UpdateConfig(_ context.Context, _ string, patch runtime.ConfigPatch, _ config.CLIPolicy) (*protocol.SessionConfigState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if patch.PermissionMode != nil {
		s.cfg.PermissionMode = *patch.PermissionMode
	}
	if patch.Model != nil {
		s.cfg.CurrentModel = *patch.Model
	}
	cp := s.cfg
	return &cp, nil
}
func (s *stubNativeDriver) SendPrompt(_ context.Context, _ string, input runtime.PromptInput, _ *runtime.ConfigPatch, _ config.CLIPolicy) error {
	s.mu.Lock()
	s.prompts = append(s.prompts, input.Text)
	s.inputs = append(s.inputs, input)
	s.mu.Unlock()
	return nil
}
func (s *stubNativeDriver) RespondInteraction(_ context.Context, _ string, _ runtime.InteractionResponse) error {
	return nil
}
func (s *stubNativeDriver) CancelTurn(_ context.Context, _ string) error   { return nil }
func (s *stubNativeDriver) CloseSession(_ context.Context, _ string) error   { return nil }
func (s *stubNativeDriver) EvictIdleProcess(_ context.Context, _ time.Duration) {}
func (s *stubNativeDriver) Shutdown(_ context.Context) error                 { return nil }

func TestWatcherNativeRuntimeAndTakeoverStickiness(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sf := filepath.Join(codexDir, "rollout-native-1.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"native-1","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"world"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sf, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mt := &mockTmux{
		panes: []tmux.PaneInfo{{
			PaneID:         "%7",
			SessionName:    "work",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			BoundSessionID: "native-1",
		}},
	}
	cfg := &config.Config{
		MachineID:    "m-nat",
		MachineName:  "nat-box",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
		CLIPolicies: map[string]config.CLIPolicy{
			"codex": {AllowFullAccess: true},
		},
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, mt, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, rec.emit)

	drv := &stubNativeDriver{agent: "codex"}
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnSessionUpdated: func(ctx context.Context, agentType, sessionID string) {
			mgr.NotifySessionStateChanged(ctx, agentType, sessionID)
		},
	})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	// Initially bound to local_tmux %7 -> SetSessionConfig must reject until taken over.
	list, err := mgr.ListSessions(ctx)
	if err != nil || len(list) != 1 || list[0].ControlMode != "local_tmux" || list[0].PaneID != "%7" {
		t.Fatalf("expected initial local_tmux binding, got %+v err=%v", list, err)
	}
	full := "full-access"
	if _, rpcErr := mgr.SetSessionConfig(ctx, "codex", "native-1", projDir, runtime.ConfigPatch{PermissionMode: &full}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST before native takeover, got %+v", rpcErr)
	}

	// Explicit TakeoverNative switches to control_mode="native" and persists stickiness across rescans!
	summary, rpcErr := mgr.TakeoverNative(ctx, "codex", "native-1", projDir)
	if rpcErr != nil || summary.ControlMode != "native" || summary.PaneID != "" {
		t.Fatalf("TakeoverNative unexpected: sum=%+v err=%+v", summary, rpcErr)
	}

	// Rescan while %7 is STILL alive -> must remain native, NEVER revert to local_tmux!
	mgr.scanAll(ctx, false)
	list2, _ := mgr.ListSessions(ctx)
	if len(list2) != 1 || list2[0].ControlMode != "native" || list2[0].PaneID != "" {
		t.Fatalf("expected native takeover stickiness across rescans, got %+v", list2)
	}

	// Now SetSessionConfig & SendPrompt route cleanly to native driver (not tmux).
	if _, rpcErr := mgr.SetSessionConfig(ctx, "codex", "native-1", projDir, runtime.ConfigPatch{PermissionMode: &full}); rpcErr != nil {
		t.Fatalf("SetSessionConfig after takeover failed: %+v", rpcErr)
	}
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "native-1", "do native work", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt native failed: %+v", rpcErr)
	}
	if len(mt.sentPrompt) != 0 || len(drv.prompts) != 1 || drv.prompts[0] != "do native work" {
		t.Fatalf("expected prompt routed to native driver instead of tmux: tmux=%+v native=%+v", mt.sentPrompt, drv.prompts)
	}

	// Simulate waiting_input interaction -> SessionSummary must surface status="waiting_input" & count=1.
	drv.cb.OnInteractionRequested(runtime.SessionKey{AgentType: "codex", SessionID: "native-1"}, protocol.PendingInteraction{
		InteractionID: "int-w1",
		Kind:          "approval",
		Title:         "Run go test",
	})
	list3, _ := mgr.ListSessions(ctx)
	if len(list3) != 1 || list3[0].Status != "waiting_input" || list3[0].PendingInteractionCount != 1 {
		t.Fatalf("expected waiting_input overlay in summary, got %+v", list3)
	}
}

func TestWatcherStaleDiskRunningReconciledByRuntimeAndAbort(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Unclosed task_started makes codex adapter report disk status="running" within stale window.
	sf := filepath.Join(codexDir, "rollout-stale-1.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"stale-1","cwd":"` + projDir + `"}}`,
		`{"type":"event_msg","payload":{"type":"task_started"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"stuck task"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sf, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-stale",
		MachineName:  "stale-box",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
		CLIPolicies: map[string]config.CLIPolicy{
			"codex": {AllowFullAccess: true},
		},
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, rec.emit)

	drv := &stubNativeDriver{agent: "codex"}
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnSessionUpdated: func(ctx context.Context, agentType, sessionID string) {
			mgr.NotifySessionStateChanged(ctx, agentType, sessionID)
		},
		OnTurnFinished: func(ctx context.Context, agentType, sessionID string, turnErr error) {
			if turnErr != nil {
				mgr.MarkNativeTurnFailed(ctx, agentType, sessionID, turnErr.Error())
			} else {
				mgr.ClearNativeTurnError(agentType, sessionID)
			}
			mgr.TriggerScan(ctx)
		},
	})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	// 1. Before native runtime opens the session, disk heuristic shows "running".
	list0, _ := mgr.ListSessions(ctx)
	if len(list0) != 1 || list0[0].Status != "running" {
		t.Fatalf("expected initial disk heuristic status=running, got %+v", list0)
	}

	// 2. AbortSession on stale disk "running" with no live process must clear it instead of failing with ERR_NOT_FOUND.
	if rpcErr := mgr.AbortSession(ctx, "codex", "stale-1"); rpcErr != nil {
		t.Fatalf("expected AbortSession to clear stale running state, got %+v", rpcErr)
	}
	mgr.scanAll(ctx, false)
	list1, _ := mgr.ListSessions(ctx)
	if len(list1) != 1 || list1[0].Status != "idle" {
		t.Fatalf("expected status=idle to persist across rescan after stale abort, got %+v", list1)
	}

	// 3. SendPrompt must succeed now that stale running is cleared, and when turn finishes,
	// authoritative native runtime status="idle" must override stale disk "running" on rescan!
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "stale-1", "next prompt", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt after stale abort failed: %+v", rpcErr)
	}
	drv.cb.OnTurnFinished(runtime.SessionKey{AgentType: "codex", SessionID: "stale-1"}, runtime.TurnOutcomeFromError("t1", nil))
	mgr.scanAll(ctx, false)
	list2, _ := mgr.ListSessions(ctx)
	if len(list2) != 1 || list2[0].Status != "idle" {
		t.Fatalf("expected authoritative runtime idle to override stale disk running, got %+v", list2)
	}
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "stale-1", "follow up", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt while runtime idle (despite stale disk running) failed: %+v", rpcErr)
	}

	// 4. Native process exit/crash removes session from runtime; MarkNativeTurnFailed + TriggerScan
	// must keep status="error" rather than reverting to stale disk "running".
	drv.cb.OnProcessExited("codex", []string{"stale-1"}, errors.New("acp exited"))
	list3, _ := mgr.ListSessions(ctx)
	if len(list3) != 1 || list3[0].Status != "error" {
		t.Fatalf("expected status=error after process crash despite stale disk running, got %+v", list3)
	}
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "stale-1", "recover after crash", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt after process crash failed: %+v", rpcErr)
	}
}

func TestWatcherGetSessionLiveStateReconcilesStaleDiskRunning(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sf := filepath.Join(codexDir, "rollout-stale-2.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"stale-2","cwd":"` + projDir + `"}}`,
		`{"type":"event_msg","payload":{"type":"task_started"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"stuck task 2"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sf, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-stale-2",
		MachineName:  "stale-box-2",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, rec.emit)
	drv := &stubNativeDriver{agent: "codex"}
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnSessionUpdated: func(ctx context.Context, agentType, sessionID string) {
			mgr.NotifySessionStateChanged(ctx, agentType, sessionID)
		},
	})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	// Opening live state lazily opens the native runtime session (idle) and reconciles stale disk running.
	live, rpcErr := mgr.GetSessionLiveState(ctx, "codex", "stale-2")
	if rpcErr != nil || live.Status != "idle" || !live.Config.RuntimeActive {
		t.Fatalf("unexpected live state: %+v err=%+v", live, rpcErr)
	}
	list, _ := mgr.ListSessions(ctx)
	if len(list) != 1 || list[0].Status != "idle" {
		t.Fatalf("expected status=idle after GetSessionLiveState opened idle runtime, got %+v", list)
	}
}

func TestWatcherMultimodalAttachmentsValidationAndBudget(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		name := filepath.Join(projDir, "f"+string(rune('0'+i))+".txt")
		if err := os.WriteFile(name, []byte(strings.Repeat("a", 60*1024)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(projDir, ".env"), []byte("SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}

	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sf := filepath.Join(codexDir, "rollout-mm-1.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"mm-1","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"init"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ready"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sf, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	pub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MachineID:       "m-mm",
		MachineName:     "mm-box",
		OwnerPubKey:     crypto.EncodePublicKey(pub),
		Mode:            config.ModeControl,
		AllowedRoots:    []string{root},
		EnabledCLIs:     []string{"codex"},
		SecretDenyGlobs: config.DefaultSecretDenyGlobs(),
	}
	g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	fileSvc := files.NewService(g, cfg.SecretDenyGlobs)

	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, nil)
	mgr.SetFileResolver(fileSvc)
	drv := &stubNativeDriver{agent: "codex"}
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
		0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
		0x42, 0x60, 0x82,
	}
	pngB64 := base64.StdEncoding.EncodeToString(pngBytes)

	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "mm-1", "spoof", []protocol.PromptAttachment{
		{Type: "image", MIMEType: "image/jpeg", DataBase64: pngB64},
	}, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for mismatched MIME, got %+v", rpcErr)
	}

	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "mm-1", "padded", []protocol.PromptAttachment{
		{Type: "image", MIMEType: "image/png", DataBase64: pngB64[:8] + "\n\n\n" + pngB64[8:]},
	}, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for newline-padded base64, got %+v", rpcErr)
	}

	tooMany := make([]protocol.PromptAttachment, 5)
	for i := range tooMany {
		tooMany[i] = protocol.PromptAttachment{Type: "image", MIMEType: "image/png", DataBase64: pngB64}
	}
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "mm-1", "", tooMany, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for >4 images, got %+v", rpcErr)
	}

	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "mm-1", "read env", []protocol.PromptAttachment{
		{Type: "project_file", Path: ".env"},
	}, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for .env attachment, got %+v", rpcErr)
	}

	atts := []protocol.PromptAttachment{
		{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "shot.png"},
		{Type: "project_file", Path: "f1.txt"},
		{Type: "project_file", Path: "f2.txt"},
		{Type: "project_file", Path: "f3.txt"},
		{Type: "project_file", Path: "f4.txt"},
		{Type: "project_file", Path: "f5.txt"},
	}
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "mm-1", "", atts, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("expected valid multimodal prompt to succeed, got %+v", rpcErr)
	}
	drv.mu.Lock()
	got := drv.inputs[len(drv.inputs)-1]
	drv.mu.Unlock()
	if len(got.Images) != 1 || len(got.Files) != 5 {
		t.Fatalf("unexpected resolved attachments: images=%d files=%d", len(got.Images), len(got.Files))
	}
	for i := 0; i < 4; i++ {
		if got.Files[i].Mode != "embedded" {
			t.Fatalf("expected file[%d] embedded within 256 KiB budget, got %q", i, got.Files[i].Mode)
		}
	}
	if got.Files[4].Mode != "link" {
		t.Fatalf("expected file[4] downgraded to link after 256 KiB budget, got %q", got.Files[4].Mode)
	}
}

func TestBotAndACPChildSessionInboxIsolation(t *testing.T) {
	t.Run("bot session stays automated even while running in native runtime", func(t *testing.T) {
		sessDir := t.TempDir()
		projDir := t.TempDir()
		fpath := filepath.Join(sessDir, "rollout-bot.jsonl")
		if err := os.WriteFile(fpath, []byte(
			`{"type":"session_meta","payload":{"session_id":"bot-sess-1","cwd":"`+projDir+`"}}`+"\n"+
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"bot prompt"}]}}`+"\n",
		), 0o644); err != nil {
			t.Fatal(err)
		}

		rec := &eventRecorder{}
		mgr, st, cfg := newTestCodexManager(t, sessDir, projDir, &mockTmux{}, rec)
		mgr.SetBotSessionLookup(func(agentType, sessionID string) bool {
			return agentType == "codex" && sessionID == "bot-sess-1"
		})
		drv := &stubNativeDriver{agent: "codex"}
		rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{})
		mgr.SetRuntime(rtMgr)

		ctx := context.Background()
		mgr.scanAll(ctx, true)

		// Simulate bot session actively running in native runtime.
		if rpcErr := rtMgr.SendPrompt(ctx, "codex", "bot-sess-1", projDir, runtime.PromptInput{Text: "do work"}, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatalf("rtMgr.SendPrompt: %+v", rpcErr)
		}
		mgr.scanAll(ctx, false)

		sessions, err := mgr.ListSessions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(sessions) != 1 {
			t.Fatalf("expected 1 session, got %d", len(sessions))
		}
		if !sessions[0].IsAutomated || !sessions[0].IsBot {
			t.Fatalf("expected bot session IsAutomated=true and IsBot=true even when active in runtime, got %+v", sessions[0])
		}
		if sessions[0].HasUnread {
			t.Fatalf("expected bot session HasUnread=false, got %+v", sessions[0])
		}

		// Finish turn with new assistant content -> must NOT emit turn_completed or mark unread.
		appendLine(t, fpath, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"bot finished"}]}}`)
		mgr.scanAll(ctx, false)

		if got := rec.countAction("session.turn_completed"); got != 0 {
			t.Fatalf("expected 0 session.turn_completed for bot session, got %d", got)
		}
		sessions, _ = mgr.ListSessions(ctx)
		if !sessions[0].IsAutomated || !sessions[0].IsBot || sessions[0].HasUnread {
			t.Fatalf("expected bot session to remain automated, is_bot=true & read after reply, got %+v", sessions[0])
		}
	})

	t.Run("newly spawned CLI session in project with active native runtime turn is marked automated", func(t *testing.T) {
		sessDir := t.TempDir()
		projDir := t.TempDir()
		parentPath := filepath.Join(sessDir, "rollout-parent.jsonl")
		if err := os.WriteFile(parentPath, []byte(
			`{"type":"session_meta","payload":{"session_id":"parent-1","cwd":"`+projDir+`"}}`+"\n"+
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"review repo"}]}}`+"\n",
		), 0o644); err != nil {
			t.Fatal(err)
		}

		rec := &eventRecorder{}
		mgr, st, cfg := newTestCodexManager(t, sessDir, projDir, &mockTmux{}, rec)
		drv := &stubNativeDriver{agent: "codex"}
		rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{})
		mgr.SetRuntime(rtMgr)

		ctx := context.Background()
		mgr.scanAll(ctx, true)

		// Parent session starts a native runtime turn in projDir (simulating ACP turn running `kimi -p`).
		if rpcErr := rtMgr.SendPrompt(ctx, "codex", "parent-1", projDir, runtime.PromptInput{Text: "run kimi review"}, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatalf("rtMgr.SendPrompt: %+v", rpcErr)
		}

		// Child non-tmux CLI session suddenly appears in projDir while parent is active.
		childPath := filepath.Join(sessDir, "rollout-child.jsonl")
		if err := os.WriteFile(childPath, []byte(
			`{"type":"session_meta","payload":{"session_id":"child-review-1","cwd":"`+projDir+`"}}`+"\n"+
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Review git diff"}]}}`+"\n"+
				`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"No blocking issues."}]}}`+"\n",
		), 0o644); err != nil {
			t.Fatal(err)
		}

		mgr.scanAll(ctx, false)

		sessions, err := mgr.ListSessions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var parent, child *protocol.SessionSummary
		for i := range sessions {
			switch sessions[i].SessionID {
			case "parent-1":
				parent = &sessions[i]
			case "child-review-1":
				child = &sessions[i]
			}
		}
		if parent == nil || child == nil {
			t.Fatalf("expected both parent and child sessions, got %+v", sessions)
		}
		if parent.IsAutomated || parent.IsBot {
			t.Fatalf("expected parent session IsAutomated=false and IsBot=false, got %+v", parent)
		}
		if !child.IsAutomated || child.IsBot {
			t.Fatalf("expected child CLI session spawned during active native turn to have IsAutomated=true and IsBot=false, got %+v", child)
		}
		if child.HasUnread {
			t.Fatalf("expected child CLI session HasUnread=false, got %+v", child)
		}
		if got := rec.countAction("session.turn_completed"); got != 0 {
			t.Fatalf("expected 0 session.turn_completed for child CLI session, got %d", got)
		}
	})
}

type blockingMockAdapter struct {
	name          string
	watchRoots    []string
	records       []adapters.SessionRecord
	discoverCalls atomic.Int32
	onDiscover    func(ctx context.Context, call int32) ([]adapters.SessionRecord, error)
}

func (a *blockingMockAdapter) Name() string         { return a.name }
func (a *blockingMockAdapter) BinaryName() string   { return a.name }
func (a *blockingMockAdapter) WatchRoots() []string { return a.watchRoots }
func (a *blockingMockAdapter) Discover(ctx context.Context, _ []string) ([]adapters.SessionRecord, error) {
	call := a.discoverCalls.Add(1)
	if a.onDiscover != nil {
		return a.onDiscover(ctx, call)
	}
	return append([]adapters.SessionRecord(nil), a.records...), nil
}
func (a *blockingMockAdapter) ParseSessionFile(string) (*adapters.SessionRecord, error) {
	return nil, errors.New("not implemented")
}
func (a *blockingMockAdapter) RunFollowUp(context.Context, adapters.SessionRecord, string, adapters.PromptOptions) (*exec.Cmd, error) {
	return nil, errors.New("not implemented")
}
func (a *blockingMockAdapter) RunNewSession(context.Context, string, string, adapters.PromptOptions) (*exec.Cmd, error) {
	return nil, errors.New("not implemented")
}

func TestWatcherListSessionsNonBlockingDuringSlowScan(t *testing.T) {
	projDir := t.TempDir()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var slowEnterOnce sync.Once
	slowEntered := make(chan struct{})
	slowRelease := make(chan struct{})
	baseRec := adapters.SessionRecord{
		AgentType:               "codex",
		SessionID:               "snap-1",
		Title:                   "Snapshot Session",
		ProjectPath:             projDir,
		Status:                  "idle",
		UpdatedAt:               time.Now().Unix(),
		LatestUserSeq:           1,
		LatestAssistantSeq:      2,
		LatestAssistantMarkdown: "ready",
	}
	adp := &blockingMockAdapter{
		name:    "codex",
		records: []adapters.SessionRecord{baseRec},
		onDiscover: func(ctx context.Context, call int32) ([]adapters.SessionRecord, error) {
			if call == 1 {
				return []adapters.SessionRecord{baseRec}, nil
			}
			slowEnterOnce.Do(func() { close(slowEntered) })
			select {
			case <-slowRelease:
				return []adapters.SessionRecord{baseRec}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}

	cfg := &config.Config{
		MachineID:    "m-nonblock",
		MachineName:  "dev-box",
		AllowedRoots: []string{projDir},
		EnabledCLIs:  []string{"codex"},
	}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{adp}, nil)
	mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 0, false }

	// 1. Complete initial baseline scan.
	mgr.InitBaseline(context.Background())
	if !mgr.isBaselined() {
		t.Fatalf("expected manager to be baselined after InitBaseline")
	}

	// 2. Start a slow background scan that holds the scan lock until slowRelease is closed.
	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		mgr.TriggerScan(context.Background())
	}()

	select {
	case <-slowEntered:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for slow background scan to acquire scan lock")
	}

	// 3. ListSessions must serve from the in-memory snapshot in milliseconds without blocking on scanSem or calling Discover.
	start := time.Now()
	listCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	list, err := mgr.ListSessions(listCtx)
	elapsed := time.Since(start)
	if err != nil {
		close(slowRelease)
		<-scanDone
		t.Fatalf("ListSessions during slow scan failed: %v", err)
	}
	if elapsed > 100*time.Millisecond {
		close(slowRelease)
		<-scanDone
		t.Fatalf("ListSessions blocked during slow scan: took %v", elapsed)
	}
	if len(list) != 1 || list[0].SessionID != "snap-1" {
		close(slowRelease)
		<-scanDone
		t.Fatalf("unexpected snapshot sessions: %+v", list)
	}
	if calls := adp.discoverCalls.Load(); calls != 2 {
		close(slowRelease)
		<-scanDone
		t.Fatalf("expected ListSessions not to trigger an extra Discover call (want 2, got %d)", calls)
	}

	// 4. Pre-cancelled ctx on a baselined manager still returns ctx.Err() immediately.
	cancelledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, err := mgr.ListSessions(cancelledCtx); !errors.Is(err, context.Canceled) {
		close(slowRelease)
		<-scanDone
		t.Fatalf("expected context.Canceled for pre-cancelled ctx, got %v", err)
	}

	close(slowRelease)
	select {
	case <-scanDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("slow background scan did not exit after release")
	}
}

func TestWatcherUnbaselinedListSessionsCtxCancelAndNoLeak(t *testing.T) {
	t.Run("waiting behind another goroutine slow baseline cancels promptly", func(t *testing.T) {
		projDir := t.TempDir()
		st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		var baselineEnterOnce sync.Once
		baselineEntered := make(chan struct{})
		baselineRelease := make(chan struct{})
		rec := adapters.SessionRecord{
			AgentType:               "codex",
			SessionID:               "base-1",
			Title:                   "Baseline Session",
			ProjectPath:             projDir,
			Status:                  "idle",
			UpdatedAt:               time.Now().Unix(),
			LatestUserSeq:           1,
			LatestAssistantSeq:      2,
			LatestAssistantMarkdown: "done",
		}
		adp := &blockingMockAdapter{
			name: "codex",
			onDiscover: func(ctx context.Context, _ int32) ([]adapters.SessionRecord, error) {
				baselineEnterOnce.Do(func() { close(baselineEntered) })
				select {
				case <-baselineRelease:
					return []adapters.SessionRecord{rec}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}
		cfg := &config.Config{
			MachineID:    "m-unbase",
			MachineName:  "dev-box",
			AllowedRoots: []string{projDir},
			EnabledCLIs:  []string{"codex"},
		}
		mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{adp}, nil)
		mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 0, false }

		// Kick off slow initial baseline in background.
		initDone := make(chan struct{})
		go func() {
			defer close(initDone)
			mgr.InitBaseline(context.Background())
		}()

		select {
		case <-baselineEntered:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for baseline scan to start")
		}

		// Concurrent ListSessions with short timeout must return DeadlineExceeded promptly without leaking a goroutine.
		type listResult struct {
			list []protocol.SessionSummary
			err  error
		}
		resCh := make(chan listResult, 1)
		start := time.Now()
		go func() {
			shortCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
			defer cancel()
			list, err := mgr.ListSessions(shortCtx)
			resCh <- listResult{list: list, err: err}
		}()

		select {
		case res := <-resCh:
			elapsed := time.Since(start)
			if !errors.Is(res.err, context.DeadlineExceeded) {
				close(baselineRelease)
				<-initDone
				t.Fatalf("expected context.DeadlineExceeded, got list=%+v err=%v", res.list, res.err)
			}
			if elapsed > 500*time.Millisecond {
				close(baselineRelease)
				<-initDone
				t.Fatalf("ListSessions did not return promptly on timeout: %v", elapsed)
			}
		case <-time.After(1 * time.Second):
			close(baselineRelease)
			<-initDone
			t.Fatalf("ListSessions leaked/hung while waiting for unbaselined scan")
		}

		// Release baseline; subsequent ListSessions must succeed immediately.
		close(baselineRelease)
		select {
		case <-initDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("InitBaseline did not finish after release")
		}

		list, err := mgr.ListSessions(context.Background())
		if err != nil {
			t.Fatalf("ListSessions after baseline completed failed: %v", err)
		}
		if len(list) != 1 || list[0].SessionID != "base-1" {
			t.Fatalf("expected base-1 after baseline, got %+v", list)
		}
	})

	t.Run("cancelled initial baseline does not mark manager baselined", func(t *testing.T) {
		projDir := t.TempDir()
		st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rec := adapters.SessionRecord{
			AgentType:               "codex",
			SessionID:               "retry-1",
			Title:                   "Retry Baseline",
			ProjectPath:             projDir,
			Status:                  "idle",
			UpdatedAt:               time.Now().Unix(),
			LatestUserSeq:           1,
			LatestAssistantSeq:      2,
			LatestAssistantMarkdown: "ok",
		}
		adp := &blockingMockAdapter{
			name: "codex",
			onDiscover: func(ctx context.Context, call int32) ([]adapters.SessionRecord, error) {
				if call == 1 {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return []adapters.SessionRecord{rec}, nil
			},
		}
		cfg := &config.Config{
			MachineID:    "m-retry",
			MachineName:  "dev-box",
			AllowedRoots: []string{projDir},
			EnabledCLIs:  []string{"codex"},
		}
		mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{adp}, nil)
		mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 0, false }

		// First ListSessions times out during Discover; must return DeadlineExceeded and stay unbaselined.
		shortCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		start := time.Now()
		list, err := mgr.ListSessions(shortCtx)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded on cancelled first baseline, got list=%+v err=%v", list, err)
		}
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("first ListSessions did not abort promptly: %v", time.Since(start))
		}
		if mgr.isBaselined() {
			t.Fatalf("manager must NOT be marked baselined when initial baseline was cancelled")
		}
		select {
		case <-mgr.baselineDone:
			t.Fatalf("baselineDone channel must NOT be closed after cancelled baseline")
		default:
		}

		// Subsequent ListSessions must run baseline to completion and mark baselined.
		list, err = mgr.ListSessions(context.Background())
		if err != nil {
			t.Fatalf("second ListSessions failed: %v", err)
		}
		if !mgr.isBaselined() {
			t.Fatalf("expected manager to be baselined after successful ListSessions")
		}
		if len(list) != 1 || list[0].SessionID != "retry-1" {
			t.Fatalf("expected retry-1 after successful baseline, got %+v", list)
		}
	})
}

func TestWatcherScanLockCtxCancelPromptly(t *testing.T) {
	projDir := t.TempDir()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	scanEntered := make(chan struct{})
	scanRelease := make(chan struct{})
	adp := &blockingMockAdapter{
		name: "codex",
		onDiscover: func(ctx context.Context, call int32) ([]adapters.SessionRecord, error) {
			if call == 1 {
				close(scanEntered)
				select {
				case <-scanRelease:
					return nil, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, nil
		},
	}
	cfg := &config.Config{
		MachineID:    "m-scanlock",
		MachineName:  "dev-box",
		AllowedRoots: []string{projDir},
		EnabledCLIs:  []string{"codex"},
	}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{adp}, nil)
	mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 0, false }

	holderDone := make(chan struct{})
	go func() {
		defer close(holderDone)
		mgr.scanAll(context.Background(), false)
	}()

	select {
	case <-scanEntered:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for holder scan to enter Discover")
	}

	// Concurrent scanAll(ctx, false), TriggerScan(ctx), and scanAllOrBaseline(ctx) must all exit promptly on ctx cancel.
	var wg sync.WaitGroup
	waiters := []struct {
		name string
		fn   func(ctx context.Context)
	}{
		{"scanAll", func(ctx context.Context) { mgr.scanAll(ctx, false) }},
		{"TriggerScan", func(ctx context.Context) { mgr.TriggerScan(ctx) }},
		{"scanAllOrBaseline", func(ctx context.Context) { mgr.scanAllOrBaseline(ctx) }},
	}

	for _, w := range waiters {
		wg.Add(1)
		go func(name string, fn func(context.Context)) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
			defer cancel()
			start := time.Now()
			fn(ctx)
			if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
				t.Errorf("%s blocked too long after ctx cancellation: %v", name, elapsed)
			}
		}(w.name, w.fn)
	}

	waitersDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(waitersDone)
	}()

	select {
	case <-waitersDone:
	case <-time.After(1 * time.Second):
		close(scanRelease)
		<-holderDone
		t.Fatalf("one or more scan waiters stayed stuck after ctx cancellation")
	}

	// Release holder and verify clean exit.
	close(scanRelease)
	select {
	case <-holderDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("holder scan did not exit after release")
	}

	// Also verify zero-value Manager initializes scan lock lazily and race-free.
	var zeroMgr Manager
	var zWG sync.WaitGroup
	for i := 0; i < 4; i++ {
		zWG.Add(1)
		go func() {
			defer zWG.Done()
			if zeroMgr.acquireScanLock(context.Background()) {
				zeroMgr.releaseScanLock()
			}
		}()
	}
	zWG.Wait()
}

func TestWatcherNewManagerEmptyEnabledCLIsFailClosed(t *testing.T) {
	adapter := &blockingMockAdapter{name: "codex"}
	mgr := NewManager(&config.Config{
		MachineID:   "m-empty",
		EnabledCLIs: nil,
	}, nil, &mockTmux{}, []adapters.AgentAdapter{adapter}, nil)
	if len(mgr.adapters) != 0 {
		t.Fatalf("expected empty enabled_clis to fail closed with 0 adapters, got %d", len(mgr.adapters))
	}
}

func TestWatcherDeduplicatesCollidingSessionIDsWithoutUnreadPingPong(t *testing.T) {
	base := t.TempDir()
	projDir := filepath.Join(base, "Sasiki")
	outsideDir := filepath.Join(base, "Outside")
	for _, d := range []string{projDir, outsideDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	st, err := store.Open(filepath.Join(base, "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Intentionally put the disallowed and automated colliding records BEFORE the human root record
	// to verify deduplication filters allowed paths first and deterministically prefers the human record.
	collidingRecs := []adapters.SessionRecord{
		{
			AgentType:               "codex",
			SessionID:               "dup-1",
			ProjectPath:             outsideDir,
			FilePath:                filepath.Join(base, "0-outside.jsonl"),
			Status:                  "idle",
			UpdatedAt:               9999999999,
			LatestUserSeq:           1,
			LatestAssistantSeq:      2,
			LatestAssistantMarkdown: "Outside reply",
		},
		{
			AgentType:               "codex",
			SessionID:               "dup-1",
			ProjectPath:             projDir,
			FilePath:                filepath.Join(base, "1-subagent.jsonl"),
			Status:                  "idle",
			IsAutomated:             true,
			UpdatedAt:               2000,
			LatestUserSeq:           1,
			LatestAssistantSeq:      2,
			LatestAssistantMarkdown: "Subagent conflicting reply",
		},
		{
			AgentType:               "codex",
			SessionID:               "dup-1",
			ProjectPath:             projDir,
			FilePath:                filepath.Join(base, "2-root.jsonl"),
			Status:                  "idle",
			IsAutomated:             false,
			UpdatedAt:               1000,
			LatestUserSeq:           1,
			LatestAssistantSeq:      2,
			LatestAssistantMarkdown: "Root human reply",
		},
	}

	adapter := &blockingMockAdapter{
		name: "codex",
		onDiscover: func(_ context.Context, _ int32) ([]adapters.SessionRecord, error) {
			out := make([]adapters.SessionRecord, len(collidingRecs))
			copy(out, collidingRecs)
			return out, nil
		},
	}

	var emittedMu sync.Mutex
	var emitted []string
	mgr := NewManager(&config.Config{
		MachineID:    "m-dup",
		EnabledCLIs:  []string{"codex"},
		AllowedRoots: []string{projDir},
	}, st, &mockTmux{}, []adapters.AgentAdapter{adapter}, func(_ context.Context, action string, _ any) error {
		emittedMu.Lock()
		emitted = append(emitted, action)
		emittedMu.Unlock()
		return nil
	})

	ctx := context.Background()
	mgr.scanAll(ctx, true)
	for i := 0; i < 3; i++ {
		mgr.scanAll(ctx, false)
	}

	emittedMu.Lock()
	eventCount := len(emitted)
	emittedMu.Unlock()
	if eventCount != 0 {
		t.Fatalf("expected 0 session.updated events across repeated scans with colliding records, got %d", eventCount)
	}

	key := mgr.runs.Key("codex", "dup-1")
	mgr.mu.RLock()
	cs, ok := mgr.sessions[key]
	mgr.mu.RUnlock()
	if !ok {
		t.Fatalf("expected session %q in cache", key)
	}
	if cs.rec.FilePath != filepath.Join(base, "2-root.jsonl") {
		t.Fatalf("expected human root record to win deduplication, got FilePath=%q", cs.rec.FilePath)
	}
	if cs.effectiveAutomated || cs.hasUnread {
		t.Fatalf("expected effectiveAutomated=false hasUnread=false, got auto=%v unread=%v", cs.effectiveAutomated, cs.hasUnread)
	}

	// Verify ScanSessionNow picks the exact same canonical allowed human record when cache is empty.
	mgr.mu.Lock()
	delete(mgr.sessions, key)
	mgr.mu.Unlock()
	mgr.ScanSessionNow(ctx, "codex", "dup-1")
	mgr.mu.RLock()
	cs2, ok := mgr.sessions[key]
	mgr.mu.RUnlock()
	if !ok {
		t.Fatalf("expected ScanSessionNow to populate %q", key)
	}
	if cs2.rec.FilePath != filepath.Join(base, "2-root.jsonl") {
		t.Fatalf("ScanSessionNow picked wrong record: got FilePath=%q", cs2.rec.FilePath)
	}
}

func TestPreferDiscoveredRecordTieBreakers(t *testing.T) {
	base := adapters.SessionRecord{
		AgentType:          "codex",
		SessionID:          "s1",
		IsAutomated:        false,
		UpdatedAt:          100,
		LatestAssistantSeq: 5,
		LatestUserSeq:      4,
		FilePath:           "/tmp/b.jsonl",
	}

	cases := []struct {
		name string
		a    adapters.SessionRecord
		b    adapters.SessionRecord
		want bool
	}{
		{
			name: "non-automated beats automated",
			a:    base,
			b:    func() adapters.SessionRecord { r := base; r.IsAutomated = true; r.UpdatedAt = 999; return r }(),
			want: true,
		},
		{
			name: "primary root beats isolated AppDataDir",
			a:    base,
			b:    func() adapters.SessionRecord { r := base; r.AppDataDir = "/tmp/orca"; r.UpdatedAt = 999; return r }(),
			want: true,
		},
		{
			name: "newer UpdatedAt wins",
			a:    func() adapters.SessionRecord { r := base; r.UpdatedAt = 200; return r }(),
			b:    base,
			want: true,
		},
		{
			name: "higher LatestAssistantSeq wins on equal UpdatedAt",
			a:    func() adapters.SessionRecord { r := base; r.LatestAssistantSeq = 6; return r }(),
			b:    base,
			want: true,
		},
		{
			name: "non-empty FilePath beats empty FilePath",
			a:    base,
			b:    func() adapters.SessionRecord { r := base; r.FilePath = ""; return r }(),
			want: true,
		},
		{
			name: "lexicographically smaller non-empty FilePath breaks full tie",
			a:    func() adapters.SessionRecord { r := base; r.FilePath = "/tmp/a.jsonl"; return r }(),
			b:    base,
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := preferDiscoveredRecord(tc.a, tc.b); got != tc.want {
				t.Fatalf("preferDiscoveredRecord(a, b) = %v, want %v", got, tc.want)
			}
			if got := preferDiscoveredRecord(tc.b, tc.a); got == tc.want {
				t.Fatalf("expected antisymmetry for preferDiscoveredRecord(b, a): got %v", got)
			}
		})
	}
}
