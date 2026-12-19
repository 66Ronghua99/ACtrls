package coworker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// RuntimeBridge abstracts internal/agent/runtime.Manager for clean wiring and unit testing.
type RuntimeBridge interface {
	CreateSession(ctx context.Context, agentType, projectPath string, input runtime.PromptInput, patch runtime.ConfigPatch) (string, *protocol.SessionConfigState, *protocol.RPCError)
	SendPrompt(ctx context.Context, agentType, sessionID, projectPath string, input runtime.PromptInput, patch runtime.ConfigPatch) *protocol.RPCError
	CancelTurn(ctx context.Context, agentType, sessionID string) *protocol.RPCError
	CloseSession(ctx context.Context, agentType, sessionID string)
	HasLiveSession(agentType, sessionID string) bool
	PendingInteractions(agentType, sessionID string) []protocol.PendingInteraction
	GetSessionLiveState(ctx context.Context, agentType, sessionID, projectPath string, openIfInactive bool) (*protocol.SessionLiveState, *protocol.RPCError)
	LastCompletedMarkdown(agentType, sessionID string) string
	AddTurnFinishedListener(fn func(key runtime.SessionKey, err error))
	AddInteractionRequestedListener(fn func(key runtime.SessionKey, item protocol.PendingInteraction))
	AddInteractionResolvedListener(fn func(key runtime.SessionKey, interactionID string))
}

// Compile-time check that *runtime.Manager implements RuntimeBridge.
var _ RuntimeBridge = (*runtime.Manager)(nil)

// ManagerConfig configures the Coworker Workroom orchestrator.
type ManagerConfig struct {
	MachineID     string
	GlobalDir     string
	SockPath      string
	Store         *Store
	Roster        *Roster
	Runtime       RuntimeBridge
	Guard         *guard.Guard
	OnEvent       func(eventType string, payload any)
	OnNotifyOwner func(roomID, title, body string)
}

// PostMessageInput describes a message to append to a Workroom timeline.
type PostMessageInput struct {
	RoomID      string
	SenderType  string
	SenderID    string
	Recipients  []string
	Kind        string
	RefMsgID    int64
	BodyMD      string
	Attachments []protocol.PromptAttachment
}

// InboxPreview is a compact summary returned as a piggyback notice on coworker send.
type InboxPreview struct {
	ID         int64  `json:"id"`
	SenderType string `json:"sender_type"`
	SenderID   string `json:"sender_id"`
	Kind       string `json:"kind"`
	Preview    string `json:"preview"`
}

// SendResult is returned to a coworker after posting a message via UDS.
type SendResult struct {
	MessageID     int64          `json:"message_id"`
	UnreadCount   int            `json:"unread_count"`
	UnreadPreview []InboxPreview `json:"unread_preview,omitempty"`
}

// InboxResult is returned to a coworker querying its unread mailbox via UDS.
type InboxResult struct {
	Messages      []protocol.WorkroomMessage `json:"messages"`
	LastReadMsgID int64                      `json:"last_read_msg_id"`
}

type memberKey struct {
	roomID     string
	coworkerID string
}

type memberTurnState struct {
	inFlight             bool
	delivering           bool
	deferredTurnFinished bool
	deferredTurnErr      error
	turnFinishedSeq      uint64
	sentInCurrentTurn    int
	explicitIdle         bool
	nudgeAttempted       bool
	watchdogTurn         bool
	aborted              bool
	sessionKey           runtime.SessionKey
}

type draftTurnResult struct {
	err error
}

// Manager orchestrates persistent Coworker sessions, Addressed Actor Mailboxes,
// and unattended Workroom safeguards.
type Manager struct {
	machineID     string
	globalDir     string
	sockPath      string
	store         *Store
	roster        *Roster
	rt            RuntimeBridge
	guard         *guard.Guard
	onEvent       func(eventType string, payload any)
	onNotifyOwner func(roomID, title, body string)

	mu                 sync.Mutex
	ctx                context.Context
	cancel             context.CancelFunc
	wg                 sync.WaitGroup
	listenersAttached  bool
	readOnly           bool
	members            map[memberKey]*memberTurnState
	sessionIndex       map[runtime.SessionKey]memberKey
	pendingCreates     int
	earlyTurnFinished  map[runtime.SessionKey]error
	earlyInteractions  map[runtime.SessionKey][]protocol.PendingInteraction
	draftSessions      map[runtime.SessionKey]chan draftTurnResult
	knownDraftSessions map[runtime.SessionKey]struct{}
	draftJobs          map[string]*draftJobRecord
}

const (
	draftJobTimeout        = 5 * time.Minute
	maxConcurrentDraftJobs = 4
	maxRetainedDraftJobs   = 20
)

type draftJobRecord struct {
	job    protocol.CoworkerDraftJob
	cancel context.CancelFunc
}

// NewManager creates a Coworker Workroom orchestration Manager.
func NewManager(cfg ManagerConfig) (*Manager, error) {
	if cfg.Store == nil {
		return nil, fmt.Errorf("%w: store is required", ErrInvalidInput)
	}
	if cfg.Roster == nil {
		return nil, fmt.Errorf("%w: roster is required", ErrInvalidInput)
	}
	globalDir := strings.TrimSpace(cfg.GlobalDir)
	if globalDir == "" {
		globalDir = cfg.Roster.GlobalDir()
	}
	sockPath := strings.TrimSpace(cfg.SockPath)
	if sockPath == "" {
		sockPath = filepath.Join(globalDir, "coworker.sock")
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	readOnly := cfg.Guard != nil && cfg.Guard.Mode() == config.ModeReadOnly
	return &Manager{
		machineID:         strings.TrimSpace(cfg.MachineID),
		globalDir:         filepath.Clean(globalDir),
		sockPath:          filepath.Clean(sockPath),
		store:             cfg.Store,
		roster:            cfg.Roster,
		rt:                cfg.Runtime,
		guard:             cfg.Guard,
		onEvent:           cfg.OnEvent,
		onNotifyOwner:     cfg.OnNotifyOwner,
		ctx:               baseCtx,
		cancel:            cancel,
		readOnly:          readOnly,
		members:           make(map[memberKey]*memberTurnState),
		sessionIndex:      make(map[runtime.SessionKey]memberKey),
		earlyTurnFinished:  make(map[runtime.SessionKey]error),
		earlyInteractions:  make(map[runtime.SessionKey][]protocol.PendingInteraction),
		draftSessions:      make(map[runtime.SessionKey]chan draftTurnResult),
		knownDraftSessions: make(map[runtime.SessionKey]struct{}),
		draftJobs:          make(map[string]*draftJobRecord),
	}, nil
}

// Store returns the underlying Coworker SQLite store.
func (m *Manager) Store() *Store { return m.store }

// Roster returns the underlying Coworker blueprint roster.
func (m *Manager) Roster() *Roster { return m.roster }

// SockPath returns the local coworker UDS socket path.
func (m *Manager) SockPath() string { return m.sockPath }

// Start attaches runtime listeners, rehydrates active workrooms, reattaches live
// broker sessions, and marks dead previously-running members as error.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if ctx != nil {
		if m.cancel != nil {
			m.cancel()
		}
		m.ctx, m.cancel = context.WithCancel(ctx)
	}
	if m.rt != nil && !m.listenersAttached {
		m.listenersAttached = true
		m.rt.AddTurnFinishedListener(m.onRuntimeTurnFinished)
		m.rt.AddInteractionRequestedListener(m.onRuntimeInteractionRequested)
		m.rt.AddInteractionResolvedListener(m.onRuntimeInteractionResolved)
	}
	if m.guard != nil {
		m.readOnly = m.guard.Mode() == config.ModeReadOnly
	}
	m.mu.Unlock()

	rooms, _, err := m.store.ListWorkrooms("", false)
	if err != nil {
		return fmt.Errorf("rehydrate workrooms: %w", err)
	}

	type pendingFailure struct {
		roomID string
		member protocol.WorkroomMember
		err    error
	}
	type pendingInteractionItem struct {
		key  runtime.SessionKey
		item protocol.PendingInteraction
	}
	type pendingDrain struct {
		roomID     string
		coworkerID string
	}

	keepRoomIDs := make(map[string]bool)
	var (
		failures     []pendingFailure
		interactions []pendingInteractionItem
		drains       []pendingDrain
	)

	// Pass 1: reattach live sessions, reconcile already-finished live turns, and mark
	// dead/orphaned running members as error before emitting any cross-member notifications.
	for _, room := range rooms {
		// Retain token files for all non-archived rooms (active, paused, completed)
		// so resumed rooms never lose their UDS token file across daemon restarts.
		keepRoomIDs[room.ID] = true
		if room.Status != WorkroomStatusActive {
			continue
		}
		for _, member := range room.Members {
			wasActive := member.Status == MemberStatusRunning || member.Status == MemberStatusWaitingInput
			if member.SessionID == "" || member.SessionAgentType == "" {
				if wasActive {
					errStatus := MemberStatusError
					lastErr := "session process lost after daemon restart"
					fails := member.ConsecutiveFailures + 1
					updated, uerr := m.store.UpdateWorkroomMember(room.ID, member.CoworkerID, MemberPatch{
						Status:              &errStatus,
						LastError:           &lastErr,
						ConsecutiveFailures: &fails,
					})
					if uerr == nil {
						m.emitMemberStatus(room.ID, updated)
						failures = append(failures, pendingFailure{roomID: room.ID, member: updated, err: errors.New(lastErr)})
					}
				}
				continue
			}

			key := runtime.SessionKey{
				AgentType: member.SessionAgentType,
				SessionID: member.SessionID,
			}
			mk := memberKey{roomID: room.ID, coworkerID: member.CoworkerID}

			if m.rt != nil && m.rt.HasLiveSession(member.SessionAgentType, member.SessionID) {
				m.mu.Lock()
				m.sessionIndex[key] = mk
				st := m.ensureMemberStateLocked(mk)
				st.sessionKey = key
				if wasActive {
					st.inFlight = true
				}
				startTurnSeq := st.turnFinishedSeq
				m.mu.Unlock()

				if wasActive {
					primaryDir := primaryWorkspaceDir(room)
					live, liveErr := m.rt.GetSessionLiveState(m.baseCtx(), member.SessionAgentType, member.SessionID, primaryDir, false)
					if liveErr == nil && live != nil && live.Status == "idle" {
						m.mu.Lock()
						shouldReconcile := st.inFlight && st.turnFinishedSeq == startTurnSeq
						if shouldReconcile {
							st.inFlight = false
						}
						m.mu.Unlock()
						if !shouldReconcile {
							continue
						}
						idle := MemberStatusIdle
						zero := 0
						emptyErr := ""
						now := time.Now().Unix()
						if updated, uerr := m.store.UpdateWorkroomMember(room.ID, member.CoworkerID, MemberPatch{
							Status:              &idle,
							LastError:           &emptyErr,
							ConsecutiveFailures: &zero,
							LastActiveAt:        &now,
						}); uerr == nil {
							m.emitMemberStatus(room.ID, updated)
						}
						drains = append(drains, pendingDrain{roomID: room.ID, coworkerID: member.CoworkerID})
						continue
					}
					if liveErr == nil && live != nil && live.Status == "error" {
						m.mu.Lock()
						shouldReconcile := st.inFlight && st.turnFinishedSeq == startTurnSeq
						if shouldReconcile {
							st.inFlight = false
						}
						m.mu.Unlock()
						if !shouldReconcile {
							continue
						}
						errStatus := MemberStatusError
						lastErr := strings.TrimSpace(live.LastError)
						if lastErr == "" {
							lastErr = "session turn failed during daemon restart"
						}
						fails := member.ConsecutiveFailures + 1
						if updated, uerr := m.store.UpdateWorkroomMember(room.ID, member.CoworkerID, MemberPatch{
							Status:              &errStatus,
							LastError:           &lastErr,
							ConsecutiveFailures: &fails,
						}); uerr == nil {
							m.emitMemberStatus(room.ID, updated)
							failures = append(failures, pendingFailure{roomID: room.ID, member: updated, err: errors.New(lastErr)})
						}
						continue
					}
				}

				if pending := m.rt.PendingInteractions(member.SessionAgentType, member.SessionID); len(pending) > 0 {
					interactions = append(interactions, pendingInteractionItem{key: key, item: pending[0]})
				}
				continue
			}

			// Broker session is gone: if member was running or waiting_input, mark error and notify Lead/Owner.
			if wasActive {
				errStatus := MemberStatusError
				lastErr := "session process lost after daemon restart"
				fails := member.ConsecutiveFailures + 1
				updated, uerr := m.store.UpdateWorkroomMember(room.ID, member.CoworkerID, MemberPatch{
					Status:              &errStatus,
					LastError:           &lastErr,
					ConsecutiveFailures: &fails,
				})
				if uerr == nil {
					m.emitMemberStatus(room.ID, updated)
					failures = append(failures, pendingFailure{roomID: room.ID, member: updated, err: errors.New(lastErr)})
				}
			}
		}
	}

	m.cleanupStaleRoomTokenFiles(keepRoomIDs)

	// Pass 2: emit pending interaction alerts, failure notifications, and unread drains
	// after all member states are reconciled so notification order is independent of slice order.
	for _, pi := range interactions {
		m.handleInteractionRequested(pi.key, pi.item)
	}
	for _, f := range failures {
		if freshRoom, rerr := m.store.GetWorkroom(f.roomID); rerr == nil {
			m.notifyMemberFailure(freshRoom, f.member, f.err)
		}
	}
	for _, d := range drains {
		if !m.isReadOnly() {
			if freshRoom, rerr := m.store.GetWorkroom(d.roomID); rerr == nil && freshRoom.Status == WorkroomStatusActive {
				if unread, uerr := m.unreadAddressedMessages(freshRoom, d.coworkerID, MaxMessagePageLimit); uerr == nil && len(unread) > 0 {
					m.scheduleDelivery(d.roomID, d.coworkerID, isCoworkerTriggeredBatch(unread))
				}
			}
		}
	}
	return nil
}

