package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

type fakeDriver struct {
	agent      string
	available  bool
	mu         sync.Mutex
	cb         DriverCallbacks
	catalog    *protocol.CLICatalog
	sessions   map[string]protocol.SessionConfigState
	openCount  int
	openDelay  time.Duration
	prompts    []string
	sendErr    error
	responses  []InteractionResponse
	canceled   []string
	closed     []string
	evictCalls int
}

func newFakeDriver(agent string) *fakeDriver {
	return &fakeDriver{
		agent:     agent,
		available: true,
		sessions:  make(map[string]protocol.SessionConfigState),
		catalog: &protocol.CLICatalog{
			AgentType:     agent,
			DefaultModel:  "model-a",
			DefaultEffort: "medium",
			Models: []protocol.ModelOption{
				{ID: "model-a", Name: "Model A", SupportedEfforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"},
				{ID: "model-b", Name: "Model B", SupportedEfforts: []string{"medium", "high"}},
			},
			Efforts: []string{"low", "medium", "high"},
			Modes: []protocol.ModeOption{
				{ID: "default", Name: "Default"},
				{ID: "plan", Name: "Plan"},
				{ID: "auto", Name: "Auto"},
			},
		},
	}
}

func (f *fakeDriver) AgentType() string              { return f.agent }
func (f *fakeDriver) Available(_ config.CLIPolicy) bool { return f.available }
func (f *fakeDriver) SetCallbacks(cb DriverCallbacks) { f.mu.Lock(); f.cb = cb; f.mu.Unlock() }

func (f *fakeDriver) ListCatalog(_ context.Context, _ config.CLIPolicy, projectPath string) (*protocol.CLICatalog, error) {
	cp := *f.catalog
	if len(f.catalog.Commands) > 0 {
		cp.Commands = cloneSlashCommands(f.catalog.Commands)
	}
	if projectPath != "" {
		cp.Commands = append(cp.Commands, protocol.SlashCommand{
			Name:        "proj-skill-" + filepath.Base(projectPath),
			Description: "Scoped to " + projectPath,
			Kind:        "skill",
		})
	}
	return &cp, nil
}

func (f *fakeDriver) OpenSession(_ context.Context, req OpenSessionRequest) (*ActiveSessionSnapshot, error) {
	f.mu.Lock()
	delay := f.openDelay
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openCount++
	sid := req.SessionID
	if req.CreateNew || sid == "" {
		sid = "new-sess-1"
	}
	cfg := protocol.SessionConfigState{
		PermissionMode:      "default",
		CurrentModel:        "model-a",
		AvailableModels:     f.catalog.Models,
		CurrentEffort:       "medium",
		AvailableEfforts:    f.catalog.Efforts,
		AvailableAgentModes: f.catalog.Modes,
	}
	if req.Patch.PermissionMode != nil {
		cfg.PermissionMode = *req.Patch.PermissionMode
	}
	if req.Patch.Model != nil {
		cfg.CurrentModel = *req.Patch.Model
	}
	if req.Patch.Effort != nil {
		cfg.CurrentEffort = *req.Patch.Effort
	}
	if req.Patch.AgentMode != nil {
		cfg.CurrentAgentMode = *req.Patch.AgentMode
	}
	f.sessions[sid] = cfg
	return &ActiveSessionSnapshot{SessionID: sid, Config: cfg, Commands: cloneSlashCommands(f.catalog.Commands)}, nil
}

func (f *fakeDriver) UpdateConfig(_ context.Context, sessionID string, patch ConfigPatch, _ config.CLIPolicy) (*protocol.SessionConfigState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cfg := f.sessions[sessionID]
	if patch.PermissionMode != nil {
		cfg.PermissionMode = *patch.PermissionMode
	}
	if patch.Model != nil {
		cfg.CurrentModel = *patch.Model
	}
	if patch.Effort != nil {
		cfg.CurrentEffort = *patch.Effort
	}
	if patch.AgentMode != nil {
		cfg.CurrentAgentMode = *patch.AgentMode
	}
	f.sessions[sessionID] = cfg
	cp := cfg
	return &cp, nil
}

func (f *fakeDriver) SendPrompt(_ context.Context, _ string, input PromptInput, _ *ConfigPatch, _ config.CLIPolicy) error {
	f.mu.Lock()
	err := f.sendErr
	if err == nil {
		f.prompts = append(f.prompts, input.Text)
	}
	f.mu.Unlock()
	return err
}

func (f *fakeDriver) RespondInteraction(_ context.Context, _ string, resp InteractionResponse) error {
	f.mu.Lock()
	f.responses = append(f.responses, resp)
	f.mu.Unlock()
	return nil
}

func (f *fakeDriver) CancelTurn(_ context.Context, sessionID string) error {
	f.mu.Lock()
	f.canceled = append(f.canceled, sessionID)
	f.mu.Unlock()
	return nil
}

func (f *fakeDriver) CloseSession(_ context.Context, sessionID string) error {
	f.mu.Lock()
	f.closed = append(f.closed, sessionID)
	delete(f.sessions, sessionID)
	f.mu.Unlock()
	return nil
}

func (f *fakeDriver) EvictIdleProcess(_ context.Context, _ time.Duration) {
	f.mu.Lock()
	f.evictCalls++
	f.mu.Unlock()
}

func (f *fakeDriver) Shutdown(_ context.Context) error { return nil }

func TestManagerLifecycleInteractionsPolicyAndEviction(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	drv := newFakeDriver("codex")
	var reqEvents []protocol.InteractionRequestedEvent
	var resEvents []protocol.InteractionResolvedEvent
	var liveEvents []protocol.SessionLiveUpdateEvent
	var evMu sync.Mutex

	now := time.Unix(1700000000, 0)
	cfg := &config.Config{
		MachineID:           "m-1",
		MachineName:         "devbox",
		RuntimeIdleEvictSec: 60,
		CLIPolicies: map[string]config.CLIPolicy{
			"codex": {
				DefaultPermission: "default",
				AllowFullAccess:   true,
				AllowedModels:     []string{"model-a", "model-b"},
			},
		},
	}

	mgr := NewManager(cfg, st, []Driver{drv}, ManagerCallbacks{
		OnInteractionRequested: func(_ context.Context, ev protocol.InteractionRequestedEvent) {
			evMu.Lock()
			reqEvents = append(reqEvents, ev)
			evMu.Unlock()
		},
		OnInteractionResolved: func(_ context.Context, ev protocol.InteractionResolvedEvent) {
			evMu.Lock()
			resEvents = append(resEvents, ev)
			evMu.Unlock()
		},
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			evMu.Lock()
			liveEvents = append(liveEvents, ev)
			evMu.Unlock()
		},
		LookupSessionMeta: func(_, _ string) (string, string) {
			return "ACtrls", "Test Session"
		},
	})
	mgr.nowFunc = func() time.Time { return now }
	mgr.streamThrottle = 5 * time.Millisecond
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()

	// 1. CreateSession with allowed model & full-access rejected when disallowed model passed.
	badModel := "model-blocked"
	if _, _, rpcErr := mgr.CreateSession(ctx, "codex", "/proj", PromptInput{Text: "hi"}, ConfigPatch{Model: &badModel}); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for blocked model, got %v", rpcErr)
	}

	modelB := "model-b"
	sid, scfg, rpcErr := mgr.CreateSession(ctx, "codex", "/proj", PromptInput{Text: "hello"}, ConfigPatch{Model: &modelB})
	if rpcErr != nil || sid != "new-sess-1" || scfg.CurrentModel != "model-b" {
		t.Fatalf("CreateSession failed: sid=%q cfg=%+v err=%v", sid, scfg, rpcErr)
	}

	// 2. Streaming delta & pending interaction (waiting_input) + warm re-attach.
	key := SessionKey{AgentType: "codex", SessionID: sid}
	drv.cb.OnContentDelta(key, "t1", "", "Hello ")
	drv.cb.OnContentDelta(key, "t1", "", "world")
	drv.cb.OnInteractionRequested(key, protocol.PendingInteraction{
		InteractionID: "int-1",
		Kind:          "approval",
		Title:         "Run command",
		Summary:       "go test ./...",
	})

	// SendPrompt while waiting_input must return ERR_SESSION_BUSY.
	if rpcErr := mgr.SendPrompt(ctx, "codex", sid, "/proj", PromptInput{Text: "next"}, ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
		t.Fatalf("expected ERR_SESSION_BUSY while waiting_input, got %v", rpcErr)
	}

	// Warm re-attach returns streaming text + pending interaction + waiting_input status.
	live, rpcErr := mgr.GetSessionLiveState(ctx, "codex", sid, "/proj", false)
	if rpcErr != nil {
		t.Fatalf("GetSessionLiveState: %v", rpcErr)
	}
	if live.Status != "waiting_input" || len(live.PendingInteractions) != 1 || live.StreamingMarkdown != "Hello world" {
		t.Fatalf("unexpected warm re-attach live state: %+v", live)
	}

	// Overlay reflects waiting_input and pending count.
	ov, ok := mgr.OverlaySummary("codex", sid)
	if !ok || ov.Status != "waiting_input" || ov.PendingInteractionCount != 1 || ov.Model != "model-b" {
		t.Fatalf("unexpected overlay: %+v ok=%v", ov, ok)
	}

	// 3. RespondInteraction resolves once; duplicate click returns ERR_NOT_FOUND.
	if rpcErr := mgr.RespondInteraction(ctx, "codex", sid, InteractionResponse{InteractionID: "int-1", Decision: "accept"}); rpcErr != nil {
		t.Fatalf("RespondInteraction: %v", rpcErr)
	}
	if rpcErr := mgr.RespondInteraction(ctx, "codex", sid, InteractionResponse{InteractionID: "int-1", Decision: "accept"}); rpcErr == nil || rpcErr.Code != protocol.ErrNotFound {
		t.Fatalf("expected ERR_NOT_FOUND on duplicate response, got %v", rpcErr)
	}

	// 4. Finish turn -> status idle, streaming cleared.
	drv.cb.OnTurnFinished(key, TurnOutcomeFromError("t1", nil))
	live, _ = mgr.GetSessionLiveState(ctx, "codex", sid, "/proj", false)
	if live.Status != "idle" || live.StreamingMarkdown != "" {
		t.Fatalf("expected idle & cleared stream after turn finish, got %+v", live)
	}

	// 5. SetSessionConfig updates live & persists to state.db.
	full := "full-access"
	high := "high"
	updatedCfg, rpcErr := mgr.SetSessionConfig(ctx, "codex", sid, "/proj", ConfigPatch{PermissionMode: &full, Effort: &high})
	if rpcErr != nil || updatedCfg.PermissionMode != "full-access" || updatedCfg.CurrentEffort != "high" {
		t.Fatalf("SetSessionConfig unexpected: cfg=%+v err=%v", updatedCfg, rpcErr)
	}
	persisted, _ := st.Get("codex", sid)
	if persisted == nil || persisted.PermissionMode != "full-access" || persisted.Effort != "high" {
		t.Fatalf("expected persisted config in state.db, got %+v", persisted)
	}

	// 6. Idle eviction closes session after TTL, and subsequent GetSessionLiveState transparently resumes it.
	now = now.Add(61 * time.Second)
	evicted := mgr.EvictIdleSessions(ctx)
	if evicted != 1 {
		t.Fatalf("expected 1 evicted session, got %d", evicted)
	}
	if _, ok := mgr.OverlaySummary("codex", sid); ok {
		t.Fatalf("expected evicted session removed from active overlay")
	}
	reopened, rpcErr := mgr.GetSessionLiveState(ctx, "codex", sid, "/proj", true)
	if rpcErr != nil || !reopened.Config.RuntimeActive || reopened.Config.PermissionMode != "full-access" || reopened.Config.CurrentEffort != "high" {
		t.Fatalf("expected transparent resume with persisted config, got %+v err=%v", reopened, rpcErr)
	}

	// 7. Process crash clears pending interactions cleanly.
	drv.cb.OnInteractionRequested(key, protocol.PendingInteraction{InteractionID: "int-crash", Kind: "question", Title: "Pick one"})
	drv.cb.OnProcessExited("codex", []string{sid}, errors.New("boom"))
	evMu.Lock()
	resolvedCount := len(resEvents)
	reqCount := len(reqEvents)
	evMu.Unlock()
	if reqCount != 2 || resolvedCount != 2 {
		t.Fatalf("expected 2 requested and 2 resolved interactions (incl. crash cleanup), got req=%d res=%d", reqCount, resolvedCount)
	}
}

