package watcher

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/checkpoint"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

type stubRewindAdapter struct {
	name       string
	watchRoots []string
	mu         sync.Mutex
	records    map[string]adapters.SessionRecord
}

func (a *stubRewindAdapter) Name() string        { return a.name }
func (a *stubRewindAdapter) BinaryName() string  { return a.name }
func (a *stubRewindAdapter) WatchRoots() []string { return a.watchRoots }
func (a *stubRewindAdapter) Discover(_ context.Context, _ []string) ([]adapters.SessionRecord, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]adapters.SessionRecord, 0, len(a.records))
	for _, r := range a.records {
		out = append(out, r)
	}
	return out, nil
}
func (a *stubRewindAdapter) ParseSessionFile(filePath string) (*adapters.SessionRecord, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, ok := a.records[filePath]
	if !ok {
		return nil, os.ErrNotExist
	}
	cp := r
	cp.Messages = append([]protocol.ContentMessage(nil), r.Messages...)
	return &cp, nil
}
func (a *stubRewindAdapter) RunFollowUp(_ context.Context, _ adapters.SessionRecord, _ string, _ adapters.PromptOptions) (*exec.Cmd, error) {
	return nil, os.ErrInvalid
}
func (a *stubRewindAdapter) RunNewSession(_ context.Context, _, _ string, _ adapters.PromptOptions) (*exec.Cmd, error) {
	return nil, os.ErrInvalid
}

type stubRewindDriver struct {
	agentType          string
	supportsRevert     bool
	supportsMidFork    bool
	mu                 sync.Mutex
	cb                 runtime.DriverCallbacks
	nextID             int
	prompts            map[string][]runtime.PromptInput
	reverts            []string
	forks              []string
	closed             []string
	openedAppDataDirs  map[string]string
	openCalls          int
	onRevertTruncateFn func(sessionID string, userTurnIdx int)
	onSendRecordFn     func(sessionID string, input runtime.PromptInput)
}

func (d *stubRewindDriver) AgentType() string                        { return d.agentType }
func (d *stubRewindDriver) Available(_ config.CLIPolicy) bool        { return true }
func (d *stubRewindDriver) SetCallbacks(cb runtime.DriverCallbacks) {
	d.mu.Lock()
	d.cb = cb
	d.mu.Unlock()
}
func (d *stubRewindDriver) EvictIdleProcess(_ context.Context, _ time.Duration) {}
func (d *stubRewindDriver) Shutdown(_ context.Context) error         { return nil }
func (d *stubRewindDriver) RespondInteraction(_ context.Context, _ string, _ runtime.InteractionResponse) error {
	return nil
}
func (d *stubRewindDriver) CancelTurn(_ context.Context, _ string) error { return nil }
func (d *stubRewindDriver) ListCatalog(_ context.Context, _ config.CLIPolicy, _ string) (*protocol.CLICatalog, error) {
	return &protocol.CLICatalog{AgentType: d.agentType, NativeSupported: true}, nil
}
func (d *stubRewindDriver) OpenSession(_ context.Context, req runtime.OpenSessionRequest) (*runtime.ActiveSessionSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.openCalls++
	sid := req.SessionID
	if req.CreateNew || sid == "" {
		d.nextID++
		sid = d.agentType + "-new-" + string(rune('0'+d.nextID))
	}
	if d.openedAppDataDirs == nil {
		d.openedAppDataDirs = make(map[string]string)
	}
	d.openedAppDataDirs[sid] = req.AppDataDir
	return &runtime.ActiveSessionSnapshot{
		SessionID: sid,
		Config:    protocol.SessionConfigState{PermissionMode: "default", RuntimeActive: true},
	}, nil
}
func (d *stubRewindDriver) UpdateConfig(_ context.Context, _ string, _ runtime.ConfigPatch, _ config.CLIPolicy) (*protocol.SessionConfigState, error) {
	return &protocol.SessionConfigState{PermissionMode: "default", RuntimeActive: true}, nil
}
func (d *stubRewindDriver) SendPrompt(_ context.Context, sessionID string, input runtime.PromptInput, _ *runtime.ConfigPatch, _ config.CLIPolicy) error {
	d.mu.Lock()
	if d.prompts == nil {
		d.prompts = make(map[string][]runtime.PromptInput)
	}
	d.prompts[sessionID] = append(d.prompts[sessionID], input)
	fn := d.onSendRecordFn
	cb := d.cb
	d.mu.Unlock()
	if fn != nil {
		fn(sessionID, input)
	}
	if cb.OnTurnFinished != nil {
		cb.OnTurnFinished(runtime.SessionKey{AgentType: d.agentType, SessionID: sessionID}, runtime.TurnOutcomeFromError("turn-done", nil))
	}
	return nil
}
func (d *stubRewindDriver) CloseSession(_ context.Context, sessionID string) error {
	d.mu.Lock()
	d.closed = append(d.closed, sessionID)
	d.mu.Unlock()
	return nil
}
func (d *stubRewindDriver) SupportsMidHistoryFork() bool { return d.supportsMidFork }
func (d *stubRewindDriver) ForkSession(_ context.Context, sessionID, _, lastTurnID string, userTurnIdx int, _ config.CLIPolicy) (string, error) {
	d.mu.Lock()
	d.nextID++
	newID := sessionID + "-fork-" + string(rune('0'+d.nextID))
	d.forks = append(d.forks, sessionID+"->"+newID+":"+lastTurnID)
	d.mu.Unlock()
	return newID, nil
}

