package coworker

import (
	"context"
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
)

type recordedPromptCall struct {
	Kind        string // "create" | "send"
	AgentType   string
	SessionID   string
	ProjectPath string
	Prompt      string
	Input       runtime.PromptInput
	Patch       runtime.ConfigPatch
}

type mockImageCap struct {
	supported bool
	known     bool
}

type mockRuntimeBridge struct {
	mu                   sync.Mutex
	nextSeq              int
	calls                []recordedPromptCall
	closed               []runtime.SessionKey
	liveSessions         map[runtime.SessionKey]bool
	liveStatus           map[runtime.SessionKey]string
	busySessions         map[runtime.SessionKey]bool
	hangOnCancel         map[runtime.SessionKey]bool
	imageSupport         map[string]mockImageCap
	overlays             map[runtime.SessionKey]runtime.SessionOverlay
	pendingInteractions   map[runtime.SessionKey][]protocol.PendingInteraction
	assistantText        map[runtime.SessionKey]string
	failNextCreate       *protocol.RPCError
	failNextSend         *protocol.RPCError
	autoFinishDraft      bool
	syncFinishDraft      bool
	draftOutputText      string
	turnListeners         []func(key runtime.SessionKey, err error)
	interactionListeners  []func(key runtime.SessionKey, item protocol.PendingInteraction)
	resolvedListeners     []func(key runtime.SessionKey, interactionID string)
	completedMarkdown     map[runtime.SessionKey]string
	onGetSessionLiveState func(key runtime.SessionKey)
	onSendPrompt          func(key runtime.SessionKey)
	callNotify            chan recordedPromptCall
}

func newMockRuntimeBridge() *mockRuntimeBridge {
	return &mockRuntimeBridge{
		liveSessions:        make(map[runtime.SessionKey]bool),
		liveStatus:          make(map[runtime.SessionKey]string),
		busySessions:        make(map[runtime.SessionKey]bool),
		hangOnCancel:        make(map[runtime.SessionKey]bool),
		imageSupport:        make(map[string]mockImageCap),
		overlays:            make(map[runtime.SessionKey]runtime.SessionOverlay),
		pendingInteractions: make(map[runtime.SessionKey][]protocol.PendingInteraction),
		assistantText:       make(map[runtime.SessionKey]string),
		completedMarkdown:   make(map[runtime.SessionKey]string),
		callNotify:          make(chan recordedPromptCall, 128),
	}
}

func (m *mockRuntimeBridge) CreateSession(ctx context.Context, agentType, projectPath string, input runtime.PromptInput, patch runtime.ConfigPatch) (string, *protocol.SessionConfigState, *protocol.RPCError) {
	m.mu.Lock()
	if m.failNextCreate != nil {
		err := m.failNextCreate
		m.failNextCreate = nil
		m.mu.Unlock()
		return "", nil, err
	}
	m.nextSeq++
	sessID := fmt.Sprintf("sess-%d", m.nextSeq)
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessID}
	m.liveSessions[key] = true
	m.busySessions[key] = true
	m.overlays[key] = runtime.SessionOverlay{
		RuntimeActive:  true,
		Status:         "running",
		LastActivityAt: time.Now().Unix(),
	}
	call := recordedPromptCall{
		Kind:        "create",
		AgentType:   agentType,
		SessionID:   sessID,
		ProjectPath: projectPath,
		Prompt:      input.Text,
		Input:       input,
		Patch:       patch,
	}
	m.calls = append(m.calls, call)
	autoDraft := m.autoFinishDraft
	syncDraft := m.syncFinishDraft
	draftText := m.draftOutputText
	m.mu.Unlock()

	select {
	case m.callNotify <- call:
	default:
	}

	if autoDraft && strings.Contains(input.Text, "Hydra AI Coworker blueprint") {
		m.mu.Lock()
		m.assistantText[key] = draftText
		m.mu.Unlock()
		if syncDraft {
			// Emit turn finished synchronously BEFORE CreateSession returns (tests early buffer).
			m.EmitTurnFinished(key, nil)
		} else {
			go func() {
				time.Sleep(10 * time.Millisecond)
				m.EmitTurnFinished(key, nil)
			}()
		}
	}

	return sessID, &protocol.SessionConfigState{RuntimeActive: true}, nil
}

func (m *mockRuntimeBridge) SendPrompt(ctx context.Context, agentType, sessionID, projectPath string, input runtime.PromptInput, patch runtime.ConfigPatch) *protocol.RPCError {
	m.mu.Lock()
	if m.failNextSend != nil {
		err := m.failNextSend
		m.failNextSend = nil
		m.mu.Unlock()
		return err
	}
	call := recordedPromptCall{
		Kind:        "send",
		AgentType:   agentType,
		SessionID:   sessionID,
		ProjectPath: projectPath,
		Prompt:      input.Text,
		Input:       input,
		Patch:       patch,
	}
	sendKey := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	m.busySessions[sendKey] = true
	m.overlays[sendKey] = runtime.SessionOverlay{
		RuntimeActive:  true,
		Status:         "running",
		LastActivityAt: time.Now().Unix(),
	}
	m.calls = append(m.calls, call)
	hook := m.onSendPrompt
	m.mu.Unlock()

	if hook != nil {
		hook(runtime.SessionKey{AgentType: agentType, SessionID: sessionID})
	}

	select {
	case m.callNotify <- call:
	default:
	}
	return nil
}

func (m *mockRuntimeBridge) CancelTurn(ctx context.Context, agentType, sessionID string) *protocol.RPCError {
	m.mu.Lock()
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	if !m.hangOnCancel[key] {
		m.busySessions[key] = false
		if ov, ok := m.overlays[key]; ok {
			ov.Status = "idle"
			m.overlays[key] = ov
		}
	}
	m.mu.Unlock()
	return nil
}

func (m *mockRuntimeBridge) CloseSession(ctx context.Context, agentType, sessionID string) {
	m.mu.Lock()
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	delete(m.liveSessions, key)
	delete(m.busySessions, key)
	delete(m.overlays, key)
	m.closed = append(m.closed, key)
	m.mu.Unlock()
}

func (m *mockRuntimeBridge) HasLiveSession(agentType, sessionID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.liveSessions[runtime.SessionKey{AgentType: agentType, SessionID: sessionID}]
}

func (m *mockRuntimeBridge) IsSessionBusy(agentType, sessionID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.busySessions[runtime.SessionKey{AgentType: agentType, SessionID: sessionID}]
}

func (m *mockRuntimeBridge) OverlaySummary(agentType, sessionID string) (runtime.SessionOverlay, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ov, ok := m.overlays[runtime.SessionKey{AgentType: agentType, SessionID: sessionID}]
	return ov, ok
}

func (m *mockRuntimeBridge) PendingInteractions(agentType, sessionID string) []protocol.PendingInteraction {
	m.mu.Lock()
	defer m.mu.Unlock()
	items := m.pendingInteractions[runtime.SessionKey{AgentType: agentType, SessionID: sessionID}]
	out := make([]protocol.PendingInteraction, len(items))
	copy(out, items)
	return out
}

func (m *mockRuntimeBridge) GetSessionLiveState(ctx context.Context, agentType, sessionID, projectPath string, openIfInactive bool) (*protocol.SessionLiveState, *protocol.RPCError) {
	m.mu.Lock()
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	text := m.assistantText[key]
	status := m.liveStatus[key]
	hook := m.onGetSessionLiveState
	m.mu.Unlock()
	if hook != nil {
		hook(key)
	}
	var segs []protocol.LiveSegment
	if text != "" {
		segs = []protocol.LiveSegment{{SegmentID: "seg-1", Status: "sealed", Markdown: text}}
	}
	return &protocol.SessionLiveState{
		AgentType:    agentType,
		SessionID:    sessionID,
		Status:       status,
		LiveSegments: segs,
	}, nil
}

func (m *mockRuntimeBridge) LastCompletedMarkdown(agentType, sessionID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	if md := m.completedMarkdown[key]; md != "" {
		return md
	}
	return m.assistantText[key]
}

func (m *mockRuntimeBridge) CachedImageSupport(agentType string) (bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if capInfo, ok := m.imageSupport[strings.TrimSpace(agentType)]; ok {
		return capInfo.supported, capInfo.known
	}
	return true, true
}

func (m *mockRuntimeBridge) AddTurnFinishedListener(fn func(key runtime.SessionKey, err error)) {
	m.mu.Lock()
	m.turnListeners = append(m.turnListeners, fn)
	m.mu.Unlock()
}

func (m *mockRuntimeBridge) AddInteractionRequestedListener(fn func(key runtime.SessionKey, item protocol.PendingInteraction)) {
	m.mu.Lock()
	m.interactionListeners = append(m.interactionListeners, fn)
	m.mu.Unlock()
}

func (m *mockRuntimeBridge) AddInteractionResolvedListener(fn func(key runtime.SessionKey, interactionID string)) {
	m.mu.Lock()
	m.resolvedListeners = append(m.resolvedListeners, fn)
	m.mu.Unlock()
}

func (m *mockRuntimeBridge) SetAssistantText(key runtime.SessionKey, text string) {
	m.mu.Lock()
	m.assistantText[key] = text
	m.mu.Unlock()
}

func (m *mockRuntimeBridge) EmitTurnFinished(key runtime.SessionKey, err error) {
	m.mu.Lock()
	m.busySessions[key] = false
	if ov, ok := m.overlays[key]; ok {
		ov.Status = "idle"
		m.overlays[key] = ov
	}
	listeners := append([]func(runtime.SessionKey, error){}, m.turnListeners...)
	m.mu.Unlock()
	for _, fn := range listeners {
		fn(key, err)
	}
}

func (m *mockRuntimeBridge) EmitInteractionRequested(key runtime.SessionKey, item protocol.PendingInteraction) {
	m.mu.Lock()
	m.pendingInteractions[key] = append(m.pendingInteractions[key], item)
	listeners := append([]func(runtime.SessionKey, protocol.PendingInteraction){}, m.interactionListeners...)
	m.mu.Unlock()
	for _, fn := range listeners {
		fn(key, item)
	}
}

func (m *mockRuntimeBridge) EmitInteractionResolved(key runtime.SessionKey, interactionID string) {
	m.mu.Lock()
	delete(m.pendingInteractions, key)
	listeners := append([]func(runtime.SessionKey, string){}, m.resolvedListeners...)
	m.mu.Unlock()
	for _, fn := range listeners {
		fn(key, interactionID)
	}
}

func (m *mockRuntimeBridge) WaitForCall(t *testing.T, timeout time.Duration) recordedPromptCall {
	t.Helper()
	select {
	case call := <-m.callNotify:
		return call
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for runtime call after %v", timeout)
		return recordedPromptCall{}
	}
}

func (m *mockRuntimeBridge) CallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", desc)
}