func TestManagerSecurityHardeningSingleFlightAndCancel(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Pre-persist a model & full-access agent_mode from before policy was tightened.
	oldModel := "model-b"
	oldMode := "auto"
	oldPerm := "full-access"
	if err := st.SetSessionConfig("agy", "s-hard", &oldPerm, &oldModel, nil, &oldMode); err != nil {
		t.Fatal(err)
	}

	drv := newFakeDriver("agy")
	drv.openDelay = 30 * time.Millisecond

	cfg := &config.Config{
		MachineID: "m-sec",
		CLIPolicies: map[string]config.CLIPolicy{
			"agy": {
				DefaultPermission: "default",
				AllowFullAccess:   false,
				AllowedModels:     []string{"model-a"}, // model-b is now disallowed!
			},
		},
	}
	mgr := NewManager(cfg, st, []Driver{drv}, ManagerCallbacks{})
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()

	// 1. Catalog filters out auto-approval modes and disallowed models when AllowFullAccess=false.
	cat, rpcErr := mgr.ListCatalog(ctx, "agy", "")
	if rpcErr != nil {
		t.Fatalf("ListCatalog: %v", rpcErr)
	}
	if len(cat.Models) != 1 || cat.Models[0].ID != "model-a" {
		t.Fatalf("expected only model-a allowed in catalog, got %+v", cat.Models)
	}
	for _, m := range cat.Modes {
		if m.ID == "auto" {
			t.Fatalf("expected auto mode filtered when AllowFullAccess=false, got %+v", cat.Modes)
		}
	}

	// 2. Concurrent cold opens must single-flight (OpenSession called exactly once) and clamp persisted disallowed model/mode!
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = mgr.GetSessionLiveState(ctx, "agy", "s-hard", "/proj", true)
		}()
	}
	wg.Wait()

	drv.mu.Lock()
	opens := drv.openCount
	drv.mu.Unlock()
	if opens != 1 {
		t.Fatalf("expected single-flight OpenSession count=1, got %d", opens)
	}

	live, _ := mgr.GetSessionLiveState(ctx, "agy", "s-hard", "/proj", false)
	if live.Config.CurrentModel != "model-a" || live.Config.PermissionMode != "default" || live.Config.CurrentAgentMode == "auto" {
		t.Fatalf("persisted disallowed model/mode must be clamped on open, got %+v", live.Config)
	}

	// 3. Explicit agent_mode="auto" must be rejected when AllowFullAccess=false.
	autoMode := "auto"
	if _, rpcErr := mgr.SetSessionConfig(ctx, "agy", "s-hard", "/proj", ConfigPatch{AgentMode: &autoMode}); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for agent_mode=auto when AllowFullAccess=false, got %v", rpcErr)
	}

	// 4. CancelTurn while waiting_input must unblock future SendPrompt.
	key := SessionKey{AgentType: "agy", SessionID: "s-hard"}
	drv.cb.OnInteractionRequested(key, protocol.PendingInteraction{InteractionID: "int-cancel", Kind: "approval", Title: "Cmd"})
	if rpcErr := mgr.CancelTurn(ctx, "agy", "s-hard"); rpcErr != nil {
		t.Fatalf("CancelTurn: %v", rpcErr)
	}
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-hard", "/proj", PromptInput{Text: "after cancel"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("expected SendPrompt to succeed after CancelTurn cleared waiting_input, got %v", rpcErr)
	}
}

