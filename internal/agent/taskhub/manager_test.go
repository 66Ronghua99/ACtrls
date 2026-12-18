package taskhub

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

var tokenFileExtractRe = regexp.MustCompile(`--token-file\s+"([^"]+)"`)

func boolPtr(v bool) *bool { return &v }

type fakeRuntime struct {
	mu            sync.Mutex
	nextSeq       int
	sessions      map[string]string // sessionID -> prompt
	actListeners                []func(runtime.SessionKey, protocol.LiveActivity)
	turnListeners               []func(runtime.SessionKey, error)
	interactionListeners        []func(runtime.SessionKey, protocol.PendingInteraction)
	interactionResolvedListeners []func(runtime.SessionKey, string)
	permissionDecisionListeners []func(runtime.SessionKey, runtime.PermissionDecision)
	pendingInteractions         map[runtime.SessionKey]map[string]protocol.PendingInteraction
	busySessions                map[runtime.SessionKey]bool
	turnFinishedSeqs            map[runtime.SessionKey]uint64
	lastOutcomes                map[runtime.SessionKey]protocol.TurnOutcome
	onCreate                    func(sessionID, agentType, projectPath, prompt string, patch runtime.ConfigPatch)
	onCreateSync                func(sessionID, agentType, projectPath, prompt string, patch runtime.ConfigPatch)
	onCreateErr                 func(agentType, projectPath, prompt string, patch runtime.ConfigPatch) *protocol.RPCError
	onSendPrompt                func(agentType, sessionID, projectPath, prompt string, patch runtime.ConfigPatch) *protocol.RPCError
	onRespondInteraction        func(agentType, sessionID string, resp runtime.InteractionResponse) *protocol.RPCError
	onCloseSession              func(agentType, sessionID string)
	onCancelTurn                func(agentType, sessionID string)
}

func (f *fakeRuntime) CreateSession(_ context.Context, agentType, projectPath string, input runtime.PromptInput, patch runtime.ConfigPatch) (string, *protocol.SessionConfigState, *protocol.RPCError) {
	f.mu.Lock()
	errCb := f.onCreateErr
	f.mu.Unlock()
	if errCb != nil {
		if rpcErr := errCb(agentType, projectPath, input.Text, patch); rpcErr != nil {
			return "", nil, rpcErr
		}
	}
	f.mu.Lock()
	f.nextSeq++
	sid := fmt.Sprintf("sess-%d", f.nextSeq)
	if f.sessions == nil {
		f.sessions = make(map[string]string)
	}
	f.sessions[sid] = input.Text
	cb := f.onCreate
	syncCb := f.onCreateSync
	f.mu.Unlock()

	if syncCb != nil {
		syncCb(sid, agentType, projectPath, input.Text, patch)
	}
	if cb != nil {
		go cb(sid, agentType, projectPath, input.Text, patch)
	}
	return sid, &protocol.SessionConfigState{CurrentModel: "gemini-4-neon"}, nil
}

func (f *fakeRuntime) SendPrompt(_ context.Context, agentType, sessionID, projectPath string, input runtime.PromptInput, patch runtime.ConfigPatch) *protocol.RPCError {
	f.mu.Lock()
	cb := f.onSendPrompt
	f.mu.Unlock()
	if cb != nil {
		return cb(agentType, sessionID, projectPath, input.Text, patch)
	}
	return nil
}

func (f *fakeRuntime) RespondInteraction(_ context.Context, agentType, sessionID string, resp runtime.InteractionResponse) *protocol.RPCError {
	f.mu.Lock()
	cb := f.onRespondInteraction
	f.mu.Unlock()
	if cb != nil {
		return cb(agentType, sessionID, resp)
	}
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	f.mu.Lock()
	if f.pendingInteractions == nil || f.pendingInteractions[key] == nil {
		f.mu.Unlock()
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "interaction not found"}
	}
	if _, ok := f.pendingInteractions[key][resp.InteractionID]; !ok {
		f.mu.Unlock()
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "interaction not found"}
	}
	delete(f.pendingInteractions[key], resp.InteractionID)
	ls := append([]func(runtime.SessionKey, string){}, f.interactionResolvedListeners...)
	f.mu.Unlock()
	for _, fn := range ls {
		fn(key, resp.InteractionID)
	}
	return nil
}

func (f *fakeRuntime) HasPendingInteraction(agentType, sessionID, interactionID string) bool {
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pendingInteractions == nil || f.pendingInteractions[key] == nil {
		return false
	}
	_, ok := f.pendingInteractions[key][interactionID]
	return ok
}

func (f *fakeRuntime) PendingInteractions(agentType, sessionID string) []protocol.PendingInteraction {
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pendingInteractions == nil || len(f.pendingInteractions[key]) == 0 {
		return nil
	}
	out := make([]protocol.PendingInteraction, 0, len(f.pendingInteractions[key]))
	for _, item := range f.pendingInteractions[key] {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].InteractionID < out[j].InteractionID
	})
	return out
}

func (f *fakeRuntime) LastTurnOutcome(agentType, sessionID string) (protocol.TurnOutcome, bool) {
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lastOutcomes == nil {
		return protocol.TurnOutcome{}, false
	}
	oc, ok := f.lastOutcomes[key]
	return oc, ok
}

func (f *fakeRuntime) CancelTurn(_ context.Context, agentType, sessionID string) *protocol.RPCError {
	f.mu.Lock()
	cb := f.onCancelTurn
	f.mu.Unlock()
	if cb != nil {
		cb(agentType, sessionID)
	}
	return nil
}

func (f *fakeRuntime) CloseSession(_ context.Context, agentType, sessionID string) {
	f.mu.Lock()
	cb := f.onCloseSession
	f.mu.Unlock()
	if cb != nil {
		cb(agentType, sessionID)
	}
}

func (f *fakeRuntime) AddActivityListener(fn func(runtime.SessionKey, protocol.LiveActivity)) {
	f.mu.Lock()
	f.actListeners = append(f.actListeners, fn)
	f.mu.Unlock()
}

func (f *fakeRuntime) AddTurnFinishedListener(fn func(runtime.SessionKey, error)) {
	f.mu.Lock()
	f.turnListeners = append(f.turnListeners, fn)
	f.mu.Unlock()
}

func (f *fakeRuntime) AddInteractionRequestedListener(fn func(runtime.SessionKey, protocol.PendingInteraction)) {
	f.mu.Lock()
	f.interactionListeners = append(f.interactionListeners, fn)
	f.mu.Unlock()
}

func (f *fakeRuntime) AddInteractionResolvedListener(fn func(runtime.SessionKey, string)) {
	f.mu.Lock()
	f.interactionResolvedListeners = append(f.interactionResolvedListeners, fn)
	f.mu.Unlock()
}

func (f *fakeRuntime) emitInteractionResolved(agentType, sid, interactionID string) {
	key := runtime.SessionKey{AgentType: agentType, SessionID: sid}
	f.mu.Lock()
	if f.pendingInteractions != nil && f.pendingInteractions[key] != nil {
		delete(f.pendingInteractions[key], interactionID)
	}
	ls := append([]func(runtime.SessionKey, string){}, f.interactionResolvedListeners...)
	f.mu.Unlock()
	for _, fn := range ls {
		fn(key, interactionID)
	}
}

func (f *fakeRuntime) AddPermissionDecisionListener(fn func(runtime.SessionKey, runtime.PermissionDecision)) {
	f.mu.Lock()
	f.permissionDecisionListeners = append(f.permissionDecisionListeners, fn)
	f.mu.Unlock()
}

func (f *fakeRuntime) emitPermissionDecision(agentType, sid string, dec runtime.PermissionDecision) {
	f.mu.Lock()
	ls := append([]func(runtime.SessionKey, runtime.PermissionDecision){}, f.permissionDecisionListeners...)
	f.mu.Unlock()
	for _, fn := range ls {
		fn(runtime.SessionKey{AgentType: agentType, SessionID: sid}, dec)
	}
}

func (f *fakeRuntime) setSessionBusy(agentType, sid string, busy bool) {
	key := runtime.SessionKey{AgentType: agentType, SessionID: sid}
	f.mu.Lock()
	if f.busySessions == nil {
		f.busySessions = make(map[runtime.SessionKey]bool)
	}
	if busy {
		f.busySessions[key] = true
	} else {
		delete(f.busySessions, key)
	}
	f.mu.Unlock()
}

func (f *fakeRuntime) IsSessionBusy(agentType, sid string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.busySessions == nil {
		return false
	}
	return f.busySessions[runtime.SessionKey{AgentType: agentType, SessionID: sid}]
}

func (f *fakeRuntime) TurnFinishedSeq(agentType, sid string) uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.turnFinishedSeqs == nil {
		return 0
	}
	return f.turnFinishedSeqs[runtime.SessionKey{AgentType: agentType, SessionID: sid}]
}

func (f *fakeRuntime) bumpTurnFinishedSeq(agentType, sid string) uint64 {
	key := runtime.SessionKey{AgentType: agentType, SessionID: sid}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.turnFinishedSeqs == nil {
		f.turnFinishedSeqs = make(map[runtime.SessionKey]uint64)
	}
	f.turnFinishedSeqs[key]++
	return f.turnFinishedSeqs[key]
}

func (f *fakeRuntime) emitInteractionRequested(agentType, sid string, item protocol.PendingInteraction) {
	key := runtime.SessionKey{AgentType: agentType, SessionID: sid}
	f.mu.Lock()
	if f.pendingInteractions == nil {
		f.pendingInteractions = make(map[runtime.SessionKey]map[string]protocol.PendingInteraction)
	}
	if f.pendingInteractions[key] == nil {
		f.pendingInteractions[key] = make(map[string]protocol.PendingInteraction)
	}
	f.pendingInteractions[key][item.InteractionID] = item
	ls := append([]func(runtime.SessionKey, protocol.PendingInteraction){}, f.interactionListeners...)
	f.mu.Unlock()
	for _, fn := range ls {
		fn(key, item)
	}
}

func (f *fakeRuntime) emitTurnFinished(agentType, sid string, err error) {
	key := runtime.SessionKey{AgentType: agentType, SessionID: sid}
	f.mu.Lock()
	if f.busySessions != nil {
		delete(f.busySessions, key)
	}
	if f.turnFinishedSeqs == nil {
		f.turnFinishedSeqs = make(map[runtime.SessionKey]uint64)
	}
	f.turnFinishedSeqs[key]++
	ls := append([]func(runtime.SessionKey, error){}, f.turnListeners...)
	f.mu.Unlock()
	for _, fn := range ls {
		fn(key, err)
	}
}

func (f *fakeRuntime) notifyTurnFinishedListeners(agentType, sid string, err error) {
	key := runtime.SessionKey{AgentType: agentType, SessionID: sid}
	f.mu.Lock()
	ls := append([]func(runtime.SessionKey, error){}, f.turnListeners...)
	f.mu.Unlock()
	for _, fn := range ls {
		fn(key, err)
	}
}

func (f *fakeRuntime) emitActivity(agentType, sid, phase, label string) {
	f.mu.Lock()
	ls := append([]func(runtime.SessionKey, protocol.LiveActivity){}, f.actListeners...)
	f.mu.Unlock()
	for _, fn := range ls {
		fn(runtime.SessionKey{AgentType: agentType, SessionID: sid}, protocol.LiveActivity{Phase: phase, Label: label})
	}
}

func newTestGuard(t *testing.T, allowedRoots []string) (*config.Config, *guard.Guard) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MachineID:    "m-test",
		MachineName:  "test-box",
		OwnerPubKey:  base64.StdEncoding.EncodeToString(pub),
		Mode:         config.ModeControl,
		AllowedRoots: allowedRoots,
		EnabledCLIs:  []string{"agy"},
		CLIPolicies: map[string]config.CLIPolicy{
			"agy": {DefaultPermission: "workspace-write", AllowFullAccess: false},
		},
	}
	g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg, g
}

func TestManagerEndToEndGateRetryStagedEmitAndApproval(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Initialize dev-pr-flow pack and add a deterministic command gate to dev-bot that fails on attempt 1 and passes on attempt 2.
	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, cfg.EnabledCLIs); err != nil {
		t.Fatal(err)
	}
	gateFlagFile := filepath.Join(t.TempDir(), "gate-pass-flag")
	devYAMLPath := filepath.Join(repo, ".actrl", "bots", "dev-bot", "bot.yaml")
	rawDev, err := os.ReadFile(devYAMLPath)
	if err != nil {
		t.Fatal(err)
	}
	patchedDev := strings.Replace(string(rawDev), "gates:\n  commands: []",
		"gates:\n  commands:\n    - name: check-flag\n      cmd: \"test -f "+gateFlagFile+"\"\n      timeout_sec: 5", 1)
	if err := os.WriteFile(devYAMLPath, []byte(patchedDev), 0o600); err != nil {
		t.Fatal(err)
	}

	var mgr *Manager
	frt := &fakeRuntime{}
	var attemptMu sync.Mutex
	devAttempts := 0
	handleBotPrompt := func(sid, agentType, prompt string) {
		m := tokenFileExtractRe.FindStringSubmatch(prompt)
		if len(m) != 2 {
			return
		}
		tokBytes, err := os.ReadFile(m[1])
		if err != nil {
			return
		}
		tok := strings.TrimSpace(string(tokBytes))
		rc, ok := mgr.LookupRunToken(tok)
		if !ok {
			return
		}
		frt.emitActivity(agentType, sid, "tool", "Edited internal/app.go")

		switch rc.BotID {
		case "dev-bot":
			attemptMu.Lock()
			devAttempts++
			cur := devAttempts
			attemptMu.Unlock()
			if cur == 2 {
				_ = os.WriteFile(gateFlagFile, []byte("ok"), 0o644)
			}
			_, _ = mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
				Type:   "code.review",
				Title:  "Review feature",
				Fields: map[string]any{"branch": rc.BranchName},
			})
			_, _, _ = mgr.CompleteRun(ctx, rc, "implemented feature", map[string]string{"branch": rc.BranchName})
		case "review-bot":
			_, _ = mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
				Type:   "pr.merge",
				Title:  "Merge PR #1",
				Fields: map[string]any{"branch": "actrl/dev-bot/tsk", "pr_url": "https://github.com/example/repo/pull/1"},
			})
			_, _, _ = mgr.CompleteRun(ctx, rc, "LGTM", nil)
		case "merge-bot":
			_, _, _ = mgr.CompleteRun(ctx, rc, "ready to merge PR #1", map[string]string{"pr_url": "https://github.com/example/repo/pull/1"})
		}
	}
	frt.onCreate = func(sid, agentType, _ string, prompt string, _ runtime.ConfigPatch) {
		handleBotPrompt(sid, agentType, prompt)
	}
	frt.onSendPrompt = func(agentType, sessionID, _, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
		go func() {
			time.Sleep(15 * time.Millisecond)
			handleBotPrompt(sessionID, agentType, prompt)
		}()
		return nil
	}

	mgr = NewManager(cfg, g, st, frt, ManagerOptions{
		GlobalDir: globalDir,
		SchedTick: 50 * time.Millisecond,
		CronTick:  1 * time.Hour,
	})
	mgr.RegisterProject(repo)

	// Trust all 3 bots.
	for _, bid := range []string{"dev-bot", "review-bot", "merge-bot"} {
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: bid}, "owner"); err != nil {
			t.Fatalf("TrustBot(%s): %v", bid, err)
		}
	}

	mgr.Start(ctx)
	defer mgr.Shutdown()

	// Dispatch initial dev.code task.
	rootTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Add dark mode",
		ProjectRoot: repo,
		Fields:      map[string]any{"acceptance": []string{"tests pass"}},
		BodyMD:      "Implement dark mode toggle.",
	}, "session:user")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Wait until merge-bot reaches Needs You (approval_complete).
	deadline := time.Now().Add(8 * time.Second)
	var mergeAsk *protocol.TaskAskItem
	for time.Now().Before(deadline) {
		list, err := mgr.ListTasks(ctx, protocol.ListTasksRequest{ProjectRoot: repo})
		if err == nil {
			for i := range list.OpenAsks {
				if list.OpenAsks[i].Kind == AskKindApprovalComplete {
					cp := list.OpenAsks[i]
					mergeAsk = &cp
					break
				}
			}
		}
		if mergeAsk != nil {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if mergeAsk == nil {
		list, _ := mgr.ListTasks(ctx, protocol.ListTasksRequest{ProjectRoot: repo})
		t.Fatalf("timed out waiting for merge-bot approval_complete ask; tasks=%+v", list.Tasks)
	}

	// Verify dev-bot ran 2 attempts (attempt 1 failed gate -> auto-retry -> attempt 2 passed) and recorded activity event.
	detail, err := mgr.GetTaskDetail(ctx, rootTask.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail: %v", err)
	}
	if len(detail.Runs) != 2 {
		t.Fatalf("expected 2 dev-bot attempts (1 gate fail + 1 pass), got %d", len(detail.Runs))
	}
	foundFileEvent := false
	for _, ev := range detail.Events {
		if ev.Kind == "file" && strings.Contains(ev.Summary, "internal/app.go") {
			foundFileEvent = true
		}
	}
	if !foundFileEvent {
		t.Fatalf("expected compact OnActivity file event in trace, got %+v", detail.Events)
	}

	// Owner approves merge-bot completion!
	merged, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
		AskID:    mergeAsk.ID,
		Decision: "approve",
		Note:     "Ship it!",
	}, "owner")
	if err != nil {
		t.Fatalf("ResolveAsk: %v", err)
	}
	if merged.Status != TaskStatusCompleted {
		t.Fatalf("expected merge task completed after approval, got %s", merged.Status)
	}

	// Verify Bot Memory read/save (Phase 3).
	if _, err := mgr.SaveBotMemory(ctx, protocol.SaveBotMemoryRequest{
		ScopeRoot: repo,
		BotID:     "dev-bot",
		Content:   "# Dev Memory\nAlways run go test -race.\n",
	}); err != nil {
		t.Fatalf("SaveBotMemory: %v", err)
	}
	mem, err := mgr.GetBotMemory(ctx, repo, "dev-bot")
	if err != nil || !strings.Contains(mem.Content, "go test -race") {
		t.Fatalf("GetBotMemory mismatch: err=%v mem=%+v", err, mem)
	}

	// Verify readonly kill switch blocks new tasks.
	if err := g.SetMode(config.ModeReadOnly); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Blocked task",
		ProjectRoot: repo,
		Fields:      map[string]any{"acceptance": []string{"x"}},
	}, "owner"); err == nil {
		t.Fatalf("expected CreateTask to fail in readonly mode")
	}
}

func TestManagerCronTriggerFiresOnceAndSkipsIfRunning(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackCronOps, cfg.EnabledCLIs); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(cfg, g, st, nil, ManagerOptions{GlobalDir: globalDir})
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "ops-watch-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	// Monday 09:00 local time (cron-ops is "0 9 * * 1-5").
	mon9 := time.Date(2026, 12, 14, 9, 0, 10, 0, time.Local)
	if n := mgr.EvaluateCronTriggers(ctx, mon9); n != 1 {
		t.Fatalf("expected 1 cron trigger fired, got %d", n)
	}
	// Same minute -> should not double-fire.
	if n := mgr.EvaluateCronTriggers(ctx, mon9.Add(20*time.Second)); n != 0 {
		t.Fatalf("expected 0 on duplicate minute, got %d", n)
	}
	// Next day 09:00 while previous task is still active (ready) -> skip_if_running skips it!
	tue9 := mon9.Add(24 * time.Hour)
	if n := mgr.EvaluateCronTriggers(ctx, tue9); n != 0 {
		t.Fatalf("expected skip_if_running to skip while previous task active, got %d", n)
	}
}

func TestManagerFinishTaskDeliversToHuman(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackSolo, cfg.EnabledCLIs); err != nil {
		t.Fatal(err)
	}

	rt := &fakeRuntime{}
	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: filepath.Join(globalDir, "worktrees"),
		SockPath:    filepath.Join(globalDir, "control.sock"),
		RunSockPath: filepath.Join(globalDir, "run.sock"),
		TokenDir:    filepath.Join(globalDir, "tokens"),
		SchedTick:   30 * time.Millisecond,
	})

	// Directly creating a top-level "finish" task must be rejected.
	if _, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        DefaultTaskTypeFinish,
		Title:       "Invalid direct finish",
		ProjectRoot: repo,
	}, "owner"); err == nil {
		t.Fatalf("expected direct CreateTask(type=finish) to fail")
	}

	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "solo-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	requiresAck := false
	rt.onCreate = func(sid, agentType, projectPath, prompt string, _ runtime.ConfigPatch) {
		m := tokenFileExtractRe.FindStringSubmatch(prompt)
		if len(m) != 2 {
			return
		}
		tokBytes, err := os.ReadFile(m[1])
		if err != nil {
			return
		}
		tok := strings.TrimSpace(string(tokBytes))
		time.Sleep(15 * time.Millisecond)
		rc, ok := mgr.LookupRunToken(tok)
		if !ok {
			return
		}
		mu.Lock()
		ack := requiresAck
		mu.Unlock()
		_, err = mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
			Type:        DefaultTaskTypeFinish,
			Title:       "Final Report for Human",
			ProjectRoot: repo,
			Fields: map[string]any{
				"summary":      "All checks passed and PR #99 is ready.",
				"artifacts":    []string{"https://example.com/pr/99"},
				"requires_ack": ack,
			},
		})
		if err != nil {
			t.Errorf("StageEmit(finish): %v", err)
			return
		}
		_, _, _ = mgr.CompleteRun(ctx, rc, "Solo bot completed and handed off to Human", nil)
	}

	mgr.Start(ctx)
	defer mgr.Shutdown()

	// Case 1: requires_ack=false -> finish child auto-completes with assigned_bot_id="human".
	root1, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        DefaultTaskTypeGeneral,
		Title:       "Generate report",
		ProjectRoot: repo,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	var finish1 *Task
	for time.Now().Before(deadline) {
		children, _ := st.ListChildren(ctx, root1.ID)
		if len(children) == 1 && children[0].Status == TaskStatusCompleted {
			cp := children[0]
			finish1 = &cp
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finish1 == nil {
		t.Fatalf("timed out waiting for auto-completed finish task")
	}
	if finish1.AssignedBotID != HumanConsumerID {
		t.Fatalf("expected finish task assigned_bot_id=%q, got %q", HumanConsumerID, finish1.AssignedBotID)
	}
	if !strings.Contains(finish1.ResultSummary, "PR #99") {
		t.Fatalf("expected finish summary preserved, got %q", finish1.ResultSummary)
	}

	// Case 2: requires_ack=true -> finish child pauses in needs_you with human_finish Ask until acknowledged.
	mu.Lock()
	requiresAck = true
	mu.Unlock()
	root2, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        DefaultTaskTypeGeneral,
		Title:       "Release checklist",
		ProjectRoot: repo,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}

	deadline = time.Now().Add(5 * time.Second)
	var askID string
	var finish2ID string
	for time.Now().Before(deadline) {
		list, err := mgr.ListTasks(ctx, protocol.ListTasksRequest{ProjectRoot: repo})
		if err == nil {
			for _, a := range list.OpenAsks {
				if a.Kind == AskKindHumanFinish {
					askID = a.ID
					finish2ID = a.TaskID
					break
				}
			}
		}
		if askID != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if askID == "" {
		t.Fatalf("timed out waiting for human_finish ask for root2=%s", root2.ID)
	}
	resolved, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
		AskID:    askID,
		Decision: "acknowledge",
		Note:     "Got it",
	}, "owner")
	if err != nil {
		t.Fatalf("ResolveAsk(human_finish): %v", err)
	}
	if resolved.ID != finish2ID || resolved.Status != TaskStatusCompleted {
		t.Fatalf("expected acknowledged finish task completed, got %+v", resolved)
	}
}

func TestManagerResumeTaskInPlacePreservesSessionAndWorktree(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, cfg.EnabledCLIs); err != nil {
		t.Fatal(err)
	}

	rt := &fakeRuntime{}
	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: filepath.Join(globalDir, "worktrees"),
		SockPath:    filepath.Join(globalDir, "control.sock"),
		RunSockPath: filepath.Join(globalDir, "run.sock"),
		TokenDir:    filepath.Join(globalDir, "tokens"),
		SchedTick:   30 * time.Millisecond,
	})
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var firstSessID, firstWorktree string
	var resumedSessID, resumedWorktree string
	var wipPreserved bool
	resumeCompleteMode := true

	rt.onCreate = func(sid, agentType, projectPath, prompt string, _ runtime.ConfigPatch) {
		mu.Lock()
		firstSessID = sid
		firstWorktree = projectPath
		mu.Unlock()

		// Write an uncommitted work-in-progress file in the provisioned worktree.
		if err := os.WriteFile(filepath.Join(projectPath, "wip.txt"), []byte("half-finished work\n"), 0o600); err != nil {
			t.Errorf("write wip.txt: %v", err)
			return
		}
		// Wait briefly for runsBySession registration, then simulate a transient network error.
		time.Sleep(30 * time.Millisecond)
		rt.emitTurnFinished(agentType, sid, errors.New("network stream reset"))
	}

	rt.onSendPrompt = func(agentType, sessionID, projectPath, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
		data, readErr := os.ReadFile(filepath.Join(projectPath, "wip.txt"))
		mu.Lock()
		resumedSessID = sessionID
		resumedWorktree = projectPath
		wipPreserved = readErr == nil && strings.Contains(string(data), "half-finished work")
		shouldComplete := resumeCompleteMode
		mu.Unlock()

		if shouldComplete {
			m := tokenFileExtractRe.FindStringSubmatch(prompt)
			if len(m) == 2 {
				if tokBytes, err := os.ReadFile(m[1]); err == nil {
					tok := strings.TrimSpace(string(tokBytes))
					go func() {
						time.Sleep(15 * time.Millisecond)
						if rc, ok := mgr.LookupRunToken(tok); ok {
							_, _, _ = mgr.CompleteRun(ctx, rc, "Completed after in-place resume", nil)
						}
					}()
				}
			}
		}
		return nil
	}

	mgr.Start(ctx)
	defer mgr.Shutdown()

	task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:            "dev.code",
		Title:           "Implement resumable feature",
		ProjectRoot:     repo,
		Fields:          map[string]any{"acceptance": []string{"wip preserved"}},
		PermissionGrant: &protocol.TaskPermissionGrant{EmitTasks: boolPtr(false)},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}

	// Wait for automatic in-place resume + completion.
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := st.GetTask(ctx, task.ID)
		if err == nil && cur.Status == TaskStatusCompleted {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	detail, err := mgr.GetTaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Task.Status != TaskStatusCompleted {
		t.Fatalf("expected task completed after auto in-place resume, got status=%s events=%+v", detail.Task.Status, detail.Events)
	}
	if len(detail.Runs) != 2 {
		t.Fatalf("expected 2 runs (interrupted + in-place resumed), got %d", len(detail.Runs))
	}

	mu.Lock()
	fs, fw, rs, rw, preserved := firstSessID, firstWorktree, resumedSessID, resumedWorktree, wipPreserved
	mu.Unlock()
	if fs == "" || rs != fs {
		t.Fatalf("expected in-place resume to reuse session_id %q, got %q", fs, rs)
	}
	if fw == "" || rw != fw {
		t.Fatalf("expected in-place resume to reuse worktree %q, got %q", fw, rw)
	}
	if !preserved {
		t.Fatalf("expected wip.txt in worktree %q to be preserved across in-place resume", fw)
	}

	// Manual ResumeTask must reject if the worktree has been deleted from disk.
	if err := os.RemoveAll(fw); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ResumeTask(ctx, task.ID, "try after cleanup"); err == nil {
		t.Fatalf("expected ResumeTask to fail when previous worktree no longer exists on disk")
	}
}