type stubCodexRewindDriver struct {
	*stubRewindDriver
}

func (d *stubCodexRewindDriver) RevertSession(_ context.Context, sessionID, _, beforeTurnID string, userTurnIdx int, _ config.CLIPolicy) error {
	d.mu.Lock()
	d.reverts = append(d.reverts, sessionID+":"+beforeTurnID)
	fn := d.onRevertTruncateFn
	d.mu.Unlock()
	if fn != nil {
		fn(sessionID, userTurnIdx)
	}
	return nil
}

func newTestCheckpointGuard(t *testing.T, root string) *guard.Guard {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	cfg := &config.Config{
		MachineID:    "m-rw",
		OwnerPubKey:  base64.StdEncoding.EncodeToString(pub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"agy", "codex"},
	}
	g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}
	return g
}

func TestACPRewindLazyInPlaceRebindWorkspaceRestoreAndFork(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "plain-proj")
	watchRoot := filepath.Join(root, "transcripts")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatalf("mkdir proj: %v", err)
	}
	if err := os.MkdirAll(watchRoot, 0o755); err != nil {
		t.Fatalf("mkdir watchRoot: %v", err)
	}
	mainFile := filepath.Join(proj, "app.go")
	if err := os.WriteFile(mainFile, []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write app.go: %v", err)
	}
	s1File := filepath.Join(watchRoot, "s1.jsonl")
	_ = os.WriteFile(s1File, []byte("stub"), 0o644)

	st, err := store.Open(filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-rw",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"agy"},
	}
	g := newTestCheckpointGuard(t, root)
	cpMgr := checkpoint.NewManager(filepath.Join(root, "checkpoints"), cfg.EffectiveCheckpoints(), g, nil)

	adp := &stubRewindAdapter{
		name:       "agy",
		watchRoots: []string{watchRoot},
		records: map[string]adapters.SessionRecord{
			s1File: {
				AgentType:   "agy",
				SessionID:   "s1",
				Title:       "Original Title",
				ProjectPath: proj,
				FilePath:    s1File,
				Status:      "idle",
				UpdatedAt:   1000,
				Messages: []protocol.ContentMessage{
					{Seq: 1, Role: "user", Markdown: "first prompt", Timestamp: 100, Origin: "remote"},
					{Seq: 2, Role: "assistant", Markdown: "first answer", Timestamp: 101, Origin: "local"},
					{Seq: 3, Role: "user", Markdown: "bad prompt", Timestamp: 102, Origin: "remote"},
					{Seq: 4, Role: "assistant", Markdown: "bad answer", Timestamp: 103, Origin: "local"},
				},
				LatestUserSeq:           3,
				LatestAssistantSeq:      4,
				LatestAssistantMarkdown: "bad answer",
			},
		},
	}

	var evMu sync.Mutex
	var reboundEvents []protocol.SessionReboundEvent
	mgr := NewManager(cfg, st, nil, []adapters.AgentAdapter{adp}, func(_ context.Context, event string, payload any) error {
		if event == "session.rebound" {
			if ev, ok := payload.(protocol.SessionReboundEvent); ok {
				evMu.Lock()
				reboundEvents = append(reboundEvents, ev)
				evMu.Unlock()
			}
		}
		return nil
	})
	mgr.SetCheckpoints(cpMgr)

	drv := &stubRewindDriver{
		agentType:       "agy",
		supportsMidFork: false,
		onSendRecordFn: func(sid string, input runtime.PromptInput) {
			f := filepath.Join(watchRoot, sid+".jsonl")
			_ = os.WriteFile(f, []byte("stub"), 0o644)
			adp.mu.Lock()
			adp.records[f] = adapters.SessionRecord{
				AgentType:   "agy",
				SessionID:   sid,
				Title:       adapters.TruncatePreview(input.Text, 60),
				ProjectPath: proj,
				FilePath:    f,
				Status:      "idle",
				UpdatedAt:   2000,
				Messages: []protocol.ContentMessage{
					{Seq: 1, Role: "user", Markdown: input.Text, Timestamp: 200, Origin: "remote"},
					{Seq: 2, Role: "assistant", Markdown: "revised answer", Timestamp: 201, Origin: "local"},
				},
				LatestUserSeq:           1,
				LatestAssistantSeq:      2,
				LatestAssistantMarkdown: "revised answer",
			}
			adp.mu.Unlock()
		},
	}
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)
	_ = st.SetPinned("agy", "s1", true)

	// Record a pre_turn checkpoint for seq=3 while app.go is "v1\n", then modify app.go to "v2-broken\n".
	cpID := mgr.capturePreTurnCheckpoint(ctx, "agy", "s1", proj, 3)
	if cpID == "" {
		t.Fatalf("expected pre_turn checkpoint captured on non-git project")
	}
	if err := os.WriteFile(mainFile, []byte("v2-broken\n"), 0o644); err != nil {
		t.Fatalf("write app.go v2: %v", err)
	}

	// 1. ReadMessages annotates HasCheckpoint on seq=3.
	msgs, err := mgr.ReadMessages(ctx, "agy", "s1", 0, 50)
	if err != nil || len(msgs) != 4 || !msgs[2].HasCheckpoint {
		t.Fatalf("expected HasCheckpoint on seq=3: %+v err=%v", msgs, err)
	}

	// 2. CheckpointDiff reports app.go modified.
	diffResp, rpcErr := mgr.CheckpointDiff(ctx, "agy", "s1", 3)
	if rpcErr != nil || !diffResp.Available || len(diffResp.Files) != 1 || diffResp.Files[0].Path != "app.go" {
		t.Fatalf("unexpected CheckpointDiff: %+v err=%v", diffResp, rpcErr)
	}

	// 3. RewindSession(conv=true, ws=true) sets pending rewind + restores app.go to v1 + returns pre_restore ID.
	rwResp, rpcErr := mgr.RewindSession(ctx, protocol.RewindSessionPayload{
		Agent:              "agy",
		SessionID:          "s1",
		TargetSeq:          3,
		RewindConversation: true,
		RestoreWorkspace:   true,
	})
	if rpcErr != nil || !rwResp.ConversationRewound || !rwResp.PendingRebind || !rwResp.WorkspaceRestored || rwResp.RestoredPromptText != "bad prompt" || rwResp.PreRestoreCheckpointID == "" {
		t.Fatalf("unexpected RewindSession response: %+v err=%v", rwResp, rpcErr)
	}
	gotFile, _ := os.ReadFile(mainFile)
	if string(gotFile) != "v1\n" {
		t.Fatalf("expected app.go restored to v1, got %q", string(gotFile))
	}

	// 4. ReadMessages truncates to < 3, GetSessionLiveState exposes pending rewind.
	truncMsgs, _ := mgr.ReadMessages(ctx, "agy", "s1", 0, 50)
	if len(truncMsgs) != 2 {
		t.Fatalf("expected 2 visible messages during pending rewind, got %+v", truncMsgs)
	}
	live, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "s1")
	if rpcErr != nil || live.PendingRewindBeforeSeq != 3 || live.PendingRewindPrompt != "bad prompt" {
		t.Fatalf("expected pending rewind in live state: %+v err=%v", live, rpcErr)
	}

	// 5. Undo workspace restore brings back v2-broken, then cancel pending rewind restores 4 messages.
	undoResp, rpcErr := mgr.RewindSession(ctx, protocol.RewindSessionPayload{
		Agent:               "agy",
		SessionID:           "s1",
		RestoreCheckpointID: rwResp.PreRestoreCheckpointID,
	})
	if rpcErr != nil || !undoResp.WorkspaceRestored {
		t.Fatalf("undo workspace restore failed: %+v err=%v", undoResp, rpcErr)
	}
	gotFile, _ = os.ReadFile(mainFile)
	if string(gotFile) != "v2-broken\n" {
		t.Fatalf("expected undo restore to bring back v2-broken, got %q", string(gotFile))
	}
	if _, rpcErr := mgr.RewindSession(ctx, protocol.RewindSessionPayload{
		Agent:               "agy",
		SessionID:           "s1",
		CancelPendingRewind: true,
	}); rpcErr != nil {
		t.Fatalf("cancel pending rewind failed: %v", rpcErr)
	}
	fullAgain, _ := mgr.ReadMessages(ctx, "agy", "s1", 0, 50)
	if len(fullAgain) != 4 {
		t.Fatalf("expected 4 messages after cancel, got %d", len(fullAgain))
	}

	// 6. Rewind again and SendPrompt -> triggers transparent ACP in-place rebind to S2!
	_, rpcErr = mgr.RewindSession(ctx, protocol.RewindSessionPayload{
		Agent:              "agy",
		SessionID:          "s1",
		TargetSeq:          3,
		RewindConversation: true,
	})
	if rpcErr != nil {
		t.Fatalf("second RewindSession failed: %v", rpcErr)
	}
	sendResp, rpcErr := mgr.SendPrompt(ctx, "agy", "s1", "better prompt", nil, runtime.ConfigPatch{})
	if rpcErr != nil || sendResp == nil || sendResp.ReboundSessionID == "" || sendResp.ReboundSessionID == "s1" {
		t.Fatalf("expected rebound session ID from SendPrompt: %+v err=%v", sendResp, rpcErr)
	}
	s2 := sendResp.ReboundSessionID

	// Verify S2 received <actrls_rebind_context> containing turn 1, but ReadMessages strips the envelope!
	drv.mu.Lock()
	sentToS2 := drv.prompts[s2]
	drv.mu.Unlock()
	if len(sentToS2) != 1 || !strings.Contains(sentToS2[0].Text, rebindContextStartTag) || !strings.Contains(sentToS2[0].Text, "first answer") || !strings.Contains(sentToS2[0].Text, "better prompt") {
		t.Fatalf("unexpected prompt injected to S2: %+v", sentToS2)
	}

	// Rescan so S2's disk transcript is loaded, then check ListSessions hides S1 and keeps S2 pinned with Original Title!
	mgr.scanAll(ctx, false)
	list, err := mgr.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(list) != 1 || list[0].SessionID != s2 || !list[0].Pinned || list[0].Title != "Original Title" {
		t.Fatalf("expected only S2 visible, pinned, with Original Title; got %+v", list)
	}
	s2Msgs, err := mgr.ReadMessages(ctx, "agy", s2, 0, 50)
	if err != nil || len(s2Msgs) != 4 || s2Msgs[2].Markdown != "better prompt" || strings.Contains(s2Msgs[2].Markdown, rebindContextStartTag) {
		t.Fatalf("expected merged clean timeline on S2, got %+v err=%v", s2Msgs, err)
	}
	evMu.Lock()
	if len(reboundEvents) != 1 || reboundEvents[0].OldSessionID != "s1" || reboundEvents[0].NewSessionID != s2 {
		evMu.Unlock()
		t.Fatalf("expected session.rebound event, got %+v", reboundEvents)
	}
	evMu.Unlock()

	// 7. ACP Tail Fork uses native session/fork, while ACP Mid-History Fork uses seeded session keeping S2 visible.
	tailFork, rpcErr := mgr.ForkSession(ctx, protocol.ForkSessionPayload{Agent: "agy", SessionID: s2})
	if rpcErr != nil || !tailFork.Native || tailFork.Summary.SessionID == "" {
		t.Fatalf("expected native ACP tail fork: %+v err=%v", tailFork, rpcErr)
	}
	midFork, rpcErr := mgr.ForkSession(ctx, protocol.ForkSessionPayload{Agent: "agy", SessionID: s2, AtSeq: 2})
	if rpcErr != nil || midFork.Native || midFork.Summary.SessionID == "" {
		t.Fatalf("expected seeded ACP mid-history fork: %+v err=%v", midFork, rpcErr)
	}
	midMsgs, _ := mgr.ReadMessages(ctx, "agy", midFork.Summary.SessionID, 0, 50)
	if len(midMsgs) != 2 {
		t.Fatalf("expected 2 prefix messages on mid-history fork, got %+v", midMsgs)
	}
	// First prompt on mid-history fork injects context once.
	if _, rpcErr := mgr.SendPrompt(ctx, "agy", midFork.Summary.SessionID, "explore branch", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt on mid-history fork: %v", rpcErr)
	}
	drv.mu.Lock()
	forkPrompts := drv.prompts[midFork.Summary.SessionID]
	drv.mu.Unlock()
	if len(forkPrompts) != 1 || !strings.Contains(forkPrompts[0].Text, rebindContextStartTag) || !strings.Contains(forkPrompts[0].Text, "explore branch") {
		t.Fatalf("expected context seeded on first prompt of mid-history fork: %+v", forkPrompts)
	}
}