func TestLiveCLICatalogSmoke(t *testing.T) {
	if os.Getenv("HYDRA_LIVE_CLI_SMOKE") != "1" && os.Getenv("ACTRLS_LIVE_CLI_SMOKE") != "1" {
		t.Skip("set HYDRA_LIVE_CLI_SMOKE=1 to run live CLI catalog smoke test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	drivers := []Driver{
		NewCodexDriver(CodexDriverOptions{DefaultBinary: "codex"}),
		NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"}),
		NewACPDriver(ACPDriverOptions{AgentType: "omp", DefaultBinary: "omp"}),
		NewACPDriver(ACPDriverOptions{AgentType: "kimi-code", DefaultBinary: "kimi"}),
	}
	for _, d := range drivers {
		defer d.Shutdown(context.Background())
		policy := config.CLIPolicy{AllowFullAccess: true}
		if !d.Available(policy) {
			t.Logf("[SKIP] %s not on PATH", d.AgentType())
			continue
		}
		cat, err := d.ListCatalog(ctx, policy, "")
		if err != nil {
			t.Errorf("[FAIL] %s ListCatalog: %v", d.AgentType(), err)
			continue
		}
		t.Logf("[OK] %s models=%d defaultModel=%q efforts=%v modes=%d",
			d.AgentType(), len(cat.Models), cat.DefaultModel, cat.Efforts, len(cat.Modes))
		if len(cat.Models) == 0 {
			t.Errorf("[FAIL] %s returned 0 models", d.AgentType())
		}
	}
}

func TestManagerSlashCommandsLiveStateAndBroadcast(t *testing.T) {
	drv := newFakeDriver("codex")
	drv.catalog.Commands = []protocol.SlashCommand{
		{Name: "compact", Description: "Compact context", Kind: "command"},
	}

	var mu sync.Mutex
	var liveEvents []protocol.SessionLiveUpdateEvent
	cfg := &config.Config{
		MachineID: "m1",
		CLIPolicies: map[string]config.CLIPolicy{
			"codex": {AllowFullAccess: true},
		},
	}
	mgr := NewManager(cfg, nil, []Driver{drv}, ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			mu.Lock()
			liveEvents = append(liveEvents, ev)
			mu.Unlock()
		},
	})
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()

	// 1. Project-scoped ListCatalog caches independently per projectPath.
	catA, rpcErr := mgr.ListCatalog(ctx, "codex", "/workspace/proj-a")
	if rpcErr != nil {
		t.Fatalf("ListCatalog proj-a: %v", rpcErr)
	}
	catB, rpcErr := mgr.ListCatalog(ctx, "codex", "/workspace/proj-b")
	if rpcErr != nil {
		t.Fatalf("ListCatalog proj-b: %v", rpcErr)
	}
	if len(catA.Commands) != 2 || catA.Commands[1].Name != "proj-skill-proj-a" {
		t.Fatalf("unexpected proj-a commands: %+v", catA.Commands)
	}
	if len(catB.Commands) != 2 || catB.Commands[1].Name != "proj-skill-proj-b" {
		t.Fatalf("unexpected proj-b commands: %+v", catB.Commands)
	}

	// 2. Inactive GetSessionLiveState falls back to project-scoped catalog commands.
	idleLive, rpcErr := mgr.GetSessionLiveState(ctx, "codex", "s-idle", "/workspace/proj-a", false)
	if rpcErr != nil {
		t.Fatalf("GetSessionLiveState inactive: %v", rpcErr)
	}
	if len(idleLive.AvailableCommands) != 2 || idleLive.AvailableCommands[1].Name != "proj-skill-proj-a" {
		t.Fatalf("expected inactive live state fallback commands, got %+v", idleLive.AvailableCommands)
	}

	// 3. Active session receives OnCommandsChanged live update & updates snapshot.
	activeLive, rpcErr := mgr.GetSessionLiveState(ctx, "codex", "s-active", "/workspace/proj-a", true)
	if rpcErr != nil || len(activeLive.AvailableCommands) != 1 {
		t.Fatalf("expected active live state initial commands, got live=%+v err=%v", activeLive, rpcErr)
	}
	drv.cb.OnCommandsChanged(SessionKey{AgentType: "codex", SessionID: "s-active"}, []protocol.SlashCommand{
		{Name: "compact", Kind: "command"},
		{Name: "brainstorming", Kind: "skill"},
	})
	refreshed, _ := mgr.GetSessionLiveState(ctx, "codex", "s-active", "/workspace/proj-a", false)
	if len(refreshed.AvailableCommands) != 2 || refreshed.AvailableCommands[1].Name != "brainstorming" {
		t.Fatalf("expected refreshed live commands, got %+v", refreshed.AvailableCommands)
	}
	mu.Lock()
	foundCmdBroadcast := false
	for _, ev := range liveEvents {
		if ev.SessionID == "s-active" && len(ev.AvailableCommands) == 2 && ev.AvailableCommands[1].Name == "brainstorming" {
			foundCmdBroadcast = true
			break
		}
	}
	mu.Unlock()
	if !foundCmdBroadcast {
		t.Fatalf("expected SessionLiveUpdateEvent with AvailableCommands broadcast")
	}

	// 4. ERR_BAD_REQUEST from driver SendPrompt preserves error code and keeps session idle.
	drv.mu.Lock()
	drv.sendErr = &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "/compact does not accept args"}
	drv.mu.Unlock()
	if rpcErr := mgr.SendPrompt(ctx, "codex", "s-active", "/workspace/proj-a", PromptInput{Text: "/compact bad"}, ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST preserved, got %+v", rpcErr)
	}
	afterBad, _ := mgr.GetSessionLiveState(ctx, "codex", "s-active", "/workspace/proj-a", false)
	if afterBad.Status != "idle" {
		t.Fatalf("expected session status to remain idle after ERR_BAD_REQUEST, got %q", afterBad.Status)
	}
}

