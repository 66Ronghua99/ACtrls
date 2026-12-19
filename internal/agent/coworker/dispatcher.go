package coworker

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/promptinput"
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
	IsSessionBusy(agentType, sessionID string) bool
	OverlaySummary(agentType, sessionID string) (runtime.SessionOverlay, bool)
	PendingInteractions(agentType, sessionID string) []protocol.PendingInteraction
	GetSessionLiveState(ctx context.Context, agentType, sessionID, projectPath string, openIfInactive bool) (*protocol.SessionLiveState, *protocol.RPCError)
	LastCompletedMarkdown(agentType, sessionID string) string
	CachedImageSupport(agentType string) (supported bool, known bool)
	AddTurnFinishedListener(fn func(key runtime.SessionKey, err error))
	AddInteractionRequestedListener(fn func(key runtime.SessionKey, item protocol.PendingInteraction))
	AddInteractionResolvedListener(fn func(key runtime.SessionKey, interactionID string))
}

const (
	defaultTurnStallTimeout   = 10 * time.Minute
	defaultAbortSettleTimeout = 2 * time.Second
)

// Compile-time check that *runtime.Manager implements RuntimeBridge.
var _ RuntimeBridge = (*runtime.Manager)(nil)

// ManagerConfig configures the Coworker Workroom orchestrator.
type ManagerConfig struct {
	MachineID             string
	GlobalDir             string
	SockPath              string
	HydraBin              string
	TurnStallTimeout       time.Duration
	TurnStallPollInterval  time.Duration
	AbortSettleTimeout     time.Duration
	EphemeralImageTTL      time.Duration
	EphemeralImageMaxBytes int
	Store                  *Store
	Roster                 *Roster
	Runtime                RuntimeBridge
	Files                  promptinput.ContextFileResolver
	Guard                  *guard.Guard
	OnEvent               func(eventType string, payload any)
	OnNotifyOwner         func(roomID, title, body string)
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
	turnGen              uint64
	turnStartedAt        time.Time
	turnWatchCancel      context.CancelFunc
	sentInCurrentTurn    int
	explicitIdle         bool
	nudgeAttempted       bool
	watchdogTurn         bool
	aborted              bool
	sessionKey           runtime.SessionKey
}