// Shutdown cancels internal background work and waits for in-flight dispatches to exit.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	cancel := m.cancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}

// OnModeChange reacts immediately to machine control-mode changes ("readonly" vs "control").
// When entering "readonly", all autonomous wakeups freeze immediately.
func (m *Manager) OnModeChange(mode string) {
	isRO := strings.EqualFold(strings.TrimSpace(mode), config.ModeReadOnly)
	m.mu.Lock()
	prev := m.readOnly
	m.readOnly = isRO
	m.mu.Unlock()

	if prev && !isRO {
		// Resuming from readonly -> drain pending deliveries for active rooms.
		rooms, _, err := m.store.ListWorkrooms(WorkroomStatusActive, false)
		if err != nil {
			return
		}
		for _, room := range rooms {
			for _, member := range room.Members {
				if member.Status == MemberStatusIdle {
					m.scheduleDelivery(room.ID, member.CoworkerID, false)
				}
			}
		}
	}
}

func (m *Manager) isReadOnly() bool {
	m.mu.Lock()
	ro := m.readOnly
	m.mu.Unlock()
	if ro {
		return true
	}
	return m.guard != nil && m.guard.Mode() == config.ModeReadOnly
}

func (m *Manager) ensureMemberStateLocked(mk memberKey) *memberTurnState {
	st, ok := m.members[mk]
	if !ok {
		st = &memberTurnState{}
		m.members[mk] = st
	}
	return st
}

// PostMessage appends a message to a Workroom, applies Owner reset/resume rules,
// emits live events, and schedules delivery to addressed members.
func (m *Manager) PostMessage(ctx context.Context, in PostMessageInput) (protocol.WorkroomMessage, protocol.WorkroomSummary, error) {
	room, err := m.store.GetWorkroom(in.RoomID)
	if err != nil {
		return protocol.WorkroomMessage{}, protocol.WorkroomSummary{}, err
	}
	if room.Status == WorkroomStatusArchived {
		return protocol.WorkroomMessage{}, protocol.WorkroomSummary{}, fmt.Errorf("%w: workroom %q is archived", ErrConflict, room.ID)
	}
	body := strings.TrimSpace(in.BodyMD)
	if body == "" && len(in.Attachments) == 0 {
		return protocol.WorkroomMessage{}, protocol.WorkroomSummary{}, fmt.Errorf("%w: message body is required", ErrInvalidInput)
	}

	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		kind = MessageKindMessage
	}

	recipients, err := normalizeAndValidateRecipients(room, in.SenderType, in.SenderID, in.Recipients)
	if err != nil {
		return protocol.WorkroomMessage{}, protocol.WorkroomSummary{}, err
	}

	msg, err := m.store.AppendMessage(protocol.WorkroomMessage{
		RoomID:      room.ID,
		SenderType:  in.SenderType,
		SenderID:    in.SenderID,
		Recipients:  recipients,
		Kind:        kind,
		RefMsgID:    in.RefMsgID,
		BodyMD:      body,
		Attachments: in.Attachments,
	})
	if err != nil {
		return protocol.WorkroomMessage{}, protocol.WorkroomSummary{}, err
	}

	// Reset watchdog flag on any new message.
	watchdogFalse := false
	_ = m.store.UpdateWorkroomRuntimeState(room.ID, &watchdogFalse, nil)

	roomUpdated := false
	if in.SenderType == SenderTypeOwner {
		zero := 0
		needsOwner := false
		patch := WorkroomPatch{
			AutonomousTurnsSinceOwner: &zero,
			NeedsOwnerAttention:       &needsOwner,
		}
		if room.Status == WorkroomStatusPaused || room.Status == WorkroomStatusCompleted {
			active := WorkroomStatusActive
			none := PauseReasonNone
			patch.Status = &active
			patch.PauseReason = &none
		}
		if updated, uerr := m.store.UpdateWorkroom(room.ID, patch); uerr == nil {
			room = updated
			roomUpdated = true
		}
		_ = m.store.UpdateWorkroomRuntimeState(room.ID, &watchdogFalse, &zero)
	} else if in.SenderType == SenderTypeCoworker {
		if containsOwnerRecipient(recipients) || kind == MessageKindEscalation {
			needsOwner := true
			if updated, uerr := m.store.UpdateWorkroom(room.ID, WorkroomPatch{
				NeedsOwnerAttention: &needsOwner,
			}); uerr == nil {
				room = updated
				roomUpdated = true
			}
			m.notifyOwner(room.ID, fmt.Sprintf("[%s] %s escalated", room.Title, in.SenderID), singleLinePreview(body, 200))
		}
	}

	m.emitWorkroomMessage(room.ID, msg)
	if roomUpdated {
		m.emitWorkroomUpdated(room)
	}

	if room.Status == WorkroomStatusActive && !m.isReadOnly() {
		targets := resolveDeliveryTargets(room, msg)
		coworkerTriggered := in.SenderType == SenderTypeCoworker
		for _, targetID := range targets {
			m.scheduleDelivery(room.ID, targetID, coworkerTriggered)
		}
	}

	return msg, room, nil
}

// SendFromCoworker handles an authenticated coworker message send (from UDS),
// increments sent_in_current_turn, and returns an unread piggyback notice.
func (m *Manager) SendFromCoworker(ctx context.Context, roomID, coworkerID string, recipients []string, kind, bodyMD string, refMsgID int64) (SendResult, error) {
	if len(recipients) == 0 {
		return SendResult{}, fmt.Errorf("%w: at least one recipient is required", ErrInvalidInput)
	}
	msg, room, err := m.PostMessage(ctx, PostMessageInput{
		RoomID:     roomID,
		SenderType: SenderTypeCoworker,
		SenderID:   coworkerID,
		Recipients: recipients,
		Kind:       kind,
		RefMsgID:   refMsgID,
		BodyMD:     bodyMD,
	})
	if err != nil {
		return SendResult{}, err
	}

	mk := memberKey{roomID: roomID, coworkerID: coworkerID}
	m.mu.Lock()
	st := m.ensureMemberStateLocked(mk)
	st.sentInCurrentTurn++
	m.mu.Unlock()

	unread, err := m.unreadAddressedMessages(room, coworkerID, MaxMessagePageLimit)
	if err != nil {
		return SendResult{MessageID: msg.ID}, nil
	}
	previews := make([]InboxPreview, 0, minInt(len(unread), 5))
	for i := 0; i < len(unread) && i < 5; i++ {
		u := unread[i]
		previews = append(previews, InboxPreview{
			ID:         u.ID,
			SenderType: u.SenderType,
			SenderID:   u.SenderID,
			Kind:       u.Kind,
			Preview:    singleLinePreview(u.BodyMD, 120),
		})
	}
	return SendResult{
		MessageID:     msg.ID,
		UnreadCount:   len(unread),
		UnreadPreview: previews,
	}, nil
}

// InboxForCoworker returns unread addressed messages for a coworker and atomically
// advances last_read_msg_id when peek is false.
func (m *Manager) InboxForCoworker(roomID, coworkerID string, peek bool, limit int) (InboxResult, error) {
	room, err := m.store.GetWorkroom(roomID)
	if err != nil {
		return InboxResult{}, err
	}
	member, err := m.store.GetWorkroomMember(roomID, coworkerID)
	if err != nil {
		return InboxResult{}, err
	}
	unread, err := m.unreadAddressedMessages(room, coworkerID, limit)
	if err != nil {
		return InboxResult{}, err
	}
	lastRead := member.LastReadMsgID
	if !peek && len(unread) > 0 {
		advanced, err := m.store.AdvanceMemberWatermark(roomID, coworkerID, unread[len(unread)-1].ID)
		if err != nil {
			return InboxResult{}, err
		}
		lastRead = advanced
	}
	return InboxResult{
		Messages:      unread,
		LastReadMsgID: lastRead,
	}, nil
}

// MarkCoworkerIdle records that the coworker intentionally ended its current turn
// without sending a message (suppressing the silent-turn nudge and fallback reply).
func (m *Manager) MarkCoworkerIdle(roomID, coworkerID string) error {
	if _, err := m.store.GetWorkroomMember(roomID, coworkerID); err != nil {
		return err
	}
	mk := memberKey{roomID: roomID, coworkerID: coworkerID}
	m.mu.Lock()
	st := m.ensureMemberStateLocked(mk)
	st.explicitIdle = true
	m.mu.Unlock()
	return nil
}

