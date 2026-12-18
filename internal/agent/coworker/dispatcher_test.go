package coworker

import (
	"context"
	"errors"
	"fmt"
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
	Patch       runtime.ConfigPatch
}

type mockRuntimeBridge struct {
	mu                   sync.Mutex
	nextSeq              int
	calls                []recordedPromptCall
	closed               []runtime.SessionKey
	liveSessions         map[runtime.SessionKey]bool
	pendingInteractions  map[runtime.SessionKey][]protocol.PendingInteraction
	assistantText        map[runtime.SessionKey]string
	failNextCreate       *protocol.RPCError
	failNextSend         *protocol.RPCError
	autoFinishDraft      bool
	draftOutputText      string
	turnListeners        []func(key runtime.SessionKey, err error)
	interactionListeners []func(key runtime.SessionKey, item protocol.PendingInteraction)
	resolvedListeners    []func(key runtime.SessionKey, interactionID string)
	callNotify           chan recordedPromptCall
}

func newMockRuntimeBridge() *mockRuntimeBridge {
	return &mockRuntimeBridge{
		liveSessions:        make(map[runtime.SessionKey]bool),
		pendingInteractions: make(map[runtime.SessionKey][]protocol.PendingInteraction),
		assistantText:       make(map[runtime.SessionKey]string),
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
	call := recordedPromptCall{
		Kind:        "create",
		AgentType:   agentType,
		SessionID:   sessID,
		ProjectPath: projectPath,
		Prompt:      input.Text,
		Patch:       patch,
	}
	m.calls = append(m.calls, call)
	autoDraft := m.autoFinishDraft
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
		go func() {
			time.Sleep(10 * time.Millisecond)
			m.EmitTurnFinished(key, nil)
		}()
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
		Patch:       patch,
	}
	m.calls = append(m.calls, call)
	m.mu.Unlock()

	select {
	case m.callNotify <- call:
	default:
	}
	return nil
}

func (m *mockRuntimeBridge) CancelTurn(ctx context.Context, agentType, sessionID string) *protocol.RPCError {
	return nil
}

func (m *mockRuntimeBridge) CloseSession(ctx context.Context, agentType, sessionID string) {
	m.mu.Lock()
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	delete(m.liveSessions, key)
	m.closed = append(m.closed, key)
	m.mu.Unlock()
}

func (m *mockRuntimeBridge) HasLiveSession(agentType, sessionID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.liveSessions[runtime.SessionKey{AgentType: agentType, SessionID: sessionID}]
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
	text := m.assistantText[runtime.SessionKey{AgentType: agentType, SessionID: sessionID}]
	m.mu.Unlock()
	var segs []protocol.LiveSegment
	if text != "" {
		segs = []protocol.LiveSegment{{SegmentID: "seg-1", Status: "sealed", Markdown: text}}
	}
	return &protocol.SessionLiveState{
		AgentType:    agentType,
		SessionID:    sessionID,
		LiveSegments: segs,
	}, nil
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
	envJoined := strings.Join(call1.Patch.ExtraEnv, "\n")
	for _, k := range []string{"HYDRA_WORKROOM_ID=" + room.ID, "HYDRA_COWORKER_ID=lead", "HYDRA_ROOM_TOKEN=", "HYDRA_COWORKER_SOCK="} {
		if !strings.Contains(envJoined, k) {
			t.Fatalf("missing env %q in %v", k, call1.Patch.ExtraEnv)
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

	waitUntil(t, 2*time.Second, "member enters error", func() bool {
		mem, _ := h.store.GetWorkroomMember(room.ID, "se")
		return mem.Status == MemberStatusError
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
	_ = h.rt.WaitForCall(t, 2*time.Second) // lead wakes for pong 2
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

	// Autonomous turn 4 (hits max_autonomous_turns=4 -> HARD FUSE pauses room!).
	if _, err := h.mgr.SendFromCoworker(context.Background(), room.ID, "dev", []string{"lead"}, MessageKindMessage, "pong 4", 0); err != nil {
		t.Fatalf("send 4: %v", err)
	}
	waitUntil(t, 2*time.Second, "hard fuse pauses room", func() bool {
		r, _ := h.store.GetWorkroom(room.ID)
		return r.Status == WorkroomStatusPaused && r.PauseReason == PauseReasonHardFuse && r.NeedsOwnerAttention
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
	waitUntil(t, 2*time.Second, "member waiting_input and room needs_owner_attention", func() bool {
		m, _ := h.store.GetWorkroomMember(room.ID, "se")
		r, _ := h.store.GetWorkroom(room.ID)
		return m.Status == MemberStatusWaitingInput && r.NeedsOwnerAttention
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
}