type testHarness struct {
	tmp       string
	store     *Store
	roster    *Roster
	rt        *mockRuntimeBridge
	mgr       *Manager
	mu        sync.Mutex
	events    []string
	ownerNotf []string
}

func newTestHarness(t *testing.T) *testHarness {
	t.Helper()
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "coworkers.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	roster := NewRoster(tmp, st, nil)
	rt := newMockRuntimeBridge()
	h := &testHarness{
		tmp:    tmp,
		store:  st,
		roster: roster,
		rt:     rt,
	}
	mgr, err := NewManager(ManagerConfig{
		MachineID: "mac-test",
		GlobalDir: tmp,
		Store:     st,
		Roster:    roster,
		Runtime:   rt,
		OnEvent: func(eventType string, payload any) {
			h.mu.Lock()
			h.events = append(h.events, eventType)
			h.mu.Unlock()
		},
		OnNotifyOwner: func(roomID, title, body string) {
			h.mu.Lock()
			h.ownerNotf = append(h.ownerNotf, roomID+"|"+title+"|"+body)
			h.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := mgr.Start(context.Background()); err != nil {
		t.Fatalf("Manager.Start: %v", err)
	}
	h.mgr = mgr
	t.Cleanup(func() {
		mgr.Shutdown()
		_ = st.Close()
	})
	return h
}

func (h *testHarness) createCoworker(t *testing.T, id, cli, perm string) {
	t.Helper()
	if _, err := h.roster.Create(protocol.CreateCoworkerRequest{
		ID:          id,
		Name:        strings.ToUpper(id),
		Runtime:     protocol.CoworkerRuntimeSpec{CLI: cli, Effort: "medium"},
		Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: perm},
		SoulMD:      "# " + id + "\nYou are " + id + ".",
		MemoryMD:    "Remember: stay concise.",
	}); err != nil {
		t.Fatalf("roster.Create(%s): %v", id, err)
	}
}

func (h *testHarness) createRoom(t *testing.T, title, leadID string, memberIDs []string, maxTurns, softTurns int, workspaces []protocol.WorkroomWorkspaceMount) protocol.WorkroomSummary {
	t.Helper()
	members := make([]protocol.WorkroomMember, 0, len(memberIDs))
	for _, id := range memberIDs {
		members = append(members, protocol.WorkroomMember{
			CoworkerID:  id,
			DisplayName: strings.ToUpper(id),
		})
	}
	room, err := h.store.CreateWorkroom(CreateWorkroomInput{
		Title:              title,
		Goal:               title + " goal",
		LeadCoworkerID:     leadID,
		MaxAutonomousTurns: maxTurns,
		SoftEscalateTurns:  softTurns,
		Workspaces:         workspaces,
		Members:            members,
	})
	if err != nil {
		t.Fatalf("CreateWorkroom(%s): %v", title, err)
	}
	return room
}

func (h *testHarness) ownerNotifCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.ownerNotf)
}

func TestDispatcherPersistentSessionBootstrapIncrementalAndEnv(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "lead", "codex", PermissionWorkspaceWrite)
	h.createCoworker(t, "reviewer", "agy", PermissionWorkspaceWrite)

	room, err := h.store.CreateWorkroom(CreateWorkroomInput{
		ID:             "rm-persist",
		Title:          "Persistent Room",
		Goal:           "Ship clean code",
		LeadCoworkerID: "lead",
		Workspaces: []protocol.WorkroomWorkspaceMount{
			{ID: "app", Path: filepath.Join(h.tmp, "app"), Access: WorkspaceAccessRW, IsPrimary: true},
			{ID: "docs", Path: filepath.Join(h.tmp, "docs"), Access: WorkspaceAccessRW},
		},
		Members: []protocol.WorkroomMember{
			{CoworkerID: "lead", DisplayName: "Lead", WorkspaceAccess: map[string]string{"app": WorkspaceAccessRW, "docs": WorkspaceAccessRW}},
			{CoworkerID: "reviewer", DisplayName: "Reviewer", WorkspaceAccess: map[string]string{"app": WorkspaceAccessRO, "docs": WorkspaceAccessRO}},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom: %v", err)
	}

	// Owner posts unaddressed message -> Room Lead proxy routing delivers to "lead".
	msg1, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		BodyMD:     "Please start the architecture review.",
	})
	if err != nil {
		t.Fatalf("PostMessage 1: %v", err)
	}

	call1 := h.rt.WaitForCall(t, 2*time.Second)
	if call1.Kind != "create" || call1.AgentType != "codex" {
		t.Fatalf("expected create codex session, got %+v", call1)
	}
	if !strings.Contains(call1.Prompt, "# Hydra Workroom Session Bootstrap") || !strings.Contains(call1.Prompt, "[Workroom Inbox — 1 new messages]") {
		t.Fatalf("first prompt missing bootstrap or inbox: %s", call1.Prompt)
	}
	if !call1.Patch.UseBotBroker {
		t.Fatalf("expected UseBotBroker=true")
	}
	if len(call1.Patch.AdditionalDirs) != 2 {
		t.Fatalf("expected codex writableRoots for 2 rw mounts, got %+v", call1.Patch.AdditionalDirs)
	}
	tokenFile := filepath.Join(h.tmp, "workrooms", "_tokens", room.ID+".tok")
	fi, err := os.Stat(tokenFile)
	if err != nil {
		t.Fatalf("expected 0600 room token file at %s: %v", tokenFile, err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected token file mode 0600, got %o", fi.Mode().Perm())
	}
	tokBytes, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	expectedToken, err := h.store.GetWorkroomToken(room.ID)
	if err != nil {
		t.Fatalf("GetWorkroomToken: %v", err)
	}
	if strings.TrimSpace(string(tokBytes)) != expectedToken {
		t.Fatalf("token file mismatch: got %q, want %q", strings.TrimSpace(string(tokBytes)), expectedToken)
	}
	for _, flag := range []string{
		fmt.Sprintf("--sock %q", h.mgr.SockPath()),
		fmt.Sprintf("--room %q", room.ID),
		`--coworker "lead"`,
		fmt.Sprintf("--token-file %q", tokenFile),
	} {
		if !strings.Contains(call1.Prompt, flag) {
			t.Fatalf("missing CLI flag %q in bootstrap prompt:\n%s", flag, call1.Prompt)
		}
	}

	// Verify watermark advanced after CreateSession succeeded.
	waitUntil(t, 2*time.Second, "watermark advanced to msg1", func() bool {
		mem, _ := h.store.GetWorkroomMember(room.ID, "lead")
		return mem.LastReadMsgID == msg1.ID
	})

	// Lead sends to reviewer (ro member) and finishes turn.
	if _, err := h.mgr.SendFromCoworker(context.Background(), room.ID, "lead", []string{"reviewer"}, MessageKindHandoff, "Please audit read-only.", 0); err != nil {
		t.Fatalf("SendFromCoworker: %v", err)
	}
	h.rt.EmitTurnFinished(runtime.SessionKey{AgentType: "codex", SessionID: call1.SessionID}, nil)

	// Reviewer wakes with read-only permission mode and agy secondary AdditionalDirs.
	callRev := h.rt.WaitForCall(t, 2*time.Second)
	if callRev.AgentType != "agy" {
		t.Fatalf("expected reviewer agy session, got %+v", callRev)
	}
	if callRev.Patch.PermissionMode == nil || *callRev.Patch.PermissionMode != "read-only" {
		t.Fatalf("expected read-only permission mode for ro member, got %+v", callRev.Patch.PermissionMode)
	}
	if len(callRev.Patch.AdditionalDirs) != 1 || callRev.Patch.AdditionalDirs[0] != filepath.Join(h.tmp, "docs") {
		t.Fatalf("expected agy secondary mount in AdditionalDirs, got %+v", callRev.Patch.AdditionalDirs)
	}

	// Second wakeup to lead -> uses SendPrompt on same session, NO bootstrap preamble!
	waitUntil(t, 2*time.Second, "lead idle", func() bool {
		mem, _ := h.store.GetWorkroomMember(room.ID, "lead")
		return mem.Status == MemberStatusIdle
	})
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"lead"},
		BodyMD:     "Follow-up question.",
	}); err != nil {
		t.Fatalf("PostMessage 2: %v", err)
	}
	call2 := h.rt.WaitForCall(t, 2*time.Second)
	if call2.Kind != "send" || call2.SessionID != call1.SessionID {
		t.Fatalf("expected SendPrompt on existing session %s, got %+v", call1.SessionID, call2)
	}
	if strings.Contains(call2.Prompt, "# Hydra Workroom Session Bootstrap") {
		t.Fatalf("second wakeup must NOT resend bootstrap preamble")
	}
	if !strings.Contains(call2.Prompt, "[Workroom Inbox — 1 new messages]") || !strings.Contains(call2.Prompt, "Follow-up question.") {
		t.Fatalf("second wakeup missing incremental inbox batch: %s", call2.Prompt)
	}
}

func TestDispatcherWatermarkNotAdvancedOnSendPromptFailure(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "se", "codex", PermissionWorkspaceWrite)

	room, err := h.store.CreateWorkroom(CreateWorkroomInput{
		ID:    "rm-wm",
		Title: "Watermark Safety",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "se", DisplayName: "SE"},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom: %v", err)
	}

	// Simulate CreateSession failure -> watermark must remain 0 and member enters error.
	h.rt.mu.Lock()
	h.rt.failNextCreate = &protocol.RPCError{Code: protocol.ErrInternal, Message: "cli spawn failed"}
	h.rt.mu.Unlock()

	msg, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"se"},
		BodyMD:     "Important task",
	})
	if err != nil {
		t.Fatalf("PostMessage: %v", err)
	}

	waitUntil(t, 2*time.Second, "member enters error and notifies owner", func() bool {
		mem, _ := h.store.GetWorkroomMember(room.ID, "se")
		return mem.Status == MemberStatusError && h.ownerNotifCount() > 0
	})
	mem, _ := h.store.GetWorkroomMember(room.ID, "se")
	if mem.LastReadMsgID != 0 {
		t.Fatalf("watermark must NOT advance on CreateSession failure; got %d (msg=%d)", mem.LastReadMsgID, msg.ID)
	}
	if h.ownerNotifCount() == 0 {
		t.Fatalf("expected Owner notification for solo member failure")
	}
}

