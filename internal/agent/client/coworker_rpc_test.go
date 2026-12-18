package client

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/coworker"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

type stubCoworkerService struct {
	errOverride error
	calls       []string
}

func (s *stubCoworkerService) record(name string) {
	s.calls = append(s.calls, name)
}

func (s *stubCoworkerService) ListCoworkers(_ context.Context, req protocol.ListCoworkersRequest) (*protocol.ListCoworkersResponse, error) {
	s.record("list_coworkers")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.ListCoworkersResponse{
		MachineID: "m1",
		Coworkers: []protocol.CoworkerSummary{{ID: "dev", Name: "Dev", TrustStatus: "trusted"}},
	}, nil
}

func (s *stubCoworkerService) GetCoworker(_ context.Context, req protocol.GetCoworkerRequest) (*protocol.GetCoworkerResponse, error) {
	s.record("get_coworker")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.GetCoworkerResponse{
		Coworker: protocol.CoworkerDetail{
			Summary: protocol.CoworkerSummary{ID: req.ID, Name: "Dev", TrustStatus: "trusted"},
			SoulMD:  "# Dev",
		},
	}, nil
}

func (s *stubCoworkerService) ListWorkrooms(_ context.Context, _ protocol.ListWorkroomsRequest) (*protocol.ListWorkroomsResponse, error) {
	s.record("list_workrooms")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.ListWorkroomsResponse{
		MachineID: "m1",
		Workrooms: []protocol.WorkroomSummary{{ID: "rm-1", Title: "Room 1", Status: "active"}},
	}, nil
}

func (s *stubCoworkerService) GetWorkroom(_ context.Context, req protocol.GetWorkroomRequest) (*protocol.GetWorkroomResponse, error) {
	s.record("get_workroom")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.GetWorkroomResponse{
		Workroom: protocol.WorkroomSummary{ID: req.RoomID, Title: "Room 1", Status: "active"},
		Messages: []protocol.WorkroomMessage{},
	}, nil
}

func (s *stubCoworkerService) CreateCoworker(_ context.Context, req protocol.CreateCoworkerRequest) (*protocol.CreateCoworkerResponse, error) {
	s.record("create_coworker")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.CreateCoworkerResponse{
		OK:       true,
		Coworker: protocol.CoworkerDetail{Summary: protocol.CoworkerSummary{ID: req.ID, ScopeRoot: req.ScopeRoot}},
	}, nil
}

func (s *stubCoworkerService) UpdateCoworker(_ context.Context, req protocol.UpdateCoworkerRequest) (*protocol.UpdateCoworkerResponse, error) {
	s.record("update_coworker")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.UpdateCoworkerResponse{
		OK:       true,
		Coworker: protocol.CoworkerDetail{Summary: protocol.CoworkerSummary{ID: req.ID, ScopeRoot: req.ScopeRoot}},
	}, nil
}

func (s *stubCoworkerService) DeleteCoworker(_ context.Context, _ protocol.DeleteCoworkerRequest) (*protocol.DeleteCoworkerResponse, error) {
	s.record("delete_coworker")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.DeleteCoworkerResponse{OK: true}, nil
}

func (s *stubCoworkerService) TrustCoworker(_ context.Context, req protocol.TrustCoworkerRequest) (*protocol.TrustCoworkerResponse, error) {
	s.record("trust_coworker")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.TrustCoworkerResponse{
		OK:       true,
		Coworker: protocol.CoworkerSummary{ID: req.ID, ScopeRoot: req.ScopeRoot, TrustStatus: "trusted"},
	}, nil
}

func (s *stubCoworkerService) AIDraftCoworkerRPC(_ context.Context, _ protocol.AIDraftCoworkerRequest) (*protocol.AIDraftCoworkerResponse, error) {
	s.record("ai_draft_coworker")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.AIDraftCoworkerResponse{
		Draft: protocol.CoworkerTemplate{ID: "draft-1", Category: "draft", Name: "Draft"},
	}, nil
}

