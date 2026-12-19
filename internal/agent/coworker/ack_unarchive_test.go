package coworker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestAcknowledgeWorkroom_PreservesStateCountersAndNeverWakesMembers(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "lead", "codex", "workspace-write")
	h.createCoworker(t, "dev", "codex", "workspace-write")

	room := h.createRoom(t, "Ack Test", "lead", []string{"lead", "dev"}, 12, 6, nil)

	// Simulate an active room with needs_owner_attention = true, turns = 7,
	// soft_escalated_at_turn = 6, watchdog_nudged = true, and an unread message.
	turns := 7
	needsAttn := true
	if _, err := h.store.UpdateWorkroom(room.ID, WorkroomPatch{
		AutonomousTurnsSinceOwner: &turns,
		NeedsOwnerAttention:       &needsAttn,
	}); err != nil {
		t.Fatalf("UpdateWorkroom: %v", err)
	}
	nudged := true
	softTurn := 6
	if err := h.store.UpdateWorkroomRuntimeState(room.ID, &nudged, &softTurn); err != nil {
		t.Fatalf("UpdateWorkroomRuntimeState: %v", err)
	}
	if _, err := h.store.AppendMessage(protocol.WorkroomMessage{
		RoomID:     room.ID,
		SenderType: SenderTypeCoworker,
		SenderID:   "lead",
		Recipients: []string{"owner", "dev"},
		Kind:       MessageKindMessage,
		BodyMD:     "Status update for @owner",
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	var updatedEvents []protocol.WorkroomUpdatedEvent
	h.mgr.onEvent = func(eventType string, payload any) {
		if eventType == protocol.EventWorkroomUpdated {
			if ev, ok := payload.(protocol.WorkroomUpdatedEvent); ok {
				updatedEvents = append(updatedEvents, ev)
			}
		}
	}

	ctx := context.Background()
	resp, err := h.mgr.AcknowledgeWorkroom(ctx, protocol.AcknowledgeWorkroomRequest{RoomID: room.ID})
	if err != nil {
		t.Fatalf("AcknowledgeWorkroom: %v", err)
	}
	if !resp.OK {
		t.Fatalf("expected OK=true")
	}
	if resp.Workroom.NeedsOwnerAttention {
		t.Fatalf("expected NeedsOwnerAttention=false")
	}
	if resp.Workroom.Status != WorkroomStatusActive || resp.Workroom.PauseReason != PauseReasonNone {
		t.Fatalf("status/pause_reason mutated: status=%q reason=%q", resp.Workroom.Status, resp.Workroom.PauseReason)
	}
	if resp.Workroom.AutonomousTurnsSinceOwner != 7 {
		t.Fatalf("expected autonomous_turns_since_owner=7 preserved, got %d", resp.Workroom.AutonomousTurnsSinceOwner)
	}
	rtState, err := h.store.GetWorkroomRuntimeState(room.ID)
	if err != nil {
		t.Fatalf("GetWorkroomRuntimeState: %v", err)
	}
	if !rtState.WatchdogNudged || rtState.SoftEscalatedAtTurn != 6 {
		t.Fatalf("runtime fuse state mutated: nudged=%v softTurn=%d, want (true, 6)", rtState.WatchdogNudged, rtState.SoftEscalatedAtTurn)
	}
	if h.rt.CallCount() != 0 {
		t.Fatalf("expected zero runtime wakeups on AcknowledgeWorkroom, got %d", h.rt.CallCount())
	}
	if len(updatedEvents) != 1 || updatedEvents[0].NeedsBossCount != 0 {
		t.Fatalf("expected 1 workroom.updated event with NeedsBossCount=0, got %+v", updatedEvents)
	}

	// Idempotent second call succeeds without side effects.
	resp2, err := h.mgr.AcknowledgeWorkroom(ctx, protocol.AcknowledgeWorkroomRequest{RoomID: room.ID})
	if err != nil {
		t.Fatalf("idempotent AcknowledgeWorkroom: %v", err)
	}
	if resp2.Workroom.NeedsOwnerAttention || resp2.Workroom.AutonomousTurnsSinceOwner != 7 {
		t.Fatalf("unexpected idempotent result: %+v", resp2.Workroom)
	}

	// Works on paused (hard_fuse) and completed rooms while preserving status & pause_reason.
	for _, tc := range []struct {
		status string
		reason string
	}{
		{WorkroomStatusPaused, PauseReasonHardFuse},
		{WorkroomStatusCompleted, PauseReasonNone},
	} {
		st := tc.status
		pr := tc.reason
		attn := true
		if _, err := h.store.UpdateWorkroom(room.ID, WorkroomPatch{
			Status:              &st,
			PauseReason:         &pr,
			NeedsOwnerAttention: &attn,
		}); err != nil {
			t.Fatalf("UpdateWorkroom(%s): %v", tc.status, err)
		}
		res, err := h.mgr.AcknowledgeWorkroom(ctx, protocol.AcknowledgeWorkroomRequest{RoomID: room.ID})
		if err != nil {
			t.Fatalf("AcknowledgeWorkroom(%s): %v", tc.status, err)
		}
		if res.Workroom.NeedsOwnerAttention || res.Workroom.Status != tc.status || res.Workroom.PauseReason != tc.reason {
			t.Fatalf("AcknowledgeWorkroom(%s) mutated status: %+v", tc.status, res.Workroom)
		}
	}

	// Archived room must be rejected with ErrConflict.
	if _, err := h.mgr.ArchiveWorkroom(ctx, protocol.ArchiveWorkroomRequest{RoomID: room.ID}); err != nil {
		t.Fatalf("ArchiveWorkroom: %v", err)
	}
	if _, err := h.mgr.AcknowledgeWorkroom(ctx, protocol.AcknowledgeWorkroomRequest{RoomID: room.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("AcknowledgeWorkroom on archived room: expected ErrConflict, got %v", err)
	}

	// Read-only mode must be rejected with ErrReadOnly.
	h.mgr.mu.Lock()
	h.mgr.readOnly = true
	h.mgr.mu.Unlock()
	if _, err := h.mgr.AcknowledgeWorkroom(ctx, protocol.AcknowledgeWorkroomRequest{RoomID: room.ID}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("AcknowledgeWorkroom in read-only mode: expected ErrReadOnly, got %v", err)
	}
}

func TestUnarchiveWorkroom_StateMachineWorktreeValidationAndRollback(t *testing.T) {
	h := newTestHarness(t)
	h.createCoworker(t, "lead", "codex", "workspace-write")

	// Set up an allowed workspace root with a real Git repo.
	allowedRoot := filepath.Join(h.tmp, "repos")
	repoDir := filepath.Join(allowedRoot, "demo")
	initTestGitRepo(t, repoDir)
	policy := fspolicy.New(fspolicy.Options{
		AllowedRoots: []string{allowedRoot},
	})
	denyPolicy := fspolicy.New(fspolicy.Options{
		AllowedRoots: []string{filepath.Join(h.tmp, "other-only")},
	})

	ctx := context.Background()

	// 1. Room without workspaces: archive -> unarchive restores paused + owner_paused + 0600 token file + preserves turns + zero wakeups.
	noWSRoom := h.createRoom(t, "No Workspace Room", "lead", []string{"lead"}, 12, 6, nil)
	turns := 5
	if _, err := h.store.UpdateWorkroom(noWSRoom.ID, WorkroomPatch{
		AutonomousTurnsSinceOwner: &turns,
	}); err != nil {
		t.Fatalf("UpdateWorkroom turns: %v", err)
	}

	// Non-archived room rejected with ErrConflict.
	if _, err := h.mgr.UnarchiveWorkroom(ctx, protocol.UnarchiveWorkroomRequest{RoomID: noWSRoom.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("UnarchiveWorkroom on active room: expected ErrConflict, got %v", err)
	}

	if _, err := h.mgr.ArchiveWorkroom(ctx, protocol.ArchiveWorkroomRequest{RoomID: noWSRoom.ID}); err != nil {
		t.Fatalf("ArchiveWorkroom: %v", err)
	}
	tokPath := filepath.Join(h.mgr.roomTokenDir(), noWSRoom.ID+".tok")
	if _, err := os.Stat(tokPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected token file deleted after archive, stat err=%v", err)
	}

	unarchResp, err := h.mgr.UnarchiveWorkroom(ctx, protocol.UnarchiveWorkroomRequest{RoomID: noWSRoom.ID})
	if err != nil {
		t.Fatalf("UnarchiveWorkroom(noWSRoom): %v", err)
	}
	if !unarchResp.OK || unarchResp.Workroom.Status != WorkroomStatusPaused || unarchResp.Workroom.PauseReason != PauseReasonOwnerPaused {
		t.Fatalf("expected paused/owner_paused, got status=%q reason=%q", unarchResp.Workroom.Status, unarchResp.Workroom.PauseReason)
	}
	if unarchResp.Workroom.ArchivedAt != 0 {
		t.Fatalf("expected archived_at=0, got %d", unarchResp.Workroom.ArchivedAt)
	}
	if unarchResp.Workroom.NeedsOwnerAttention {
		t.Fatalf("expected needs_owner_attention=false")
	}
	if unarchResp.Workroom.AutonomousTurnsSinceOwner != 5 {
		t.Fatalf("expected autonomous_turns_since_owner=5 preserved, got %d", unarchResp.Workroom.AutonomousTurnsSinceOwner)
	}
	if h.rt.CallCount() != 0 {
		t.Fatalf("expected zero wakeups on UnarchiveWorkroom, got %d", h.rt.CallCount())
	}

	// Verify 0600 token file was restored with matching DB token.
	info, err := os.Lstat(tokPath)
	if err != nil {
		t.Fatalf("expected restored token file at %s: %v", tokPath, err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected token file mode 0600, got %o", info.Mode().Perm())
	}
	rawTok, err := os.ReadFile(tokPath)
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	dbTok, err := h.store.GetWorkroomToken(noWSRoom.ID)
	if err != nil {
		t.Fatalf("GetWorkroomToken: %v", err)
	}
	if strings.TrimSpace(string(rawTok)) != dbTok {
		t.Fatalf("restored token mismatch")
	}

	// 2. Room with managed Git worktree: archive (keep worktree) -> unarchive succeeds.
	wtCreateResp, err := h.mgr.CreateWorkroom(ctx, protocol.CreateWorkroomRequest{
		Title:          "Worktree Room Keep",
		LeadCoworkerID: "lead",
		Members:        []protocol.WorkroomMemberInviteSpec{{CoworkerID: "lead"}},
		Workspaces: []protocol.WorkroomWorkspaceMount{
			{
				ID:        "repo",
				Path:      repoDir,
				Label:     "Demo",
				Access:    WorkspaceAccessRW,
				IsPrimary: true,
				GitWorktree: &protocol.WorkroomGitWorktree{
					Enabled: true,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom(worktree): %v", err)
	}
	wtRoom := wtCreateResp.Workroom
	wtPathInitial := wtRoom.Workspaces[0].GitWorktree.WorktreePath
	// Managed worktree passes under matching fsPolicy and fails closed under denying fsPolicy.
	if ok, err := IsManagedWorkroomWorktree(ctx, h.tmp, wtPathInitial, policy); err != nil || !ok {
		t.Fatalf("IsManagedWorkroomWorktree(allowed policy) = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := IsManagedWorkroomWorktree(ctx, h.tmp, wtPathInitial, denyPolicy); err == nil || ok {
		t.Fatalf("IsManagedWorkroomWorktree(deny policy) = (%v, %v), want error", ok, err)
	}
	if _, err := h.mgr.ArchiveWorkroom(ctx, protocol.ArchiveWorkroomRequest{RoomID: wtRoom.ID, RemoveWorktrees: false}); err != nil {
		t.Fatalf("ArchiveWorkroom(keep): %v", err)
	}
	if res, err := h.mgr.UnarchiveWorkroom(ctx, protocol.UnarchiveWorkroomRequest{RoomID: wtRoom.ID}); err != nil {
		t.Fatalf("UnarchiveWorkroom(keep): %v", err)
	} else if res.Workroom.Status != WorkroomStatusPaused {
		t.Fatalf("expected paused after unarchive, got %s", res.Workroom.Status)
	}

	// 3. Archive WITH RemoveWorktrees=true -> UnarchiveWorkroom MUST fail closed with ErrConflict,
	// NOT recreate worktree, and NOT leave a token file on disk.
	if _, err := h.mgr.ArchiveWorkroom(ctx, protocol.ArchiveWorkroomRequest{RoomID: wtRoom.ID, RemoveWorktrees: true}); err != nil {
		t.Fatalf("ArchiveWorkroom(remove): %v", err)
	}
	wtPath := wtRoom.Workspaces[0].GitWorktree.WorktreePath
	if _, err := h.mgr.UnarchiveWorkroom(ctx, protocol.UnarchiveWorkroomRequest{RoomID: wtRoom.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("UnarchiveWorkroom after RemoveWorktrees=true: expected ErrConflict, got %v", err)
	}
	if _, err := os.Stat(wtPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree must NOT be auto-recreated on failed unarchive, stat err=%v", err)
	}
	wtTokPath := filepath.Join(h.mgr.roomTokenDir(), wtRoom.ID+".tok")
	if _, err := os.Stat(wtTokPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("token file must NOT be created when worktree validation fails, stat err=%v", err)
	}
	stillArchived, err := h.store.GetWorkroom(wtRoom.ID)
	if err != nil || stillArchived.Status != WorkroomStatusArchived {
		t.Fatalf("room must remain archived after failed unarchive: status=%q err=%v", stillArchived.Status, err)
	}

	// 4. Symlink planted at removed worktree path must be rejected fail-closed.
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o700); err != nil {
		t.Fatalf("mkdir wt parent: %v", err)
	}
	if err := os.Symlink(repoDir, wtPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := h.mgr.UnarchiveWorkroom(ctx, protocol.UnarchiveWorkroomRequest{RoomID: wtRoom.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("UnarchiveWorkroom with symlinked worktree: expected ErrConflict, got %v", err)
	}
	_ = os.Remove(wtPath)

	// 5. DB UpdateWorkroom failure MUST roll back the recreated token file via CleanupRoomTokenFile.
	rollbackRoom := h.createRoom(t, "Rollback Room", "lead", []string{"lead"}, 12, 6, nil)
	if _, err := h.mgr.ArchiveWorkroom(ctx, protocol.ArchiveWorkroomRequest{RoomID: rollbackRoom.ID}); err != nil {
		t.Fatalf("ArchiveWorkroom(rollback): %v", err)
	}
	if _, err := h.store.db.Exec(fmt.Sprintf(`
		CREATE TRIGGER fail_unarchive_update
		BEFORE UPDATE ON workrooms
		WHEN NEW.id = '%s'
		BEGIN
			SELECT RAISE(ABORT, 'simulated db update failure');
		END;
	`, rollbackRoom.ID)); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if _, err := h.mgr.UnarchiveWorkroom(ctx, protocol.UnarchiveWorkroomRequest{RoomID: rollbackRoom.ID}); err == nil {
		t.Fatalf("expected UnarchiveWorkroom to fail when DB update aborts")
	}
	rbTokPath := filepath.Join(h.mgr.roomTokenDir(), rollbackRoom.ID+".tok")
	if _, err := os.Stat(rbTokPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected token file rolled back via CleanupRoomTokenFile after DB failure, stat err=%v", err)
	}

	// 6. Read-only mode must be rejected with ErrReadOnly.
	h.mgr.mu.Lock()
	h.mgr.readOnly = true
	h.mgr.mu.Unlock()
	if _, err := h.mgr.UnarchiveWorkroom(ctx, protocol.UnarchiveWorkroomRequest{RoomID: rollbackRoom.ID}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("UnarchiveWorkroom in read-only mode: expected ErrReadOnly, got %v", err)
	}
}