// RequestRefresh records a deferred context refresh for a coworker and posts a
// context_refresh timeline marker. If the member is currently idle, rotation runs immediately.
func (m *Manager) RequestRefresh(ctx context.Context, roomID, coworkerID, summary, continuePrompt string) error {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return fmt.Errorf("%w: refresh summary is required", ErrInvalidInput)
	}
	continuePrompt = strings.TrimSpace(continuePrompt)

	room, err := m.store.GetWorkroom(roomID)
	if err != nil {
		return err
	}
	if room.Status == WorkroomStatusArchived {
		return fmt.Errorf("%w: workroom %q is archived", ErrConflict, roomID)
	}
	if _, err := m.store.GetWorkroomMember(roomID, coworkerID); err != nil {
		return err
	}

	if err := m.store.UpdateMemberRuntimeState(roomID, coworkerID, nil, &summary, &continuePrompt); err != nil {
		return err
	}

	marker, err := m.store.AppendMessage(protocol.WorkroomMessage{
		RoomID:     roomID,
		SenderType: SenderTypeCoworker,
		SenderID:   coworkerID,
		Recipients: []string{},
		Kind:       MessageKindContextRefresh,
		BodyMD:     summary,
	})
	if err == nil {
		m.emitWorkroomMessage(roomID, marker)
	}

	mk := memberKey{roomID: roomID, coworkerID: coworkerID}
	m.mu.Lock()
	st := m.ensureMemberStateLocked(mk)
	st.sentInCurrentTurn++
	runImmediate := !st.inFlight
	if runImmediate {
		st.inFlight = true
	}
	m.mu.Unlock()

	if runImmediate {
		m.executeDeferredRefresh(roomID, coworkerID, summary, continuePrompt)
	}
	return nil
}

// CoworkerMemory reads ("show") or appends ("append") to a coworker's own MEMORY.md.
func (m *Manager) CoworkerMemory(roomID, coworkerID, action, entry string) (string, error) {
	member, err := m.store.GetWorkroomMember(roomID, coworkerID)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "", "show":
		return m.roster.ReadMemory(member.ScopeRoot, member.CoworkerID)
	case "append":
		if m.isReadOnly() {
			return "", fmt.Errorf("%w: machine is in read-only mode", ErrReadOnly)
		}
		if strings.TrimSpace(entry) == "" {
			return "", fmt.Errorf("%w: memory append entry is required", ErrInvalidInput)
		}
		return m.roster.AppendMemory(member.ScopeRoot, member.CoworkerID, entry)
	default:
		return "", fmt.Errorf("%w: unsupported memory action %q (want show or append)", ErrInvalidInput, action)
	}
}

// CompleteWorkroom marks a Workroom completed. Authorized only for the Room Lead
// or the sole member in a 1-member room.
func (m *Manager) CompleteWorkroom(ctx context.Context, roomID, coworkerID, summary string) (protocol.WorkroomSummary, error) {
	room, err := m.store.GetWorkroom(roomID)
	if err != nil {
		return protocol.WorkroomSummary{}, err
	}
	if room.Status == WorkroomStatusArchived {
		return protocol.WorkroomSummary{}, fmt.Errorf("%w: workroom %q is archived", ErrConflict, roomID)
	}
	isLead := room.LeadCoworkerID != "" && room.LeadCoworkerID == coworkerID
	isSolo := len(room.Members) == 1 && room.Members[0].CoworkerID == coworkerID
	if !isLead && !isSolo {
		return protocol.WorkroomSummary{}, fmt.Errorf("%w: only the Room Lead or sole member may complete a workroom", ErrReadOnly)
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return protocol.WorkroomSummary{}, fmt.Errorf("%w: completion summary is required", ErrInvalidInput)
	}

	completed := WorkroomStatusCompleted
	none := PauseReasonNone
	needsOwner := true
	updated, err := m.store.UpdateWorkroom(roomID, WorkroomPatch{
		Status:              &completed,
		PauseReason:         &none,
		NeedsOwnerAttention: &needsOwner,
		CompletionSummary:   &summary,
	})
	if err != nil {
		return protocol.WorkroomSummary{}, err
	}

	msg, merr := m.store.AppendMessage(protocol.WorkroomMessage{
		RoomID:     roomID,
		SenderType: SenderTypeCoworker,
		SenderID:   coworkerID,
		Recipients: []string{"@owner"},
		Kind:       MessageKindCompletion,
		BodyMD:     summary,
	})
	if merr == nil {
		m.emitWorkroomMessage(roomID, msg)
	}

	mk := memberKey{roomID: roomID, coworkerID: coworkerID}
	m.mu.Lock()
	st := m.ensureMemberStateLocked(mk)
	st.sentInCurrentTurn++
	m.mu.Unlock()

	m.emitWorkroomUpdated(updated)
	m.notifyOwner(roomID, fmt.Sprintf("[%s] Workroom completed", updated.Title), singleLinePreview(summary, 200))
	return updated, nil
}

// AbortMember cancels an in-flight turn for a Workroom member.
func (m *Manager) AbortMember(ctx context.Context, roomID, coworkerID string) (protocol.WorkroomMember, error) {
	member, err := m.store.GetWorkroomMember(roomID, coworkerID)
	if err != nil {
		return protocol.WorkroomMember{}, err
	}
	mk := memberKey{roomID: roomID, coworkerID: coworkerID}
	m.mu.Lock()
	st := m.ensureMemberStateLocked(mk)
	if st.inFlight || member.Status == MemberStatusRunning || member.Status == MemberStatusWaitingInput {
		st.aborted = true
	}
	st.inFlight = false
	m.mu.Unlock()

	if m.rt != nil && member.SessionID != "" && member.SessionAgentType != "" {
		_ = m.rt.CancelTurn(ctx, member.SessionAgentType, member.SessionID)
	}
	idle := MemberStatusIdle
	updated, err := m.store.UpdateWorkroomMember(roomID, coworkerID, MemberPatch{Status: &idle})
	if err != nil {
		return protocol.WorkroomMember{}, err
	}
	m.emitMemberStatus(roomID, updated)
	return updated, nil
}

// scheduleDelivery coalesces all unread addressed messages for a member and wakes
// its persistent CLI session if the member is idle and autonomy guards permit.
func (m *Manager) scheduleDelivery(roomID, coworkerID string, coworkerTriggered bool) {
	m.scheduleDeliveryWithOptions(roomID, coworkerID, coworkerTriggered, "", "", false)
}

func (m *Manager) scheduleDeliveryWithOptions(roomID, coworkerID string, coworkerTriggered bool, handoffSummary, extraPrompt string, watchdogTurn bool) {
	if m.rt == nil || m.isReadOnly() {
		return
	}
	room, err := m.store.GetWorkroom(roomID)
	if err != nil || room.Status != WorkroomStatusActive {
		return
	}
	member, err := m.store.GetWorkroomMember(roomID, coworkerID)
	if err != nil {
		return
	}

	var unread []protocol.WorkroomMessage
	if extraPrompt == "" {
		unread, err = m.unreadAddressedMessages(room, coworkerID, MaxMessagePageLimit)
		if err != nil || len(unread) == 0 {
			return
		}
	} else {
		// Also include any unread addressed messages alongside continuation/watchdog prompt when not watchdog.
		if !watchdogTurn {
			unread, _ = m.unreadAddressedMessages(room, coworkerID, MaxMessagePageLimit)
		}
	}

	mk := memberKey{roomID: roomID, coworkerID: coworkerID}
	m.mu.Lock()
	if m.ctx.Err() != nil || m.readOnly {
		m.mu.Unlock()
		return
	}
	st := m.ensureMemberStateLocked(mk)
	if st.inFlight || member.Status == MemberStatusRunning || member.Status == MemberStatusWaitingInput {
		m.mu.Unlock()
		return
	}

	// Reserve execution slot before releasing lock.
	st.inFlight = true
	st.sentInCurrentTurn = 0
	st.explicitIdle = false
	st.nudgeAttempted = false
	st.watchdogTurn = watchdogTurn
	st.aborted = false
	m.mu.Unlock()

	// Two-Level Autonomy Fuse check for coworker-triggered automatic wakeups.
	if coworkerTriggered && !watchdogTurn {
		blocked, softNoticeForTarget := m.checkAndAdvanceFuse(room, coworkerID)
		if blocked {
			m.mu.Lock()
			st.inFlight = false
			m.mu.Unlock()
			return
		}
		if softNoticeForTarget {
			// Re-query unread so the Room Lead receives the soft-escalation notice on this turn.
			if refreshed, rerr := m.unreadAddressedMessages(room, coworkerID, MaxMessagePageLimit); rerr == nil && len(refreshed) > 0 {
				unread = refreshed
			}
		}
	}

	running := MemberStatusRunning
	emptyErr := ""
	now := time.Now().Unix()
	updatedMember, uerr := m.store.UpdateWorkroomMember(roomID, coworkerID, MemberPatch{
		Status:       &running,
		LastError:    &emptyErr,
		LastActiveAt: &now,
	})
	if uerr != nil {
		m.mu.Lock()
		st.inFlight = false
		m.mu.Unlock()
		return
	}
	m.emitMemberStatus(roomID, updatedMember)

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.deliverTurn(room, updatedMember, unread, handoffSummary, extraPrompt)
	}()
}

// checkAndAdvanceFuse increments autonomous_turns_since_owner and enforces
// Soft Escalation (default 10) and Hard Fuse (default 40, 0 = unlimited).
// Returns (blocked, softNoticeForTarget):
//   - blocked is true if the Hard Fuse paused the room and delivery must be aborted.
//   - softNoticeForTarget is true if a soft-escalation system_notice was just appended
//     addressed to targetCoworkerID (so the caller should re-query unread messages).
func (m *Manager) checkAndAdvanceFuse(room protocol.WorkroomSummary, targetCoworkerID string) (bool, bool) {
	turns, err := m.store.IncrementAutonomousTurns(room.ID)
	if err != nil {
		return false, false
	}

	// Hard Fuse: 0 means unlimited.
	if room.MaxAutonomousTurns > 0 && turns >= room.MaxAutonomousTurns {
		updated, transitioned, uerr := m.store.TransitionRoomToHardFuse(room.ID)
		if uerr == nil && transitioned {
			m.emitWorkroomUpdated(updated)
			notice, nerr := m.store.AppendMessage(protocol.WorkroomMessage{
				RoomID:     room.ID,
				SenderType: SenderTypeSystem,
				SenderID:   "system",
				Recipients: []string{"@owner"},
				Kind:       MessageKindSystemNotice,
				BodyMD:     fmt.Sprintf("Autonomous hard fuse reached (%d/%d turns since last Owner message). Workroom paused awaiting Owner review.", turns, room.MaxAutonomousTurns),
			})
			if nerr == nil {
				m.emitWorkroomMessage(room.ID, notice)
			}
			m.notifyOwner(room.ID, fmt.Sprintf("[%s] Hard fuse paused room", room.Title),
				fmt.Sprintf("Reached %d autonomous turns without Owner input.", turns))
		}
		return true, false
	}

	// Soft Escalation at multiples of soft_escalate_turns.
	if room.SoftEscalateTurns > 0 && turns%room.SoftEscalateTurns == 0 {
		marked, merr := m.store.TryMarkSoftEscalated(room.ID, turns)
		if merr == nil && marked {
			if room.LeadCoworkerID != "" {
				notice, nerr := m.store.AppendMessage(protocol.WorkroomMessage{
					RoomID:     room.ID,
					SenderType: SenderTypeSystem,
					SenderID:   "system",
					Recipients: []string{room.LeadCoworkerID},
					Kind:       MessageKindSystemNotice,
					BodyMD: fmt.Sprintf(
						"Soft escalation check (%d autonomous turns since last Owner message). As ★ Lead, please review progress, mediate any loops, or escalate to `@owner` if a decision is needed.",
						turns,
					),
				})
				if nerr == nil {
					m.emitWorkroomMessage(room.ID, notice)
					if room.LeadCoworkerID != targetCoworkerID {
						m.scheduleDelivery(room.ID, room.LeadCoworkerID, false)
						return false, false
					}
					return false, true
				}
			} else {
				needsOwner := true
				if updated, uerr := m.store.UpdateWorkroom(room.ID, WorkroomPatch{
					NeedsOwnerAttention: &needsOwner,
				}); uerr == nil {
					m.emitWorkroomUpdated(updated)
				}
				notice, nerr := m.store.AppendMessage(protocol.WorkroomMessage{
					RoomID:     room.ID,
					SenderType: SenderTypeSystem,
					SenderID:   "system",
					Recipients: []string{"@owner"},
					Kind:       MessageKindEscalation,
					BodyMD:     fmt.Sprintf("Soft escalation check (%d autonomous turns since last Owner message; no Room Lead assigned).", turns),
				})
				if nerr == nil {
					m.emitWorkroomMessage(room.ID, notice)
				}
				m.notifyOwner(room.ID, fmt.Sprintf("[%s] Soft escalation (%d turns)", room.Title, turns),
					"Workroom reached soft escalation threshold without a Room Lead.")
			}
		}
	}

	return false, false
}

