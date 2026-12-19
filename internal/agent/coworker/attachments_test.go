package coworker

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func makeTestPNGBase64(t *testing.T, r, g, b uint8) (string, int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: r, G: g, B: b, A: 0xff})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	raw := buf.Bytes()
	return base64.StdEncoding.EncodeToString(raw), len(raw)
}

type attachmentTestHarness struct {
	*testHarness
	repoDir string
	fileSvc *files.Service
	dbPath  string
}

func newAttachmentTestHarness(t *testing.T, extraCfg func(*ManagerConfig)) *attachmentTestHarness {
	t.Helper()
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(tmp, "coworkers.db")
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	pub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatal(err)
	}
	g, err := guard.New(&config.Config{
		MachineID:    "mac-att-test",
		OwnerPubKey:  crypto.EncodePublicKey(pub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{tmp},
		EnabledCLIs:  []string{"agy", "codex"},
	}, "")
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}
	fileSvc := files.NewService(g, config.DefaultSecretDenyGlobs())
	roster := NewRoster(tmp, st, g.FSPolicy())
	rt := newMockRuntimeBridge()
	base := &testHarness{
		tmp:    tmp,
		store:  st,
		roster: roster,
		rt:     rt,
	}
	cfg := ManagerConfig{
		MachineID: "mac-att-test",
		GlobalDir: tmp,
		Store:     st,
		Roster:    roster,
		Runtime:   rt,
		Files:     fileSvc,
		Guard:     g,
		OnEvent: func(eventType string, payload any) {
			base.mu.Lock()
			base.events = append(base.events, eventType)
			base.mu.Unlock()
		},
		OnNotifyOwner: func(roomID, title, body string) {
			base.mu.Lock()
			base.ownerNotf = append(base.ownerNotf, roomID+"|"+title+"|"+body)
			base.mu.Unlock()
		},
	}
	if extraCfg != nil {
		extraCfg(&cfg)
	}
	mgr, err := NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := mgr.Start(context.Background()); err != nil {
		t.Fatalf("Manager.Start: %v", err)
	}
	base.mgr = mgr
	t.Cleanup(func() {
		mgr.Shutdown()
		_ = st.Close()
	})
	return &attachmentTestHarness{
		testHarness: base,
		repoDir:     repoDir,
		fileSvc:     fileSvc,
		dbPath:      dbPath,
	}
}

func (h *attachmentTestHarness) createRoomWithWorkspace(t *testing.T, id string, withWS bool, members ...string) protocol.WorkroomSummary {
	t.Helper()
	var wss []protocol.WorkroomWorkspaceMount
	if withWS {
		wss = []protocol.WorkroomWorkspaceMount{
			{ID: "ws-main", Path: h.repoDir, Label: "Repo", Access: WorkspaceAccessRW, IsPrimary: true},
		}
	}
	ms := make([]protocol.WorkroomMember, 0, len(members))
	for _, cid := range members {
		ms = append(ms, protocol.WorkroomMember{
			RoomID:      id,
			CoworkerID:  cid,
			DisplayName: strings.ToUpper(cid),
			Status:      MemberStatusIdle,
		})
	}
	lead := ""
	if len(members) > 0 {
		lead = members[0]
	}
	room, err := h.store.CreateWorkroom(CreateWorkroomInput{
		ID:             id,
		Title:          "Attachments Room " + id,
		Goal:           "Verify attachments",
		LeadCoworkerID: lead,
		Workspaces:     wss,
		Members:        ms,
	})
	if err != nil {
		t.Fatalf("CreateWorkroom: %v", err)
	}
	return room
}

