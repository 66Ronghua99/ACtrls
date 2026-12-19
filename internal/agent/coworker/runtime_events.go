package coworker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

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
	m.stopTurnStallWatchLocked(st)
	if st.aborted || !st.inFlight {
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
			st.turnGen++
			st.turnStartedAt = time.Now()
			nudgeGen := st.turnGen
			m.mu.Unlock()

			cliPrefix := m.buildMemberCLIPrefix(room.ID, member.CoworkerID)
			nudgePrompt := FormatSilentTurnNudge(room, member, cliPrefix)
			m.wg.Add(1)
			go func() {
				defer m.wg.Done()
				m.sendSameSessionFollowup(room, member, key, nudgePrompt, nudgeGen)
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

func (m *Manager) sendSameSessionFollowup(room protocol.WorkroomSummary, member protocol.WorkroomMember, key runtime.SessionKey, prompt string, turnGen uint64) {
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
		return
	}
	m.startTurnStallWatch(memberKey{roomID: room.ID, coworkerID: member.CoworkerID}, key, turnGen)
}

func (m *Manager) buildMemberCLIPrefix(roomID, coworkerID string) string {
	tokenFilePath := ""
	if m.store != nil {
		if tok, err := m.store.GetWorkroomToken(roomID); err == nil && tok != "" {
			if tf, werr := m.writeRoomTokenFile(roomID, tok); werr == nil {
				tokenFilePath = tf
			}
		}
	}
	return m.coworkerCLIPrefixForMember(roomID, coworkerID, tokenFilePath)
}

func (m *Manager) stopTurnStallWatchLocked(st *memberTurnState) {
	if st != nil && st.turnWatchCancel != nil {
		st.turnWatchCancel()
		st.turnWatchCancel = nil
	}
}

func (m *Manager) startTurnStallWatch(mk memberKey, key runtime.SessionKey, expectedGen uint64) {
	if m.turnStallTimeout <= 0 || m.rt == nil {
		return
	}
	watchCtx, watchCancel := context.WithCancel(m.baseCtx())
	m.mu.Lock()
	st, ok := m.members[mk]
	if !ok || !st.inFlight || st.turnGen != expectedGen {
		m.mu.Unlock()
		watchCancel()
		return
	}
	m.stopTurnStallWatchLocked(st)
	st.turnWatchCancel = watchCancel
	startedAt := st.turnStartedAt
	if startedAt.IsZero() {
		startedAt = time.Now()
	}
	m.mu.Unlock()

	poll := m.turnStallPollInterval
	if poll <= 0 {
		poll = 15 * time.Second
	}
	stallTimeout := m.turnStallTimeout

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer watchCancel()

		ticker := time.NewTicker(poll)
		defer ticker.Stop()

		lastActivity := startedAt
		for {
			select {
			case <-watchCtx.Done():
				return
			case now := <-ticker.C:
				m.mu.Lock()
				cur, exists := m.members[mk]
				active := exists && cur.inFlight && cur.turnGen == expectedGen
				m.mu.Unlock()
				if !active {
					return
				}

				if len(m.rt.PendingInteractions(key.AgentType, key.SessionID)) > 0 {
					lastActivity = now
					continue
				}
				if ov, hasOv := m.rt.OverlaySummary(key.AgentType, key.SessionID); hasOv {
					if ov.Status == "waiting_input" || ov.PendingInteractionCount > 0 {
						lastActivity = now
						continue
					}
					if ov.LastActivityAt > 0 {
						if act := time.Unix(ov.LastActivityAt, 0); act.After(lastActivity) {
							lastActivity = act
						}
					}
				}

				if now.Sub(lastActivity) >= stallTimeout {
					m.handleTurnStallTimeout(mk, key, expectedGen, stallTimeout)
					return
				}
			}
		}
	}()
}

func (m *Manager) handleTurnStallTimeout(mk memberKey, key runtime.SessionKey, expectedGen uint64, stallTimeout time.Duration) {
	m.mu.Lock()
	st, ok := m.members[mk]
	if !ok || !st.inFlight || st.turnGen != expectedGen {
		m.mu.Unlock()
		return
	}
	st.turnGen++
	st.aborted = true
	st.inFlight = false
	st.turnWatchCancel = nil
	if curMK, exists := m.sessionIndex[key]; exists && curMK == mk {
		delete(m.sessionIndex, key)
	}
	m.mu.Unlock()

	if m.rt != nil && key.SessionID != "" && key.AgentType != "" {
		_ = m.rt.CancelTurn(context.Background(), key.AgentType, key.SessionID)
		m.rt.CloseSession(context.Background(), key.AgentType, key.SessionID)
	}
	_ = m.store.ArchiveActiveMemberSession(
		mk.roomID,
		mk.coworkerID,
		fmt.Sprintf("Previous session stalled without runtime activity for %s and was automatically reset.", stallTimeout.Round(time.Second)),
	)

	room, rerr := m.store.GetWorkroom(mk.roomID)
	member, merr := m.store.GetWorkroomMember(mk.roomID, mk.coworkerID)
	if rerr != nil || merr != nil {
		return
	}

	stallErr := fmt.Errorf("turn timed out after %s without runtime activity (possible hung background command); session was reset", stallTimeout.Round(time.Second))
	errStatus := MemberStatusError
	errMsg := stallErr.Error()
	fails := member.ConsecutiveFailures + 1
	updated, uerr := m.store.UpdateWorkroomMember(mk.roomID, mk.coworkerID, MemberPatch{
		Status:              &errStatus,
		LastError:           &errMsg,
		ConsecutiveFailures: &fails,
	})
	if uerr == nil {
		m.emitMemberStatus(mk.roomID, updated)
		m.notifyMemberFailure(room, updated, stallErr)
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
	cliPrefix := m.buildMemberCLIPrefix(roomID, room.LeadCoworkerID)
	digest := FormatWatchdogDigest(room, recent, cliPrefix)
	m.scheduleDeliveryWithOptions(roomID, room.LeadCoworkerID, false, "", digest, true)
}

func (m *Manager) notifyMemberFailure(room protocol.WorkroomSummary, member protocol.WorkroomMember, err error) {
	lowerErr := strings.ToLower(err.Error())
	escalateToOwner := room.LeadCoworkerID == "" ||
		room.LeadCoworkerID == member.CoworkerID ||
		len(room.Members) <= 1 ||
		member.ConsecutiveFailures >= 2 ||
		strings.Contains(lowerErr, "does not support image") ||
		strings.Contains(lowerErr, "image attachments are not supported")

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

func (m *Manager) extractFinalAssistantText(key runtime.SessionKey, room protocol.WorkroomSummary, member protocol.WorkroomMember) string {
	if m.rt == nil {
		return ""
	}
	if md := strings.TrimSpace(m.rt.LastCompletedMarkdown(key.AgentType, key.SessionID)); md != "" {
		return md
	}
	primaryDir := primaryWorkspaceDir(room)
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