func TestDispatcherSilentTurnNudgeFallbackAndExplicitIdle(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "lead", "codex", PermissionWorkspaceWrite)
	h.createCoworker(t, "dev", "codex", PermissionWorkspaceWrite)

	room, err := h.store.CreateWorkroom(CreateWorkroomInput{
		ID:             "rm-nudge",
		Title:          "Nudge Room",
		LeadCoworkerID: "lead",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "lead", DisplayName: "Lead"},
			{CoworkerID: "dev", DisplayName: "Dev"},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom: %v", err)
	}

	// Wake dev directly.
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"dev"},
		BodyMD:     "Implement feature X",
	}); err != nil {
		t.Fatalf("PostMessage: %v", err)
	}
	devCall1 := h.rt.WaitForCall(t, 2*time.Second)
	devKey := runtime.SessionKey{AgentType: "codex", SessionID: devCall1.SessionID}

	// Dev finishes silently without send/idle -> triggers 1-shot nudge on SAME session!
	h.rt.EmitTurnFinished(devKey, nil)
	nudgeCall := h.rt.WaitForCall(t, 2*time.Second)
	if nudgeCall.Kind != "send" || nudgeCall.SessionID != devCall1.SessionID || !strings.Contains(nudgeCall.Prompt, "[System Nudge]") {
		t.Fatalf("expected 1-shot nudge on same session, got %+v", nudgeCall)
	}

	// Dev finishes silently AGAIN with assistant text -> records fallback_reply addressed to Lead!
	h.rt.SetAssistantText(devKey, "Implemented feature X in foo.go")
	h.rt.EmitTurnFinished(devKey, nil)

	// Lead should wake up with the fallback_reply!
	leadCall := h.rt.WaitForCall(t, 2*time.Second)
	if !strings.Contains(leadCall.Prompt, "Implemented feature X in foo.go") {
		t.Fatalf("expected Lead to receive fallback_reply, got: %s", leadCall.Prompt)
	}
	msgs, _, _ := h.store.ListMessages(room.ID, 0, 0, 20)
	foundFallback := false
	for _, m := range msgs {
		if m.Kind == MessageKindFallbackReply && m.SenderID == "dev" && len(m.Recipients) == 1 && m.Recipients[0] == "lead" {
			foundFallback = true
		}
	}
	if !foundFallback {
		t.Fatalf("expected fallback_reply message addressed to lead in timeline: %+v", msgs)
	}

	// Lead marks explicit idle -> finishes turn with NO nudge and NO fallback_reply!
	leadKey := runtime.SessionKey{AgentType: "codex", SessionID: leadCall.SessionID}
	if err := h.mgr.MarkCoworkerIdle(room.ID, "lead"); err != nil {
		t.Fatalf("MarkCoworkerIdle: %v", err)
	}
	beforeCalls := h.rt.CallCount()
	h.rt.EmitTurnFinished(leadKey, nil)

	// Wait for Idle Room Watchdog to fire once for Lead (all members idle, empty inboxes).
	watchdogCall := h.rt.WaitForCall(t, 2*time.Second)
	if !strings.Contains(watchdogCall.Prompt, "[Idle Room Watchdog") {
		t.Fatalf("expected Idle Room Watchdog digest to wake Lead, got: %s", watchdogCall.Prompt)
	}
	if watchdogCall.SessionID != leadCall.SessionID {
		t.Fatalf("expected watchdog on Lead's session %s, got %s", leadCall.SessionID, watchdogCall.SessionID)
	}
	_ = beforeCalls

	// Lead marks explicit idle on watchdog turn -> watchdog MUST NOT fire a second time!
	_ = h.mgr.MarkCoworkerIdle(room.ID, "lead")
	callsBeforeSecondFinish := h.rt.CallCount()
	h.rt.EmitTurnFinished(leadKey, nil)
	time.Sleep(80 * time.Millisecond)
	if h.rt.CallCount() != callsBeforeSecondFinish {
		t.Fatalf("watchdog fired more than once without new messages! calls=%d want=%d", h.rt.CallCount(), callsBeforeSecondFinish)
	}
}

func TestDispatcherTwoLevelSoftEscalationAndHardFuseWithOwnerReset(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "lead", "codex", PermissionWorkspaceWrite)
	h.createCoworker(t, "dev", "codex", PermissionWorkspaceWrite)

	room, err := h.store.CreateWorkroom(CreateWorkroomInput{
		ID:                 "rm-fuse",
		Title:              "Fuse Room",
		LeadCoworkerID:     "lead",
		SoftEscalateTurns:  2,
		MaxAutonomousTurns: 4,
		Members: []protocol.WorkroomMember{
			{CoworkerID: "lead", DisplayName: "Lead"},
			{CoworkerID: "dev", DisplayName: "Dev"},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom: %v", err)
	}

	// Owner starts room (turns = 0).
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"lead"},
		BodyMD:     "Begin loop",
	}); err != nil {
		t.Fatalf("PostMessage: %v", err)
	}
	leadCall := h.rt.WaitForCall(t, 2*time.Second)
	leadKey := runtime.SessionKey{AgentType: "codex", SessionID: leadCall.SessionID}

	// Autonomous turn 1: lead -> dev.
	if _, err := h.mgr.SendFromCoworker(context.Background(), room.ID, "lead", []string{"dev"}, MessageKindMessage, "ping 1", 0); err != nil {
		t.Fatalf("send 1: %v", err)
	}
	devCall := h.rt.WaitForCall(t, 2*time.Second)
	devKey := runtime.SessionKey{AgentType: "codex", SessionID: devCall.SessionID}
	h.rt.EmitTurnFinished(leadKey, nil)
	waitUntil(t, 2*time.Second, "lead idle", func() bool {
		m, _ := h.store.GetWorkroomMember(room.ID, "lead")
		return m.Status == MemberStatusIdle
	})

	// Autonomous turn 2 (hits soft_escalate_turns=2): dev -> lead.
	if _, err := h.mgr.SendFromCoworker(context.Background(), room.ID, "dev", []string{"lead"}, MessageKindMessage, "pong 2", 0); err != nil {
		t.Fatalf("send 2: %v", err)
	}
	leadSoftCall := h.rt.WaitForCall(t, 2*time.Second) // lead wakes for pong 2 + soft escalation notice
	if !strings.Contains(leadSoftCall.Prompt, "Soft escalation check") {
		t.Fatalf("expected Lead to receive Soft escalation check on triggering turn 2, got:\n%s", leadSoftCall.Prompt)
	}
	h.rt.EmitTurnFinished(devKey, nil)
	waitUntil(t, 2*time.Second, "dev idle", func() bool {
		m, _ := h.store.GetWorkroomMember(room.ID, "dev")
		return m.Status == MemberStatusIdle
	})

	// Verify soft escalation notice posted and room still active!
	rAfterSoft, _ := h.store.GetWorkroom(room.ID)
	if rAfterSoft.Status != WorkroomStatusActive || rAfterSoft.AutonomousTurnsSinceOwner != 2 {
		t.Fatalf("expected active room at soft escalation turn 2, got status=%s turns=%d", rAfterSoft.Status, rAfterSoft.AutonomousTurnsSinceOwner)
	}
	msgs, _, _ := h.store.ListMessages(room.ID, 0, 0, 20)
	softFound := false
	for _, m := range msgs {
		if m.Kind == MessageKindSystemNotice && strings.Contains(m.BodyMD, "Soft escalation check") {
			softFound = true
		}
	}
	if !softFound {
		t.Fatalf("expected soft escalation system_notice in timeline")
	}

	// Autonomous turn 3: lead -> dev.
	if _, err := h.mgr.SendFromCoworker(context.Background(), room.ID, "lead", []string{"dev"}, MessageKindMessage, "ping 3", 0); err != nil {
		t.Fatalf("send 3: %v", err)
	}
	_ = h.rt.WaitForCall(t, 2*time.Second)
	h.rt.EmitTurnFinished(leadKey, nil)
	waitUntil(t, 2*time.Second, "lead idle after 3", func() bool {
		m, _ := h.store.GetWorkroomMember(room.ID, "lead")
		return m.Status == MemberStatusIdle
	})
	// Room must STILL be active with turns == 3 (no phantom increment from undelivered soft notice!).
	rAfter3, _ := h.store.GetWorkroom(room.ID)
	if rAfter3.Status != WorkroomStatusActive || rAfter3.AutonomousTurnsSinceOwner != 3 {
		t.Fatalf("expected active room with turns==3 after lead finishes turn 3, got status=%s turns=%d", rAfter3.Status, rAfter3.AutonomousTurnsSinceOwner)
	}

	// Autonomous turn 4 (hits max_autonomous_turns=4 -> HARD FUSE pauses room!).
	if _, err := h.mgr.SendFromCoworker(context.Background(), room.ID, "dev", []string{"lead"}, MessageKindMessage, "pong 4", 0); err != nil {
		t.Fatalf("send 4: %v", err)
	}
	waitUntil(t, 2*time.Second, "hard fuse pauses room and notifies owner", func() bool {
		r, _ := h.store.GetWorkroom(room.ID)
		return r.Status == WorkroomStatusPaused && r.PauseReason == PauseReasonHardFuse && r.NeedsOwnerAttention && h.ownerNotifCount() > 0
	})
	if h.ownerNotifCount() == 0 {
		t.Fatalf("expected Owner notification on hard fuse")
	}

	// Owner message resets counters & transitions paused room back to active!
	_, resumedRoom, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"lead"},
		BodyMD:     "Continue with approach B.",
	})
	if err != nil {
		t.Fatalf("Owner reset PostMessage: %v", err)
	}
	if resumedRoom.Status != WorkroomStatusActive || resumedRoom.PauseReason != PauseReasonNone || resumedRoom.AutonomousTurnsSinceOwner != 0 || resumedRoom.NeedsOwnerAttention {
		t.Fatalf("Owner message did not reset room state: %+v", resumedRoom)
	}
}

func TestDispatcherDeferredContextRefreshPreservesWatermark(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "se", "codex", PermissionWorkspaceWrite)

	room, err := h.store.CreateWorkroom(CreateWorkroomInput{
		ID:    "rm-refresh",
		Title: "Refresh Room",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "se", DisplayName: "SE"},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom: %v", err)
	}

	msg1, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"se"},
		BodyMD:     "Start long investigation",
	})
	if err != nil {
		t.Fatalf("PostMessage: %v", err)
	}
	call1 := h.rt.WaitForCall(t, 2*time.Second)
	oldKey := runtime.SessionKey{AgentType: "codex", SessionID: call1.SessionID}

	waitUntil(t, 2*time.Second, "watermark set to msg1", func() bool {
		m, _ := h.store.GetWorkroomMember(room.ID, "se")
		return m.LastReadMsgID == msg1.ID
	})

	// Mid-turn, coworker requests deferred refresh with handoff summary & continuation prompt.
	if err := h.mgr.RequestRefresh(context.Background(), room.ID, "se", "Root cause found in store.go", "Apply the fix and run tests"); err != nil {
		t.Fatalf("RequestRefresh: %v", err)
	}
	// Session must NOT be swapped while turn is still running!
	memBeforeFinish, _ := h.store.GetWorkroomMember(room.ID, "se")
	if memBeforeFinish.SessionID != call1.SessionID {
		t.Fatalf("refresh swapped session prematurely before turn finished")
	}

	// Finish turn -> old session archived, new session started with bootstrap + handoff + continuation, watermark preserved!
	h.rt.EmitTurnFinished(oldKey, nil)
	call2 := h.rt.WaitForCall(t, 2*time.Second)
	if call2.Kind != "create" || call2.SessionID == call1.SessionID {
		t.Fatalf("expected brand-new session after refresh, got %+v", call2)
	}
	if !strings.Contains(call2.Prompt, "# Hydra Workroom Session Bootstrap") ||
		!strings.Contains(call2.Prompt, "Root cause found in store.go") ||
		!strings.Contains(call2.Prompt, "Apply the fix and run tests") {
		t.Fatalf("new session prompt missing bootstrap/handoff/continuation: %s", call2.Prompt)
	}

	waitUntil(t, 2*time.Second, "new session recorded with preserved watermark", func() bool {
		m, _ := h.store.GetWorkroomMember(room.ID, "se")
		return m.SessionID == call2.SessionID && m.LastReadMsgID == msg1.ID && len(m.Sessions) == 2 && m.Sessions[0].EndedAt != 0
	})
}