func (h *attachmentTestHarness) rawAttachmentsJSON(t *testing.T, msgID int64) string {
	t.Helper()
	db, err := sql.Open("sqlite", h.dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	var raw string
	if err := db.QueryRow(`SELECT attachments_json FROM workroom_messages WHERE id = ?`, msgID).Scan(&raw); err != nil {
		t.Fatalf("query attachments_json: %v", err)
	}
	return raw
}

func TestWorkroomAttachments_ValidationAndZeroPersistBase64(t *testing.T) {
	h := newAttachmentTestHarness(t, nil)
	h.createCoworker(t, "dev", "agy", "workspace-write")

	if err := os.WriteFile(filepath.Join(h.repoDir, "hello.ts"), []byte("export const a = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.repoDir, ".env"), []byte("SECRET=123\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.repoDir, "server.pem"), []byte("-----BEGIN KEY-----\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.repoDir, "priv.key"), []byte("KEY\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "escape.txt")
	if err := os.WriteFile(outsideFile, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(h.repoDir, "escape-link.txt")); err != nil {
		t.Fatal(err)
	}

	room := h.createRoomWithWorkspace(t, "rm-att-val", true, "dev")
	discussionRoom := h.createRoomWithWorkspace(t, "rm-att-noworkspace", false, "dev")
	pngB64, pngLen := makeTestPNGBase64(t, 10, 20, 30)

	// 1. Spoofed MIME fails fast with ERR_BAD_REQUEST and persists zero messages.
	_, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"dev"},
		BodyMD:     "spoof",
		Attachments: []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/jpeg", DataBase64: pngB64, Name: "fake.jpg"},
		},
	})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for spoofed MIME, got %v", err)
	}

	// 2. Too many images (> 4) rejected before persist.
	five := make([]protocol.PromptAttachment, 5)
	for i := range five {
		five[i] = protocol.PromptAttachment{Type: "image", MIMEType: "image/png", DataBase64: pngB64}
	}
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:      room.ID,
		SenderType:  SenderTypeOwner,
		SenderID:    "owner",
		Recipients:  []string{"dev"},
		BodyMD:      "too many",
		Attachments: five,
	}); !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for >4 images, got %v", err)
	}

	// 3. Secret files (.env, *.pem, *.key), path traversal, and symlink escape rejected with ERR_PATH_FORBIDDEN.
	for _, badPath := range []string{".env", "server.pem", "priv.key", "../escape.txt", "escape-link.txt"} {
		_, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
			RoomID:     room.ID,
			SenderType: SenderTypeOwner,
			SenderID:   "owner",
			Recipients: []string{"dev"},
			BodyMD:     "read secret",
			Attachments: []protocol.PromptAttachment{
				{Type: "project_file", Path: badPath},
			},
		})
		var fe *protocol.RPCError
		if !errors.As(err, &fe) || fe.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected ERR_PATH_FORBIDDEN for %q, got %v", badPath, err)
		}
	}

	// 4. 0-workspace discussion room rejects project_file with ERR_BAD_REQUEST.
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     discussionRoom.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"dev"},
		BodyMD:     "no workspace",
		Attachments: []protocol.PromptAttachment{
			{Type: "project_file", Path: "hello.ts"},
		},
	}); !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for 0-workspace project_file, got %v", err)
	}

	// Verify ZERO dirty messages were persisted after all failed attempts.
	msgs, _, err := h.store.ListMessages(room.ID, 0, 0, 50)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("expected 0 messages persisted after rejections, got %d (err=%v)", len(msgs), err)
	}

	// 5. Defense in depth: direct Store.AppendMessage strips DataBase64 before writing SQLite.
	directMsg, err := h.store.AppendMessage(protocol.WorkroomMessage{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"dev"},
		Kind:       MessageKindMessage,
		BodyMD:     "direct store check",
		Attachments: []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "direct.png", SizeBytes: pngLen},
		},
	})
	if err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if len(directMsg.Attachments) != 1 || directMsg.Attachments[0].DataBase64 != "" || directMsg.Attachments[0].SizeBytes != pngLen {
		t.Fatalf("AppendMessage must strip DataBase64 on returned message: %+v", directMsg.Attachments)
	}
	rawJSON := h.rawAttachmentsJSON(t, directMsg.ID)
	if strings.Contains(rawJSON, "data_base64") || strings.Contains(rawJSON, pngB64[:12]) {
		t.Fatalf("SQLite attachments_json must NEVER contain data_base64: %s", rawJSON)
	}
	if !strings.Contains(rawJSON, `"size_bytes":`) {
		t.Fatalf("SQLite attachments_json must contain size_bytes: %s", rawJSON)
	}
}