func TestManagerCancelTurnSuppressesTrailingDeltasTimersAndActivities(t *testing.T) {
	drv := newFakeDriver("agy")
	var evMu sync.Mutex
	var liveEvents []protocol.SessionLiveUpdateEvent
	var activityListenerCalls int

	mgr := NewManager(&config.Config{
		MachineID: "m-cancel",
		CLIPolicies: map[string]config.CLIPolicy{
			"agy": {DefaultPermission: "default", AllowFullAccess: true},
		},
	}, nil, []Driver{drv}, ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			evMu.Lock()
			liveEvents = append(liveEvents, ev)
			evMu.Unlock()
		},
	})
	mgr.streamThrottle = 30 * time.Millisecond
	mgr.AddActivityListener(func(_ SessionKey, _ protocol.LiveActivity) {
		evMu.Lock()
		activityListenerCalls++
		evMu.Unlock()
	})
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()
	key := SessionKey{AgentType: "agy", SessionID: "s-cancel"}
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-cancel", "/proj", PromptInput{Text: "long task"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt: %v", rpcErr)
	}

	// First delta emits immediately; second delta arms streamTimer & sets streamDirty=true.
	drv.cb.OnContentDelta(key, "t1", "", "Hello ")
	drv.cb.OnContentDelta(key, "t1", "", "world")

	evMu.Lock()
	beforeCancelCount := len(liveEvents)
	evMu.Unlock()

	// CancelTurn while running must stop pending streamTimer, emit ResetStream, and enter cancelling state.
	if rpcErr := mgr.CancelTurn(ctx, "agy", "s-cancel"); rpcErr != nil {
		t.Fatalf("CancelTurn: %v", rpcErr)
	}

	evMu.Lock()
	cancelResetEvents := append([]protocol.SessionLiveUpdateEvent(nil), liveEvents[beforeCancelCount:]...)
	afterCancelInitCount := len(liveEvents)
	evMu.Unlock()
	if len(cancelResetEvents) != 1 || !cancelResetEvents[0].ResetStream || cancelResetEvents[0].Status != "cancelling" {
		t.Fatalf("expected single ResetStream cancelling live_update from CancelTurn, got %+v", cancelResetEvents)
	}

	// Trailing activity, delta, and interaction while cancellation is in flight must be suppressed.
	drv.cb.OnActivity(key, protocol.LiveActivity{Phase: "tool", Label: "Running trailing tool"})
	drv.cb.OnContentDelta(key, "t1", "", " trailing chunk")
	drv.cb.OnInteractionRequested(key, protocol.PendingInteraction{
		InteractionID: "int-trailing",
		Kind:          "approval",
		Title:         "Trailing approval",
	})

	// Wait past streamThrottle to prove the cancelled timer never flushes a stale streaming update.
	time.Sleep(60 * time.Millisecond)

	evMu.Lock()
	afterCancelEvents := append([]protocol.SessionLiveUpdateEvent(nil), liveEvents[afterCancelInitCount:]...)
	actCount := activityListenerCalls
	evMu.Unlock()

	if len(afterCancelEvents) != 0 {
		t.Fatalf("expected zero trailing live updates after CancelTurn before turn completion, got %+v", afterCancelEvents)
	}
	if actCount != 0 {
		t.Fatalf("expected trailing activity listener calls suppressed, got %d", actCount)
	}

	live, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "s-cancel", "/proj", false)
	if rpcErr != nil {
		t.Fatalf("GetSessionLiveState: %v", rpcErr)
	}
	if live.StreamingMarkdown != "" || live.Activity != nil || len(live.PendingInteractions) != 0 {
		t.Fatalf("expected cleared stream/activity/interactions while cancelling, got %+v", live)
	}

	// Turn completion clears cancelling and transitions cleanly to idle (even if driver reports cancel error).
	drv.cb.OnTurnFinished(key, TurnOutcomeFromError("t1", errors.New("context canceled")))

	liveAfterDone, _ := mgr.GetSessionLiveState(ctx, "agy", "s-cancel", "/proj", false)
	if liveAfterDone.Status != "idle" || liveAfterDone.LastError != "" {
		t.Fatalf("expected clean idle status after cancelled turn finishes, got %+v", liveAfterDone)
	}

	evMu.Lock()
	afterIdleCount := len(liveEvents)
	evMu.Unlock()

	// Trailing updates while idle must also be suppressed.
	drv.cb.OnActivity(key, protocol.LiveActivity{Phase: "thinking", Label: "Ghost thinking"})
	drv.cb.OnContentDelta(key, "t1", "", "ghost delta")

	evMu.Lock()
	if len(liveEvents) != afterIdleCount {
		t.Fatalf("expected no live updates while idle, got %+v", liveEvents[afterIdleCount:])
	}
	evMu.Unlock()

	// A new turn clears any cancelling state and resumes normal streaming/activity delivery.
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-cancel", "/proj", PromptInput{Text: "next turn"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("second SendPrompt: %v", rpcErr)
	}
	drv.cb.OnActivity(key, protocol.LiveActivity{Phase: "tool", Label: "New turn tool"})
	drv.cb.OnContentDelta(key, "t2", "", "Fresh reply")

	liveNext, _ := mgr.GetSessionLiveState(ctx, "agy", "s-cancel", "/proj", false)
	if liveNext.Status != "running" || liveNext.StreamingMarkdown != "Fresh reply" {
		t.Fatalf("expected second turn to stream normally, got %+v", liveNext)
	}

	// Trailing interaction request for a closed/unknown session must not resurrect a ghost session.
	drv.cb.OnInteractionRequested(SessionKey{AgentType: "agy", SessionID: "s-closed"}, protocol.PendingInteraction{
		InteractionID: "int-ghost",
		Kind:          "approval",
		Title:         "Ghost approval",
	})
	if _, exists := mgr.OverlaySummary("agy", "s-closed"); exists {
		t.Fatalf("expected closed session not to be resurrected by trailing interaction")
	}
}