func (s *stubCoworkerService) CreateWorkroom(_ context.Context, req protocol.CreateWorkroomRequest) (*protocol.CreateWorkroomResponse, error) {
	s.record("create_workroom")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.CreateWorkroomResponse{
		OK:       true,
		Workroom: protocol.WorkroomSummary{ID: "rm-1", Title: req.Title, Status: "active"},
	}, nil
}

func (s *stubCoworkerService) UpdateWorkroom(_ context.Context, req protocol.UpdateWorkroomRequest) (*protocol.UpdateWorkroomResponse, error) {
	s.record("update_workroom")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.UpdateWorkroomResponse{
		OK:       true,
		Workroom: protocol.WorkroomSummary{ID: req.RoomID, Status: "active"},
	}, nil
}

func (s *stubCoworkerService) PostWorkroomMessage(_ context.Context, req protocol.PostWorkroomMessageRequest) (*protocol.PostWorkroomMessageResponse, error) {
	s.record("post_workroom_message")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.PostWorkroomMessageResponse{
		OK:      true,
		Message: protocol.WorkroomMessage{ID: 1, RoomID: req.RoomID, BodyMD: req.BodyMD},
	}, nil
}

func (s *stubCoworkerService) PauseWorkroom(_ context.Context, req protocol.PauseWorkroomRequest) (*protocol.PauseWorkroomResponse, error) {
	s.record("pause_workroom")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.PauseWorkroomResponse{
		OK:       true,
		Workroom: protocol.WorkroomSummary{ID: req.RoomID, Status: "paused"},
	}, nil
}

func (s *stubCoworkerService) ResumeWorkroom(_ context.Context, req protocol.ResumeWorkroomRequest) (*protocol.ResumeWorkroomResponse, error) {
	s.record("resume_workroom")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.ResumeWorkroomResponse{
		OK:       true,
		Workroom: protocol.WorkroomSummary{ID: req.RoomID, Status: "active"},
	}, nil
}

func (s *stubCoworkerService) ArchiveWorkroom(_ context.Context, req protocol.ArchiveWorkroomRequest) (*protocol.ArchiveWorkroomResponse, error) {
	s.record("archive_workroom")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.ArchiveWorkroomResponse{
		OK:       true,
		Workroom: protocol.WorkroomSummary{ID: req.RoomID, Status: "archived"},
	}, nil
}

func (s *stubCoworkerService) InviteWorkroomMember(_ context.Context, req protocol.InviteWorkroomMemberRequest) (*protocol.InviteWorkroomMemberResponse, error) {
	s.record("invite_workroom_member")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.InviteWorkroomMemberResponse{
		OK:       true,
		Member:   protocol.WorkroomMember{RoomID: req.RoomID, CoworkerID: req.CoworkerID},
		Workroom: protocol.WorkroomSummary{ID: req.RoomID},
	}, nil
}

func (s *stubCoworkerService) RemoveWorkroomMember(_ context.Context, req protocol.RemoveWorkroomMemberRequest) (*protocol.RemoveWorkroomMemberResponse, error) {
	s.record("remove_workroom_member")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.RemoveWorkroomMemberResponse{
		OK:       true,
		Workroom: protocol.WorkroomSummary{ID: req.RoomID},
	}, nil
}

func (s *stubCoworkerService) SetWorkroomLead(_ context.Context, req protocol.SetWorkroomLeadRequest) (*protocol.SetWorkroomLeadResponse, error) {
	s.record("set_workroom_lead")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.SetWorkroomLeadResponse{
		OK:       true,
		Workroom: protocol.WorkroomSummary{ID: req.RoomID, LeadCoworkerID: req.LeadCoworkerID},
	}, nil
}

func (s *stubCoworkerService) RefreshWorkroomMember(_ context.Context, req protocol.RefreshWorkroomMemberRequest) (*protocol.RefreshWorkroomMemberResponse, error) {
	s.record("refresh_workroom_member")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.RefreshWorkroomMemberResponse{
		OK:     true,
		Member: protocol.WorkroomMember{RoomID: req.RoomID, CoworkerID: req.CoworkerID},
	}, nil
}