func TestWorkroomAttachments_CreateAndFollowUpFreshFileAndPureAttachment(t *testing.T) {
	h := newAttachmentTestHarness(t, nil)
	h.createCoworker(t, "dev", "agy", "workspace-write")

	targetFile := filepath.Join(h.repoDir, "hello.ts")
	if err := os.WriteFile(targetFile, []byte("export const version = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	room := h.createRoomWithWorkspace(t, "rm-att-deliver", true, "dev")
	pngB64, pngLen := makeTestPNGBase64(t, 0xaa, 0xbb, 0xcc)

	// 1. First message (pure attachment, body_md == "") starts session via CreateSession with image + file.
	msg1, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"dev"},
		BodyMD:     "",
		Attachments: []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "first.png"},
			{Type: "project_file", Path: "hello.ts"},
		},
	})
	if err != nil {
		t.Fatalf("PostMessage pure attachment failed: %v", err)
	}
	rawJSON := h.rawAttachmentsJSON(t, msg1.ID)
	if strings.Contains(rawJSON, "data_base64") {
		t.Fatalf("attachments_json leaked data_base64: %s", rawJSON)
	}

	call1 := h.rt.WaitForCall(t, 5*time.Second)
	if call1.Kind != "create" {
		t.Fatalf("expected CreateSession on first message, got %s", call1.Kind)
	}
	if len(call1.Input.Images) != 1 || call1.Input.Images[0].SizeBytes != pngLen || call1.Input.Images[0].DataBase64 != pngB64 {
		t.Fatalf("CreateSession missing resolved image: %+v", call1.Input.Images)
	}
	if len(call1.Input.Files) != 1 || call1.Input.Files[0].RelPath != "hello.ts" || !strings.Contains(call1.Input.Files[0].Content, "version = 1") {
		t.Fatalf("CreateSession missing resolved file: %+v", call1.Input.Files)
	}
	if !strings.Contains(call1.Prompt, "(attachment-only message)") || !strings.Contains(call1.Prompt, "[Attached image: first.png") {
		t.Fatalf("expected attachment-only inbox prompt, got:\n%s", call1.Prompt)
	}

	// Wait for watermark advance + ephemeral image release.
	waitUntil(t, 3*time.Second, "ephemeral image pool released after turn 1", func() bool {
		h.mgr.mu.Lock()
		defer h.mgr.mu.Unlock()
		return len(h.mgr.ephemeralImages) == 0 && h.mgr.ephemeralImageTotalBytes == 0
	})

	// Finish turn 1 (member explicitly marks idle) and also settle any 1-shot idle watchdog turn.
	_ = h.mgr.MarkCoworkerIdle(room.ID, "dev")
	h.rt.EmitTurnFinished(runtime.SessionKey{AgentType: "agy", SessionID: call1.SessionID}, nil)
	watchdogCall := h.rt.WaitForCall(t, 5*time.Second)
	if !strings.Contains(watchdogCall.Prompt, "Idle Room Watchdog") {
		t.Fatalf("expected idle watchdog turn after solo lead went idle, got %q", watchdogCall.Prompt)
	}
	_ = h.mgr.MarkCoworkerIdle(room.ID, "dev")
	h.rt.EmitTurnFinished(runtime.SessionKey{AgentType: "agy", SessionID: call1.SessionID}, nil)
	waitUntil(t, 3*time.Second, "dev idle after watchdog", func() bool {
		m, err := h.store.GetWorkroomMember(room.ID, "dev")
		return err == nil && m.Status == MemberStatusIdle
	})

	// Update hello.ts on disk before follow-up turn to prove fresh disk read at delivery time!
	if err := os.WriteFile(targetFile, []byte("export const version = 2;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	png2B64, png2Len := makeTestPNGBase64(t, 1, 2, 3)

	// 2. Follow-up turn sends via SendPrompt with updated file + new image.
	_, _, err = h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"dev"},
		BodyMD:     "check updated file",
		Attachments: []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: png2B64, Name: "second.png"},
			{Type: "project_file", Path: "hello.ts"},
		},
	})
	if err != nil {
		t.Fatalf("PostMessage follow-up failed: %v", err)
	}

	call2 := h.rt.WaitForCall(t, 5*time.Second)
	if call2.Kind != "send" {
		t.Fatalf("expected SendPrompt on follow-up, got %s", call2.Kind)
	}
	if len(call2.Input.Images) != 1 || call2.Input.Images[0].SizeBytes != png2Len {
		t.Fatalf("SendPrompt missing resolved image: %+v", call2.Input.Images)
	}
	if len(call2.Input.Files) != 1 || !strings.Contains(call2.Input.Files[0].Content, "version = 2") {
		t.Fatalf("SendPrompt must read fresh file content from disk, got: %+v", call2.Input.Files)
	}
}