// Manager orchestrates persistent Coworker sessions, Addressed Actor Mailboxes,
// and unattended Workroom safeguards.
type Manager struct {
	machineID             string
	globalDir             string
	sockPath              string
	hydraBin              string
	internalRoots         []string
	turnStallTimeout       time.Duration
	turnStallPollInterval  time.Duration
	abortSettleTimeout     time.Duration
	ephemeralImageTTL      time.Duration
	ephemeralImageMaxBytes int
	nowFn                  func() time.Time
	store                  *Store
	roster                 *Roster
	rt                     RuntimeBridge
	files                  promptinput.ContextFileResolver
	guard                  *guard.Guard
	onEvent                func(eventType string, payload any)
	onNotifyOwner          func(roomID, title, body string)

	mu                       sync.Mutex
	ctx                      context.Context
	cancel                   context.CancelFunc
	wg                       sync.WaitGroup
	listenersAttached        bool
	readOnly                 bool
	members                  map[memberKey]*memberTurnState
	sessionIndex             map[runtime.SessionKey]memberKey
	knownSessions            map[runtime.SessionKey]struct{}
	knownSessionsHydrated    bool
	pendingCreates           int
	earlyTurnFinished        map[runtime.SessionKey]error
	earlyInteractions        map[runtime.SessionKey][]protocol.PendingInteraction
	draftSessions            map[runtime.SessionKey]chan draftTurnResult
	knownDraftSessions       map[runtime.SessionKey]struct{}
	draftJobs                map[string]*draftJobRecord
	ephemeralImages             map[int64]*ephemeralImageEntry
	ephemeralImageTotalBytes    int
	ephemeralImageReservedBytes int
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
	stallTimeout := cfg.TurnStallTimeout
	if stallTimeout <= 0 {
		stallTimeout = defaultTurnStallTimeout
	}
	stallPoll := cfg.TurnStallPollInterval
	if stallPoll <= 0 {
		stallPoll = stallTimeout / 4
		if stallPoll > 15*time.Second {
			stallPoll = 15 * time.Second
		}
		if stallPoll < 50*time.Millisecond {
			stallPoll = 50 * time.Millisecond
		}
	}
	abortSettle := cfg.AbortSettleTimeout
	if abortSettle <= 0 {
		abortSettle = defaultAbortSettleTimeout
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	readOnly := cfg.Guard != nil && cfg.Guard.Mode() == config.ModeReadOnly
	cleanGlobal := filepath.Clean(globalDir)
	mgr := &Manager{
		machineID:             strings.TrimSpace(cfg.MachineID),
		globalDir:             cleanGlobal,
		sockPath:              filepath.Clean(sockPath),
		hydraBin:              resolveHydraBinary(cfg.HydraBin),
		internalRoots:         computeInternalRoots(cleanGlobal),
		turnStallTimeout:       stallTimeout,
		turnStallPollInterval:  stallPoll,
		abortSettleTimeout:     abortSettle,
		ephemeralImageTTL:      cfg.EphemeralImageTTL,
		ephemeralImageMaxBytes: cfg.EphemeralImageMaxBytes,
		store:                  cfg.Store,
		roster:                 cfg.Roster,
		rt:                     cfg.Runtime,
		files:                  cfg.Files,
		guard:                  cfg.Guard,
		onEvent:                cfg.OnEvent,
		onNotifyOwner:          cfg.OnNotifyOwner,
		ctx:                    baseCtx,
		cancel:                 cancel,
		readOnly:               readOnly,
		members:                make(map[memberKey]*memberTurnState),
		sessionIndex:           make(map[runtime.SessionKey]memberKey),
		knownSessions:          make(map[runtime.SessionKey]struct{}),
		earlyTurnFinished:      make(map[runtime.SessionKey]error),
		earlyInteractions:      make(map[runtime.SessionKey][]protocol.PendingInteraction),
		draftSessions:          make(map[runtime.SessionKey]chan draftTurnResult),
		knownDraftSessions:     make(map[runtime.SessionKey]struct{}),
		draftJobs:              make(map[string]*draftJobRecord),
		ephemeralImages:        make(map[int64]*ephemeralImageEntry),
	}
	mgr.hydrateKnownSessions()
	return mgr, nil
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

	m.hydrateKnownSessions()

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
				var rehydratedGen uint64
				if wasActive {
					st.inFlight = true
					st.turnGen++
					st.turnStartedAt = time.Now()
					rehydratedGen = st.turnGen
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
					// Still active after rehydration: protect with stall watchdog too.
					m.startTurnStallWatch(mk, key, rehydratedGen)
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
	m.clearAllEphemeralImages()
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

	preTargets := resolveDeliveryTargets(room, protocol.WorkroomMessage{
		RoomID:     room.ID,
		SenderType: in.SenderType,
		SenderID:   in.SenderID,
		Recipients: recipients,
		Kind:       kind,
	})

	storedAttachments, resolvedImages, imgReservation, err := m.validateAndPrepareMessageAttachments(room, preTargets, in.Attachments)
	if err != nil {
		return protocol.WorkroomMessage{}, protocol.WorkroomSummary{}, err
	}
	defer imgReservation.release()

	msg, err := m.store.AppendMessage(protocol.WorkroomMessage{
		RoomID:      room.ID,
		SenderType:  in.SenderType,
		SenderID:    in.SenderID,
		Recipients:  recipients,
		Kind:        kind,
		RefMsgID:    in.RefMsgID,
		BodyMD:      body,
		Attachments: storedAttachments,
	})
	if err != nil {
		return protocol.WorkroomMessage{}, protocol.WorkroomSummary{}, err
	}

	// Atomically promote reserved capacity into the ephemeral in-memory image pool
	// strictly BEFORE scheduling any delivery so concurrent deliverTurn goroutines
	// never observe a missing entry and concurrent PostMessage calls cannot bypass the cap.
	targets := resolveDeliveryTargets(room, msg)
	imgReservation.commit(room.ID, msg.ID, resolvedImages, targets)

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

	scheduledAny := false
	if room.Status == WorkroomStatusActive && !m.isReadOnly() {
		coworkerTriggered := in.SenderType == SenderTypeCoworker
		for _, targetID := range targets {
			m.scheduleDelivery(room.ID, targetID, coworkerTriggered)
			scheduledAny = true
		}
	}

	// Re-read room after synchronous scheduleDelivery transitions so neither
	// workroom.updated nor PostWorkroomMessageResponse can carry a stale pre-wakeup
	// "idle" member snapshot that clobbers the live "running" status on clients.
	if scheduledAny {
		if freshRoom, ferr := m.store.GetWorkroom(room.ID); ferr == nil {
			room = freshRoom
		}
	}
	if roomUpdated {
		m.emitWorkroomUpdated(room)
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
		m.releaseEphemeralImagesForTarget(unread, coworkerID)
		if updatedMember, gerr := m.store.GetWorkroomMember(roomID, coworkerID); gerr == nil {
			m.emitMemberStatus(roomID, updatedMember)
		}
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

// AbortMember cancels an in-flight turn for a Workroom member. If the underlying
// runtime session is unresponsive to cooperative cancellation (e.g. a wedged background
// subprocess), it closes and archives the wedged session so the member gets a clean session.
// When the room is active and unread messages are waiting in the member's mailbox,
// they are automatically drained after abort settlement.
func (m *Manager) AbortMember(ctx context.Context, roomID, coworkerID string) (protocol.WorkroomMember, error) {
	return m.abortMemberInternal(ctx, roomID, coworkerID, true)
}

func (m *Manager) abortMemberInternal(ctx context.Context, roomID, coworkerID string, drainUnread bool) (protocol.WorkroomMember, error) {
	member, err := m.store.GetWorkroomMember(roomID, coworkerID)
	if err != nil {
		return protocol.WorkroomMember{}, err
	}
	mk := memberKey{roomID: roomID, coworkerID: coworkerID}
	m.mu.Lock()
	st := m.ensureMemberStateLocked(mk)
	m.stopTurnStallWatchLocked(st)
	wasActive := st.inFlight || member.Status == MemberStatusRunning || member.Status == MemberStatusWaitingInput
	if wasActive {
		st.aborted = true
	}
	st.turnGen++
	// Keep inFlight=true while CancelTurn settles so concurrent scheduleDelivery calls
	// cannot race into SendPrompt and hit SESSION_BUSY.
	st.inFlight = true
	m.mu.Unlock()

	if m.rt != nil && member.SessionID != "" && member.SessionAgentType != "" {
		key := runtime.SessionKey{AgentType: member.SessionAgentType, SessionID: member.SessionID}
		cancelErr := m.rt.CancelTurn(ctx, key.AgentType, key.SessionID)

		// Wait briefly for cooperative cancel to settle in runtime.Manager.
		settleTimeout := m.abortSettleTimeout
		if settleTimeout <= 0 {
			settleTimeout = defaultAbortSettleTimeout
		}
		if cancelErr == nil && m.rt.IsSessionBusy(key.AgentType, key.SessionID) {
			deadline := time.Now().Add(settleTimeout)
			for m.rt.IsSessionBusy(key.AgentType, key.SessionID) && time.Now().Before(deadline) {
				if ctx != nil && ctx.Err() != nil {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
		}

		// If the runtime session is STILL busy (CLI ignored session/cancel, e.g. hung
		// background child process), force-close and archive the wedged session so
		// future turns start clean instead of hanging or failing on the wedged session.
		if cancelErr != nil || m.rt.IsSessionBusy(key.AgentType, key.SessionID) {
			m.mu.Lock()
			if cur, ok := m.sessionIndex[key]; ok && cur == mk {
				delete(m.sessionIndex, key)
			}
			m.mu.Unlock()
			m.rt.CloseSession(context.Background(), key.AgentType, key.SessionID)
			_ = m.store.ArchiveActiveMemberSession(roomID, coworkerID, "Previous session was aborted after becoming unresponsive and was reset.")
		}
	}

	idle := MemberStatusIdle
	emptyErr := ""
	updated, err := m.store.UpdateWorkroomMember(roomID, coworkerID, MemberPatch{
		Status:    &idle,
		LastError: &emptyErr,
	})
	m.mu.Lock()
	if cur, ok := m.members[mk]; ok {
		cur.inFlight = false
		cur.nudgeAttempted = false
		cur.explicitIdle = false
	}
	m.mu.Unlock()
	if err != nil {
		return protocol.WorkroomMember{}, err
	}
	m.emitMemberStatus(roomID, updated)

	if drainUnread && !m.isReadOnly() {
		if freshRoom, rerr := m.store.GetWorkroom(roomID); rerr == nil && freshRoom.Status == WorkroomStatusActive {
			if unread, uerr := m.unreadAddressedMessages(freshRoom, coworkerID, MaxMessagePageLimit); uerr == nil && len(unread) > 0 {
				// Owner explicitly triggered recovery abort; drain queued unread messages immediately.
				m.scheduleDelivery(roomID, coworkerID, false)
			}
		}
	}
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
	st.turnGen++
	st.turnStartedAt = time.Now()
	st.sentInCurrentTurn = 0
	st.explicitIdle = false
	st.nudgeAttempted = false
	st.watchdogTurn = watchdogTurn
	st.aborted = false
	turnGen := st.turnGen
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
		m.deliverTurn(room, updatedMember, unread, handoffSummary, extraPrompt, turnGen)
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

func (m *Manager) deliverTurn(room protocol.WorkroomSummary, member protocol.WorkroomMember, unread []protocol.WorkroomMessage, handoffSummary, extraPrompt string, turnGen uint64) {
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

	// Collect in-memory images (truncating unread at message boundaries to stay within
	// per-turn caps) and resolve project_file references fresh from disk.
	var (
		batchUnread = unread
		batchImages []runtime.ResolvedImage
		batchFiles  []runtime.ResolvedFile
		formatOpts  InboxFormatOptions
	)
	if len(unread) > 0 {
		batchUnread, batchImages, batchFiles, formatOpts = m.collectBatchAttachments(room, unread, member.CoworkerID)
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
			HydraBin:         m.hydraBin,
			EffectiveCLI:     cli,
		})
		promptParts = append(promptParts, preamble)
	}
	if strings.TrimSpace(extraPrompt) != "" {
		promptParts = append(promptParts, strings.TrimSpace(extraPrompt))
	}
	if len(batchUnread) > 0 {
		promptParts = append(promptParts, FormatInboxBatchWithOptions(batchUnread, formatOpts))
	}
	promptText := strings.Join(promptParts, "\n\n")
	promptInput := runtime.PromptInput{
		Text:   promptText,
		Images: batchImages,
		Files:  batchFiles,
	}
	if !promptInput.HasContent() {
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
		sessionID, _, rpcErr = m.rt.CreateSession(ctx, cli, primaryDir, promptInput, patch)
		if rpcErr != nil {
			// Layer 2 cold-start guard: if the CLI handshake revealed image attachments are unsupported,
			// drop this member from the batch's pending image targets so subsequent plain-text recovery
			// turns are not stuck retrying the rejected image in an infinite loop.
			if len(batchImages) > 0 && isUnsupportedImageError(rpcErr) {
				m.releaseEphemeralImagesForTarget(batchUnread, member.CoworkerID)
			}
			// Watermark is intentionally NOT advanced on CreateSession failure.
			m.handleDeliveryError(room, member, errors.New(rpcErr.Message))
			return
		}
		if _, err := m.store.RecordMemberSession(room.ID, member.CoworkerID, cli, sessionID, handoffSummary); err != nil {
			m.rt.CloseSession(context.Background(), cli, sessionID)
			m.handleDeliveryError(room, member, fmt.Errorf("record member session: %w", err))
			return
		}
		m.recordKnownSession(cli, sessionID)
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

		rpcErr = m.rt.SendPrompt(ctx, cli, sessionID, primaryDir, promptInput, patch)
		if rpcErr != nil {
			m.mu.Lock()
			if st, ok := m.members[mk]; ok {
				st.delivering = false
				st.deferredTurnFinished = false
				st.deferredTurnErr = nil
			}
			m.mu.Unlock()
			if len(batchImages) > 0 && isUnsupportedImageError(rpcErr) {
				m.releaseEphemeralImagesForTarget(batchUnread, member.CoworkerID)
			}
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
	if len(batchUnread) > 0 {
		if _, advErr := m.store.AdvanceMemberWatermark(room.ID, member.CoworkerID, batchUnread[len(batchUnread)-1].ID); advErr == nil {
			m.releaseEphemeralImagesForTarget(batchUnread, member.CoworkerID)
			if updatedMember, gerr := m.store.GetWorkroomMember(room.ID, member.CoworkerID); gerr == nil {
				m.emitMemberStatus(room.ID, updatedMember)
			}
		}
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
		return
	}

	// Guard against hung/stalled turns where the runtime never returns session/prompt.
	m.startTurnStallWatch(mk, key, turnGen)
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
		m.stopTurnStallWatchLocked(st)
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
	if m.store != nil {
		leadID := ""
		if room, err := m.store.GetWorkroom(roomID); err == nil {
			leadID = room.LeadCoworkerID
		}
		member.UnreadCount = m.store.CountUnreadForMember(roomID, leadID, member.CoworkerID, member.LastReadMsgID)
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

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