func TestClearSessionErrorClearsErrorWithoutInterruptingActiveSessions(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{MachineID: "m-clear-err"}
	drv := newFakeDriver("agy")
	var evMu sync.Mutex
	var liveEvents []protocol.SessionLiveUpdateEvent
	mgr := NewManager(cfg, st, []Driver{drv}, ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			evMu.Lock()
			liveEvents = append(liveEvents, ev)
			evMu.Unlock()
		},
	})
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()
	now := time.Unix(1_700_000_500, 0)
	mgr.nowFunc = func() time.Time { return now }

	// 1. Session fails -> enters error state with error LiveActivity.
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-err", "/proj", PromptInput{Text: "go"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt: %+v", rpcErr)
	}
	drv.cb.OnTurnFinished(SessionKey{AgentType: "agy", SessionID: "s-err"}, TurnOutcomeFromError("t1", errors.New("upstream 502")))

	ovErr, ok := mgr.OverlaySummary("agy", "s-err")
	if !ok || ovErr.Status != "error" || !strings.Contains(ovErr.LastError, "502") || ovErr.LastErrorAt != now.Unix() {
		t.Fatalf("expected error overlay, got %+v ok=%v", ovErr, ok)
	}

	evMu.Lock()
	beforeClear := len(liveEvents)
	evMu.Unlock()

	prevErrAt, cleared := mgr.ClearSessionError(ctx, "agy", "s-err")
	if !cleared || prevErrAt != now.Unix() {
		t.Fatalf("expected cleared=true prevErrAt=%d, got cleared=%v prevErrAt=%d", now.Unix(), cleared, prevErrAt)
	}

	ovIdle, ok := mgr.OverlaySummary("agy", "s-err")
	if !ok || ovIdle.Status != "idle" || ovIdle.LastError != "" || ovIdle.LastErrorAt != 0 {
		t.Fatalf("expected clean idle overlay after ClearSessionError, got %+v", ovIdle)
	}
	liveIdle, _ := mgr.GetSessionLiveState(ctx, "agy", "s-err", "/proj", false)
	if liveIdle.Status != "idle" || liveIdle.LastError != "" || liveIdle.LastErrorAt != 0 || liveIdle.Activity != nil {
		t.Fatalf("expected clean live state after ClearSessionError, got %+v", liveIdle)
	}
	evMu.Lock()
	clearEvents := append([]protocol.SessionLiveUpdateEvent(nil), liveEvents[beforeClear:]...)
	evMu.Unlock()
	if len(clearEvents) != 1 || clearEvents[0].Activity == nil || clearEvents[0].Activity.Phase != "idle" {
		t.Fatalf("expected idle live_update after clearing error activity, got %+v", clearEvents)
	}

	// 2. Active running session must NEVER be interrupted by ClearSessionError.
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-run", "/proj", PromptInput{Text: "run"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt running: %+v", rpcErr)
	}
	if _, clearedRun := mgr.ClearSessionError(ctx, "agy", "s-run"); clearedRun {
		t.Fatalf("ClearSessionError must not modify running session")
	}
	ovRun, _ := mgr.OverlaySummary("agy", "s-run")
	if ovRun.Status != "running" {
		t.Fatalf("expected running status preserved, got %+v", ovRun)
	}

	// 3. Active waiting_input session must NEVER be interrupted by ClearSessionError.
	drv.cb.OnInteractionRequested(SessionKey{AgentType: "agy", SessionID: "s-run"}, protocol.PendingInteraction{
		InteractionID: "int-1",
		Kind:          "approval",
		Title:         "Approve?",
	})
	if _, clearedWait := mgr.ClearSessionError(ctx, "agy", "s-run"); clearedWait {
		t.Fatalf("ClearSessionError must not modify waiting_input session")
	}
	ovWait, _ := mgr.OverlaySummary("agy", "s-run")
	if ovWait.Status != "waiting_input" || ovWait.PendingInteractionCount != 1 {
		t.Fatalf("expected waiting_input status and pending interaction preserved, got %+v", ovWait)
	}
}