func TestWorkroomAttachments_MultiRecipientAndBusyQueueBatchBoundary(t *testing.T) {
	h := newAttachmentTestHarness(t, nil)
	h.createCoworker(t, "alice", "agy", "workspace-write")
	h.createCoworker(t, "bob", "agy", "workspace-write")
	room := h.createRoomWithWorkspace(t, "rm-att-multi", false, "alice", "bob")

	pngB64, pngLen := makeTestPNGBase64(t, 0x11, 0x22, 0x33)

	// 1. Multi-recipient @all delivery: both alice and bob receive the image, and pool empties only after both finish delivery.
	_, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"@all"},
		BodyMD:     "look everyone",
		Attachments: []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "shared.png"},
		},
	})
	if err != nil {
		t.Fatalf("PostMessage @all failed: %v", err)
	}

	c1 := h.rt.WaitForCall(t, 5*time.Second)
	c2 := h.rt.WaitForCall(t, 5*time.Second)
	if len(c1.Input.Images) != 1 || len(c2.Input.Images) != 1 {
		t.Fatalf("expected both recipients to receive 1 image, got %d and %d", len(c1.Input.Images), len(c2.Input.Images))
	}
	waitUntil(t, 3*time.Second, "ephemeral pool empty after both recipients advanced", func() bool {
		h.mgr.mu.Lock()
		defer h.mgr.mu.Unlock()
		return len(h.mgr.ephemeralImages) == 0 && h.mgr.ephemeralImageTotalBytes == 0
	})

	// 2. While alice is STILL busy on her first turn, queue 2 messages each carrying 3 images (total 6 > MaxPromptImages=4).
	threeImgs := func(prefix string) []protocol.PromptAttachment {
		return []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: prefix + "-1.png"},
			{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: prefix + "-2.png"},
			{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: prefix + "-3.png"},
		}
	}
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:      room.ID,
		SenderType:  SenderTypeOwner,
		SenderID:    "owner",
		Recipients:  []string{"alice"},
		BodyMD:      "queued batch 1",
		Attachments: threeImgs("b1"),
	}); err != nil {
		t.Fatalf("PostMessage batch 1: %v", err)
	}
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:      room.ID,
		SenderType:  SenderTypeOwner,
		SenderID:    "owner",
		Recipients:  []string{"alice"},
		BodyMD:      "queued batch 2",
		Attachments: threeImgs("b2"),
	}); err != nil {
		t.Fatalf("PostMessage batch 2: %v", err)
	}

	// Verify pool holds 6 * pngLen bytes while alice is busy.
	h.mgr.mu.Lock()
	heldBytes := h.mgr.ephemeralImageTotalBytes
	h.mgr.mu.Unlock()
	if heldBytes != 6*pngLen {
		t.Fatalf("expected %d bytes held in ephemeral pool, got %d", 6*pngLen, heldBytes)
	}

	// Finish alice's initial turn -> must drain ONLY batch 1 (3 images) because 3+3 > MaxPromptImages(4)!
	aliceMember, err := h.store.GetWorkroomMember(room.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	_ = h.mgr.MarkCoworkerIdle(room.ID, "alice")
	h.rt.EmitTurnFinished(runtime.SessionKey{AgentType: "agy", SessionID: aliceMember.SessionID}, nil)

	drain1 := h.rt.WaitForCall(t, 5*time.Second)
	if len(drain1.Input.Images) != 3 || !strings.Contains(drain1.Prompt, "queued batch 1") || strings.Contains(drain1.Prompt, "queued batch 2") {
		t.Fatalf("expected first drain to deliver only batch 1 (3 images), got imgs=%d prompt=%q", len(drain1.Input.Images), drain1.Prompt)
	}

	// Finish drain 1 -> must automatically drain batch 2 (3 images) next!
	_ = h.mgr.MarkCoworkerIdle(room.ID, "alice")
	h.rt.EmitTurnFinished(runtime.SessionKey{AgentType: "agy", SessionID: aliceMember.SessionID}, nil)

	drain2 := h.rt.WaitForCall(t, 5*time.Second)
	if len(drain2.Input.Images) != 3 || !strings.Contains(drain2.Prompt, "queued batch 2") {
		t.Fatalf("expected second drain to deliver batch 2 (3 images), got imgs=%d prompt=%q", len(drain2.Input.Images), drain2.Prompt)
	}

	waitUntil(t, 3*time.Second, "pool returns to 0 bytes after both batches drain", func() bool {
		h.mgr.mu.Lock()
		defer h.mgr.mu.Unlock()
		return len(h.mgr.ephemeralImages) == 0 && h.mgr.ephemeralImageTotalBytes == 0
	})
}

