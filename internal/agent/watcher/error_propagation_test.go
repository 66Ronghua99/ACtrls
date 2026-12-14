package watcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/agent/adapters/agy"
	"github.com/cory/actrls/internal/agent/adapters/codex"
	"github.com/cory/actrls/internal/agent/config"
	"github.com/cory/actrls/internal/agent/runtime"
	"github.com/cory/actrls/internal/agent/store"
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

	drv.cb.OnTurnFinished(runtime.SessionKey{AgentType: "codex", SessionID: "err-1"}, "t2", nil)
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
