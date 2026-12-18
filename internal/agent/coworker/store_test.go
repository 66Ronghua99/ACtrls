package coworker

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestStoreWorkroomLifecycleAndTokenIsolation(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "coworkers.db")
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	info, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("expected 0600 db permissions, got %o", info.Mode().Perm())
	}

	room, err := st.CreateWorkroom(CreateWorkroomInput{
		Title:          "Launch Prep",
		Goal:           "Coordinate engineering and copywriting",
		LeadCoworkerID: "tech-lead",
		Workspaces: []protocol.WorkroomWorkspaceMount{
			{ID: "app", Path: "/tmp/app", Label: "App", Access: WorkspaceAccessRW, IsPrimary: true},
		},
		Members: []protocol.WorkroomMember{
			{CoworkerID: "tech-lead", DisplayName: "Tech Lead", WorkspaceAccess: map[string]string{"app": WorkspaceAccessRW}},
			{CoworkerID: "copywriter", DisplayName: "Copywriter", WorkspaceAccess: map[string]string{"app": WorkspaceAccessRO}},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom: %v", err)
	}
	if room.ID == "" || len(room.Members) != 2 || room.MaxAutonomousTurns != DefaultMaxAutonomousTurns || room.SoftEscalateTurns != DefaultSoftEscalateTurns {
		t.Fatalf("unexpected created workroom: %+v", room)
	}

	// Verify 32-byte hex room_token exists in DB and validates in constant time.
	tok, err := st.GetWorkroomToken(room.ID)
	if err != nil {
		t.Fatalf("GetWorkroomToken: %v", err)
	}
	if len(tok) != 64 {
		t.Fatalf("expected 64-char hex room_token, got len=%d", len(tok))
	}
	ok, err := st.VerifyWorkroomToken(room.ID, tok)
	if err != nil || !ok {
		t.Fatalf("VerifyWorkroomToken(valid) = (%v, %v), want (true, nil)", ok, err)
	}
	ok, err = st.VerifyWorkroomToken(room.ID, "wrong-token")
	if err != nil || ok {
		t.Fatalf("VerifyWorkroomToken(wrong) = (%v, %v), want (false, nil)", ok, err)
	}

	// Ensure room_token NEVER appears in serialized WorkroomSummary.
	rawJSON, err := json.Marshal(room)
	if err != nil {
		t.Fatalf("marshal room: %v", err)
	}
	if strings.Contains(string(rawJSON), tok) || strings.Contains(string(rawJSON), "room_token") {
		t.Fatalf("WorkroomSummary JSON leaked room_token: %s", rawJSON)
	}

	// Update needs_owner_attention and verify ListWorkrooms needsBossCount.
	needsOwner := true
	paused := WorkroomStatusPaused
	reason := PauseReasonNeedsOwner
	updated, err := st.UpdateWorkroom(room.ID, WorkroomPatch{
		Status:              &paused,
		PauseReason:         &reason,
		NeedsOwnerAttention: &needsOwner,
	})
	if err != nil {
		t.Fatalf("UpdateWorkroom: %v", err)
	}
	if updated.Status != WorkroomStatusPaused || updated.PauseReason != PauseReasonNeedsOwner || !updated.NeedsOwnerAttention {
		t.Fatalf("unexpected updated workroom: %+v", updated)
	}

	rooms, needsCount, err := st.ListWorkrooms("", false)
	if err != nil {
		t.Fatalf("ListWorkrooms: %v", err)
	}
	if len(rooms) != 1 || needsCount != 1 {
		t.Fatalf("ListWorkrooms = (%d rooms, needsCount=%d), want (1, 1)", len(rooms), needsCount)
	}

	// Archive room -> excluded from default list and needsBossCount drops to 0.
	archived := WorkroomStatusArchived
	archivedAt := int64(1796229999)
	if _, err := st.UpdateWorkroom(room.ID, WorkroomPatch{Status: &archived, ArchivedAt: &archivedAt}); err != nil {
		t.Fatalf("archive workroom: %v", err)
	}
	rooms, needsCount, err = st.ListWorkrooms("", false)
	if err != nil {
		t.Fatalf("ListWorkrooms(exclude archived): %v", err)
	}
	if len(rooms) != 0 || needsCount != 0 {
		t.Fatalf("expected 0 active rooms and needsCount=0, got (%d, %d)", len(rooms), needsCount)
	}
	rooms, _, err = st.ListWorkrooms("", true)
	if err != nil || len(rooms) != 1 {
		t.Fatalf("expected 1 room with includeArchived=true, got (%d, %v)", len(rooms), err)
	}

	// Removing lead member clears lead_coworker_id.
	if err := st.RemoveWorkroomMember(room.ID, "tech-lead"); err != nil {
		t.Fatalf("RemoveWorkroomMember: %v", err)
	}
	afterRemove, err := st.GetWorkroom(room.ID)
	if err != nil {
		t.Fatalf("GetWorkroom after remove: %v", err)
	}
	if afterRemove.LeadCoworkerID != "" || len(afterRemove.Members) != 1 {
		t.Fatalf("expected lead cleared and 1 member left, got %+v", afterRemove)
	}

	// DeleteWorkroom cascades.
	if err := st.DeleteWorkroom(room.ID); err != nil {
		t.Fatalf("DeleteWorkroom: %v", err)
	}
	if _, err := st.GetWorkroom(room.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestStoreMessagesPaginationWatermarksAndSessions(t *testing.T) {
	st, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("OpenStore(:memory:): %v", err)
	}
	defer st.Close()

	room, err := st.CreateWorkroom(CreateWorkroomInput{
		ID:    "rm-chat",
		Title: "Chat Room",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "se", DisplayName: "SE"},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom: %v", err)
	}

	// Record two sessions for "se"; second should close first.
	s1, err := st.RecordMemberSession(room.ID, "se", "codex", "sess-1", "initial")
	if err != nil {
		t.Fatalf("RecordMemberSession 1: %v", err)
	}
	s2, err := st.RecordMemberSession(room.ID, "se", "codex", "sess-2", "context refresh")
	if err != nil {
		t.Fatalf("RecordMemberSession 2: %v", err)
	}
	sessions, err := st.ListMemberSessions(room.ID, "se")
	if err != nil {
		t.Fatalf("ListMemberSessions: %v", err)
	}
	if len(sessions) != 2 || sessions[0].ID != s1.ID || sessions[0].EndedAt == 0 || sessions[1].ID != s2.ID || sessions[1].EndedAt != 0 {
		t.Fatalf("unexpected session history: %+v", sessions)
	}

	// Append 5 messages.
	var ids []int64
	for i := 1; i <= 5; i++ {
		m, err := st.AppendMessage(protocol.WorkroomMessage{
			RoomID:     room.ID,
			SenderType: SenderTypeOwner,
			SenderID:   "owner",
			Recipients: []string{"se"},
			Kind:       MessageKindMessage,
			BodyMD:     "msg",
		})
		if err != nil {
			t.Fatalf("AppendMessage %d: %v", i, err)
		}
		ids = append(ids, m.ID)
	}

	// Latest 2 messages -> ids[3], ids[4], hasMore=true.
	page1, hasMore, err := st.ListMessages(room.ID, 0, 0, 2)
	if err != nil {
		t.Fatalf("ListMessages latest: %v", err)
	}
	if !hasMore || len(page1) != 2 || page1[0].ID != ids[3] || page1[1].ID != ids[4] {
		t.Fatalf("unexpected latest page: %+v hasMore=%v", page1, hasMore)
	}

	// Before ids[3] limit 2 -> ids[1], ids[2], hasMore=true.
	page2, hasMore, err := st.ListMessages(room.ID, ids[3], 0, 2)
	if err != nil {
		t.Fatalf("ListMessages before: %v", err)
	}
	if !hasMore || len(page2) != 2 || page2[0].ID != ids[1] || page2[1].ID != ids[2] {
		t.Fatalf("unexpected before page: %+v hasMore=%v", page2, hasMore)
	}

	// After ids[2] limit 10 -> ids[3], ids[4], hasMore=false.
	afterPage, hasMore, err := st.ListMessages(room.ID, 0, ids[2], 10)
	if err != nil {
		t.Fatalf("ListMessages after: %v", err)
	}
	if hasMore || len(afterPage) != 2 || afterPage[0].ID != ids[3] || afterPage[1].ID != ids[4] {
		t.Fatalf("unexpected after page: %+v hasMore=%v", afterPage, hasMore)
	}

	// Unread messages start with all 5.
	unread, err := st.UnreadMessagesForMember(room.ID, "se", 20)
	if err != nil || len(unread) != 5 {
		t.Fatalf("expected 5 unread messages, got (%d, %v)", len(unread), err)
	}

	// Advance watermark concurrently with out-of-order IDs; must end at max (ids[3]).
	var wg sync.WaitGroup
	for _, target := range []int64{ids[1], ids[3], ids[0], ids[2]} {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			if _, err := st.AdvanceMemberWatermark(room.ID, "se", id); err != nil {
				t.Errorf("AdvanceMemberWatermark(%d): %v", id, err)
			}
		}(target)
	}
	wg.Wait()

	wm, err := st.AdvanceMemberWatermark(room.ID, "se", ids[0])
	if err != nil {
		t.Fatalf("AdvanceMemberWatermark(lower): %v", err)
	}
	if wm != ids[3] {
		t.Fatalf("watermark regressed: got %d, want %d", wm, ids[3])
	}

	unread, err = st.UnreadMessagesForMember(room.ID, "se", 20)
	if err != nil || len(unread) != 1 || unread[0].ID != ids[4] {
		t.Fatalf("expected only last unread msg %d, got %+v (err=%v)", ids[4], unread, err)
	}
}

func TestStoreWorkroomValidationHardening(t *testing.T) {
	st, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("OpenStore(:memory:): %v", err)
	}
	defer st.Close()

	// Invalid LeadCoworkerID must be rejected in CreateWorkroom.
	if _, err := st.CreateWorkroom(CreateWorkroomInput{
		Title:          "Bad Lead",
		LeadCoworkerID: "../evil",
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("CreateWorkroom(invalid lead) = %v, want ErrInvalidInput", err)
	}

	// Duplicate workspace mount IDs must be rejected in CreateWorkroom.
	if _, err := st.CreateWorkroom(CreateWorkroomInput{
		Title: "Dup Mounts",
		Workspaces: []protocol.WorkroomWorkspaceMount{
			{ID: "app", Path: "/tmp/a", Access: WorkspaceAccessRW},
			{ID: "app", Path: "/tmp/b", Access: WorkspaceAccessRO},
		},
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("CreateWorkroom(duplicate mounts) = %v, want ErrInvalidInput", err)
	}

	// Duplicate workspace mount IDs must also be rejected in UpdateWorkroom.
	room, err := st.CreateWorkroom(CreateWorkroomInput{
		Title: "Valid Room",
		Workspaces: []protocol.WorkroomWorkspaceMount{
			{ID: "app", Path: "/tmp/a", Access: WorkspaceAccessRW},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom(valid): %v", err)
	}
	dupMounts := []protocol.WorkroomWorkspaceMount{
		{ID: "ws-1", Path: "/tmp/a", Access: WorkspaceAccessRW},
		{ID: "ws-1", Path: "/tmp/b", Access: WorkspaceAccessRO},
	}
	if _, err := st.UpdateWorkroom(room.ID, WorkroomPatch{Workspaces: &dupMounts}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("UpdateWorkroom(duplicate mounts) = %v, want ErrInvalidInput", err)
	}
}