func TestDispatcherReadOnlyFreezeAndPendingInteractionBridge(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "se", "codex", PermissionWorkspaceWrite)

	room, err := h.store.CreateWorkroom(CreateWorkroomInput{
		ID:    "rm-ro",
		Title: "ReadOnly & Interaction Room",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "se", DisplayName: "SE"},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom: %v", err)
	}

	// Freeze via readonly kill-switch.
	h.mgr.OnModeChange(config.ModeReadOnly)
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"se"},
		BodyMD:     "Should stay queued while readonly",
	}); err != nil {
		t.Fatalf("PostMessage while readonly: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if h.rt.CallCount() != 0 {
		t.Fatalf("expected 0 runtime calls while in readonly mode, got %d", h.rt.CallCount())
	}
	memRO, _ := h.store.GetWorkroomMember(room.ID, "se")
	if memRO.LastReadMsgID != 0 {
		t.Fatalf("expected watermark unchanged while frozen, got %d", memRO.LastReadMsgID)
	}

	// Returning to control mode drains queued delivery!
	h.mgr.OnModeChange(config.ModeControl)
	call := h.rt.WaitForCall(t, 2*time.Second)
	key := runtime.SessionKey{AgentType: "codex", SessionID: call.SessionID}

	// PendingInteraction bridge: marks member waiting_input, needs_owner_attention=true, notifies Owner.
	h.rt.EmitInteractionRequested(key, protocol.PendingInteraction{
		InteractionID: "int-1",
		AgentType:     "codex",
		SessionID:     call.SessionID,
		Kind:          "approval",
		Title:         "Run go test?",
	})
	waitUntil(t, 2*time.Second, "member waiting_input, room needs_owner_attention, and notifies owner", func() bool {
		m, _ := h.store.GetWorkroomMember(room.ID, "se")
		r, _ := h.store.GetWorkroom(room.ID)
		return m.Status == MemberStatusWaitingInput && r.NeedsOwnerAttention && h.ownerNotifCount() > 0
	})
	if h.ownerNotifCount() == 0 {
		t.Fatalf("expected Owner notification on PendingInteraction")
	}

	// Resolving interaction restores member to running.
	h.rt.EmitInteractionResolved(key, "int-1")
	waitUntil(t, 2*time.Second, "member restored to running", func() bool {
		m, _ := h.store.GetWorkroomMember(room.ID, "se")
		return m.Status == MemberStatusRunning
	})
}

func TestDispatcherRestartRehydrationAndAIDraft(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "coworkers.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()
	roster := NewRoster(tmp, st, nil)
	for _, id := range []string{"lead", "dead-worker"} {
		if _, err := roster.Create(protocol.CreateCoworkerRequest{
			ID:      id,
			Name:    id,
			Runtime: protocol.CoworkerRuntimeSpec{CLI: "codex"},
			SoulMD:  "# " + id,
		}); err != nil {
			t.Fatalf("roster.Create(%s): %v", id, err)
		}
	}

	room, err := st.CreateWorkroom(CreateWorkroomInput{
		ID:             "rm-rehydrate",
		Title:          "Restart Room",
		LeadCoworkerID: "lead",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "lead", DisplayName: "Lead", SessionAgentType: "codex", SessionID: "alive-sess", Status: MemberStatusIdle},
			{CoworkerID: "dead-worker", DisplayName: "Dead", SessionAgentType: "codex", SessionID: "dead-sess", Status: MemberStatusRunning},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom: %v", err)
	}

	rt := newMockRuntimeBridge()
	rt.liveSessions[runtime.SessionKey{AgentType: "codex", SessionID: "alive-sess"}] = true
	rt.autoFinishDraft = true
	rt.draftOutputText = "```json\n" + `{
		"id": "qa-engineer",
		"name": "QA Engineer",
		"title": "Test Automation Specialist",
		"avatar": "QA",
		"color": "#22c55e",
		"description": "Writes high-signal integration and regression tests.",
		"cli_permission": "workspace-write",
		"skills": ["testing", "go"],
		"soul_md": "# QA Engineer\nVerify every edge case."
	}` + "\n```"

	mgr, err := NewManager(ManagerConfig{
		GlobalDir: tmp,
		Store:     st,
		Roster:    roster,
		Runtime:   rt,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	if err := mgr.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Dead running member must be marked error and Lead notified!
	deadMem, _ := st.GetWorkroomMember(room.ID, "dead-worker")
	if deadMem.Status != MemberStatusError || !strings.Contains(deadMem.LastError, "restart") {
		t.Fatalf("expected dead-worker marked error after restart, got %+v", deadMem)
	}
	// Lead should receive system notice about dead-worker.
	leadNoticeCall := rt.WaitForCall(t, 2*time.Second)
	if leadNoticeCall.SessionID != "alive-sess" || !strings.Contains(leadNoticeCall.Prompt, "dead-worker") {
		t.Fatalf("expected reattached Lead session to receive failure notice, got %+v", leadNoticeCall)
	}

	// AI-Native Draft produces validated CoworkerDetail without persisting to disk.
	draft, err := mgr.AIDraftCoworker(context.Background(), protocol.AIDraftCoworkerRequest{
		Prompt: "Create a QA engineer focused on Go tests",
		CLI:    "codex",
		Model:  "o3",
	})
	if err != nil {
		t.Fatalf("AIDraftCoworker: %v", err)
	}
	if draft.Summary.ID != "qa-engineer" || draft.Summary.Permissions.CLIPermission != PermissionWorkspaceWrite || !strings.Contains(draft.SoulMD, "QA Engineer") {
		t.Fatalf("unexpected AI draft: %+v", draft)
	}
	if _, err := roster.Get("", "qa-engineer"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("AIDraftCoworker must NOT persist draft to disk; got err=%v", err)
	}
	// Draft session must remain recognized as an internal coworker session in memory and SQLite,
	// and internal workroom/draft paths must be recognized by IsInternalPath.
	draftCall := rt.WaitForCall(t, 2*time.Second)
	if !mgr.IsCoworkerSession("codex", draftCall.SessionID) {
		t.Fatalf("expected IsCoworkerSession(codex, %q) == true after draft finishes", draftCall.SessionID)
	}
	if known, err := mgr.Store().IsKnownSession("codex", draftCall.SessionID); err != nil || !known {
		t.Fatalf("expected store.IsKnownSession(codex, %q) == true, got (%v, %v)", draftCall.SessionID, known, err)
	}
	if !mgr.IsCoworkerSession("codex", "alive-sess") {
		t.Fatalf("expected active workroom session to be recognized by IsCoworkerSession")
	}
	if mgr.IsCoworkerSession("codex", "unrelated-human-sess") {
		t.Fatalf("expected unrelated human session to return false from IsCoworkerSession")
	}
	if !mgr.IsInternalPath(filepath.Join(tmp, "workrooms", "_drafts")) {
		t.Fatalf("expected _drafts dir to match IsInternalPath")
	}
	if !mgr.IsInternalPath(filepath.Join(tmp, "workrooms", "rm-abc", "scratch")) {
		t.Fatalf("expected workroom scratch dir to match IsInternalPath")
	}
	if !mgr.IsInternalPath(filepath.Join(tmp, "workroom-worktrees", "rm-abc", "m1")) {
		t.Fatalf("expected workroom worktree dir to match IsInternalPath")
	}
	if mgr.IsInternalPath(tmp) {
		t.Fatalf("expected globalDir parent itself not to match IsInternalPath")
	}

	// Async StartAIDraftCoworker returns immediately, auto-creates coworker on disk, deduplicates ID on conflict,
	// and supports cancel/dismiss lifecycle.
	job1, err := mgr.StartAIDraftCoworker(protocol.AIDraftCoworkerRequest{
		Prompt: "Create a QA engineer focused on Go tests",
		CLI:    "codex",
		Model:  "o3",
	})
	if err != nil {
		t.Fatalf("StartAIDraftCoworker #1: %v", err)
	}
	if job1.JobID == "" || job1.Status != "running" {
		t.Fatalf("expected running draft job, got %+v", job1)
	}
	_ = rt.WaitForCall(t, 2*time.Second)
	waitUntil(t, 2*time.Second, "qa-engineer auto-created on disk", func() bool {
		_, gErr := roster.Get("", "qa-engineer")
		return gErr == nil && len(mgr.ListDraftJobs()) == 0
	})

	// Second identical draft must auto-deduplicate to qa-engineer-2.
	job2, err := mgr.StartAIDraftCoworker(protocol.AIDraftCoworkerRequest{
		Prompt: "Create another QA engineer",
		CLI:    "codex",
	})
	if err != nil {
		t.Fatalf("StartAIDraftCoworker #2: %v", err)
	}
	_ = rt.WaitForCall(t, 2*time.Second)
	waitUntil(t, 2*time.Second, "qa-engineer-2 deduplicated on disk", func() bool {
		_, gErr := roster.Get("", "qa-engineer-2")
		return gErr == nil && len(mgr.ListDraftJobs()) == 0
	})
	if job2.JobID == job1.JobID {
		t.Fatalf("expected distinct job IDs, got %q", job2.JobID)
	}
}

func TestConcurrentAIDraftCoworkerUsesLastCompletedMarkdown(t *testing.T) {
	h := newTestHarness(t)

	// Start two concurrent background coworker generations (Professor + Danny).
	// Leave assistantText empty so GetSessionLiveState returns empty LiveSegments
	// (matching real runtime.Manager after handleTurnFinished clears activeTurn),
	// and provide output strictly via LastCompletedMarkdown.
	jobProf, err := h.mgr.StartAIDraftCoworker(protocol.AIDraftCoworkerRequest{
		Prompt: "Create Professor",
		CLI:    "agy",
	})
	if err != nil {
		t.Fatalf("StartAIDraftCoworker Professor: %v", err)
	}
	jobDanny, err := h.mgr.StartAIDraftCoworker(protocol.AIDraftCoworkerRequest{
		Prompt: "Create Danny",
		CLI:    "agy",
	})
	if err != nil {
		t.Fatalf("StartAIDraftCoworker Danny: %v", err)
	}

	c1 := h.rt.WaitForCall(t, 2*time.Second)
	c2 := h.rt.WaitForCall(t, 2*time.Second)

	activeJobs := h.mgr.ListDraftJobs()
	if len(activeJobs) != 2 {
		t.Fatalf("expected 2 concurrent running draft jobs (%s, %s), got %d: %+v", jobProf.JobID, jobDanny.JobID, len(activeJobs), activeJobs)
	}

	for _, call := range []recordedPromptCall{c1, c2} {
		var payload string
		if strings.Contains(call.Prompt, "Professor") {
			payload = `{"id":"professor","name":"Professor","title":"Paper Advisor","cli_permission":"workspace-write","skills":["writing"],"soul_md":"# Professor"}`
		} else {
			payload = `{"id":"danny","name":"Danny","title":"Lead Writer","cli_permission":"workspace-write","skills":["latex"],"soul_md":"# Danny"}`
		}
		key := runtime.SessionKey{AgentType: call.AgentType, SessionID: call.SessionID}
		h.rt.mu.Lock()
		h.rt.completedMarkdown[key] = payload
		h.rt.mu.Unlock()
		h.rt.EmitTurnFinished(key, nil)
	}

	waitUntil(t, 3*time.Second, "both professor and danny created concurrently", func() bool {
		_, e1 := h.roster.Get("", "professor")
		_, e2 := h.roster.Get("", "danny")
		return e1 == nil && e2 == nil && len(h.mgr.ListDraftJobs()) == 0
	})
}

func TestMailboxPaginationAndWatchdogWithPrecedingUnaddressedMessages(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "lead", "codex", PermissionWorkspaceWrite)
	h.createCoworker(t, "dev", "codex", PermissionWorkspaceWrite)
	h.createCoworker(t, "reviewer", "codex", PermissionWorkspaceWrite)

	room := h.createRoom(t, "Mailbox Room", "lead", []string{"lead", "dev", "reviewer"}, 40, 10, nil)

	// Repro A: Append unaddressed messages first, then an addressed message for reviewer.
	for i := 0; i < 3; i++ {
		if _, err := h.store.AppendMessage(protocol.WorkroomMessage{
			RoomID:     room.ID,
			SenderType: SenderTypeCoworker,
			SenderID:   "lead",
			Recipients: []string{"dev"},
			Kind:       MessageKindMessage,
			BodyMD:     fmt.Sprintf("chatter %d", i),
		}); err != nil {
			t.Fatalf("append chatter: %v", err)
		}
	}
	targetMsg, err := h.store.AppendMessage(protocol.WorkroomMessage{
		RoomID:     room.ID,
		SenderType: SenderTypeCoworker,
		SenderID:   "dev",
		Recipients: []string{"reviewer"},
		Kind:       MessageKindMessage,
		BodyMD:     "please review this PR",
	})
	if err != nil {
		t.Fatalf("append target: %v", err)
	}

	// unreadAddressedMessages with limit=1 must scan past the 3 unaddressed messages!
	unread1, err := h.mgr.unreadAddressedMessages(room, "reviewer", 1)
	if err != nil || len(unread1) != 1 || unread1[0].ID != targetMsg.ID {
		t.Fatalf("expected 1 addressed unread msg #%d, got %+v (err=%v)", targetMsg.ID, unread1, err)
	}

	// Watchdog must NOT fire while reviewer has an unread addressed message behind unaddressed chatter.
	h.mgr.maybeTriggerIdleWatchdog(room.ID)
	rtState, _ := h.store.GetWorkroomRuntimeState(room.ID)
	if rtState.WatchdogNudged {
		t.Fatalf("watchdog falsely triggered despite unread addressed message for reviewer")
	}

	// Repro B: Append > MaxMessagePageLimit (205) unaddressed messages, then 1 addressed message.
	if _, err := h.store.AdvanceMemberWatermark(room.ID, "reviewer", targetMsg.ID); err != nil {
		t.Fatalf("advance watermark: %v", err)
	}
	for i := 0; i < MaxMessagePageLimit+5; i++ {
		if _, err := h.store.AppendMessage(protocol.WorkroomMessage{
			RoomID:     room.ID,
			SenderType: SenderTypeCoworker,
			SenderID:   "lead",
			Recipients: []string{"dev"},
			Kind:       MessageKindMessage,
			BodyMD:     fmt.Sprintf("bulk chatter %d", i),
		}); err != nil {
			t.Fatalf("append bulk %d: %v", i, err)
		}
	}
	lateMsg, err := h.store.AppendMessage(protocol.WorkroomMessage{
		RoomID:     room.ID,
		SenderType: SenderTypeCoworker,
		SenderID:   "lead",
		Recipients: []string{"reviewer"},
		Kind:       MessageKindHandoff,
		BodyMD:     "late message after >200 unaddressed messages",
	})
	if err != nil {
		t.Fatalf("append late msg: %v", err)
	}

	inboxRes, err := h.mgr.InboxForCoworker(room.ID, "reviewer", false, 5)
	if err != nil {
		t.Fatalf("InboxForCoworker: %v", err)
	}
	if len(inboxRes.Messages) != 1 || inboxRes.Messages[0].ID != lateMsg.ID {
		t.Fatalf("expected late addressed message #%d without starvation, got %+v", lateMsg.ID, inboxRes.Messages)
	}
	if inboxRes.LastReadMsgID != lateMsg.ID {
		t.Fatalf("expected watermark advanced to #%d, got %d", lateMsg.ID, inboxRes.LastReadMsgID)
	}
}

func TestOwnerMessageDuringRunningTurnDoesNotChargeAutonomousFuse(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "lead", "codex", PermissionWorkspaceWrite)
	room := h.createRoom(t, "Owner Drain Room", "lead", []string{"lead"}, 4, 2, nil)

	// Start lead turn via Owner message.
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"lead"},
		BodyMD:     "First instruction",
	}); err != nil {
		t.Fatalf("PostMessage 1: %v", err)
	}
	call1 := h.rt.WaitForCall(t, 2*time.Second)
	leadKey := runtime.SessionKey{AgentType: "codex", SessionID: call1.SessionID}

	// Owner sends a second message while lead is still running.
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"lead"},
		BodyMD:     "Follow-up Owner instruction",
	}); err != nil {
		t.Fatalf("PostMessage 2: %v", err)
	}

	// Lead finishes turn 1 -> drains Owner follow-up message.
	if err := h.mgr.MarkCoworkerIdle(room.ID, "lead"); err != nil {
		t.Fatalf("MarkCoworkerIdle: %v", err)
	}
	h.rt.EmitTurnFinished(leadKey, nil)
	call2 := h.rt.WaitForCall(t, 2*time.Second)
	if !strings.Contains(call2.Prompt, "Follow-up Owner instruction") {
		t.Fatalf("expected drained Owner message in turn 2 prompt, got:\n%s", call2.Prompt)
	}

	r, _ := h.store.GetWorkroom(room.ID)
	if r.AutonomousTurnsSinceOwner != 0 {
		t.Fatalf("Owner message drained during running turn must NOT increment autonomous_turns_since_owner; got %d", r.AutonomousTurnsSinceOwner)
	}
}