func TestCodexNativeRevertAndMidHistoryFork(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "codex-proj")
	watchRoot := filepath.Join(root, "codex-sessions")
	_ = os.MkdirAll(proj, 0o755)
	_ = os.MkdirAll(watchRoot, 0o755)
	c1File := filepath.Join(watchRoot, "c1.jsonl")
	_ = os.WriteFile(c1File, []byte("stub"), 0o644)

	st, err := store.Open(filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-cdx",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	adp := &stubRewindAdapter{
		name:       "codex",
		watchRoots: []string{watchRoot},
		records: map[string]adapters.SessionRecord{
			c1File: {
				AgentType:   "codex",
				SessionID:   "c1",
				Title:       "Codex Session",
				ProjectPath: proj,
				FilePath:    c1File,
				Status:      "idle",
				UpdatedAt:   1000,
				Messages: []protocol.ContentMessage{
					{Seq: 1, Role: "user", Markdown: "turn 0", TurnID: "t-0", Timestamp: 100, Origin: "remote"},
					{Seq: 2, Role: "assistant", Markdown: "ans 0", TurnID: "t-0", Timestamp: 101, Origin: "local"},
					{Seq: 3, Role: "user", Markdown: "turn 1", TurnID: "t-1", Timestamp: 102, Origin: "remote"},
					{Seq: 4, Role: "assistant", Markdown: "ans 1", TurnID: "t-1", Timestamp: 103, Origin: "local"},
				},
				LatestUserSeq:           3,
				LatestAssistantSeq:      4,
				LatestAssistantMarkdown: "ans 1",
			},
		},
	}

	mgr := NewManager(cfg, st, nil, []adapters.AgentAdapter{adp}, nil)
	baseDrv := &stubRewindDriver{
		agentType:       "codex",
		supportsRevert:  true,
		supportsMidFork: true,
		onRevertTruncateFn: func(_ string, _ int) {
			adp.mu.Lock()
			rec := adp.records[c1File]
			rec.Messages = rec.Messages[:2]
			rec.LatestUserSeq = 1
			rec.LatestAssistantSeq = 2
			rec.LatestAssistantMarkdown = "ans 0"
			adp.records[c1File] = rec
			adp.mu.Unlock()
		},
	}
	codexDrv := &stubCodexRewindDriver{stubRewindDriver: baseDrv}
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{codexDrv}, runtime.ManagerCallbacks{})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	// 1. Mid-history Codex fork is native and passes lastTurnId="t-0".
	fk, rpcErr := mgr.ForkSession(ctx, protocol.ForkSessionPayload{Agent: "codex", SessionID: "c1", AtSeq: 2})
	if rpcErr != nil || !fk.Native {
		t.Fatalf("expected native codex mid-history fork: %+v err=%v", fk, rpcErr)
	}
	if len(baseDrv.forks) != 1 || !strings.HasSuffix(baseDrv.forks[0], ":t-0") {
		t.Fatalf("expected lastTurnId=t-0 in codex fork, got %+v", baseDrv.forks)
	}

	// 2. Codex RewindConversation calls native thread/revert in place (PendingRebind=false).
	rw, rpcErr := mgr.RewindSession(ctx, protocol.RewindSessionPayload{
		Agent:              "codex",
		SessionID:          "c1",
		TargetSeq:          3,
		RewindConversation: true,
	})
	if rpcErr != nil || !rw.ConversationRewound || rw.PendingRebind || rw.RestoredPromptText != "turn 1" {
		t.Fatalf("unexpected codex rewind response: %+v err=%v", rw, rpcErr)
	}
	if len(baseDrv.reverts) != 1 || baseDrv.reverts[0] != "c1:t-1" {
		t.Fatalf("expected codex revert before t-1, got %+v", baseDrv.reverts)
	}
	msgs, _ := mgr.ReadMessages(ctx, "codex", "c1", 0, 50)
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages after native codex revert, got %+v", msgs)
	}
}