func TestManagerHandleTurnFinishedFlushesDirtyThrottledStreamingDelta(t *testing.T) {
	drv := newFakeDriver("agy")
	var evMu sync.Mutex
	var liveEvents []protocol.SessionLiveUpdateEvent

	mgr := NewManager(&config.Config{
		MachineID: "m-flush",
		CLIPolicies: map[string]config.CLIPolicy{
			"agy": {DefaultPermission: "default", AllowFullAccess: true},
		},
	}, nil, []Driver{drv}, ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			evMu.Lock()
			liveEvents = append(liveEvents, ev)
			evMu.Unlock()
		},
	})
	mgr.streamThrottle = 500 * time.Millisecond
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()
	key := SessionKey{AgentType: "agy", SessionID: "s-flush"}
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-flush", "/proj", PromptInput{Text: "go"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt: %v", rpcErr)
	}

	// Simulate rapid replay / fast turn completion within streamThrottle:
	// part1- emits immediately; part2 is throttled (streamDirty=true); turn finishes immediately.
	drv.cb.OnContentDelta(key, "t1", "", "part1-")
	drv.cb.OnContentDelta(key, "t1", "", "part2")
	drv.cb.OnTurnFinished(key, TurnOutcomeFromError("t1", nil))

	evMu.Lock()
	snapshot := append([]protocol.SessionLiveUpdateEvent(nil), liveEvents...)
	evMu.Unlock()

	part2Idx := -1
	resetIdx := -1
	for i, ev := range snapshot {
		if strings.Contains(ev.StreamingMarkdown, "part2") {
			part2Idx = i
		}
		if ev.ResetStream {
			resetIdx = i
		}
	}
	if part2Idx == -1 {
		t.Fatalf("expected handleTurnFinished to flush throttled part2 delta before ResetStream, got events: %+v", snapshot)
	}
	if resetIdx == -1 || part2Idx >= resetIdx {
		t.Fatalf("expected part2 flush (idx=%d) strictly before ResetStream (idx=%d), got events: %+v", part2Idx, resetIdx, snapshot)
	}
}

