package client

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

func (s *stubCoworkerService) AIDraftCoworkerRPC(_ context.Context, req protocol.AIDraftCoworkerRequest) (*protocol.AIDraftCoworkerResponse, error) {
	s.record("ai_draft_coworker")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.AIDraftCoworkerResponse{
		OK:  true,
		Job: protocol.CoworkerDraftJob{JobID: "draft-1", Status: "running", Prompt: req.Prompt, CLI: req.CLI},
	}, nil
}

func (s *stubCoworkerService) CancelCoworkerDraftRPC(_ context.Context, req protocol.CancelCoworkerDraftRequest) (*protocol.CancelCoworkerDraftResponse, error) {
	s.record("cancel_coworker_draft")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.CancelCoworkerDraftResponse{
		OK:  true,
		Job: &protocol.CoworkerDraftJob{JobID: req.JobID, Status: "cancelled"},
	}, nil
}

func (s *stubCoworkerService) DismissCoworkerDraftRPC(_ context.Context, _ protocol.DismissCoworkerDraftRequest) (*protocol.DismissCoworkerDraftResponse, error) {
	s.record("dismiss_coworker_draft")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.DismissCoworkerDraftResponse{OK: true}, nil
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

func (s *stubCoworkerService) AcknowledgeWorkroom(_ context.Context, req protocol.AcknowledgeWorkroomRequest) (*protocol.AcknowledgeWorkroomResponse, error) {
	s.record("acknowledge_workroom")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.AcknowledgeWorkroomResponse{
		OK:       true,
		Workroom: protocol.WorkroomSummary{ID: req.RoomID, Status: "active", NeedsOwnerAttention: false},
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

func (s *stubCoworkerService) UnarchiveWorkroom(_ context.Context, req protocol.UnarchiveWorkroomRequest) (*protocol.UnarchiveWorkroomResponse, error) {
	s.record("unarchive_workroom")
	if s.errOverride != nil {
		return nil, s.errOverride
	}
	return &protocol.UnarchiveWorkroomResponse{
		OK:       true,
		Workroom: protocol.WorkroomSummary{ID: req.RoomID, Status: "paused", PauseReason: "owner_paused"},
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
		{protocol.ActionAcknowledgeWorkroom, protocol.AcknowledgeWorkroomRequest{RoomID: "rm-1"}},
		{protocol.ActionArchiveWorkroom, protocol.ArchiveWorkroomRequest{RoomID: "rm-1", RemoveWorktrees: false}},
		{protocol.ActionUnarchiveWorkroom, protocol.UnarchiveWorkroomRequest{RoomID: "rm-1"}},
		{protocol.ActionInviteWorkroomMember, protocol.InviteWorkroomMemberRequest{RoomID: "rm-1", CoworkerID: "dev"}},
		{protocol.ActionRemoveWorkroomMember, protocol.RemoveWorkroomMemberRequest{RoomID: "rm-1", CoworkerID: "dev"}},
		{protocol.ActionSetWorkroomLead, protocol.SetWorkroomLeadRequest{RoomID: "rm-1", LeadCoworkerID: "dev"}},
		{protocol.ActionRefreshWorkroomMember, protocol.RefreshWorkroomMemberRequest{RoomID: "rm-1", CoworkerID: "dev", HandoffSummary: "summary"}},
		{protocol.ActionAbortWorkroomMember, protocol.AbortWorkroomMemberRequest{RoomID: "rm-1", CoworkerID: "dev"}},
	}

	if len(writeCases) != 18 {
		t.Fatalf("expected 18 write actions, got %d", len(writeCases))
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

func TestCoworkerRPC_PostWorkroomMessagePureAttachments(t *testing.T) {
	ctx := context.Background()
	tc, _, ownerPriv, _, _ := newCoworkerTestTunnel(t, config.ModeControl)
	tc.SetCoworker(&stubCoworkerService{})

	// 1. Empty body_md AND empty attachments must fail with ERR_BAD_REQUEST.
	signedEmpty := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionPostWorkroomMessage, 201, protocol.PostWorkroomMessageRequest{
		RoomID: "rm-1",
		BodyMD: "   ",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionPostWorkroomMessage, signedEmpty); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for empty body_md and empty attachments, got %+v", rpcErr)
	}

	// 2. Empty body_md WITH image attachment must be accepted by RPC handler.
	signedPure := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionPostWorkroomMessage, 202, protocol.PostWorkroomMessageRequest{
		RoomID: "rm-1",
		BodyMD: "",
		Attachments: []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: "iVBORw0KGgo=", Name: "pure.png"},
		},
	})
	res, rpcErr := tc.dispatch(ctx, protocol.ActionPostWorkroomMessage, signedPure)
	if rpcErr != nil || res == nil {
		t.Fatalf("expected pure-attachment PostWorkroomMessage to succeed, got res=%v err=%+v", res, rpcErr)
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

	// Empty room_id, replay nonce, tampered payload, and room_token redaction checks
	// for acknowledge_workroom & unarchive_workroom.
	for idx, act := range []string{protocol.ActionAcknowledgeWorkroom, protocol.ActionUnarchiveWorkroom} {
		emptySigned := signCoworkerRPC(t, ownerPriv, "m1", act, 200+idx, map[string]string{"room_id": "   "})
		if _, rpcErr := tc.dispatch(ctx, act, emptySigned); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("%s empty room_id: expected ERR_BAD_REQUEST, got %+v", act, rpcErr)
		}

		validSigned := signCoworkerRPC(t, ownerPriv, "m1", act, 210+idx, map[string]string{"room_id": "rm-replay"})
		if _, rpcErr := tc.dispatch(ctx, act, validSigned); rpcErr != nil {
			t.Fatalf("%s first signed dispatch failed: %+v", act, rpcErr)
		}
		if _, rpcErr := tc.dispatch(ctx, act, validSigned); rpcErr == nil {
			t.Fatalf("%s replay nonce should be rejected", act)
		}

		var env protocol.SignedWriteEnvelope
		if err := json.Unmarshal(validSigned, &env); err != nil {
			t.Fatalf("unmarshal envelope: %v", err)
		}
		env.Nonce = fmt.Sprintf("fresh-tamper-%d", idx)
		env.Payload = json.RawMessage(`{"room_id":"rm-tampered"}`)
		tamperedBytes, _ := json.Marshal(env)
		if _, rpcErr := tc.dispatch(ctx, act, tamperedBytes); rpcErr == nil {
			t.Fatalf("%s tampered payload should be rejected", act)
		}

		stub.errOverride = fmt.Errorf("restore failed: room_token=super-secret-tok-%d", idx)
		redactSigned := signCoworkerRPC(t, ownerPriv, "m1", act, 220+idx, map[string]string{"room_id": "rm-redact"})
		_, rpcErr := tc.dispatch(ctx, act, redactSigned)
		stub.errOverride = nil
		if rpcErr == nil || strings.Contains(rpcErr.Message, "super-secret-tok") {
			t.Fatalf("%s error should redact room_token, got %+v", act, rpcErr)
		}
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

	// Error containing room_token (key=value and JSON-quoted forms) must be scrubbed.
	for _, tcCase := range []struct {
		raw    string
		secret string
	}{
		{raw: "failed auth with room_token=super-secret-hex-99999", secret: "super-secret-hex-99999"},
		{raw: `failed auth with {"room_token":"super-secret-json-11111"}`, secret: "super-secret-json-11111"},
		{raw: `bad header "room_token": "super-secret-json-22222", retry`, secret: "super-secret-json-22222"},
	} {
		stub.errOverride = errors.New(tcCase.raw)
		raw, _ := json.Marshal(protocol.GetWorkroomRequest{RoomID: "rm-1"})
		_, rpcErr := tc.dispatch(ctx, protocol.ActionGetWorkroom, raw)
		if rpcErr == nil {
			t.Fatalf("expected error for %q", tcCase.raw)
		}
		if strings.Contains(rpcErr.Message, tcCase.secret) {
			t.Fatalf("room_token leaked in RPC error message: %q", rpcErr.Message)
		}
		if !strings.Contains(rpcErr.Message, "[REDACTED]") {
			t.Fatalf("expected [REDACTED] in error message, got %q", rpcErr.Message)
		}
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

func TestCoworkerRPC_FileBrowsingUnderRealHomeHydra(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	globalDir := filepath.Join(fakeHome, ".hydra")

	tc, g, ownerPriv, allowedDir, _ := newCoworkerTestTunnel(t, config.ModeControl)
	if !g.FSPolicy().IsHostHardDenied(filepath.Join(globalDir, "coworkers.db")) {
		t.Fatalf("expected %s to be host hard-denied under real $HOME/.hydra", globalDir)
	}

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

	// Create coworker + workroom.
	createCW := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionCreateCoworker, 1, protocol.CreateCoworkerRequest{
		ID:      "dev",
		Name:    "Dev",
		Runtime: protocol.CoworkerRuntimeSpec{CLI: "codex"},
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionCreateCoworker, createCW); rpcErr != nil {
		t.Fatalf("create_coworker: %+v", rpcErr)
	}
	createRoom := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionCreateWorkroom, 2, protocol.CreateWorkroomRequest{
		Title:          "Home Hydra Room",
		LeadCoworkerID: "dev",
		Workspaces: []protocol.WorkroomWorkspaceMount{
			{ID: "repo", Path: allowedDir, Access: "rw", IsPrimary: true},
		},
		Members: []protocol.WorkroomMemberInviteSpec{{CoworkerID: "dev"}},
	})
	roomRes, rpcErr := tc.dispatch(ctx, protocol.ActionCreateWorkroom, createRoom)
	if rpcErr != nil {
		t.Fatalf("create_workroom: %+v", rpcErr)
	}
	roomID := roomRes.(*protocol.CreateWorkroomResponse).Workroom.ID

	// Populate both $HOME/.hydra/workrooms/<roomID>/scratch and $HOME/.hydra/workroom-worktrees/<roomID>/repo.
	scratchDir := filepath.Join(globalDir, "workrooms", roomID, "scratch")
	wtDir := filepath.Join(globalDir, "workroom-worktrees", roomID, "repo")
	for _, dir := range []string{
		scratchDir,
		filepath.Join(scratchDir, ".ssh"),
		filepath.Join(scratchDir, ".hydra"),
		wtDir,
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(globalDir, "machine.key"), []byte("SECRET_KEY"), 0o600); err != nil {
		t.Fatalf("write machine.key: %v", err)
	}
	if err := os.WriteFile(filepath.Join(scratchDir, "notes.md"), []byte("# Scratch Notes\n"), 0o600); err != nil {
		t.Fatalf("write notes.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(scratchDir, ".env"), []byte("TOKEN=1\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	if err := os.WriteFile(filepath.Join(scratchDir, ".ssh", "id_rsa"), []byte("SSHKEY"), 0o600); err != nil {
		t.Fatalf("write nested .ssh/id_rsa: %v", err)
	}
	if err := os.WriteFile(filepath.Join(scratchDir, ".hydra", "nested.txt"), []byte("NESTED"), 0o600); err != nil {
		t.Fatalf("write nested .hydra/nested.txt: %v", err)
	}
	_ = os.Symlink(filepath.Join(globalDir, "machine.key"), filepath.Join(scratchDir, "escape.txt"))

	if err := os.WriteFile(filepath.Join(wtDir, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatalf("write wt main.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, ".env"), []byte("WT_SECRET=1\n"), 0o600); err != nil {
		t.Fatalf("write wt .env: %v", err)
	}
	_ = os.Symlink(filepath.Join(globalDir, "machine.key"), filepath.Join(wtDir, "escape.txt"))

	// 1. Scratch dir: ListTree, ReadFile, SearchFiles, ResolveContextFile succeed on normal files.
	tree, rpcErr := tc.files.ListTree(scratchDir, "", true)
	if rpcErr != nil {
		t.Fatalf("ListTree scratch under $HOME/.hydra failed: %+v", rpcErr)
	}
	foundNotes := false
	for _, e := range tree {
		if e.Name == "notes.md" {
			foundNotes = true
		}
		if e.Name == ".env" || e.Name == ".ssh" || e.Name == ".hydra" || e.Name == "escape.txt" {
			t.Fatalf("sensitive/escape entry %q leaked in scratch ListTree", e.Name)
		}
	}
	if !foundNotes {
		t.Fatalf("expected notes.md in scratch ListTree, got %+v", tree)
	}
	readScratch, rpcErr := tc.files.ReadFile(scratchDir, "notes.md")
	if rpcErr != nil || readScratch.Content != "# Scratch Notes\n" {
		t.Fatalf("ReadFile scratch notes.md failed: res=%+v err=%+v", readScratch, rpcErr)
	}
	searchScratch, rpcErr := tc.files.SearchFiles(scratchDir, "notes", 10)
	if rpcErr != nil || len(searchScratch.Entries) != 1 || searchScratch.Entries[0].Path != "notes.md" {
		t.Fatalf("SearchFiles scratch failed: res=%+v err=%+v", searchScratch, rpcErr)
	}
	ctxScratch, rpcErr := tc.files.ResolveContextFile(scratchDir, "notes.md", 0, 0, 4096)
	if rpcErr != nil || ctxScratch.Content != "# Scratch Notes\n" {
		t.Fatalf("ResolveContextFile scratch failed: res=%+v err=%+v", ctxScratch, rpcErr)
	}

	// 2. Worktree dir: ListTree, ReadFile, SearchFiles, ResolveContextFile succeed on normal files.
	wtTree, rpcErr := tc.files.ListTree(wtDir, "", true)
	if rpcErr != nil {
		t.Fatalf("ListTree worktree under $HOME/.hydra failed: %+v", rpcErr)
	}
	if len(wtTree) != 1 || wtTree[0].Name != "main.go" {
		t.Fatalf("expected only main.go in worktree ListTree, got %+v", wtTree)
	}
	readWT, rpcErr := tc.files.ReadFile(wtDir, "main.go")
	if rpcErr != nil || readWT.Content != "package main\n" {
		t.Fatalf("ReadFile worktree main.go failed: res=%+v err=%+v", readWT, rpcErr)
	}
	searchWT, rpcErr := tc.files.SearchFiles(wtDir, "main", 10)
	if rpcErr != nil || len(searchWT.Entries) != 1 || searchWT.Entries[0].Path != "main.go" {
		t.Fatalf("SearchFiles worktree failed: res=%+v err=%+v", searchWT, rpcErr)
	}
	ctxWT, rpcErr := tc.files.ResolveContextFile(wtDir, "main.go", 0, 0, 4096)
	if rpcErr != nil || ctxWT.Content != "package main\n" {
		t.Fatalf("ResolveContextFile worktree failed: res=%+v err=%+v", ctxWT, rpcErr)
	}

	// 3. All secret, nested sensitive dir, symlink escape, and coworkers.db targets must be ERR_PATH_FORBIDDEN.
	blockedCases := []struct {
		label  string
		proj   string
		target string
	}{
		{"scratch .env", scratchDir, ".env"},
		{"scratch nested .ssh", scratchDir, ".ssh/id_rsa"},
		{"scratch nested .hydra", scratchDir, ".hydra/nested.txt"},
		{"scratch symlink escape", scratchDir, "escape.txt"},
		{"worktree .env", wtDir, ".env"},
		{"worktree symlink escape", wtDir, "escape.txt"},
		{"globalDir coworkers.db", globalDir, "coworkers.db"},
		{"scratch abs coworkers.db", scratchDir, filepath.Join(globalDir, "coworkers.db")},
	}
	for _, bc := range blockedCases {
		if _, err := tc.files.ReadFile(bc.proj, bc.target); err == nil || err.Code != protocol.ErrPathForbidden {
			t.Fatalf("%s: expected ERR_PATH_FORBIDDEN, got %+v", bc.label, err)
		}
	}
}

func TestCoworkerRPC_ValidateAgentModeEnforcement(t *testing.T) {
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
	ctx := context.Background()

	// 1. CreateCoworker with privileged agent_mode="auto" on agy (allow_full_access=false) must fail with ERR_PATH_FORBIDDEN.
	badCreate := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionCreateCoworker, 1, protocol.CreateCoworkerRequest{
		ID:      "priv-bot",
		Name:    "Priv Bot",
		Runtime: protocol.CoworkerRuntimeSpec{CLI: "agy", AgentMode: "auto"},
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionCreateCoworker, badCreate); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for create_coworker agent_mode=auto, got %+v", rpcErr)
	}

	// 2. CreateCoworker with safe empty agent_mode succeeds, then UpdateCoworker trying to set agent_mode="auto" is rejected.
	okCreate := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionCreateCoworker, 2, protocol.CreateCoworkerRequest{
		ID:      "safe-agy",
		Name:    "Safe Agy",
		Runtime: protocol.CoworkerRuntimeSpec{CLI: "agy"},
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionCreateCoworker, okCreate); rpcErr != nil {
		t.Fatalf("expected safe agy create_coworker to succeed, got %+v", rpcErr)
	}

	badUpdate := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionUpdateCoworker, 3, protocol.UpdateCoworkerRequest{
		ID:      "safe-agy",
		Runtime: &protocol.CoworkerRuntimeSpec{CLI: "agy", AgentMode: "auto"},
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionUpdateCoworker, badUpdate); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for update_coworker agent_mode=auto, got %+v", rpcErr)
	}

	// 3. UpdateCoworker with empty CLI (inheriting existing agy) + agent_mode="auto" must also be rejected.
	badUpdateInherit := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionUpdateCoworker, 4, protocol.UpdateCoworkerRequest{
		ID:      "safe-agy",
		Runtime: &protocol.CoworkerRuntimeSpec{AgentMode: "auto"},
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionUpdateCoworker, badUpdateInherit); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for update_coworker inherited CLI agent_mode=auto, got %+v", rpcErr)
	}

	// 4. Pre-existing blueprint on disk with agent_mode="auto" must be rejected when creating/inviting into a Workroom.
	if _, err := roster.Create(protocol.CreateCoworkerRequest{
		ID:      "disk-priv",
		Name:    "Disk Priv",
		Runtime: protocol.CoworkerRuntimeSpec{CLI: "agy", AgentMode: "auto"},
	}); err != nil {
		t.Fatalf("seed disk blueprint: %v", err)
	}
	badRoom := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionCreateWorkroom, 5, protocol.CreateWorkroomRequest{
		Title:          "Privileged Room",
		LeadCoworkerID: "disk-priv",
		Workspaces: []protocol.WorkroomWorkspaceMount{
			{ID: "repo", Path: allowedDir, Access: "rw", IsPrimary: true},
		},
		Members: []protocol.WorkroomMemberInviteSpec{{CoworkerID: "disk-priv"}},
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionCreateWorkroom, badRoom); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN when inviting blueprint with privileged agent_mode, got %+v", rpcErr)
	}
}

func TestCoworkerRPC_ModeChangeTransitionsConsistent(t *testing.T) {
	_, g, _, _, _ := newCoworkerTestTunnel(t, config.ModeControl)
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

	var observed []string
	g.SetAfterModeChange(func(mode string) {
		// Verify Guard.Mode() is already updated and does not deadlock.
		if got := g.Mode(); got != mode {
			t.Errorf("afterModeChange saw guard.Mode()=%q, want %q", got, mode)
		}
		observed = append(observed, mode)
		mgr.OnModeChange(mode)
	})

	transitions := []string{
		config.ModeReadOnly,
		config.ModeControl,
		config.ModeReadOnly,
		config.ModeControl,
		config.ModeReadOnly,
	}
	for _, mode := range transitions {
		if err := g.SetMode(mode); err != nil {
			t.Fatalf("SetMode(%q): %v", mode, err)
		}
		if got := g.Mode(); got != mode {
			t.Fatalf("after SetMode(%q), guard.Mode()=%q", mode, got)
		}
	}
	if len(observed) != len(transitions) {
		t.Fatalf("expected %d post-commit notifications, got %d (%v)", len(transitions), len(observed), observed)
	}
	for i, want := range transitions {
		if observed[i] != want {
			t.Fatalf("transition[%d] = %q, want %q (all=%v)", i, observed[i], want, observed)
		}
	}
}

func runTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Hydra Test",
		"GIT_AUTHOR_EMAIL=test@hydra.local",
		"GIT_COMMITTER_NAME=Hydra Test",
		"GIT_COMMITTER_EMAIL=test@hydra.local",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
}

func TestCoworkerRPC_WorkroomHomeAllowedRootGitDiffAndIngress(t *testing.T) {
	cases := []struct {
		name         string
		allowedRoots func(fakeHome string) []string
	}{
		{
			name:         "allowed_roots_contains_fakeHome",
			allowedRoots: func(fakeHome string) []string { return []string{fakeHome} },
		},
		{
			name:         "allowed_roots_contains_slash",
			allowedRoots: func(_ string) []string { return []string{string(filepath.Separator)} },
		},
	}

	for _, tcCase := range cases {
		t.Run(tcCase.name, func(t *testing.T) {
			fakeHome := t.TempDir()
			t.Setenv("HOME", fakeHome)
			globalDir := filepath.Join(fakeHome, ".hydra")

			repoDir := filepath.Join(fakeHome, "myrepo")
			if err := os.MkdirAll(repoDir, 0o755); err != nil {
				t.Fatalf("mkdir repoDir: %v", err)
			}
			runTestGit(t, repoDir, "init", "-b", "main")
			if err := os.WriteFile(filepath.Join(repoDir, "app.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
				t.Fatalf("write app.go: %v", err)
			}
			runTestGit(t, repoDir, "add", "app.go")
			runTestGit(t, repoDir, "commit", "-m", "initial commit")

			ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
			if err != nil {
				t.Fatalf("GenerateEd25519Keypair owner: %v", err)
			}
			_, machinePriv, err := crypto.GenerateEd25519Keypair()
			if err != nil {
				t.Fatalf("GenerateEd25519Keypair machine: %v", err)
			}
			cfg := &config.Config{
				MachineID:    "m1",
				MachineName:  "devbox",
				OwnerPubKey:  crypto.EncodePublicKey(ownerPub),
				Mode:         config.ModeControl,
				EnabledCLIs:  []string{"codex", "agy"},
				AllowedRoots: tcCase.allowedRoots(fakeHome),
			}
			g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
			if err != nil {
				t.Fatalf("guard.New: %v", err)
			}
			fileSvc := files.NewService(g, nil)
			tc := NewTunnelClient(cfg, machinePriv, g, nil, nil, fileSvc, nil)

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

			// Create coworker + workroom with a real Git worktree under $HOME/.hydra/workroom-worktrees/<roomID>/repo.
			createCW := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionCreateCoworker, 1, protocol.CreateCoworkerRequest{
				ID:      "dev",
				Name:    "Dev",
				Runtime: protocol.CoworkerRuntimeSpec{CLI: "codex"},
			})
			if _, rpcErr := tc.dispatch(ctx, protocol.ActionCreateCoworker, createCW); rpcErr != nil {
				t.Fatalf("create_coworker: %+v", rpcErr)
			}
			createRoom := signCoworkerRPC(t, ownerPriv, "m1", protocol.ActionCreateWorkroom, 2, protocol.CreateWorkroomRequest{
				Title:          "Home Root Workroom",
				LeadCoworkerID: "dev",
				Workspaces: []protocol.WorkroomWorkspaceMount{
					{
						ID:        "repo",
						Path:      repoDir,
						Access:    "rw",
						IsPrimary: true,
						GitWorktree: &protocol.WorkroomGitWorktree{
							Enabled: true,
						},
					},
				},
				Members: []protocol.WorkroomMemberInviteSpec{{CoworkerID: "dev"}},
			})
			roomRes, rpcErr := tc.dispatch(ctx, protocol.ActionCreateWorkroom, createRoom)
			if rpcErr != nil {
				t.Fatalf("create_workroom: %+v", rpcErr)
			}
			room := roomRes.(*protocol.CreateWorkroomResponse).Workroom
			roomID := room.ID
			scratchDir := filepath.Join(globalDir, "workrooms", roomID, "scratch")
			wtDir := filepath.Join(globalDir, "workroom-worktrees", roomID, "repo")
			if len(room.Workspaces) != 1 || room.Workspaces[0].GitWorktree == nil || room.Workspaces[0].GitWorktree.WorktreePath == "" {
				t.Fatalf("expected worktree path to be populated, got %+v", room.Workspaces)
			}

			// Seed scratch files + nested sensitive dirs + symlink escape.
			if err := os.MkdirAll(filepath.Join(scratchDir, ".ssh"), 0o700); err != nil {
				t.Fatalf("mkdir scratch/.ssh: %v", err)
			}
			if err := os.MkdirAll(filepath.Join(scratchDir, ".hydra"), 0o700); err != nil {
				t.Fatalf("mkdir scratch/.hydra: %v", err)
			}
			if err := os.WriteFile(filepath.Join(scratchDir, "notes.md"), []byte("# Home Notes\n"), 0o600); err != nil {
				t.Fatalf("write notes.md: %v", err)
			}
			if err := os.WriteFile(filepath.Join(scratchDir, ".env"), []byte("SCRATCH_SECRET=1\n"), 0o600); err != nil {
				t.Fatalf("write scratch .env: %v", err)
			}
			if err := os.WriteFile(filepath.Join(scratchDir, ".ssh", "id_rsa"), []byte("KEY"), 0o600); err != nil {
				t.Fatalf("write scratch .ssh/id_rsa: %v", err)
			}
			if err := os.WriteFile(filepath.Join(scratchDir, ".hydra", "secret.txt"), []byte("NESTED"), 0o600); err != nil {
				t.Fatalf("write scratch .hydra/secret.txt: %v", err)
			}
			if err := os.WriteFile(filepath.Join(globalDir, "machine.key"), []byte("MACHINE_PRIV"), 0o600); err != nil {
				t.Fatalf("write machine.key: %v", err)
			}
			_ = os.Symlink(filepath.Join(globalDir, "machine.key"), filepath.Join(scratchDir, "escape.txt"))

			// Modify tracked file and add secret .env inside the real worktree.
			if err := os.WriteFile(filepath.Join(wtDir, "app.go"), []byte("package main\n\nfunc main() { println(\"hi\") }\n"), 0o644); err != nil {
				t.Fatalf("modify wt app.go: %v", err)
			}
			if err := os.WriteFile(filepath.Join(wtDir, ".env"), []byte("API_SECRET=topsecret\n"), 0o600); err != nil {
				t.Fatalf("write wt .env: %v", err)
			}
			_ = os.Symlink(filepath.Join(globalDir, "machine.key"), filepath.Join(wtDir, "escape.txt"))

			// 1. Scratch dir: ListTree, ReadFile, SearchFiles, ResolveContextFile succeed.
			tree, rpcErr := tc.files.ListTree(scratchDir, "", true)
			if rpcErr != nil {
				t.Fatalf("ListTree scratch failed: %+v", rpcErr)
			}
			foundNotes := false
			for _, e := range tree {
				if e.Name == "notes.md" {
					foundNotes = true
				}
				if e.Name == ".env" || e.Name == ".ssh" || e.Name == ".hydra" || e.Name == "escape.txt" {
					t.Fatalf("sensitive/escape entry %q leaked in scratch ListTree", e.Name)
				}
			}
			if !foundNotes {
				t.Fatalf("expected notes.md in scratch ListTree, got %+v", tree)
			}
			if res, err := tc.files.ReadFile(scratchDir, "notes.md"); err != nil || res.Content != "# Home Notes\n" {
				t.Fatalf("ReadFile scratch notes.md failed: res=%+v err=%+v", res, err)
			}
			if res, err := tc.files.SearchFiles(scratchDir, "notes", 10); err != nil || len(res.Entries) != 1 || res.Entries[0].Path != "notes.md" {
				t.Fatalf("SearchFiles scratch failed: res=%+v err=%+v", res, err)
			}
			if res, err := tc.files.ResolveContextFile(scratchDir, "notes.md", 0, 0, 4096); err != nil || res.Content != "# Home Notes\n" {
				t.Fatalf("ResolveContextFile scratch failed: res=%+v err=%+v", res, err)
			}

			// 2. Real git worktree under $HOME/.hydra: ListTree, ReadFile, SearchFiles, ResolveContextFile succeed.
			wtTree, rpcErr := tc.files.ListTree(wtDir, "", true)
			if rpcErr != nil {
				t.Fatalf("ListTree worktree failed: %+v", rpcErr)
			}
			foundApp := false
			for _, e := range wtTree {
				if e.Name == "app.go" {
					foundApp = true
				}
				if e.Name == ".env" || e.Name == "escape.txt" {
					t.Fatalf("sensitive/escape entry %q leaked in worktree ListTree", e.Name)
				}
			}
			if !foundApp {
				t.Fatalf("expected app.go in worktree ListTree, got %+v", wtTree)
			}
			if res, err := tc.files.ReadFile(wtDir, "app.go"); err != nil || !strings.Contains(res.Content, "println") {
				t.Fatalf("ReadFile worktree app.go failed: res=%+v err=%+v", res, err)
			}
			if res, err := tc.files.SearchFiles(wtDir, "app", 10); err != nil || len(res.Entries) != 1 || res.Entries[0].Path != "app.go" {
				t.Fatalf("SearchFiles worktree failed: res=%+v err=%+v", res, err)
			}
			if res, err := tc.files.ResolveContextFile(wtDir, "app.go", 0, 0, 4096); err != nil || !strings.Contains(res.Content, "println") {
				t.Fatalf("ResolveContextFile worktree failed: res=%+v err=%+v", res, err)
			}

			// 3. GitDiff on real worktree under $HOME/.hydra succeeds, includes app.go diff, and excludes .env.
			diffRes, rpcErr := tc.files.GitDiff(ctx, wtDir)
			if rpcErr != nil {
				t.Fatalf("GitDiff on workroom worktree failed: %+v", rpcErr)
			}
			if !strings.Contains(diffRes.UnifiedDiff, "app.go") || !strings.Contains(diffRes.UnifiedDiff, "println") {
				t.Fatalf("expected app.go diff in UnifiedDiff, got %q", diffRes.UnifiedDiff)
			}
			if !strings.Contains(diffRes.StatusShort, "app.go") {
				t.Fatalf("expected app.go in StatusShort, got %q", diffRes.StatusShort)
			}
			if strings.Contains(diffRes.StatusShort, ".env") || strings.Contains(diffRes.DiffStat, ".env") || strings.Contains(diffRes.UnifiedDiff, ".env") || strings.Contains(diffRes.UnifiedDiff, "API_SECRET") {
				t.Fatalf("expected .env excluded from GitDiff output, got %+v", diffRes)
			}

			// 4. Non-workroom git repo under $HOME/.hydra must still be rejected by GitDiff with ERR_PATH_FORBIDDEN.
			rogueRepo := filepath.Join(globalDir, "rogue-repo")
			if err := os.MkdirAll(rogueRepo, 0o755); err != nil {
				t.Fatalf("mkdir rogueRepo: %v", err)
			}
			runTestGit(t, rogueRepo, "init", "-b", "main")
			if err := os.WriteFile(filepath.Join(rogueRepo, "x.txt"), []byte("x\n"), 0o644); err != nil {
				t.Fatalf("write rogue x.txt: %v", err)
			}
			runTestGit(t, rogueRepo, "add", "x.txt")
			runTestGit(t, rogueRepo, "commit", "-m", "rogue")
			if _, err := tc.files.GitDiff(ctx, rogueRepo); err == nil || err.Code != protocol.ErrPathForbidden {
				t.Fatalf("expected ERR_PATH_FORBIDDEN for non-workroom repo under $HOME/.hydra, got %+v", err)
			}

			// 5. Symlink ingress through sensitive dirs or outside workroom root must be rejected with ERR_PATH_FORBIDDEN.
			sshDir := filepath.Join(fakeHome, ".ssh")
			if err := os.MkdirAll(sshDir, 0o700); err != nil {
				t.Fatalf("mkdir .ssh: %v", err)
			}
			sshLinkToScratch := filepath.Join(sshDir, "link")
			if err := os.Symlink(scratchDir, sshLinkToScratch); err != nil {
				t.Fatalf("symlink .ssh/link: %v", err)
			}
			sshDirLinkToRoom := filepath.Join(sshDir, "roomlink")
			if err := os.Symlink(filepath.Join(globalDir, "workrooms", roomID), sshDirLinkToRoom); err != nil {
				t.Fatalf("symlink .ssh/roomlink: %v", err)
			}
			sshLinkToWT := filepath.Join(sshDir, "wtlink")
			if err := os.Symlink(wtDir, sshLinkToWT); err != nil {
				t.Fatalf("symlink .ssh/wtlink: %v", err)
			}
			homeLinkToScratch := filepath.Join(fakeHome, "scratch-link")
			if err := os.Symlink(scratchDir, homeLinkToScratch); err != nil {
				t.Fatalf("symlink home scratch-link: %v", err)
			}

			ingressCases := []struct {
				label string
				proj  string
			}{
				{"$HOME/.ssh/link -> scratch", sshLinkToScratch},
				{"$HOME/.ssh/roomlink/scratch", filepath.Join(sshDirLinkToRoom, "scratch")},
				{"$HOME/scratch-link -> scratch", homeLinkToScratch},
			}
			for _, ic := range ingressCases {
				if _, err := tc.files.ListTree(ic.proj, "", true); err == nil || err.Code != protocol.ErrPathForbidden {
					t.Fatalf("%s ListTree: expected ERR_PATH_FORBIDDEN, got %+v", ic.label, err)
				}
				if _, err := tc.files.ReadFile(ic.proj, "notes.md"); err == nil || err.Code != protocol.ErrPathForbidden {
					t.Fatalf("%s ReadFile: expected ERR_PATH_FORBIDDEN, got %+v", ic.label, err)
				}
				if _, err := tc.files.SearchFiles(ic.proj, "notes", 10); err == nil || err.Code != protocol.ErrPathForbidden {
					t.Fatalf("%s SearchFiles: expected ERR_PATH_FORBIDDEN, got %+v", ic.label, err)
				}
				if _, err := tc.files.ResolveContextFile(ic.proj, "notes.md", 0, 0, 4096); err == nil || err.Code != protocol.ErrPathForbidden {
					t.Fatalf("%s ResolveContextFile: expected ERR_PATH_FORBIDDEN, got %+v", ic.label, err)
				}
			}
			if _, err := tc.files.GitDiff(ctx, sshLinkToWT); err == nil || err.Code != protocol.ErrPathForbidden {
				t.Fatalf("$HOME/.ssh/wtlink GitDiff: expected ERR_PATH_FORBIDDEN, got %+v", err)
			}

			// 6. Secret/escape paths inside scratch and worktree remain ERR_PATH_FORBIDDEN.
			blockedCases := []struct {
				label  string
				proj   string
				target string
			}{
				{"scratch .env", scratchDir, ".env"},
				{"scratch nested .ssh", scratchDir, ".ssh/id_rsa"},
				{"scratch nested .hydra", scratchDir, ".hydra/secret.txt"},
				{"scratch symlink escape", scratchDir, "escape.txt"},
				{"worktree .env", wtDir, ".env"},
				{"worktree symlink escape", wtDir, "escape.txt"},
				{"globalDir coworkers.db", globalDir, "coworkers.db"},
				{"scratch abs coworkers.db", scratchDir, filepath.Join(globalDir, "coworkers.db")},
			}
			for _, bc := range blockedCases {
				if _, err := tc.files.ReadFile(bc.proj, bc.target); err == nil || err.Code != protocol.ErrPathForbidden {
					t.Fatalf("%s: expected ERR_PATH_FORBIDDEN, got %+v", bc.label, err)
				}
			}
		})
	}
}