func (m *Manager) deliverTurn(room protocol.WorkroomSummary, member protocol.WorkroomMember, unread []protocol.WorkroomMessage, handoffSummary, extraPrompt string) {
	ctx := m.baseCtx()
	if ctx.Err() != nil {
		m.revertMemberIdle(room.ID, member.CoworkerID)
		return
	}

	detail, err := m.roster.Get(member.ScopeRoot, member.CoworkerID)
	if err != nil {
		m.handleDeliveryError(room, member, fmt.Errorf("load coworker blueprint: %w", err))
		return
	}
	if detail.Summary.ScopeRoot != "" && detail.Summary.TrustStatus != TrustStatusTrusted {
		m.handleDeliveryError(room, member, fmt.Errorf("%w: repo-local coworker %q is %s", ErrUntrusted, member.CoworkerID, detail.Summary.TrustStatus))
		return
	}

	roomToken, err := m.store.GetWorkroomToken(room.ID)
	if err != nil {
		m.handleDeliveryError(room, member, fmt.Errorf("load workroom token: %w", err))
		return
	}

	memberRT, err := m.store.GetMemberRuntimeState(room.ID, member.CoworkerID)
	if err != nil {
		m.handleDeliveryError(room, member, fmt.Errorf("load member runtime state: %w", err))
		return
	}

	cli := strings.TrimSpace(detail.Summary.Runtime.CLI)
	if member.SessionID != "" && strings.TrimSpace(member.SessionAgentType) != "" {
		cli = strings.TrimSpace(member.SessionAgentType)
	}
	if cli == "" {
		cli = "codex"
	}

	primaryDir, additionalDirs, isMemberRO, scratchDir, err := m.resolveRuntimeWorkspaces(room, member, cli)
	if err != nil {
		m.handleDeliveryError(room, member, err)
		return
	}

	patch := m.buildRuntimePatch(detail, cli, isMemberRO, additionalDirs)

	// Always ensure the 0600 room token file exists before launching/resuming a turn,
	// even when needsBootstrap is false, so resumed sessions self-heal if the file was removed.
	tokenFilePath, err := m.writeRoomTokenFile(room.ID, roomToken)
	if err != nil {
		m.handleDeliveryError(room, member, fmt.Errorf("write workroom token file: %w", err))
		return
	}

	// Build prompt: one-time bootstrap preamble + unread batch, or incremental unread batch only.
	var promptParts []string
	needsBootstrap := !memberRT.BootstrapSent || member.SessionID == ""
	if needsBootstrap && strings.TrimSpace(handoffSummary) == "" && strings.TrimSpace(memberRT.PendingRefreshSummary) != "" {
		handoffSummary = strings.TrimSpace(memberRT.PendingRefreshSummary)
	}
	if needsBootstrap {
		_, cowDir, _ := m.roster.CoworkerDir(member.ScopeRoot, member.CoworkerID)
		memPath := ""
		if cowDir != "" {
			memPath = filepath.Join(cowDir, coworkerMemoryFile)
		}
		preamble := BuildBootstrapPreamble(BootstrapPreambleInput{
			Room:             room,
			Member:           member,
			Blueprint:        detail,
			MemoryPath:       memPath,
			ScratchDir:       scratchDir,
			HandoffSummary:   handoffSummary,
			CoworkerSockPath: m.sockPath,
			TokenFilePath:    tokenFilePath,
			EffectiveCLI:     cli,
		})
		promptParts = append(promptParts, preamble)
	}
	if strings.TrimSpace(extraPrompt) != "" {
		promptParts = append(promptParts, strings.TrimSpace(extraPrompt))
	}
	if len(unread) > 0 {
		promptParts = append(promptParts, FormatInboxBatch(unread))
	}
	promptText := strings.Join(promptParts, "\n\n")
	if strings.TrimSpace(promptText) == "" {
		m.revertMemberIdle(room.ID, member.CoworkerID)
		return
	}

	var (
		sessionID       string
		rpcErr          *protocol.RPCError
		creatingSession bool
	)
	defer func() {
		if creatingSession {
			m.endPendingCreate()
		}
	}()

	mk := memberKey{roomID: room.ID, coworkerID: member.CoworkerID}
	if member.SessionID == "" {
		m.beginPendingCreate()
		creatingSession = true
		sessionID, _, rpcErr = m.rt.CreateSession(ctx, cli, primaryDir, runtime.PromptInput{Text: promptText}, patch)
		if rpcErr != nil {
			// Watermark is intentionally NOT advanced on CreateSession failure.
			m.handleDeliveryError(room, member, errors.New(rpcErr.Message))
			return
		}
		if _, err := m.store.RecordMemberSession(room.ID, member.CoworkerID, cli, sessionID, handoffSummary); err != nil {
			m.rt.CloseSession(context.Background(), cli, sessionID)
			m.handleDeliveryError(room, member, fmt.Errorf("record member session: %w", err))
			return
		}
	} else {
		sessionID = member.SessionID
		key := runtime.SessionKey{AgentType: cli, SessionID: sessionID}
		m.mu.Lock()
		m.sessionIndex[key] = mk
		st := m.ensureMemberStateLocked(mk)
		st.sessionKey = key
		st.delivering = true
		st.deferredTurnFinished = false
		st.deferredTurnErr = nil
		m.mu.Unlock()

		rpcErr = m.rt.SendPrompt(ctx, cli, sessionID, primaryDir, runtime.PromptInput{Text: promptText}, patch)
		if rpcErr != nil {
			m.mu.Lock()
			if st, ok := m.members[mk]; ok {
				st.delivering = false
				st.deferredTurnFinished = false
				st.deferredTurnErr = nil
			}
			m.mu.Unlock()
			// Watermark is intentionally NOT advanced on SendPrompt failure.
			m.handleDeliveryError(room, member, errors.New(rpcErr.Message))
			return
		}
	}

	// Mark bootstrap_sent = true (clearing consumed handoff summary) and advance
	// last_read_msg_id ONLY after CreateSession/SendPrompt succeeds!
	if needsBootstrap {
		bootTrue := true
		emptySummary := ""
		_ = m.store.UpdateMemberRuntimeState(room.ID, member.CoworkerID, &bootTrue, &emptySummary, nil)
	}
	if len(unread) > 0 {
		_, _ = m.store.AdvanceMemberWatermark(room.ID, member.CoworkerID, unread[len(unread)-1].ID)
	}

	key := runtime.SessionKey{AgentType: cli, SessionID: sessionID}
	var (
		earlyFinished bool
		earlyErr      error
		earlyInteract []protocol.PendingInteraction
	)
	m.mu.Lock()
	m.sessionIndex[key] = mk
	st := m.ensureMemberStateLocked(mk)
	st.sessionKey = key
	if st.delivering {
		st.delivering = false
		if st.deferredTurnFinished {
			earlyFinished = true
			earlyErr = st.deferredTurnErr
			st.deferredTurnFinished = false
			st.deferredTurnErr = nil
		}
	}
	if eErr, ok := m.earlyTurnFinished[key]; ok {
		earlyFinished = true
		earlyErr = eErr
		delete(m.earlyTurnFinished, key)
	}
	if items, ok := m.earlyInteractions[key]; ok {
		earlyInteract = items
		delete(m.earlyInteractions, key)
	}
	if creatingSession {
		creatingSession = false
		m.endPendingCreateLocked()
	}
	m.mu.Unlock()

	// Reconcile any interactions emitted before CreateSession returned.
	if len(earlyInteract) > 0 {
		m.handleInteractionRequested(key, earlyInteract[len(earlyInteract)-1])
	} else if pending := m.rt.PendingInteractions(cli, sessionID); len(pending) > 0 {
		m.handleInteractionRequested(key, pending[0])
	}

	// Reconcile if turn already finished synchronously during CreateSession.
	if earlyFinished {
		m.handleTurnFinished(key, earlyErr)
	}
}

func (m *Manager) handleDeliveryError(room protocol.WorkroomSummary, member protocol.WorkroomMember, err error) {
	errStatus := MemberStatusError
	errMsg := err.Error()
	fails := member.ConsecutiveFailures + 1
	updated, uerr := m.store.UpdateWorkroomMember(room.ID, member.CoworkerID, MemberPatch{
		Status:              &errStatus,
		LastError:           &errMsg,
		ConsecutiveFailures: &fails,
	})
	m.clearInFlight(room.ID, member.CoworkerID)
	if uerr == nil {
		m.emitMemberStatus(room.ID, updated)
		m.notifyMemberFailure(room, updated, err)
	}
}

func (m *Manager) clearInFlight(roomID, coworkerID string) {
	mk := memberKey{roomID: roomID, coworkerID: coworkerID}
	m.mu.Lock()
	if st, ok := m.members[mk]; ok {
		st.inFlight = false
	}
	m.mu.Unlock()
}

func (m *Manager) revertMemberIdle(roomID, coworkerID string) {
	idle := MemberStatusIdle
	if updated, err := m.store.UpdateWorkroomMember(roomID, coworkerID, MemberPatch{Status: &idle}); err == nil {
		m.emitMemberStatus(roomID, updated)
	}
	m.clearInFlight(roomID, coworkerID)
}

func (m *Manager) beginPendingCreate() {
	m.mu.Lock()
	m.pendingCreates++
	m.mu.Unlock()
}

func (m *Manager) endPendingCreate() {
	m.mu.Lock()
	m.endPendingCreateLocked()
	m.mu.Unlock()
}

func (m *Manager) endPendingCreateLocked() {
	if m.pendingCreates > 0 {
		m.pendingCreates--
	}
	if m.pendingCreates == 0 {
		clear(m.earlyTurnFinished)
		clear(m.earlyInteractions)
	}
}