func TestOrcaSessionLazyMonitorBlocksWhileRunningAndControlsInPlaceWhenIdle(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "CoResidentAgents")
	orcaAppDataDir := filepath.Join(root, "orca-agy-sessions", "hash-1")
	_ = os.MkdirAll(proj, 0o755)
	_ = os.MkdirAll(orcaAppDataDir, 0o755)
	orcaFile := filepath.Join(orcaAppDataDir, "orca-s1.jsonl")
	_ = os.WriteFile(orcaFile, []byte("stub"), 0o644)

	st, err := store.Open(filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-orca",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"agy"},
	}
	adp := &stubRewindAdapter{
		name:       "agy",
		watchRoots: []string{filepath.Join(root, "orca-agy-sessions")},
		records: map[string]adapters.SessionRecord{
			orcaFile: {
				AgentType:               "agy",
				SessionID:               "orca-s1",
				Title:                   "Benchmark and Baseline Planning",
				ProjectPath:             proj,
				FilePath:                orcaFile,
				Status:                  "running", // Orca is actively executing right now
				AppDataDir:              orcaAppDataDir,
				ExternalSource:          "orca",
				UpdatedAt:               1700000100,
				LatestUserSeq:           1,
				LatestAssistantSeq:      2,
				LatestAssistantMarkdown: "Running benchmark step 1...",
				Messages: []protocol.ContentMessage{
					{Seq: 1, Role: "user", Markdown: "Help me plan benchmarks", Timestamp: 1700000090},
					{Seq: 2, Role: "assistant", Markdown: "Running benchmark step 1...", Timestamp: 1700000100},
				},
			},
		},
	}

	mgr := NewManager(cfg, st, nil, []adapters.AgentAdapter{adp}, nil)
	drv := &stubRewindDriver{agentType: "agy"}
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		LookupSessionAppDataDir: mgr.LookupSessionAppDataDir,
	})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	// 1. Summary exposes native control mode + external_source="orca" and running status.
	list, err := mgr.ListSessions(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListSessions: len=%d err=%v", len(list), err)
	}
	if list[0].ControlMode != "native" || list[0].ExternalSource != "orca" || list[0].Status != "running" {
		t.Fatalf("expected native + orca + running summary, got %+v", list[0])
	}

	// 2. Monitoring via GetSessionLiveState does NOT eagerly spawn an ACP process on Orca's dir,
	// and preserves Orca's live "running" status from disk.
	live, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "orca-s1")
	if rpcErr != nil || live == nil || live.Status != "running" || live.Config.RuntimeActive {
		t.Fatalf("expected lazy monitor live state (status=running, runtime_active=false), got live=%+v err=%v", live, rpcErr)
	}
	drv.mu.Lock()
	opensWhileMonitoring := drv.openCalls
	drv.mu.Unlock()
	if opensWhileMonitoring != 0 {
		t.Fatalf("monitoring Orca session must not eagerly open ACP process, got %d opens", opensWhileMonitoring)
	}

	// 3. While Orca is running, write RPCs, TakeoverNative, and AbortSession are blocked without
	// falsely marking the external Orca session as idle.
	if _, rpcErr := mgr.SendPrompt(ctx, "agy", "orca-s1", "don't clobber", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
		t.Fatalf("expected SendPrompt blocked while Orca is running, got %v", rpcErr)
	}
	perm := "full-access"
	if _, rpcErr := mgr.SetSessionConfig(ctx, "agy", "orca-s1", proj, runtime.ConfigPatch{PermissionMode: &perm}); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
		t.Fatalf("expected SetSessionConfig blocked while Orca is running, got %v", rpcErr)
	}
	if _, rpcErr := mgr.TakeoverNative(ctx, "agy", "orca-s1", proj); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected TakeoverNative rejected on isolated Orca session, got %v", rpcErr)
	}
	if rpcErr := mgr.AbortSession(ctx, "agy", "orca-s1"); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
		t.Fatalf("expected AbortSession to refuse clearing externally running Orca session, got %v", rpcErr)
	}
	if _, rpcErr := mgr.SendPrompt(ctx, "agy", "orca-s1", "still blocked after abort", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
		t.Fatalf("expected SendPrompt still blocked after external AbortSession attempt, got %v", rpcErr)
	}

	// 4. Once Orca finishes (disk status becomes idle), ACtrls controls the session IN PLACE
	// by passing the Orca AppDataDir to OpenSession and dispatching the prompt directly.
	adp.mu.Lock()
	rec := adp.records[orcaFile]
	rec.Status = "idle"
	adp.records[orcaFile] = rec
	adp.mu.Unlock()
	mgr.scanAll(ctx, false)

	if _, rpcErr := mgr.SendPrompt(ctx, "agy", "orca-s1", "Continue step 2 in place", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt in-place on idle Orca session failed: %v", rpcErr)
	}
	drv.mu.Lock()
	gotAppDir := drv.openedAppDataDirs["orca-s1"]
	sent := drv.prompts["orca-s1"]
	drv.mu.Unlock()
	if gotAppDir != orcaAppDataDir {
		t.Fatalf("expected OpenSession routed to Orca AppDataDir %q, got %q", orcaAppDataDir, gotAppDir)
	}
	if len(sent) != 1 || sent[0].Text != "Continue step 2 in place" {
		t.Fatalf("expected prompt sent directly in-place to orca-s1, got %+v", sent)
	}

	// 5. Explicit ForkSession on an Orca session uses context-seeded fork into default dir
	// (never stranding an untracked session on the isolated Orca connection).
	fk, rpcErr := mgr.ForkSession(ctx, protocol.ForkSessionPayload{Agent: "agy", SessionID: "orca-s1"})
	if rpcErr != nil || !fk.OK || fk.Native {
		t.Fatalf("expected context-seeded fork for Orca session, got %+v err=%v", fk, rpcErr)
	}
	drv.mu.Lock()
	nativeForks := len(drv.forks)
	drv.mu.Unlock()
	if nativeForks != 0 {
		t.Fatalf("expected native ForkSession skipped for Orca session, got %d calls", nativeForks)
	}

	// 6. If Orca starts a newer external turn on disk while ACtrls holds an idle overlay,
	// scanAll releases ACtrls's stale handle, surfaces "running", and re-blocks concurrent writes.
	adp.mu.Lock()
	rec = adp.records[orcaFile]
	rec.Status = "running"
	rec.UpdatedAt = time.Now().Unix() + 60
	adp.records[orcaFile] = rec
	adp.mu.Unlock()
	mgr.scanAll(ctx, false)

	listAfter, err := mgr.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions after external Orca turn: %v", err)
	}
	foundRunning := false
	for _, s := range listAfter {
		if s.SessionID == "orca-s1" && s.Status == "running" {
			foundRunning = true
		}
	}
	if !foundRunning {
		t.Fatalf("expected orca-s1 to reflect newer external Orca running turn, got %+v", listAfter)
	}
	if _, rpcErr := mgr.SendPrompt(ctx, "agy", "orca-s1", "blocked by newer orca turn", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
		t.Fatalf("expected SendPrompt blocked when Orca starts a newer turn, got %v", rpcErr)
	}
}