func (s *stubCoworkerService) AbortWorkroomMember(_ context.Context, req protocol.AbortWorkroomMemberRequest) (*protocol.AbortWorkroomMemberResponse, error) {
	s.record("abort_workroom_member")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.AbortWorkroomMemberResponse{
		OK:     true,
		Member: protocol.WorkroomMember{RoomID: req.RoomID, CoworkerID: req.CoworkerID, Status: "idle"},
	}, nil
}

func newCoworkerTestTunnel(t *testing.T, mode string) (*TunnelClient, *guard.Guard, ed25519.PrivateKey, string, string) {
	t.Helper()
	tmp := t.TempDir()
	allowedDir := filepath.Join(tmp, "workspace")
	outsideDir := filepath.Join(tmp, "outside")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatalf("mkdir allowedDir: %v", err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir outsideDir: %v", err)
	}
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair owner: %v", err)
	}
	_, machinePriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair machine: %v", err)
	}
	cfg := &config.Config{
		MachineID:   "m1",
		MachineName: "devbox",
		OwnerPubKey: crypto.EncodePublicKey(ownerPub),
		Mode:        mode,
		EnabledCLIs: []string{"codex", "agy"},
		AllowedRoots: []string{
			allowedDir,
		},
	}
	g, err := guard.New(cfg, filepath.Join(tmp, "audit.jsonl"))
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}
	fileSvc := files.NewService(g, nil)
	tc := NewTunnelClient(cfg, machinePriv, g, nil, nil, fileSvc, nil)
	return tc, g, ownerPriv, allowedDir, outsideDir
}

func signCoworkerRPC(t *testing.T, priv ed25519.PrivateKey, machineID, action string, seq int, payload any) json.RawMessage {
	t.Helper()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	canon, err := protocol.CanonicalPayloadBytes(rawPayload)
	if err != nil {
		t.Fatalf("CanonicalPayloadBytes: %v", err)
	}
	env := protocol.SignedWriteEnvelope{
		ReqID:     fmt.Sprintf("req-%s-%d", action, seq),
		Action:    action,
		MachineID: machineID,
		IssuedAt:  time.Now().Unix(),
		Nonce:     fmt.Sprintf("nonce-%s-%d", action, seq),
		Payload:   json.RawMessage(canon),
	}
	msg, err := protocol.CanonicalWriteBytes(env)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes: %v", err)
	}
	env.OwnerSig = crypto.SignBytes(priv, msg)
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal env: %v", err)
	}
	return json.RawMessage(b)
}