func (m *Manager) onRuntimeTurnFinished(key runtime.SessionKey, turnErr error) {
	m.mu.Lock()
	if ch, isDraft := m.draftSessions[key]; isDraft {
		delete(m.draftSessions, key)
		m.mu.Unlock()
		select {
		case ch <- draftTurnResult{err: turnErr}:
		default:
		}
		return
	}
	mk, known := m.sessionIndex[key]
	if !known {
		// Buffer only while a CreateSession call is actively in flight so unrelated
		// human/bot sessions can never permanently saturate or leak earlyTurnFinished.
		if m.pendingCreates > 0 && len(m.earlyTurnFinished) < 128 {
			m.earlyTurnFinished[key] = turnErr
		}
		m.mu.Unlock()
		return
	}
	st := m.ensureMemberStateLocked(mk)
	if st.delivering {
		st.deferredTurnFinished = true
		st.deferredTurnErr = turnErr
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()

	m.handleTurnFinished(key, turnErr)
}

func (m *Manager) handleTurnFinished(key runtime.SessionKey, turnErr error) {
	m.mu.Lock()
	mk, ok := m.sessionIndex[key]
	if !ok {
		m.mu.Unlock()
		return
	}
	st := m.ensureMemberStateLocked(mk)
	st.turnFinishedSeq++
	if st.aborted {
		st.aborted = false
		st.inFlight = false
		m.mu.Unlock()
		return
	}
	sentCount := st.sentInCurrentTurn
	explicitIdle := st.explicitIdle
	nudgeAttempted := st.nudgeAttempted
	watchdogTurn := st.watchdogTurn
	m.mu.Unlock()

	room, err := m.store.GetWorkroom(mk.roomID)
	if err != nil {
		m.clearInFlight(mk.roomID, mk.coworkerID)
		return
	}
	member, err := m.store.GetWorkroomMember(mk.roomID, mk.coworkerID)
	if err != nil {
		m.clearInFlight(mk.roomID, mk.coworkerID)
		return
	}
	memberRT, err := m.store.GetMemberRuntimeState(mk.roomID, mk.coworkerID)
	if err != nil {
		m.clearInFlight(mk.roomID, mk.coworkerID)
		return
	}

	// 1. Deferred Context Refresh takes highest priority on turn completion.
	if strings.TrimSpace(memberRT.PendingRefreshSummary) != "" {
		m.executeDeferredRefresh(mk.roomID, mk.coworkerID, memberRT.PendingRefreshSummary, memberRT.PendingRefreshContinue)
		return
	}

	// 2. Turn Error handling.
	if turnErr != nil {
		errStatus := MemberStatusError
		errMsg := turnErr.Error()
		fails := member.ConsecutiveFailures + 1
		updated, uerr := m.store.UpdateWorkroomMember(mk.roomID, mk.coworkerID, MemberPatch{
			Status:              &errStatus,
			LastError:           &errMsg,
			ConsecutiveFailures: &fails,
		})
		m.clearInFlight(mk.roomID, mk.coworkerID)
		if uerr == nil {
			m.emitMemberStatus(mk.roomID, updated)
			m.notifyMemberFailure(room, updated, turnErr)
		}
		return
	}

	// 3. Silent Turn Safeguard (sent_in_current_turn == 0 && !explicit_idle).
	if sentCount == 0 && !explicitIdle {
		if len(room.Members) > 1 && room.Status == WorkroomStatusActive && !nudgeAttempted && !m.isReadOnly() {
			// 1-shot auto-nudge on the same persistent session.
			m.mu.Lock()
			st.nudgeAttempted = true
			st.inFlight = true
			m.mu.Unlock()

			nudgePrompt := FormatSilentTurnNudge(room, member)
			m.wg.Add(1)
			go func() {
				defer m.wg.Done()
				m.sendSameSessionFollowup(room, member, key, nudgePrompt)
			}()
			return
		}

		// Already nudged (or solo room): check final assistant text and record fallback_reply if non-empty.
		if fallbackText := m.extractFinalAssistantText(key, room, member); fallbackText != "" {
			recipient := "@owner"
			if room.LeadCoworkerID != "" && room.LeadCoworkerID != member.CoworkerID {
				recipient = room.LeadCoworkerID
			}
			_, _, _ = m.PostMessage(m.baseCtx(), PostMessageInput{
				RoomID:     room.ID,
				SenderType: SenderTypeCoworker,
				SenderID:   member.CoworkerID,
				Recipients: []string{recipient},
				Kind:       MessageKindFallbackReply,
				BodyMD:     fallbackText,
			})
		}
	}

	// 4. Mark member idle & reset consecutive_failures.
	idle := MemberStatusIdle
	zero := 0
	emptyErr := ""
	now := time.Now().Unix()
	updated, uerr := m.store.UpdateWorkroomMember(mk.roomID, mk.coworkerID, MemberPatch{
		Status:              &idle,
		LastError:           &emptyErr,
		ConsecutiveFailures: &zero,
		LastActiveAt:        &now,
	})
	m.clearInFlight(mk.roomID, mk.coworkerID)
	if uerr == nil {
		m.emitMemberStatus(mk.roomID, updated)
	}

	// Drain any newly arrived unread messages for this member.
	if freshRoom, rerr := m.store.GetWorkroom(mk.roomID); rerr == nil && freshRoom.Status == WorkroomStatusActive && !m.isReadOnly() {
		if unread, err := m.unreadAddressedMessages(freshRoom, mk.coworkerID, MaxMessagePageLimit); err == nil && len(unread) > 0 {
			m.scheduleDelivery(mk.roomID, mk.coworkerID, isCoworkerTriggeredBatch(unread))
			return
		}
	}

	// 5. Idle Room Watchdog (only if this was not already a watchdog turn).
	if !watchdogTurn {
		m.maybeTriggerIdleWatchdog(mk.roomID)
	}
}

func (m *Manager) executeDeferredRefresh(roomID, coworkerID, summary, continuePrompt string) {
	member, err := m.store.GetWorkroomMember(roomID, coworkerID)
	if err != nil {
		m.clearInFlight(roomID, coworkerID)
		return
	}

	if member.SessionID != "" && member.SessionAgentType != "" {
		oldKey := runtime.SessionKey{
			AgentType: member.SessionAgentType,
			SessionID: member.SessionID,
		}
		m.mu.Lock()
		delete(m.sessionIndex, oldKey)
		m.mu.Unlock()
		if m.rt != nil {
			m.rt.CloseSession(m.baseCtx(), oldKey.AgentType, oldKey.SessionID)
		}
	}

	_ = m.store.ArchiveActiveMemberSession(roomID, coworkerID, summary)

	idle := MemberStatusIdle
	zero := 0
	emptyErr := ""
	updated, uerr := m.store.UpdateWorkroomMember(roomID, coworkerID, MemberPatch{
		Status:              &idle,
		LastError:           &emptyErr,
		ConsecutiveFailures: &zero,
	})
	m.clearInFlight(roomID, coworkerID)
	if uerr == nil {
		m.emitMemberStatus(roomID, updated)
	}

	room, err := m.store.GetWorkroom(roomID)
	if err != nil || room.Status != WorkroomStatusActive || m.isReadOnly() {
		return
	}

	unread, _ := m.unreadAddressedMessages(room, coworkerID, MaxMessagePageLimit)
	if strings.TrimSpace(continuePrompt) != "" || len(unread) > 0 {
		m.scheduleDeliveryWithOptions(roomID, coworkerID, false, summary, continuePrompt, false)
	}
}

func (m *Manager) sendSameSessionFollowup(room protocol.WorkroomSummary, member protocol.WorkroomMember, key runtime.SessionKey, prompt string) {
	ctx := m.baseCtx()
	if ctx.Err() != nil {
		m.revertMemberIdle(room.ID, member.CoworkerID)
		return
	}
	detail, err := m.roster.Get(member.ScopeRoot, member.CoworkerID)
	if err != nil {
		m.handleDeliveryError(room, member, fmt.Errorf("load coworker blueprint: %w", err))
		return
	}
	primaryDir, additionalDirs, isMemberRO, _, err := m.resolveRuntimeWorkspaces(room, member, key.AgentType)
	if err != nil {
		m.handleDeliveryError(room, member, err)
		return
	}
	patch := m.buildRuntimePatch(detail, key.AgentType, isMemberRO, additionalDirs)
	rpcErr := m.rt.SendPrompt(ctx, key.AgentType, key.SessionID, primaryDir, runtime.PromptInput{Text: prompt}, patch)
	if rpcErr != nil {
		m.handleDeliveryError(room, member, errors.New(rpcErr.Message))
	}
}

func (m *Manager) maybeTriggerIdleWatchdog(roomID string) {
	if m.isReadOnly() {
		return
	}
	room, err := m.store.GetWorkroom(roomID)
	if err != nil {
		return
	}
	if room.Status != WorkroomStatusActive || room.NeedsOwnerAttention || room.LeadCoworkerID == "" {
		return
	}
	rtState, err := m.store.GetWorkroomRuntimeState(roomID)
	if err != nil || rtState.WatchdogNudged {
		return
	}

	// Verify ALL members are idle (both in DB and in-memory) and all addressed inboxes are empty.
	m.mu.Lock()
	for _, mem := range room.Members {
		if mem.Status != MemberStatusIdle {
			m.mu.Unlock()
			return
		}
		if st, ok := m.members[memberKey{roomID: roomID, coworkerID: mem.CoworkerID}]; ok && st.inFlight {
			m.mu.Unlock()
			return
		}
	}
	m.mu.Unlock()

	for _, mem := range room.Members {
		unread, err := m.unreadAddressedMessages(room, mem.CoworkerID, 1)
		if err != nil || len(unread) > 0 {
			return
		}
	}

	nudged := true
	if err := m.store.UpdateWorkroomRuntimeState(roomID, &nudged, nil); err != nil {
		return
	}

	recent, _, _ := m.store.ListMessages(roomID, 0, 0, 10)
	digest := FormatWatchdogDigest(room, recent)
	m.scheduleDeliveryWithOptions(roomID, room.LeadCoworkerID, false, "", digest, true)
}

func (m *Manager) notifyMemberFailure(room protocol.WorkroomSummary, member protocol.WorkroomMember, err error) {
	escalateToOwner := room.LeadCoworkerID == "" ||
		room.LeadCoworkerID == member.CoworkerID ||
		len(room.Members) <= 1 ||
		member.ConsecutiveFailures >= 2

	if escalateToOwner {
		needsOwner := true
		if updated, uerr := m.store.UpdateWorkroom(room.ID, WorkroomPatch{
			NeedsOwnerAttention: &needsOwner,
		}); uerr == nil {
			m.emitWorkroomUpdated(updated)
		}
		msg, merr := m.store.AppendMessage(protocol.WorkroomMessage{
			RoomID:     room.ID,
			SenderType: SenderTypeSystem,
			SenderID:   "system",
			Recipients: []string{"@owner"},
			Kind:       MessageKindEscalation,
			BodyMD:     fmt.Sprintf("Coworker `@%s` failed (consecutive failures: %d): %s", member.CoworkerID, member.ConsecutiveFailures, err.Error()),
		})
		if merr == nil {
			m.emitWorkroomMessage(room.ID, msg)
		}
		m.notifyOwner(room.ID, fmt.Sprintf("[%s] %s error", room.Title, member.CoworkerID), singleLinePreview(err.Error(), 200))
		return
	}

	// Notify Room Lead first on a non-lead member's first failure.
	msg, merr := m.store.AppendMessage(protocol.WorkroomMessage{
		RoomID:     room.ID,
		SenderType: SenderTypeSystem,
		SenderID:   "system",
		Recipients: []string{room.LeadCoworkerID},
		Kind:       MessageKindSystemNotice,
		BodyMD:     fmt.Sprintf("Coworker `@%s` encountered a runtime error: %s. As ★ Lead, please advise or reassign.", member.CoworkerID, err.Error()),
	})
	if merr == nil {
		m.emitWorkroomMessage(room.ID, msg)
		if room.Status == WorkroomStatusActive && !m.isReadOnly() {
			m.scheduleDelivery(room.ID, room.LeadCoworkerID, false)
		}
	}
}

func (m *Manager) onRuntimeInteractionRequested(key runtime.SessionKey, item protocol.PendingInteraction) {
	m.mu.Lock()
	_, known := m.sessionIndex[key]
	if !known {
		if m.pendingCreates > 0 && len(m.earlyInteractions) < 128 {
			m.earlyInteractions[key] = append(m.earlyInteractions[key], item)
		}
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()

	m.handleInteractionRequested(key, item)
}

func (m *Manager) handleInteractionRequested(key runtime.SessionKey, item protocol.PendingInteraction) {
	m.mu.Lock()
	mk, ok := m.sessionIndex[key]
	m.mu.Unlock()
	if !ok {
		return
	}

	waiting := MemberStatusWaitingInput
	if updated, err := m.store.UpdateWorkroomMember(mk.roomID, mk.coworkerID, MemberPatch{
		Status: &waiting,
	}); err == nil {
		m.emitMemberStatus(mk.roomID, updated)
	}

	needsOwner := true
	if updatedRoom, err := m.store.UpdateWorkroom(mk.roomID, WorkroomPatch{
		NeedsOwnerAttention: &needsOwner,
	}); err == nil {
		m.emitWorkroomUpdated(updatedRoom)
		title := fmt.Sprintf("[%s] %s needs approval", updatedRoom.Title, mk.coworkerID)
		body := strings.TrimSpace(item.Title)
		if body == "" {
			body = strings.TrimSpace(item.Summary)
		}
		if body == "" {
			body = strings.TrimSpace(item.Detail)
		}
		if body == "" {
			body = "Runtime session is awaiting Owner input."
		}
		m.notifyOwner(mk.roomID, title, singleLinePreview(body, 200))
	}
}

func (m *Manager) onRuntimeInteractionResolved(key runtime.SessionKey, interactionID string) {
	m.mu.Lock()
	mk, ok := m.sessionIndex[key]
	var inFlight bool
	if ok {
		if st, exists := m.members[mk]; exists {
			inFlight = st.inFlight
		}
	}
	m.mu.Unlock()
	if !ok {
		return
	}

	if m.rt != nil && len(m.rt.PendingInteractions(key.AgentType, key.SessionID)) > 0 {
		return
	}

	nextStatus := MemberStatusIdle
	if inFlight {
		nextStatus = MemberStatusRunning
	}
	if updated, err := m.store.UpdateWorkroomMember(mk.roomID, mk.coworkerID, MemberPatch{
		Status: &nextStatus,
	}); err == nil {
		m.emitMemberStatus(mk.roomID, updated)
	}
}

// AIDraftCoworker runs an ephemeral single-shot generation turn using the configured
// CLI/model to produce a validated CoworkerDetail draft without persisting to disk.
func (m *Manager) AIDraftCoworker(ctx context.Context, req protocol.AIDraftCoworkerRequest) (protocol.CoworkerDetail, error) {
	if m.rt == nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("runtime manager is not configured")
	}
	if m.isReadOnly() {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: machine is in read-only mode", ErrReadOnly)
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: prompt is required", ErrInvalidInput)
	}

	cli := strings.TrimSpace(req.CLI)
	if cli == "" {
		cli = "codex"
	}
	model := strings.TrimSpace(req.Model)

	draftDir := filepath.Join(m.globalDir, "workrooms", "_drafts")
	if err := os.MkdirAll(draftDir, 0o700); err != nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("create draft scratch dir: %w", err)
	}

	perm := "read-only"
	patch := runtime.ConfigPatch{
		PermissionMode: &perm,
		UseBotBroker:   true,
	}
	if model != "" {
		patch.Model = &model
	}

	draftPrompt := buildAIDraftPrompt(prompt)
	m.beginPendingCreate()
	creatingDraft := true
	defer func() {
		if creatingDraft {
			m.endPendingCreate()
		}
	}()
	sessionID, _, rpcErr := m.rt.CreateSession(ctx, cli, draftDir, runtime.PromptInput{Text: draftPrompt}, patch)
	if rpcErr != nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("start draft session: %s", rpcErr.Message)
	}

	key := runtime.SessionKey{AgentType: cli, SessionID: sessionID}
	doneCh := make(chan draftTurnResult, 1)

	m.mu.Lock()
	m.knownDraftSessions[key] = struct{}{}
	if earlyErr, ok := m.earlyTurnFinished[key]; ok {
		delete(m.earlyTurnFinished, key)
		doneCh <- draftTurnResult{err: earlyErr}
	} else {
		m.draftSessions[key] = doneCh
	}
	creatingDraft = false
	m.endPendingCreateLocked()
	m.mu.Unlock()
	if m.store != nil {
		_ = m.store.RecordDraftSession(cli, sessionID)
	}

	defer func() {
		m.mu.Lock()
		delete(m.draftSessions, key)
		m.mu.Unlock()
		m.rt.CloseSession(context.Background(), cli, sessionID)
	}()

	select {
	case res := <-doneCh:
		if res.err != nil {
			return protocol.CoworkerDetail{}, fmt.Errorf("draft turn failed: %w", res.err)
		}
	case <-ctx.Done():
		_ = m.rt.CancelTurn(context.Background(), cli, sessionID)
		return protocol.CoworkerDetail{}, ctx.Err()
	}

	rawText := strings.TrimSpace(m.rt.LastCompletedMarkdown(cli, sessionID))
	if rawText == "" {
		live, liveErr := m.rt.GetSessionLiveState(ctx, cli, sessionID, draftDir, false)
		if liveErr != nil {
			return protocol.CoworkerDetail{}, fmt.Errorf("read draft output: %s", liveErr.Message)
		}
		rawText = extractLiveStateText(live)
	}
	return parseAIDraftOutput(rawText, cli, model)
}