func TestCodexRewindAndForkOrdinalWithMidTurnRequestUserInput(t *testing.T) {
	// Direct unit checks on findUserTurnOrdinal:
	msgs := []protocol.ContentMessage{
		{Seq: 1, Role: "user", Markdown: "Build API", TurnID: "t-0"},
		{Seq: 2, Role: "assistant", Markdown: "Which database?", TurnID: "t-0"},
		{Seq: 3, Role: "user", Markdown: "PostgreSQL", TurnID: "t-0"}, // mid-turn request_user_input reply
		{Seq: 4, Role: "user", Markdown: "Yes, enable TLS", TurnID: "t-0"},
		{Seq: 5, Role: "assistant", Markdown: "API built.", TurnID: "t-0"},
		{Seq: 6, Role: "user", Markdown: "Add tests", TurnID: "t-1"},
		{Seq: 7, Role: "assistant", Markdown: "Tests added.", TurnID: "t-1"},
		{Seq: 8, Role: "user", Markdown: "Deploy", TurnID: ""}, // turn without explicit TurnID
	}
	for _, tc := range []struct {
		seq     int64
		wantIdx int
	}{
		{1, 0},
		{2, 0},
		{3, 0},
		{4, 0},
		{5, 0},
		{6, 1},
		{7, 1},
		{8, 2},
	} {
		msg, idx := findUserTurnOrdinal(msgs, tc.seq)
		if msg == nil || idx != tc.wantIdx {
			t.Fatalf("findUserTurnOrdinal(seq=%d) = (%v, %d), want idx=%d", tc.seq, msg, idx, tc.wantIdx)
		}
	}

	// End-to-end Manager RewindSession & ForkSession check verifying exact userTurnIdx passed to Codex driver.
	root := t.TempDir()
	proj := filepath.Join(root, "codex-proj")
	watchRoot := filepath.Join(root, "codex-sessions")
	_ = os.MkdirAll(proj, 0o755)
	_ = os.MkdirAll(watchRoot, 0o755)
	c1File := filepath.Join(watchRoot, "c-ask.jsonl")
	_ = os.WriteFile(c1File, []byte("stub"), 0o644)

	st, err := store.Open(filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-cdx-ask",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	adp := &stubRewindAdapter{
		name:       "codex",
		watchRoots: []string{watchRoot},
		records: map[string]adapters.SessionRecord{
			c1File: {
				AgentType:   "codex",
				SessionID:   "c-ask",
				Title:       "Build API",
				ProjectPath: proj,
				FilePath:    c1File,
				Status:      "idle",
				UpdatedAt:   1000,
				Messages: []protocol.ContentMessage{
					{Seq: 1, Role: "user", Markdown: "Build API", TurnID: "t-0", Timestamp: 100, Origin: "remote"},
					{Seq: 2, Role: "user", Markdown: "PostgreSQL", TurnID: "t-0", Timestamp: 101, Origin: "local"},
					{Seq: 3, Role: "assistant", Markdown: "API built.", TurnID: "t-0", Timestamp: 102, Origin: "local"},
					{Seq: 4, Role: "user", Markdown: "Add tests", TurnID: "t-1", Timestamp: 103, Origin: "remote"},
					{Seq: 5, Role: "assistant", Markdown: "Tests added.", TurnID: "t-1", Timestamp: 104, Origin: "local"},
				},
				LatestUserSeq:           4,
				LatestAssistantSeq:      5,
				LatestAssistantMarkdown: "Tests added.",
			},
		},
	}

	mgr := NewManager(cfg, st, nil, []adapters.AgentAdapter{adp}, nil)
	var gotRevertIdx int = -1
	baseDrv := &stubRewindDriver{
		agentType:       "codex",
		supportsRevert:  true,
		supportsMidFork: true,
		onRevertTruncateFn: func(_ string, userTurnIdx int) {
			gotRevertIdx = userTurnIdx
			adp.mu.Lock()
			rec := adp.records[c1File]
			rec.Messages = rec.Messages[:3]
			rec.LatestUserSeq = 2
			rec.LatestAssistantSeq = 3
			rec.LatestAssistantMarkdown = "API built."
			adp.records[c1File] = rec
			adp.mu.Unlock()
		},
	}
	codexDrv := &stubCodexRewindDriver{stubRewindDriver: baseDrv}
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{codexDrv}, runtime.ManagerCallbacks{})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	// Rewind to Seq=4 ("Add tests", Turn 1) must resolve userTurnIdx=1 (NOT 2 despite mid-turn Seq=2 reply).
	rw, rpcErr := mgr.RewindSession(ctx, protocol.RewindSessionPayload{
		Agent:              "codex",
		SessionID:          "c-ask",
		TargetSeq:          4,
		RewindConversation: true,
	})
	if rpcErr != nil || !rw.ConversationRewound || rw.RestoredPromptText != "Add tests" {
		t.Fatalf("unexpected codex rewind response: %+v err=%v", rw, rpcErr)
	}
	if gotRevertIdx != 1 {
		t.Fatalf("expected Codex revert userTurnIdx=1, got %d", gotRevertIdx)
	}
}