func TestConcurrentHardFuseEmitsSingleNoticeAndNotification(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "lead", "codex", PermissionWorkspaceWrite)
	h.createCoworker(t, "dev", "codex", PermissionWorkspaceWrite)
	h.createCoworker(t, "reviewer", "codex", PermissionWorkspaceWrite)

	// max_autonomous_turns = 1 so @all from a coworker immediately crosses Hard Fuse concurrently.
	room := h.createRoom(t, "Concurrent Fuse Room", "lead", []string{"lead", "dev", "reviewer"}, 1, 10, nil)

	if _, err := h.store.AppendMessage(protocol.WorkroomMessage{
		RoomID:     room.ID,
		SenderType: SenderTypeCoworker,
		SenderID:   "lead",
		Recipients: []string{"@all"},
		Kind:       MessageKindMessage,
		BodyMD:     "Broadcast that hits hard fuse",
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	var wg sync.WaitGroup
	for _, target := range []string{"dev", "reviewer"} {
		wg.Add(1)
		go func(cid string) {
			defer wg.Done()
			h.mgr.scheduleDelivery(room.ID, cid, true)
		}(target)
	}
	wg.Wait()

	r, _ := h.store.GetWorkroom(room.ID)
	if r.Status != WorkroomStatusPaused || r.PauseReason != PauseReasonHardFuse {
		t.Fatalf("expected paused/hard_fuse, got status=%s reason=%s", r.Status, r.PauseReason)
	}
	if got := h.ownerNotifCount(); got != 1 {
		t.Fatalf("expected exactly 1 Owner notification on concurrent hard fuse, got %d", got)
	}
	msgs, _, _ := h.store.ListMessages(room.ID, 0, 0, 20)
	fuseNotices := 0
	for _, m := range msgs {
		if m.Kind == MessageKindSystemNotice && strings.Contains(m.BodyMD, "Autonomous hard fuse reached") {
			fuseNotices++
		}
	}
	if fuseNotices != 1 {
		t.Fatalf("expected exactly 1 Hard Fuse notice, got %d", fuseNotices)
	}
}

func TestEarlyTurnFinishedNotSaturatedByUnrelatedSessions(t *testing.T) {
	h := newTestHarness(t)
	h.rt.autoFinishDraft = true
	h.rt.syncFinishDraft = true
	h.rt.draftOutputText = `{"id":"sec-auditor","name":"Security Auditor","title":"Auditor","cli_permission":"default","soul_md":"# Security Auditor\nAudit code."}`

	// Emit >128 unrelated session completions and interactions while no CreateSession is in flight.
	for i := 0; i < 160; i++ {
		unrelated := runtime.SessionKey{AgentType: "codex", SessionID: fmt.Sprintf("human-%d", i)}
		h.rt.EmitTurnFinished(unrelated, nil)
		h.rt.EmitInteractionRequested(unrelated, protocol.PendingInteraction{InteractionID: fmt.Sprintf("int-%d", i)})
	}

	h.mgr.mu.Lock()
	earlyTurns := len(h.mgr.earlyTurnFinished)
	earlyInts := len(h.mgr.earlyInteractions)
	h.mgr.mu.Unlock()
	if earlyTurns != 0 || earlyInts != 0 {
		t.Fatalf("unrelated sessions must not populate early buffers; got turns=%d ints=%d", earlyTurns, earlyInts)
	}

	// Now run AIDraftCoworker with synchronous TurnFinished inside CreateSession -> must NOT hang!
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	draft, err := h.mgr.AIDraftCoworker(ctx, protocol.AIDraftCoworkerRequest{
		Prompt: "Create a security auditor",
		CLI:    "codex",
	})
	if err != nil {
		t.Fatalf("AIDraftCoworker failed after >128 unrelated completions: %v", err)
	}
	if draft.Summary.ID != "sec-auditor" {
		t.Fatalf("unexpected draft ID: %q", draft.Summary.ID)
	}
}

func TestAbortMemberSuppressesErrorEscalationAndAutoNudge(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "lead", "codex", PermissionWorkspaceWrite)
	h.createCoworker(t, "dev", "codex", PermissionWorkspaceWrite)
	room := h.createRoom(t, "Abort Room", "lead", []string{"lead", "dev"}, 40, 10, nil)

	// Case 1: AbortMember followed by EmitTurnFinished(key, error) -> no error status, no escalation.
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"dev"},
		BodyMD:     "Start task 1",
	}); err != nil {
		t.Fatalf("PostMessage 1: %v", err)
	}
	devCall1 := h.rt.WaitForCall(t, 2*time.Second)
	devKey := runtime.SessionKey{AgentType: "codex", SessionID: devCall1.SessionID}

	if _, err := h.mgr.AbortMember(context.Background(), room.ID, "dev"); err != nil {
		t.Fatalf("AbortMember 1: %v", err)
	}
	h.rt.EmitTurnFinished(devKey, errors.New("turn cancelled"))

	mem, _ := h.store.GetWorkroomMember(room.ID, "dev")
	if mem.Status != MemberStatusIdle || mem.ConsecutiveFailures != 0 {
		t.Fatalf("expected dev to remain idle with 0 failures after abort+err, got status=%s fails=%d", mem.Status, mem.ConsecutiveFailures)
	}
	if h.ownerNotifCount() != 0 {
		t.Fatalf("expected 0 owner notifications after abort, got %d", h.ownerNotifCount())
	}

	// Case 2: AbortMember followed by EmitTurnFinished(key, nil) with sentCount==0 -> no auto-nudge re-wake.
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"dev"},
		BodyMD:     "Start task 2",
	}); err != nil {
		t.Fatalf("PostMessage 2: %v", err)
	}
	_ = h.rt.WaitForCall(t, 2*time.Second)
	callsBeforeAbort := h.rt.CallCount()

	if _, err := h.mgr.AbortMember(context.Background(), room.ID, "dev"); err != nil {
		t.Fatalf("AbortMember 2: %v", err)
	}
	h.rt.EmitTurnFinished(devKey, nil)
	time.Sleep(50 * time.Millisecond)

	if h.rt.CallCount() != callsBeforeAbort {
		t.Fatalf("expected no auto-nudge re-wake after AbortMember, calls went %d -> %d", callsBeforeAbort, h.rt.CallCount())
	}
	mem2, _ := h.store.GetWorkroomMember(room.ID, "dev")
	if mem2.Status != MemberStatusIdle {
		t.Fatalf("expected dev idle after abort+nil, got %s", mem2.Status)
	}
}