func TestWorkspaceWriteAutoApproveLookupAndInteractionEvent(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	wtDir := filepath.Join(globalDir, "worktrees")
	cfg, g := newTestGuard(t, []string{repo})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, []string{"agy"}); err != nil {
		t.Fatal(err)
	}

	rt := &fakeRuntime{}
	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: wtDir,
		TokenDir:    filepath.Join(globalDir, "tokens"),
		SchedTick:   25 * time.Millisecond,
	})
	mgr.RegisterProject(repo)
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	var (
		mu          sync.Mutex
		gotPatch    runtime.ConfigPatch
		gotSessID   string
		gotWorktree string
		capturedTok string
	)
	rt.onCreate = func(sid, agentType, projectPath, prompt string, patch runtime.ConfigPatch) {
		mu.Lock()
		gotPatch = patch
		gotSessID = sid
		gotWorktree = projectPath
		if m := tokenFileExtractRe.FindStringSubmatch(prompt); len(m) == 2 {
			if b, err := os.ReadFile(m[1]); err == nil {
				capturedTok = strings.TrimSpace(string(b))
			}
		}
		mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		rt.emitInteractionRequested(agentType, sid, protocol.PendingInteraction{
			InteractionID: "acp-1",
			Kind:          "approval",
			Title:         "Run go test",
		})
	}

	mgr.Start(ctx)
	defer mgr.Shutdown()

	task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:            "dev.code",
		Title:           "Verify workspace-write auto-approve",
		ProjectRoot:     repo,
		Fields:          map[string]any{"acceptance": []string{"auto approve set"}},
		PermissionGrant: &protocol.TaskPermissionGrant{EmitTasks: boolPtr(false)},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(4 * time.Second)
	var sawInteractionEvent bool
	for time.Now().Before(deadline) {
		detail, err := mgr.GetTaskDetail(ctx, task.ID)
		if err == nil {
			for _, ev := range detail.Events {
				if ev.Kind == "ask" && strings.Contains(ev.Summary, "Run go test") {
					sawInteractionEvent = true
					break
				}
			}
		}
		if sawInteractionEvent {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !sawInteractionEvent {
		t.Fatalf("expected runtime interaction request to be recorded as task ask event")
	}

	mu.Lock()
	patch, sid, wt, tok := gotPatch, gotSessID, gotWorktree, capturedTok
	mu.Unlock()
	if !patch.AutoApproveTools {
		t.Fatalf("expected dev-bot (workspace-write) to set patch.AutoApproveTools=true, got %+v", patch)
	}
	// Active Bot session lookup must resolve worktree + owning projectRoot.
	wd, pr, ok := mgr.LookupBotSession("agy", sid)
	if !ok || wd != wt || pr != repo {
		t.Fatalf("active LookupBotSession mismatch: ok=%v wd=%q (want %q) pr=%q (want %q)", ok, wd, wt, pr, repo)
	}
	// Resolve the pending runtime interaction before completing the run.
	rt.emitInteractionResolved("agy", sid, "acp-1")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cur, gErr := st.GetTask(ctx, task.ID); gErr == nil && cur.Status == TaskStatusRunning {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Complete run and verify historical lookup via SQLite still resolves.
	if rc, ok := mgr.LookupRunToken(tok); ok {
		if _, _, err := mgr.CompleteRun(ctx, rc, "done", nil); err != nil {
			t.Fatalf("CompleteRun: %v", err)
		}
	}
	wd2, pr2, ok2 := mgr.LookupBotSession("agy", sid)
	if !ok2 || wd2 != wt || pr2 != repo {
		t.Fatalf("historical LookupBotSession mismatch: ok=%v wd=%q pr=%q", ok2, wd2, pr2)
	}
}

func TestCompleteRunGracefulSessionDrain(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := filepath.Join(t.TempDir(), ".actrl")
	wtDir := filepath.Join(globalDir, "worktrees")
	cfg, g := newTestGuard(t, []string{repo})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, []string{"agy"}); err != nil {
		t.Fatalf("InitStarterPack: %v", err)
	}

	closedCh := make(chan string, 4)
	sessionCreatedCh := make(chan struct {
		sid string
		tok string
	}, 1)
	rt := &fakeRuntime{
		onCreate: func(sid, _, _, prompt string, _ runtime.ConfigPatch) {
			var tok string
			if m := tokenFileExtractRe.FindStringSubmatch(prompt); len(m) == 2 {
				if b, err := os.ReadFile(m[1]); err == nil {
					tok = strings.TrimSpace(string(b))
				}
			}
			sessionCreatedCh <- struct {
				sid string
				tok string
			}{sid: sid, tok: tok}
		},
		onCloseSession: func(_, sid string) {
			closedCh <- sid
		},
	}

	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:           globalDir,
		WorktreeDir:         wtDir,
		TokenDir:            filepath.Join(globalDir, "run", "tokens"),
		SchedTick:           25 * time.Millisecond,
		CronTick:            time.Hour,
		JanitorTick:         time.Hour,
		SessionDrainTimeout: 2 * time.Second,
	})
	mgr.RegisterProject(repo)
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
		t.Fatalf("TrustBot: %v", err)
	}
	mgr.Start(ctx)
	defer mgr.Shutdown()

	task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		ProjectRoot:     repo,
		Type:            "dev.code",
		Title:           "Verify graceful drain",
		BodyMD:          "Finish cleanly",
		Fields:          map[string]any{"acceptance": "tests pass"},
		PermissionGrant: &protocol.TaskPermissionGrant{EmitTasks: boolPtr(false)},
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	var created struct {
		sid string
		tok string
	}
	select {
	case created = <-sessionCreatedCh:
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for Bot session creation")
	}
	if created.tok == "" {
		t.Fatalf("failed to capture run token from prompt")
	}

	// Wait until run binding has SessionID recorded so CompleteRun sees rc.SessionID.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if detail, dErr := mgr.GetTaskDetail(ctx, task.ID); dErr == nil && detail.Task.ActiveSessionID == created.sid {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	rc, ok := mgr.LookupRunToken(created.tok)
	if !ok {
		t.Fatalf("expected active run token")
	}
	if _, _, err := mgr.CompleteRun(ctx, rc, "implemented change", nil); err != nil {
		t.Fatalf("CompleteRun: %v", err)
	}

	// Token must be revoked immediately after completion so the draining session cannot mutate Task Hub.
	if _, stillValid := mgr.LookupRunToken(created.tok); stillValid {
		t.Fatalf("expected run token to be revoked immediately upon completion")
	}

	// Session must NOT be closed immediately before the final turn completes.
	select {
	case sid := <-closedCh:
		t.Fatalf("expected CloseSession to wait for turn drain, but closed %q immediately", sid)
	case <-time.After(80 * time.Millisecond):
	}

	// Once runtime reports the final turn finished, CloseSession must run promptly.
	rt.emitTurnFinished("agy", created.sid, nil)
	select {
	case sid := <-closedCh:
		if sid != created.sid {
			t.Fatalf("closed unexpected session %q (want %q)", sid, created.sid)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("expected CloseSession to trigger promptly after turn finished")
	}
}

func TestResumeFirstAutoRetryTimeoutRestartFallbacksAndManualRetry(t *testing.T) {
	ctx := context.Background()

	// 1) Timeout triggers in-place resume reusing worktree & session; when SendPrompt fails,
	// Level-2 fallback (Option A) starts a fresh session inside the SAME worktree preserving edits.
	t.Run("TimeoutAndSessionFallbackPreservesWorktree", func(t *testing.T) {
		repo := initTempGitRepo(t)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, cfg.EnabledCLIs); err != nil {
			t.Fatal(err)
		}
		// Set very short timeout_sec=1 on dev-bot to trigger real timeout watchdog.
		botYAMLPath := filepath.Join(repo, ".actrl", "bots", "dev-bot", "bot.yaml")
		raw, err := os.ReadFile(botYAMLPath)
		if err != nil {
			t.Fatal(err)
		}
		updated := strings.Replace(string(raw), "timeout_sec: 2400", "timeout_sec: 1", 1)
		if err := os.WriteFile(botYAMLPath, []byte(updated), 0o600); err != nil {
			t.Fatal(err)
		}

		rt := &fakeRuntime{}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:   globalDir,
			WorktreeDir: filepath.Join(globalDir, "worktrees"),
			TokenDir:    filepath.Join(globalDir, "tokens"),
			SchedTick:   25 * time.Millisecond,
		})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}

		var (
			mu         sync.Mutex
			creates    int
			firstWT    string
			secondWT   string
			wipIntact  bool
			sendCalled bool
		)
		rt.onCreate = func(sid, _, projectPath, prompt string, _ runtime.ConfigPatch) {
			mu.Lock()
			creates++
			c := creates
			if c == 1 {
				firstWT = projectPath
				mu.Unlock()
				_ = os.WriteFile(filepath.Join(projectPath, "wip-timeout.txt"), []byte("kept\n"), 0o600)
				// Let attempt 1 hit timeout_sec=1!
				return
			}
			secondWT = projectPath
			data, rErr := os.ReadFile(filepath.Join(projectPath, "wip-timeout.txt"))
			wipIntact = rErr == nil && strings.Contains(string(data), "kept")
			mu.Unlock()

			if m := tokenFileExtractRe.FindStringSubmatch(prompt); len(m) == 2 {
				if tokBytes, err := os.ReadFile(m[1]); err == nil {
					tok := strings.TrimSpace(string(tokBytes))
					go func() {
						time.Sleep(15 * time.Millisecond)
						if rc, ok := mgr.LookupRunToken(tok); ok {
							_, _, _ = mgr.CompleteRun(ctx, rc, "completed after Level-2 same-worktree fallback", nil)
						}
					}()
				}
			}
		}
		// Force session resume (Level 1) to fail so we test Option A (Level 2: fresh session in same worktree).
		rt.onSendPrompt = func(_, _, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
			mu.Lock()
			sendCalled = true
			mu.Unlock()
			return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "session expired on disk"}
		}

		mgr.Start(ctx)
		defer mgr.Shutdown()

		task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:            "dev.code",
			Title:           "Timeout resume fallback test",
			ProjectRoot:     repo,
			Fields:          map[string]any{"acceptance": []string{"preserve worktree"}},
			PermissionGrant: &protocol.TaskPermissionGrant{EmitTasks: boolPtr(false)},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}

		deadline := time.Now().Add(6 * time.Second)
		for time.Now().Before(deadline) {
			cur, _ := st.GetTask(ctx, task.ID)
			if cur != nil && cur.Status == TaskStatusCompleted {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		detail, err := mgr.GetTaskDetail(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Task.Status != TaskStatusCompleted {
			t.Fatalf("expected completed after timeout fallback, got status=%s events=%+v", detail.Task.Status, detail.Events)
		}
		mu.Lock()
		defer mu.Unlock()
		if !sendCalled {
			t.Fatalf("expected Level-1 SendPrompt to be attempted before Level-2 fallback")
		}
		if firstWT == "" || secondWT != firstWT {
			t.Fatalf("expected Level-2 fallback to reuse worktree %q, got %q", firstWT, secondWT)
		}
		if !wipIntact {
			t.Fatalf("expected wip-timeout.txt preserved in reused worktree")
		}
	})

	// 2) Restart recovery auto-retries interrupted run in-place, and manual RetryTask provisions fresh -a<N> worktree.
	t.Run("RestartRecoveryAndManualCleanRetry", func(t *testing.T) {
		repo := initTempGitRepo(t)
		globalDir := t.TempDir()
		wtDir := filepath.Join(globalDir, "worktrees")
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, cfg.EnabledCLIs); err != nil {
			t.Fatal(err)
		}
		wtMgr := NewWorktreeManager(wtDir, g.IsPathAllowed)

		// Pre-populate a task + running run as if agent-server crashed mid-run.
		task, err := st.CreateTask(ctx, Task{
			Type:            "dev.code",
			Title:           "Interrupted by restart",
			ProjectRoot:     repo,
			Status:          TaskStatusReady,
			Fields:          map[string]any{"acceptance": []string{"resume on restart"}},
			PermissionGrant: &protocol.TaskPermissionGrant{EmitTasks: boolPtr(false)},
		})
		if err != nil {
			t.Fatal(err)
		}
		claimedTask, run1, err := st.ClaimNextReady(ctx, repo, false, BotSpec{
			ID:      "dev-bot",
			Accepts: []string{"dev.code"},
			Budget:  BotBudgetSpec{MaxConcurrency: 3},
		}, "grp-dev-code", []string{"dev.code"})
		if err != nil || claimedTask == nil || run1 == nil {
			t.Fatalf("ClaimNextReady: %v", err)
		}
		wt1, br1, err := wtMgr.Provision(ctx, repo, "dev-bot", task.ID, "HEAD", nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(wt1, "before-restart.txt"), []byte("saved\n"), 0o600)
		_ = st.UpdateRunDetails(ctx, run1.ID, "agy", "sess-before-restart", wt1, br1, false)
		_ = st.UpdateTaskRunBinding(ctx, task.ID, run1.ID, "sess-before-restart", br1, "agy")

		rt := &fakeRuntime{}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:   globalDir,
			WorktreeDir: wtDir,
			TokenDir:    filepath.Join(globalDir, "tokens"),
			SchedTick:   25 * time.Millisecond,
		})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}

		var (
			mu          sync.Mutex
			resumedSID  string
			resumedWT   string
			cleanRetryWT string
		)
		rt.onSendPrompt = func(_, sessionID, projectPath, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
			mu.Lock()
			resumedSID = sessionID
			resumedWT = projectPath
			mu.Unlock()
			if m := tokenFileExtractRe.FindStringSubmatch(prompt); len(m) == 2 {
				if tokBytes, err := os.ReadFile(m[1]); err == nil {
					tok := strings.TrimSpace(string(tokBytes))
					go func() {
						time.Sleep(15 * time.Millisecond)
						if rc, ok := mgr.LookupRunToken(tok); ok {
							_, _, _ = mgr.CompleteRun(ctx, rc, "recovered after restart", nil)
						}
					}()
				}
			}
			return nil
		}
		rt.onCreate = func(_, _, projectPath, prompt string, _ runtime.ConfigPatch) {
			mu.Lock()
			cleanRetryWT = projectPath
			mu.Unlock()
			if m := tokenFileExtractRe.FindStringSubmatch(prompt); len(m) == 2 {
				if tokBytes, err := os.ReadFile(m[1]); err == nil {
					tok := strings.TrimSpace(string(tokBytes))
					go func() {
						time.Sleep(15 * time.Millisecond)
						if rc, ok := mgr.LookupRunToken(tok); ok {
							_, _, _ = mgr.CompleteRun(ctx, rc, "completed clean manual retry", nil)
						}
					}()
				}
			}
		}

		mgr.Start(ctx)
		defer mgr.Shutdown()

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			cur, _ := st.GetTask(ctx, task.ID)
			if cur != nil && cur.Status == TaskStatusCompleted {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		mu.Lock()
		rSID, rWT := resumedSID, resumedWT
		mu.Unlock()
		if rSID != "sess-before-restart" || rWT != wt1 {
			t.Fatalf("expected restart recovery to resume sess=%q wt=%q, got sess=%q wt=%q", "sess-before-restart", wt1, rSID, rWT)
		}

		// Now Owner explicitly triggers RetryTask -> must provision a fresh -a3 worktree (NOT resume wt1).
		if _, err := mgr.RetryTask(ctx, task.ID); err != nil {
			t.Fatalf("RetryTask: %v", err)
		}
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			detail, _ := mgr.GetTaskDetail(ctx, task.ID)
			if detail != nil && len(detail.Runs) >= 3 && detail.Task.Status == TaskStatusCompleted {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		mu.Lock()
		crWT := cleanRetryWT
		mu.Unlock()
		if crWT == "" || crWT == wt1 || !strings.Contains(crWT, "-a3") {
			t.Fatalf("expected manual RetryTask to provision fresh -a3 worktree distinct from %q, got %q", wt1, crWT)
		}
	})

	// 3) budget.retry_strategy: "fresh" forces new -a2 worktree even on transient turn error.
	t.Run("RetryStrategyFreshProvisionsNewWorktree", func(t *testing.T) {
		repo := initTempGitRepo(t)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, cfg.EnabledCLIs); err != nil {
			t.Fatal(err)
		}
		botYAMLPath := filepath.Join(repo, ".actrl", "bots", "dev-bot", "bot.yaml")
		raw, err := os.ReadFile(botYAMLPath)
		if err != nil {
			t.Fatal(err)
		}
		updated := strings.Replace(string(raw), "max_retries: 2", "max_retries: 2\n  retry_strategy: \"fresh\"", 1)
		if err := os.WriteFile(botYAMLPath, []byte(updated), 0o600); err != nil {
			t.Fatal(err)
		}

		rt := &fakeRuntime{}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:   globalDir,
			WorktreeDir: filepath.Join(globalDir, "worktrees"),
			TokenDir:    filepath.Join(globalDir, "tokens"),
			SchedTick:   25 * time.Millisecond,
		})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}

		var (
			mu      sync.Mutex
			wtPaths []string
		)
		rt.onCreate = func(sid, agentType, projectPath, prompt string, _ runtime.ConfigPatch) {
			mu.Lock()
			wtPaths = append(wtPaths, projectPath)
			attempt := len(wtPaths)
			mu.Unlock()
			if attempt == 1 {
				time.Sleep(25 * time.Millisecond)
				rt.emitTurnFinished(agentType, sid, errors.New("transient error"))
				return
			}
			if m := tokenFileExtractRe.FindStringSubmatch(prompt); len(m) == 2 {
				if tokBytes, err := os.ReadFile(m[1]); err == nil {
					tok := strings.TrimSpace(string(tokBytes))
					go func() {
						time.Sleep(15 * time.Millisecond)
						if rc, ok := mgr.LookupRunToken(tok); ok {
							_, _, _ = mgr.CompleteRun(ctx, rc, "fresh retry done", nil)
						}
					}()
				}
			}
		}

		mgr.Start(ctx)
		defer mgr.Shutdown()

		task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "dev.code",
			Title:       "Fresh retry strategy test",
			ProjectRoot: repo,
			Fields:      map[string]any{"acceptance": []string{"fresh worktree"}},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			cur, _ := st.GetTask(ctx, task.ID)
			if cur != nil && cur.Status == TaskStatusCompleted {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(wtPaths) != 2 || wtPaths[0] == wtPaths[1] || !strings.Contains(wtPaths[1], "-a2") {
			t.Fatalf("expected fresh strategy to create distinct -a2 worktree, got %v", wtPaths)
		}
	})
}

func TestInheritWorktreeReadOnlyAutoGCProtectionAndCleanTreeCheck(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	wtDir := filepath.Join(globalDir, "worktrees")
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, cfg.EnabledCLIs); err != nil {
		t.Fatal(err)
	}

	nowUnix := time.Now().Unix()
	var nowMu sync.Mutex
	rt := &fakeRuntime{}
	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: wtDir,
		TokenDir:    filepath.Join(globalDir, "tokens"),
		SchedTick:   25 * time.Millisecond,
		CronTick:    time.Hour,
		JanitorTick: time.Hour,
		NowFunc: func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return time.Unix(nowUnix, 0)
		},
	})
	mgr.RegisterProject(repo)
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "review-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	var (
		mu          sync.Mutex
		devWT       string
		devBranch   string
		revWT       string
		revPatch    runtime.ConfigPatch
		revTok      string
		revStarted  = make(chan struct{}, 2)
		dirtyReview bool
	)

	rt.onCreate = func(sid, _, projectPath, prompt string, patch runtime.ConfigPatch) {
		m := tokenFileExtractRe.FindStringSubmatch(prompt)
		if len(m) != 2 {
			return
		}
		tokBytes, err := os.ReadFile(m[1])
		if err != nil {
			return
		}
		tok := strings.TrimSpace(string(tokBytes))
		rc, ok := mgr.LookupRunToken(tok)
		if !ok {
			return
		}
		switch rc.BotID {
		case "dev-bot":
			mu.Lock()
			devWT = projectPath
			devBranch = rc.BranchName
			mu.Unlock()
			_, _ = mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
				Type:            "code.review",
				Title:           "Review inherited worktree",
				Fields:          map[string]any{"branch": rc.BranchName},
				PermissionGrant: &protocol.TaskPermissionGrant{EmitTasks: boolPtr(false)},
			})
			_, _, _ = mgr.CompleteRun(ctx, rc, "dev done", map[string]string{"branch": rc.BranchName})
		case "review-bot":
			mu.Lock()
			revWT = projectPath
			revPatch = patch
			revTok = tok
			shouldDirty := dirtyReview
			mu.Unlock()
			if shouldDirty {
				_ = os.WriteFile(filepath.Join(projectPath, "stray-dirty.txt"), []byte("oops"), 0o600)
			}
			select {
			case revStarted <- struct{}{}:
			default:
			}
		}
	}
	rt.onSendPrompt = func(_, _, _, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
		if m := tokenFileExtractRe.FindStringSubmatch(prompt); len(m) == 2 {
			if tokBytes, err := os.ReadFile(m[1]); err == nil {
				tok := strings.TrimSpace(string(tokBytes))
				go func() {
					time.Sleep(15 * time.Millisecond)
					if rc2, ok := mgr.LookupRunToken(tok); ok {
						_, _, _ = mgr.CompleteRun(ctx, rc2, "LGTM clean", nil)
					}
				}()
			}
		}
		return nil
	}

	mgr.Start(ctx)
	defer mgr.Shutdown()

	// Disable review-bot briefly so code.review stays queued (ready) and we can verify GC protects parent worktree.
	if err := mgr.SetBotEnabled(ctx, protocol.SetBotEnabledRequest{ScopeRoot: repo, BotID: "review-bot", Enabled: false}); err != nil {
		t.Fatal(err)
	}

	devTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Build feature for inherited review",
		ProjectRoot: repo,
		Fields:      map[string]any{"acceptance": []string{"review inherits worktree"}},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := st.GetTask(ctx, devTask.ID)
		if cur != nil && cur.Status == TaskStatusCompleted {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	mu.Lock()
	dWT, dBranch := devWT, devBranch
	mu.Unlock()
	if dWT == "" || dBranch == "" {
		t.Fatalf("expected dev-bot worktree & branch provisioned")
	}

	// Fast-forward clock 48 hours past retain_hours: janitor & manual CleanupWorktree MUST NOT delete dWT
	// while child code.review task is still queued (ready)!
	nowMu.Lock()
	nowUnix += 48 * 3600
	nowMu.Unlock()
	if cleaned := mgr.RunWorktreeJanitor(ctx); cleaned != 0 {
		t.Fatalf("expected janitor to protect parent worktree while child review task is queued, cleaned=%d", cleaned)
	}
	if err := mgr.CleanupWorktree(ctx, protocol.CleanupWorktreeRequest{ProjectRoot: repo, WorktreePath: dWT}); err == nil {
		t.Fatalf("expected manual CleanupWorktree to reject worktree referenced by queued child task")
	}

	// Enable review-bot and verify it attaches to dWT with workspace-write permission and UseBotBroker=true.
	if err := mgr.SetBotEnabled(ctx, protocol.SetBotEnabledRequest{ScopeRoot: repo, BotID: "review-bot", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-revStarted:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for review-bot to start")
	}

	mu.Lock()
	rWT, rPatch, rTok := revWT, revPatch, revTok
	mu.Unlock()
	if rWT != dWT {
		t.Fatalf("expected review-bot to inherit parent worktree %q, got %q", dWT, rWT)
	}
	if rPatch.ToolApprovalMode != runtime.ToolApprovalAll || !rPatch.AutoApproveTools || !rPatch.UseBotBroker {
		t.Fatalf("expected workspace-write patch with UseBotBroker=true, got %+v", rPatch)
	}

	// Pause review-bot scheduling before failing the gate so auto-retry does not launch
	// concurrently while sneaky.txt is still on disk.
	if err := mgr.SetBotEnabled(ctx, protocol.SetBotEnabledRequest{ScopeRoot: repo, BotID: "review-bot", Enabled: false}); err != nil {
		t.Fatal(err)
	}

	// While review-bot is running, dirty the worktree -> CompleteRun MUST fail readonly-clean-tree check!
	_ = os.WriteFile(filepath.Join(dWT, "sneaky.txt"), []byte("dirty\n"), 0o600)
	rc, ok := mgr.LookupRunToken(rTok)
	if !ok {
		t.Fatalf("expected review-bot run token active")
	}
	_, gates, compErr := mgr.CompleteRun(ctx, rc, "LGTM", nil)
	if compErr != nil {
		t.Fatalf("CompleteRun error: %v", compErr)
	}
	if len(gates) == 0 || gates[0].Name != "readonly-clean-tree" || gates[0].Passed {
		t.Fatalf("expected readonly-clean-tree gate failure on dirty worktree, got %+v", gates)
	}

	// Clean up stray file, then re-enable review-bot so auto-retry resumes in-place cleanly.
	_ = os.Remove(filepath.Join(dWT, "sneaky.txt"))
	if err := mgr.SetBotEnabled(ctx, protocol.SetBotEnabledRequest{ScopeRoot: repo, BotID: "review-bot", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	children, _ := st.ListChildren(ctx, devTask.ID)
	if len(children) != 1 {
		t.Fatalf("expected 1 child review task, got %d", len(children))
	}
	revTaskID := children[0].ID
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := st.GetTask(ctx, revTaskID)
		if cur != nil && cur.Status == TaskStatusCompleted {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	revFinal, _ := st.GetTask(ctx, revTaskID)
	if revFinal == nil || revFinal.Status != TaskStatusCompleted {
		t.Fatalf("expected review task completed after cleanup, got %+v", revFinal)
	}

	// After child review completes and retention passes, janitor can now clean up dWT!
	nowMu.Lock()
	nowUnix += 48 * 3600
	nowMu.Unlock()
	if cleaned := mgr.RunWorktreeJanitor(ctx); cleaned != 1 {
		t.Fatalf("expected janitor to clean up parent worktree after child completed + retention elapsed, cleaned=%d", cleaned)
	}

	// Standalone code.review task (no parent) must fall back cleanly to detached worktree!
	standaloneRev, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:            "code.review",
		Title:           "Standalone review fallback",
		ProjectRoot:     repo,
		Fields:          map[string]any{"branch": dBranch},
		PermissionGrant: &protocol.TaskPermissionGrant{EmitTasks: boolPtr(false)},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-revStarted:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for standalone fallback review-bot")
	}
	mu.Lock()
	fallbackWT, fallbackTok := revWT, revTok
	mu.Unlock()
	if fallbackWT == "" || fallbackWT == dWT {
		t.Fatalf("expected standalone review to provision detached fallback worktree distinct from %q, got %q", dWT, fallbackWT)
	}
	if rcF, ok := mgr.LookupRunToken(fallbackTok); ok {
		_, _, _ = mgr.CompleteRun(ctx, rcF, "standalone review done", nil)
	}
	det, _ := mgr.GetTaskDetail(ctx, standaloneRev.ID)
	if det == nil || det.Task.Status != TaskStatusCompleted {
		t.Fatalf("expected standalone review completed, got %+v", det)
	}
}

func TestManagerChainDependsOnHoldsWave2UntilHumanFinishAck(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackSolo, cfg.EnabledCLIs); err != nil {
		t.Fatal(err)
	}

	rt := &fakeRuntime{}
	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: filepath.Join(globalDir, "worktrees"),
		TokenDir:    filepath.Join(globalDir, "tokens"),
		SchedTick:   25 * time.Millisecond,
	})
	mgr.RegisterProject(repo)
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "solo-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	var (
		mu           sync.Mutex
		wave2Started bool
		wave2ID      string
	)
	rt.onCreate = func(_, _, _, prompt string, _ runtime.ConfigPatch) {
		m := tokenFileExtractRe.FindStringSubmatch(prompt)
		if len(m) != 2 {
			return
		}
		tokBytes, err := os.ReadFile(m[1])
		if err != nil {
			return
		}
		rc, ok := mgr.LookupRunToken(strings.TrimSpace(string(tokBytes)))
		if !ok {
			return
		}
		mu.Lock()
		isWave2 := rc.TaskID == wave2ID
		if isWave2 {
			wave2Started = true
		}
		mu.Unlock()

		if !isWave2 {
			_, _ = mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
				Type:  DefaultTaskTypeFinish,
				Title: "Wave 1 handoff requiring ack",
				Fields: map[string]any{
					"summary":      "Wave 1 done",
					"requires_ack": true,
				},
			})
			_, _, _ = mgr.CompleteRun(ctx, rc, "Wave 1 completed", nil)
			return
		}
		_, _, _ = mgr.CompleteRun(ctx, rc, "Wave 2 completed", nil)
	}

	mgr.Start(ctx)
	defer mgr.Shutdown()

	wave1, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "general.task",
		Title:       "Wave 1",
		ProjectRoot: repo,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	wave2, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "general.task",
		Title:       "Wave 2",
		ProjectRoot: repo,
		DependsOn:   []string{wave1.ID},
		DependsMode: DependsModeChain,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	wave2ID = wave2.ID
	mu.Unlock()

	// Wait until Wave 1 completes and its human_finish ask is open.
	var finishAskID string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := mgr.ListTasks(ctx, protocol.ListTasksRequest{ProjectRoot: repo})
		if list != nil {
			for _, a := range list.OpenAsks {
				if a.Kind == AskKindHumanFinish {
					finishAskID = a.ID
					break
				}
			}
		}
		if finishAskID != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finishAskID == "" {
		t.Fatalf("expected human_finish ask for Wave 1")
	}

	// Wave 1 is completed, but its finish child is still needs_you -> Wave 2 MUST NOT have started!
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	startedEarly := wave2Started
	mu.Unlock()
	if startedEarly {
		t.Fatalf("Wave 2 started before Wave 1 finish child was acknowledged")
	}

	// Acknowledge human_finish -> ResolveAsk triggers scheduler -> Wave 2 runs and completes!
	if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
		AskID:    finishAskID,
		Decision: "acknowledge",
	}, "owner"); err != nil {
		t.Fatalf("ResolveAsk: %v", err)
	}

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := st.GetTask(ctx, wave2.ID)
		if cur != nil && cur.Status == TaskStatusCompleted {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	finalW2, _ := st.GetTask(ctx, wave2.ID)
	if finalW2 == nil || finalW2.Status != TaskStatusCompleted {
		t.Fatalf("expected Wave 2 completed after Wave 1 human_finish acknowledged, got %+v", finalW2)
	}
}