func TestStripRebindContextEnvelopeUsesLastClosingTag(t *testing.T) {
	// Prior conversation inside the rebind envelope quotes the closing tag literally.
	quotedHistory := "User:\nExplain the tag `" + rebindContextEndTag + "` in rewind.go\n\nAssistant:\nIt marks the end of the context block."
	wrapped := rebindContextStartTag + "\n" + quotedHistory + "\n" + rebindContextEndTag + "\n\nPlease fix the parser."

	got := stripRebindContextEnvelope(wrapped)
	if got != "Please fix the parser." {
		t.Fatalf("expected actual user message after last closing tag, got %q", got)
	}

	// Missing closing tag must leave input untouched.
	unclosed := rebindContextStartTag + "\nsome content without end tag"
	if got := stripRebindContextEnvelope(unclosed); got != unclosed {
		t.Fatalf("expected unclosed envelope unchanged, got %q", got)
	}
}

func TestMatchPreTurnCheckpointPrefersTurnIDAndGuardsSeq(t *testing.T) {
	cps := []store.SessionCheckpoint{
		{ID: "cp-turn2", TurnID: "turn-2", UserMsgSeq: 5, TreeSHA: "sha-turn2"},
		{ID: "cp-turn1", TurnID: "turn-1", UserMsgSeq: 3, TreeSHA: "sha-turn1"},
		{ID: "cp-legacy", TurnID: "", UserMsgSeq: 7, TreeSHA: "sha-legacy"},
		{ID: "cp-oor", TurnID: "", UserMsgSeq: 99, TreeSHA: "sha-oor"},
		{ID: "cp-zero", TurnID: "", UserMsgSeq: 0, TreeSHA: "sha-zero"},
	}

	// 1. Exact turn_id match wins even when user_msg_seq shifted (msg.Seq=3 matches cp-turn2 by turn_id, NOT cp-turn1 by seq=3).
	got := matchPreTurnCheckpointForMessage(protocol.ContentMessage{Seq: 3, Role: "user", TurnID: "turn-2"}, cps)
	if got == nil || got.ID != "cp-turn2" {
		t.Fatalf("expected turn_id match cp-turn2, got %+v", got)
	}

	// 2. When both message and checkpoint carry non-empty differing turn_ids, do NOT falsely match by seq.
	got = matchPreTurnCheckpointForMessage(protocol.ContentMessage{Seq: 3, Role: "user", TurnID: "turn-unknown"}, cps)
	if got != nil {
		t.Fatalf("expected nil when turn_id differs from checkpoint turn_id at same seq, got %+v", got)
	}

	// 3. When turn_id is absent on checkpoint, fall back to user_msg_seq.
	got = matchPreTurnCheckpointForMessage(protocol.ContentMessage{Seq: 7, Role: "user", TurnID: "turn-7"}, cps)
	if got == nil || got.ID != "cp-legacy" {
		t.Fatalf("expected legacy seq fallback cp-legacy, got %+v", got)
	}

	// 4. When turn_id is absent on message, fall back to user_msg_seq.
	got = matchPreTurnCheckpointForMessage(protocol.ContentMessage{Seq: 3, Role: "user"}, cps)
	if got == nil || got.ID != "cp-turn1" {
		t.Fatalf("expected seq fallback cp-turn1 when msg turn_id is empty, got %+v", got)
	}

	// 5. Out-of-range / non-positive / assistant messages return nil cleanly.
	if got := matchPreTurnCheckpointForMessage(protocol.ContentMessage{Seq: 0, Role: "user"}, cps); got != nil {
		t.Fatalf("expected nil for seq=0, got %+v", got)
	}
	if got := matchPreTurnCheckpointForMessage(protocol.ContentMessage{Seq: 3, Role: "assistant", TurnID: "turn-1"}, cps); got != nil {
		t.Fatalf("expected nil for assistant message, got %+v", got)
	}
}