func newDraftJobID() (string, error) {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate draft job id: %w", err)
	}
	return "draft-" + hex.EncodeToString(raw[:]), nil
}

// StartAIDraftCoworker launches an asynchronous background AI Coworker generation job
// that automatically creates the resulting Coworker in the target scope on completion.
func (m *Manager) StartAIDraftCoworker(req protocol.AIDraftCoworkerRequest) (protocol.CoworkerDraftJob, error) {
	if m.rt == nil {
		return protocol.CoworkerDraftJob{}, fmt.Errorf("runtime manager is not configured")
	}
	if m.isReadOnly() {
		return protocol.CoworkerDraftJob{}, fmt.Errorf("%w: machine is in read-only mode", ErrReadOnly)
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return protocol.CoworkerDraftJob{}, fmt.Errorf("%w: prompt is required", ErrInvalidInput)
	}
	normScope, err := NormalizeScopeRoot(req.ScopeRoot, m.fsPolicy())
	if err != nil {
		return protocol.CoworkerDraftJob{}, err
	}
	cli := strings.TrimSpace(req.CLI)
	if cli == "" {
		cli = "codex"
	}
	model := strings.TrimSpace(req.Model)
	jobID, err := newDraftJobID()
	if err != nil {
		return protocol.CoworkerDraftJob{}, err
	}

	now := time.Now().Unix()
	job := protocol.CoworkerDraftJob{
		JobID:     jobID,
		MachineID: m.machineID,
		Status:    "running",
		Prompt:    prompt,
		CLI:       cli,
		Model:     model,
		ScopeRoot: normScope,
		StartedAt: now,
		UpdatedAt: now,
	}

	jobCtx, jobCancel := context.WithTimeout(m.baseCtx(), draftJobTimeout)

	m.mu.Lock()
	runningCount := 0
	for _, rec := range m.draftJobs {
		if rec.job.Status == "running" {
			runningCount++
		}
	}
	if runningCount >= maxConcurrentDraftJobs {
		m.mu.Unlock()
		jobCancel()
		return protocol.CoworkerDraftJob{}, fmt.Errorf("%w: too many coworker drafts already running (max %d)", ErrConflict, maxConcurrentDraftJobs)
	}
	m.draftJobs[jobID] = &draftJobRecord{
		job:    job,
		cancel: jobCancel,
	}
	m.pruneDraftJobsLocked()
	m.mu.Unlock()

	m.emitDraftJobUpdated(job, false)

	reqCopy := protocol.AIDraftCoworkerRequest{
		Prompt:    prompt,
		CLI:       cli,
		Model:     model,
		ScopeRoot: normScope,
	}
	m.wg.Add(1)
	go m.runAIDraftJob(jobCtx, jobID, reqCopy)
	return job, nil
}

func (m *Manager) runAIDraftJob(ctx context.Context, jobID string, req protocol.AIDraftCoworkerRequest) {
	defer m.wg.Done()

	detail, err := m.AIDraftCoworker(ctx, req)
	if err != nil {
		m.mu.Lock()
		rec, exists := m.draftJobs[jobID]
		if !exists || rec.job.Status == "cancelled" {
			m.mu.Unlock()
			return
		}
		if rec.cancel != nil {
			rec.cancel()
			rec.cancel = nil
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			cancelledJob := rec.job
			cancelledJob.Status = "cancelled"
			cancelledJob.UpdatedAt = time.Now().Unix()
			delete(m.draftJobs, jobID)
			m.mu.Unlock()
			m.emitDraftJobUpdated(cancelledJob, true)
			return
		}
		rec.job.Status = "failed"
		rec.job.Error = err.Error()
		rec.job.UpdatedAt = time.Now().Unix()
		failedJob := rec.job
		m.mu.Unlock()
		m.emitDraftJobUpdated(failedJob, false)
		return
	}

	created, createErr := m.createDraftedCoworkerWithDedup(req.ScopeRoot, detail)
	if createErr != nil {
		m.mu.Lock()
		rec, exists := m.draftJobs[jobID]
		if !exists || rec.job.Status == "cancelled" {
			m.mu.Unlock()
			return
		}
		if rec.cancel != nil {
			rec.cancel()
			rec.cancel = nil
		}
		rec.job.Status = "failed"
		rec.job.Error = createErr.Error()
		rec.job.UpdatedAt = time.Now().Unix()
		failedJob := rec.job
		m.mu.Unlock()
		m.emitDraftJobUpdated(failedJob, false)
		return
	}

	m.mu.Lock()
	rec, exists := m.draftJobs[jobID]
	if !exists || rec.job.Status == "cancelled" {
		m.mu.Unlock()
		m.emitRosterUpdated(created.Summary.ScopeRoot)
		return
	}
	if rec.cancel != nil {
		rec.cancel()
		rec.cancel = nil
	}
	summaryCopy := created.Summary
	completedJob := rec.job
	completedJob.Status = "completed"
	completedJob.Error = ""
	completedJob.Coworker = &summaryCopy
	completedJob.UpdatedAt = time.Now().Unix()
	delete(m.draftJobs, jobID)
	m.mu.Unlock()

	m.emitRosterUpdated(created.Summary.ScopeRoot)
	m.emitDraftJobUpdated(completedJob, false)
}

func (m *Manager) createDraftedCoworkerWithDedup(scopeRoot string, detail protocol.CoworkerDetail) (protocol.CoworkerDetail, error) {
	baseID := strings.TrimSpace(detail.Summary.ID)
	for attempt := 0; attempt < 20; attempt++ {
		candidateID := baseID
		if attempt > 0 {
			suffix := fmt.Sprintf("-%d", attempt+1)
			maxBase := 48 - len(suffix)
			if len(baseID) > maxBase {
				candidateID = strings.TrimRight(baseID[:maxBase], "-_") + suffix
			} else {
				candidateID = baseID + suffix
			}
		}
		created, err := m.roster.Create(protocol.CreateCoworkerRequest{
			ID:          candidateID,
			ScopeRoot:   scopeRoot,
			Name:        detail.Summary.Name,
			Title:       detail.Summary.Title,
			Avatar:      detail.Summary.Avatar,
			Color:       detail.Summary.Color,
			Description: detail.Summary.Description,
			Runtime:     detail.Summary.Runtime,
			Permissions: detail.Summary.Permissions,
			Skills:      detail.Summary.Skills,
			SoulMD:      detail.SoulMD,
		})
		if err == nil {
			return created, nil
		}
		if !errors.Is(err, ErrConflict) {
			return protocol.CoworkerDetail{}, err
		}
	}
	return protocol.CoworkerDetail{}, fmt.Errorf("%w: could not allocate unique coworker id for %q", ErrConflict, baseID)
}