func TestInheritWorktreeConcurrentSiblingsNoCollisionAndParentRetryExclusion(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	wtDir := filepath.Join(globalDir, "worktrees")
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, cfg.EnabledCLIs); err != nil {
		t.Fatal(err)
	}

	rt := &fakeRuntime{}
	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: wtDir,
		TokenDir:    filepath.Join(globalDir, "tokens"),
		SchedTick:   25 * time.Millisecond,
	})
	mgr.RegisterProject(repo)
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "review-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		devWT    string
		revWTs   []string
		revToks  []string
		revReady = make(chan struct{}, 2)
	)
	rt.onCreate = func(_, _, projectPath, prompt string, _ runtime.ConfigPatch) {
		m := tokenFileExtractRe.FindStringSubmatch(prompt)
		if len(m) != 2 {
			return
		}
		tokBytes, err := os.ReadFile(m[1])
		if err != nil {
			return
		}
		tok := strings.TrimSpace(string(tokBytes))
		rc, ok := mgr.LookupRunToken(tok)
		if !ok {
			return
		}
		switch rc.BotID {
		case "dev-bot":
			mu.Lock()
			devWT = projectPath
			mu.Unlock()
			// Emit TWO sibling code.review tasks under the same parent dev-bot task (review-bot max_concurrency=2).
			_, _ = mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
				Type:   "code.review",
				Title:  "Sibling review 1",
				Fields: map[string]any{"branch": rc.BranchName},
			})
			_, _ = mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
				Type:   "code.review",
				Title:  "Sibling review 2",
				Fields: map[string]any{"branch": rc.BranchName},
			})
			_, _, _ = mgr.CompleteRun(ctx, rc, "dev complete", map[string]string{"branch": rc.BranchName})
		case "review-bot":
			mu.Lock()
			revWTs = append(revWTs, projectPath)
			revToks = append(revToks, tok)
			mu.Unlock()
			revReady <- struct{}{}
		}
	}

	mgr.Start(ctx)
	defer mgr.Shutdown()

	devTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Parent task with 2 concurrent reviewers",
		ProjectRoot: repo,
		Fields:      map[string]any{"acceptance": []string{"no concurrent worktree collision"}},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		select {
		case <-revReady:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for sibling reviewer %d", i+1)
		}
	}

	mu.Lock()
	dWT := devWT
	wts := append([]string(nil), revWTs...)
	toks := append([]string(nil), revToks...)
	mu.Unlock()

	if len(wts) != 2 {
		t.Fatalf("expected 2 review workdirs, got %v", wts)
	}
	if wts[0] == wts[1] {
		t.Fatalf("two concurrent sibling inherit_worktree runs MUST NOT share the same worktree %q", wts[0])
	}
	if wts[0] != dWT && wts[1] != dWT {
		t.Fatalf("expected one sibling to inherit parent worktree %q and the other to fall back, got %v", dWT, wts)
	}

	// While inherited child holds dWT, manual ResumeTask on parent devTask MUST fail with ErrSessionBusy.
	if _, err := mgr.ResumeTask(ctx, devTask.ID, "try resume while child holds worktree"); err == nil {
		t.Fatalf("expected parent ResumeTask to be blocked while inherited child holds worktree %q", dWT)
	}

	for _, tok := range toks {
		if rc, ok := mgr.LookupRunToken(tok); ok {
			_, _, _ = mgr.CompleteRun(ctx, rc, "review ok", nil)
		}
	}
}