func TestCoworkerRPC_All4ReadAnd16SignedWrites(t *testing.T) {
	tc, _, ownerPriv, allowedDir, outsideDir := newCoworkerTestTunnel(t, config.ModeControl)
	stub := &stubCoworkerService{}
	tc.SetCoworker(stub)
	ctx := context.Background()

	// --- 4 Read RPCs ---
	readCases := []struct {
		action  string
		payload any
	}{
		{protocol.ActionListCoworkers, protocol.ListCoworkersRequest{IncludeTemplates: true}},
		{protocol.ActionGetCoworker, protocol.GetCoworkerRequest{ID: "dev"}},
		{protocol.ActionListWorkrooms, protocol.ListWorkroomsRequest{}},
		{protocol.ActionGetWorkroom, protocol.GetWorkroomRequest{RoomID: "rm-1"}},
	}
	for _, rc := range readCases {
		raw, _ := json.Marshal(rc.payload)
		res, rpcErr := tc.dispatch(ctx, rc.action, raw)
		if rpcErr != nil {
			t.Fatalf("read action %s failed: %+v", rc.action, rpcErr)
		}
		if res == nil {
			t.Fatalf("read action %s returned nil result", rc.action)
		}
	}

	// Read with outside scope_root must be rejected.
	badScope, _ := json.Marshal(protocol.ListCoworkersRequest{ScopeRoot: outsideDir})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionListCoworkers, badScope); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for outside scope_root, got %+v", rpcErr)
	}

	// --- 16 Signed Write RPCs ---
	title := "Updated Title"
	name := "Dev Updated"
	writeCases := []struct {
		action  string
		payload any
	}{
		{protocol.ActionCreateCoworker, protocol.CreateCoworkerRequest{ID: "dev", Name: "Dev", Runtime: protocol.CoworkerRuntimeSpec{CLI: "codex"}}},
		{protocol.ActionUpdateCoworker, protocol.UpdateCoworkerRequest{ID: "dev", Name: &name}},
		{protocol.ActionDeleteCoworker, protocol.DeleteCoworkerRequest{ID: "dev"}},
		{protocol.ActionTrustCoworker, protocol.TrustCoworkerRequest{ID: "dev", ScopeRoot: allowedDir, ConfigHash: "abc", Trusted: true}},
		{protocol.ActionAIDraftCoworker, protocol.AIDraftCoworkerRequest{Prompt: "Design a QA reviewer", CLI: "codex"}},
		{protocol.ActionCreateWorkroom, protocol.CreateWorkroomRequest{
			Title: "Sprint Room",
			Workspaces: []protocol.WorkroomWorkspaceMount{
				{ID: "main", Path: allowedDir, Access: "rw", IsPrimary: true},
			},
		}},
		{protocol.ActionUpdateWorkroom, protocol.UpdateWorkroomRequest{RoomID: "rm-1", Title: &title}},
		{protocol.ActionPostWorkroomMessage, protocol.PostWorkroomMessageRequest{RoomID: "rm-1", BodyMD: "Hello team"}},
		{protocol.ActionPauseWorkroom, protocol.PauseWorkroomRequest{RoomID: "rm-1"}},
		{protocol.ActionResumeWorkroom, protocol.ResumeWorkroomRequest{RoomID: "rm-1"}},
		{protocol.ActionArchiveWorkroom, protocol.ArchiveWorkroomRequest{RoomID: "rm-1", RemoveWorktrees: false}},
		{protocol.ActionInviteWorkroomMember, protocol.InviteWorkroomMemberRequest{RoomID: "rm-1", CoworkerID: "dev"}},
		{protocol.ActionRemoveWorkroomMember, protocol.RemoveWorkroomMemberRequest{RoomID: "rm-1", CoworkerID: "dev"}},
		{protocol.ActionSetWorkroomLead, protocol.SetWorkroomLeadRequest{RoomID: "rm-1", LeadCoworkerID: "dev"}},
		{protocol.ActionRefreshWorkroomMember, protocol.RefreshWorkroomMemberRequest{RoomID: "rm-1", CoworkerID: "dev", HandoffSummary: "summary"}},
		{protocol.ActionAbortWorkroomMember, protocol.AbortWorkroomMemberRequest{RoomID: "rm-1", CoworkerID: "dev"}},
	}

	if len(writeCases) != 16 {
		t.Fatalf("expected 16 write actions, got %d", len(writeCases))
	}

	for i, wc := range writeCases {
		// 1. Unsigned write must be rejected.
		unsignedPayload, _ := json.Marshal(wc.payload)
		if _, rpcErr := tc.dispatch(ctx, wc.action, unsignedPayload); rpcErr == nil {
			t.Fatalf("unsigned write %s should be rejected", wc.action)
		}

		// 2. Properly signed write must succeed.
		signed := signCoworkerRPC(t, ownerPriv, "m1", wc.action, i+1, wc.payload)
		res, rpcErr := tc.dispatch(ctx, wc.action, signed)
		if rpcErr != nil {
			t.Fatalf("signed write %s failed: %+v", wc.action, rpcErr)
		}
		if res == nil {
			t.Fatalf("signed write %s returned nil result", wc.action)
		}
	}

	// --- Readonly mode rejection on ALL 16 writes ---
	tcRO, _, ownerPrivRO, allowedDirRO, _ := newCoworkerTestTunnel(t, config.ModeReadOnly)
	tcRO.SetCoworker(&stubCoworkerService{})
	for i, wc := range writeCases {
		// Replace allowedDir if needed for trust/create_workroom
		payload := wc.payload
		if wc.action == protocol.ActionTrustCoworker {
			payload = protocol.TrustCoworkerRequest{ID: "dev", ScopeRoot: allowedDirRO, ConfigHash: "abc", Trusted: true}
		} else if wc.action == protocol.ActionCreateWorkroom {
			payload = protocol.CreateWorkroomRequest{
				Title:      "Sprint Room",
				Workspaces: []protocol.WorkroomWorkspaceMount{{ID: "main", Path: allowedDirRO, Access: "rw"}},
			}
		}
		signed := signCoworkerRPC(t, ownerPrivRO, "m1", wc.action, 100+i, payload)
		if _, rpcErr := tcRO.dispatch(ctx, wc.action, signed); rpcErr == nil || rpcErr.Code != protocol.ErrMachineReadOnly {
			t.Fatalf("readonly mode write %s: expected ERR_MACHINE_READONLY, got %+v", wc.action, rpcErr)
		}
	}
}