func TestWatcherParserVersionUpgradeSeqShrinkAndTurnCompleted(t *testing.T) {
	projDir := t.TempDir()
	watchRoot := t.TempDir()
	wirePath := filepath.Join(watchRoot, "wire.jsonl")
	if err := os.WriteFile(wirePath, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Pre-upgrade caught-up kimi-code row at parser_version=0 with higher seqs (19, 20).
	if _, _, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k-upg", 20, "Previous reply.", 19, true, 0); err != nil {
		t.Fatalf("seed pre-upgrade row: %v", err)
	}

	adapter := &stubRewindAdapter{
		name:       "kimi-code",
		watchRoots: []string{watchRoot},
		records: map[string]adapters.SessionRecord{
			wirePath: {
				AgentType:               "kimi-code",
				SessionID:               "k-upg",
				Title:                   "Kimi upgrade test",
				ProjectPath:             projDir,
				FilePath:                wirePath,
				Status:                  "idle",
				UpdatedAt:               time.Now().Unix(),
				LatestUserSeq:           15,
				LatestAssistantSeq:      16,
				LatestAssistantMarkdown: "Previous reply.",
			},
		},
	}

	rec := &eventRecorder{}
	cfg := &config.Config{
		MachineID:    "m1",
		EnabledCLIs:  []string{"kimi-code"},
		AllowedRoots: []string{projDir},
	}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{adapter}, rec.emit)
	mgr.sampleDesktopIdle = func(context.Context) (int64, bool) { return 600, true }

	ctx := context.Background()
	// Startup baseline upgrades parser_version 0 -> 1 and re-baselines (19,20) -> (15,16) without unread storm.
	mgr.scanAll(ctx, true)

	gotSt, err := st.Get("kimi-code", "k-upg")
	if err != nil || gotSt == nil || gotSt.ParserVersion != 1 || gotSt.LastContentSeq != 16 || gotSt.LastReadSeq != 16 || gotSt.HasUnread() {
		t.Fatalf("expected re-baselined caught-up kimi state after startup scan, got %+v err=%v", gotSt, err)
	}
	if rec.countAction("session.turn_completed") != 0 {
		t.Fatalf("expected 0 turn_completed during upgrade baseline, got %d", rec.countAction("session.turn_completed"))
	}

	// Subsequent new assistant reply at seq=18 (still < pre-upgrade 20!) must trigger unread & session.turn_completed.
	adapter.mu.Lock()
	r := adapter.records[wirePath]
	r.LatestUserSeq = 17
	r.LatestAssistantSeq = 18
	r.LatestAssistantMarkdown = "Fresh post-upgrade reply."
	r.UpdatedAt = time.Now().Unix() + 1
	adapter.records[wirePath] = r
	adapter.mu.Unlock()

	mgr.scanAll(ctx, false)
	mgr.graceWG.Wait()

	gotSt2, err := st.Get("kimi-code", "k-upg")
	if err != nil || gotSt2 == nil || !gotSt2.HasUnread() || gotSt2.LastContentSeq != 18 || gotSt2.LastReadSeq != 16 {
		t.Fatalf("expected unread after post-upgrade reply at seq=18, got %+v err=%v", gotSt2, err)
	}
	if rec.countAction("session.turn_completed") != 1 {
		t.Fatalf("expected 1 session.turn_completed after post-upgrade reply, got %d", rec.countAction("session.turn_completed"))
	}
}
