package watcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/agent/adapters/codex"
	"github.com/cory/actrls/internal/agent/adapters/omp"
	"github.com/cory/actrls/internal/agent/config"
	"github.com/cory/actrls/internal/agent/store"
	"github.com/cory/actrls/internal/agent/tmux"
	"github.com/cory/actrls/internal/protocol"
)

func writeCodexFixture(t *testing.T, sessDir, sessionID, projDir string) string {
	t.Helper()
	p := filepath.Join(sessDir, sessionID+".jsonl")
	lines := strings.Join([]string{
		fmt.Sprintf(`{"type":"session_meta","timestamp":"2026-12-12T00:00:00Z","payload":{"id":%q,"cwd":%q}}`, sessionID, projDir),
		`{"type":"event_msg","timestamp":"2026-12-12T00:00:01Z","payload":{"type":"user_message","message":"hi"}}`,
		`{"type":"event_msg","timestamp":"2026-12-12T00:00:02Z","payload":{"type":"agent_message","message":"ready"}}`,
		`{"type":"event_msg","timestamp":"2026-12-12T00:00:03Z","payload":{"type":"task_complete"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(p, []byte(lines), 0o644); err != nil {
		t.Fatalf("write codex fixture: %v", err)
	}
	return p
}

func TestManagedTmuxCreatePromoteCloseAndPersonalProtection(t *testing.T) {
	sessDir := t.TempDir()
	projDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realProj, err := filepath.EvalSymlinks(projDir)
	if err != nil {
		t.Fatal(err)
	}

	writeCodexFixture(t, sessDir, "sess-existing", realProj)
	writeCodexFixture(t, sessDir, "sess-personal", realProj)

	mt := &mockTmux{}
	mt.setPanes([]tmux.PaneInfo{
		{
			PaneID:         "%99",
			SessionName:    "my-personal-tmux",
			CurrentCommand: "codex",
			CurrentPath:    realProj,
			Attached:       true,
			ClientIdleSec:  10,
			BoundSessionID: "sess-personal",
		},
	})

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:             "m-tmux",
		AllowedRoots:          []string{realProj},
		EnabledCLIs:           []string{"codex"},
		ManagedTmuxSession:    "actrls-managed",
		TmuxIdleReapSec:       86400,
		MaxManagedTmuxWindows: 8,
	}
	mgr := NewManager(cfg, st, mt, []adapters.AgentAdapter{codex.New(sessDir, "codex")}, nil)
	mgr.reapKillGrace = time.Millisecond
	mgr.InitBaseline(context.Background())

	// 1. Promote existing headless session to managed_tmux via SendPrompt(useTmux=true).
	if rpcErr := mgr.SendPrompt(context.Background(), "codex", "sess-existing", "run checks", "", true); rpcErr != nil {
		t.Fatalf("SendPrompt(useTmux=true) failed: %+v", rpcErr)
	}
	stExisting, err := st.Get("codex", "sess-existing")
	if err != nil || stExisting == nil || stExisting.ManagedPaneID == "" {
		t.Fatalf("expected managed_pane_id persisted for sess-existing, got %+v err=%v", stExisting, err)
	}
	promotedPaneID := stExisting.ManagedPaneID

	// Re-scan verifies Pass 0/1 binds sess-existing as managed_tmux and sess-personal as local_tmux.
	mgr.scanAll(context.Background(), false)
	list, err := mgr.ListSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]protocol.SessionSummary, len(list))
	for _, s := range list {
		byID[s.SessionID] = s
	}
	if byID["sess-existing"].ControlMode != "managed_tmux" || byID["sess-existing"].PaneID != promotedPaneID {
		t.Fatalf("expected sess-existing in managed_tmux (%s), got %+v", promotedPaneID, byID["sess-existing"])
	}
	if byID["sess-personal"].ControlMode != "local_tmux" || byID["sess-personal"].PaneID != "%99" {
		t.Fatalf("expected sess-personal in local_tmux (%%99), got %+v", byID["sess-personal"])
	}

	// 2. Subsequent SendPrompt(useTmux=false) routes directly to the live managed_tmux pane.
	if rpcErr := mgr.SendPrompt(context.Background(), "codex", "sess-existing", "follow-up in tmux", "", false); rpcErr != nil {
		t.Fatalf("follow-up SendPrompt to managed_tmux failed: %+v", rpcErr)
	}
	mt.mu.Lock()
	foundSent := false
	for _, p := range mt.sentPrompt {
		if p == promotedPaneID+":follow-up in tmux" {
			foundSent = true
		}
	}
	mt.mu.Unlock()
	if !foundSent {
		t.Fatalf("expected follow-up prompt delivered to pane %s, got %v", promotedPaneID, mt.sentPrompt)
	}

	// 3. CreateSession(useTmux=true) spawns window and correlates newly discovered session to managed_tmux.
	created, rpcErr := mgr.CreateSession(context.Background(), "codex", realProj, "build new feature", "", true)
	if rpcErr != nil {
		t.Fatalf("CreateSession(useTmux=true) failed: %+v", rpcErr)
	}
	if created.ControlMode != "managed_tmux" || created.PaneID == "" {
		t.Fatalf("expected managed_tmux pending summary with PaneID, got %+v", created)
	}
	writeCodexFixture(t, sessDir, "sess-created-tmux", realProj)
	mgr.scanAll(context.Background(), false)

	stCreated, err := st.Get("codex", "sess-created-tmux")
	if err != nil || stCreated == nil || stCreated.ManagedPaneID != created.PaneID {
		t.Fatalf("expected correlated managed_pane_id=%s for sess-created-tmux, got %+v", created.PaneID, stCreated)
	}

	// Regression (Finding #1): follow-up SendPrompt and AbortSession on newly created managed_tmux
	// session (createdRemotely=true, BoundSessionID="") MUST route to its managed pane and NOT clear it.
	if rpcErr := mgr.SendPrompt(context.Background(), "codex", "sess-created-tmux", "follow-up on created", "", false); rpcErr != nil {
		t.Fatalf("follow-up SendPrompt on created managed_tmux failed: %+v", rpcErr)
	}
	if rpcErr := mgr.AbortSession(context.Background(), "codex", "sess-created-tmux"); rpcErr != nil {
		t.Fatalf("AbortSession on created managed_tmux failed: %+v", rpcErr)
	}
	if stStill, _ := st.Get("codex", "sess-created-tmux"); stStill == nil || stStill.ManagedPaneID != created.PaneID {
		t.Fatalf("managed_pane_id must stay intact after follow-up/abort on created session, got %+v", stStill)
	}

	// Regression (Finding #10): AbortSession and CloseManagedTmuxPane work on pending-<uuid> before discovery.
	pendingCreated, rpcErr := mgr.CreateSession(context.Background(), "codex", realProj, "pending task", "", true)
	if rpcErr != nil {
		t.Fatalf("CreateSession(pending) failed: %+v", rpcErr)
	}
	if rpcErr := mgr.AbortSession(context.Background(), "codex", pendingCreated.SessionID); rpcErr != nil {
		t.Fatalf("AbortSession on pending managed_tmux failed: %+v", rpcErr)
	}
	if rpcErr := mgr.CloseManagedTmuxPane(context.Background(), "codex", pendingCreated.SessionID, pendingCreated.PaneID); rpcErr != nil {
		t.Fatalf("CloseManagedTmuxPane on pending managed_tmux failed: %+v", rpcErr)
	}

	// 4. CloseManagedTmuxPane REFUSES to close personal tmux pane %99.
	if rpcErr := mgr.CloseManagedTmuxPane(context.Background(), "codex", "sess-personal", "%99"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN closing personal pane %%99, got %+v", rpcErr)
	}

	// 5. CloseManagedTmuxPane closes ACtrls-owned pane and downgrades session to managed.
	if rpcErr := mgr.CloseManagedTmuxPane(context.Background(), "codex", "sess-existing", promotedPaneID); rpcErr != nil {
		t.Fatalf("CloseManagedTmuxPane failed: %+v", rpcErr)
	}
	stAfterClose, _ := st.Get("codex", "sess-existing")
	if stAfterClose.ManagedPaneID != "" {
		t.Fatalf("expected managed_pane_id cleared after close, got %+v", stAfterClose)
	}
	listAfter, _ := mgr.ListSessions(context.Background())
	for _, s := range listAfter {
		if s.SessionID == "sess-existing" && (s.ControlMode != "managed" || s.PaneID != "") {
			t.Fatalf("expected sess-existing downgraded to managed, got %+v", s)
		}
		if s.SessionID == "sess-personal" && (s.ControlMode != "local_tmux" || s.PaneID != "%99") {
			t.Fatalf("personal tmux session must remain untouched, got %+v", s)
		}
	}
}

func TestManagedTmuxIdleReaperAndLRUCapAndPolicyGuards(t *testing.T) {
	sessDir := t.TempDir()
	projDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realProj, err := filepath.EvalSymlinks(projDir)
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"idle-old", "idle-recent", "attached-old", "running-old", "personal-old"} {
		writeCodexFixture(t, sessDir, id, realProj)
		// Backdate transcript mtime by 30 hours so rec.UpdatedAt does not keep old panes alive.
		oldTime := time.Unix(1_700_000_000, 0)
		_ = os.Chtimes(filepath.Join(sessDir, id+".jsonl"), oldTime, oldTime)
	}

	now := time.Unix(1_700_100_000, 0) // 100,000s (~27.7h) after oldTime
	mt := &mockTmux{}
	mt.setPanes([]tmux.PaneInfo{
		{PaneID: "%1", SessionName: "actrls-managed", CurrentCommand: "codex", CurrentPath: realProj, Attached: false, ClientIdleSec: 999999},
		{PaneID: "%2", SessionName: "actrls-managed", CurrentCommand: "codex", CurrentPath: realProj, Attached: false, ClientIdleSec: 999999},
		{PaneID: "%3", SessionName: "actrls-managed", CurrentCommand: "codex", CurrentPath: realProj, Attached: true, ClientIdleSec: 120},
		{PaneID: "%4", SessionName: "actrls-managed", CurrentCommand: "codex", CurrentPath: realProj, Attached: false, ClientIdleSec: 999999},
		{PaneID: "%5", SessionName: "personal-work", CurrentCommand: "codex", CurrentPath: realProj, Attached: false, ClientIdleSec: 999999, BoundSessionID: "personal-old"},
	})

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	_ = st.SetManagedPane("codex", "idle-old", "%1", now.Unix()-90000)     // >24h idle -> MUST REAP
	_ = st.SetManagedPane("codex", "idle-recent", "%2", now.Unix()-3600)   // 1h idle -> KEEP
	_ = st.SetManagedPane("codex", "attached-old", "%3", now.Unix()-90000) // attached recently -> KEEP
	_ = st.SetManagedPane("codex", "running-old", "%4", now.Unix()-90000)  // running -> KEEP

	cfg := &config.Config{
		MachineID:             "m-reap",
		AllowedRoots:          []string{realProj},
		EnabledCLIs:           []string{"codex"},
		ManagedTmuxSession:    "actrls-managed",
		TmuxIdleReapSec:       86400,
		MaxManagedTmuxWindows: 3,
	}
	mgr := NewManager(cfg, st, mt, []adapters.AgentAdapter{codex.New(sessDir, "codex")}, nil)
	mgr.nowFunc = func() time.Time { return now }
	mgr.reapKillGrace = time.Millisecond

	var audits []string
	mgr.SetAuditFunc(func(action, status, detail string) {
		audits = append(audits, action+":"+status)
	})
	mgr.InitBaseline(context.Background())

	// Mark running-old as running in cache.
	mgr.mu.Lock()
	csRun := mgr.sessions["codex:running-old"]
	csRun.rec.Status = "running"
	mgr.sessions["codex:running-old"] = csRun
	mgr.mu.Unlock()

	// Run 24h idle reaper: ONLY %1 (idle-old) should be reaped!
	mgr.ReapIdleManagedPanes(context.Background())

	mt.mu.Lock()
	killedSnapshot := append([]string(nil), mt.killed...)
	mt.mu.Unlock()
	if len(killedSnapshot) != 1 || killedSnapshot[0] != "actrls-managed:%1" {
		t.Fatalf("expected only actrls-managed:%%1 reaped, got %v", killedSnapshot)
	}
	if st1, _ := st.Get("codex", "idle-old"); st1.ManagedPaneID != "" {
		t.Fatalf("expected idle-old managed_pane_id cleared, got %+v", st1)
	}
	if st2, _ := st.Get("codex", "idle-recent"); st2.ManagedPaneID != "%2" {
		t.Fatalf("expected idle-recent kept, got %+v", st2)
	}
	if st3, _ := st.Get("codex", "attached-old"); st3.ManagedPaneID != "%3" {
		t.Fatalf("expected attached-old kept, got %+v", st3)
	}
	if st4, _ := st.Get("codex", "running-old"); st4.ManagedPaneID != "%4" {
		t.Fatalf("expected running-old kept, got %+v", st4)
	}

	// Now 3 live managed panes remain (%2, %3, %4) == MaxManagedTmuxWindows (3).
	// Spawning a new managed pane must LRU-evict %2 (the only idle+unattached managed pane)!
	if _, rpcErr := mgr.CreateSession(context.Background(), "codex", realProj, "lru trigger", "", true); rpcErr != nil {
		t.Fatalf("expected LRU eviction to make room, got %+v", rpcErr)
	}
	if st2After, _ := st.Get("codex", "idle-recent"); st2After.ManagedPaneID != "" {
		t.Fatalf("expected %%2 LRU-evicted, got %+v", st2After)
	}

	// Now remaining 3 managed panes are attached (%3), running (%4), and pending newly spawned -> all non-evictable!
	// Another spawn must fail fast with ERR_SESSION_BUSY.
	if _, rpcErr := mgr.CreateSession(context.Background(), "codex", realProj, "overflow", "", true); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
		t.Fatalf("expected ERR_SESSION_BUSY when all managed panes busy/attached, got %+v", rpcErr)
	}

	// Policy guard: allow_managed_tmux=false rejects with ERR_PATH_FORBIDDEN; unavailable tmux rejects with ERR_BAD_REQUEST.
	falseVal := false
	cfg.AllowManagedTmux = &falseVal
	if _, rpcErr := mgr.CreateSession(context.Background(), "codex", realProj, "disabled", "", true); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN when allow_managed_tmux=false, got %+v", rpcErr)
	}
	trueVal := true
	cfg.AllowManagedTmux = &trueVal
	mt.mu.Lock()
	mt.unavailable = true
	mt.mu.Unlock()
	if _, rpcErr := mgr.CreateSession(context.Background(), "codex", realProj, "no tmux", "", true); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST when tmux unavailable, got %+v", rpcErr)
	}
}

func TestManagedTmuxPromptInjectionForOMP(t *testing.T) {
	sessDir := t.TempDir()
	projDir := filepath.Join(t.TempDir(), "omp-repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realProj, err := filepath.EvalSymlinks(projDir)
	if err != nil {
		t.Fatal(err)
	}

	mt := &mockTmux{tailOutput: "omp > "}
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-omp",
		AllowedRoots: []string{realProj},
		EnabledCLIs:  []string{"omp"},
	}
	mgr := NewManager(cfg, st, mt, []adapters.AgentAdapter{omp.New(sessDir, "omp")}, nil)
	mgr.promptReadyPoll = time.Millisecond
	mgr.promptReadyTimeout = 100 * time.Millisecond

	summary, rpcErr := mgr.CreateSession(context.Background(), "omp", realProj, "hello omp", "", true)
	if rpcErr != nil {
		t.Fatalf("CreateSession(omp, useTmux=true) failed: %+v", rpcErr)
	}
	mt.mu.Lock()
	defer mt.mu.Unlock()
	if len(mt.sentPrompt) != 1 || mt.sentPrompt[0] != summary.PaneID+":hello omp" {
		t.Fatalf("expected prompt injected into omp pane %s, got %v", summary.PaneID, mt.sentPrompt)
	}
}

func TestInteractiveAdapterSpecsZeroFlagInjectionAndPolicy(t *testing.T) {
	cases := []struct {
		name      string
		adapter   adapters.InteractiveAdapter
		wantInject bool
		wantResume []string
	}{
		{
			name:      "codex",
			adapter:   codex.New(t.TempDir(), "codex"),
			wantInject: false,
			wantResume: []string{"--sandbox", "workspace-write", "resume", "--", "sess-123", "-evil-prompt"},
		},
		{
			name:      "omp",
			adapter:   omp.New(t.TempDir(), "omp"),
			wantInject: true,
			wantResume: []string{"--approval-mode=write", "--cwd=/tmp/proj", "-r", "sess-123"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := adapters.SessionRecord{SessionID: "sess-123", ProjectPath: "/tmp/proj"}
			spec, err := tc.adapter.InteractiveResumeSpec(rec, "-evil-prompt", adapters.PromptOptions{
				PermissionMode: "full-access",
				Policy:         config.CLIPolicy{DefaultPermission: "workspace-write", AllowFullAccess: false},
			})
			if err != nil {
				t.Fatalf("InteractiveResumeSpec: %v", err)
			}
			if spec.NeedsPromptInjection != tc.wantInject {
				t.Fatalf("NeedsPromptInjection = %v, want %v", spec.NeedsPromptInjection, tc.wantInject)
			}
			if strings.Join(spec.Args, "|") != strings.Join(tc.wantResume, "|") {
				t.Fatalf("Args = %v, want %v", spec.Args, tc.wantResume)
			}
			// Reject flag-like session IDs and NUL prompts.
			if _, err := tc.adapter.InteractiveResumeSpec(adapters.SessionRecord{SessionID: "--yolo", ProjectPath: "/tmp/proj"}, "hi", adapters.PromptOptions{}); err == nil {
				t.Fatalf("expected unsafe session id rejected")
			}
			if _, err := tc.adapter.InteractiveNewSessionSpec("/tmp/proj", "hi\x00there", adapters.PromptOptions{}); err == nil {
				t.Fatalf("expected NUL prompt rejected")
			}
		})
	}
}