func TestWorkroomAttachments_LifecycleCleanupAndTTLExpiry(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Now()
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	pngB64, pngLen := makeTestPNGBase64(t, 0x44, 0x55, 0x66)

	h := newAttachmentTestHarness(t, func(cfg *ManagerConfig) {
		cfg.EphemeralImageTTL = 2 * time.Second
		cfg.EphemeralImageMaxBytes = pngLen * 2 // tiny cap for pool-full test
	})
	h.mgr.nowFn = getNow
	h.createCoworker(t, "alice", "agy", "workspace-write")
	h.createCoworker(t, "bob", "agy", "workspace-write")
	room := h.createRoomWithWorkspace(t, "rm-att-life", false, "alice", "bob")

	// Pause room so deliveries do not immediately drain while we inspect lifecycle cleanup.
	if _, err := h.mgr.PauseWorkroom(context.Background(), protocol.PauseWorkroomRequest{RoomID: room.ID}); err != nil {
		t.Fatal(err)
	}
	// Put machine in readonly so PostMessage does not auto-deliver while testing pool cleanup.
	h.mgr.OnModeChange(config.ModeReadOnly)

	// 1. Insert 2 images (exact pool cap = 2*pngLen).
	msg1, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"alice", "bob"},
		BodyMD:     "hold 2",
		Attachments: []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "a.png"},
			{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "b.png"},
		},
	})
	if err != nil {
		t.Fatalf("PostMessage within cap failed: %v", err)
	}

	// 2. Adding a 3rd image exceeds EphemeralImageMaxBytes -> fail-fast ERR_BAD_REQUEST.
	_, _, capErr := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"alice"},
		BodyMD:     "overflow pool",
		Attachments: []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "c.png"},
		},
	})
	var rpcErr *protocol.RPCError
	if !errors.As(capErr, &rpcErr) || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected pool capacity ERR_BAD_REQUEST, got %v", capErr)
	}

	// 3. RemoveWorkroomMember(bob) drops bob from pendingTargets; entry stays for alice.
	if _, err := h.mgr.RemoveWorkroomMember(context.Background(), protocol.RemoveWorkroomMemberRequest{
		RoomID:     room.ID,
		CoworkerID: "bob",
	}); err != nil {
		t.Fatalf("RemoveWorkroomMember: %v", err)
	}
	h.mgr.mu.Lock()
	entry := h.mgr.ephemeralImages[msg1.ID]
	_, hasAlice := entry.pendingTargets["alice"]
	_, hasBob := entry.pendingTargets["bob"]
	h.mgr.mu.Unlock()
	if !hasAlice || hasBob {
		t.Fatalf("expected alice pending and bob removed, got alice=%v bob=%v", hasAlice, hasBob)
	}

	// 4. Advance clock past TTL -> delivery notes expired image explicitly instead of silently dropping.
	advance(3 * time.Second)
	h.mgr.OnModeChange(config.ModeControl)
	call := h.rt.WaitForCall(t, 5*time.Second)
	if len(call.Input.Images) != 0 {
		t.Fatalf("expected 0 images after TTL expiry, got %d", len(call.Input.Images))
	}
	if !strings.Contains(call.Prompt, "[Image attachment unavailable (expired/restarted): a.png") {
		t.Fatalf("expected explicit expired image notice in prompt, got:\n%s", call.Prompt)
	}

	// 5. ArchiveWorkroom clears any remaining room images immediately.
	h.mgr.OnModeChange(config.ModeReadOnly)
	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"alice"},
		BodyMD:     "before archive",
		Attachments: []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "arch.png"},
		},
	}); err != nil {
		t.Fatalf("PostMessage before archive: %v", err)
	}
	if _, err := h.mgr.ArchiveWorkroom(context.Background(), protocol.ArchiveWorkroomRequest{RoomID: room.ID}); err != nil {
		t.Fatalf("ArchiveWorkroom: %v", err)
	}
	h.mgr.mu.Lock()
	afterArchiveCount := len(h.mgr.ephemeralImages)
	afterArchiveBytes := h.mgr.ephemeralImageTotalBytes
	h.mgr.mu.Unlock()
	if afterArchiveCount != 0 || afterArchiveBytes != 0 {
		t.Fatalf("ArchiveWorkroom must clear room ephemeral images, got count=%d bytes=%d", afterArchiveCount, afterArchiveBytes)
	}
}