func TestDeferredRefreshPreservesHandoffOnDelayedWakeup(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "lead", "codex", PermissionWorkspaceWrite)
	room := h.createRoom(t, "Delayed Refresh Room", "lead", []string{"lead"}, 40, 10, nil)

	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"lead"},
		BodyMD:     "Initial work",
	}); err != nil {
		t.Fatalf("PostMessage 1: %v", err)
	}
	call1 := h.rt.WaitForCall(t, 2*time.Second)
	key1 := runtime.SessionKey{AgentType: "codex", SessionID: call1.SessionID}

	// RequestRefresh with EMPTY continuePrompt and EMPTY inbox.
	if err := h.mgr.RequestRefresh(context.Background(), room.ID, "lead", "Handoff: finished parser, next is codegen", ""); err != nil {
		t.Fatalf("RequestRefresh: %v", err)
	}
	h.rt.EmitTurnFinished(key1, nil)
	waitUntil(t, 2*time.Second, "lead idle with cleared session_id", func() bool {
		m, _ := h.store.GetWorkroomMember(room.ID, "lead")
		return m.Status == MemberStatusIdle && m.SessionID == ""
	})
	if h.rt.CallCount() != 1 {
		t.Fatalf("expected no immediate wakeup when continuePrompt and inbox are empty; calls=%d", h.rt.CallCount())
	}

	// Later, a new Owner message wakes lead -> fresh session MUST include the preserved handoff summary!
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"lead"},
		BodyMD:     "Now start codegen.",
	}); err != nil {
		t.Fatalf("PostMessage 2: %v", err)
	}
	call2 := h.rt.WaitForCall(t, 2*time.Second)
	if call2.Kind != "create" || call2.SessionID == call1.SessionID {
		t.Fatalf("expected fresh session on delayed wakeup, got %+v", call2)
	}
	if !strings.Contains(call2.Prompt, "Handoff: finished parser, next is codegen") {
		t.Fatalf("delayed wakeup lost refresh handoff_summary! Prompt:\n%s", call2.Prompt)
	}

	// After bootstrap succeeds, pending_refresh_summary must be cleared.
	waitUntil(t, 2*time.Second, "pending_refresh_summary cleared", func() bool {
		rtSt, _ := h.store.GetMemberRuntimeState(room.ID, "lead")
		return rtSt.BootstrapSent && rtSt.PendingRefreshSummary == ""
	})
}

func TestEdgeCasesRehydrationSessionAgentTypeAndReadOnlyMemory(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "lead", "codex", PermissionWorkspaceWrite)
	h.createCoworker(t, "crashed-early", "codex", PermissionWorkspaceWrite)
	h.createCoworker(t, "finished-live", "codex", PermissionWorkspaceWrite)

	room := h.createRoom(t, "Edge Cases Room", "lead", []string{"lead", "crashed-early", "finished-live"}, 40, 10, nil)

	// 1. Set crashed-early to running with EMPTY SessionID (crash before RecordMemberSession).
	running := MemberStatusRunning
	if _, err := h.store.UpdateWorkroomMember(room.ID, "crashed-early", MemberPatch{Status: &running}); err != nil {
		t.Fatalf("set crashed-early running: %v", err)
	}
	// 2. Set finished-live to running with a live session whose live status is already "idle".
	if _, err := h.store.RecordMemberSession(room.ID, "finished-live", "codex", "live-done-sess", ""); err != nil {
		t.Fatalf("RecordMemberSession finished-live: %v", err)
	}
	if _, err := h.store.UpdateWorkroomMember(room.ID, "finished-live", MemberPatch{Status: &running}); err != nil {
		t.Fatalf("set finished-live running: %v", err)
	}
	finishedKey := runtime.SessionKey{AgentType: "codex", SessionID: "live-done-sess"}
	h.rt.mu.Lock()
	h.rt.liveSessions[finishedKey] = true
	h.rt.liveStatus[finishedKey] = "idle"
	h.rt.mu.Unlock()

	if err := h.mgr.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// crashed-early (empty SessionID) must be marked error and Lead notified!
	crashedMem, _ := h.store.GetWorkroomMember(room.ID, "crashed-early")
	if crashedMem.Status != MemberStatusError {
		t.Fatalf("expected crashed-early marked error on Start, got %s", crashedMem.Status)
	}
	leadNotifyCall := h.rt.WaitForCall(t, 2*time.Second)
	if !strings.Contains(leadNotifyCall.Prompt, "crashed-early") {
		t.Fatalf("expected Lead to receive failure notice for crashed-early, got %+v", leadNotifyCall)
	}
	// finished-live must be reconciled to idle (not stuck inFlight=true)!
	finishedMem, _ := h.store.GetWorkroomMember(room.ID, "finished-live")
	if finishedMem.Status != MemberStatusIdle {
		t.Fatalf("expected finished-live reconciled to idle on Start, got %s", finishedMem.Status)
	}

	// 3. SessionAgentType on resume: edit finished-live blueprint CLI to "agy", send message -> must still resume on "codex"!
	bootTrue := true
	_ = h.store.UpdateMemberRuntimeState(room.ID, "finished-live", &bootTrue, nil, nil)
	if _, err := h.roster.Update(protocol.UpdateCoworkerRequest{
		ID:      "finished-live",
		Runtime: &protocol.CoworkerRuntimeSpec{CLI: "agy"},
	}); err != nil {
		t.Fatalf("update blueprint CLI: %v", err)
	}
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"finished-live"},
		BodyMD:     "Resume existing codex session",
	}); err != nil {
		t.Fatalf("PostMessage to finished-live: %v", err)
	}
	resumeCall := h.rt.WaitForCall(t, 2*time.Second)
	if resumeCall.Kind != "send" || resumeCall.AgentType != "codex" || resumeCall.SessionID != "live-done-sess" {
		t.Fatalf("expected resume on SessionAgentType=codex, got %+v", resumeCall)
	}

	// 4. CoworkerMemory append must return ErrReadOnly in readonly mode (while show still works).
	h.mgr.OnModeChange(config.ModeReadOnly)
	if _, err := h.mgr.CoworkerMemory(room.ID, "lead", "append", "blocked note"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly on memory append in readonly mode, got %v", err)
	}
	if _, err := h.mgr.CoworkerMemory(room.ID, "lead", "show", ""); err != nil {
		t.Fatalf("expected memory show to succeed in readonly mode, got %v", err)
	}
}