func TestCoworkerRPC_GuardsAndSecretRedaction(t *testing.T) {
	tc, _, ownerPriv, _, outsideDir := newCoworkerTestTunnel(t, config.ModeControl)
	stub := &stubCoworkerService{}
	tc.SetCoworker(stub)
	ctx := context.Background()

	// Disallowed CLI rejected on create_coworker.
	signed := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionCreateCoworker, 1, protocol.CreateCoworkerRequest{
		ID:      "bad",
		Name:    "Bad",
		Runtime: protocol.CoworkerRuntimeSpec{CLI: "forbidden-cli"},
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionCreateCoworker, signed); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for disallowed CLI, got %+v", rpcErr)
	}

	// Workspace outside allowed_roots rejected on create_workroom.
	signed = signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionCreateWorkroom, 2, protocol.CreateWorkroomRequest{
		Title: "Bad Room",
		Workspaces: []protocol.WorkroomWorkspaceMount{
			{ID: "bad", Path: outsideDir, Access: "rw"},
		},
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionCreateWorkroom, signed); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for workspace outside allowed_roots, got %+v", rpcErr)
	}

	// Error containing room_token must be scrubbed.
	stub.errOverride = errors.New("failed auth with room_token=super-secret-hex-99999")
	raw, _ := json.Marshal(protocol.GetWorkroomRequest{RoomID: "rm-1"})
	_, rpcErr := tc.dispatch(ctx, protocol.ActionGetWorkroom, raw)
	if rpcErr == nil {
		t.Fatalf("expected error")
	}
	if strings.Contains(rpcErr.Message, "super-secret-hex-99999") {
		t.Fatalf("room_token leaked in RPC error message: %q", rpcErr.Message)
	}
	if !strings.Contains(rpcErr.Message, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in error message, got %q", rpcErr.Message)
	}
}