func setupSingleConcurrencyDirectMergeBot(t *testing.T, repo string) {
	t.Helper()
	actrlDir := filepath.Join(repo, ".actrl")
	botDir := filepath.Join(actrlDir, "bots", "merge-bot")
	if err := os.MkdirAll(botDir, 0o755); err != nil {
		t.Fatal(err)
	}
	taskTypesYAML := `version: 1
types:
  pr.merge:
    description: Merge approved branch into dev
    fields:
      branch:
        type: string
        required: true
`
	botYAML := `id: merge-bot
name: Merge Bot
description: Serialized direct-repo merger
accepts:
  - pr.merge
runtime:
  cli: agy
  timeout_sec: 120
workspace:
  mode: direct
permissions:
  cli_permission: workspace-write
  actions:
    emit_tasks: false
    notify_owner: false
  approval:
    on_start: false
    on_complete: false
budget:
  max_concurrency: 1
  max_retries: 0
  retry_strategy: resume
`
	if err := os.WriteFile(filepath.Join(actrlDir, "task-types.yaml"), []byte(taskTypesYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(botDir, "bot.yaml"), []byte(botYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(botDir, "SOUL.md"), []byte("# Merge Bot\nMerge safely.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestManagerResumeTaskEnforcesMaxConcurrencyAndPreservesNote(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	setupSingleConcurrencyDirectMergeBot(t, repo)

	rt := &fakeRuntime{}
	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:           globalDir,
		WorktreeDir:         filepath.Join(globalDir, "worktrees"),
		SockPath:            filepath.Join(globalDir, "control.sock"),
		RunSockPath:         filepath.Join(globalDir, "run.sock"),
		TokenDir:            filepath.Join(globalDir, "tokens"),
		SchedTick:           25 * time.Millisecond,
		SessionDrainTimeout: -1,
	})
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "merge-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	var (
		mu              sync.Mutex
		origSessionByID = make(map[string]string)
		inFlight        int
		maxInFlight     int
		resumePrompts   = make(map[string]string) // sessionID -> prompt
		activeResumeCh  = make(chan string, 4)    // sends token of each launched resumed run
	)

	rt.onCreate = func(sid, agentType, _, prompt string, _ runtime.ConfigPatch) {
		m := tokenFileExtractRe.FindStringSubmatch(prompt)
		if len(m) != 2 {
			return
		}
		tokBytes, err := os.ReadFile(m[1])
		if err != nil {
			return
		}
		tok := strings.TrimSpace(string(tokBytes))
		rc, ok := mgr.LookupRunToken(tok)
		if !ok {
			return
		}
		mu.Lock()
		origSessionByID[rc.TaskID] = sid
		mu.Unlock()
		// Wait briefly for runsBySession binding, then fail attempt 1 (max_retries=0 -> stays failed).
		time.Sleep(25 * time.Millisecond)
		rt.emitTurnFinished(agentType, sid, errors.New("merge conflict simulated"))
	}

	rt.onSendPrompt = func(_, sessionID, _, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
		m := tokenFileExtractRe.FindStringSubmatch(prompt)
		if len(m) != 2 {
			t.Errorf("resume prompt missing token file: %s", prompt)
			return nil
		}
		tokBytes, err := os.ReadFile(m[1])
		if err != nil {
			t.Errorf("read token file: %v", err)
			return nil
		}
		tok := strings.TrimSpace(string(tokBytes))

		mu.Lock()
		inFlight++
		if inFlight > maxInFlight {
			maxInFlight = inFlight
		}
		resumePrompts[sessionID] = prompt
		mu.Unlock()

		activeResumeCh <- tok
		return nil
	}

	mgr.Start(ctx)
	defer mgr.Shutdown()

	// Create 3 tasks and wait until all 3 have completed attempt 1 as failed (with distinct sessions).
	tasks := make([]*Task, 3)
	for i := 0; i < 3; i++ {
		tk, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "pr.merge",
			Title:       fmt.Sprintf("Merge task %d", i+1),
			ProjectRoot: repo,
			Fields:      map[string]any{"branch": fmt.Sprintf("feat-%d", i+1)},
		}, "owner")
		if err != nil {
			t.Fatalf("CreateTask %d: %v", i+1, err)
		}
		tasks[i] = tk
	}

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		allFailed := true
		for _, tk := range tasks {
			cur, err := st.GetTask(ctx, tk.ID)
			if err != nil || cur.Status != TaskStatusFailed {
				allFailed = false
				break
			}
		}
		if allFailed {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	for _, tk := range tasks {
		cur, err := st.GetTask(ctx, tk.ID)
		if err != nil || cur.Status != TaskStatusFailed {
			t.Fatalf("expected task %s to be failed before resume, got %+v", tk.ID, cur)
		}
	}

	// Concurrently fire ResumeTask for all 3 tasks (plus duplicate calls on task 0) under -race.
	notes := map[string]string{
		tasks[0].ID: "merge note alpha",
		tasks[1].ID: "merge note beta",
		tasks[2].ID: "merge note gamma",
	}
	var (
		resWG     sync.WaitGroup
		dupMu     sync.Mutex
		task0OK   int
		task0Busy int
	)
	for i := 0; i < 3; i++ {
		tk := tasks[i]
		if i == 0 {
			for dup := 0; dup < 3; dup++ {
				resWG.Add(1)
				go func() {
					defer resWG.Done()
					_, rErr := mgr.ResumeTask(ctx, tk.ID, notes[tk.ID])
					dupMu.Lock()
					defer dupMu.Unlock()
					if rErr == nil {
						task0OK++
					} else {
						var rpcErr *protocol.RPCError
						if errors.As(rErr, &rpcErr) && rpcErr.Code == protocol.ErrSessionBusy {
							task0Busy++
						} else {
							t.Errorf("unexpected error on duplicate ResumeTask: %v", rErr)
						}
					}
				}()
			}
			continue
		}
		resWG.Add(1)
		go func(id string) {
			defer resWG.Done()
			if _, rErr := mgr.ResumeTask(ctx, id, notes[id]); rErr != nil {
				t.Errorf("ResumeTask(%s): %v", id, rErr)
			}
		}(tk.ID)
	}
	resWG.Wait()

	if task0OK != 1 || task0Busy != 2 {
		t.Fatalf("expected exactly 1 success and 2 ErrSessionBusy for concurrent duplicate ResumeTask, got ok=%d busy=%d", task0OK, task0Busy)
	}

	// Process the 3 resumed runs sequentially as they are scheduled one by one.
	completedResumes := 0
	for completedResumes < 3 {
		var tok string
		select {
		case tok = <-activeResumeCh:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for resumed run %d/3", completedResumes+1)
		}

		// Give scheduler a few ticks to verify it NEVER launches a 2nd concurrent run.
		time.Sleep(80 * time.Millisecond)

		activeDBCount, err := st.CountActiveRunsForBot(ctx, "merge-bot", repo)
		if err != nil {
			t.Fatal(err)
		}
		if activeDBCount != 1 {
			t.Fatalf("expected strictly 1 active run for max_concurrency=1 bot, got %d", activeDBCount)
		}

		// Verify remaining unstarted tasks are queued as ready with next_attempt_mode=resume,
		// and re-calling ResumeTask on a queued ready task is rejected with ErrSessionBusy.
		readyCount := 0
		for _, tk := range tasks {
			cur, err := st.GetTask(ctx, tk.ID)
			if err != nil {
				t.Fatal(err)
			}
			if cur.Status == TaskStatusReady {
				readyCount++
				if cur.NextAttemptMode != RetryStrategyResume {
					t.Fatalf("expected queued task %s next_attempt_mode=resume, got %q", cur.ID, cur.NextAttemptMode)
				}
				if cur.ResumeNote != notes[cur.ID] {
					t.Fatalf("expected queued task %s resume_note=%q, got %q", cur.ID, notes[cur.ID], cur.ResumeNote)
				}
				if _, dupErr := mgr.ResumeTask(ctx, cur.ID, "extra click"); dupErr == nil {
					t.Fatalf("expected ResumeTask on already-ready task %s to fail", cur.ID)
				} else {
					var rpcErr *protocol.RPCError
					if !errors.As(dupErr, &rpcErr) || rpcErr.Code != protocol.ErrSessionBusy {
						t.Fatalf("expected ErrSessionBusy on ready task %s, got %v", cur.ID, dupErr)
					}
				}
			}
		}
		wantReady := 3 - completedResumes - 1
		if readyCount != wantReady {
			t.Fatalf("expected %d tasks queued as ready while run %d is active, got %d", wantReady, completedResumes+1, readyCount)
		}

		// Complete the currently active resumed run to free the slot.
		rc, ok := mgr.LookupRunToken(tok)
		if !ok {
			t.Fatalf("active resume token not found")
		}
		mu.Lock()
		inFlight--
		mu.Unlock()
		if _, _, err := mgr.CompleteRun(ctx, rc, "Merged cleanly after resume", nil); err != nil {
			t.Fatalf("CompleteRun: %v", err)
		}
		completedResumes++
	}

	mu.Lock()
	observedMax := maxInFlight
	promptsCopy := make(map[string]string, len(resumePrompts))
	for k, v := range resumePrompts {
		promptsCopy[k] = v
	}
	origSessCopy := make(map[string]string, len(origSessionByID))
	for k, v := range origSessionByID {
		origSessCopy[k] = v
	}
	mu.Unlock()

	if observedMax != 1 {
		t.Fatalf("max_concurrency=1 violated: observed %d concurrent resumed runs", observedMax)
	}

	for _, tk := range tasks {
		cur, err := st.GetTask(ctx, tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Status != TaskStatusCompleted {
			t.Fatalf("expected task %s completed, got %s", tk.ID, cur.Status)
		}
		if cur.ResumeNote != "" || cur.NextAttemptMode != "" {
			t.Fatalf("expected resume_note and next_attempt_mode cleared after completion for %s, got note=%q mode=%q", tk.ID, cur.ResumeNote, cur.NextAttemptMode)
		}
		sid := origSessCopy[tk.ID]
		prompt, ok := promptsCopy[sid]
		if !ok {
			t.Fatalf("expected task %s to resume in-place on original session %q, got sessions %v", tk.ID, sid, promptsCopy)
		}
		if !strings.Contains(prompt, "- Resume Note: "+notes[tk.ID]) {
			t.Fatalf("expected resume prompt for %s to include note %q, got:\n%s", tk.ID, notes[tk.ID], prompt)
		}
	}
}

func TestManagerResumeTaskRespectsNeedsYouConcurrencySlot(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	setupSingleConcurrencyDirectMergeBot(t, repo)

	rt := &fakeRuntime{}
	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:           globalDir,
		WorktreeDir:         filepath.Join(globalDir, "worktrees"),
		SockPath:            filepath.Join(globalDir, "control.sock"),
		RunSockPath:         filepath.Join(globalDir, "run.sock"),
		TokenDir:            filepath.Join(globalDir, "tokens"),
		SchedTick:           25 * time.Millisecond,
		SessionDrainTimeout: -1,
	})
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "merge-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	var (
		mu            sync.Mutex
		taskBID       string
		taskBSess     string
		resumedPrompt string
		resumedCh     = make(chan string, 1)
	)

	rt.onCreate = func(sid, agentType, _, prompt string, _ runtime.ConfigPatch) {
		m := tokenFileExtractRe.FindStringSubmatch(prompt)
		if len(m) != 2 {
			return
		}
		tokBytes, err := os.ReadFile(m[1])
		if err != nil {
			return
		}
		tok := strings.TrimSpace(string(tokBytes))
		rc, ok := mgr.LookupRunToken(tok)
		if !ok {
			return
		}
		mu.Lock()
		isB := rc.TaskID == taskBID
		if isB {
			taskBSess = sid
		}
		mu.Unlock()

		time.Sleep(25 * time.Millisecond)
		if isB {
			rt.emitTurnFinished(agentType, sid, errors.New("initial failure"))
			return
		}
		// Task A pauses in needs_you while keeping its active run open.
		_, _ = mgr.RaiseAsk(ctx, rc, "Confirm force-merge?", []string{"Approve", "Cancel"})
	}

	rt.onSendPrompt = func(_, sessionID, _, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
		mu.Lock()
		resumedPrompt = prompt
		mu.Unlock()
		resumedCh <- sessionID
		return nil
	}

	mgr.Start(ctx)
	defer mgr.Shutdown()

	// Create Task B first and let it fail so it has a prior session.
	taskB, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "pr.merge",
		Title:       "Merge B",
		ProjectRoot: repo,
		Fields:      map[string]any{"branch": "feat-b"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	taskBID = taskB.ID
	mu.Unlock()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if cur, err := st.GetTask(ctx, taskB.ID); err == nil && cur.Status == TaskStatusFailed {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Now create Task A and wait for it to pause in needs_you (still occupying the 1 slot).
	taskA, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "pr.merge",
		Title:       "Merge A (paused)",
		ProjectRoot: repo,
		Fields:      map[string]any{"branch": "feat-a"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if cur, err := st.GetTask(ctx, taskA.ID); err == nil && cur.Status == TaskStatusNeedsYou {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if curA, _ := st.GetTask(ctx, taskA.ID); curA == nil || curA.Status != TaskStatusNeedsYou {
		t.Fatalf("expected task A in needs_you, got %+v", curA)
	}

	// Resume Task B while Task A holds the slot in needs_you -> Task B MUST remain queued in ready!
	if _, err := mgr.ResumeTask(ctx, taskB.ID, "resume after A clears"); err != nil {
		t.Fatalf("ResumeTask(B): %v", err)
	}
	select {
	case sid := <-resumedCh:
		t.Fatalf("task B resumed prematurely (session %s) while task A held slot in needs_you", sid)
	case <-time.After(120 * time.Millisecond):
	}
	curB, err := st.GetTask(ctx, taskB.ID)
	if err != nil {
		t.Fatal(err)
	}
	if curB.Status != TaskStatusReady || curB.NextAttemptMode != RetryStrategyResume {
		t.Fatalf("expected task B queued in ready/resume while slot occupied, got status=%s mode=%s", curB.Status, curB.NextAttemptMode)
	}

	// Cancel Task A to free the slot -> Task B must automatically resume in-place with its note.
	if _, err := mgr.CancelTask(ctx, taskA.ID, "cancelled to free slot"); err != nil {
		t.Fatalf("CancelTask(A): %v", err)
	}
	select {
	case sid := <-resumedCh:
		mu.Lock()
		wantSess := taskBSess
		gotPrompt := resumedPrompt
		mu.Unlock()
		if sid != wantSess {
			t.Fatalf("expected task B to reuse session %q, got %q", wantSess, sid)
		}
		if !strings.Contains(gotPrompt, "- Resume Note: resume after A clears") {
			t.Fatalf("expected preserved resume note in prompt, got:\n%s", gotPrompt)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for queued task B to auto-resume after task A freed slot")
	}
}

func TestBotSchemaCompleteness(t *testing.T) {
	schema := BotSchema()
	if schema.Version != "1" {
		t.Fatalf("expected schema version 1, got %q", schema.Version)
	}
	wantWS := map[string]struct {
		requiresGit  bool
		implicitLock string
	}{
		WorkspaceNone:            {false, ""},
		WorkspaceReadOnly:        {false, ""},
		WorkspaceWorktree:        {true, ""},
		WorkspaceInheritWorktree: {true, ""},
		WorkspaceBranchWorktree:  {true, "git-branch:<target_branch>"},
		WorkspaceDirect:          {false, "workspace-direct:<project_root>"},
	}
	if len(schema.WorkspaceModes) != len(wantWS) {
		t.Fatalf("expected %d workspace modes, got %d", len(wantWS), len(schema.WorkspaceModes))
	}
	for _, entry := range schema.WorkspaceModes {
		exp, ok := wantWS[entry.Name]
		if !ok {
			t.Fatalf("unexpected workspace mode %q", entry.Name)
		}
		if entry.RequiresGit != exp.requiresGit || entry.ImplicitLock != exp.implicitLock || entry.Description == "" {
			t.Fatalf("unexpected workspace mode entry %+v", entry)
		}
	}
	if len(schema.CLIPermissions) != 3 {
		t.Fatalf("expected 3 cli permissions, got %d", len(schema.CLIPermissions))
	}
	if len(schema.LockPlaceholders) != 5 {
		t.Fatalf("expected 5 lock placeholders, got %d", len(schema.LockPlaceholders))
	}
	if len(schema.DependsModes) != 2 {
		t.Fatalf("expected 2 depends_modes, got %d", len(schema.DependsModes))
	}
	packNames := make(map[string]bool)
	for _, p := range schema.StarterPacks {
		packNames[p.Name] = true
	}
	for _, want := range []string{"solo", "dev-pr-flow", "feature-branch-flow", "cron-ops", "pr-ci-hardened"} {
		if !packNames[want] {
			t.Fatalf("missing starter pack %q in BotSchema()", want)
		}
	}
}

func TestTaskGroupLifecycleContextInheritanceStageEmitAndWaitingReasons(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Configure a project with dev-bot (worktree + lock), review-bot (inherit_worktree, base_branch field), and solo-bot (readonly).
	actrlDir := filepath.Join(repo, ".actrl")
	if err := os.MkdirAll(filepath.Join(actrlDir, "bots", "dev-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(actrlDir, "bots", "review-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(actrlDir, "bots", "solo-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(actrlDir, "task-types.yaml"), []byte(`version: 1
types:
  dev.code:
    description: "Dev work"
    fields:
      base_branch:
        type: string
        default: "main"
      target_branch:
        type: string
      acceptance:
        type: "string[]"
        required: true
  code.review:
    description: "Code review"
    fields:
      branch:
        type: string
        required: true
      target_branch:
        type: string
  general.task:
    description: "Read-only task"
    fields:
      goal:
        type: string
`), 0o600)
	_ = os.WriteFile(filepath.Join(actrlDir, "bots", "dev-bot", "bot.yaml"), []byte(`id: dev-bot
name: "Dev Bot"
enabled: true
accepts: ["dev.code"]
emits: ["code.review"]
runtime: { cli: "agy", timeout_sec: 120 }
workspace: { mode: "worktree" }
permissions:
  cli_permission: "workspace-write"
  actions: { emit_tasks: true, notify_owner: true }
budget:
  max_concurrency: 3
  max_retries: 0
  locks:
    - key: "group:{{task.task_group_id}}"
      limit: 2
`), 0o600)
	_ = os.WriteFile(filepath.Join(actrlDir, "bots", "review-bot", "bot.yaml"), []byte(`id: review-bot
name: "Review Bot"
enabled: true
accepts: ["code.review"]
emits: ["finish"]
runtime: { cli: "agy", timeout_sec: 120 }
workspace: { mode: "inherit_worktree" }
permissions:
  cli_permission: "workspace-write"
  actions: { emit_tasks: true, notify_owner: true }
budget: { max_concurrency: 2, max_retries: 0 }
`), 0o600)
	_ = os.WriteFile(filepath.Join(actrlDir, "bots", "solo-bot", "bot.yaml"), []byte(`id: solo-bot
name: "Solo ReadOnly Bot"
enabled: true
accepts: ["general.task"]
emits: ["finish"]
runtime: { cli: "agy", timeout_sec: 120 }
workspace: { mode: "readonly" }
permissions:
  cli_permission: "default"
  actions: { emit_tasks: true, notify_owner: true }
  approval: { on_start: false, on_complete: false }
budget: { max_concurrency: 2, max_retries: 0 }
`), 0o600)

	var (
		mu              sync.Mutex
		groupEvents     []protocol.TaskGroupSummary
		capturedPrompts []string
		releaseDev      = make(chan struct{})
		devStarted      = make(chan string, 4)
	)
	var mgr *Manager
	frt := &fakeRuntime{}
	frt.onCreate = func(sid, _, _, prompt string, _ runtime.ConfigPatch) {
		mu.Lock()
		capturedPrompts = append(capturedPrompts, prompt)
		mu.Unlock()
		m := tokenFileExtractRe.FindStringSubmatch(prompt)
		if len(m) != 2 {
			return
		}
		tokBytes, err := os.ReadFile(m[1])
		if err != nil {
			return
		}
		rc, ok := mgr.LookupRunToken(strings.TrimSpace(string(tokBytes)))
		if !ok {
			return
		}
		switch rc.BotID {
		case "dev-bot":
			devStarted <- rc.TaskID
			<-releaseDev
			// Emit code.review WITHOUT passing target_branch so StageEmit must inherit it from group.Context!
			_, _ = mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
				Type:   "code.review",
				Title:  "Review " + rc.TaskID,
				Fields: map[string]any{"branch": rc.BranchName},
			})
			_, _, _ = mgr.CompleteRun(ctx, rc, "dev complete", nil)
		case "review-bot":
			_, _, _ = mgr.CompleteRun(ctx, rc, "review complete", nil)
		case "solo-bot":
			_, _, _ = mgr.CompleteRun(ctx, rc, "solo complete", nil)
		}
	}

	mgr = NewManager(cfg, g, st, frt, ManagerOptions{
		GlobalDir:           globalDir,
		SchedTick:           30 * time.Millisecond,
		CronTick:            1 * time.Hour,
		SessionDrainTimeout: -1,
		OnEvent: func(action string, payload any) {
			if action == protocol.EventTaskGroupUpdated {
				if s, ok := payload.(protocol.TaskGroupSummary); ok {
					mu.Lock()
					groupEvents = append(groupEvents, s)
					mu.Unlock()
				}
			}
		},
	})
	mgr.RegisterProject(repo)
	for _, bid := range []string{"dev-bot", "review-bot", "solo-bot"} {
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: bid}, "owner"); err != nil {
			t.Fatalf("TrustBot(%s): %v", bid, err)
		}
	}

	// Verify BotSummary.Locks is populated by ListBots.
	botsResp, err := mgr.ListBots(ctx, repo)
	if err != nil {
		t.Fatalf("ListBots: %v", err)
	}
	foundLocks := false
	for _, b := range botsResp.Bots {
		if b.ID == "dev-bot" && len(b.Locks) == 1 && b.Locks[0].Key == "group:{{task.task_group_id}}" && b.Locks[0].Limit == 2 {
			foundLocks = true
		}
	}
	if !foundLocks {
		t.Fatalf("expected dev-bot BotSummary.Locks populated, got %+v", botsResp.Bots)
	}

	// 1. Read-only draft group created via local-cli auto-promotes directly to active + ready on SubmitTaskGroup.
	roGroup, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "Read-Only Audit",
		Context:     map[string]any{"goal": "inspect docs"},
		Draft:       false, // local-cli MUST still force draft
	}, "local-cli")
	if err != nil {
		t.Fatalf("CreateTaskGroup(ro): %v", err)
	}
	if roGroup.Status != TaskGroupStatusDraft {
		t.Fatalf("expected local-cli group forced to draft, got %s", roGroup.Status)
	}
	// Empty submit must fail.
	if _, err := mgr.SubmitTaskGroup(ctx, roGroup.ID); err == nil {
		t.Fatalf("expected SubmitTaskGroup on empty group to fail")
	}
	roTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "general.task",
		Title:       "Check README",
		ProjectRoot: repo,
		TaskGroupID: roGroup.ID,
	}, "local-cli")
	if err != nil {
		t.Fatalf("CreateTask(ro): %v", err)
	}
	if roTask.Status != TaskStatusStaged || roTask.Fields["goal"] != "inspect docs" {
		t.Fatalf("expected staged task with inherited goal, got status=%s fields=%+v", roTask.Status, roTask.Fields)
	}
	roSubmitted, err := mgr.SubmitTaskGroup(ctx, roGroup.ID)
	if err != nil {
		t.Fatalf("SubmitTaskGroup(ro): %v", err)
	}
	if roSubmitted.Status != TaskGroupStatusActive || roSubmitted.Counts.Ready != 1 {
		t.Fatalf("expected read-only submit directly active+ready, got %+v", roSubmitted)
	}

	// 2. Write-capable draft group: draft -> submit (pending_approval, NO per-task asks) -> approve -> run!
	devGroup, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "Issue #5 Feature Rollout",
		Context: map[string]any{
			"base_branch":   "main",
			"target_branch": "feat/issue-5",
			"ignored_key":   "not-in-schema",
		},
	}, "local-cli")
	if err != nil {
		t.Fatalf("CreateTaskGroup(dev): %v", err)
	}
	t1, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Implement part 1",
		ProjectRoot: repo,
		TaskGroupID: devGroup.ID,
		Fields:      map[string]any{"acceptance": []string{"passes tests"}},
	}, "local-cli")
	if err != nil {
		t.Fatalf("CreateTask(t1): %v", err)
	}
	if t1.Status != TaskStatusStaged || t1.Fields["target_branch"] != "feat/issue-5" {
		t.Fatalf("expected staged task inheriting target_branch, got status=%s fields=%+v", t1.Status, t1.Fields)
	}
	if _, leaked := t1.Fields["ignored_key"]; leaked {
		t.Fatalf("group context keys not in typeSpec.Fields must not be copied into task fields")
	}
	t2, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Implement part 2",
		ProjectRoot: repo,
		TaskGroupID: devGroup.ID,
		Fields:      map[string]any{"acceptance": []string{"passes tests"}},
	}, "local-cli")
	if err != nil {
		t.Fatalf("CreateTask(t2): %v", err)
	}
	t3, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Implement part 3 (depends on t1)",
		ProjectRoot: repo,
		TaskGroupID: devGroup.ID,
		DependsOn:   []string{t1.ID},
		Fields:      map[string]any{"acceptance": []string{"passes tests"}},
	}, "local-cli")
	if err != nil {
		t.Fatalf("CreateTask(t3): %v", err)
	}

	// Verify NO per-task approval_start asks exist for staged draft group tasks.
	openAsks, _ := st.ListOpenAsks(ctx, repo)
	if len(openAsks) != 0 {
		t.Fatalf("expected 0 per-task asks for draft group tasks, got %d", len(openAsks))
	}

	// Submit transitions to pending_approval (NOT active).
	submitted, err := mgr.SubmitTaskGroup(ctx, devGroup.ID)
	if err != nil {
		t.Fatalf("SubmitTaskGroup(dev): %v", err)
	}
	if submitted.Status != TaskGroupStatusPendingApproval || submitted.Counts.Staged != 3 {
		t.Fatalf("expected pending_approval with 3 staged tasks, got %+v", submitted)
	}

	// Approve with bot_limits={"dev-bot": 1} -> promotes tasks to ready and starts scheduler.
	mgr.Start(ctx)
	defer mgr.Shutdown()

	approved, err := mgr.ApproveTaskGroup(ctx, protocol.ApproveTaskGroupRequest{
		TaskGroupID: devGroup.ID,
		Decision:    "approve",
		BotLimits:   map[string]int{"dev-bot": 1},
		Note:        "ship it",
	}, "owner")
	if err != nil {
		t.Fatalf("ApproveTaskGroup: %v", err)
	}
	if approved.Status != TaskGroupStatusActive || approved.BotLimits["dev-bot"] != 1 {
		t.Fatalf("unexpected approved group: %+v", approved)
	}

	// Wait for exactly 1 dev-bot task (either t1 or t2) to start; the other must report waiting_group_limit
	// and t3 (which depends on t1) must report waiting_dependencies!
	var startedID, queuedPeerID string
	select {
	case startedID = <-devStarted:
		if startedID == t1.ID {
			queuedPeerID = t2.ID
		} else if startedID == t2.ID {
			queuedPeerID = t1.ID
		} else {
			t.Fatalf("unexpected task started first: %s", startedID)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for first dev-bot task to start")
	}
	detail, err := mgr.GetTaskGroupDetail(ctx, devGroup.ID)
	if err != nil {
		t.Fatalf("GetTaskGroupDetail: %v", err)
	}
	reasons := make(map[string]string)
	for _, ts := range detail.Tasks {
		reasons[ts.ID] = ts.WaitingReason
	}
	if reasons[queuedPeerID] != "waiting_group_limit" {
		t.Fatalf("expected peer task %s waiting_group_limit, got %q", queuedPeerID, reasons[queuedPeerID])
	}
	if reasons[t3.ID] != "waiting_dependencies" {
		t.Fatalf("expected t3 waiting_dependencies, got %q", reasons[t3.ID])
	}

	// Pause the group -> ready tasks report waiting_group_paused.
	paused, err := mgr.UpdateTaskGroup(ctx, protocol.UpdateTaskGroupRequest{
		TaskGroupID: devGroup.ID,
		Status:      TaskGroupStatusPaused,
	})
	if err != nil {
		t.Fatalf("UpdateTaskGroup(paused): %v", err)
	}
	if paused.Status != TaskGroupStatusPaused {
		t.Fatalf("expected paused status, got %s", paused.Status)
	}
	peerDet, err := mgr.GetTaskDetail(ctx, queuedPeerID)
	if err != nil {
		t.Fatalf("GetTaskDetail(peer): %v", err)
	}
	if peerDet.Task.WaitingReason != "waiting_group_paused" {
		t.Fatalf("expected waiting_group_paused while group paused, got %q", peerDet.Task.WaitingReason)
	}

	// Archiving while t1 is still running must fail with ErrSessionBusy.
	if _, err := mgr.ArchiveTaskGroup(ctx, protocol.ArchiveTaskGroupRequest{TaskGroupID: devGroup.ID}); err == nil {
		t.Fatalf("expected ArchiveTaskGroup while running to fail")
	}

	// Resume group and release dev-bot runs so all tasks + StageEmit children complete.
	if _, err := mgr.UpdateTaskGroup(ctx, protocol.UpdateTaskGroupRequest{
		TaskGroupID: devGroup.ID,
		Status:      TaskGroupStatusActive,
		BotLimits:   map[string]int{"dev-bot": 2},
	}); err != nil {
		t.Fatalf("UpdateTaskGroup(active): %v", err)
	}
	close(releaseDev)

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		det, err := mgr.GetTaskGroupDetail(ctx, devGroup.ID)
		if err == nil && det.Group.Counts.Total == 6 && det.Group.Counts.Completed == 6 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	finalDet, err := mgr.GetTaskGroupDetail(ctx, devGroup.ID)
	if err != nil {
		t.Fatalf("final GetTaskGroupDetail: %v", err)
	}
	if finalDet.Group.Counts.Total != 6 || finalDet.Group.Counts.Completed != 6 || finalDet.Group.DerivedStatus != TaskStatusCompleted {
		t.Fatalf("expected 6 completed tasks (3 dev + 3 review) and derived_status=completed, got %+v", finalDet.Group)
	}

	// Verify StageEmit propagated TaskGroupID and inherited target_branch="feat/issue-5" into review child!
	children, err := st.ListChildren(ctx, t1.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("expected 1 review child for t1, got %d err=%v", len(children), err)
	}
	if children[0].TaskGroupID != devGroup.ID || children[0].Fields["target_branch"] != "feat/issue-5" {
		t.Fatalf("expected child to inherit task_group_id and target_branch, got group=%q fields=%+v", children[0].TaskGroupID, children[0].Fields)
	}

	// Verify preamble included Task Group title and context summary.
	mu.Lock()
	foundPreambleCtx := false
	for _, p := range capturedPrompts {
		if strings.Contains(p, "Task Group: Issue #5 Feature Rollout") && strings.Contains(p, `target_branch="feat/issue-5"`) {
			foundPreambleCtx = true
			break
		}
	}
	evCount := len(groupEvents)
	mu.Unlock()
	if !foundPreambleCtx {
		t.Fatalf("expected bot preamble to include Task Group title and context summary")
	}
	if evCount == 0 {
		t.Fatalf("expected EventTaskGroupUpdated emissions")
	}

	// Archive completed group succeeds and hides both the group and its member tasks from default lists.
	archived, err := mgr.ArchiveTaskGroup(ctx, protocol.ArchiveTaskGroupRequest{TaskGroupID: devGroup.ID})
	if err != nil || archived.Status != TaskGroupStatusArchived {
		t.Fatalf("ArchiveTaskGroup failed: %+v err=%v", archived, err)
	}
	if archived.Counts.Total != 6 || archived.Counts.Completed != 6 {
		t.Fatalf("expected archived group summary to preserve counts (6/6), got %+v", archived.Counts)
	}
	listResp, err := mgr.ListTaskGroups(ctx, protocol.ListTaskGroupsRequest{ProjectRoot: repo})
	if err != nil {
		t.Fatalf("ListTaskGroups: %v", err)
	}
	for _, gItem := range listResp.Groups {
		if gItem.ID == devGroup.ID {
			t.Fatalf("archived group %s should not appear in default ListTaskGroups", devGroup.ID)
		}
	}
	defaultTaskList, err := mgr.ListTasks(ctx, protocol.ListTasksRequest{ProjectRoot: repo})
	if err != nil {
		t.Fatalf("ListTasks(default): %v", err)
	}
	for _, tItem := range defaultTaskList.Tasks {
		if tItem.TaskGroupID == devGroup.ID {
			t.Fatalf("archived group %s member task %s should not appear in default ListTasks", devGroup.ID, tItem.ID)
		}
	}
	archivedTaskList, err := mgr.ListTasks(ctx, protocol.ListTasksRequest{ProjectRoot: repo, IncludeArchived: true})
	if err != nil {
		t.Fatalf("ListTasks(include_archived): %v", err)
	}
	archivedGroupTasks := 0
	for _, tItem := range archivedTaskList.Tasks {
		if tItem.TaskGroupID == devGroup.ID {
			if !tItem.Archived {
				t.Fatalf("expected archived member task %s to have archived=true", tItem.ID)
			}
			archivedGroupTasks++
		}
	}
	if archivedGroupTasks != 6 {
		t.Fatalf("expected 6 archived member tasks in ListTasks(include_archived=true), got %d", archivedGroupTasks)
	}
}

func TestBranchWorktreeExecutionCheckedOutNeedsYouAndCleanRelease(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	actrlDir := filepath.Join(repo, ".actrl")
	if err := os.MkdirAll(filepath.Join(actrlDir, "bots", "branch-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(actrlDir, "task-types.yaml"), []byte(`version: 1
types:
  branch.merge:
    description: "Integrate work onto a shared branch"
    fields:
      target_branch:
        type: string
        required: true
      create_from:
        type: string
      leave_dirty:
        type: boolean
        default: false
`), 0o600)
	_ = os.WriteFile(filepath.Join(actrlDir, "bots", "branch-bot", "bot.yaml"), []byte(`id: branch-bot
name: "Branch Integrator"
enabled: true
accepts: ["branch.merge"]
emits: ["finish"]
runtime: { cli: "agy", timeout_sec: 120 }
workspace:
  mode: "branch_worktree"
  branch_field: "target_branch"
  create_from_field: "create_from"
permissions:
  cli_permission: "workspace-write"
  actions: { emit_tasks: true, notify_owner: true }
budget:
  max_concurrency: 2
  max_retries: 2
`), 0o600)

	var (
		mu       sync.Mutex
		wtByTask = make(map[string]string)
	)
	var mgr *Manager
	frt := &fakeRuntime{}
	frt.onCreate = func(_, _, projectPath, prompt string, _ runtime.ConfigPatch) {
		m := tokenFileExtractRe.FindStringSubmatch(prompt)
		if len(m) != 2 {
			return
		}
		tokBytes, err := os.ReadFile(m[1])
		if err != nil {
			return
		}
		rc, ok := mgr.LookupRunToken(strings.TrimSpace(string(tokBytes)))
		if !ok {
			return
		}
		task, err := st.GetTask(ctx, rc.TaskID)
		if err != nil {
			return
		}
		mu.Lock()
		wtByTask[rc.TaskID] = projectPath
		mu.Unlock()

		leaveDirty, _ := task.Fields["leave_dirty"].(bool)
		if leaveDirty {
			_ = os.WriteFile(filepath.Join(projectPath, "uncommitted.txt"), []byte("dirty\n"), 0o644)
		} else {
			fname := rc.TaskID + ".txt"
			_ = os.WriteFile(filepath.Join(projectPath, fname), []byte("committed by "+rc.TaskID+"\n"), 0o644)
			runGitTest(t, projectPath, "add", fname)
			runGitTest(t, projectPath, "commit", "-m", "commit "+rc.TaskID)
		}
		_, _, _ = mgr.CompleteRun(ctx, rc, "merged on "+rc.BranchName, nil)
	}

	mgr = NewManager(cfg, g, st, frt, ManagerOptions{
		GlobalDir:           globalDir,
		SchedTick:           30 * time.Millisecond,
		CronTick:            1 * time.Hour,
		SessionDrainTimeout: -1,
	})
	mgr.RegisterProject(repo)
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "branch-bot"}, "owner"); err != nil {
		t.Fatalf("TrustBot: %v", err)
	}

	// Verify BotWorkspaceSummary exposes branch_field and create_from_field.
	botsResp, err := mgr.ListBots(ctx, repo)
	if err != nil {
		t.Fatalf("ListBots: %v", err)
	}
	if len(botsResp.Bots) != 1 || botsResp.Bots[0].Workspace.BranchField != "target_branch" || botsResp.Bots[0].Workspace.CreateFromField != "create_from" {
		t.Fatalf("expected branch_field/create_from_field in BotSummary, got %+v", botsResp.Bots)
	}

	mgr.Start(ctx)
	defer mgr.Shutdown()

	// 1. Target branch "main" is already checked out at repo -> must transition to needs_you with actionable Ask (no retry burn).
	conflictTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.merge",
		Title:       "Conflict on main",
		ProjectRoot: repo,
		Fields:      map[string]any{"target_branch": "main"},
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask(conflict): %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if cur, err := st.GetTask(ctx, conflictTask.ID); err == nil && cur.Status == TaskStatusNeedsYou {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	detConflict, err := mgr.GetTaskDetail(ctx, conflictTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detConflict.Task.Status != TaskStatusNeedsYou {
		t.Fatalf("expected needs_you for checked-out branch, got %s", detConflict.Task.Status)
	}
	if len(detConflict.Runs) != 1 {
		t.Fatalf("expected 1 run (no retry burn on ErrBranchCheckedOut), got %d", len(detConflict.Runs))
	}
	if len(detConflict.Asks) != 1 || detConflict.Asks[0].Kind != AskKindBotQuestion ||
		!strings.Contains(detConflict.Asks[0].Prompt, "main") || !strings.Contains(detConflict.Asks[0].Prompt, repo) {
		t.Fatalf("expected actionable AskKindBotQuestion naming branch & path, got %+v", detConflict.Asks)
	}

	// 2. Two sequential tasks on shared branch "feat/shared" (auto-created from main):
	//    First commits cleanly -> worktree is released immediately -> second immediately provisions & commits on top!
	clean1, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.merge",
		Title:       "Merge 1 onto feat/shared",
		ProjectRoot: repo,
		Fields:      map[string]any{"target_branch": "feat/shared", "create_from": "main"},
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask(clean1): %v", err)
	}
	clean2, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.merge",
		Title:       "Merge 2 onto feat/shared",
		ProjectRoot: repo,
		Fields:      map[string]any{"target_branch": "feat/shared", "create_from": "main"},
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask(clean2): %v", err)
	}
	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		c1, _ := mgr.GetTaskDetail(ctx, clean1.ID)
		c2, _ := mgr.GetTaskDetail(ctx, clean2.ID)
		if c1 != nil && c2 != nil &&
			c1.Task.Status == TaskStatusCompleted && c2.Task.Status == TaskStatusCompleted &&
			len(c1.Runs) > 0 && c1.Runs[0].Status == RunStatusCompleted &&
			len(c2.Runs) > 0 && c2.Runs[0].Status == RunStatusCompleted {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	c1Det, _ := mgr.GetTaskDetail(ctx, clean1.ID)
	c2Det, _ := mgr.GetTaskDetail(ctx, clean2.ID)
	if c1Det.Task.Status != TaskStatusCompleted || c2Det.Task.Status != TaskStatusCompleted {
		t.Fatalf("expected both clean branch_worktree tasks completed, got c1=%s c2=%s", c1Det.Task.Status, c2Det.Task.Status)
	}
	mu.Lock()
	wt1 := wtByTask[clean1.ID]
	wt2 := wtByTask[clean2.ID]
	mu.Unlock()
	if wt1 == "" || wt2 == "" {
		t.Fatalf("expected worktree paths recorded for clean1 and clean2")
	}
	if _, err := os.Stat(wt1); !os.IsNotExist(err) {
		t.Fatalf("expected clean worktree %s removed immediately on completion", wt1)
	}
	if _, err := os.Stat(wt2); !os.IsNotExist(err) {
		t.Fatalf("expected clean worktree %s removed immediately on completion", wt2)
	}
	foundReleaseEvent := false
	for _, ev := range c1Det.Events {
		if strings.Contains(ev.Summary, "Released clean branch worktree") {
			foundReleaseEvent = true
			break
		}
	}
	if !foundReleaseEvent {
		t.Fatalf("expected lifecycle event recording clean branch_worktree release, got %+v", c1Det.Events)
	}

	// 3. Dirty branch_worktree must be retained on disk with a warning lifecycle event.
	dirtyTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.merge",
		Title:       "Dirty branch merge",
		ProjectRoot: repo,
		Fields:      map[string]any{"target_branch": "feat/dirty", "create_from": "main", "leave_dirty": true},
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask(dirty): %v", err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if det, err := mgr.GetTaskDetail(ctx, dirtyTask.ID); err == nil && det.Task.Status == TaskStatusCompleted && len(det.Runs) > 0 && det.Runs[0].Status == RunStatusCompleted {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	dirtyDet, _ := mgr.GetTaskDetail(ctx, dirtyTask.ID)
	if dirtyDet.Task.Status != TaskStatusCompleted {
		t.Fatalf("expected dirty task completed, got %s", dirtyDet.Task.Status)
	}
	mu.Lock()
	wtDirty := wtByTask[dirtyTask.ID]
	mu.Unlock()
	if _, err := os.Stat(wtDirty); err != nil {
		t.Fatalf("expected dirty branch_worktree %s to be retained on disk: %v", wtDirty, err)
	}
	foundDirtyWarn := false
	for _, ev := range dirtyDet.Events {
		if strings.Contains(ev.Summary, "retained dirty branch worktree") {
			foundDirtyWarn = true
			break
		}
	}
	if !foundDirtyWarn {
		t.Fatalf("expected warning lifecycle event for retained dirty branch_worktree, got %+v", dirtyDet.Events)
	}
}

func TestTaskGroupWaitingLockApproveCancelAndCancelAbortsActiveRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	actrlDir := filepath.Join(repo, ".actrl")
	if err := os.MkdirAll(filepath.Join(actrlDir, "bots", "branch-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(actrlDir, "task-types.yaml"), []byte(`version: 1
types:
  branch.merge:
    description: "Branch merge"
    fields:
      target_branch:
        type: string
        required: true
      create_from:
        type: string
`), 0o600)
	_ = os.WriteFile(filepath.Join(actrlDir, "bots", "branch-bot", "bot.yaml"), []byte(`id: branch-bot
name: "Branch Bot"
enabled: true
accepts: ["branch.merge"]
emits: ["finish"]
runtime: { cli: "agy", timeout_sec: 120 }
workspace:
  mode: "branch_worktree"
  branch_field: "target_branch"
  create_from_field: "create_from"
permissions:
  cli_permission: "workspace-write"
  actions: { emit_tasks: true, notify_owner: true }
budget:
  max_concurrency: 2
  max_retries: 0
`), 0o600)

	startedCh := make(chan string, 4)
	cancelledSessCh := make(chan string, 4)
	frt := &fakeRuntime{
		onCreate: func(sid, _, _, _ string, _ runtime.ConfigPatch) {
			startedCh <- sid
		},
		onCancelTurn: func(_, sid string) {
			cancelledSessCh <- sid
		},
	}

	mgr := NewManager(cfg, g, st, frt, ManagerOptions{
		GlobalDir:           globalDir,
		SchedTick:           30 * time.Millisecond,
		CronTick:            1 * time.Hour,
		SessionDrainTimeout: -1,
	})
	mgr.RegisterProject(repo)
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "branch-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	// 1. Draft group cancelled via ApproveTaskGroup(cancel) -> staged task cancelled & group archived.
	rejGroup, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "Reject Me",
		Draft:       true,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	rejTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.merge",
		Title:       "Staged task to reject",
		ProjectRoot: repo,
		TaskGroupID: rejGroup.ID,
		Fields:      map[string]any{"target_branch": "feat/rej", "create_from": "main"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.SubmitTaskGroup(ctx, rejGroup.ID); err != nil {
		t.Fatal(err)
	}
	rejRes, err := mgr.ApproveTaskGroup(ctx, protocol.ApproveTaskGroupRequest{
		TaskGroupID: rejGroup.ID,
		Decision:    "cancel",
		Note:        "not needed",
	}, "owner")
	if err != nil {
		t.Fatalf("ApproveTaskGroup(cancel): %v", err)
	}
	if rejRes.Status != TaskGroupStatusArchived || rejRes.Counts.Cancelled != 1 {
		t.Fatalf("expected archived group with 1 cancelled task, got %+v", rejRes)
	}
	if rt, _ := st.GetTask(ctx, rejTask.ID); rt == nil || rt.Status != TaskStatusCancelled {
		t.Fatalf("expected staged task cancelled, got %+v", rt)
	}

	// 2. Active group with two branch_worktree tasks targeting the same branch:
	//    first acquires git-branch:feat/lock-test, second reports waiting_lock:git-branch:feat/lock-test.
	//    Then CancelTaskGroup aborts the active run and cancels the queued task.
	mgr.Start(ctx)
	defer mgr.Shutdown()

	lockGroup, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "Lock & Cancel Test",
		Context:     map[string]any{"target_branch": "feat/lock-test", "create_from": "main"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	lt1, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.merge",
		Title:       "Lock holder 1",
		ProjectRoot: repo,
		TaskGroupID: lockGroup.ID,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	lt2, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.merge",
		Title:       "Lock waiter 2",
		ProjectRoot: repo,
		TaskGroupID: lockGroup.ID,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}

	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for first lock task to start")
	}

	det, err := mgr.GetTaskGroupDetail(ctx, lockGroup.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundLockWait := false
	for _, ts := range det.Tasks {
		if ts.Status == TaskStatusReady && ts.WaitingReason == "waiting_lock:git-branch:feat/lock-test" {
			foundLockWait = true
		}
	}
	if !foundLockWait {
		t.Fatalf("expected second ready task to report waiting_lock:git-branch:feat/lock-test, got %+v", det.Tasks)
	}

	cancelRes, err := mgr.CancelTaskGroup(ctx, protocol.CancelTaskGroupRequest{
		TaskGroupID: lockGroup.ID,
		Reason:      "abort rollout",
	})
	if err != nil {
		t.Fatalf("CancelTaskGroup: %v", err)
	}
	if cancelRes.Counts.Cancelled != 2 || cancelRes.DerivedStatus != TaskStatusCancelled {
		t.Fatalf("expected 2 cancelled tasks and derived_status=cancelled, got %+v", cancelRes)
	}
	select {
	case <-cancelledSessCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected CancelTaskGroup to abort active runtime session")
	}
	if cur1, _ := st.GetTask(ctx, lt1.ID); cur1 == nil || cur1.Status != TaskStatusCancelled {
		t.Fatalf("expected lt1 cancelled, got %+v", cur1)
	}
	if cur2, _ := st.GetTask(ctx, lt2.ID); cur2 == nil || cur2.Status != TaskStatusCancelled {
		t.Fatalf("expected lt2 cancelled, got %+v", cur2)
	}
}

func TestBranchWorktreeCleanReleaseOnApprovalCancelAndNonResumableFailures(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	actrlDir := filepath.Join(repo, ".actrl")
	for _, bid := range []string{"approval-branch-bot", "cancel-branch-bot", "fail-branch-bot"} {
		if err := os.MkdirAll(filepath.Join(actrlDir, "bots", bid), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(actrlDir, "task-types.yaml"), []byte(`version: 1
types:
  branch.approve:
    description: "Branch work with approval on complete"
    fields:
      target_branch: { type: string, required: true }
      create_from: { type: string }
  branch.cancel:
    description: "Branch work cancelled mid-run"
    fields:
      target_branch: { type: string, required: true }
      create_from: { type: string }
  branch.fail:
    description: "Branch work failing CreateSession / fresh retry"
    fields:
      target_branch: { type: string, required: true }
      create_from: { type: string }
`), 0o600)
	_ = os.WriteFile(filepath.Join(actrlDir, "bots", "approval-branch-bot", "bot.yaml"), []byte(`id: approval-branch-bot
name: "Approval Branch Bot"
enabled: true
accepts: ["branch.approve"]
runtime: { cli: "agy", timeout_sec: 120 }
workspace:
  mode: "branch_worktree"
  branch_field: "target_branch"
  create_from_field: "create_from"
permissions:
  cli_permission: "workspace-write"
  approval: { on_start: false, on_complete: true }
budget: { max_concurrency: 2, max_retries: 0 }
`), 0o600)
	_ = os.WriteFile(filepath.Join(actrlDir, "bots", "cancel-branch-bot", "bot.yaml"), []byte(`id: cancel-branch-bot
name: "Cancel Branch Bot"
enabled: true
accepts: ["branch.cancel"]
runtime: { cli: "agy", timeout_sec: 120 }
workspace:
  mode: "branch_worktree"
  branch_field: "target_branch"
  create_from_field: "create_from"
permissions:
  cli_permission: "workspace-write"
budget: { max_concurrency: 2, max_retries: 0 }
`), 0o600)
	_ = os.WriteFile(filepath.Join(actrlDir, "bots", "fail-branch-bot", "bot.yaml"), []byte(`id: fail-branch-bot
name: "Fail Branch Bot"
enabled: true
accepts: ["branch.fail"]
runtime: { cli: "agy", timeout_sec: 120 }
workspace:
  mode: "branch_worktree"
  branch_field: "target_branch"
  create_from_field: "create_from"
permissions:
  cli_permission: "workspace-write"
budget: { max_concurrency: 2, max_retries: 1, retry_strategy: "fresh" }
`), 0o600)

	var (
		mu             sync.Mutex
		wtPaths        = make(map[string][]string)
		failFirstCount = 0
		cancel1Started = make(chan string, 2)
		cancel1TaskID  string
	)
	var mgr *Manager
	frt := &fakeRuntime{}
	frt.onCreateErr = func(_, projectPath, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
		if strings.Contains(prompt, "Fail Once Task") {
			mu.Lock()
			failFirstCount++
			n := failFirstCount
			wtPaths["fail-once"] = append(wtPaths["fail-once"], projectPath)
			mu.Unlock()
			if n == 1 {
				return &protocol.RPCError{Code: protocol.ErrInternal, Message: "simulated CreateSession failure"}
			}
		}
		return nil
	}
	frt.onCreate = func(_, _, projectPath, prompt string, _ runtime.ConfigPatch) {
		m := tokenFileExtractRe.FindStringSubmatch(prompt)
		if len(m) != 2 {
			return
		}
		tokBytes, err := os.ReadFile(m[1])
		if err != nil {
			return
		}
		rc, ok := mgr.LookupRunToken(strings.TrimSpace(string(tokBytes)))
		if !ok {
			return
		}
		mu.Lock()
		wtPaths[rc.TaskID] = append(wtPaths[rc.TaskID], projectPath)
		c1ID := cancel1TaskID
		mu.Unlock()

		switch rc.BotID {
		case "approval-branch-bot":
			fname := rc.RunID + ".txt"
			_ = os.WriteFile(filepath.Join(projectPath, fname), []byte("ok\n"), 0o644)
			runGitTest(t, projectPath, "add", fname)
			runGitTest(t, projectPath, "commit", "-m", "commit "+rc.RunID)
			_, _, _ = mgr.CompleteRun(ctx, rc, "ready for approval", nil)
		case "cancel-branch-bot":
			if rc.TaskID == c1ID {
				// Stay running with a clean worktree until cancelled.
				cancel1Started <- projectPath
				return
			}
			fname := rc.RunID + ".txt"
			_ = os.WriteFile(filepath.Join(projectPath, fname), []byte("after cancel\n"), 0o644)
			runGitTest(t, projectPath, "add", fname)
			runGitTest(t, projectPath, "commit", "-m", "commit "+rc.RunID)
			_, _, _ = mgr.CompleteRun(ctx, rc, "completed after cancel", nil)
		case "fail-branch-bot":
			fname := rc.RunID + ".txt"
			_ = os.WriteFile(filepath.Join(projectPath, fname), []byte("retry ok\n"), 0o644)
			runGitTest(t, projectPath, "add", fname)
			runGitTest(t, projectPath, "commit", "-m", "commit "+rc.RunID)
			_, _, _ = mgr.CompleteRun(ctx, rc, "succeeded on fresh retry", nil)
		}
	}

	mgr = NewManager(cfg, g, st, frt, ManagerOptions{
		GlobalDir:           globalDir,
		SchedTick:           30 * time.Millisecond,
		CronTick:            1 * time.Hour,
		SessionDrainTimeout: -1,
	})
	mgr.RegisterProject(repo)
	for _, bid := range []string{"approval-branch-bot", "cancel-branch-bot", "fail-branch-bot"} {
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: bid}, "owner"); err != nil {
			t.Fatalf("TrustBot(%s): %v", bid, err)
		}
	}
	mgr.Start(ctx)
	defer mgr.Shutdown()

	// 1. approval.on_complete=true: Task 1 releases clean branch_worktree BEFORE FinishRun,
	//    so Task 2 queued on the same branch immediately runs without ErrBranchCheckedOut,
	//    AND rejecting Task 1 re-runs cleanly on the same branch!
	ap1, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.approve",
		Title:       "Approval Task 1",
		ProjectRoot: repo,
		Fields:      map[string]any{"target_branch": "feat/approval-release", "create_from": "main"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	ap2, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.approve",
		Title:       "Approval Task 2",
		ProjectRoot: repo,
		Fields:      map[string]any{"target_branch": "feat/approval-release", "create_from": "main"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		d1, _ := mgr.GetTaskDetail(ctx, ap1.ID)
		d2, _ := mgr.GetTaskDetail(ctx, ap2.ID)
		if d1 != nil && d2 != nil && d1.Task.Status == TaskStatusNeedsYou && d2.Task.Status == TaskStatusNeedsYou {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	d1, _ := mgr.GetTaskDetail(ctx, ap1.ID)
	d2, _ := mgr.GetTaskDetail(ctx, ap2.ID)
	if d1.Task.Status != TaskStatusNeedsYou || len(d1.Asks) == 0 || d1.Asks[0].Kind != AskKindApprovalComplete {
		t.Fatalf("expected ap1 in needs_you with approval_complete ask, got status=%s asks=%+v", d1.Task.Status, d1.Asks)
	}
	if d2.Task.Status != TaskStatusNeedsYou || len(d2.Asks) == 0 || d2.Asks[0].Kind != AskKindApprovalComplete {
		t.Fatalf("expected ap2 in needs_you with approval_complete ask (no ErrBranchCheckedOut!), got status=%s asks=%+v", d2.Task.Status, d2.Asks)
	}
	mu.Lock()
	ap1WT := wtPaths[ap1.ID][0]
	ap2WT := wtPaths[ap2.ID][0]
	mu.Unlock()
	if _, err := os.Stat(ap1WT); !os.IsNotExist(err) {
		t.Fatalf("expected ap1 clean branch_worktree %s removed before FinishRun", ap1WT)
	}
	if _, err := os.Stat(ap2WT); !os.IsNotExist(err) {
		t.Fatalf("expected ap2 clean branch_worktree %s removed before FinishRun", ap2WT)
	}
	// Reject ap1 -> re-queues ready and runs attempt 2 cleanly without ErrBranchCheckedOut!
	if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
		AskID:    d1.Asks[0].ID,
		Decision: "reject",
		Note:     "re-run please",
	}, "owner"); err != nil {
		t.Fatalf("ResolveAsk(reject): %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		d1Retry, _ := mgr.GetTaskDetail(ctx, ap1.ID)
		if d1Retry != nil && len(d1Retry.Runs) >= 2 && d1Retry.Task.Status == TaskStatusNeedsYou {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	d1Retry, _ := mgr.GetTaskDetail(ctx, ap1.ID)
	if len(d1Retry.Runs) < 2 || d1Retry.Asks[len(d1Retry.Asks)-1].Kind != AskKindApprovalComplete {
		t.Fatalf("expected rejected ap1 to re-run cleanly without ErrBranchCheckedOut, got runs=%d asks=%+v", len(d1Retry.Runs), d1Retry.Asks)
	}

	// 2. CancelTask aborts active run and releases clean branch_worktree BEFORE FinishRun,
	//    so the next queued task on the same branch immediately succeeds without ErrBranchCheckedOut!
	c1, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.cancel",
		Title:       "Cancel Task 1",
		ProjectRoot: repo,
		Fields:      map[string]any{"target_branch": "feat/cancel-release", "create_from": "main"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	cancel1TaskID = c1.ID
	mu.Unlock()
	c2, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.cancel",
		Title:       "Cancel Task 2",
		ProjectRoot: repo,
		Fields:      map[string]any{"target_branch": "feat/cancel-release", "create_from": "main"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	var c1WT string
	select {
	case c1WT = <-cancel1Started:
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for cancel task 1 to start")
	}
	if _, err := mgr.CancelTask(ctx, c1.ID, "cancel to unblock c2"); err != nil {
		t.Fatalf("CancelTask(c1): %v", err)
	}
	if _, err := os.Stat(c1WT); !os.IsNotExist(err) {
		t.Fatalf("expected cancelled task's clean branch_worktree %s removed before FinishRun", c1WT)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := st.GetTask(ctx, c2.ID)
		if cur != nil && cur.Status == TaskStatusCompleted {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if cur, _ := st.GetTask(ctx, c2.ID); cur == nil || cur.Status != TaskStatusCompleted {
		t.Fatalf("expected c2 to complete cleanly after c1 cancel without ErrBranchCheckedOut, got %+v", cur)
	}

	// 3. Non-resumable failure (CreateSession error + retry_strategy=fresh):
	//    attempt 1 fails CreateSession -> clean branch_worktree released before FinishRun -> attempt 2 succeeds!
	f1, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.fail",
		Title:       "Fail Once Task",
		ProjectRoot: repo,
		Fields:      map[string]any{"target_branch": "feat/fail-release", "create_from": "main"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := st.GetTask(ctx, f1.ID)
		if cur != nil && (cur.Status == TaskStatusCompleted || cur.Status == TaskStatusFailed || cur.Status == TaskStatusNeedsYou) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	fDet, _ := mgr.GetTaskDetail(ctx, f1.ID)
	if fDet.Task.Status != TaskStatusCompleted || len(fDet.Runs) != 2 {
		t.Fatalf("expected Fail Once Task to recover on fresh attempt 2 without ErrBranchCheckedOut, got status=%s runs=%d asks=%+v",
			fDet.Task.Status, len(fDet.Runs), fDet.Asks)
	}
	mu.Lock()
	failWTs := append([]string(nil), wtPaths["fail-once"]...)
	mu.Unlock()
	if len(failWTs) < 1 {
		t.Fatalf("expected attempt 1 worktree path recorded")
	}
	if _, err := os.Stat(failWTs[0]); !os.IsNotExist(err) {
		t.Fatalf("expected attempt 1 clean branch_worktree %s removed on CreateSession failure", failWTs[0])
	}

	// 4. Exhausted retries (max_retries=0) on CreateSession failure -> clean branch_worktree released
	//    before FinishRun so a follow-up task on the same branch succeeds without ErrBranchCheckedOut.
	frt.mu.Lock()
	frt.onCreateErr = func(_, projectPath, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
		if strings.Contains(prompt, "Exhausted Fail Task") {
			mu.Lock()
			wtPaths["exhausted-fail"] = append(wtPaths["exhausted-fail"], projectPath)
			mu.Unlock()
			return &protocol.RPCError{Code: protocol.ErrInternal, Message: "fatal CreateSession error"}
		}
		return nil
	}
	frt.mu.Unlock()

	ex1, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.cancel", // max_retries: 0
		Title:       "Exhausted Fail Task",
		ProjectRoot: repo,
		Fields:      map[string]any{"target_branch": "feat/exhausted-release", "create_from": "main"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	ex2, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.cancel",
		Title:       "Follow-up After Exhausted",
		ProjectRoot: repo,
		Fields:      map[string]any{"target_branch": "feat/exhausted-release", "create_from": "main"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		c1, _ := st.GetTask(ctx, ex1.ID)
		c2, _ := st.GetTask(ctx, ex2.ID)
		if c1 != nil && c2 != nil && c1.Status == TaskStatusFailed && c2.Status == TaskStatusCompleted {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if c1, _ := st.GetTask(ctx, ex1.ID); c1 == nil || c1.Status != TaskStatusFailed {
		t.Fatalf("expected ex1 failed, got %+v", c1)
	}
	if c2, _ := st.GetTask(ctx, ex2.ID); c2 == nil || c2.Status != TaskStatusCompleted {
		t.Fatalf("expected ex2 completed after ex1 exhausted failure without ErrBranchCheckedOut, got %+v", c2)
	}
	mu.Lock()
	exWTs := append([]string(nil), wtPaths["exhausted-fail"]...)
	mu.Unlock()
	if len(exWTs) == 0 {
		t.Fatalf("expected exhausted failure worktree path recorded")
	}
	if _, err := os.Stat(exWTs[0]); !os.IsNotExist(err) {
		t.Fatalf("expected exhausted failure clean branch_worktree %s removed before FinishRun", exWTs[0])
	}
}

func TestCancelTaskGroupNotFoundErrorRecoveryPreservesCompletedAndStagedWaitingReason(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, cfg.EnabledCLIs); err != nil {
		t.Fatal(err)
	}

	var (
		evMu        sync.Mutex
		groupEvents []protocol.TaskGroupSummary
	)
	mgr := NewManager(cfg, g, st, nil, ManagerOptions{
		GlobalDir: globalDir,
		OnEvent: func(action string, payload any) {
			if action == protocol.EventTaskGroupUpdated {
				if s, ok := payload.(protocol.TaskGroupSummary); ok {
					evMu.Lock()
					groupEvents = append(groupEvents, s)
					evMu.Unlock()
				}
			}
		},
	})
	mgr.RegisterProject(repo)
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	// 1. Verify isNotFoundErr recognizes RPCError{Code: ErrNotFound} from CancelTask.
	_, nfErr := mgr.CancelTask(ctx, "tsk-missing-1234", "gone")
	if nfErr == nil || !isNotFoundErr(nfErr) {
		t.Fatalf("expected isNotFoundErr(CancelTask(missing)) == true, got err=%v", nfErr)
	}

	// 2. Verify waitingReasonResolver reports waiting_group_approval for root staged tasks in
	//    both draft and pending_approval groups, while NOT reporting it for bot-emitted staged children.
	draftTG, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "Draft Waiting Reason Group",
		Draft:       true,
	}, "local-cli")
	if err != nil {
		t.Fatal(err)
	}
	rootStaged, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Root staged task",
		ProjectRoot: repo,
		TaskGroupID: draftTG.ID,
		Fields:      map[string]any{"acceptance": []string{"ok"}},
	}, "local-cli")
	if err != nil {
		t.Fatal(err)
	}
	if rootStaged.Status != TaskStatusStaged {
		t.Fatalf("expected staged status, got %s", rootStaged.Status)
	}
	// Check draft group detail, ListTasks, and GetTaskDetail.
	detDraft, err := mgr.GetTaskGroupDetail(ctx, draftTG.ID)
	if err != nil || len(detDraft.Tasks) != 1 || detDraft.Tasks[0].WaitingReason != "waiting_group_approval" {
		t.Fatalf("expected draft root staged task waiting_group_approval in GetTaskGroupDetail, got %+v err=%v", detDraft, err)
	}
	listDraft, err := mgr.ListTasks(ctx, protocol.ListTasksRequest{TaskGroupID: draftTG.ID})
	if err != nil || len(listDraft.Tasks) != 1 || listDraft.Tasks[0].WaitingReason != "waiting_group_approval" {
		t.Fatalf("expected draft root staged task waiting_group_approval in ListTasks, got %+v err=%v", listDraft, err)
	}
	taskDetDraft, err := mgr.GetTaskDetail(ctx, rootStaged.ID)
	if err != nil || taskDetDraft.Task.WaitingReason != "waiting_group_approval" {
		t.Fatalf("expected draft root staged task waiting_group_approval in GetTaskDetail, got %+v err=%v", taskDetDraft, err)
	}

	// Submit draft -> pending_approval -> root staged task STILL reports waiting_group_approval.
	if _, err := mgr.SubmitTaskGroup(ctx, draftTG.ID); err != nil {
		t.Fatal(err)
	}
	detPending, err := mgr.GetTaskGroupDetail(ctx, draftTG.ID)
	if err != nil || len(detPending.Tasks) != 1 || detPending.Tasks[0].WaitingReason != "waiting_group_approval" {
		t.Fatalf("expected pending_approval root staged task waiting_group_approval, got %+v err=%v", detPending, err)
	}

	// Bot-emitted staged child (parent_id != '') MUST NOT report waiting_group_approval.
	stagedChild, err := st.CreateTask(ctx, Task{
		RootID:      rootStaged.ID,
		ParentID:    rootStaged.ID,
		HopCount:    1,
		Type:        "code.review",
		Title:       "Bot staged child",
		ProjectRoot: repo,
		TaskGroupID: draftTG.ID,
		Status:      TaskStatusStaged,
	})
	if err != nil {
		t.Fatal(err)
	}
	childDet, err := mgr.GetTaskDetail(ctx, stagedChild.ID)
	if err != nil || childDet.Task.WaitingReason != "" {
		t.Fatalf("expected bot-emitted staged child waiting_reason empty, got %q err=%v", childDet.Task.WaitingReason, err)
	}

	// 3. CancelTask and CancelTaskGroup MUST NOT overwrite already-completed tasks.
	actTG, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "Preserve Completed Group",
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	doneTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Already completed",
		ProjectRoot: repo,
		TaskGroupID: actTG.ID,
		Fields:      map[string]any{"acceptance": []string{"done"}},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskStatus(ctx, doneTask.ID, TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}
	queuedTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Still ready",
		ProjectRoot: repo,
		TaskGroupID: actTG.ID,
		Fields:      map[string]any{"acceptance": []string{"cancel me"}},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	// Direct CancelTask on completed task preserves completed.
	afterDirectCancel, err := mgr.CancelTask(ctx, doneTask.ID, "too late")
	if err != nil || afterDirectCancel.Status != TaskStatusCompleted {
		t.Fatalf("expected direct CancelTask to preserve completed status, got %+v err=%v", afterDirectCancel, err)
	}
	// CancelTaskGroup cancels ready task and preserves completed task.
	cancelSummary, err := mgr.CancelTaskGroup(ctx, protocol.CancelTaskGroupRequest{
		TaskGroupID: actTG.ID,
		Reason:      "abort remaining",
	})
	if err != nil {
		t.Fatalf("CancelTaskGroup: %v", err)
	}
	if cancelSummary.Status != TaskGroupStatusActive || cancelSummary.Counts.Completed != 1 || cancelSummary.Counts.Cancelled != 1 {
		t.Fatalf("expected active group with 1 completed + 1 cancelled, got %+v", cancelSummary)
	}
	if curDone, _ := st.GetTask(ctx, doneTask.ID); curDone == nil || curDone.Status != TaskStatusCompleted {
		t.Fatalf("expected doneTask still completed after CancelTaskGroup, got %+v", curDone)
	}
	if curQueued, _ := st.GetTask(ctx, queuedTask.ID); curQueued == nil || curQueued.Status != TaskStatusCancelled {
		t.Fatalf("expected queuedTask cancelled after CancelTaskGroup, got %+v", curQueued)
	}

	// 4. Error recovery: if CancelTaskGroup fails after temporarily pausing an active group,
	//    the active group MUST NOT be left stuck paused and MUST emit EventTaskGroupUpdated with restored active status.
	errGroup, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "Error Recovery Group",
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	// Flip guard to read-only after cancelling the first task so the second task fails mid-CancelTaskGroup.
	tA, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Task A triggers readonly",
		ProjectRoot: repo,
		TaskGroupID: errGroup.ID,
		Fields:      map[string]any{"acceptance": []string{"a"}},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Task B hits readonly",
		ProjectRoot: repo,
		TaskGroupID: errGroup.ID,
		Fields:      map[string]any{"acceptance": []string{"b"}},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	evMu.Lock()
	evBefore := len(groupEvents)
	evMu.Unlock()
	origOnEvent := mgr.opts.OnEvent
	mgr.opts.OnEvent = func(action string, payload any) {
		if origOnEvent != nil {
			origOnEvent(action, payload)
		}
		if action == protocol.EventTaskUpdated {
			if ts, ok := payload.(protocol.TaskSummary); ok && (ts.ID == tA.ID || ts.TaskGroupID == errGroup.ID) && ts.Status == TaskStatusCancelled {
				g.SetMode(config.ModeReadOnly)
			}
		}
	}
	_, cErr := mgr.CancelTaskGroup(ctx, protocol.CancelTaskGroupRequest{
		TaskGroupID: errGroup.ID,
		Reason:      "hit error mid-way",
	})
	g.SetMode(config.ModeControl)
	if cErr == nil {
		t.Fatalf("expected CancelTaskGroup to fail when machine flips read-only mid-cancel")
	}
	persistedErrGrp, err := st.GetTaskGroup(ctx, errGroup.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persistedErrGrp.Status != TaskGroupStatusActive {
		t.Fatalf("expected active group restored from temporary pause on CancelTaskGroup error, got %s", persistedErrGrp.Status)
	}
	evMu.Lock()
	foundRestoredEvent := false
	for _, ev := range groupEvents[evBefore:] {
		if ev.ID == errGroup.ID && ev.Status == TaskGroupStatusActive {
			foundRestoredEvent = true
		}
	}
	evMu.Unlock()
	if !foundRestoredEvent {
		t.Fatalf("expected EventTaskGroupUpdated emitted when restoring paused group after CancelTaskGroup error")
	}
}

func TestBuildBotPreambleForbidsBuiltinQuestionTools(t *testing.T) {
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 1. Primary hydra CLI when available in PATH.
	mgr := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: filepath.Join(globalDir, "worktrees"),
		TokenDir:    filepath.Join(globalDir, "tokens"),
		RunSockPath: filepath.Join(globalDir, "run.sock"),
		LookPath: func(name string) (string, error) {
			if name == "hydra" {
				return "/usr/local/bin/hydra", nil
			}
			return "", fmt.Errorf("not found")
		},
	})

	preamble := mgr.buildBotPreamble(
		Task{ID: "tsk-1", RootID: "tsk-1", Type: "dev.code", Title: "Fix bug", ProjectRoot: globalDir},
		TaskRun{ID: "run-1", Attempt: 1},
		BotSpec{ID: "dev-bot", SoulMD: "Test soul"},
		nil,
		&RunTokenContext{TokenFile: filepath.Join(globalDir, "run-1.tok")},
	)

	for _, want := range []string{
		"You are operating as an autonomous Hydra Bot.",
		"## Hydra Task Control CLI (Mandatory Protocol)",
		"ask_question",
		"ask_user_question",
		"requestUserInput",
		"hydra task ask",
		"hydra --sock ",
	} {
		if !strings.Contains(preamble, want) {
			t.Fatalf("expected buildBotPreamble to contain %q, got:\n%s", want, preamble)
		}
	}

	// 2. Fallback to legacy actrl CLI when hydra is absent from PATH.
	legacyMgr := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: filepath.Join(globalDir, "worktrees"),
		TokenDir:    filepath.Join(globalDir, "tokens"),
		RunSockPath: filepath.Join(globalDir, "run.sock"),
		LookPath: func(name string) (string, error) {
			if name == "actrl" {
				return "/usr/local/bin/actrl", nil
			}
			return "", fmt.Errorf("not found")
		},
	})
	legacyPreamble := legacyMgr.buildBotPreamble(
		Task{ID: "tsk-2", RootID: "tsk-2", Type: "dev.code", Title: "Fix bug", ProjectRoot: globalDir},
		TaskRun{ID: "run-2", Attempt: 1},
		BotSpec{ID: "dev-bot", SoulMD: "Test soul"},
		nil,
		&RunTokenContext{TokenFile: filepath.Join(globalDir, "run-2.tok")},
	)
	for _, want := range []string{
		"## Hydra Task Control CLI (Mandatory Protocol)",
		"actrl task ask",
		"actrl --sock ",
	} {
		if !strings.Contains(legacyPreamble, want) {
			t.Fatalf("expected legacy fallback buildBotPreamble to contain %q, got:\n%s", want, legacyPreamble)
		}
	}
}

func TestResolveCLIBinaryNonPATHAndReadOnlyPolicy(t *testing.T) {
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	makeExec := func(t *testing.T, dir, name string, mode os.FileMode) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}

	sockPath := filepath.Join(globalDir, "run.sock")
	tokenFile := filepath.Join(globalDir, "run-1.tok")

	assertPrefixValid := func(t *testing.T, label, prefix string) {
		t.Helper()
		if !strings.Contains(prefix, "--sock") || !strings.Contains(prefix, "--token-file") {
			t.Fatalf("%s: expected --sock and --token-file in prefix, got %q", label, prefix)
		}
	}

	// 1. Live self-update transition: hydra extracted alongside agent-server (not in PATH),
	// while legacy actrl IS in PATH. Must prefer runnable absolute hydra path over actrl,
	// while keeping short display name "hydra" in prose.
	t.Run("NonPATHHydraAlongsideAgentServerPreferredOverPATHActrl", func(t *testing.T) {
		companionDir := filepath.Join(t.TempDir(), "agent-bin")
		hydraPath := makeExec(t, companionDir, "hydra", 0o755)

		mgr := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
			GlobalDir:     globalDir,
			RunSockPath:   sockPath,
			CLISearchDirs: []string{companionDir},
			LookPath: func(name string) (string, error) {
				if name == "actrl" {
					return "/usr/local/bin/actrl", nil
				}
				return "", fmt.Errorf("not found")
			},
		})

		gotCmd, gotDisplay := mgr.resolveCLIBinary()
		if gotCmd != hydraPath || gotDisplay != "hydra" {
			t.Fatalf("resolveCLIBinary() = (%q, %q), want (%q, %q)", gotCmd, gotDisplay, hydraPath, "hydra")
		}
		prefix := mgr.runCLIPrefix(tokenFile)
		if !strings.HasPrefix(prefix, hydraPath+" --sock ") {
			t.Fatalf("expected runCLIPrefix to start with %q, got %q", hydraPath+" --sock ", prefix)
		}
		assertPrefixValid(t, "companion hydra", prefix)

		preamble := mgr.buildBotPreamble(
			Task{ID: "tsk-1", RootID: "tsk-1", Type: "dev.code", Title: "Fix", ProjectRoot: globalDir},
			TaskRun{ID: "run-1", Attempt: 1},
			BotSpec{ID: "dev-bot", SoulMD: "Test"},
			nil,
			&RunTokenContext{TokenFile: tokenFile},
		)
		if !strings.Contains(preamble, prefix+" task complete") {
			t.Fatalf("expected preamble to contain runnable prefix %q, got:\n%s", prefix, preamble)
		}
		if !strings.Contains(preamble, "always use `hydra task ask`") {
			t.Fatalf("expected preamble prose to use short display name `hydra task ask`, got:\n%s", preamble)
		}
	})

	// 2. Non-PATH hydra in a directory containing spaces / quotes is properly shell-quoted
	// and keeps valid --sock / --token-file quoting.
	t.Run("NonPATHHydraWithSpacesQuotedAndAutoApproved", func(t *testing.T) {
		spacedDir := filepath.Join(t.TempDir(), "My Hydra's Bin")
		hydraPath := makeExec(t, spacedDir, "hydra", 0o755)
		wantQuoted := "'" + strings.ReplaceAll(hydraPath, "'", `'\''`) + "'"

		mgr := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
			GlobalDir:     globalDir,
			RunSockPath:   sockPath,
			CLISearchDirs: []string{spacedDir},
			LookPath: func(string) (string, error) {
				return "", fmt.Errorf("not found")
			},
		})

		gotCmd, gotDisplay := mgr.resolveCLIBinary()
		if gotCmd != wantQuoted || gotDisplay != "hydra" {
			t.Fatalf("resolveCLIBinary() = (%q, %q), want (%q, %q)", gotCmd, gotDisplay, wantQuoted, "hydra")
		}
		prefix := mgr.runCLIPrefix(tokenFile)
		assertPrefixValid(t, "spaced hydra path", prefix)
	})

	// 3. Fallback to non-PATH legacy actrl when neither hydra nor actrl is in PATH.
	t.Run("NonPATHLegacyActrlFallback", func(t *testing.T) {
		legacyDir := filepath.Join(t.TempDir(), "legacy bin")
		actrlPath := makeExec(t, legacyDir, "actrl", 0o755)
		wantQuoted := "'" + actrlPath + "'"

		mgr := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
			GlobalDir:     globalDir,
			RunSockPath:   sockPath,
			CLISearchDirs: []string{legacyDir},
			LookPath: func(string) (string, error) {
				return "", fmt.Errorf("not found")
			},
		})

		gotCmd, gotDisplay := mgr.resolveCLIBinary()
		if gotCmd != wantQuoted || gotDisplay != "actrl" {
			t.Fatalf("resolveCLIBinary() = (%q, %q), want (%q, %q)", gotCmd, gotDisplay, wantQuoted, "actrl")
		}
		prefix := mgr.runCLIPrefix(tokenFile)
		assertPrefixValid(t, "non-PATH actrl", prefix)

		preamble := mgr.buildBotPreamble(
			Task{ID: "tsk-2", RootID: "tsk-2", Type: "dev.code", Title: "Fix", ProjectRoot: globalDir},
			TaskRun{ID: "run-2", Attempt: 1},
			BotSpec{ID: "dev-bot", SoulMD: "Test"},
			nil,
			&RunTokenContext{TokenFile: tokenFile},
		)
		if !strings.Contains(preamble, "always use `actrl task ask`") {
			t.Fatalf("expected legacy prose to use short display name `actrl task ask`, got:\n%s", preamble)
		}
	})

	// 4. Non-executable hydra file is ignored, falling back to PATH actrl; when neither exists, default to bare hydra.
	t.Run("NonExecutableIgnoredAndDefaultHydra", func(t *testing.T) {
		dir := t.TempDir()
		makeExec(t, dir, "hydra", 0o644) // not executable

		mgrFallback := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
			GlobalDir:     globalDir,
			RunSockPath:   sockPath,
			CLISearchDirs: []string{dir},
			LookPath: func(name string) (string, error) {
				if name == "actrl" {
					return "/usr/local/bin/actrl", nil
				}
				return "", fmt.Errorf("not found")
			},
		})
		if cmd, display := mgrFallback.resolveCLIBinary(); cmd != "actrl" || display != "actrl" {
			t.Fatalf("expected non-executable hydra to fall back to PATH actrl, got (%q, %q)", cmd, display)
		}

		mgrDefault := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
			GlobalDir:     globalDir,
			RunSockPath:   sockPath,
			CLISearchDirs: []string{dir},
			LookPath: func(string) (string, error) {
				return "", fmt.Errorf("not found")
			},
		})
		if cmd, display := mgrDefault.resolveCLIBinary(); cmd != "hydra" || display != "hydra" {
			t.Fatalf("expected default (hydra, hydra) when no CLI binary found, got (%q, %q)", cmd, display)
		}
	})

	// 5. Default production lookup (nil LookPath / nil CLISearchDirs) discovers ~/.local/bin/hydra.
	t.Run("DefaultHomeLocalBinDiscovery", func(t *testing.T) {
		fakeHome := t.TempDir()
		emptyPathDir := t.TempDir()
		hydraPath := makeExec(t, filepath.Join(fakeHome, ".local", "bin"), "hydra", 0o755)
		t.Setenv("HOME", fakeHome)
		t.Setenv("PATH", emptyPathDir)

		mgr := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
			GlobalDir:   globalDir,
			RunSockPath: sockPath,
		})
		gotCmd, gotDisplay := mgr.resolveCLIBinary()
		if gotCmd != hydraPath || gotDisplay != "hydra" {
			t.Fatalf("resolveCLIBinary() with HOME/.local/bin/hydra = (%q, %q), want (%q, %q)", gotCmd, gotDisplay, hydraPath, "hydra")
		}
		assertPrefixValid(t, "home local bin hydra", mgr.runCLIPrefix(tokenFile))
	})
}

func TestManagerArchiveTaskGroupRejectsNonTerminalAndCascadesTerminal(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mgr := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: filepath.Join(globalDir, "worktrees"),
		TokenDir:    filepath.Join(globalDir, "tokens"),
		RunSockPath: filepath.Join(globalDir, "run.sock"),
	})

	assertSessionBusy := func(t *testing.T, label string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected ErrSessionBusy, got nil", label)
		}
		var rpcErr *protocol.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrSessionBusy {
			t.Fatalf("%s: expected RPCError(%s), got %v", label, protocol.ErrSessionBusy, err)
		}
	}

	// 1. Draft group with a staged task must fail ArchiveTaskGroup with ErrSessionBusy.
	draftGrp, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "Draft Staged Group",
		Draft:       true,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	stagedTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        DefaultTaskTypeGeneral,
		Title:       "Staged member",
		ProjectRoot: repo,
		TaskGroupID: draftGrp.ID,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.ArchiveTaskGroup(ctx, protocol.ArchiveTaskGroupRequest{TaskGroupID: draftGrp.ID})
	assertSessionBusy(t, "staged member", err)

	// 2. Active group with ready, pending_approval, and needs_you member tasks must fail ArchiveTaskGroup.
	activeGrp, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "Active Non-Terminal Group",
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	memberTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        DefaultTaskTypeGeneral,
		Title:       "Ready member",
		ProjectRoot: repo,
		TaskGroupID: activeGrp.ID,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	for _, stVal := range []string{TaskStatusReady, TaskStatusPendingApproval, TaskStatusNeedsYou} {
		if err := st.UpdateTaskStatus(ctx, memberTask.ID, stVal); err != nil {
			t.Fatal(err)
		}
		_, err = mgr.ArchiveTaskGroup(ctx, protocol.ArchiveTaskGroupRequest{TaskGroupID: activeGrp.ID})
		assertSessionBusy(t, stVal+" member", err)
	}

	// 3. Create an unrelated group whose completed task must remain visible when activeGrp is archived.
	otherGrp, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "Other Active Group",
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	otherTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        DefaultTaskTypeGeneral,
		Title:       "Other group completed member",
		ProjectRoot: repo,
		TaskGroupID: otherGrp.ID,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskStatus(ctx, otherTask.ID, TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}

	// 4. Transition activeGrp member to terminal (cancelled via CancelTaskGroup) and archive activeGrp.
	if _, err := mgr.CancelTaskGroup(ctx, protocol.CancelTaskGroupRequest{
		TaskGroupID: activeGrp.ID,
		Reason:      "ready to archive",
	}); err != nil {
		t.Fatalf("CancelTaskGroup: %v", err)
	}
	archivedSummary, err := mgr.ArchiveTaskGroup(ctx, protocol.ArchiveTaskGroupRequest{TaskGroupID: activeGrp.ID})
	if err != nil {
		t.Fatalf("ArchiveTaskGroup after cancel: %v", err)
	}
	if archivedSummary.Status != TaskGroupStatusArchived || archivedSummary.Counts.Total != 1 || archivedSummary.Counts.Cancelled != 1 {
		t.Fatalf("unexpected archived summary: %+v", archivedSummary)
	}

	// Default ListTasks must exclude activeGrp's archived member while keeping stagedTask and otherTask.
	defaultTasks, err := mgr.ListTasks(ctx, protocol.ListTasksRequest{ProjectRoot: repo})
	if err != nil {
		t.Fatalf("ListTasks(default): %v", err)
	}
	seenIDs := make(map[string]bool, len(defaultTasks.Tasks))
	for _, tk := range defaultTasks.Tasks {
		seenIDs[tk.ID] = true
		if tk.TaskGroupID == activeGrp.ID {
			t.Fatalf("archived group member %s leaked into default ListTasks", tk.ID)
		}
	}
	if !seenIDs[stagedTask.ID] || !seenIDs[otherTask.ID] {
		t.Fatalf("expected unrelated tasks (%s, %s) to remain in default ListTasks, got %+v", stagedTask.ID, otherTask.ID, seenIDs)
	}

	// IncludeArchived=true and GetTaskGroupDetail must still preserve the archived member and group counts.
	allTasks, err := mgr.ListTasks(ctx, protocol.ListTasksRequest{ProjectRoot: repo, IncludeArchived: true})
	if err != nil {
		t.Fatalf("ListTasks(include_archived): %v", err)
	}
	foundArchivedMember := false
	for _, tk := range allTasks.Tasks {
		if tk.ID == memberTask.ID {
			if !tk.Archived {
				t.Fatalf("expected %s archived=true", tk.ID)
			}
			foundArchivedMember = true
		}
	}
	if !foundArchivedMember {
		t.Fatalf("expected archived member %s in ListTasks(include_archived=true)", memberTask.ID)
	}
	det, err := mgr.GetTaskGroupDetail(ctx, activeGrp.ID)
	if err != nil {
		t.Fatalf("GetTaskGroupDetail: %v", err)
	}
	if det.Group.Counts.Total != 1 || det.Group.Counts.Cancelled != 1 || len(det.Tasks) != 1 {
		t.Fatalf("expected GetTaskGroupDetail to preserve archived tasks and counts, got %+v", det)
	}
}

func TestSubmitTaskGroupPendingApprovalNotifyOnceAndCountNeedsYou(t *testing.T) {
	ctx := context.Background()
	globalDir := t.TempDir()
	repo := initTempGitRepo(t)
	cfg, g := newTestGuard(t, []string{globalDir, repo})
	cfg.MachineID = "m-notify-1"
	cfg.MachineName = "BuildMac"
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	actrlDir := filepath.Join(repo, ".actrl")
	if err := os.MkdirAll(filepath.Join(actrlDir, "bots", "dev-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(actrlDir, "bots", "ro-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(actrlDir, "task-types.yaml"), []byte(`types:
  dev.code:
    description: "Write code"
  ro.check:
    description: "Read-only check"
`), 0o600)
	_ = os.WriteFile(filepath.Join(actrlDir, "bots", "dev-bot", "bot.yaml"), []byte(`id: dev-bot
name: "Dev Bot"
enabled: true
accepts: ["dev.code"]
emits: ["finish"]
runtime: { cli: "agy", timeout_sec: 120 }
workspace: { mode: "worktree" }
permissions:
  cli_permission: "workspace-write"
  actions: { emit_tasks: true, notify_owner: true }
budget: { max_concurrency: 1, max_retries: 0 }
`), 0o600)
	_ = os.WriteFile(filepath.Join(actrlDir, "bots", "ro-bot", "bot.yaml"), []byte(`id: ro-bot
name: "RO Bot"
enabled: true
accepts: ["ro.check"]
emits: ["finish"]
runtime: { cli: "agy", timeout_sec: 120 }
workspace: { mode: "readonly" }
permissions:
  cli_permission: "default"
  actions: { emit_tasks: false, notify_owner: true }
  approval: { on_start: false, on_complete: false }
budget: { max_concurrency: 1, max_retries: 0 }
`), 0o600)

	var (
		evMu        sync.Mutex
		groupEvents []protocol.TaskGroupSummary
	)
	mgr := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
		GlobalDir: globalDir,
		OnEvent: func(action string, payload any) {
			if action == protocol.EventTaskGroupUpdated {
				if s, ok := payload.(protocol.TaskGroupSummary); ok {
					evMu.Lock()
					groupEvents = append(groupEvents, s)
					evMu.Unlock()
				}
			}
		},
	})
	mgr.RegisterProject(repo)
	for _, bid := range []string{"dev-bot", "ro-bot"} {
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: bid}, "owner"); err != nil {
			t.Fatalf("TrustBot(%s): %v", bid, err)
		}
	}

	// 1. Read-only draft group -> SubmitTaskGroup auto-activates with Notify=false.
	roGrp, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "RO Audit",
		Draft:       true,
	}, "local-cli")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "ro.check",
		Title:       "Inspect",
		ProjectRoot: repo,
		TaskGroupID: roGrp.ID,
	}, "local-cli"); err != nil {
		t.Fatal(err)
	}
	evMu.Lock()
	groupEvents = nil
	evMu.Unlock()

	roSubmitted, err := mgr.SubmitTaskGroup(ctx, roGrp.ID)
	if err != nil {
		t.Fatalf("SubmitTaskGroup(ro): %v", err)
	}
	if roSubmitted.Status != TaskGroupStatusActive || roSubmitted.Notify {
		t.Fatalf("unexpected roSubmitted: %+v", roSubmitted)
	}
	evMu.Lock()
	if len(groupEvents) != 1 || groupEvents[0].Notify || groupEvents[0].Status != TaskGroupStatusActive {
		evMu.Unlock()
		t.Fatalf("expected read-only submit event with Notify=false, got %+v", groupEvents)
	}
	groupEvents = nil
	evMu.Unlock()

	// 2. Write-capable draft group -> SubmitTaskGroup emits Notify=true with MachineID/MachineName,
	//    while returning plain summary (Notify=false).
	devGrp, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "Needs Approval Rollout",
		Draft:       true,
	}, "local-cli")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Write feature",
		ProjectRoot: repo,
		TaskGroupID: devGrp.ID,
	}, "local-cli"); err != nil {
		t.Fatal(err)
	}
	evMu.Lock()
	groupEvents = nil
	evMu.Unlock()

	submitted, err := mgr.SubmitTaskGroup(ctx, devGrp.ID)
	if err != nil {
		t.Fatalf("SubmitTaskGroup(dev): %v", err)
	}
	if submitted.Status != TaskGroupStatusPendingApproval {
		t.Fatalf("expected pending_approval, got %s", submitted.Status)
	}
	if submitted.Notify || submitted.MachineID != "" || submitted.MachineName != "" {
		t.Fatalf("expected RPC return summary without notify/machine metadata, got %+v", submitted)
	}
	evMu.Lock()
	if len(groupEvents) != 1 {
		evMu.Unlock()
		t.Fatalf("expected 1 EventTaskGroupUpdated on submit, got %d", len(groupEvents))
	}
	subEv := groupEvents[0]
	groupEvents = nil
	evMu.Unlock()
	if !subEv.Notify || subEv.Status != TaskGroupStatusPendingApproval || subEv.MachineID != "m-notify-1" || subEv.MachineName != "BuildMac" {
		t.Fatalf("unexpected submit pending_approval event: %+v", subEv)
	}

	// CountNeedsYou reflects the 1 pending_approval task group.
	cnt, err := mgr.CountNeedsYou(ctx)
	if err != nil || cnt != 1 {
		t.Fatalf("Manager.CountNeedsYou: got (%d, %v), want (1, nil)", cnt, err)
	}

	// 3. UpdateTaskGroup on a pending_approval group MUST leave Notify=false.
	updated, err := mgr.UpdateTaskGroup(ctx, protocol.UpdateTaskGroupRequest{
		TaskGroupID: devGrp.ID,
		Title:       "Needs Approval Rollout (edited)",
	})
	if err != nil {
		t.Fatalf("UpdateTaskGroup: %v", err)
	}
	if updated.Status != TaskGroupStatusPendingApproval || updated.Notify {
		t.Fatalf("unexpected UpdateTaskGroup return: %+v", updated)
	}
	evMu.Lock()
	if len(groupEvents) != 1 || groupEvents[0].Notify || groupEvents[0].Status != TaskGroupStatusPendingApproval {
		evMu.Unlock()
		t.Fatalf("expected UpdateTaskGroup event with Notify=false, got %+v", groupEvents)
	}
	groupEvents = nil
	evMu.Unlock()

	// 4. ApproveTaskGroup transitions to active with Notify=false and drops CountNeedsYou back to 0.
	if _, err := mgr.ApproveTaskGroup(ctx, protocol.ApproveTaskGroupRequest{
		TaskGroupID: devGrp.ID,
		Decision:    "approve",
	}, "owner"); err != nil {
		t.Fatalf("ApproveTaskGroup: %v", err)
	}
	evMu.Lock()
	if len(groupEvents) != 1 || groupEvents[0].Notify || groupEvents[0].Status != TaskGroupStatusActive {
		evMu.Unlock()
		t.Fatalf("expected ApproveTaskGroup event with Notify=false, got %+v", groupEvents)
	}
	evMu.Unlock()

	cnt, err = mgr.CountNeedsYou(ctx)
	if err != nil || cnt != 0 {
		t.Fatalf("Manager.CountNeedsYou after approve: got (%d, %v), want (0, nil)", cnt, err)
	}
}

func TestManagerArchiveTasksArchivesCompletedTaskGroupsAtomicallyAndEmitsEvents(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var (
		evMu           sync.Mutex
		archivedEvents []protocol.TaskGroupSummary
	)
	mgr := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: filepath.Join(globalDir, "worktrees"),
		TokenDir:    filepath.Join(globalDir, "tokens"),
		RunSockPath: filepath.Join(globalDir, "run.sock"),
		OnEvent: func(action string, payload any) {
			if action != protocol.EventTaskGroupUpdated {
				return
			}
			if summary, ok := payload.(protocol.TaskGroupSummary); ok && summary.Status == TaskGroupStatusArchived {
				evMu.Lock()
				archivedEvents = append(archivedEvents, summary)
				evMu.Unlock()
			}
		},
	})

	doneGrp, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "Completed Sprint",
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	doneTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        DefaultTaskTypeGeneral,
		Title:       "Finished subtask",
		ProjectRoot: repo,
		TaskGroupID: doneGrp.ID,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskStatus(ctx, doneTask.ID, TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}

	inProgressGrp, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
		ProjectRoot: repo,
		Title:       "In-Progress Sprint",
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	inProgDone, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        DefaultTaskTypeGeneral,
		Title:       "Already done subtask inside active group",
		ProjectRoot: repo,
		TaskGroupID: inProgressGrp.ID,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskStatus(ctx, inProgDone.ID, TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}
	inProgReady, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        DefaultTaskTypeGeneral,
		Title:       "Still ready subtask inside active group",
		ProjectRoot: repo,
		TaskGroupID: inProgressGrp.ID,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}

	standaloneDone, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        DefaultTaskTypeGeneral,
		Title:       "Standalone done task",
		ProjectRoot: repo,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskStatus(ctx, standaloneDone.ID, TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}

	resp, err := mgr.ArchiveTasks(ctx, protocol.ArchiveTasksRequest{
		ProjectRoot: repo,
	})
	if err != nil {
		t.Fatalf("Manager.ArchiveTasks: %v", err)
	}
	if resp.ArchivedGroups != 1 || resp.Archived != 2 || resp.Purged != 0 {
		t.Fatalf("unexpected ArchiveTasksResponse: %+v (want ArchivedGroups=1, Archived=2, Purged=0)", resp)
	}

	// Default ListTaskGroups must omit doneGrp and keep inProgressGrp.
	groupsResp, err := mgr.ListTaskGroups(ctx, protocol.ListTaskGroupsRequest{ProjectRoot: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(groupsResp.Groups) != 1 || groupsResp.Groups[0].ID != inProgressGrp.ID {
		t.Fatalf("expected only inProgressGrp remaining, got %+v", groupsResp.Groups)
	}

	// Default ListTasks must retain BOTH subtasks of inProgressGrp (including the completed one!) and omit doneTask & standaloneDone.
	tasksResp, err := mgr.ListTasks(ctx, protocol.ListTasksRequest{ProjectRoot: repo})
	if err != nil {
		t.Fatal(err)
	}
	remaining := make(map[string]bool, len(tasksResp.Tasks))
	for _, tk := range tasksResp.Tasks {
		remaining[tk.ID] = true
	}
	if !remaining[inProgDone.ID] || !remaining[inProgReady.ID] || len(remaining) != 2 {
		t.Fatalf("expected only inProgressGrp subtasks (%s, %s) remaining, got %+v", inProgDone.ID, inProgReady.ID, remaining)
	}

	evMu.Lock()
	defer evMu.Unlock()
	if len(archivedEvents) != 1 || archivedEvents[0].ID != doneGrp.ID {
		t.Fatalf("expected 1 archived task_group.updated event for %s, got %+v", doneGrp.ID, archivedEvents)
	}
}

func TestManagerArchiveTasksPreservesActiveStandaloneChains(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mgr := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: filepath.Join(globalDir, "worktrees"),
		TokenDir:    filepath.Join(globalDir, "tokens"),
		RunSockPath: filepath.Join(globalDir, "run.sock"),
	})

	// Standalone root completed, with one completed child and one active (running) child.
	rootTask, err := st.CreateTask(ctx, Task{
		Type:        DefaultTaskTypeGeneral,
		Title:       "Standalone chain root",
		ProjectRoot: repo,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	doneChild, err := st.CreateTask(ctx, Task{
		RootID:      rootTask.RootID,
		ParentID:    rootTask.ID,
		HopCount:    1,
		Type:        DefaultTaskTypeFinish,
		Title:       "Completed sibling notice",
		ProjectRoot: repo,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	runningChild, err := st.CreateTask(ctx, Task{
		RootID:      rootTask.RootID,
		ParentID:    rootTask.ID,
		HopCount:    1,
		Type:        DefaultTaskTypeGeneral,
		Title:       "Running downstream repair",
		ProjectRoot: repo,
		Status:      TaskStatusRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	resp1, err := mgr.ArchiveTasks(ctx, protocol.ArchiveTasksRequest{ProjectRoot: repo})
	if err != nil {
		t.Fatalf("Manager.ArchiveTasks #1: %v", err)
	}
	if resp1.Archived != 0 || resp1.ArchivedGroups != 0 {
		t.Fatalf("expected 0 archived while standalone chain has running child, got %+v", resp1)
	}

	// All 3 tasks must still appear in default ListTasks.
	list1, err := mgr.ListTasks(ctx, protocol.ListTasksRequest{ProjectRoot: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(list1.Tasks) != 3 {
		t.Fatalf("expected 3 unarchived tasks in active standalone chain, got %d", len(list1.Tasks))
	}

	// Complete runningChild -> all 3 tasks archive together.
	if err := st.UpdateTaskStatus(ctx, runningChild.ID, TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}
	resp2, err := mgr.ArchiveTasks(ctx, protocol.ArchiveTasksRequest{ProjectRoot: repo})
	if err != nil {
		t.Fatalf("Manager.ArchiveTasks #2: %v", err)
	}
	if resp2.Archived != 3 || resp2.ArchivedGroups != 0 {
		t.Fatalf("expected 3 archived once standalone chain completes, got %+v", resp2)
	}
	for _, id := range []string{rootTask.ID, doneChild.ID, runningChild.ID} {
		tk, err := st.GetTask(ctx, id)
		if err != nil || !tk.Archived {
			t.Fatalf("expected task %s archived=true, got %+v err=%v", id, tk, err)
		}
	}
}

func TestBuildBotPreambleProvenanceAndTaskGroupDescription(t *testing.T) {
	ctx := context.Background()
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mgr := NewManager(cfg, g, st, &fakeRuntime{}, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: filepath.Join(globalDir, "worktrees"),
		TokenDir:    filepath.Join(globalDir, "tokens"),
		RunSockPath: filepath.Join(globalDir, "run.sock"),
	})
	rc := &RunTokenContext{TokenFile: filepath.Join(globalDir, "run.tok")}
	insertRun := func(t *testing.T, r TaskRun) {
		t.Helper()
		_, err := st.db.ExecContext(ctx, `
			INSERT INTO task_runs (id, task_id, bot_id, attempt, agent_type, branch_name, status, started_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ID, r.TaskID, r.BotID, r.Attempt, r.AgentType, r.BranchName, r.Status, time.Now().Unix(),
		)
		if err != nil {
			t.Fatal(err)
		}
	}

	t.Run("StandaloneRootOmitsSystemVerifiedReferenceContext", func(t *testing.T) {
		root, err := st.CreateTask(ctx, Task{
			ID:          "tsk-root-only",
			RootID:      "tsk-root-only",
			Type:        "dev.code",
			Title:       "Standalone root feature",
			ProjectRoot: globalDir,
			CreatedBy:   "owner",
			BodyMD:      "Implement standalone feature",
		})
		if err != nil {
			t.Fatal(err)
		}
		preamble := mgr.buildBotPreamble(
			*root,
			TaskRun{ID: "run-root-only", TaskID: root.ID, Attempt: 1},
			BotSpec{ID: "dev-bot", SoulMD: "Test soul"},
			nil,
			rc,
		)
		if strings.Contains(preamble, "### System-Verified Reference Context") {
			t.Fatalf("expected standalone root task to omit System-Verified Reference Context, got:\n%s", preamble)
		}
	})

	t.Run("OneHopParentEqualsRootNoDuplicationAndLatestRunGate", func(t *testing.T) {
		root, err := st.CreateTask(ctx, Task{
			ID:          "tsk-root-1hop",
			RootID:      "tsk-root-1hop",
			Type:        "dev.code",
			Title:       "Origin feature spec",
			ProjectRoot: globalDir,
			CreatedBy:   "owner",
			Fields: map[string]any{
				"base_branch":   "dev",
				"target_branch": "feat/issue-37",
			},
			BodyMD: "Original owner acceptance criteria: preserve all edge cases.",
		})
		if err != nil {
			t.Fatal(err)
		}
		insertRun(t, TaskRun{
			ID:         "run-1hop-a1",
			TaskID:     root.ID,
			BotID:      "old-bot",
			Attempt:    1,
			BranchName: "hydra/old-bot/attempt-1",
			Status:     RunStatusFailed,
		})
		insertRun(t, TaskRun{
			ID:         "run-1hop-a2",
			TaskID:     root.ID,
			BotID:      "dev-bot",
			Attempt:    2,
			BranchName: "hydra/dev-bot/tsk-root-1hop",
			Status:     RunStatusCompleted,
		})
		// Seed early gate event + >200 progress events + latest gate event to verify
		// GetLatestEventByKind never misses late gate events past ListEvents' default limit.
		if _, err := st.AppendEvent(ctx, TaskEvent{
			TaskID:  root.ID,
			RunID:   "run-1hop-a1",
			Kind:    "gate",
			Summary: `Gate "go-test" failed (exit=1, 500ms)`,
		}); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 205; i++ {
			if _, err := st.AppendEvent(ctx, TaskEvent{
				TaskID:  root.ID,
				RunID:   "run-1hop-a2",
				Kind:    "progress",
				Summary: fmt.Sprintf("step %d", i),
			}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := st.AppendEvent(ctx, TaskEvent{
			TaskID:  root.ID,
			RunID:   "run-1hop-a2",
			Kind:    "gate",
			Summary: `Gate "go-test" passed (exit=0, 1234ms)`,
		}); err != nil {
			t.Fatal(err)
		}

		child, err := st.CreateTask(ctx, Task{
			ID:          "tsk-child-1hop",
			RootID:      root.ID,
			ParentID:    root.ID,
			HopCount:    1,
			Type:        "code.review",
			Title:       "Review: Origin feature spec",
			ProjectRoot: globalDir,
			CreatedBy:   "bot:dev-bot",
			BodyMD:      "Upstream bot claims everything works.",
		})
		if err != nil {
			t.Fatal(err)
		}

		preamble := mgr.buildBotPreamble(
			*child,
			TaskRun{ID: "run-child-1hop", TaskID: child.ID, Attempt: 1},
			BotSpec{ID: "review-bot", SoulMD: "Review soul"},
			nil,
			rc,
		)

		for _, want := range []string{
			"### System-Verified Reference Context (Read-Only, from tasks.db)",
			"#### Origin Task",
			"- ID: `tsk-root-1hop`",
			"- Type: `dev.code`",
			"- Title: Origin feature spec",
			"- Created By: `owner`",
			`"target_branch": "feat/issue-37"`,
			"Original owner acceptance criteria: preserve all edge cases.",
			"#### Direct Parent Context",
			"- Direct Parent Bot: `dev-bot`",
			"- Direct Parent Run Branch: `hydra/dev-bot/tsk-root-1hop`",
			`- Direct Parent Latest Gate: Gate "go-test" passed (exit=0, 1234ms)`,
		} {
			if !strings.Contains(preamble, want) {
				t.Fatalf("expected 1-hop preamble to contain %q, got:\n%s", want, preamble)
			}
		}
		// Must not duplicate root task as a Direct Parent Task line when ParentID == RootID.
		if strings.Contains(preamble, "- Direct Parent Task:") {
			t.Fatalf("expected 1-hop preamble (ParentID == RootID) not to duplicate Direct Parent Task, got:\n%s", preamble)
		}
		// Must pick latest run, not attempt 1.
		if strings.Contains(preamble, "hydra/old-bot/attempt-1") {
			t.Fatalf("expected 1-hop preamble to use latest parent run branch, got:\n%s", preamble)
		}
		if strings.Contains(preamble, `Gate "go-test" failed`) {
			t.Fatalf("expected 1-hop preamble to use latest gate event, got:\n%s", preamble)
		}
	})

	t.Run("MultiHopParentDistinctFromRootIncludesBoth", func(t *testing.T) {
		root, err := st.CreateTask(ctx, Task{
			ID:          "tsk-root-mh",
			RootID:      "tsk-root-mh",
			Type:        "issue.triage",
			Title:       "Triage issue #37",
			ProjectRoot: globalDir,
			CreatedBy:   "owner",
			Fields:      map[string]any{"issue": 37},
			BodyMD:      "Root issue specification for #37.",
		})
		if err != nil {
			t.Fatal(err)
		}
		parent, err := st.CreateTask(ctx, Task{
			ID:          "tsk-parent-mh",
			RootID:      root.ID,
			ParentID:    root.ID,
			HopCount:    1,
			Type:        "dev.code",
			Title:       "Implement #37 provenance context",
			ProjectRoot: globalDir,
			CreatedBy:   "bot:triage-bot",
			BodyMD:      "Dev implementation details.",
		})
		if err != nil {
			t.Fatal(err)
		}
		insertRun(t, TaskRun{
			ID:         "run-parent-mh",
			TaskID:     parent.ID,
			BotID:      "dev-bot",
			Attempt:    1,
			BranchName: "hydra/dev-bot/tsk-parent-mh",
			Status:     RunStatusCompleted,
		})
		if _, err := st.AppendEvent(ctx, TaskEvent{
			TaskID:  parent.ID,
			RunID:   "run-parent-mh",
			Kind:    "gate",
			Summary: `Gate "web-build" passed (exit=0, 800ms)`,
		}); err != nil {
			t.Fatal(err)
		}

		grandchild, err := st.CreateTask(ctx, Task{
			ID:          "tsk-grandchild-mh",
			RootID:      root.ID,
			ParentID:    parent.ID,
			HopCount:    2,
			Type:        "code.review",
			Title:       "Review: Implement #37 provenance context",
			ProjectRoot: globalDir,
			CreatedBy:   "bot:dev-bot",
			BodyMD:      "Please review my PR.",
		})
		if err != nil {
			t.Fatal(err)
		}

		preamble := mgr.buildBotPreamble(
			*grandchild,
			TaskRun{ID: "run-grandchild-mh", TaskID: grandchild.ID, Attempt: 1},
			BotSpec{ID: "review-bot", SoulMD: "Review soul"},
			nil,
			rc,
		)

		for _, want := range []string{
			"### System-Verified Reference Context (Read-Only, from tasks.db)",
			"- ID: `tsk-root-mh`",
			"- Type: `issue.triage`",
			"- Title: Triage issue #37",
			"- Created By: `owner`",
			"Root issue specification for #37.",
			"- Direct Parent Task: `tsk-parent-mh` (`dev.code`) — Implement #37 provenance context",
			"- Direct Parent Bot: `dev-bot`",
			"- Direct Parent Run Branch: `hydra/dev-bot/tsk-parent-mh`",
			`- Direct Parent Latest Gate: Gate "web-build" passed (exit=0, 800ms)`,
		} {
			if !strings.Contains(preamble, want) {
				t.Fatalf("expected multi-hop preamble to contain %q, got:\n%s", want, preamble)
			}
		}
	})

	t.Run("LargeUTF8OriginBodyTruncatedSafely", func(t *testing.T) {
		// Repeat a 3-byte Chinese rune + 4-byte emoji so truncation lands inside multi-byte sequences.
		unit := "需求说明🚀"
		largeBody := strings.Repeat(unit, 800) + "TAIL_SENTINEL_MUST_NOT_APPEAR"
		root, err := st.CreateTask(ctx, Task{
			ID:          "tsk-root-utf8",
			RootID:      "tsk-root-utf8",
			Type:        "dev.code",
			Title:       "Large UTF-8 root spec",
			ProjectRoot: globalDir,
			CreatedBy:   "owner",
			BodyMD:      largeBody,
		})
		if err != nil {
			t.Fatal(err)
		}
		child, err := st.CreateTask(ctx, Task{
			ID:          "tsk-child-utf8",
			RootID:      root.ID,
			ParentID:    root.ID,
			HopCount:    1,
			Type:        "code.review",
			Title:       "Review UTF-8 spec",
			ProjectRoot: globalDir,
		})
		if err != nil {
			t.Fatal(err)
		}

		preamble := mgr.buildBotPreamble(
			*child,
			TaskRun{ID: "run-child-utf8", TaskID: child.ID, Attempt: 1},
			BotSpec{ID: "review-bot", SoulMD: "Review soul"},
			nil,
			rc,
		)
		if !utf8.ValidString(preamble) {
			t.Fatalf("expected truncated preamble to remain valid UTF-8")
		}
		if !strings.Contains(preamble, "... (truncated)") {
			t.Fatalf("expected truncated origin body marker in preamble, got:\n%s", preamble)
		}
		if strings.Contains(preamble, "TAIL_SENTINEL_MUST_NOT_APPEAR") {
			t.Fatalf("expected tail sentinel to be truncated out of origin body")
		}
	})

	t.Run("TaskGroupDescriptionInjectedAndUTF8Truncated", func(t *testing.T) {
		longDesc := "架构背景：" + strings.Repeat("安全边界与审计要求🔒", 100) + "DESC_TAIL_SENTINEL"
		tg, err := st.CreateTaskGroup(ctx, TaskGroup{
			ID:          "tg-desc-1",
			ProjectRoot: globalDir,
			Title:       "Issue #37 Feature Group",
			Description: longDesc,
			Context:     map[string]any{"branch": "feat/issue-37"},
			CreatedBy:   "owner",
		})
		if err != nil {
			t.Fatal(err)
		}
		tk, err := st.CreateTask(ctx, Task{
			ID:          "tsk-tg-1",
			RootID:      "tsk-tg-1",
			Type:        "dev.code",
			Title:       "Task inside group with description",
			ProjectRoot: globalDir,
			TaskGroupID: tg.ID,
		})
		if err != nil {
			t.Fatal(err)
		}

		preamble := mgr.buildBotPreamble(
			*tk,
			TaskRun{ID: "run-tg-1", TaskID: tk.ID, Attempt: 1},
			BotSpec{ID: "dev-bot", SoulMD: "Dev soul"},
			nil,
			rc,
		)
		if !utf8.ValidString(preamble) {
			t.Fatalf("expected preamble with truncated TaskGroup.Description to be valid UTF-8")
		}
		for _, want := range []string{
			"- Task Group: Issue #37 Feature Group (`tg-desc-1`)",
			"- Task Group Description: 架构背景：",
			"... (truncated)",
			`- Task Group Context: branch="feat/issue-37"`,
		} {
			if !strings.Contains(preamble, want) {
				t.Fatalf("expected preamble to contain %q, got:\n%s", want, preamble)
			}
		}
		if strings.Contains(preamble, "DESC_TAIL_SENTINEL") {
			t.Fatalf("expected TaskGroup.Description tail sentinel to be truncated")
		}

		// Empty description should omit the Task Group Description line.
		tgEmpty, err := st.CreateTaskGroup(ctx, TaskGroup{
			ID:          "tg-desc-empty",
			ProjectRoot: globalDir,
			Title:       "No Desc Group",
			CreatedBy:   "owner",
		})
		if err != nil {
			t.Fatal(err)
		}
		tkEmpty, err := st.CreateTask(ctx, Task{
			ID:          "tsk-tg-empty",
			RootID:      "tsk-tg-empty",
			Type:        "dev.code",
			Title:       "Task inside group without description",
			ProjectRoot: globalDir,
			TaskGroupID: tgEmpty.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		emptyPreamble := mgr.buildBotPreamble(
			*tkEmpty,
			TaskRun{ID: "run-tg-empty", TaskID: tkEmpty.ID, Attempt: 1},
			BotSpec{ID: "dev-bot", SoulMD: "Dev soul"},
			nil,
			rc,
		)
		if strings.Contains(emptyPreamble, "- Task Group Description:") {
			t.Fatalf("expected empty TaskGroup.Description to be omitted, got:\n%s", emptyPreamble)
		}
	})
}

func setupIssue45TestRepo(t *testing.T, devMaxHops, reviewMaxHops int) string {
	t.Helper()
	repo := initTempGitRepo(t)
	actrlDir := filepath.Join(repo, ".actrl")
	for _, botID := range []string{"dev-bot", "review-bot", "merge-bot", "pr-bot", "solo-bot"} {
		if err := os.MkdirAll(filepath.Join(actrlDir, "bots", botID), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(actrlDir, "bots", botID, "SOUL.md"), []byte("# "+botID+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(actrlDir, "bots", botID, "MEMORY.md"), []byte("# mem\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	taskTypesYAML := `version: 1
types:
  dev.code:
    description: "Dev task"
    fields: {}
  code.review:
    description: "Review task"
    fields: {}
  branch.merge:
    description: "Merge task"
    fields: {}
  feature.pr:
    description: "PR task"
    fields: {}
  solo.work:
    description: "Solo task"
    fields: {}
  finish:
    description: "Finish"
    fields: {}
`
	if err := os.WriteFile(filepath.Join(actrlDir, "task-types.yaml"), []byte(taskTypesYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	writeBot := func(id, yaml string) {
		if err := os.WriteFile(filepath.Join(actrlDir, "bots", id, "bot.yaml"), []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeBot("dev-bot", fmt.Sprintf(`id: dev-bot
name: "Dev Bot"
accepts: [dev.code]
emits: [code.review]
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
  max_concurrency: 2
  max_retries: 0
  max_hops: %d
`, devMaxHops))
	writeBot("review-bot", fmt.Sprintf(`id: review-bot
name: "Review Bot"
accepts: [code.review]
emits: [branch.merge, dev.code]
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
  max_concurrency: 2
  max_retries: 0
  max_hops: %d
`, reviewMaxHops))
	writeBot("merge-bot", `id: merge-bot
name: "Merge Bot"
accepts: [branch.merge]
emits: [finish]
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
  max_concurrency: 2
  max_retries: 0
  max_hops: 10
`)
	writeBot("pr-bot", `id: pr-bot
name: "PR Bot"
accepts: [feature.pr]
emits: [finish]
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
  max_concurrency: 2
  max_retries: 0
  max_hops: 10
`)
	writeBot("solo-bot", `id: solo-bot
name: "Solo Bot"
accepts: [solo.work]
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
budget:
  max_concurrency: 2
  max_retries: 0
  max_hops: 10
`)
	return repo
}

func waitActiveRunTokenForTask(t *testing.T, mgr *Manager, st *Store, taskID string, minAttempt int) (*RunTokenContext, TaskRun) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runs, err := st.ListRuns(ctx, taskID)
		if err == nil {
			for i := len(runs) - 1; i >= 0; i-- {
				r := runs[i]
				if r.Attempt >= minAttempt && r.Status == RunStatusRunning && r.SessionID != "" {
					mgr.mu.Lock()
					rc := mgr.runsByID[r.ID]
					mgr.mu.Unlock()
					if rc != nil && rc.SessionID != "" {
						return rc, r
					}
				}
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for active run (attempt>=%d) on task %s", minAttempt, taskID)
	return nil, TaskRun{}
}

func TestCompleteRunGuardsNeedsYouOpenAsksAndIntermediateRelayBots(t *testing.T) {
	ctx := context.Background()
	repo := setupIssue45TestRepo(t, 4, 4)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rt := &fakeRuntime{}
	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:           globalDir,
		WorktreeDir:         filepath.Join(globalDir, "worktrees"),
		TokenDir:            filepath.Join(globalDir, "tokens"),
		SchedTick:           25 * time.Millisecond,
		SessionDrainTimeout: -1,
	})
	for _, botID := range []string{"dev-bot", "merge-bot", "solo-bot"} {
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: botID}, "owner"); err != nil {
			t.Fatal(err)
		}
	}
	mgr.Start(ctx)
	defer mgr.Shutdown()

	// 1. Pure intermediate relay bot (dev-bot: emits=[code.review], emit_tasks=true):
	//    - Rejects 0-child CompleteRun with ERR_BAD_REQUEST while keeping rc active.
	//    - Rejects CompleteRun with ERR_SESSION_BUSY when bot_question or runtime_interaction ask is open, keeping rc active.
	//    - Succeeds once asks are resolved AND downstream code.review is staged.
	devTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Guard test dev task",
		ProjectRoot: repo,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	rc, run := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 1)

	// 1a. Zero-child completion rejected with ERR_BAD_REQUEST and rc remains active.
	if _, _, compErr := mgr.CompleteRun(ctx, rc, "premature done", nil); compErr == nil {
		t.Fatalf("expected CompleteRun with 0 staged children to be rejected for dev-bot")
	} else {
		var rpcErr *protocol.RPCError
		if !errors.As(compErr, &rpcErr) || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("expected ERR_BAD_REQUEST, got %v", compErr)
		}
	}
	if gotRC, ok := mgr.LookupRunToken(rc.Token); !ok || gotRC != rc || gotRC.State != runStateActive {
		t.Fatalf("expected rc to remain active after ERR_BAD_REQUEST rejection, ok=%v rc=%+v", ok, gotRC)
	}

	// 1b. Open bot_question ask -> CompleteRun rejected with ERR_SESSION_BUSY and rc remains active.
	qAsk, err := mgr.RaiseAsk(ctx, rc, "Need clarification?", []string{"Approve", "Cancel"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, compErr := mgr.CompleteRun(ctx, rc, "try complete during ask", nil); compErr == nil {
		t.Fatalf("expected CompleteRun during bot_question ask to be rejected")
	} else {
		var rpcErr *protocol.RPCError
		if !errors.As(compErr, &rpcErr) || rpcErr.Code != protocol.ErrSessionBusy {
			t.Fatalf("expected ERR_SESSION_BUSY during bot_question ask, got %v", compErr)
		}
	}
	if gotRC, ok := mgr.LookupRunToken(rc.Token); !ok || gotRC.State != runStateActive {
		t.Fatalf("expected rc active after ERR_SESSION_BUSY rejection")
	}
	if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{AskID: qAsk.ID, Decision: "approve"}, "owner"); err != nil {
		t.Fatal(err)
	}

	// 1c. Open runtime_interaction ask -> CompleteRun rejected with ERR_SESSION_BUSY and rc remains active.
	rt.emitInteractionRequested(run.AgentType, run.SessionID, protocol.PendingInteraction{
		InteractionID: "int-guard-1",
		Kind:          "approval",
		Title:         "Approve command",
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cnt, _ := st.CountOpenAsksForTask(ctx, devTask.ID); cnt > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, _, compErr := mgr.CompleteRun(ctx, rc, "try complete during runtime interaction", nil); compErr == nil {
		t.Fatalf("expected CompleteRun during runtime_interaction ask to be rejected")
	} else {
		var rpcErr *protocol.RPCError
		if !errors.As(compErr, &rpcErr) || rpcErr.Code != protocol.ErrSessionBusy {
			t.Fatalf("expected ERR_SESSION_BUSY during runtime_interaction ask, got %v", compErr)
		}
	}
	rt.emitInteractionResolved(run.AgentType, run.SessionID, "int-guard-1")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cur, _ := st.GetTask(ctx, devTask.ID); cur != nil && cur.Status == TaskStatusRunning {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 1d. Now StageEmit code.review + CompleteRun succeeds!
	if _, err := mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
		Type:  "code.review",
		Title: "Review guard test",
	}); err != nil {
		t.Fatalf("StageEmit after rejected CompleteRun: %v", err)
	}
	completed, _, err := mgr.CompleteRun(ctx, rc, "dev done with review staged", nil)
	if err != nil {
		t.Fatalf("CompleteRun after StageEmit: %v", err)
	}
	if completed.Status != TaskStatusCompleted {
		t.Fatalf("expected completed, got %q", completed.Status)
	}

	// 2. Bots with "finish" in emits (merge-bot), empty emits (solo-bot), or emit_tasks=false override
	//    must still complete cleanly with 0 staged children.
	mergeTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "branch.merge",
		Title:       "Merge bot zero-child ok",
		ProjectRoot: repo,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	mergeRC, _ := waitActiveRunTokenForTask(t, mgr, st, mergeTask.ID, 1)
	if res, _, err := mgr.CompleteRun(ctx, mergeRC, "merged without child", nil); err != nil || res.Status != TaskStatusCompleted {
		t.Fatalf("expected merge-bot (emits=[finish]) to complete with 0 children, got res=%+v err=%v", res, err)
	}

	soloTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "solo.work",
		Title:       "Solo bot zero-child ok",
		ProjectRoot: repo,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	soloRC, _ := waitActiveRunTokenForTask(t, mgr, st, soloTask.ID, 1)
	if res, _, err := mgr.CompleteRun(ctx, soloRC, "solo done", nil); err != nil || res.Status != TaskStatusCompleted {
		t.Fatalf("expected solo-bot (empty emits, emit_tasks=false) to complete with 0 children, got res=%+v err=%v", res, err)
	}

	noEmitDevTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:            "dev.code",
		Title:           "Dev bot emit_tasks=false override ok",
		ProjectRoot:     repo,
		PermissionGrant: &protocol.TaskPermissionGrant{EmitTasks: boolPtr(false)},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	noEmitRC, _ := waitActiveRunTokenForTask(t, mgr, st, noEmitDevTask.ID, 1)
	if res, _, err := mgr.CompleteRun(ctx, noEmitRC, "done with emit_tasks=false", nil); err != nil || res.Status != TaskStatusCompleted {
		t.Fatalf("expected dev-bot with emit_tasks=false override to complete with 0 children, got res=%+v err=%v", res, err)
	}
}

func TestMaxHopsApprovalLoopPersistenceActiveClosedAndSendPromptFailure(t *testing.T) {
	ctx := context.Background()

	// Case A: Active session hits max_hops -> deduped ask -> CompleteRun rejected with ERR_SESSION_BUSY ->
	// ResolveAsk(approve) persists extra_hops+=hopLimitGrantIncrement and bumps rc.MaxHops -> retry StageEmit succeeds &
	// propagates extra_hops to child -> child inherits extra_hops within new limit, then stops when exceeding it.
	t.Run("CaseA_ActiveSessionAndDownstreamPropagation", func(t *testing.T) {
		if hopLimitGrantIncrement != 6 {
			t.Fatalf("expected hopLimitGrantIncrement=6, got %d", hopLimitGrantIncrement)
		}
		wantExtra := hopLimitGrantIncrement
		wantMaxHops := 1 + wantExtra
		repo := setupIssue45TestRepo(t, 1, 1)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		var (
			mu          sync.Mutex
			sentPrompts []string
		)
		rt := &fakeRuntime{
			onSendPrompt: func(_, _, _, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
				mu.Lock()
				sentPrompts = append(sentPrompts, prompt)
				mu.Unlock()
				return nil
			},
		}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:           globalDir,
			WorktreeDir:         filepath.Join(globalDir, "worktrees"),
			TokenDir:            filepath.Join(globalDir, "tokens"),
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
		})
		for _, botID := range []string{"dev-bot", "review-bot", "merge-bot"} {
			if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: botID}, "owner"); err != nil {
				t.Fatal(err)
			}
		}
		mgr.Start(ctx)
		defer mgr.Shutdown()

		// Seed dev.code already at hop_count=1 so nextHop=2 exceeds dev-bot max_hops=1.
		devTask, err := st.CreateTask(ctx, Task{
			Type:        "dev.code",
			Title:       "Hop limit active session",
			ProjectRoot: repo,
			HopCount:    1,
			Status:      TaskStatusReady,
		})
		if err != nil {
			t.Fatal(err)
		}
		mgr.triggerSchedule()
		rc, _ := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 1)

		// First StageEmit hits max_hops=1 -> creates 1 open hop_limit ask.
		if _, err := mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Review hop 2",
		}); err == nil {
			t.Fatalf("expected StageEmit to fail with max_hops exceeded")
		}
		// Second StageEmit must dedupe (still only 1 open ask).
		if _, err := mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Review hop 2 duplicate",
		}); err == nil {
			t.Fatalf("expected duplicate StageEmit to still fail with max_hops exceeded")
		}
		asks, err := st.ListAsksByTask(ctx, devTask.ID)
		if err != nil || len(asks) != 1 {
			t.Fatalf("expected exactly 1 deduped hop_limit ask, got %d err=%v", len(asks), err)
		}

		// CompleteRun while hop_limit ask is open must fail with ERR_SESSION_BUSY and keep rc active.
		if _, _, compErr := mgr.CompleteRun(ctx, rc, "cannot complete yet", nil); compErr == nil {
			t.Fatalf("expected CompleteRun to be rejected while hop_limit ask is open")
		} else {
			var rpcErr *protocol.RPCError
			if !errors.As(compErr, &rpcErr) || rpcErr.Code != protocol.ErrSessionBusy {
				t.Fatalf("expected ERR_SESSION_BUSY, got %v", compErr)
			}
		}
		if gotRC, ok := mgr.LookupRunToken(rc.Token); !ok || gotRC.State != runStateActive {
			t.Fatalf("expected rc to remain active after ERR_SESSION_BUSY")
		}

		// Owner approves hop_limit ask -> persists extra_hops=+6, bumps rc.MaxHops=7, sends guidance prompt.
		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    asks[0].ID,
			Decision: "approve",
			Note:     "go ahead",
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk(approve): %v", err)
		}
		reloadedDev, err := st.GetTask(ctx, devTask.ID)
		if err != nil || reloadedDev.ExtraHops != wantExtra || reloadedDev.Status != TaskStatusRunning {
			t.Fatalf("expected devTask ExtraHops=%d Status=running, got %+v err=%v", wantExtra, reloadedDev, err)
		}
		mu.Lock()
		promptCount := len(sentPrompts)
		lastPrompt := ""
		if promptCount > 0 {
			lastPrompt = sentPrompts[promptCount-1]
		}
		mu.Unlock()
		wantMaxHopsText := fmt.Sprintf("max_hops=%d", wantMaxHops)
		if promptCount == 0 || !strings.Contains(lastPrompt, wantMaxHopsText) || !strings.Contains(lastPrompt, "task emit") {
			t.Fatalf("expected hop approval prompt with %s and task emit guidance, got %q", wantMaxHopsText, lastPrompt)
		}

		// Retry StageEmit now succeeds (nextHop=2 <= wantMaxHops) and propagates ExtraHops to child!
		reviewChild, err := mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Review hop 2 approved",
		})
		if err != nil {
			t.Fatalf("StageEmit after approval: %v", err)
		}
		if reviewChild.HopCount != 2 || reviewChild.ExtraHops != wantExtra {
			t.Fatalf("expected reviewChild HopCount=2 ExtraHops=%d, got hop=%d extra=%d", wantExtra, reviewChild.HopCount, reviewChild.ExtraHops)
		}
		if _, _, err := mgr.CompleteRun(ctx, rc, "dev done", nil); err != nil {
			t.Fatalf("CompleteRun after approved StageEmit: %v", err)
		}

		// Downstream review-bot inherits ExtraHops (effective max_hops = 1 + wantExtra):
		// emitting hop 3 (branch.merge) succeeds!
		revRC, _ := waitActiveRunTokenForTask(t, mgr, st, reviewChild.ID, 1)
		if revRC.MaxHops != wantMaxHops {
			t.Fatalf("expected review-bot MaxHops=%d (1+%d), got %d", wantMaxHops, wantExtra, revRC.MaxHops)
		}
		mergeChild, err := mgr.StageEmit(ctx, revRC, protocol.CreateTaskRequest{
			Type:  "branch.merge",
			Title: "Merge hop 3",
		})
		if err != nil {
			t.Fatalf("review-bot StageEmit hop 3 should succeed under inherited ExtraHops=%d: %v", wantExtra, err)
		}
		if mergeChild.HopCount != 3 || mergeChild.ExtraHops != wantExtra {
			t.Fatalf("expected mergeChild HopCount=3 ExtraHops=%d, got hop=%d extra=%d", wantExtra, mergeChild.HopCount, mergeChild.ExtraHops)
		}
		if _, _, err := mgr.CompleteRun(ctx, revRC, "review done", nil); err != nil {
			t.Fatalf("review-bot CompleteRun: %v", err)
		}

		// Verify a review task at the new effective limit still enforces the cap (nextHop = wantMaxHops + 1 > wantMaxHops)!
		revAtCap, err := st.CreateTask(ctx, Task{
			Type:        "code.review",
			Title:       fmt.Sprintf("Review at hop %d with extra_hops=%d", wantMaxHops, wantExtra),
			ProjectRoot: repo,
			HopCount:    wantMaxHops,
			ExtraHops:   wantExtra,
			Status:      TaskStatusReady,
		})
		if err != nil {
			t.Fatal(err)
		}
		mgr.triggerSchedule()
		revAtCapRC, _ := waitActiveRunTokenForTask(t, mgr, st, revAtCap.ID, 1)
		if _, err := mgr.StageEmit(ctx, revAtCapRC, protocol.CreateTaskRequest{
			Type:  "branch.merge",
			Title: fmt.Sprintf("Exceeds %d", wantMaxHops),
		}); err == nil {
			t.Fatalf("expected hop %d emission to stop at new effective limit %d", wantMaxHops+1, wantMaxHops)
		}
	})

	// Case B: Closed run (rc == nil) when Owner approves hop_limit -> persists extra_hops+=2 and
	// re-queues task; relaunched launchRun honors bot.Budget.MaxHops + task.ExtraHops.
	t.Run("CaseB_ClosedRunRequeuesWithPersistedExtraHops", func(t *testing.T) {
		repo := setupIssue45TestRepo(t, 1, 1)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := &fakeRuntime{}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:           globalDir,
			WorktreeDir:         filepath.Join(globalDir, "worktrees"),
			TokenDir:            filepath.Join(globalDir, "tokens"),
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
		})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr.Start(ctx)
		defer mgr.Shutdown()

		devTask, err := st.CreateTask(ctx, Task{
			Type:        "dev.code",
			Title:       "Closed run hop approval",
			ProjectRoot: repo,
			HopCount:    1,
			Status:      TaskStatusReady,
		})
		if err != nil {
			t.Fatal(err)
		}
		mgr.triggerSchedule()
		rc1, run1 := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 1)

		if _, err := mgr.StageEmit(ctx, rc1, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Hits max_hops",
		}); err == nil {
			t.Fatalf("expected max_hops error")
		}
		asks, err := st.ListAsksByTask(ctx, devTask.ID)
		if err != nil || len(asks) != 1 {
			t.Fatalf("expected 1 ask, got %d", len(asks))
		}

		// Simulate run closing/crashing before Owner approves the hop_limit ask (rc == nil).
		mgr.revokeRun(run1.ID, false)
		_ = st.FinishRun(ctx, run1.ID, RunStatusInterrupted, "simulated disconnect")

		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    asks[0].ID,
			Decision: "approve",
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk(approve) with rc==nil: %v", err)
		}

		// Relaunched attempt 2 must honor MaxHops = 1 + hopLimitGrantIncrement and succeed on StageEmit!
		rc2, _ := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 2)
		wantMaxHops := 1 + hopLimitGrantIncrement
		if rc2.MaxHops != wantMaxHops {
			t.Fatalf("expected relaunched run MaxHops=%d, got %d", wantMaxHops, rc2.MaxHops)
		}
		if _, err := mgr.StageEmit(ctx, rc2, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Succeeds on attempt 2",
		}); err != nil {
			t.Fatalf("StageEmit on attempt 2 failed: %v", err)
		}
		if _, _, err := mgr.CompleteRun(ctx, rc2, "completed on attempt 2", nil); err != nil {
			t.Fatalf("CompleteRun on attempt 2: %v", err)
		}
	})

	// Case C: SendPrompt fails in ResolveAsk -> cleanly revokes dead run, resets to ready,
	// and relaunches with persisted extra_hops.
	t.Run("CaseC_SendPromptFailureFallsBackToReadyWithExtraHops", func(t *testing.T) {
		repo := setupIssue45TestRepo(t, 1, 1)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		var closeMu sync.Mutex
		var closedSessions []string
		rt := &fakeRuntime{
			onSendPrompt: func(_, _, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
				return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "session exited while waiting"}
			},
			onCloseSession: func(_, sid string) {
				closeMu.Lock()
				closedSessions = append(closedSessions, sid)
				closeMu.Unlock()
			},
		}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:           globalDir,
			WorktreeDir:         filepath.Join(globalDir, "worktrees"),
			TokenDir:            filepath.Join(globalDir, "tokens"),
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
		})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr.Start(ctx)
		defer mgr.Shutdown()

		devTask, err := st.CreateTask(ctx, Task{
			Type:        "dev.code",
			Title:       "SendPrompt failure fallback",
			ProjectRoot: repo,
			HopCount:    1,
			Status:      TaskStatusReady,
		})
		if err != nil {
			t.Fatal(err)
		}
		mgr.triggerSchedule()
		rc1, run1 := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 1)

		if _, err := mgr.StageEmit(ctx, rc1, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Hits max_hops",
		}); err == nil {
			t.Fatalf("expected max_hops error")
		}
		asks, err := st.ListAsksByTask(ctx, devTask.ID)
		if err != nil || len(asks) != 1 {
			t.Fatalf("expected 1 ask, got %d", len(asks))
		}

		// Approve -> SendPrompt fails -> run1 marked interrupted, task re-queued, attempt 2 gets MaxHops=3.
		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    asks[0].ID,
			Decision: "approve",
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk(approve): %v", err)
		}

		gotRun1, err := st.GetRun(ctx, run1.ID)
		if err != nil || gotRun1.Status != RunStatusInterrupted {
			t.Fatalf("expected run1 interrupted after SendPrompt failure, got %+v err=%v", gotRun1, err)
		}
		closeMu.Lock()
		closedRun1 := false
		for _, sid := range closedSessions {
			if sid == run1.SessionID {
				closedRun1 = true
				break
			}
		}
		closeMu.Unlock()
		if !closedRun1 {
			t.Fatalf("expected CloseSession to be called for run1 session %q on SendPrompt failure, got %v", run1.SessionID, closedSessions)
		}
		rc2, _ := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 2)
		wantMaxHops := 1 + hopLimitGrantIncrement
		if rc2.MaxHops != wantMaxHops {
			t.Fatalf("expected fallback attempt 2 MaxHops=%d, got %d", wantMaxHops, rc2.MaxHops)
		}
		if _, err := mgr.StageEmit(ctx, rc2, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Succeeds after SendPrompt fallback",
		}); err != nil {
			t.Fatalf("StageEmit on fallback attempt 2: %v", err)
		}
		if _, _, err := mgr.CompleteRun(ctx, rc2, "completed after fallback", nil); err != nil {
			t.Fatalf("CompleteRun on fallback attempt 2: %v", err)
		}
	})

	// Case D: ResolveAsk while rc.State == runStateCompleting on a needs_you task
	// (deterministic reproduction of CompleteRun vs ResolveAsk race).
	t.Run("CaseD_ResolveAskWhileRunStateCompletingOnNeedsYou", func(t *testing.T) {
		repo := setupIssue45TestRepo(t, 1, 1)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		var promptMu sync.Mutex
		var promptedSessions []string
		rt := &fakeRuntime{
			onSendPrompt: func(_, sid, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
				promptMu.Lock()
				promptedSessions = append(promptedSessions, sid)
				promptMu.Unlock()
				return nil
			},
		}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:           globalDir,
			WorktreeDir:         filepath.Join(globalDir, "worktrees"),
			TokenDir:            filepath.Join(globalDir, "tokens"),
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
		})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr.Start(ctx)
		defer mgr.Shutdown()

		devTask, err := st.CreateTask(ctx, Task{
			Type:        "dev.code",
			Title:       "CompleteRun vs ResolveAsk race (deterministic)",
			ProjectRoot: repo,
			HopCount:    1,
			Status:      TaskStatusReady,
		})
		if err != nil {
			t.Fatal(err)
		}
		mgr.triggerSchedule()
		rc1, run1 := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 1)

		if _, err := mgr.StageEmit(ctx, rc1, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Hits max_hops",
		}); err == nil {
			t.Fatalf("expected max_hops error")
		}
		asks, err := st.ListAsksByTask(ctx, devTask.ID)
		if err != nil || len(asks) != 1 {
			t.Fatalf("expected 1 ask, got %d err=%v", len(asks), err)
		}

		// Simulate CompleteRun having just transitioned rc1.State = runStateCompleting
		// before querying SQLite while task.Status == TaskStatusNeedsYou.
		mgr.mu.Lock()
		rc1.State = runStateCompleting
		mgr.mu.Unlock()

		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    asks[0].ID,
			Decision: "approve",
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk(approve): %v", err)
		}

		mgr.mu.Lock()
		gotState := rc1.State
		gotMaxHops := rc1.MaxHops
		stillTracked := mgr.runsByID[run1.ID] == rc1
		mgr.mu.Unlock()
		if !stillTracked || gotState != runStateActive {
			t.Fatalf("expected rc1 still tracked and active after ResolveAsk, tracked=%v state=%q", stillTracked, gotState)
		}
		wantMaxHops := 1 + hopLimitGrantIncrement
		if gotMaxHops != wantMaxHops {
			t.Fatalf("expected rc1.MaxHops bumped to %d, got %d", wantMaxHops, gotMaxHops)
		}

		promptMu.Lock()
		gotPrompts := append([]string(nil), promptedSessions...)
		promptMu.Unlock()
		if len(gotPrompts) != 1 || gotPrompts[0] != run1.SessionID {
			t.Fatalf("expected SendPrompt on run1 session %q, got %v", run1.SessionID, gotPrompts)
		}

		// Wait briefly for scheduler tick and confirm no duplicate run was spawned.
		time.Sleep(80 * time.Millisecond)
		runs, err := st.ListRuns(ctx, devTask.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 1 {
			t.Fatalf("expected exactly 1 run (no duplicate concurrent run), got %d", len(runs))
		}

		if _, err := mgr.StageEmit(ctx, rc1, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Succeeds after completing-state ResolveAsk",
		}); err != nil {
			t.Fatalf("StageEmit after ResolveAsk: %v", err)
		}
		if _, _, err := mgr.CompleteRun(ctx, rc1, "completed cleanly", nil); err != nil {
			t.Fatalf("CompleteRun after ResolveAsk: %v", err)
		}
	})

	// Case E: Concurrent CompleteRun + ResolveAsk under -race never spawns duplicate runs
	// and preserves rc.MaxHops bump.
	t.Run("CaseE_ConcurrentCompleteRunAndResolveAskRace", func(t *testing.T) {
		repo := setupIssue45TestRepo(t, 1, 1)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := &fakeRuntime{}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:           globalDir,
			WorktreeDir:         filepath.Join(globalDir, "worktrees"),
			TokenDir:            filepath.Join(globalDir, "tokens"),
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
		})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr.Start(ctx)
		defer mgr.Shutdown()

		devTask, err := st.CreateTask(ctx, Task{
			Type:        "dev.code",
			Title:       "Concurrent CompleteRun + ResolveAsk",
			ProjectRoot: repo,
			HopCount:    1,
			Status:      TaskStatusReady,
		})
		if err != nil {
			t.Fatal(err)
		}
		mgr.triggerSchedule()
		rc1, run1 := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 1)

		if _, err := mgr.StageEmit(ctx, rc1, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Hits max_hops",
		}); err == nil {
			t.Fatalf("expected max_hops error")
		}
		asks, err := st.ListAsksByTask(ctx, devTask.ID)
		if err != nil || len(asks) != 1 {
			t.Fatalf("expected 1 ask, got %d err=%v", len(asks), err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		var completeErr, resolveErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-startCh
			_, _, completeErr = mgr.CompleteRun(ctx, rc1, "premature concurrent complete", nil)
		}()
		go func() {
			defer wg.Done()
			<-startCh
			_, resolveErr = mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
				AskID:    asks[0].ID,
				Decision: "approve",
			}, "owner")
		}()
		close(startCh)
		wg.Wait()

		if resolveErr != nil {
			t.Fatalf("ResolveAsk failed: %v", resolveErr)
		}
		if completeErr == nil {
			t.Fatalf("expected concurrent CompleteRun to be rejected, got nil")
		}

		mgr.mu.Lock()
		stillTracked := mgr.runsByID[run1.ID] == rc1
		gotState := rc1.State
		gotMaxHops := rc1.MaxHops
		mgr.mu.Unlock()
		if !stillTracked || gotState != runStateActive {
			t.Fatalf("expected rc1 still tracked and active, tracked=%v state=%q", stillTracked, gotState)
		}
		wantMaxHops := 1 + hopLimitGrantIncrement
		if gotMaxHops != wantMaxHops {
			t.Fatalf("expected rc1.MaxHops=%d, got %d", wantMaxHops, gotMaxHops)
		}

		time.Sleep(80 * time.Millisecond)
		runs, err := st.ListRuns(ctx, devTask.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 1 {
			t.Fatalf("expected exactly 1 run after concurrent race, got %d", len(runs))
		}

		if _, err := mgr.StageEmit(ctx, rc1, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Emit after concurrent race",
		}); err != nil {
			t.Fatalf("StageEmit after concurrent race: %v", err)
		}
		if _, _, err := mgr.CompleteRun(ctx, rc1, "completed cleanly", nil); err != nil {
			t.Fatalf("CompleteRun after concurrent race: %v", err)
		}
	})

	// Case F: ResolveAsk else-fallback branch (empty SessionID) revokes & finishes active run
	// before re-queuing to ready so no two active runs can coexist.
	t.Run("CaseF_ResolveAskElseFallbackRevokesActiveRun", func(t *testing.T) {
		repo := setupIssue45TestRepo(t, 1, 1)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := &fakeRuntime{}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:           globalDir,
			WorktreeDir:         filepath.Join(globalDir, "worktrees"),
			TokenDir:            filepath.Join(globalDir, "tokens"),
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
		})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr.Start(ctx)
		defer mgr.Shutdown()

		devTask, err := st.CreateTask(ctx, Task{
			Type:        "dev.code",
			Title:       "Else fallback revokes active run",
			ProjectRoot: repo,
			HopCount:    1,
			Status:      TaskStatusReady,
		})
		if err != nil {
			t.Fatal(err)
		}
		mgr.triggerSchedule()
		rc1, run1 := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 1)

		if _, err := mgr.StageEmit(ctx, rc1, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Hits max_hops",
		}); err == nil {
			t.Fatalf("expected max_hops error")
		}
		asks, err := st.ListAsksByTask(ctx, devTask.ID)
		if err != nil || len(asks) != 1 {
			t.Fatalf("expected 1 ask, got %d err=%v", len(asks), err)
		}

		// Clear SessionID on rc1 to force ResolveAsk into the else fallback branch while rc1 is still registered.
		mgr.mu.Lock()
		rc1.SessionID = ""
		mgr.mu.Unlock()

		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    asks[0].ID,
			Decision: "approve",
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk(approve): %v", err)
		}

		mgr.mu.Lock()
		run1StillTracked := mgr.runsByID[run1.ID] != nil
		mgr.mu.Unlock()
		if run1StillTracked {
			t.Fatalf("expected run1 to be revoked before re-queueing in else fallback branch")
		}
		gotRun1, err := st.GetRun(ctx, run1.ID)
		if err != nil || gotRun1.Status != RunStatusInterrupted {
			t.Fatalf("expected run1 interrupted in else fallback branch, got %+v err=%v", gotRun1, err)
		}

		rc2, _ := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 2)
		wantMaxHops := 1 + hopLimitGrantIncrement
		if rc2.MaxHops != wantMaxHops {
			t.Fatalf("expected attempt 2 MaxHops=%d, got %d", wantMaxHops, rc2.MaxHops)
		}
	})
}

func TestDependsModeChainStaysBlockedOnMaxHopsOpenAskUntilChainCompletes(t *testing.T) {
	ctx := context.Background()
	repo := setupIssue45TestRepo(t, 1, 1)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rt := &fakeRuntime{}
	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:           globalDir,
		WorktreeDir:         filepath.Join(globalDir, "worktrees"),
		TokenDir:            filepath.Join(globalDir, "tokens"),
		SchedTick:           25 * time.Millisecond,
		SessionDrainTimeout: -1,
	})
	for _, botID := range []string{"dev-bot", "review-bot", "merge-bot", "pr-bot"} {
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: botID}, "owner"); err != nil {
			t.Fatal(err)
		}
	}
	mgr.Start(ctx)
	defer mgr.Shutdown()

	// Upstream dev.code at hop_count=1 (hits max_hops=1 when emitting code.review).
	devTask, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Upstream dev chain",
		ProjectRoot: repo,
		HopCount:    1,
		Status:      TaskStatusReady,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Downstream feature.pr depends on devTask with depends_mode=chain.
	prTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "feature.pr",
		Title:       "Downstream PR after full chain",
		ProjectRoot: repo,
		DependsOn:   []string{devTask.ID},
		DependsMode: DependsModeChain,
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}

	devRC, _ := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 1)

	// Hit max_hops -> creates open ask, sets needs_you, and CompleteRun is blocked.
	if _, err := mgr.StageEmit(ctx, devRC, protocol.CreateTaskRequest{
		Type:  "code.review",
		Title: "Review upstream",
	}); err == nil {
		t.Fatalf("expected max_hops error")
	}
	if _, _, err := mgr.CompleteRun(ctx, devRC, "try premature complete", nil); err == nil {
		t.Fatalf("expected CompleteRun blocked during open hop_limit ask")
	}

	// Verify downstream feature.pr stays ready (unclaimed).
	time.Sleep(100 * time.Millisecond)
	curPR, err := st.GetTask(ctx, prTask.ID)
	if err != nil || curPR.Status != TaskStatusReady || curPR.ActiveRunID != "" {
		t.Fatalf("expected feature.pr to stay blocked while devTask has open ask, got %+v err=%v", curPR, err)
	}

	// Approve hop_limit -> dev emits code.review & completes -> feature.pr MUST STILL stay blocked while review runs!
	asks, _ := st.ListAsksByTask(ctx, devTask.ID)
	if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{AskID: asks[0].ID, Decision: "approve"}, "owner"); err != nil {
		t.Fatal(err)
	}
	revTask, err := mgr.StageEmit(ctx, devRC, protocol.CreateTaskRequest{
		Type:  "code.review",
		Title: "Review upstream",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.CompleteRun(ctx, devRC, "dev done", nil); err != nil {
		t.Fatal(err)
	}

	revRC, _ := waitActiveRunTokenForTask(t, mgr, st, revTask.ID, 1)
	curPR, _ = st.GetTask(ctx, prTask.ID)
	if curPR.Status != TaskStatusReady || curPR.ActiveRunID != "" {
		t.Fatalf("expected feature.pr to stay blocked while review child is running, got %+v", curPR)
	}

	// Review emits branch.merge & completes -> feature.pr stays blocked until merge completes.
	mergeTask, err := mgr.StageEmit(ctx, revRC, protocol.CreateTaskRequest{
		Type:  "branch.merge",
		Title: "Merge upstream",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.CompleteRun(ctx, revRC, "review approved", nil); err != nil {
		t.Fatal(err)
	}

	mergeRC, _ := waitActiveRunTokenForTask(t, mgr, st, mergeTask.ID, 1)
	curPR, _ = st.GetTask(ctx, prTask.ID)
	if curPR.Status != TaskStatusReady || curPR.ActiveRunID != "" {
		t.Fatalf("expected feature.pr to stay blocked while merge grandchild is running, got %+v", curPR)
	}

	// Merge completes cleanly -> feature.pr now unlocks and gets claimed by pr-bot!
	if _, _, err := mgr.CompleteRun(ctx, mergeRC, "merged cleanly", nil); err != nil {
		t.Fatal(err)
	}
	prRC, _ := waitActiveRunTokenForTask(t, mgr, st, prTask.ID, 1)
	if prRC.BotID != "pr-bot" {
		t.Fatalf("expected pr-bot to claim unlocked feature.pr, got %q", prRC.BotID)
	}
	if _, _, err := mgr.CompleteRun(ctx, prRC, "PR opened", nil); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteRunResolveAskABAGenerationGuard(t *testing.T) {
	ctx := context.Background()

	waitFile := func(t *testing.T, path string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(path); err == nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for marker file %s", path)
	}

	// Failure Mode A: CompleteRun #1 reads needs_you and pauses right before restoreActive().
	// ResolveAsk resets runStateCompleting -> runStateActive (bumping CompleteSeq), bot emits
	// and starts CompleteRun #2 (now in gate_checking). CompleteRun #1 resumes restoreActive()
	// and MUST NOT clobber CompleteRun #2's state or GateCancel.
	t.Run("FailureModeA_StaleRestoreActiveCannotClobberSecondComplete", func(t *testing.T) {
		repo := setupIssue45TestRepo(t, 1, 1)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := &fakeRuntime{}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:           globalDir,
			WorktreeDir:         filepath.Join(globalDir, "worktrees"),
			TokenDir:            filepath.Join(globalDir, "tokens"),
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
		})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}

		pausedBeforeRestore := make(chan struct{})
		releaseRestore := make(chan struct{})
		var pauseOnce sync.Once
		mgr.mu.Lock()
		mgr.testCompleteRunHook = func(stage, _ string, completeSeq uint64) {
			if stage == "before_restore" && completeSeq == 1 {
				pauseOnce.Do(func() { close(pausedBeforeRestore) })
				<-releaseRestore
			}
		}
		mgr.mu.Unlock()

		mgr.Start(ctx)
		defer mgr.Shutdown()

		devTask, err := st.CreateTask(ctx, Task{
			Type:        "dev.code",
			Title:       "ABA Failure Mode A",
			ProjectRoot: repo,
			HopCount:    1,
			Status:      TaskStatusReady,
		})
		if err != nil {
			t.Fatal(err)
		}
		mgr.triggerSchedule()
		rc1, _ := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 1)

		counterFile := filepath.Join(globalDir, "gate-a-count.txt")
		startedFile := filepath.Join(globalDir, "gate-a-started")
		releaseFile := filepath.Join(globalDir, "gate-a-release")
		mgr.mu.Lock()
		rc1.GateCommands = []CommandGateSpec{{
			Name:       "sync-gate-a",
			Cmd:        fmt.Sprintf("echo run >> %q; touch %q; while [ ! -f %q ]; do sleep 0.01; done", counterFile, startedFile, releaseFile),
			TimeoutSec: 15,
		}}
		mgr.mu.Unlock()

		if _, err := mgr.StageEmit(ctx, rc1, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Hits max_hops",
		}); err == nil {
			t.Fatalf("expected max_hops error")
		}
		asks, err := st.ListAsksByTask(ctx, devTask.ID)
		if err != nil || len(asks) != 1 {
			t.Fatalf("expected 1 ask, got %d err=%v", len(asks), err)
		}

		// Start CompleteRun #1; it reads needs_you and pauses right before restoreActive().
		c1Done := make(chan error, 1)
		go func() {
			_, _, cErr := mgr.CompleteRun(ctx, rc1, "stale summary from #1", nil)
			c1Done <- cErr
		}()
		select {
		case <-pausedBeforeRestore:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for CompleteRun #1 to pause before restoreActive")
		}

		// ResolveAsk resets rc1.State -> runStateActive and increments CompleteSeq.
		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    asks[0].ID,
			Decision: "approve",
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk(approve): %v", err)
		}
		if _, err := mgr.StageEmit(ctx, rc1, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Valid child after ResolveAsk",
		}); err != nil {
			t.Fatalf("StageEmit after ResolveAsk: %v", err)
		}

		// Start CompleteRun #2 and wait until its command gate is actively running.
		c2Done := make(chan error, 1)
		go func() {
			_, _, cErr := mgr.CompleteRun(ctx, rc1, "fresh summary from #2", nil)
			c2Done <- cErr
		}()
		waitFile(t, startedFile)

		// Now release CompleteRun #1 so it executes restoreActive() while #2 is in gate_checking.
		close(releaseRestore)
		select {
		case c1Err := <-c1Done:
			if c1Err == nil {
				t.Fatalf("expected CompleteRun #1 to fail with ERR_SESSION_BUSY, got nil")
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for CompleteRun #1 to return")
		}

		// Verify CompleteRun #2 still owns runStateCompleting and non-nil GateCancel.
		mgr.mu.Lock()
		gotState := rc1.State
		gotGateCancel := rc1.GateCancel
		mgr.mu.Unlock()
		if gotState != runStateCompleting || gotGateCancel == nil {
			t.Fatalf("CompleteRun #1 clobbered CompleteRun #2: state=%q gateCancelNil=%v", gotState, gotGateCancel == nil)
		}

		// Allow CompleteRun #2's gate to finish and verify clean completion.
		if err := os.WriteFile(releaseFile, []byte("go"), 0o600); err != nil {
			t.Fatal(err)
		}
		select {
		case c2Err := <-c2Done:
			if c2Err != nil {
				t.Fatalf("expected CompleteRun #2 to succeed, got %v", c2Err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for CompleteRun #2 to complete")
		}

		finalTask, err := st.GetTask(ctx, devTask.ID)
		if err != nil {
			t.Fatal(err)
		}
		if finalTask.Status != TaskStatusCompleted || finalTask.ResultSummary != "fresh summary from #2" {
			t.Fatalf("expected task completed with #2 summary, got status=%q summary=%q", finalTask.Status, finalTask.ResultSummary)
		}
		rawCount, err := os.ReadFile(counterFile)
		if err != nil {
			t.Fatal(err)
		}
		if lines := strings.Split(strings.TrimSpace(string(rawCount)), "\n"); len(lines) != 1 {
			t.Fatalf("expected command gate to execute exactly once, got %d (%q)", len(lines), string(rawCount))
		}
	})

	// Failure Mode B: CompleteRun #1 claims runStateCompleting and pauses BEFORE GetTask.
	// ResolveAsk resets runStateCompleting -> runStateActive (bumping CompleteSeq), bot emits
	// and starts CompleteRun #2 (now in gate_checking). CompleteRun #1 resumes, sees
	// TaskStatusGateChecking + 0 open asks + 1 staged child, and MUST be rejected at
	// stillCompletingPreGate without double-running gates or committing stale summary.
	t.Run("FailureModeB_StalePreGateCannotDoubleRunGates", func(t *testing.T) {
		repo := setupIssue45TestRepo(t, 1, 1)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := &fakeRuntime{}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:           globalDir,
			WorktreeDir:         filepath.Join(globalDir, "worktrees"),
			TokenDir:            filepath.Join(globalDir, "tokens"),
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
		})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}

		pausedAfterClaim := make(chan struct{})
		releaseClaim := make(chan struct{})
		var pauseOnce sync.Once
		mgr.mu.Lock()
		mgr.testCompleteRunHook = func(stage, _ string, completeSeq uint64) {
			if stage == "after_claim" && completeSeq == 1 {
				pauseOnce.Do(func() { close(pausedAfterClaim) })
				<-releaseClaim
			}
		}
		mgr.mu.Unlock()

		mgr.Start(ctx)
		defer mgr.Shutdown()

		devTask, err := st.CreateTask(ctx, Task{
			Type:        "dev.code",
			Title:       "ABA Failure Mode B",
			ProjectRoot: repo,
			HopCount:    1,
			Status:      TaskStatusReady,
		})
		if err != nil {
			t.Fatal(err)
		}
		mgr.triggerSchedule()
		rc1, _ := waitActiveRunTokenForTask(t, mgr, st, devTask.ID, 1)

		counterFile := filepath.Join(globalDir, "gate-b-count.txt")
		startedFile := filepath.Join(globalDir, "gate-b-started")
		releaseFile := filepath.Join(globalDir, "gate-b-release")
		mgr.mu.Lock()
		rc1.GateCommands = []CommandGateSpec{{
			Name:       "sync-gate-b",
			Cmd:        fmt.Sprintf("echo run >> %q; touch %q; while [ ! -f %q ]; do sleep 0.01; done", counterFile, startedFile, releaseFile),
			TimeoutSec: 15,
		}}
		mgr.mu.Unlock()

		if _, err := mgr.StageEmit(ctx, rc1, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Hits max_hops",
		}); err == nil {
			t.Fatalf("expected max_hops error")
		}
		asks, err := st.ListAsksByTask(ctx, devTask.ID)
		if err != nil || len(asks) != 1 {
			t.Fatalf("expected 1 ask, got %d err=%v", len(asks), err)
		}

		// Start CompleteRun #1; it claims runStateCompleting and pauses before GetTask.
		c1Done := make(chan error, 1)
		go func() {
			_, _, cErr := mgr.CompleteRun(ctx, rc1, "stale summary from #1", nil)
			c1Done <- cErr
		}()
		select {
		case <-pausedAfterClaim:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for CompleteRun #1 to pause after claim")
		}

		// ResolveAsk resets rc1.State -> runStateActive and increments CompleteSeq.
		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    asks[0].ID,
			Decision: "approve",
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk(approve): %v", err)
		}
		if _, err := mgr.StageEmit(ctx, rc1, protocol.CreateTaskRequest{
			Type:  "code.review",
			Title: "Valid child after ResolveAsk",
		}); err != nil {
			t.Fatalf("StageEmit after ResolveAsk: %v", err)
		}

		// Start CompleteRun #2 and wait until it enters gate execution.
		c2Done := make(chan error, 1)
		go func() {
			_, _, cErr := mgr.CompleteRun(ctx, rc1, "fresh summary from #2", nil)
			c2Done <- cErr
		}()
		waitFile(t, startedFile)

		// Release CompleteRun #1 while #2 is in gate_checking; #1 must fail at stillCompletingPreGate.
		close(releaseClaim)
		select {
		case c1Err := <-c1Done:
			if c1Err == nil {
				t.Fatalf("expected stale CompleteRun #1 to be rejected at stillCompletingPreGate, got nil")
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for stale CompleteRun #1 to return")
		}

		// Allow CompleteRun #2's gate to finish.
		if err := os.WriteFile(releaseFile, []byte("go"), 0o600); err != nil {
			t.Fatal(err)
		}
		select {
		case c2Err := <-c2Done:
			if c2Err != nil {
				t.Fatalf("expected CompleteRun #2 to succeed, got %v", c2Err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for CompleteRun #2 to complete")
		}

		finalTask, err := st.GetTask(ctx, devTask.ID)
		if err != nil {
			t.Fatal(err)
		}
		if finalTask.Status != TaskStatusCompleted || finalTask.ResultSummary != "fresh summary from #2" {
			t.Fatalf("expected task completed with #2 summary, got status=%q summary=%q", finalTask.Status, finalTask.ResultSummary)
		}
		rawCount, err := os.ReadFile(counterFile)
		if err != nil {
			t.Fatal(err)
		}
		if lines := strings.Split(strings.TrimSpace(string(rawCount)), "\n"); len(lines) != 1 {
			t.Fatalf("expected command gate to execute exactly once (no duplicate run), got %d (%q)", len(lines), string(rawCount))
		}
	})
}

func TestResolveAskFallbackCancelledCtxAndBranchWorktreeCleanup(t *testing.T) {
	ctx := context.Background()

	setupBranchBotRepo := func(t *testing.T) string {
		t.Helper()
		repo := initTempGitRepo(t)
		actrlDir := filepath.Join(repo, ".actrl")
		if err := os.MkdirAll(filepath.Join(actrlDir, "bots", "branch-bot"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(actrlDir, "task-types.yaml"), []byte(`version: 1
types:
  branch.merge:
    description: "Integrate work onto a shared branch"
    fields:
      target_branch:
        type: string
        required: true
      create_from:
        type: string
`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(actrlDir, "bots", "branch-bot", "bot.yaml"), []byte(`id: branch-bot
name: "Branch Integrator"
enabled: true
accepts: ["branch.merge"]
emits: ["finish"]
runtime: { cli: "agy", timeout_sec: 120 }
workspace:
  mode: "branch_worktree"
  branch_field: "target_branch"
  create_from_field: "create_from"
permissions:
  cli_permission: "workspace-write"
  actions: { emit_tasks: true, notify_owner: true }
budget:
  max_concurrency: 2
  max_retries: 2
`), 0o600); err != nil {
			t.Fatal(err)
		}
		return repo
	}

	t.Run("SendPromptCancelledCtxReleasesBranchWorktreeAndRequeues", func(t *testing.T) {
		repo := setupBranchBotRepo(t)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		resolveCtx, resolveCancel := context.WithCancel(ctx)
		defer resolveCancel()

		rt := &fakeRuntime{
			onSendPrompt: func(_, _, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
				// Simulate caller cancellation during SendPrompt.
				resolveCancel()
				return &protocol.RPCError{Code: protocol.ErrInternal, Message: "context canceled"}
			},
		}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:           globalDir,
			WorktreeDir:         filepath.Join(globalDir, "worktrees"),
			TokenDir:            filepath.Join(globalDir, "tokens"),
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
		})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "branch-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr.Start(ctx)
		defer mgr.Shutdown()

		task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "branch.merge",
			Title:       "Cancelled SendPrompt branch_worktree cleanup",
			ProjectRoot: repo,
			Fields: map[string]any{
				"target_branch": "feat/resolve-ask-cancel-cleanup",
				"create_from":   "main",
			},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}

		rc1, run1 := waitActiveRunTokenForTask(t, mgr, st, task.ID, 1)
		if run1.WorktreePath == "" {
			t.Fatalf("expected attempt 1 worktree path to be set")
		}
		if _, statErr := os.Stat(run1.WorktreePath); statErr != nil {
			t.Fatalf("expected attempt 1 worktree to exist on disk: %v", statErr)
		}

		ask, err := mgr.RaiseAsk(ctx, rc1, "Proceed with branch merge?", []string{"Approve", "Cancel"})
		if err != nil {
			t.Fatalf("RaiseAsk: %v", err)
		}

		updated, err := mgr.ResolveAsk(resolveCtx, protocol.ResolveTaskAskRequest{
			AskID:    ask.ID,
			Decision: "approve",
		}, "owner")
		if err != nil {
			t.Fatalf("ResolveAsk: %v", err)
		}
		if updated == nil {
			t.Fatalf("expected non-nil updated task even when caller ctx was cancelled during SendPrompt")
		}

		gotRun1, err := st.GetRun(ctx, run1.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotRun1.Status != RunStatusInterrupted {
			t.Fatalf("expected run1 marked interrupted despite cancelled ctx, got %q", gotRun1.Status)
		}
		if _, statErr := os.Stat(run1.WorktreePath); !os.IsNotExist(statErr) {
			t.Fatalf("expected clean branch_worktree %s to be released before FinishRun, stat err=%v", run1.WorktreePath, statErr)
		}

		// Attempt 2 must launch cleanly on the same target_branch without ErrBranchCheckedOut.
		rc2, run2 := waitActiveRunTokenForTask(t, mgr, st, task.ID, 2)
		if run2.BranchName != "feat/resolve-ask-cancel-cleanup" {
			t.Fatalf("expected attempt 2 on feat/resolve-ask-cancel-cleanup, got %q", run2.BranchName)
		}
		if _, _, err := mgr.CompleteRun(ctx, rc2, "attempt 2 merged cleanly", nil); err != nil {
			t.Fatalf("CompleteRun attempt 2: %v", err)
		}
	})

	t.Run("ElseFallbackReleasesBranchWorktreeAndRequeues", func(t *testing.T) {
		repo := setupBranchBotRepo(t)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		rt := &fakeRuntime{}
		mgr := NewManager(cfg, g, st, rt, ManagerOptions{
			GlobalDir:           globalDir,
			WorktreeDir:         filepath.Join(globalDir, "worktrees"),
			TokenDir:            filepath.Join(globalDir, "tokens"),
			SchedTick:           25 * time.Millisecond,
			SessionDrainTimeout: -1,
		})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "branch-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}
		mgr.Start(ctx)
		defer mgr.Shutdown()

		task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "branch.merge",
			Title:       "Else fallback branch_worktree cleanup",
			ProjectRoot: repo,
			Fields: map[string]any{
				"target_branch": "feat/resolve-ask-else-cleanup",
				"create_from":   "main",
			},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}

		rc1, run1 := waitActiveRunTokenForTask(t, mgr, st, task.ID, 1)
		if run1.WorktreePath == "" {
			t.Fatalf("expected attempt 1 worktree path to be set")
		}
		if _, statErr := os.Stat(run1.WorktreePath); statErr != nil {
			t.Fatalf("expected attempt 1 worktree to exist on disk: %v", statErr)
		}

		ask, err := mgr.RaiseAsk(ctx, rc1, "Proceed with branch merge?", []string{"Approve", "Cancel"})
		if err != nil {
			t.Fatalf("RaiseAsk: %v", err)
		}

		// Force ResolveAsk into the else-fallback branch while rc1 is still registered.
		mgr.mu.Lock()
		rc1.SessionID = ""
		mgr.mu.Unlock()

		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    ask.ID,
			Decision: "approve",
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk: %v", err)
		}

		gotRun1, err := st.GetRun(ctx, run1.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotRun1.Status != RunStatusInterrupted {
			t.Fatalf("expected run1 marked interrupted in else fallback, got %q", gotRun1.Status)
		}
		if _, statErr := os.Stat(run1.WorktreePath); !os.IsNotExist(statErr) {
			t.Fatalf("expected clean branch_worktree %s to be released before FinishRun in else fallback, stat err=%v", run1.WorktreePath, statErr)
		}

		// Attempt 2 must launch cleanly on the same target_branch without ErrBranchCheckedOut.
		rc2, run2 := waitActiveRunTokenForTask(t, mgr, st, task.ID, 2)
		if run2.BranchName != "feat/resolve-ask-else-cleanup" {
			t.Fatalf("expected attempt 2 on feat/resolve-ask-else-cleanup, got %q", run2.BranchName)
		}
		if _, _, err := mgr.CompleteRun(ctx, rc2, "attempt 2 merged cleanly", nil); err != nil {
			t.Fatalf("CompleteRun attempt 2: %v", err)
		}
	})
}