func TestPausedAndCompletedWorkroomRetainAndHealTokenFileAcrossRestart(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "dev", "codex", PermissionWorkspaceWrite)

	pausedRoom := h.createRoom(t, "Paused Room", "", []string{"dev"}, 40, 10, nil)
	completedRoom := h.createRoom(t, "Completed Room", "", []string{"dev"}, 40, 10, nil)
	archivedRoom := h.createRoom(t, "Archived Room", "", []string{"dev"}, 40, 10, nil)

	bootstrapAndFinish := func(roomID string) runtime.SessionKey {
		t.Helper()
		if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
			RoomID:     roomID,
			SenderType: SenderTypeOwner,
			SenderID:   "owner",
			Recipients: []string{"dev"},
			BodyMD:     "Bootstrap turn",
		}); err != nil {
			t.Fatalf("PostMessage(%s): %v", roomID, err)
		}
		call := h.rt.WaitForCall(t, 2*time.Second)
		key := runtime.SessionKey{AgentType: "codex", SessionID: call.SessionID}
		_ = h.mgr.MarkCoworkerIdle(roomID, "dev")
		h.rt.EmitTurnFinished(key, nil)
		waitUntil(t, 2*time.Second, "dev idle "+roomID, func() bool {
			m, _ := h.store.GetWorkroomMember(roomID, "dev")
			rtSt, _ := h.store.GetMemberRuntimeState(roomID, "dev")
			return m.Status == MemberStatusIdle && m.SessionID == call.SessionID && rtSt.BootstrapSent
		})
		return key
	}

	_ = bootstrapAndFinish(pausedRoom.ID)
	_ = bootstrapAndFinish(completedRoom.ID)
	_ = bootstrapAndFinish(archivedRoom.ID)

	// Transition rooms to paused, completed, and archived.
	pausedStatus := WorkroomStatusPaused
	if _, err := h.store.UpdateWorkroom(pausedRoom.ID, WorkroomPatch{Status: &pausedStatus}); err != nil {
		t.Fatalf("pause room: %v", err)
	}
	completedStatus := WorkroomStatusCompleted
	if _, err := h.store.UpdateWorkroom(completedRoom.ID, WorkroomPatch{Status: &completedStatus}); err != nil {
		t.Fatalf("complete room: %v", err)
	}
	archivedStatus := WorkroomStatusArchived
	if _, err := h.store.UpdateWorkroom(archivedRoom.ID, WorkroomPatch{Status: &archivedStatus}); err != nil {
		t.Fatalf("archive room: %v", err)
	}

	// Simulate daemon restart via Manager.Start().
	if err := h.mgr.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	assertTokenFile := func(roomID string) {
		t.Helper()
		tokPath := filepath.Join(h.mgr.roomTokenDir(), roomID+".tok")
		info, err := os.Lstat(tokPath)
		if err != nil {
			t.Fatalf("expected token file for room %s at %s: %v", roomID, tokPath, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 permissions for %s, got %o", tokPath, info.Mode().Perm())
		}
		raw, err := os.ReadFile(tokPath)
		if err != nil {
			t.Fatalf("read token file %s: %v", tokPath, err)
		}
		wantTok, err := h.store.GetWorkroomToken(roomID)
		if err != nil {
			t.Fatalf("GetWorkroomToken(%s): %v", roomID, err)
		}
		if strings.TrimSpace(string(raw)) != wantTok {
			t.Fatalf("token file content mismatch for %s", roomID)
		}
	}

	// Paused and completed rooms MUST retain their 0600 token files across Start();
	// archived rooms MUST have their token files cleaned up.
	assertTokenFile(pausedRoom.ID)
	assertTokenFile(completedRoom.ID)
	archivedTokPath := filepath.Join(h.mgr.roomTokenDir(), archivedRoom.ID+".tok")
	if _, err := os.Lstat(archivedTokPath); !os.IsNotExist(err) {
		t.Fatalf("expected archived room token file to be removed, got err=%v", err)
	}

	// Manually delete completedRoom's token file to verify deliverTurn self-heals even when needsBootstrap == false.
	completedTokPath := filepath.Join(h.mgr.roomTokenDir(), completedRoom.ID+".tok")
	if err := os.Remove(completedTokPath); err != nil {
		t.Fatalf("remove completedRoom token file: %v", err)
	}

	// Resume both paused and completed rooms via Owner messages to already-bootstrapped members.
	for _, roomID := range []string{pausedRoom.ID, completedRoom.ID} {
		if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
			RoomID:     roomID,
			SenderType: SenderTypeOwner,
			SenderID:   "owner",
			Recipients: []string{"dev"},
			BodyMD:     "Resume after restart",
		}); err != nil {
			t.Fatalf("resume PostMessage(%s): %v", roomID, err)
		}
		call := h.rt.WaitForCall(t, 2*time.Second)
		if call.Kind != "send" {
			t.Fatalf("expected resumed room %s to use SendPrompt (needsBootstrap=false), got %s", roomID, call.Kind)
		}
		assertTokenFile(roomID)
	}
}

func TestStartRehydrationConcurrentTurnFinishedDoesNotWedgeInFlight(t *testing.T) {
	t.Run("turn finishes while GetSessionLiveState returns running", func(t *testing.T) {
		h := newTestHarness(t)
		h.createCoworker(t, "dev", "codex", PermissionWorkspaceWrite)
		room := h.createRoom(t, "Race Running Room", "", []string{"dev"}, 40, 10, nil)

		if _, err := h.store.RecordMemberSession(room.ID, "dev", "codex", "live-race-1", ""); err != nil {
			t.Fatalf("RecordMemberSession: %v", err)
		}
		running := MemberStatusRunning
		if _, err := h.store.UpdateWorkroomMember(room.ID, "dev", MemberPatch{Status: &running}); err != nil {
			t.Fatalf("set running: %v", err)
		}
		bootTrue := true
		_ = h.store.UpdateMemberRuntimeState(room.ID, "dev", &bootTrue, nil, nil)

		key := runtime.SessionKey{AgentType: "codex", SessionID: "live-race-1"}
		h.rt.mu.Lock()
		h.rt.liveSessions[key] = true
		h.rt.liveStatus[key] = "running"
		h.rt.onGetSessionLiveState = func(k runtime.SessionKey) {
			if k == key {
				// Simulate turn completing concurrently during GetSessionLiveState before Start() resumes.
				_ = h.mgr.MarkCoworkerIdle(room.ID, "dev")
				h.rt.EmitTurnFinished(k, nil)
			}
		}
		h.rt.mu.Unlock()

		if err := h.mgr.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}

		// dev must be idle in DB and st.inFlight MUST be false (not wedged back to true!).
		mem, _ := h.store.GetWorkroomMember(room.ID, "dev")
		if mem.Status != MemberStatusIdle {
			t.Fatalf("expected dev idle after concurrent TurnFinished, got %s", mem.Status)
		}
		h.mgr.mu.Lock()
		st := h.mgr.members[memberKey{roomID: room.ID, coworkerID: "dev"}]
		inFlight := st != nil && st.inFlight
		h.mgr.mu.Unlock()
		if inFlight {
			t.Fatal("st.inFlight was wedged to true by Start() after concurrent TurnFinished")
		}

		// Verify future delivery is NOT blocked.
		if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
			RoomID:     room.ID,
			SenderType: SenderTypeOwner,
			SenderID:   "owner",
			Recipients: []string{"dev"},
			BodyMD:     "Are you unwedged?",
		}); err != nil {
			t.Fatalf("PostMessage: %v", err)
		}
		call := h.rt.WaitForCall(t, 2*time.Second)
		if call.Kind != "send" || call.SessionID != "live-race-1" {
			t.Fatalf("expected SendPrompt to live-race-1, got %+v", call)
		}
	})

	t.Run("turn finishes while GetSessionLiveState returns idle", func(t *testing.T) {
		h := newTestHarness(t)
		h.createCoworker(t, "dev", "codex", PermissionWorkspaceWrite)
		room := h.createRoom(t, "Race Idle Room", "", []string{"dev"}, 40, 10, nil)

		if _, err := h.store.RecordMemberSession(room.ID, "dev", "codex", "live-race-2", ""); err != nil {
			t.Fatalf("RecordMemberSession: %v", err)
		}
		running := MemberStatusRunning
		if _, err := h.store.UpdateWorkroomMember(room.ID, "dev", MemberPatch{Status: &running}); err != nil {
			t.Fatalf("set running: %v", err)
		}
		bootTrue := true
		_ = h.store.UpdateMemberRuntimeState(room.ID, "dev", &bootTrue, nil, nil)

		// Queue an unread message so handleTurnFinished drains it once.
		if _, err := h.store.AppendMessage(protocol.WorkroomMessage{
			RoomID:     room.ID,
			SenderType: SenderTypeOwner,
			SenderID:   "owner",
			Recipients: []string{"dev"},
			Kind:       MessageKindMessage,
			BodyMD:     "Queued during restart",
		}); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}

		key := runtime.SessionKey{AgentType: "codex", SessionID: "live-race-2"}
		h.rt.mu.Lock()
		h.rt.liveSessions[key] = true
		h.rt.liveStatus[key] = "idle"
		h.rt.onGetSessionLiveState = func(k runtime.SessionKey) {
			if k == key {
				_ = h.mgr.MarkCoworkerIdle(room.ID, "dev")
				h.rt.EmitTurnFinished(k, nil)
			}
		}
		h.rt.mu.Unlock()

		if err := h.mgr.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}

		call := h.rt.WaitForCall(t, 2*time.Second)
		if call.Kind != "send" || call.SessionID != "live-race-2" {
			t.Fatalf("expected single drained SendPrompt, got %+v", call)
		}
		time.Sleep(60 * time.Millisecond)
		if h.rt.CallCount() != 1 {
			t.Fatalf("expected exactly 1 drained delivery, got %d", h.rt.CallCount())
		}
	})
}

func TestSendPromptSynchronousTurnFinishedNoDuplicateDelivery(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "dev", "codex", PermissionWorkspaceWrite)
	room := h.createRoom(t, "Sync SendPrompt Room", "", []string{"dev"}, 40, 10, nil)

	// 1. Initial bootstrap turn so dev has an active persistent session.
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"dev"},
		BodyMD:     "Initial bootstrap",
	}); err != nil {
		t.Fatalf("PostMessage 1: %v", err)
	}
	call1 := h.rt.WaitForCall(t, 2*time.Second)
	key := runtime.SessionKey{AgentType: "codex", SessionID: call1.SessionID}
	_ = h.mgr.MarkCoworkerIdle(room.ID, "dev")
	h.rt.EmitTurnFinished(key, nil)
	waitUntil(t, 2*time.Second, "dev idle after bootstrap", func() bool {
		m, _ := h.store.GetWorkroomMember(room.ID, "dev")
		return m.Status == MemberStatusIdle
	})

	// 2. Configure SendPrompt to fire EmitTurnFinished synchronously BEFORE returning.
	h.rt.mu.Lock()
	h.rt.onSendPrompt = func(k runtime.SessionKey) {
		if k == key {
			_ = h.mgr.MarkCoworkerIdle(room.ID, "dev")
			h.rt.EmitTurnFinished(k, nil)
		}
	}
	h.rt.mu.Unlock()

	msg2, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"dev"},
		BodyMD:     "Fast synchronous completion message",
	})
	if err != nil {
		t.Fatalf("PostMessage 2: %v", err)
	}

	call2 := h.rt.WaitForCall(t, 2*time.Second)
	if call2.Kind != "send" || call2.SessionID != call1.SessionID {
		t.Fatalf("expected SendPrompt on existing session, got %+v", call2)
	}

	waitUntil(t, 2*time.Second, "dev idle with updated watermark", func() bool {
		m, _ := h.store.GetWorkroomMember(room.ID, "dev")
		return m.Status == MemberStatusIdle && m.LastReadMsgID == msg2.ID
	})

	// Wait briefly to confirm no duplicate delivery was scheduled.
	time.Sleep(80 * time.Millisecond)
	if h.rt.CallCount() != 2 {
		t.Fatalf("expected exactly 2 total runtime calls (1 create + 1 send), got %d (duplicate delivery!)", h.rt.CallCount())
	}
}