func TestManagerPendingInteractionsPreservesOrderAndClearsOnResolve(t *testing.T) {
	var nilMgr *Manager
	if got := nilMgr.PendingInteractions("agy", "s-1"); len(got) != 0 {
		t.Fatalf("nil Manager.PendingInteractions should return empty, got %+v", got)
	}

	drv := newFakeDriver("agy")
	mgr := NewManager(&config.Config{
		MachineID: "m-pending",
		CLIPolicies: map[string]config.CLIPolicy{
			"agy": {DefaultPermission: "default", AllowFullAccess: true},
		},
	}, nil, []Driver{drv}, ManagerCallbacks{})
	defer mgr.Shutdown(context.Background())

	if got := mgr.PendingInteractions("agy", "missing"); len(got) != 0 {
		t.Fatalf("unknown session should return empty, got %+v", got)
	}

	ctx := context.Background()
	key := SessionKey{AgentType: "agy", SessionID: "s-pending"}
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-pending", "/proj", PromptInput{Text: "go"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt: %v", rpcErr)
	}

	drv.cb.OnInteractionRequested(key, protocol.PendingInteraction{InteractionID: "int-b", Kind: "question", Title: "Second-alpha"})
	drv.cb.OnInteractionRequested(key, protocol.PendingInteraction{InteractionID: "int-a", Kind: "approval", Title: "First-alpha"})

	got := mgr.PendingInteractions("agy", "s-pending")
	if len(got) != 2 || got[0].InteractionID != "int-b" || got[1].InteractionID != "int-a" {
		t.Fatalf("expected arrival-ordered [int-b, int-a], got %+v", got)
	}

	if rpcErr := mgr.RespondInteraction(ctx, "agy", "s-pending", InteractionResponse{
		InteractionID: "int-b",
		Decision:      "cancel",
	}); rpcErr != nil {
		t.Fatalf("RespondInteraction(int-b): %v", rpcErr)
	}
	got2 := mgr.PendingInteractions("agy", "s-pending")
	if len(got2) != 1 || got2[0].InteractionID != "int-a" {
		t.Fatalf("expected remaining [int-a], got %+v", got2)
	}

	if rpcErr := mgr.CancelTurn(ctx, "agy", "s-pending"); rpcErr != nil {
		t.Fatalf("CancelTurn: %v", rpcErr)
	}
	if got3 := mgr.PendingInteractions("agy", "s-pending"); len(got3) != 0 {
		t.Fatalf("expected empty pending interactions after CancelTurn, got %+v", got3)
	}
}