func TestCoworkerRPC_RealManagerEndToEndAndZeroTokenLeak(t *testing.T) {
	tc, g, ownerPriv, allowedDir, _ := newCoworkerTestTunnel(t, config.ModeControl)
	globalDir := filepath.Join(t.TempDir(), ".hydra")
	cwStore, err := coworker.OpenStore(filepath.Join(globalDir, "coworkers.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer cwStore.Close()

	roster := coworker.NewRoster(globalDir, cwStore, g.FSPolicy())
	mgr, err := coworker.NewManager(coworker.ManagerConfig{
		MachineID: "m1",
		GlobalDir: globalDir,
		Store:     cwStore,
		Roster:    roster,
		Guard:     g,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	tc.SetCoworker(mgr)
	tc.files.SetWorkroomRootResolver(mgr.ResolveAllowedWorkroomRoot)
	ctx := context.Background()

	// 1. Create a global coworker via signed RPC.
	createCW := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionCreateCoworker, 1, protocol.CreateCoworkerRequest{
		ID:      "architect",
		Name:    "Architect",
		Runtime: protocol.CoworkerRuntimeSpec{CLI: "codex"},
		SoulMD:  "# Architect\nYou design systems.",
	})
	res, rpcErr := tc.dispatch(ctx, protocol.ActionCreateCoworker, createCW)
	if rpcErr != nil {
		t.Fatalf("create_coworker: %+v", rpcErr)
	}
	if !res.(*protocol.CreateCoworkerResponse).OK {
		t.Fatalf("expected create_coworker ok=true")
	}

	// 2. Create a Workroom with that coworker and an allowed workspace.
	createRoom := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionCreateWorkroom, 2, protocol.CreateWorkroomRequest{
		Title:          "Architecture Review",
		Goal:           "Review RPC boundaries",
		LeadCoworkerID: "architect",
		Workspaces: []protocol.WorkroomWorkspaceMount{
			{ID: "repo", Path: allowedDir, Access: "rw", IsPrimary: true},
		},
		Members: []protocol.WorkroomMemberInviteSpec{
			{CoworkerID: "architect"},
		},
	})
	roomRes, rpcErr := tc.dispatch(ctx, protocol.ActionCreateWorkroom, createRoom)
	if rpcErr != nil {
		t.Fatalf("create_workroom: %+v", rpcErr)
	}
	roomID := roomRes.(*protocol.CreateWorkroomResponse).Workroom.ID

	// Verify the secret room_token exists in DB and NEVER appears in any RPC response.
	secretToken, err := cwStore.GetWorkroomToken(roomID)
	if err != nil || len(secretToken) < 16 {
		t.Fatalf("expected persisted room token, got %q err=%v", secretToken, err)
	}

	checkNoTokenLeak := func(label string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal %s: %v", label, err)
		}
		if strings.Contains(string(b), secretToken) || strings.Contains(string(b), "room_token") {
			t.Fatalf("%s leaked room_token: %s", label, string(b))
		}
	}
	checkNoTokenLeak("create_workroom", roomRes)

	listRes, rpcErr := tc.dispatch(ctx, protocol.ActionListWorkrooms, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("list_workrooms: %+v", rpcErr)
	}
	checkNoTokenLeak("list_workrooms", listRes)

	getRaw, _ := json.Marshal(protocol.GetWorkroomRequest{RoomID: roomID})
	getRes, rpcErr := tc.dispatch(ctx, protocol.ActionGetWorkroom, getRaw)
	if rpcErr != nil {
		t.Fatalf("get_workroom: %+v", rpcErr)
	}
	checkNoTokenLeak("get_workroom", getRes)

	// 3. Verify read-only file browsing for room scratch dir works, while secret & escape paths are blocked.
	scratchDir := filepath.Join(globalDir, "workrooms", roomID, "scratch")
	if err := os.MkdirAll(scratchDir, 0o700); err != nil {
		t.Fatalf("mkdir scratch: %v", err)
	}
	if err := os.WriteFile(filepath.Join(scratchDir, "notes.md"), []byte("# Notes\n"), 0o600); err != nil {
		t.Fatalf("write notes.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(scratchDir, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	if err := os.WriteFile(filepath.Join(globalDir, "machine.key"), []byte("PRIVATE"), 0o600); err != nil {
		t.Fatalf("write machine.key: %v", err)
	}
	_ = os.Symlink(filepath.Join(globalDir, "machine.key"), filepath.Join(scratchDir, "escape.txt"))

	readOK, readErr := tc.files.ReadFile(scratchDir, "notes.md")
	if readErr != nil || readOK.Content != "# Notes\n" {
		t.Fatalf("expected readable notes.md in room scratch dir, got res=%+v err=%+v", readOK, readErr)
	}
	if _, envErr := tc.files.ReadFile(scratchDir, ".env"); envErr == nil || envErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected .env blocked in room scratch dir, got %+v", envErr)
	}
	if _, escErr := tc.files.ReadFile(scratchDir, "escape.txt"); escErr == nil || escErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected symlink escape blocked in room scratch dir, got %+v", escErr)
	}
	if _, dbErr := tc.files.ReadFile(globalDir, "coworkers.db"); dbErr == nil || dbErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected globalDir/coworkers.db blocked, got %+v", dbErr)
	}
}