func TestWorkroomAttachments_UnsupportedImageCLITwoLayerGuard(t *testing.T) {
	h := newAttachmentTestHarness(t, nil)
	h.createCoworker(t, "noimg", "omp", "workspace-write")
	h.createCoworker(t, "coldcli", "kimi-code", "workspace-write")
	room := h.createRoomWithWorkspace(t, "rm-att-noimg", false, "noimg", "coldcli")
	pngB64, _ := makeTestPNGBase64(t, 0x99, 0x88, 0x77)

	// Layer 1: CachedImageSupport("omp") == (false, true) -> immediate fail-fast, 0 messages persisted.
	h.rt.mu.Lock()
	h.rt.imageSupport["omp"] = mockImageCap{supported: false, known: true}
	h.rt.imageSupport["kimi-code"] = mockImageCap{supported: false, known: false}
	h.rt.mu.Unlock()

	_, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"noimg"},
		BodyMD:     "look at image",
		Attachments: []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "nope.png"},
		},
	})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrBadRequest || !strings.Contains(rpcErr.Message, "@noimg") || !strings.Contains(rpcErr.Message, "omp") {
		t.Fatalf("expected Layer 1 ERR_BAD_REQUEST naming @noimg and omp, got %v", err)
	}
	msgs, _, _ := h.store.ListMessages(room.ID, 0, 0, 20)
	if len(msgs) != 0 {
		t.Fatalf("Layer 1 fast-reject must persist 0 messages, got %d", len(msgs))
	}

	// Layer 2: CachedImageSupport("kimi-code") == (false, false) -> PostMessage accepts,
	// CreateSession returns unsupported image error -> member marked error & removed from
	// pendingTargets so subsequent plain-text recovery does NOT loop on the rejected image.
	h.rt.mu.Lock()
	h.rt.failNextCreate = &protocol.RPCError{
		Code:    protocol.ErrBadRequest,
		Message: "kimi-code acp does not support image attachments",
	}
	h.rt.mu.Unlock()

	if _, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
		RoomID:     room.ID,
		SenderType: SenderTypeOwner,
		SenderID:   "owner",
		Recipients: []string{"coldcli"},
		BodyMD:     "cold start with image",
		Attachments: []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "cold.png"},
		},
	}); err != nil {
		t.Fatalf("PostMessage coldcli failed: %v", err)
	}

	waitUntil(t, 3*time.Second, "coldcli marked error, owner notified, and ephemeral target released", func() bool {
		m, err := h.store.GetWorkroomMember(room.ID, "coldcli")
		if err != nil || m.Status != MemberStatusError {
			return false
		}
		h.mgr.mu.Lock()
		emptyPool := len(h.mgr.ephemeralImages) == 0 && h.mgr.ephemeralImageTotalBytes == 0
		h.mgr.mu.Unlock()
		h.mu.Lock()
		notifiedOwner := len(h.ownerNotf) > 0
		h.mu.Unlock()
		return emptyPool && notifiedOwner
	})

	// Follow-up plain text recovery via AbortMember -> idle must drain cleanly with 0 images (no infinite retry loop).
	if _, err := h.mgr.AbortMember(context.Background(), room.ID, "coldcli"); err != nil {
		t.Fatalf("AbortMember recovery: %v", err)
	}
	recoveryCall := h.rt.WaitForCall(t, 5*time.Second)
	if recoveryCall.AgentType != "kimi-code" {
		t.Fatalf("expected kimi-code recovery call, got %s", recoveryCall.AgentType)
	}
	if len(recoveryCall.Input.Images) != 0 {
		t.Fatalf("expected 0 images on recovery turn after Layer 2 rejection, got %d", len(recoveryCall.Input.Images))
	}
	if !strings.Contains(recoveryCall.Prompt, "[Image attachment unavailable (expired/restarted): cold.png") {
		t.Fatalf("expected unavailable image notice on recovery turn, got:\n%s", recoveryCall.Prompt)
	}
}