// CancelCoworkerDraft cancels an in-flight background AI Coworker draft job.
func (m *Manager) CancelCoworkerDraft(jobID string) (*protocol.CoworkerDraftJob, error) {
	if m.isReadOnly() {
		return nil, fmt.Errorf("%w: machine is in read-only mode", ErrReadOnly)
	}
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil, fmt.Errorf("%w: job_id is required", ErrInvalidInput)
	}
	m.mu.Lock()
	rec, ok := m.draftJobs[jobID]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: draft job %q not found", ErrNotFound, jobID)
	}
	cancelFn := rec.cancel
	rec.cancel = nil
	rec.job.Status = "cancelled"
	rec.job.UpdatedAt = time.Now().Unix()
	cancelled := rec.job
	delete(m.draftJobs, jobID)
	m.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	m.emitDraftJobUpdated(cancelled, true)
	return &cancelled, nil
}

// DismissCoworkerDraft removes a non-running (e.g. failed) draft job card from the machine.
func (m *Manager) DismissCoworkerDraft(jobID string) error {
	if m.isReadOnly() {
		return fmt.Errorf("%w: machine is in read-only mode", ErrReadOnly)
	}
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return fmt.Errorf("%w: job_id is required", ErrInvalidInput)
	}
	m.mu.Lock()
	rec, ok := m.draftJobs[jobID]
	if !ok {
		m.mu.Unlock()
		return nil
	}
	if rec.job.Status == "running" {
		m.mu.Unlock()
		return fmt.Errorf("%w: draft job %q is still running; cancel it first", ErrConflict, jobID)
	}
	removed := rec.job
	delete(m.draftJobs, jobID)
	m.mu.Unlock()

	m.emitDraftJobUpdated(removed, true)
	return nil
}

// ListDraftJobs returns all active and retained (failed) AI draft jobs, newest first.
func (m *Manager) ListDraftJobs() []protocol.CoworkerDraftJob {
	m.mu.Lock()
	out := make([]protocol.CoworkerDraftJob, 0, len(m.draftJobs))
	for _, rec := range m.draftJobs {
		out = append(out, rec.job)
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt > out[j].StartedAt
		}
		return out[i].JobID > out[j].JobID
	})
	return out
}

func (m *Manager) pruneDraftJobsLocked() {
	if len(m.draftJobs) <= maxRetainedDraftJobs {
		return
	}
	var nonRunning []string
	for id, rec := range m.draftJobs {
		if rec.job.Status != "running" {
			nonRunning = append(nonRunning, id)
		}
	}
	sort.Slice(nonRunning, func(i, j int) bool {
		return m.draftJobs[nonRunning[i]].job.UpdatedAt < m.draftJobs[nonRunning[j]].job.UpdatedAt
	})
	for _, id := range nonRunning {
		if len(m.draftJobs) <= maxRetainedDraftJobs {
			break
		}
		delete(m.draftJobs, id)
	}
}

func (m *Manager) emitDraftJobUpdated(job protocol.CoworkerDraftJob, removed bool) {
	if m.onEvent == nil {
		return
	}
	m.onEvent(protocol.EventCoworkerDraftJobUpdated, protocol.CoworkerDraftJobEvent{
		MachineID: m.machineID,
		Job:       job,
		Removed:   removed,
	})
}

func (m *Manager) resolveRuntimeWorkspaces(room protocol.WorkroomSummary, member protocol.WorkroomMember, cli string) (primaryDir string, additionalDirs []string, isMemberRO bool, scratchDir string, err error) {
	if len(room.Workspaces) == 0 {
		scratchDir = filepath.Join(m.globalDir, "workrooms", room.ID, "scratch")
		if mkErr := os.MkdirAll(scratchDir, 0o700); mkErr != nil {
			return "", nil, false, "", fmt.Errorf("create room scratch dir: %w", mkErr)
		}
		return scratchDir, nil, false, scratchDir, nil
	}

	primaryIdx := 0
	for i, ws := range room.Workspaces {
		if ws.IsPrimary {
			primaryIdx = i
			break
		}
	}

	primaryWS := room.Workspaces[primaryIdx]
	primaryDir = effectiveMountPath(primaryWS)
	if primaryDir == "" {
		return "", nil, false, "", fmt.Errorf("%w: primary workspace mount path is empty", ErrInvalidInput)
	}

	// Member is read-only if all mounted workspaces are effectively "ro" for this member.
	anyRW := false
	for _, ws := range room.Workspaces {
		if effectiveMemberMountAccess(ws, member) == WorkspaceAccessRW {
			anyRW = true
			break
		}
	}
	isMemberRO = !anyRW

	cliLower := strings.ToLower(strings.TrimSpace(cli))
	switch cliLower {
	case "codex":
		// For codex, pass all effectively rw mounts as writableRoots.
		for _, ws := range room.Workspaces {
			if effectiveMemberMountAccess(ws, member) == WorkspaceAccessRW {
				if p := effectiveMountPath(ws); p != "" {
					additionalDirs = append(additionalDirs, p)
				}
			}
		}
	case "agy":
		// For agy, pass secondary mount paths as --add-dir metadata.
		for i, ws := range room.Workspaces {
			if i == primaryIdx {
				continue
			}
			if p := effectiveMountPath(ws); p != "" {
				additionalDirs = append(additionalDirs, p)
			}
		}
	}
	return primaryDir, additionalDirs, isMemberRO, "", nil
}

func (m *Manager) buildRuntimePatch(detail protocol.CoworkerDetail, cli string, isMemberRO bool, additionalDirs []string) runtime.ConfigPatch {
	patch := runtime.ConfigPatch{
		UseBotBroker:   true,
		AdditionalDirs: additionalDirs,
	}

	if model := strings.TrimSpace(detail.Summary.Runtime.Model); model != "" {
		if m.guard == nil || m.guard.ValidateModel(cli, model) == nil {
			patch.Model = &model
		}
	}
	if effort := strings.TrimSpace(detail.Summary.Runtime.Effort); effort != "" {
		patch.Effort = &effort
	}
	if agentMode := strings.TrimSpace(detail.Summary.Runtime.AgentMode); agentMode != "" {
		if m.guard == nil || m.guard.ValidateAgentMode(cli, agentMode) == nil {
			patch.AgentMode = &agentMode
		}
	}

	if isMemberRO {
		roPerm := "read-only"
		patch.PermissionMode = &roPerm
		patch.AutoApproveTools = false
		patch.ToolApprovalMode = runtime.ToolApprovalNone
		if patch.AgentMode != nil && strings.EqualFold(strings.TrimSpace(*patch.AgentMode), "auto") {
			patch.AgentMode = nil
		}
		return patch
	}

	switch detail.Summary.Permissions.CLIPermission {
	case PermissionFullAccess:
		if m.guard == nil || m.guard.AllowFullAccess(cli) {
			full := PermissionFullAccess
			patch.PermissionMode = &full
			patch.AutoApproveTools = true
			patch.ToolApprovalMode = runtime.ToolApprovalAll
		} else {
			def := PermissionDefault
			patch.PermissionMode = &def
			patch.AutoApproveTools = true
			patch.ToolApprovalMode = runtime.ToolApprovalAll
		}
	case PermissionWorkspaceWrite:
		def := PermissionDefault
		patch.PermissionMode = &def
		patch.AutoApproveTools = true
		patch.ToolApprovalMode = runtime.ToolApprovalAll
	default:
		def := PermissionDefault
		patch.PermissionMode = &def
	}
	return patch
}

func (m *Manager) unreadAddressedMessages(room protocol.WorkroomSummary, coworkerID string, limit int) ([]protocol.WorkroomMessage, error) {
	if limit <= 0 {
		limit = MaxMessagePageLimit
	}
	member, err := m.store.GetWorkroomMember(room.ID, coworkerID)
	if err != nil {
		return nil, err
	}
	cursor := member.LastReadMsgID
	out := make([]protocol.WorkroomMessage, 0, minInt(limit, MaxMessagePageLimit))
	for {
		batch, err := m.store.MessagesAfterID(room.ID, cursor, MaxMessagePageLimit)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		for _, msg := range batch {
			cursor = msg.ID
			if isMessageAddressedTo(room, msg, coworkerID) {
				out = append(out, msg)
				if len(out) >= limit {
					return out, nil
				}
			}
		}
		if len(batch) < MaxMessagePageLimit {
			break
		}
	}
	return out, nil
}

// isCoworkerTriggeredBatch returns true only when at least one message in the batch
// came from a coworker and none came from the Owner (Owner and system messages must
// not charge the autonomous turn fuse).
func isCoworkerTriggeredBatch(msgs []protocol.WorkroomMessage) bool {
	hasCoworker := false
	for _, msg := range msgs {
		switch msg.SenderType {
		case SenderTypeOwner:
			return false
		case SenderTypeCoworker:
			hasCoworker = true
		}
	}
	return hasCoworker
}

func primaryWorkspaceDir(room protocol.WorkroomSummary) string {
	if len(room.Workspaces) == 0 {
		return ""
	}
	for _, ws := range room.Workspaces {
		if ws.IsPrimary {
			return effectiveMountPath(ws)
		}
	}
	return effectiveMountPath(room.Workspaces[0])
}

func (m *Manager) roomTokenDir() string {
	return filepath.Join(m.globalDir, "workrooms", "_tokens")
}

// writeRoomTokenFile writes a 0600 per-room token file inside a 0700 directory,
// refusing symlinks at both the directory and leaf file level.
func (m *Manager) writeRoomTokenFile(roomID, token string) (string, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return "", err
	}
	workroomsDir := filepath.Join(m.globalDir, "workrooms")
	if err := ensureDirNoSymlink(workroomsDir); err != nil {
		return "", err
	}
	tokenDir := m.roomTokenDir()
	if err := ensureDirNoSymlink(tokenDir); err != nil {
		return "", err
	}
	target := filepath.Join(tokenDir, roomID+".tok")
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", fmt.Errorf("symlink or non-regular token file not permitted at %q", target)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}

	tmp, err := os.CreateTemp(tokenDir, ".tok-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if _, err := tmp.WriteString(token + "\n"); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	_ = os.Chmod(target, 0o600)
	return target, nil
}

// CleanupRoomTokenFile removes a workroom's local UDS token file if present.
func (m *Manager) CleanupRoomTokenFile(roomID string) {
	if ValidateRoomID(roomID) != nil {
		return
	}
	target := filepath.Join(m.roomTokenDir(), roomID+".tok")
	if fi, err := os.Lstat(target); err == nil && fi.Mode().IsRegular() {
		_ = os.Remove(target)
	}
}

func (m *Manager) cleanupStaleRoomTokenFiles(keepRoomIDs map[string]bool) {
	dir := m.roomTokenDir()
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".tok") {
			continue
		}
		roomID := strings.TrimSuffix(name, ".tok")
		if keepRoomIDs[roomID] {
			continue
		}
		full := filepath.Join(dir, name)
		if fi, statErr := os.Lstat(full); statErr == nil && fi.Mode().IsRegular() {
			_ = os.Remove(full)
		}
	}
}

