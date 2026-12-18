package watcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/adapters/agy"
	"github.com/66Ronghua99/Hydra/internal/agent/adapters/codex"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestWatcherMarkNativeTurnFailedPersistsErrorAndClearsOnRetry(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sf := filepath.Join(codexDir, "rollout-err-1.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"err-1","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}`,
		`{"type":"event_msg","payload":{"type":"task_complete"}}`,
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
		MachineID:    "m-err",
		MachineName:  "err-box",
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

	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "err-1", "do work", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt failed: %+v", rpcErr)
	}

	// Simulate process crash during active turn (deletes runtime session, fires OnTurnFinished -> MarkNativeTurnFailed + TriggerScan).
	drv.cb.OnProcessExited("codex", []string{"err-1"}, errors.New("API stream disconnected: Bearer topsecret_1234567890 EOF"))

	list, err := mgr.ListSessions(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("unexpected sessions: %+v err=%v", list, err)
	}
	if list[0].Status != "error" {
		t.Fatalf("expected status=error after crash + rescan, got %+v", list[0])
	}
	if !strings.Contains(list[0].LastError, "EOF") || strings.Contains(list[0].LastError, "topsecret_1234567890") {
		t.Fatalf("expected sanitized last_error containing EOF, got %q", list[0].LastError)
	}
	if list[0].LastErrorAt == 0 {
		t.Fatalf("expected non-zero last_error_at")
	}

	// Subsequent retry clears error immediately.
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "err-1", "continue", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("retry SendPrompt failed: %+v", rpcErr)
	}
	list2, _ := mgr.ListSessions(ctx)
	if len(list2) != 1 || list2[0].Status != "running" || list2[0].LastError != "" {
		t.Fatalf("expected running with cleared error on retry, got %+v", list2)
	}

	drv.cb.OnTurnFinished(runtime.SessionKey{AgentType: "codex", SessionID: "err-1"}, runtime.TurnOutcomeFromError("t2", nil))
	list3, _ := mgr.ListSessions(ctx)
	if len(list3) != 1 || list3[0].Status != "idle" || list3[0].LastError != "" {
		t.Fatalf("expected idle with empty error after clean completion, got %+v", list3)
	}
}

func TestWatcherGetSessionLiveStatePreservesDiskErrorUntilRetry(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	brainRoot := filepath.Join(t.TempDir(), "brain")
	logsDir := filepath.Join(brainRoot, "conv-err-1", ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := strings.Join([]string{
		`{"type":"USER_INPUT","content":"fix bug","project_path":"` + projDir + `","created_at":"2026-12-14T10:00:00Z"}`,
		`{"type":"ERROR_MESSAGE","content":"API error (attempt 8/8): Post https://api.example.com: EOF","created_at":"2026-12-14T10:02:00Z"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(transcript), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-agy",
		MachineName:  "agy-box",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"agy"},
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{agy.New(brainRoot, "agy")}, rec.emit)
	drv := &stubNativeDriver{agent: "agy"}
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnSessionUpdated: func(ctx context.Context, agentType, sessionID string) {
			mgr.NotifySessionStateChanged(ctx, agentType, sessionID)
		},
	})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	// Opening the session in Web UI triggers GetSessionLiveState (which lazily opens the runtime).
	// The disk-recorded ERROR_MESSAGE must remain visible rather than being overwritten to idle!
	live, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "conv-err-1")
	if rpcErr != nil {
		t.Fatalf("GetSessionLiveState failed: %+v", rpcErr)
	}
	if live.Status != "error" || !strings.Contains(live.LastError, "API error (attempt 8/8)") {
		t.Fatalf("expected disk error preserved in GetSessionLiveState, got %+v", live)
	}
	list, _ := mgr.ListSessions(ctx)
	if len(list) != 1 || list[0].Status != "error" || !strings.Contains(list[0].LastError, "EOF") {
		t.Fatalf("expected disk error preserved in ListSessions, got %+v", list)
	}
	if list[0].LastContentSeq != 0 {
		t.Fatalf("expected LastContentSeq=0 (ERROR_MESSAGE must not increment content seq), got %d", list[0].LastContentSeq)
	}
}