func TestBuildRuntimePatchReadOnlyStripsAutoAgentMode(t *testing.T) {
	h := newTestHarness(t)

	autoDetail := protocol.CoworkerDetail{
		Summary: protocol.CoworkerSummary{
			ID: "ro-auto",
			Runtime: protocol.CoworkerRuntimeSpec{
				CLI:       "agy",
				AgentMode: "auto",
			},
			Permissions: protocol.CoworkerPermissionsSpec{
				CLIPermission: PermissionFullAccess,
			},
		},
	}
	patch := h.mgr.buildRuntimePatch(autoDetail, "agy", true, nil)
	if patch.PermissionMode == nil || *patch.PermissionMode != "read-only" {
		t.Fatalf("expected PermissionMode=read-only, got %v", patch.PermissionMode)
	}
	if patch.AutoApproveTools || patch.ToolApprovalMode != runtime.ToolApprovalNone {
		t.Fatalf("expected read-only patch to disable auto-approve, got auto=%v mode=%s", patch.AutoApproveTools, patch.ToolApprovalMode)
	}
	if patch.AgentMode != nil {
		t.Fatalf("expected read-only patch to strip AgentMode=auto, got %q", *patch.AgentMode)
	}

	planDetail := autoDetail
	planDetail.Summary.Runtime.AgentMode = "plan"
	planPatch := h.mgr.buildRuntimePatch(planDetail, "agy", true, nil)
	if planPatch.AgentMode == nil || *planPatch.AgentMode != "plan" {
		t.Fatalf("expected non-auto AgentMode=plan to be preserved in read-only patch, got %v", planPatch.AgentMode)
	}
}

func TestNormalizeAndValidateRecipientsSupportsAtLead(t *testing.T) {
	roomWithLead := protocol.WorkroomSummary{
		ID:             "rm-lead",
		LeadCoworkerID: "professor",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "professor"},
			{CoworkerID: "danny"},
		},
	}
	got, err := normalizeAndValidateRecipients(roomWithLead, SenderTypeCoworker, "danny", []string{"@lead", "professor"})
	if err != nil {
		t.Fatalf("expected @lead to resolve to professor, got err: %v", err)
	}
	if len(got) != 1 || got[0] != "professor" {
		t.Fatalf("expected deduplicated [professor], got %v", got)
	}

	roomNoLead := protocol.WorkroomSummary{
		ID:      "rm-nolead",
		Members: []protocol.WorkroomMember{{CoworkerID: "danny"}},
	}
	if _, err := normalizeAndValidateRecipients(roomNoLead, SenderTypeCoworker, "danny", []string{"@lead"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput when @lead used without Room Lead, got %v", err)
	}
}

func TestAbortMemberDrainsQueuedUnreadAndResetsWedgedSession(t *testing.T) {
	h := newTestHarness(t)
	h.mgr.abortSettleTimeout = 80 * time.Millisecond
	h.createCoworker(t, "professor", "agy", PermissionWorkspaceWrite)
	h.createCoworker(t, "danny", "agy", PermissionWorkspaceWrite)
	room := h.createRoom(t, "Hung Lead Room", "professor", []string{"professor", "danny"}, 40, 10, nil)

	// 1. Wake professor on message #1.
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"professor"},
		BodyMD:     "Kick off audit",
	}); err != nil {
		t.Fatalf("PostMessage 1: %v", err)
	}
	call1 := h.rt.WaitForCall(t, 2*time.Second)
	oldKey := runtime.SessionKey{AgentType: "agy", SessionID: call1.SessionID}

	// Simulate wedged ACP session that ignores session/cancel!
	h.rt.mu.Lock()
	h.rt.hangOnCancel[oldKey] = true
	h.rt.mu.Unlock()

	// 2. While professor is stuck running, danny submits handoff (#2) and owner sends follow-up (#3).
	if _, err := h.mgr.SendFromCoworker(context.Background(), room.ID, "danny", []string{"@lead"}, MessageKindHandoff, "Danny handoff report", 0); err != nil {
		t.Fatalf("SendFromCoworker(@lead): %v", err)
	}
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"professor"},
		BodyMD:     "Professor please read Danny's report",
	}); err != nil {
		t.Fatalf("PostMessage 3: %v", err)
	}

	// Verify UnreadCount reflects the 2 queued messages before abort.
	snap, err := h.store.GetWorkroom(room.ID)
	if err != nil {
		t.Fatalf("GetWorkroom: %v", err)
	}
	var profSnap protocol.WorkroomMember
	for _, m := range snap.Members {
		if m.CoworkerID == "professor" {
			profSnap = m
		}
	}
	if profSnap.UnreadCount != 2 {
		t.Fatalf("expected professor UnreadCount=2 while running, got %d", profSnap.UnreadCount)
	}

	// 3. Owner calls AbortMember: wedged session must be closed & archived, then queued unread
	//    messages (#2 and #3) must be automatically drained into a brand-new clean session!
	if _, err := h.mgr.AbortMember(context.Background(), room.ID, "professor"); err != nil {
		t.Fatalf("AbortMember: %v", err)
	}

	call2 := h.rt.WaitForCall(t, 2*time.Second)
	if call2.Kind != "create" || call2.SessionID == call1.SessionID {
		t.Fatalf("expected wedged session to reset into a fresh CreateSession, got kind=%s sess=%s (old=%s)", call2.Kind, call2.SessionID, call1.SessionID)
	}
	if !strings.Contains(call2.Prompt, "Danny handoff report") || !strings.Contains(call2.Prompt, "Professor please read Danny's report") {
		t.Fatalf("expected drained unread messages in fresh turn prompt, got:\n%s", call2.Prompt)
	}

	h.rt.mu.Lock()
	closedOld := false
	for _, k := range h.rt.closed {
		if k == oldKey {
			closedOld = true
			break
		}
	}
	h.rt.mu.Unlock()
	if !closedOld {
		t.Fatalf("expected wedged session %+v to be closed on AbortMember", oldKey)
	}
}

func TestTurnStallWatchdogRecoversHungTurnAndEscalates(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(filepath.Join(dir, "coworkers.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	roster := NewRoster(dir, st, nil)
	rt := newMockRuntimeBridge()

	var notifMu sync.Mutex
	var notifs []string
	mgr, err := NewManager(ManagerConfig{
		MachineID:             "m-stall",
		GlobalDir:             dir,
		SockPath:              filepath.Join(dir, "coworker.sock"),
		Store:                 st,
		Roster:                roster,
		Runtime:               rt,
		TurnStallTimeout:      120 * time.Millisecond,
		TurnStallPollInterval: 25 * time.Millisecond,
		OnNotifyOwner: func(roomID, title, body string) {
			notifMu.Lock()
			notifs = append(notifs, title+": "+body)
			notifMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := mgr.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { mgr.Shutdown() })

	if _, err := roster.Create(protocol.CreateCoworkerRequest{
		ID:          "professor",
		Name:        "Professor",
		Runtime:     protocol.CoworkerRuntimeSpec{CLI: "agy"},
		Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: PermissionWorkspaceWrite},
		SoulMD:      "# Professor",
	}); err != nil {
		t.Fatalf("Create coworker: %v", err)
	}
	room, err := st.CreateWorkroom(CreateWorkroomInput{
		Title:          "Stall Watchdog Room",
		LeadCoworkerID: "professor",
		Members:        []protocol.WorkroomMember{{CoworkerID: "professor", DisplayName: "Professor", Status: MemberStatusIdle}},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom: %v", err)
	}

	if _, _, err := mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"professor"},
		BodyMD:     "Run command that hangs forever",
	}); err != nil {
		t.Fatalf("PostMessage: %v", err)
	}
	call1 := rt.WaitForCall(t, 2*time.Second)
	oldKey := runtime.SessionKey{AgentType: "agy", SessionID: call1.SessionID}

	// Set LastActivityAt in the past so stall watchdog fires deterministically.
	rt.mu.Lock()
	ov := rt.overlays[oldKey]
	ov.LastActivityAt = time.Now().Add(-10 * time.Second).Unix()
	rt.overlays[oldKey] = ov
	rt.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mem, _ := st.GetWorkroomMember(room.ID, "professor")
		if mem.Status == MemberStatusError {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mem, err := st.GetWorkroomMember(room.ID, "professor")
	if err != nil {
		t.Fatalf("GetWorkroomMember: %v", err)
	}
	if mem.Status != MemberStatusError {
		t.Fatalf("expected stalled member to transition to error, got %s", mem.Status)
	}
	if !strings.Contains(mem.LastError, "timed out") {
		t.Fatalf("expected stall timeout error message, got %q", mem.LastError)
	}
	if mem.SessionID != "" {
		t.Fatalf("expected wedged session to be archived/cleared, still had session_id=%q", mem.SessionID)
	}

	updatedRoom, _ := st.GetWorkroom(room.ID)
	if !updatedRoom.NeedsOwnerAttention {
		t.Fatalf("expected room.NeedsOwnerAttention=true after Lead stall timeout")
	}
	notifMu.Lock()
	notifCount := len(notifs)
	notifMu.Unlock()
	if notifCount == 0 {
		t.Fatalf("expected Owner notification on turn stall timeout")
	}
}

func TestStartAIDraftCoworkerFailureRetainsFailedJob(t *testing.T) {
	h := newTestHarness(t)
	h.rt.mu.Lock()
	h.rt.autoFinishDraft = true
	h.rt.draftOutputText = "NOT_VALID_JSON_AT_ALL"
	h.rt.mu.Unlock()

	job, err := h.mgr.StartAIDraftCoworker(protocol.AIDraftCoworkerRequest{
		Prompt: "Generate invalid draft",
		CLI:    "agy",
	})
	if err != nil {
		t.Fatalf("StartAIDraftCoworker: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var failed *protocol.CoworkerDraftJob
	for time.Now().Before(deadline) {
		for _, j := range h.mgr.ListDraftJobs() {
			if j.JobID == job.JobID && j.Status == "failed" {
				cp := j
				failed = &cp
				break
			}
		}
		if failed != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if failed == nil {
		t.Fatalf("expected failed draft job to be retained (not misclassified as cancelled), got jobs=%+v", h.mgr.ListDraftJobs())
	}
	if !strings.Contains(failed.Error, "parse AI draft JSON") {
		t.Fatalf("expected JSON parse error on failed draft job, got %q", failed.Error)
	}
}

func TestPostMessageReturnsFreshRunningMemberStatus(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "professor", "agy", PermissionWorkspaceWrite)
	room := h.createRoom(t, "Fresh Snapshot Room", "professor", []string{"professor"}, 40, 10, nil)

	_, returnedRoom, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"professor"},
		BodyMD:     "Start immediately",
	})
	if err != nil {
		t.Fatalf("PostMessage: %v", err)
	}
	if len(returnedRoom.Members) != 1 || returnedRoom.Members[0].Status != MemberStatusRunning {
		t.Fatalf("expected PostMessage to return fresh member status=running (not stale idle), got %+v", returnedRoom.Members)
	}
	_ = h.rt.WaitForCall(t, 2*time.Second)
}