func makeSizedTestPNGBase64(t *testing.T, width, height int) (string, int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x*7 + y*13) & 0xff),
				G: uint8((x*11 + y*5) & 0xff),
				B: uint8((x*3 + y*17) & 0xff),
				A: 0xff,
			})
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatalf("encode uncompressed png: %v", err)
	}
	raw := buf.Bytes()
	return base64.StdEncoding.EncodeToString(raw), len(raw)
}

func TestWorkroomAttachments_ConcurrentEphemeralPoolCapacityNoTOCTOU(t *testing.T) {
	// Produce a real PNG ~3.9 KiB so under an 8 KiB cap at most 2 concurrent posts fit.
	pngB64, pngLen := makeSizedTestPNGBase64(t, 36, 36)
	const maxCap = 8 * 1024
	if pngLen < 3*1024 || pngLen*2 > maxCap || pngLen*3 <= maxCap {
		t.Fatalf("unexpected test PNG size %d for 8 KiB cap (want 2*len <= %d < 3*len)", pngLen, maxCap)
	}

	h := newAttachmentTestHarness(t, func(cfg *ManagerConfig) {
		cfg.EphemeralImageMaxBytes = maxCap
	})
	h.createCoworker(t, "alice", "agy", "workspace-write")
	room := h.createRoomWithWorkspace(t, "rm-att-race", false, "alice")

	// Keep machine in read-only during the concurrent burst so committed images stay
	// in the pool and cannot drain out between goroutines.
	h.mgr.OnModeChange(config.ModeReadOnly)

	const workers = 10
	startGate := make(chan struct{})
	stopMonitor := make(chan struct{})
	var monitorWG sync.WaitGroup
	var peakObserved int
	var exceededCap bool
	monitorWG.Add(1)
	go func() {
		defer monitorWG.Done()
		for {
			h.mgr.mu.Lock()
			inUse := h.mgr.ephemeralImageTotalBytes + h.mgr.ephemeralImageReservedBytes
			h.mgr.mu.Unlock()
			if inUse > peakObserved {
				peakObserved = inUse
			}
			if inUse > maxCap {
				exceededCap = true
			}
			select {
			case <-stopMonitor:
				return
			default:
			}
		}
	}()

	var wg sync.WaitGroup
	var mu sync.Mutex
	succeeded := 0
	rejected := 0
	var unexpectedErrs []error

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startGate
			_, _, err := h.mgr.PostMessage(context.Background(), PostMessageInput{
				RoomID:     room.ID,
				SenderType: SenderTypeOwner,
				SenderID:   "owner",
				Recipients: []string{"alice"},
				BodyMD:     "concurrent image burst",
				Attachments: []protocol.PromptAttachment{
					{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "burst.png"},
				},
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				succeeded++
				return
			}
			var rpcErr *protocol.RPCError
			if errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrBadRequest {
				rejected++
			} else {
				unexpectedErrs = append(unexpectedErrs, err)
			}
		}(i)
	}

	close(startGate)
	wg.Wait()
	close(stopMonitor)
	monitorWG.Wait()

	if len(unexpectedErrs) > 0 {
		t.Fatalf("unexpected non-capacity errors during concurrent burst: %v", unexpectedErrs)
	}
	if exceededCap {
		t.Fatalf("ephemeral pool capacity breached during concurrent burst: peak=%d > max=%d", peakObserved, maxCap)
	}
	if succeeded != 2 || rejected != workers-2 {
		t.Fatalf("expected exactly 2 succeeded and %d rejected, got succeeded=%d rejected=%d", workers-2, succeeded, rejected)
	}

	// Verify SQLite has exactly 2 persisted messages (zero dirty rows from rejected requests).
	db, err := sql.Open("sqlite", h.dbPath)
	if err != nil {
		t.Fatalf("open coworkers.db: %v", err)
	}
	defer db.Close()
	var rowCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM workroom_messages WHERE room_id = ?`, room.ID).Scan(&rowCount); err != nil {
		t.Fatalf("count workroom_messages: %v", err)
	}
	if rowCount != 2 {
		t.Fatalf("expected exactly 2 persisted rows in SQLite, got %d", rowCount)
	}

	// Verify reserved bytes returned to 0 and total bytes equals exact 2 committed images.
	h.mgr.mu.Lock()
	reserved := h.mgr.ephemeralImageReservedBytes
	total := h.mgr.ephemeralImageTotalBytes
	poolEntries := len(h.mgr.ephemeralImages)
	h.mgr.mu.Unlock()
	if reserved != 0 {
		t.Fatalf("expected ephemeralImageReservedBytes == 0 after burst, got %d", reserved)
	}
	if total != 2*pngLen || poolEntries != 2 {
		t.Fatalf("expected total=%d entries=2, got total=%d entries=%d", 2*pngLen, total, poolEntries)
	}

	// Also verify reservation release/commit idempotency (double release and zero-target commit).
	res1, capErr := h.mgr.reserveEphemeralImageCapacity(128)
	if capErr != nil {
		t.Fatalf("reserve 128 bytes: %v", capErr)
	}
	res1.release()
	res1.release() // idempotent
	res2, capErr := h.mgr.reserveEphemeralImageCapacity(128)
	if capErr != nil {
		t.Fatalf("reserve 128 bytes #2: %v", capErr)
	}
	res2.commit(room.ID, 999999, nil, nil) // zero targets must release reservation without storing
	res2.release()                         // idempotent after commit

	h.mgr.mu.Lock()
	finalReserved := h.mgr.ephemeralImageReservedBytes
	finalTotal := h.mgr.ephemeralImageTotalBytes
	h.mgr.mu.Unlock()
	if finalReserved != 0 || finalTotal != 2*pngLen {
		t.Fatalf("expected reserved=0 total=%d after idempotency checks, got reserved=%d total=%d", 2*pngLen, finalReserved, finalTotal)
	}
}