func TestWatcherFastFailureAfterDiskUserPromptPreservesErrorUntilRecovery(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sf := filepath.Join(codexDir, "rollout-err-fast-1.jsonl")
	baseFixture := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"err-fast-1","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}`,
		`{"type":"event_msg","payload":{"type":"task_complete"}}`,
	}, "\n") + "\n"
	now := time.Unix(1_700_000_100, 0)
	if err := os.WriteFile(sf, []byte(baseFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sf, now, now); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-err-fast",
		MachineName:  "err-fast-box",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, rec.emit)
	mgr.nowFunc = func() time.Time { return now }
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

	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "err-fast-1", "do work", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt failed: %+v", rpcErr)
	}

	// Simulate CLI writing the new user prompt to disk (advancing LatestUserSeq) before crashing,
	// without any intermediate watcher scan updating the cached LatestUserSeq baseline.
	now = now.Add(5 * time.Second)
	withPrompt := baseFixture + `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"do work"}]}}` + "\n"
	if err := os.WriteFile(sf, []byte(withPrompt), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sf, now, now); err != nil {
		t.Fatal(err)
	}

	// Process crashes immediately after writing user prompt; OnTurnFinished triggers MarkNativeTurnFailed + TriggerScan.
	drv.cb.OnProcessExited("codex", []string{"err-fast-1"}, errors.New("API stream disconnected: unexpected EOF"))

	list, err := mgr.ListSessions(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("unexpected sessions: %+v err=%v", list, err)
	}
	if list[0].Status != "error" || !strings.Contains(list[0].LastError, "unexpected EOF") || list[0].LastErrorAt != now.Unix() {
		t.Fatalf("expected error preserved after fast failure with disk user prompt, got %+v", list[0])
	}

	// Even if file mtime later advances without any new user/assistant messages, the synced baseline keeps the error.
	laterTouch := now.Add(10 * time.Second)
	if err := os.Chtimes(sf, laterTouch, laterTouch); err != nil {
		t.Fatal(err)
	}
	mgr.TriggerScan(ctx)
	list2, _ := mgr.ListSessions(ctx)
	if len(list2) != 1 || list2[0].Status != "error" || !strings.Contains(list2[0].LastError, "unexpected EOF") {
		t.Fatalf("expected error preserved across mtime-only touch, got %+v", list2)
	}

	// A genuinely new post-error disk recovery clears the error.
	recoveryTime := now.Add(20 * time.Second)
	recovered := withPrompt +
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"recovered output"}]}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"task_complete"}}` + "\n"
	if err := os.WriteFile(sf, []byte(recovered), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sf, recoveryTime, recoveryTime); err != nil {
		t.Fatal(err)
	}
	mgr.TriggerScan(ctx)
	list3, _ := mgr.ListSessions(ctx)
	if len(list3) != 1 || list3[0].Status != "idle" || list3[0].LastError != "" || list3[0].LastErrorAt != 0 {
		t.Fatalf("expected error cleared after post-error disk recovery, got %+v", list3)
	}
}

func TestWatcherLazyRuntimeOpenAndRescanPreservesOpenDiskTurnError(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sf := filepath.Join(codexDir, "rollout-err-open-1.jsonl")
	baseFixture := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"err-open-1","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}`,
		`{"type":"event_msg","payload":{"type":"task_complete"}}`,
	}, "\n") + "\n"
	now := time.Now().Truncate(time.Second)
	if err := os.WriteFile(sf, []byte(baseFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sf, now, now); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-err-open",
		MachineName:  "err-open-box",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, rec.emit)
	mgr.nowFunc = func() time.Time { return now }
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

	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "err-open-1", "long task", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt failed: %+v", rpcErr)
	}

	// Write open-turn marker + user prompt to disk so codex adapter discovers status="running".
	openTurn := baseFixture +
		`{"type":"event_msg","payload":{"type":"task_started"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"long task"}]}}` + "\n"
	if err := os.WriteFile(sf, []byte(openTurn), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sf, now, now); err != nil {
		t.Fatal(err)
	}

	// Process crashes mid-turn: removes runtime overlay and records nativeErrors + staleRunning.
	drv.cb.OnProcessExited("codex", []string{"err-open-1"}, errors.New("upstream 502 Bad Gateway"))

	list1, _ := mgr.ListSessions(ctx)
	if len(list1) != 1 || list1[0].Status != "error" || !strings.Contains(list1[0].LastError, "502 Bad Gateway") {
		t.Fatalf("expected status=error after mid-turn crash, got %+v", list1)
	}

	// User opens session in Web UI -> GetSessionLiveState lazily re-opens runtime (HasExecutedTurn=false, Status=idle).
	rec.mu.Lock()
	eventsBeforeOpen := len(rec.events)
	rec.mu.Unlock()

	live, rpcErr := mgr.GetSessionLiveState(ctx, "codex", "err-open-1")
	if rpcErr != nil {
		t.Fatalf("GetSessionLiveState failed: %+v", rpcErr)
	}
	if live.Status != "error" || !strings.Contains(live.LastError, "502 Bad Gateway") {
		t.Fatalf("expected error preserved in GetSessionLiveState, got %+v", live)
	}

	// Next periodic watcher scan sees lazy idle overlay + stale disk status="running".
	// It must NOT overwrite status to "idle" or drop LastError.
	mgr.TriggerScan(ctx)

	list2, _ := mgr.ListSessions(ctx)
	if len(list2) != 1 || list2[0].Status != "error" || !strings.Contains(list2[0].LastError, "502 Bad Gateway") || list2[0].LastErrorAt == 0 {
		t.Fatalf("expected error preserved after lazy runtime open + TriggerScan, got %+v", list2)
	}

	live2, rpcErr := mgr.GetSessionLiveState(ctx, "codex", "err-open-1")
	if rpcErr != nil {
		t.Fatalf("second GetSessionLiveState failed: %+v", rpcErr)
	}
	if live2.Status != "error" || !strings.Contains(live2.LastError, "502 Bad Gateway") {
		t.Fatalf("expected error preserved in subsequent GetSessionLiveState, got %+v", live2)
	}

	rec.mu.Lock()
	postOpenEvents := append([]recordedEvent(nil), rec.events[eventsBeforeOpen:]...)
	rec.mu.Unlock()
	for _, ev := range postOpenEvents {
		if ev.action == "session.updated" {
			if summary, ok := ev.payload.(protocol.SessionSummary); ok && summary.Status == "idle" {
				t.Fatalf("unexpected session.updated with status=idle hiding error banner: %+v", summary)
			}
		}
	}

	// Retry clears the error, and clean completion transitions cleanly to idle.
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "err-open-1", "retry", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("retry SendPrompt failed: %+v", rpcErr)
	}
	drv.cb.OnTurnFinished(runtime.SessionKey{AgentType: "codex", SessionID: "err-open-1"}, runtime.TurnOutcomeFromError("t2", nil))
	list3, _ := mgr.ListSessions(ctx)
	if len(list3) != 1 || list3[0].Status != "idle" || list3[0].LastError != "" || list3[0].LastErrorAt != 0 {
		t.Fatalf("expected clean idle after retry completion, got %+v", list3)
	}
}