func ensureDirNoSymlink(dir string) error {
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink directory not permitted at %q", dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("expected directory at %q", dir)
		}
		_ = os.Chmod(dir, 0o700)
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)
	return nil
}

func (m *Manager) extractFinalAssistantText(key runtime.SessionKey, room protocol.WorkroomSummary, member protocol.WorkroomMember) string {
	if m.rt == nil {
		return ""
	}
	if md := strings.TrimSpace(m.rt.LastCompletedMarkdown(key.AgentType, key.SessionID)); md != "" {
		return md
	}
	primaryDir := ""
	if len(room.Workspaces) > 0 {
		primaryDir = effectiveMountPath(room.Workspaces[0])
		for _, ws := range room.Workspaces {
			if ws.IsPrimary {
				primaryDir = effectiveMountPath(ws)
				break
			}
		}
	}
	live, rpcErr := m.rt.GetSessionLiveState(m.baseCtx(), key.AgentType, key.SessionID, primaryDir, false)
	if rpcErr != nil || live == nil {
		return ""
	}
	return extractLiveStateText(live)
}

func extractLiveStateText(live *protocol.SessionLiveState) string {
	if live == nil {
		return ""
	}
	var parts []string
	for _, seg := range live.LiveSegments {
		if t := strings.TrimSpace(seg.Markdown); t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) > 0 {
		return strings.TrimSpace(strings.Join(parts, "\n\n"))
	}
	return strings.TrimSpace(live.StreamingMarkdown)
}

func (m *Manager) baseCtx() context.Context {
	m.mu.Lock()
	ctx := m.ctx
	m.mu.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (m *Manager) emitWorkroomMessage(roomID string, msg protocol.WorkroomMessage) {
	if m.onEvent == nil {
		return
	}
	m.onEvent(protocol.EventWorkroomMessage, protocol.WorkroomMessageEvent{
		MachineID: m.machineID,
		RoomID:    roomID,
		Message:   msg,
	})
}

func (m *Manager) emitWorkroomUpdated(room protocol.WorkroomSummary) {
	if m.onEvent == nil {
		return
	}
	_, needsBoss, _ := m.store.ListWorkrooms("", false)
	m.onEvent(protocol.EventWorkroomUpdated, protocol.WorkroomUpdatedEvent{
		MachineID:      m.machineID,
		Workroom:       room,
		NeedsBossCount: needsBoss,
	})
}

func (m *Manager) emitMemberStatus(roomID string, member protocol.WorkroomMember) {
	if m.onEvent == nil {
		return
	}
	m.onEvent(protocol.EventWorkroomMemberStatus, protocol.WorkroomMemberStatusEvent{
		MachineID: m.machineID,
		RoomID:    roomID,
		Member:    member,
	})
}

func (m *Manager) notifyOwner(roomID, title, body string) {
	if m.onNotifyOwner != nil {
		m.onNotifyOwner(roomID, title, body)
	}
}

// --- Addressing & Recipient Helpers ---

func normalizeAndValidateRecipients(room protocol.WorkroomSummary, senderType, senderID string, raw []string) ([]string, error) {
	memberSet := make(map[string]struct{}, len(room.Members))
	for _, m := range room.Members {
		memberSet[m.CoworkerID] = struct{}{}
	}

	if len(raw) == 0 {
		if senderType == SenderTypeOwner {
			// Room Lead proxy routing for unaddressed Owner messages.
			if room.LeadCoworkerID != "" {
				return []string{room.LeadCoworkerID}, nil
			}
			if len(room.Members) == 1 {
				return []string{room.Members[0].CoworkerID}, nil
			}
			return []string{"@all"}, nil
		}
		return []string{}, nil
	}

	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		var norm string
		switch lower {
		case "@all", "all":
			norm = "@all"
		case "@owner", "owner":
			norm = "@owner"
		default:
			id := strings.TrimPrefix(trimmed, "@")
			if err := ValidateCoworkerID(id); err != nil {
				return nil, fmt.Errorf("%w: invalid recipient %q", ErrInvalidInput, r)
			}
			if _, ok := memberSet[id]; !ok {
				return nil, fmt.Errorf("%w: recipient %q is not a member of workroom %q", ErrInvalidInput, id, room.ID)
			}
			norm = id
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	if len(out) == 0 && senderType == SenderTypeCoworker {
		return nil, fmt.Errorf("%w: at least one valid recipient is required", ErrInvalidInput)
	}
	return out, nil
}

func containsOwnerRecipient(recipients []string) bool {
	for _, r := range recipients {
		if r == "@owner" || r == "owner" {
			return true
		}
	}
	return false
}

func isMessageAddressedTo(room protocol.WorkroomSummary, msg protocol.WorkroomMessage, coworkerID string) bool {
	if msg.Kind == MessageKindContextRefresh {
		return false
	}
	if msg.SenderType == SenderTypeCoworker && msg.SenderID == coworkerID {
		return false
	}
	if len(msg.Recipients) == 0 {
		if msg.SenderType == SenderTypeOwner {
			if room.LeadCoworkerID != "" {
				return coworkerID == room.LeadCoworkerID
			}
			return true
		}
		return false
	}
	for _, r := range msg.Recipients {
		if r == "@all" || r == "all" {
			return true
		}
		if strings.TrimPrefix(r, "@") == coworkerID {
			return true
		}
	}
	return false
}

func resolveDeliveryTargets(room protocol.WorkroomSummary, msg protocol.WorkroomMessage) []string {
	targets := make([]string, 0, len(room.Members))
	for _, mem := range room.Members {
		if isMessageAddressedTo(room, msg, mem.CoworkerID) {
			targets = append(targets, mem.CoworkerID)
		}
	}
	return targets
}

// --- AI Draft Parsing Helpers ---

func buildAIDraftPrompt(userPrompt string) string {
	return fmt.Sprintf(`You are drafting a Hydra AI Coworker blueprint from the Owner's description.
Return ONLY a single valid JSON object (no surrounding commentary) with these fields:
{
  "id": "lowercase-slug",
  "name": "Display Name",
  "title": "Short Role Title",
  "avatar": "2-letter initials",
  "color": "#6366f1",
  "description": "One-sentence summary of this coworker's expertise",
  "cli_permission": "default" | "workspace-write" | "full-access",
  "skills": ["skill-1", "skill-2"],
  "soul_md": "# Role Name\n\nFull markdown SOUL.md instructions..."
}

Owner request:
%s`, userPrompt)
}

var (
	jsonFenceRe = regexp.MustCompile("(?s)```(?:json)?\\s*(\\{.*?\\})\\s*```")
	slugCleanRe = regexp.MustCompile(`[^a-z0-9_-]+`)
)

func parseAIDraftOutput(raw, cli, model string) (protocol.CoworkerDetail, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: AI draft returned empty output", ErrInvalidInput)
	}
	jsonPayload := trimmed
	if m := jsonFenceRe.FindStringSubmatch(trimmed); len(m) == 2 {
		jsonPayload = m[1]
	} else if start := strings.Index(trimmed, "{"); start >= 0 {
		if end := strings.LastIndex(trimmed, "}"); end > start {
			jsonPayload = trimmed[start : end+1]
		}
	}

	var parsed struct {
		ID            string   `json:"id"`
		Name          string   `json:"name"`
		Title         string   `json:"title"`
		Avatar        string   `json:"avatar"`
		Color         string   `json:"color"`
		Description   string   `json:"description"`
		CLIPermission string   `json:"cli_permission"`
		Skills        []string `json:"skills"`
		SoulMD        string   `json:"soul_md"`
	}
	if err := json.Unmarshal([]byte(jsonPayload), &parsed); err != nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: parse AI draft JSON: %v", ErrInvalidInput, err)
	}

	name := strings.TrimSpace(parsed.Name)
	if name == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: AI draft missing name", ErrInvalidInput)
	}

	id := strings.ToLower(strings.TrimSpace(parsed.ID))
	if id == "" {
		id = strings.ToLower(strings.ReplaceAll(name, " ", "-"))
	}
	id = slugCleanRe.ReplaceAllString(id, "-")
	id = strings.Trim(id, "-_")
	if len(id) > 48 {
		id = id[:48]
	}
	if err := ValidateCoworkerID(id); err != nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: AI draft produced invalid id %q", ErrInvalidInput, parsed.ID)
	}

	perm, err := NormalizeCLIPermission(parsed.CLIPermission)
	if err != nil {
		perm = PermissionDefault
	}
	soul := strings.TrimSpace(parsed.SoulMD)
	if soul == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: AI draft missing soul_md", ErrInvalidInput)
	}

	return protocol.CoworkerDetail{
		Summary: protocol.CoworkerSummary{
			ID:          id,
			Name:        name,
			Title:       strings.TrimSpace(parsed.Title),
			Avatar:      strings.TrimSpace(parsed.Avatar),
			Color:       strings.TrimSpace(parsed.Color),
			Description: strings.TrimSpace(parsed.Description),
			Runtime: protocol.CoworkerRuntimeSpec{
				CLI:   cli,
				Model: model,
			},
			Permissions: protocol.CoworkerPermissionsSpec{
				CLIPermission: perm,
			},
			Skills:      sanitizeSkills(parsed.Skills),
			TrustStatus: TrustStatusTrusted,
			SoulPreview: SoulPreview(soul),
		},
		SoulMD: soul,
	}, nil
}

// IsCoworkerSession reports whether (agentType, sessionID) belongs to a Coworker
// Workroom member or an ephemeral AI Coworker draft session so watcher.Manager
// keeps it classified as an automated/bot session out of the human Inbox & Projects.
func (m *Manager) IsCoworkerSession(agentType, sessionID string) bool {
	if m == nil {
		return false
	}
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)
	if agentType == "" || sessionID == "" {
		return false
	}
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	_, inRoom := m.sessionIndex[key]
	_, inDraft := m.draftSessions[key]
	_, knownDraft := m.knownDraftSessions[key]
	m.mu.Unlock()
	if inRoom || inDraft || knownDraft {
		return true
	}
	if m.store != nil {
		if ok, err := m.store.IsKnownSession(agentType, sessionID); err == nil && ok {
			return true
		}
	}
	return false
}

// IsInternalPath reports whether projectPath lies inside Hydra's internal Coworker
// workspace directories (<globalDir>/workrooms/ or <globalDir>/workroom-worktrees/).
func (m *Manager) IsInternalPath(projectPath string) bool {
	if m == nil || strings.TrimSpace(projectPath) == "" || strings.TrimSpace(m.globalDir) == "" {
		return false
	}
	cleanTarget := filepath.Clean(projectPath)
	resolvedTarget := cleanTarget
	if eval, err := filepath.EvalSymlinks(cleanTarget); err == nil {
		resolvedTarget = filepath.Clean(eval)
	}
	cleanGlobal := filepath.Clean(m.globalDir)
	roots := []string{
		filepath.Join(cleanGlobal, "workrooms"),
		filepath.Join(cleanGlobal, workroomWorktreesDirName),
	}
	if eval, err := filepath.EvalSymlinks(cleanGlobal); err == nil {
		resolvedGlobal := filepath.Clean(eval)
		if resolvedGlobal != cleanGlobal {
			roots = append(roots,
				filepath.Join(resolvedGlobal, "workrooms"),
				filepath.Join(resolvedGlobal, workroomWorktreesDirName),
			)
		}
	}
	for _, root := range roots {
		if isPathWithin(root, cleanTarget) || isPathWithin(root, resolvedTarget) {
			return true
		}
	}
	return false
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