func TestWatcherDismissErrorPersistsAcrossScansRestartsAndAlertsOnNewError(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	brainRoot := filepath.Join(t.TempDir(), "brain")
	logsDir := filepath.Join(brainRoot, "conv-dismiss-1", ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(logsDir, "transcript.jsonl")
	transcript1 := strings.Join([]string{
		`{"type":"USER_INPUT","content":"fix bug","project_path":"` + projDir + `","created_at":"2026-12-14T10:00:00Z"}`,
		`{"type":"ERROR_MESSAGE","content":"API error (attempt 8/8): unexpected EOF","created_at":"2026-12-14T10:02:00Z"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcriptPath, []byte(transcript1), 0o644); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		MachineID:    "m-dismiss",
		MachineName:  "dismiss-box",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"agy"},
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{agy.New(brainRoot, "agy")}, rec.emit)
	now := time.Date(2026, 12, 14, 10, 3, 0, 0, time.UTC)
	mgr.nowFunc = func() time.Time { return now }
	drv := &stubNativeDriver{agent: "agy"}
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnSessionUpdated: func(ctx context.Context, agentType, sessionID string) {
			mgr.NotifySessionStateChanged(ctx, agentType, sessionID)
		},
	})
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	// Confirm disk error is initially surfaced.
	list0, _ := mgr.ListSessions(ctx)
	if len(list0) != 1 || list0[0].Status != "error" || !strings.Contains(list0[0].LastError, "unexpected EOF") {
		t.Fatalf("expected initial disk error, got %+v", list0)
	}

	// Dismiss the error: persists watermark, clears cache, emits session.updated immediately.
	rec.mu.Lock()
	evStart := len(rec.events)
	rec.mu.Unlock()

	if err := mgr.DismissSessionError(ctx, "agy", "conv-dismiss-1"); err != nil {
		t.Fatalf("DismissSessionError failed: %v", err)
	}

	list1, _ := mgr.ListSessions(ctx)
	if len(list1) != 1 || list1[0].Status != "idle" || list1[0].LastError != "" || list1[0].LastErrorAt != 0 {
		t.Fatalf("expected idle after DismissSessionError, got %+v", list1)
	}

	rec.mu.Lock()
	dismissEvents := append([]recordedEvent(nil), rec.events[evStart:]...)
	rec.mu.Unlock()
	foundIdleUpdate := false
	for _, ev := range dismissEvents {
		if ev.action == "session.updated" {
			if summary, ok := ev.payload.(protocol.SessionSummary); ok &&
				summary.SessionID == "conv-dismiss-1" &&
				summary.Status == "idle" &&
				summary.LastError == "" &&
				summary.LastErrorAt == 0 {
				foundIdleUpdate = true
			}
		}
	}
	if !foundIdleUpdate {
		t.Fatalf("expected immediate session.updated with idle status on dismiss, got %+v", dismissEvents)
	}

	// Subsequent scans and GetSessionLiveState must NOT re-surface the older disk error.
	mgr.TriggerScan(ctx)
	list2, _ := mgr.ListSessions(ctx)
	if len(list2) != 1 || list2[0].Status != "idle" || list2[0].LastError != "" {
		t.Fatalf("expected dismissed error to stay suppressed across scans, got %+v", list2)
	}
	live, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "conv-dismiss-1")
	if rpcErr != nil || live.Status != "idle" || live.LastError != "" {
		t.Fatalf("expected GetSessionLiveState idle after dismiss, got %+v err=%+v", live, rpcErr)
	}

	// Simulate full agent-server restart (new StateStore + new watcher.Manager + InitBaseline).
	rtMgr.Shutdown(context.Background())
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()

	rec2 := &eventRecorder{}
	mgr2 := NewManager(cfg, st2, &mockTmux{}, []adapters.AgentAdapter{agy.New(brainRoot, "agy")}, rec2.emit)
	mgr2.nowFunc = func() time.Time { return now.Add(time.Minute) }
	mgr2.InitBaseline(ctx)

	listAfterRestart, _ := mgr2.ListSessions(ctx)
	if len(listAfterRestart) != 1 || listAfterRestart[0].Status != "idle" || listAfterRestart[0].LastError != "" {
		t.Fatalf("expected dismissed error suppressed across restart, got %+v", listAfterRestart)
	}

	// A genuinely NEW error written later on disk must still alert!
	transcript2 := transcript1 +
		`{"type":"USER_INPUT","content":"try again","created_at":"2026-12-14T10:05:00Z"}` + "\n" +
		`{"type":"ERROR_MESSAGE","content":"API error 503 Service Unavailable","created_at":"2026-12-14T10:06:00Z"}` + "\n"
	if err := os.WriteFile(transcriptPath, []byte(transcript2), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr2.TriggerScan(ctx)

	listNewErr, _ := mgr2.ListSessions(ctx)
	if len(listNewErr) != 1 || listNewErr[0].Status != "error" || !strings.Contains(listNewErr[0].LastError, "503 Service Unavailable") {
		t.Fatalf("expected new post-dismissal error to alert, got %+v", listNewErr)
	}
}

func TestWatcherDismissNativeCrashErrorAndProtectRunningSession(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sf := filepath.Join(codexDir, "rollout-dismiss-native.jsonl")
	baseFixture := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"dismiss-native","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}`,
		`{"type":"event_msg","payload":{"type":"task_complete"}}`,
	}, "\n") + "\n"
	now := time.Now().Truncate(time.Second)
	if err := os.WriteFile(sf, []byte(baseFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sf, now, now); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-dismiss-native",
		MachineName:  "native-box",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, rec.emit)
	mgr.nowFunc = func() time.Time { return now }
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

	// Start a turn -> session is actively running.
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "dismiss-native", "long task", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt failed: %+v", rpcErr)
	}

	// Calling DismissSessionError while actively running must NOT interrupt or flip to idle.
	if err := mgr.DismissSessionError(ctx, "codex", "dismiss-native"); err != nil {
		t.Fatalf("DismissSessionError while running returned error: %v", err)
	}
	listRunning, _ := mgr.ListSessions(ctx)
	if len(listRunning) != 1 || listRunning[0].Status != "running" {
		t.Fatalf("expected running session untouched by dismiss_error, got %+v", listRunning)
	}

	// Simulate open-turn crash (populates nativeErrors + staleRunning with status="error").
	openTurn := baseFixture +
		`{"type":"event_msg","payload":{"type":"task_started"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"long task"}]}}` + "\n"
	if err := os.WriteFile(sf, []byte(openTurn), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sf, now, now); err != nil {
		t.Fatal(err)
	}
	drv.cb.OnProcessExited("codex", []string{"dismiss-native"}, errors.New("upstream 502 Bad Gateway"))

	listErr, _ := mgr.ListSessions(ctx)
	if len(listErr) != 1 || listErr[0].Status != "error" {
		t.Fatalf("expected error after mid-turn crash, got %+v", listErr)
	}

	// Dismissing the crash error clears nativeErrors AND downgrades staleRunning to idle.
	if err := mgr.DismissSessionError(ctx, "codex", "dismiss-native"); err != nil {
		t.Fatalf("DismissSessionError after crash failed: %v", err)
	}
	mgr.TriggerScan(ctx)
	listCleared, _ := mgr.ListSessions(ctx)
	if len(listCleared) != 1 || listCleared[0].Status != "idle" || listCleared[0].LastError != "" || listCleared[0].LastErrorAt != 0 {
		t.Fatalf("expected clean idle after dismissing crash error + rescan, got %+v", listCleared)
	}

	// A subsequent failure on a new turn (even within the same Unix second) must still alert!
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "dismiss-native", "retry task", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("retry SendPrompt failed: %+v", rpcErr)
	}
	drv.cb.OnTurnFinished(runtime.SessionKey{AgentType: "codex", SessionID: "dismiss-native"}, runtime.TurnOutcomeFromError("t2", errors.New("rate limit 429")))
	listSecondErr, _ := mgr.ListSessions(ctx)
	if len(listSecondErr) != 1 || listSecondErr[0].Status != "error" || !strings.Contains(listSecondErr[0].LastError, "429") {
		t.Fatalf("expected new turn failure to alert after earlier dismissal, got %+v", listSecondErr)
	}
}
