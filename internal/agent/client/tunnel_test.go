package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	agentstore "github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/agent/tmux"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/hub/auth"
	"github.com/66Ronghua99/Hydra/internal/hub/relay"
	hubstore "github.com/66Ronghua99/Hydra/internal/hub/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/66Ronghua99/Hydra/internal/updater"
	"github.com/66Ronghua99/Hydra/internal/version"
)

type mockPromptCall struct {
	AgentType   string
	SessionID   string
	Text        string
	Attachments []protocol.PromptAttachment
	PermMode    string
	Model       string
}

type mockCreateCall struct {
	AgentType   string
	ProjectPath string
	Text        string
	Attachments []protocol.PromptAttachment
	PermMode    string
	Model       string
}

type mockAbortCall struct {
	AgentType string
	SessionID string
}

type mockConfigCall struct {
	AgentType string
	SessionID string
	Patch     runtime.ConfigPatch
}

type mockRespondCall struct {
	AgentType string
	SessionID string
	Resp      runtime.InteractionResponse
}

type mockTakeoverCall struct {
	AgentType string
	SessionID string
}

type mockQueueActionCall struct {
	AgentType string
	SessionID string
	QueueID   string
}

type mockSessionProvider struct {
	mu           sync.Mutex
	sessions     []protocol.SessionSummary
	messages     map[string][]protocol.ContentMessage
	prompts      []mockPromptCall
	creates      []mockCreateCall
	aborts       []mockAbortCall
	configs      []mockConfigCall
	responds     []mockRespondCall
	takeovers    []mockTakeoverCall
	cancels      []mockQueueActionCall
	inserts      []mockQueueActionCall
	pauseReasons []string
}

func (m *mockSessionProvider) ListSessions(_ context.Context) ([]protocol.SessionSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]protocol.SessionSummary, len(m.sessions))
	copy(out, m.sessions)
	return out, nil
}

func (m *mockSessionProvider) ReadMessages(_ context.Context, agentType, sessionID string, _ int64, _ int) ([]protocol.ContentMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := agentType + ":" + sessionID
	msgs := m.messages[key]
	out := make([]protocol.ContentMessage, len(msgs))
	copy(out, msgs)
	return out, nil
}

func (m *mockSessionProvider) GetCLICatalog(_ context.Context, agentType, projectPath string) (*protocol.CLICatalog, *protocol.RPCError) {
	cmds := []protocol.SlashCommand{{Name: "compact", Kind: "command"}}
	if projectPath != "" {
		cmds = append(cmds, protocol.SlashCommand{Name: "proj-skill", Description: projectPath, Kind: "skill"})
	}
	return &protocol.CLICatalog{
		AgentType:       agentType,
		NativeSupported: true,
		AllowFullAccess: true,
		Models:          []protocol.ModelOption{{ID: "gpt-6.2-sol", Name: "GPT-6.2-Sol"}},
		Commands:        cmds,
	}, nil
}

func (m *mockSessionProvider) GetSessionLiveState(_ context.Context, agentType, sessionID string) (*protocol.SessionLiveState, *protocol.RPCError) {
	return &protocol.SessionLiveState{
		AgentType: agentType,
		SessionID: sessionID,
		Status:    "idle",
		Config: protocol.SessionConfigState{
			PermissionMode:  "default",
			AllowFullAccess: true,
			AvailableModels: []protocol.ModelOption{{ID: "gpt-6.2-sol", Name: "GPT-6.2-Sol"}},
			RuntimeActive:   true,
		},
		PendingInteractions: []protocol.PendingInteraction{},
	}, nil
}

func (m *mockSessionProvider) CheckpointDiff(_ context.Context, _, _ string, _ int64) (*protocol.CheckpointDiffResponse, *protocol.RPCError) {
	return &protocol.CheckpointDiffResponse{
		Available: true,
		Files:     []protocol.CheckpointFileChange{{Path: "main.go", Status: "modified"}},
		Diff:      "--- a/main.go\n+++ b/main.go\n",
	}, nil
}

func (m *mockSessionProvider) RewindSession(_ context.Context, req protocol.RewindSessionPayload) (*protocol.RewindSessionResponse, *protocol.RPCError) {
	return &protocol.RewindSessionResponse{
		OK:                  true,
		SessionID:           req.SessionID,
		ConversationRewound: req.RewindConversation,
		WorkspaceRestored:   req.RestoreWorkspace,
		RestoredPromptText:  "restored prompt",
	}, nil
}

func (m *mockSessionProvider) ForkSession(_ context.Context, req protocol.ForkSessionPayload) (*protocol.ForkSessionResponse, *protocol.RPCError) {
	return &protocol.ForkSessionResponse{
		OK:     true,
		Native: true,
		Summary: protocol.SessionSummary{
			AgentType: req.Agent,
			SessionID: req.SessionID + "-fork",
			Title:     "Fork: session",
		},
	}, nil
}

func (m *mockSessionProvider) SendPrompt(_ context.Context, agentType, sessionID, text string, attachments []protocol.PromptAttachment, patch runtime.ConfigPatch) (*protocol.SendPromptResponse, *protocol.RPCError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	perm := ""
	if patch.PermissionMode != nil {
		perm = *patch.PermissionMode
	}
	model := ""
	if patch.Model != nil {
		model = *patch.Model
	}
	m.prompts = append(m.prompts, mockPromptCall{
		AgentType:   agentType,
		SessionID:   sessionID,
		Text:        text,
		Attachments: append([]protocol.PromptAttachment(nil), attachments...),
		PermMode:    perm,
		Model:       model,
	})
	return &protocol.SendPromptResponse{OK: true}, nil
}

func (m *mockSessionProvider) CreateSession(_ context.Context, agentType, projectPath, text string, attachments []protocol.PromptAttachment, patch runtime.ConfigPatch) (*protocol.SessionSummary, *protocol.RPCError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	perm := ""
	if patch.PermissionMode != nil {
		perm = *patch.PermissionMode
	}
	model := ""
	if patch.Model != nil {
		model = *patch.Model
	}
	m.creates = append(m.creates, mockCreateCall{
		AgentType:   agentType,
		ProjectPath: projectPath,
		Text:        text,
		Attachments: append([]protocol.PromptAttachment(nil), attachments...),
		PermMode:    perm,
		Model:       model,
	})
	return &protocol.SessionSummary{
		AgentType:   agentType,
		ProjectPath: projectPath,
		SessionID:   "sess-created-1",
		Title:       "New session",
		Status:      "running",
		ControlMode: "native",
	}, nil
}

func (m *mockSessionProvider) SetSessionConfig(_ context.Context, agentType, sessionID, _ string, patch runtime.ConfigPatch) (*protocol.SessionConfigState, *protocol.RPCError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.configs = append(m.configs, mockConfigCall{AgentType: agentType, SessionID: sessionID, Patch: patch})
	pm := "default"
	if patch.PermissionMode != nil {
		pm = *patch.PermissionMode
	}
	model := ""
	if patch.Model != nil {
		model = *patch.Model
	}
	return &protocol.SessionConfigState{
		PermissionMode:  pm,
		AllowFullAccess: true,
		CurrentModel:    model,
		AvailableModels: []protocol.ModelOption{},
		RuntimeActive:   true,
	}, nil
}

func (m *mockSessionProvider) RespondInteraction(_ context.Context, agentType, sessionID string, resp runtime.InteractionResponse) *protocol.RPCError {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.responds = append(m.responds, mockRespondCall{AgentType: agentType, SessionID: sessionID, Resp: resp})
	return nil
}

func (m *mockSessionProvider) TakeoverNative(_ context.Context, agentType, sessionID, _ string) (*protocol.SessionSummary, *protocol.RPCError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.takeovers = append(m.takeovers, mockTakeoverCall{AgentType: agentType, SessionID: sessionID})
	return &protocol.SessionSummary{AgentType: agentType, SessionID: sessionID, ControlMode: "native", Status: "idle"}, nil
}

func (m *mockSessionProvider) AbortSession(_ context.Context, agentType, sessionID string) *protocol.RPCError {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.aborts = append(m.aborts, mockAbortCall{
		AgentType: agentType,
		SessionID: sessionID,
	})
	return nil
}

func (m *mockSessionProvider) CancelQueuedPrompt(_ context.Context, agentType, sessionID, queueID string) (*protocol.QueuedPromptActionResponse, *protocol.RPCError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancels = append(m.cancels, mockQueueActionCall{
		AgentType: agentType,
		SessionID: sessionID,
		QueueID:   queueID,
	})
	return &protocol.QueuedPromptActionResponse{
		OK:            true,
		QueuedPrompts: []protocol.QueuedPromptView{},
	}, nil
}

func (m *mockSessionProvider) InsertQueuedPrompt(_ context.Context, agentType, sessionID, queueID string) (*protocol.QueuedPromptActionResponse, *protocol.RPCError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inserts = append(m.inserts, mockQueueActionCall{
		AgentType: agentType,
		SessionID: sessionID,
		QueueID:   queueID,
	})
	return &protocol.QueuedPromptActionResponse{
		OK:            true,
		QueuedPrompts: []protocol.QueuedPromptView{},
	}, nil
}

func (m *mockSessionProvider) PauseAllPromptQueues(_ context.Context, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pauseReasons = append(m.pauseReasons, reason)
}

func signEnvelope(t *testing.T, ownerPriv ed25519.PrivateKey, machineID, reqID, action, nonce string, payload any) protocol.SignedWriteEnvelope {
	t.Helper()
	pb, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal write payload: %v", err)
	}
	env := protocol.SignedWriteEnvelope{
		ReqID:     reqID,
		MachineID: machineID,
		Action:    action,
		IssuedAt:  time.Now().Unix(),
		Nonce:     nonce,
		Payload:   pb,
	}
	canon, err := protocol.CanonicalWriteBytes(env)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes: %v", err)
	}
	env.OwnerSig = crypto.SignBytes(ownerPriv, canon)
	return env
}

func TestHubToAgentServerEndToEnd(t *testing.T) {
	// 1. Start real Hub (store, auth, relay)
	hst, err := hubstore.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatalf("hubstore.Open: %v", err)
	}
	defer hst.Close()

	pwHash, err := crypto.HashPassword("owner-pass-123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	totpSecret, err := crypto.GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	ownerPub, ownerPriv, err := crypto.DeriveOwnerKeyFromPassphrase("vault-pass-123", []byte("0123456789abcdef"))
	if err != nil {
		t.Fatalf("DeriveOwnerKeyFromPassphrase: %v", err)
	}
	if err := hst.InitOwner(hubstore.OwnerAuth{
		PasswordHash:   pwHash,
		TOTPSecret:     totpSecret,
		VaultSalt:      []byte("0123456789abcdef"),
		OwnerPubKey:    crypto.EncodePublicKey(ownerPub),
		RecoveryHashes: []string{},
		JWTSecret:      []byte("0123456789abcdef0123456789abcdef"),
	}); err != nil {
		t.Fatalf("InitOwner: %v", err)
	}

	authSvc := auth.NewService(hst, false, nil)
	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	hubSrv := httptest.NewServer(mux)
	defer hubSrv.Close()
	rt := relay.NewRouter(hst, authSvc, nil, hubSrv.URL)
	rt.RegisterRoutes(mux)

	// 2. Owner login + pairing token
	code, err := crypto.ComputeTOTP(totpSecret, time.Now())
	if err != nil {
		t.Fatalf("ComputeTOTP: %v", err)
	}
	loginBody, _ := json.Marshal(map[string]string{
		"password":     "owner-pass-123",
		"totp_code":    code,
		"device_label": "TestClient",
	})
	lresp, err := http.Post(hubSrv.URL+"/api/auth/login", "application/json", bytes.NewReader(loginBody))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if lresp.StatusCode != http.StatusOK {
		t.Fatalf("login status: got %d, want 200", lresp.StatusCode)
	}
	cookies := lresp.Cookies()
	_ = lresp.Body.Close()

	preq, _ := http.NewRequest(http.MethodPost, hubSrv.URL+"/api/machines/pairing-token", nil)
	for _, c := range cookies {
		preq.AddCookie(c)
	}
	presp, err := http.DefaultClient.Do(preq)
	if err != nil {
		t.Fatalf("pairing-token: %v", err)
	}
	if presp.StatusCode != http.StatusOK {
		t.Fatalf("pairing-token status: got %d, want 200", presp.StatusCode)
	}
	var pairData struct {
		Token            string `json:"token"`
		OwnerFingerprint string `json:"owner_fingerprint"`
	}
	if err := json.NewDecoder(presp.Body).Decode(&pairData); err != nil {
		t.Fatalf("decode pairing token: %v", err)
	}
	_ = presp.Body.Close()

	// 3. Prepare project directory (allowed file, .env.local secret, symlink escape)
	cfgDir := t.TempDir()
	projRoot := t.TempDir()
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projRoot, "note.md"), []byte("# Works\n"), 0o644); err != nil {
		t.Fatalf("write note.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projRoot, ".env.local"), []byte("API_SECRET=topsecret\n"), 0o600); err != nil {
		t.Fatalf("write .env.local: %v", err)
	}
	outsideSecret := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outsideSecret, []byte("outside-data\n"), 0o644); err != nil {
		t.Fatalf("write outside.txt: %v", err)
	}
	if err := os.Symlink(outsideSecret, filepath.Join(projRoot, "escape-link.txt")); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}

	// 4. Enroll & start real TunnelClient
	cfg, err := config.Enroll(context.Background(), config.EnrollOptions{
		HubURL:                   hubSrv.URL,
		Token:                    pairData.Token,
		ExpectedOwnerFingerprint: pairData.OwnerFingerprint,
		MachineName:              "mac-mini",
		AllowedRoots:             []string{projRoot},
		ConfigDir:                cfgDir,
		HTTPClient:               hubSrv.Client(),
	})
	if err != nil {
		t.Fatalf("config.Enroll: %v", err)
	}
	_, mPriv, err := config.LoadOrCreateMachineKey(filepath.Join(cfgDir, "machine.key"))
	if err != nil {
		t.Fatalf("LoadOrCreateMachineKey: %v", err)
	}
	g, err := guard.New(cfg, filepath.Join(cfgDir, "audit.jsonl"))
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}
	ast, err := agentstore.Open(filepath.Join(cfgDir, "state.db"))
	if err != nil {
		t.Fatalf("agentstore.Open: %v", err)
	}
	defer ast.Close()

	mockSP := &mockSessionProvider{
		sessions: []protocol.SessionSummary{
			{
				MachineID:   cfg.MachineID,
				AgentType:   "codex",
				ProjectName: "demo",
				ProjectPath: projRoot,
				SessionID:   "sess-1",
				Title:       "Refactor tunnel",
				Status:      "idle",
			},
		},
		messages: map[string][]protocol.ContentMessage{
			"codex:sess-1": {
				{Seq: 1, Role: "assistant", Markdown: "Ready.", Timestamp: time.Now().Unix(), Origin: "local"},
			},
		},
	}

	// Start with nil SessionProvider, then bind via SetSessionProvider to exercise thread-safe setter.
	tc := NewTunnelClient(cfg, mPriv, g, ast, tmux.NewBridge(), files.NewService(g, cfg.SecretDenyGlobs), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() {
		runDone <- tc.Run(ctx)
	}()

	callRPC := func(action string, payload any) protocol.WireFrame {
		t.Helper()
		pb, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload for %s: %v", action, err)
		}
		rb, err := json.Marshal(map[string]any{"action": action, "payload": json.RawMessage(pb)})
		if err != nil {
			t.Fatalf("marshal rpc body for %s: %v", action, err)
		}
		req, _ := http.NewRequest(http.MethodPost, hubSrv.URL+"/api/machines/"+cfg.MachineID+"/rpc", bytes.NewReader(rb))
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("rpc %s: %v", action, err)
		}
		defer resp.Body.Close()
		var wf protocol.WireFrame
		if err := json.NewDecoder(resp.Body).Decode(&wf); err != nil {
			t.Fatalf("decode rpc %s response: %v", action, err)
		}
		return wf
	}

	// Wait until agent-server finishes Ed25519 handshake and serves file_read
	deadline := time.Now().Add(5 * time.Second)
	connected := false
	for time.Now().Before(deadline) {
		wf := callRPC(protocol.ActionFileRead, map[string]string{
			"project_path": projRoot,
			"path":         "note.md",
		})
		if wf.Error == nil {
			var fc protocol.FileContentResponse
			if err := json.Unmarshal(wf.Payload, &fc); err != nil {
				t.Fatalf("unmarshal FileContentResponse: %v", err)
			}
			if fc.Content != "# Works\n" || fc.Path != "note.md" {
				t.Fatalf("unexpected file_read response: %+v", fc)
			}
			connected = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !connected {
		t.Fatalf("agent-server did not come online within timeout")
	}

	// Verify TunnelClient handshake populated runtime version/platform/mode metadata in Hub memory
	listMachinesReq, _ := http.NewRequest(http.MethodGet, hubSrv.URL+"/api/machines", nil)
	for _, c := range cookies {
		listMachinesReq.AddCookie(c)
	}
	listMachinesResp, err := http.DefaultClient.Do(listMachinesReq)
	if err != nil {
		t.Fatalf("GET /api/machines: %v", err)
	}
	var listedMachines struct {
		Machines []protocol.MachineInfo `json:"machines"`
	}
	if err := json.NewDecoder(listMachinesResp.Body).Decode(&listedMachines); err != nil {
		t.Fatalf("decode /api/machines: %v", err)
	}
	_ = listMachinesResp.Body.Close()
	wantVer := version.Current()
	if len(listedMachines.Machines) != 1 ||
		listedMachines.Machines[0].Version != wantVer.Version ||
		listedMachines.Machines[0].Channel != wantVer.Channel ||
		listedMachines.Machines[0].OS != wantVer.OS ||
		listedMachines.Machines[0].Arch != wantVer.Arch ||
		listedMachines.Machines[0].Mode != config.ModeControl {
		t.Fatalf("unexpected handshake MachineInfo from TunnelClient: got %+v, want version=%+v mode=%s", listedMachines.Machines, wantVer, config.ModeControl)
	}

	// 5. file_read on .env.local and symlink escape must fail with ERR_PATH_FORBIDDEN
	wfEnv := callRPC(protocol.ActionFileRead, map[string]string{
		"project_path": projRoot,
		"path":         ".env.local",
	})
	if wfEnv.Error == nil || wfEnv.Error.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for .env.local, got %+v", wfEnv.Error)
	}

	wfSym := callRPC(protocol.ActionFileRead, map[string]string{
		"project_path": projRoot,
		"path":         "escape-link.txt",
	})
	if wfSym.Error == nil || wfSym.Error.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for symlink escape, got %+v", wfSym.Error)
	}

	// 6. file_tree returns note.md and hides .env.local and escape-link.txt
	wfTree := callRPC(protocol.ActionFileTree, map[string]any{
		"project_path": projRoot,
	})
	if wfTree.Error != nil {
		t.Fatalf("file_tree failed: %+v", wfTree.Error)
	}
	var treeResp struct {
		Entries []protocol.FileTreeEntry `json:"entries"`
	}
	if err := json.Unmarshal(wfTree.Payload, &treeResp); err != nil {
		t.Fatalf("unmarshal file_tree: %v", err)
	}
	if len(treeResp.Entries) != 1 || treeResp.Entries[0].Name != "note.md" {
		t.Fatalf("expected only note.md in file_tree, got %+v", treeResp.Entries)
	}

	// 7. Bind SessionProvider live, then verify list_sessions_summary (direct RPC + NDJSON stream) and read_messages
	tc.SetSessionProvider(mockSP)

	wfList := callRPC(protocol.ActionListSessions, map[string]any{})
	if wfList.Error != nil {
		t.Fatalf("list_sessions_summary failed: %+v", wfList.Error)
	}
	var listResp struct {
		Mode     string                    `json:"mode"`
		Sessions []protocol.SessionSummary `json:"sessions"`
	}
	if err := json.Unmarshal(wfList.Payload, &listResp); err != nil {
		t.Fatalf("unmarshal list_sessions_summary: %v", err)
	}
	if listResp.Mode != config.ModeControl || len(listResp.Sessions) != 1 || listResp.Sessions[0].SessionID != "sess-1" {
		t.Fatalf("unexpected list_sessions_summary response: %+v", listResp)
	}

	// Streaming fan-out via GET /api/machines/sessions/stream
	streamReq, _ := http.NewRequest(http.MethodGet, hubSrv.URL+"/api/machines/sessions/stream", nil)
	for _, c := range cookies {
		streamReq.AddCookie(c)
	}
	streamResp, err := http.DefaultClient.Do(streamReq)
	if err != nil {
		t.Fatalf("sessions stream: %v", err)
	}
	if streamResp.StatusCode != http.StatusOK {
		t.Fatalf("sessions stream status: got %d, want 200", streamResp.StatusCode)
	}
	scanner := bufio.NewScanner(streamResp.Body)
	if !scanner.Scan() {
		t.Fatalf("expected at least 1 NDJSON line from /api/machines/sessions/stream")
	}
	var streamLine struct {
		MachineID string `json:"machine_id"`
		Data      struct {
			Mode     string                    `json:"mode"`
			Sessions []protocol.SessionSummary `json:"sessions"`
		} `json:"data"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(scanner.Bytes(), &streamLine); err != nil {
		t.Fatalf("unmarshal stream NDJSON line: %v", err)
	}
	_ = streamResp.Body.Close()
	if streamLine.Error != "" || streamLine.MachineID != cfg.MachineID || streamLine.Data.Mode != config.ModeControl || len(streamLine.Data.Sessions) != 1 || streamLine.Data.Sessions[0].SessionID != "sess-1" {
		t.Fatalf("unexpected stream NDJSON line: %+v", streamLine)
	}

	// read_messages + mark_read + set_watch
	wfMsgs := callRPC(protocol.ActionReadMessages, map[string]any{
		"agent":      "codex",
		"session_id": "sess-1",
	})
	if wfMsgs.Error != nil {
		t.Fatalf("read_messages failed: %+v", wfMsgs.Error)
	}
	var msgsResp struct {
		Messages []protocol.ContentMessage `json:"messages"`
	}
	if err := json.Unmarshal(wfMsgs.Payload, &msgsResp); err != nil || len(msgsResp.Messages) != 1 || msgsResp.Messages[0].Markdown != "Ready." {
		t.Fatalf("unexpected read_messages payload: %s (err=%v)", string(wfMsgs.Payload), err)
	}

	wfMark := callRPC(protocol.ActionMarkRead, map[string]any{"agent": "codex", "session_id": "sess-1", "seq": 1})
	if wfMark.Error != nil {
		t.Fatalf("mark_read failed: %+v", wfMark.Error)
	}
	wfWatch := callRPC(protocol.ActionSetWatch, map[string]any{"agent": "codex", "session_id": "sess-1", "watched": true})
	if wfWatch.Error != nil {
		t.Fatalf("set_watch failed: %+v", wfWatch.Error)
	}
	wfDismiss := callRPC(protocol.ActionDismissError, map[string]any{"agent": "codex", "session_id": "sess-1"})
	if wfDismiss.Error != nil {
		t.Fatalf("dismiss_error failed: %+v", wfDismiss.Error)
	}
	stRow, err := ast.Get("codex", "sess-1")
	if err != nil || stRow == nil || stRow.LastReadSeq != 1 || !stRow.Watched || stRow.DismissedErrorAt <= 0 {
		t.Fatalf("unexpected persisted session state: %+v (err=%v)", stRow, err)
	}

	// 8. Connect /ws/client to observe live machine.status event on set_machine_mode
	clientWSURL := "ws" + strings.TrimPrefix(hubSrv.URL, "http") + "/ws/client"
	wsHeader := http.Header{}
	for _, c := range cookies {
		wsHeader.Add("Cookie", c.Name+"="+c.Value)
	}
	wsCtx, wsCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer wsCancel()
	clientConn, _, err := websocket.Dial(wsCtx, clientWSURL, &websocket.DialOptions{HTTPHeader: wsHeader})
	if err != nil {
		t.Fatalf("dial /ws/client: %v", err)
	}
	defer clientConn.CloseNow()

	// Wait briefly for Hub to register the client WS before emitting mode change
	time.Sleep(100 * time.Millisecond)

	// 9. Valid signed set_machine_mode -> readonly succeeds & emits machine.status
	roEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "req-ro", protocol.ActionSetMachineMode, "nonce-ro-1", map[string]string{
		"mode": config.ModeReadOnly,
	})
	wfRO := callRPC(protocol.ActionSetMachineMode, roEnv)
	if wfRO.Error != nil {
		t.Fatalf("signed set_machine_mode readonly failed: %+v", wfRO.Error)
	}
	if g.Mode() != config.ModeReadOnly {
		t.Fatalf("expected guard mode readonly, got %s", g.Mode())
	}

	// Verify live machine.status event arrived on /ws/client
	_, evRaw, err := clientConn.Read(wsCtx)
	if err != nil {
		t.Fatalf("read machine.status event: %v", err)
	}
	var evFrame protocol.WireFrame
	if err := json.Unmarshal(evRaw, &evFrame); err != nil {
		t.Fatalf("unmarshal machine.status frame: %v", err)
	}
	var statusPayload struct {
		MachineID string `json:"machine_id"`
		Online    bool   `json:"online"`
		Mode      string `json:"mode"`
	}
	if err := json.Unmarshal(evFrame.Payload, &statusPayload); err != nil {
		t.Fatalf("unmarshal machine.status payload: %v", err)
	}
	if evFrame.Type != protocol.FrameTypeEvent || evFrame.Action != "machine.status" ||
		statusPayload.MachineID != cfg.MachineID || !statusPayload.Online || statusPayload.Mode != config.ModeReadOnly {
		t.Fatalf("unexpected machine.status event: frame=%+v payload=%+v", evFrame, statusPayload)
	}

	// 10. Replay of the exact same signed envelope must fail with ERR_REPLAY_NONCE
	wfReplay := callRPC(protocol.ActionSetMachineMode, roEnv)
	if wfReplay.Error == nil || wfReplay.Error.Code != protocol.ErrReplayNonce {
		t.Fatalf("expected ERR_REPLAY_NONCE on replay, got %+v", wfReplay.Error)
	}

	// 11. Tampered payload (valid signature over original payload, payload altered) must fail with ERR_INVALID_SIGNATURE
	tampered := roEnv
	tampered.Nonce = "nonce-tampered-1"
	tampered.Payload = json.RawMessage(`{"mode":"control"}`)
	wfTampered := callRPC(protocol.ActionSetMachineMode, tampered)
	if wfTampered.Error == nil || wfTampered.Error.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected ERR_INVALID_SIGNATURE on tampered payload, got %+v", wfTampered.Error)
	}

	// 12. Valid signed send_prompt while in readonly mode must fail with ERR_MACHINE_READONLY
	promptWhileRO := signEnvelope(t, ownerPriv, cfg.MachineID, "req-prompt-ro", protocol.ActionSendPrompt, "nonce-prompt-ro", map[string]string{
		"agent":        "codex",
		"session_id":   "sess-1",
		"project_path": projRoot,
		"text":         "run tests",
	})
	wfPromptRO := callRPC(protocol.ActionSendPrompt, promptWhileRO)
	if wfPromptRO.Error == nil || wfPromptRO.Error.Code != protocol.ErrMachineReadOnly {
		t.Fatalf("expected ERR_MACHINE_READONLY in readonly mode, got %+v", wfPromptRO.Error)
	}

	// 13. Valid signed set_machine_mode -> control restores control mode
	ctrlEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "req-ctrl", protocol.ActionSetMachineMode, "nonce-ctrl-1", map[string]string{
		"mode": config.ModeControl,
	})
	wfCtrl := callRPC(protocol.ActionSetMachineMode, ctrlEnv)
	if wfCtrl.Error != nil {
		t.Fatalf("signed set_machine_mode control failed: %+v", wfCtrl.Error)
	}
	if g.Mode() != config.ModeControl {
		t.Fatalf("expected guard mode control, got %s", g.Mode())
	}

	// 14. Valid signed send_prompt in control mode reaches mock SessionProvider & marks remote origin
	promptOK := signEnvelope(t, ownerPriv, cfg.MachineID, "req-prompt-ok", protocol.ActionSendPrompt, "nonce-prompt-ok", map[string]string{
		"agent":           "codex",
		"session_id":      "sess-1",
		"project_path":    projRoot,
		"text":            "please fix the build",
		"permission_mode": "workspace-write",
	})
	wfPromptOK := callRPC(protocol.ActionSendPrompt, promptOK)
	if wfPromptOK.Error != nil {
		t.Fatalf("expected signed send_prompt to succeed in control mode, got %+v", wfPromptOK.Error)
	}

	mockSP.mu.Lock()
	promptCount := len(mockSP.prompts)
	var gotPrompt mockPromptCall
	if promptCount > 0 {
		gotPrompt = mockSP.prompts[0]
	}
	mockSP.mu.Unlock()
	if promptCount != 1 || gotPrompt.AgentType != "codex" || gotPrompt.SessionID != "sess-1" || gotPrompt.Text != "please fix the build" || gotPrompt.PermMode != "workspace-write" {
		t.Fatalf("unexpected SessionProvider.SendPrompt calls: count=%d call=%+v", promptCount, gotPrompt)
	}

	stRow, err = ast.Get("codex", "sess-1")
	if err != nil || stRow == nil || stRow.LastOrigin != "remote" {
		t.Fatalf("expected LastOrigin=remote after send_prompt, got %+v (err=%v)", stRow, err)
	}

	// 15. Signed send_prompt with disallowed CLI or outside project path fails with ERR_PATH_FORBIDDEN
	badCLI := signEnvelope(t, ownerPriv, cfg.MachineID, "req-bad-cli", protocol.ActionSendPrompt, "nonce-bad-cli", map[string]string{
		"agent":        "bash",
		"session_id":   "sess-1",
		"project_path": projRoot,
		"text":         "whoami",
	})
	wfBadCLI := callRPC(protocol.ActionSendPrompt, badCLI)
	if wfBadCLI.Error == nil || wfBadCLI.Error.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for disallowed CLI, got %+v", wfBadCLI.Error)
	}

	badPath := signEnvelope(t, ownerPriv, cfg.MachineID, "req-bad-path", protocol.ActionSendPrompt, "nonce-bad-path", map[string]string{
		"agent":        "codex",
		"session_id":   "sess-1",
		"project_path": outsideDir,
		"text":         "inspect outside",
	})
	wfBadPath := callRPC(protocol.ActionSendPrompt, badPath)
	if wfBadPath.Error == nil || wfBadPath.Error.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for outside project_path, got %+v", wfBadPath.Error)
	}

	// 16. Signed create_session & abort_session reach mock SessionProvider; disallowed abort CLI rejected
	createEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "req-create", protocol.ActionCreateSession, "nonce-create-1", map[string]string{
		"agent":        "codex",
		"project_path": projRoot,
		"text":         "start new task",
	})
	wfCreate := callRPC(protocol.ActionCreateSession, createEnv)
	if wfCreate.Error != nil {
		t.Fatalf("expected create_session to succeed, got %+v", wfCreate.Error)
	}
	createdRow, err := ast.Get("codex", "sess-created-1")
	if err != nil || createdRow == nil || createdRow.LastOrigin != "remote" {
		t.Fatalf("expected LastOrigin=remote after create_session, got %+v (err=%v)", createdRow, err)
	}

	// 17. Caller context cancellation on EmitEvent must NOT kill the shared agent WebSocket
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if err := tc.EmitEvent(canceledCtx, "session.updated", map[string]any{"session_id": "sess-1"}); err == nil {
		t.Fatalf("expected EmitEvent with cancelled caller ctx to return error")
	}

	// Also simulate caller ctx cancellation while blocked on writeMu
	tc.mu.Lock()
	activeBefore := tc.active
	tc.mu.Unlock()
	if activeBefore == nil {
		t.Fatalf("expected active tunnel connection before EmitEvent test")
	}
	activeBefore.writeMu.Lock()
	queuedCtx, cancelQueued := context.WithCancel(context.Background())
	emitErrCh := make(chan error, 1)
	go func() {
		emitErrCh <- tc.EmitEvent(queuedCtx, "session.updated", map[string]any{"session_id": "sess-1"})
	}()
	time.Sleep(25 * time.Millisecond)
	cancelQueued()
	activeBefore.writeMu.Unlock()
	if err := <-emitErrCh; err == nil {
		t.Fatalf("expected queued EmitEvent with cancelled caller ctx to return error")
	}

	// Confirm the exact same active WS connection is still alive and serving RPCs + events
	tc.mu.Lock()
	activeAfter := tc.active
	tc.mu.Unlock()
	if activeAfter != activeBefore {
		t.Fatalf("expected shared agent WS connection to remain intact after caller ctx cancellation")
	}
	wfStillAlive := callRPC(protocol.ActionFileRead, map[string]string{
		"project_path": projRoot,
		"path":         "note.md",
	})
	if wfStillAlive.Error != nil {
		t.Fatalf("expected RPC over shared WS to succeed after cancelled EmitEvent, got %+v", wfStillAlive.Error)
	}
	if err := tc.EmitEvent(context.Background(), "machine.status", map[string]any{
		"machine_id": cfg.MachineID,
		"online":     true,
		"mode":       g.Mode(),
	}); err != nil {
		t.Fatalf("expected subsequent EmitEvent over shared WS to succeed, got %v", err)
	}

	abortEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "req-abort", protocol.ActionAbortSession, "nonce-abort-1", map[string]string{
		"agent":      "codex",
		"session_id": "sess-1",
	})
	wfAbort := callRPC(protocol.ActionAbortSession, abortEnv)
	if wfAbort.Error != nil {
		t.Fatalf("expected abort_session to succeed, got %+v", wfAbort.Error)
	}

	badAbortEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "req-bad-abort", protocol.ActionAbortSession, "nonce-bad-abort", map[string]string{
		"agent":      "sh",
		"session_id": "sess-1",
	})
	wfBadAbort := callRPC(protocol.ActionAbortSession, badAbortEnv)
	if wfBadAbort.Error == nil || wfBadAbort.Error.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for abort_session with disallowed CLI, got %+v", wfBadAbort.Error)
	}

	// Clean shutdown of TunnelClient
	cancel()
	select {
	case <-runDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("TunnelClient.Run did not exit promptly after context cancellation")
	}
}

func TestDispatchValidationAndActionMismatch(t *testing.T) {
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	_, mPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair machine: %v", err)
	}

	projRoot := t.TempDir()
	cfg := &config.Config{
		HubURL:       "https://hub.example.com/",
		MachineID:    "m_test123",
		MachineName:  "dev",
		OwnerPubKey:  crypto.EncodePublicKey(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{projRoot},
		EnabledCLIs:  []string{"codex"},
	}
	g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}
	ast, err := agentstore.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("agentstore.Open: %v", err)
	}
	defer ast.Close()

	tc := NewTunnelClient(cfg, mPriv, g, ast, tmux.NewBridge(), files.NewService(g, config.DefaultSecretDenyGlobs()), &mockSessionProvider{})

	if got := tc.wsURL(); got != "wss://hub.example.com/ws/agent" {
		t.Fatalf("wsURL: got %q, want wss://hub.example.com/ws/agent", got)
	}

	// EmitEvent while disconnected returns error cleanly
	if err := tc.EmitEvent(context.Background(), "machine.status", map[string]any{"online": true}); err == nil {
		t.Fatalf("expected EmitEvent to fail while disconnected")
	}

	// Unknown / generic shell action must be rejected
	if _, rpcErr := tc.dispatch(context.Background(), "exec_shell", json.RawMessage(`{"cmd":"id"}`)); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for unknown action, got %+v", rpcErr)
	}

	// Action mismatch between RPC frame action and SignedWriteEnvelope.Action must fail with ERR_INVALID_SIGNATURE
	env := signEnvelope(t, ownerPriv, cfg.MachineID, "req-mismatch", protocol.ActionAbortSession, "nonce-mismatch", map[string]string{
		"agent":      "codex",
		"session_id": "sess-1",
	})
	rawEnv, _ := json.Marshal(env)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionSendPrompt, rawEnv); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected ERR_INVALID_SIGNATURE for envelope action mismatch, got %+v", rpcErr)
	}

	// Required field validation on read/state/write RPCs
	readMissing := []struct {
		action  string
		payload string
	}{
		{protocol.ActionReadMessages, `{"agent":"codex","session_id":""}`},
		{protocol.ActionMarkRead, `{"agent":"","session_id":"s1","seq":1}`},
		{protocol.ActionSetWatch, `{"agent":"codex","session_id":"   ","watched":true}`},
		{protocol.ActionDismissError, `{"agent":"","session_id":"s1"}`},
		{protocol.ActionDismissError, `{"agent":"codex","session_id":"   "}`},
		{protocol.ActionFileTree, `{"project_path":""}`},
		{protocol.ActionFileRead, `{"project_path":"` + projRoot + `","path":""}`},
		{protocol.ActionGitDiff, `{"project_path":""}`},
		{protocol.ActionTmuxTail, `{"pane_id":"bad-pane","lines":10}`},
	}
	for _, tcCase := range readMissing {
		if _, rpcErr := tc.dispatch(context.Background(), tcCase.action, json.RawMessage(tcCase.payload)); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("action %s with %s: expected ERR_BAD_REQUEST, got %+v", tcCase.action, tcCase.payload, rpcErr)
		}
	}

	// Signed write with missing required text field
	emptyTextEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "req-empty-text", protocol.ActionSendPrompt, "nonce-empty-text", map[string]string{
		"agent":      "codex",
		"session_id": "sess-1",
		"text":       "   ",
	})
	rawEmptyText, _ := json.Marshal(emptyTextEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionSendPrompt, rawEmptyText); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for empty send_prompt text, got %+v", rpcErr)
	}
}

type mockTmuxController struct {
	mu           sync.Mutex
	available    bool
	panes        []tmux.PaneInfo
	tailCalls    []string
	keyCalls     []string
	tailOutput   string
	captureError error
}

func (m *mockTmuxController) Available() bool {
	return m.available
}

func (m *mockTmuxController) ListPanes(_ context.Context) ([]tmux.PaneInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]tmux.PaneInfo, len(m.panes))
	copy(out, m.panes)
	return out, nil
}

func (m *mockTmuxController) CaptureTail(_ context.Context, paneID string, _ int) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tailCalls = append(m.tailCalls, paneID)
	if m.captureError != nil {
		return "", m.captureError
	}
	return m.tailOutput, nil
}

func (m *mockTmuxController) SendQuickKey(_ context.Context, paneID, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keyCalls = append(m.keyCalls, paneID+":"+key)
	return nil
}

func TestDispatchCanonicalPayloadTamperPolicyAndTmuxScope(t *testing.T) {
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	_, mPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair machine: %v", err)
	}

	allowedRoot := t.TempDir()
	allowedProj := filepath.Join(allowedRoot, "proj")
	outsideDir := t.TempDir()
	if err := os.MkdirAll(allowedProj, 0o755); err != nil {
		t.Fatalf("mkdir allowedProj: %v", err)
	}

	cfg := &config.Config{
		HubURL:       "https://hub.example.com",
		MachineID:    "m_sec",
		MachineName:  "sec-box",
		OwnerPubKey:  crypto.EncodePublicKey(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{allowedRoot},
		EnabledCLIs:  []string{"codex", "omp"},
		CLIPolicies: map[string]config.CLIPolicy{
			"codex": {DefaultPermission: "workspace-write", AllowFullAccess: false},
			"omp":   {DefaultPermission: "workspace-write", AllowFullAccess: true},
		},
	}
	g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}
	ast, err := agentstore.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("agentstore.Open: %v", err)
	}
	defer ast.Close()

	mockTmux := &mockTmuxController{
		panes: []tmux.PaneInfo{
			{PaneID: "%1", SessionName: "work", CurrentPath: allowedProj},
			{PaneID: "%2", SessionName: "other", CurrentPath: outsideDir},
			{PaneID: "%3", SessionName: "empty", CurrentPath: ""},
		},
		tailOutput: "tail ok\n",
	}
	mockSP := &mockSessionProvider{}
	tc := NewTunnelClient(cfg, mPriv, g, ast, mockTmux, files.NewService(g, config.DefaultSecretDenyGlobs()), mockSP)

	// 1. Duplicate key inside signed payload rejected with ERR_BAD_REQUEST
	dupInnerRaw := json.RawMessage(`{"req_id":"r-dup1","machine_id":"m_sec","action":"set_machine_mode","issued_at":` +
		jsonInt64(time.Now().Unix()) + `,"nonce":"n-dup1","payload":{"mode":"readonly","mode":"control"},"owner_sig":"sig"}`)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionSetMachineMode, dupInnerRaw); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for duplicate inner payload key, got %+v", rpcErr)
	}

	// 2. Duplicate key in outer SignedWriteEnvelope rejected with ERR_BAD_REQUEST
	validModeEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-dup2", protocol.ActionSetMachineMode, "n-dup2", map[string]string{
		"mode": config.ModeReadOnly,
	})
	dupOuterRaw := json.RawMessage(`{"req_id":"r-dup2","machine_id":"m_sec","action":"set_machine_mode","issued_at":` +
		jsonInt64(validModeEnv.IssuedAt) + `,"nonce":"n-dup2","payload":{"mode":"readonly"},"payload":{"mode":"control"},"owner_sig":"` + validModeEnv.OwnerSig + `"}`)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionSetMachineMode, dupOuterRaw); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for duplicate outer envelope key, got %+v", rpcErr)
	}

	// 3. Tampered null payload (signature over non-null payload, payload replaced with null) -> ERR_INVALID_SIGNATURE
	tamperedNull := validModeEnv
	tamperedNull.Nonce = "n-null-tamper"
	tamperedNull.Payload = json.RawMessage(`null`)
	tamperedNullRaw, _ := json.Marshal(tamperedNull)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionSetMachineMode, tamperedNullRaw); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected ERR_INVALID_SIGNATURE for tampered null payload, got %+v", rpcErr)
	}

	// 4. Validly signed null payload -> ERR_BAD_REQUEST (payload must be JSON object)
	signedNullEnv := protocol.SignedWriteEnvelope{
		ReqID:     "r-null-signed",
		MachineID: cfg.MachineID,
		Action:    protocol.ActionSetMachineMode,
		IssuedAt:  time.Now().Unix(),
		Nonce:     "n-null-signed",
		Payload:   json.RawMessage(`null`),
	}
	canonNull, err := protocol.CanonicalWriteBytes(signedNullEnv)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(null): %v", err)
	}
	signedNullEnv.OwnerSig = crypto.SignBytes(ownerPriv, canonNull)
	signedNullRaw, _ := json.Marshal(signedNullEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionSetMachineMode, signedNullRaw); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for signed null payload, got %+v", rpcErr)
	}

	// 5. full-access rejected when AllowFullAccess == false (both send_prompt and create_session)
	fullPromptEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-fa-1", protocol.ActionSendPrompt, "n-fa-1", map[string]string{
		"agent":           "codex",
		"session_id":      "s1",
		"project_path":    allowedProj,
		"text":            "do it",
		"permission_mode": "full-access",
	})
	rawFullPrompt, _ := json.Marshal(fullPromptEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionSendPrompt, rawFullPrompt); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for send_prompt full-access when disabled, got %+v", rpcErr)
	}

	fullCreateEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-fa-2", protocol.ActionCreateSession, "n-fa-2", map[string]string{
		"agent":           "codex",
		"project_path":    allowedProj,
		"text":            "do it",
		"permission_mode": "full-access",
	})
	rawFullCreate, _ := json.Marshal(fullCreateEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionCreateSession, rawFullCreate); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for create_session full-access when disabled, got %+v", rpcErr)
	}

	// full-access succeeds for omp where AllowFullAccess == true
	ompFullCreateEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-fa-3", protocol.ActionCreateSession, "n-fa-3", map[string]string{
		"agent":           "omp",
		"project_path":    allowedProj,
		"text":            "do it",
		"permission_mode": "full-access",
	})
	rawOmpFullCreate, _ := json.Marshal(ompFullCreateEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionCreateSession, rawOmpFullCreate); rpcErr != nil {
		t.Fatalf("expected create_session full-access to succeed for omp, got %+v", rpcErr)
	}

	// 6. tmux_tail scope checks: allowed pane succeeds, outside/empty pane forbidden, missing pane not found
	resTail, rpcErr := tc.dispatch(context.Background(), protocol.ActionTmuxTail, json.RawMessage(`{"pane_id":"%1","lines":10}`))
	if rpcErr != nil {
		t.Fatalf("expected tmux_tail on allowed pane %%1 to succeed, got %+v", rpcErr)
	}
	if m, ok := resTail.(map[string]any); !ok || m["output"] != "tail ok\n" {
		t.Fatalf("unexpected tmux_tail result: %+v", resTail)
	}
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionTmuxTail, json.RawMessage(`{"pane_id":"%2","lines":10}`)); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for tmux_tail on outside pane %%2, got %+v", rpcErr)
	}
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionTmuxTail, json.RawMessage(`{"pane_id":"%3","lines":10}`)); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for tmux_tail on empty-path pane %%3, got %+v", rpcErr)
	}
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionTmuxTail, json.RawMessage(`{"pane_id":"%99","lines":10}`)); rpcErr == nil || rpcErr.Code != protocol.ErrNotFound {
		t.Fatalf("expected ERR_NOT_FOUND for tmux_tail on missing pane %%99, got %+v", rpcErr)
	}

	// 7. tmux_send_keys scope checks: allowed pane succeeds, outside pane forbidden, missing pane not found
	sendKeyAllowed := signEnvelope(t, ownerPriv, cfg.MachineID, "r-tk-1", protocol.ActionTmuxSendKeys, "n-tk-1", map[string]string{
		"pane_id": "%1",
		"key":     "y",
	})
	rawTK1, _ := json.Marshal(sendKeyAllowed)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionTmuxSendKeys, rawTK1); rpcErr != nil {
		t.Fatalf("expected tmux_send_keys on allowed pane %%1 to succeed, got %+v", rpcErr)
	}

	sendKeyOutside := signEnvelope(t, ownerPriv, cfg.MachineID, "r-tk-2", protocol.ActionTmuxSendKeys, "n-tk-2", map[string]string{
		"pane_id": "%2",
		"key":     "y",
	})
	rawTK2, _ := json.Marshal(sendKeyOutside)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionTmuxSendKeys, rawTK2); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for tmux_send_keys on outside pane %%2, got %+v", rpcErr)
	}

	sendKeyMissing := signEnvelope(t, ownerPriv, cfg.MachineID, "r-tk-3", protocol.ActionTmuxSendKeys, "n-tk-3", map[string]string{
		"pane_id": "%99",
		"key":     "y",
	})
	rawTK3, _ := json.Marshal(sendKeyMissing)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionTmuxSendKeys, rawTK3); rpcErr == nil || rpcErr.Code != protocol.ErrNotFound {
		t.Fatalf("expected ERR_NOT_FOUND for tmux_send_keys on missing pane %%99, got %+v", rpcErr)
	}

	mockTmux.mu.Lock()
	defer mockTmux.mu.Unlock()
	if len(mockTmux.tailCalls) != 1 || mockTmux.tailCalls[0] != "%1" {
		t.Fatalf("expected CaptureTail called only for %%1, got %v", mockTmux.tailCalls)
	}
	if len(mockTmux.keyCalls) != 1 || mockTmux.keyCalls[0] != "%1:y" {
		t.Fatalf("expected SendQuickKey called only for %%1:y, got %v", mockTmux.keyCalls)
	}

	// 8. list_dirs read-only RPC dispatches cleanly through files.Service
	resDirs, rpcErr := tc.dispatch(context.Background(), protocol.ActionListDirs, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("expected list_dirs to succeed, got %+v", rpcErr)
	}
	dirResp, ok := resDirs.(*protocol.DirListResponse)
	if !ok || dirResp == nil {
		t.Fatalf("unexpected list_dirs response type: %T (%+v)", resDirs, resDirs)
	}
	if len(dirResp.Entries) != 1 || dirResp.Entries[0].Name != "proj" {
		t.Fatalf("expected proj entry from list_dirs, got %+v", dirResp.Entries)
	}
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionListDirs, json.RawMessage(`{"path":"/etc"}`)); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for list_dirs /etc, got %+v", rpcErr)
	}

	// 9. list_sessions_summary exposes tmux_available
	mockTmux.available = true
	listRes, rpcErr := tc.dispatch(context.Background(), protocol.ActionListSessions, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("list_sessions_summary failed: %+v", rpcErr)
	}
	listMap, ok := listRes.(map[string]any)
	if !ok || listMap["tmux_available"] != true {
		t.Fatalf("expected tmux_available=true, got %+v", listRes)
	}

	// 10. Read RPCs: get_cli_catalog (including project_path guard) and get_session_live_state
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionGetCLICatalog, json.RawMessage(`{"agent":"codex"}`)); rpcErr != nil {
		t.Fatalf("get_cli_catalog failed: %+v", rpcErr)
	}
	allowedCatalogPayload, _ := json.Marshal(map[string]string{"agent": "codex", "project_path": allowedProj})
	catRes, rpcErr := tc.dispatch(context.Background(), protocol.ActionGetCLICatalog, allowedCatalogPayload)
	if rpcErr != nil {
		t.Fatalf("get_cli_catalog with allowed project_path failed: %+v", rpcErr)
	}
	if catObj, ok := catRes.(*protocol.CLICatalog); !ok || len(catObj.Commands) != 2 {
		t.Fatalf("expected project-scoped commands in catalog, got %+v", catRes)
	}
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionGetCLICatalog, json.RawMessage(`{"agent":"codex","project_path":"/etc"}`)); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for get_cli_catalog outside allowed_roots, got %+v", rpcErr)
	}
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionGetSessionLiveState, json.RawMessage(`{"agent":"codex","session_id":"s1"}`)); rpcErr != nil {
		t.Fatalf("get_session_live_state failed: %+v", rpcErr)
	}

	// 11. Signed write RPCs: set_session_config, respond_interaction, takeover_native require Ed25519 signature
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionSetSessionConfig, json.RawMessage(`{"agent":"codex","session_id":"s1","permission_mode":"full-access"}`)); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected unsigned set_session_config rejected, got %+v", rpcErr)
	}
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionRespondInteraction, json.RawMessage(`{"agent":"codex","session_id":"s1","interaction_id":"i1","decision":"accept"}`)); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected unsigned respond_interaction rejected, got %+v", rpcErr)
	}
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionTakeoverNative, json.RawMessage(`{"agent":"codex","session_id":"s1"}`)); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected unsigned takeover_native rejected, got %+v", rpcErr)
	}

	// full-access is disabled on codex in this test config -> must be rejected with ERR_PATH_FORBIDDEN!
	cfgFullEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-cfg-full", protocol.ActionSetSessionConfig, "n-cfg-full", map[string]any{
		"agent":           "codex",
		"session_id":      "s1",
		"permission_mode": "full-access",
	})
	rawCfgFull, _ := json.Marshal(cfgFullEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionSetSessionConfig, rawCfgFull); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected full-access set_session_config rejected when allow_full_access=false, got %+v", rpcErr)
	}

	cfgEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-cfg-1", protocol.ActionSetSessionConfig, "n-cfg-1", map[string]any{
		"agent":           "codex",
		"session_id":      "s1",
		"permission_mode": "default",
		"model":           "gpt-6.2-sol",
	})
	rawCfg, _ := json.Marshal(cfgEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionSetSessionConfig, rawCfg); rpcErr != nil {
		t.Fatalf("expected signed set_session_config to succeed, got %+v", rpcErr)
	}

	respEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-resp-1", protocol.ActionRespondInteraction, "n-resp-1", map[string]any{
		"agent":          "codex",
		"session_id":     "s1",
		"interaction_id": "int-1",
		"decision":       "accept",
	})
	rawResp, _ := json.Marshal(respEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionRespondInteraction, rawResp); rpcErr != nil {
		t.Fatalf("expected signed respond_interaction to succeed, got %+v", rpcErr)
	}

	takeEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-takeover-1", protocol.ActionTakeoverNative, "n-takeover-1", map[string]any{
		"agent":      "codex",
		"session_id": "s1",
	})
	rawTake, _ := json.Marshal(takeEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionTakeoverNative, rawTake); rpcErr != nil {
		t.Fatalf("expected signed takeover_native to succeed, got %+v", rpcErr)
	}

	mockSP.mu.Lock()
	okAll := len(mockSP.configs) == 1 && len(mockSP.responds) == 1 && len(mockSP.takeovers) == 1
	mockSP.mu.Unlock()
	if !okAll {
		t.Fatalf("expected config/respond/takeover recorded, got configs=%d responds=%d takeovers=%d", len(mockSP.configs), len(mockSP.responds), len(mockSP.takeovers))
	}

	// Verify file_search read-only RPC routes cleanly to files.Service.
	projDir := filepath.Join(allowedRoot, "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir proj: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	searchPayload, _ := json.Marshal(map[string]any{"project_path": projDir, "query": "main"})
	searchRes, rpcErr := tc.dispatch(context.Background(), protocol.ActionFileSearch, searchPayload)
	if rpcErr != nil {
		t.Fatalf("file_search failed: %+v", rpcErr)
	}
	sr, ok := searchRes.(*protocol.FileSearchResponse)
	if !ok || len(sr.Entries) != 1 || sr.Entries[0].Path != "main.go" {
		t.Fatalf("unexpected file_search result: %+v", searchRes)
	}

	// Verify image-only signed send_prompt & create_session (empty text + attachments) succeed.
	imgPromptEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-img-1", protocol.ActionSendPrompt, "n-img-1", map[string]any{
		"agent":        "codex",
		"session_id":   "s1",
		"project_path": projDir,
		"text":         "",
		"attachments": []map[string]any{
			{"type": "project_file", "path": "main.go", "start_line": 1, "end_line": 1},
		},
	})
	rawImgPrompt, _ := json.Marshal(imgPromptEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionSendPrompt, rawImgPrompt); rpcErr != nil {
		t.Fatalf("expected attachment-only send_prompt to succeed, got %+v", rpcErr)
	}
	imgCreateEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-img-2", protocol.ActionCreateSession, "n-img-2", map[string]any{
		"agent":        "codex",
		"project_path": projDir,
		"text":         "",
		"attachments": []map[string]any{
			{"type": "project_file", "path": "main.go"},
		},
	})
	rawImgCreate, _ := json.Marshal(imgCreateEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionCreateSession, rawImgCreate); rpcErr != nil {
		t.Fatalf("expected attachment-only create_session to succeed, got %+v", rpcErr)
	}
	mockSP.mu.Lock()
	gotPromptAtts := len(mockSP.prompts) >= 1 && len(mockSP.prompts[len(mockSP.prompts)-1].Attachments) == 1
	gotCreateAtts := len(mockSP.creates) >= 1 && len(mockSP.creates[len(mockSP.creates)-1].Attachments) == 1
	mockSP.mu.Unlock()
	if !gotPromptAtts || !gotCreateAtts {
		t.Fatalf("expected attachments forwarded to SessionProvider: prompts=%+v creates=%+v", mockSP.prompts, mockSP.creates)
	}

	// Verify checkpoint_diff (read-only) succeeds without write signature.
	diffRes, rpcErr := tc.dispatch(context.Background(), protocol.ActionCheckpointDiff, json.RawMessage(`{"agent_type":"codex","session_id":"s1","target_seq":3}`))
	if rpcErr != nil {
		t.Fatalf("checkpoint_diff failed: %+v", rpcErr)
	}
	if dr, ok := diffRes.(*protocol.CheckpointDiffResponse); !ok || !dr.Available || len(dr.Files) != 1 {
		t.Fatalf("unexpected checkpoint_diff result: %+v", diffRes)
	}

	// Verify unsigned rewind_session and fork_session are rejected by ControlGuard.
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionRewindSession, json.RawMessage(`{"agent":"codex","session_id":"s1","target_seq":3,"rewind_conversation":true}`)); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected unsigned rewind_session rejected, got %+v", rpcErr)
	}
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionForkSession, json.RawMessage(`{"agent":"codex","session_id":"s1","at_seq":2}`)); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected unsigned fork_session rejected, got %+v", rpcErr)
	}

	// Verify signed rewind_session and fork_session succeed in control mode.
	rwEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-rw-1", protocol.ActionRewindSession, "n-rw-1", map[string]any{
		"agent":               "codex",
		"session_id":          "s1",
		"target_seq":          3,
		"rewind_conversation": true,
		"restore_workspace":   true,
	})
	rawRW, _ := json.Marshal(rwEnv)
	if res, rpcErr := tc.dispatch(context.Background(), protocol.ActionRewindSession, rawRW); rpcErr != nil {
		t.Fatalf("expected signed rewind_session to succeed, got %+v", rpcErr)
	} else if rr, ok := res.(*protocol.RewindSessionResponse); !ok || !rr.OK || !rr.ConversationRewound || !rr.WorkspaceRestored {
		t.Fatalf("unexpected rewind_session response: %+v", res)
	}

	fkEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-fk-1", protocol.ActionForkSession, "n-fk-1", map[string]any{
		"agent":      "codex",
		"session_id": "s1",
		"at_seq":     2,
	})
	rawFK, _ := json.Marshal(fkEnv)
	if res, rpcErr := tc.dispatch(context.Background(), protocol.ActionForkSession, rawFK); rpcErr != nil {
		t.Fatalf("expected signed fork_session to succeed, got %+v", rpcErr)
	} else if fr, ok := res.(*protocol.ForkSessionResponse); !ok || !fr.OK || fr.Summary.SessionID != "s1-fork" {
		t.Fatalf("unexpected fork_session response: %+v", res)
	}

	// Verify readonly mode blocks signed rewind_session and fork_session.
	if err := g.SetMode(config.ModeReadOnly); err != nil {
		t.Fatalf("SetMode readonly: %v", err)
	}
	rwROEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-rw-ro", protocol.ActionRewindSession, "n-rw-ro", map[string]any{
		"agent":               "codex",
		"session_id":          "s1",
		"target_seq":          3,
		"rewind_conversation": true,
	})
	rawRWRO, _ := json.Marshal(rwROEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionRewindSession, rawRWRO); rpcErr == nil || rpcErr.Code != protocol.ErrMachineReadOnly {
		t.Fatalf("expected readonly rewind_session rejected, got %+v", rpcErr)
	}
	fkROEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "r-fk-ro", protocol.ActionForkSession, "n-fk-ro", map[string]any{
		"agent":      "codex",
		"session_id": "s1",
	})
	rawFKRO, _ := json.Marshal(fkROEnv)
	if _, rpcErr := tc.dispatch(context.Background(), protocol.ActionForkSession, rawFKRO); rpcErr == nil || rpcErr.Code != protocol.ErrMachineReadOnly {
		t.Fatalf("expected readonly fork_session rejected, got %+v", rpcErr)
	}
}

func jsonInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type blockingSessionProvider struct {
	*mockSessionProvider
	listFn func(ctx context.Context) ([]protocol.SessionSummary, error)
}

func (b *blockingSessionProvider) ListSessions(ctx context.Context) ([]protocol.SessionSummary, error) {
	if b.listFn != nil {
		return b.listFn(ctx)
	}
	return b.mockSessionProvider.ListSessions(ctx)
}

type mockAgentConn struct {
	conn       *websocket.Conn
	reqExtHdr  string
	respExtHdr string
	done       chan struct{}
}

// newMockAgentWSServer starts a lightweight /ws/agent server that performs the
// Ed25519 challenge-response handshake and hands each authenticated connection
// to the caller for deterministic RPC/disconnect testing.
func newMockAgentWSServer(
	t *testing.T,
	machineID string,
	machinePub ed25519.PublicKey,
	acceptOpts *websocket.AcceptOptions,
) (*httptest.Server, <-chan *mockAgentConn) {
	t.Helper()
	acceptedCh := make(chan *mockAgentConn, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws/agent" {
			http.NotFound(w, r)
			return
		}
		reqExt := r.Header.Get("Sec-WebSocket-Extensions")
		rw := &headerCaptureResponseWriter{ResponseWriter: w}
		conn, err := websocket.Accept(rw, r, acceptOpts)
		if err != nil {
			return
		}
		conn.SetReadLimit(agentReadLimit)

		hsCtx, hsCancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer hsCancel()

		nonce := "test-nonce-123"
		ts := time.Now().Unix()
		chalPayload, _ := json.Marshal(protocol.AuthChallenge{Nonce: nonce, Timestamp: ts})
		chalBytes, _ := json.Marshal(protocol.WireFrame{Type: protocol.FrameTypeAuthChallenge, Payload: chalPayload})
		if err := conn.Write(hsCtx, websocket.MessageText, chalBytes); err != nil {
			_ = conn.CloseNow()
			return
		}
		_, rawResp, err := conn.Read(hsCtx)
		if err != nil {
			_ = conn.CloseNow()
			return
		}
		var respFrame protocol.WireFrame
		if err := json.Unmarshal(rawResp, &respFrame); err != nil || respFrame.Type != protocol.FrameTypeAuthResponse {
			_ = conn.CloseNow()
			return
		}
		var ar protocol.AuthResponse
		if err := json.Unmarshal(respFrame.Payload, &ar); err != nil ||
			ar.MachineID != machineID || ar.Nonce != nonce || ar.Timestamp != ts ||
			!crypto.VerifyBytes(machinePub, crypto.ChallengeMessage(machineID, nonce, ts), ar.Signature) {
			_ = conn.CloseNow()
			return
		}
		okBytes, _ := json.Marshal(protocol.WireFrame{Type: protocol.FrameTypeAuthOK, MachineID: machineID})
		if err := conn.Write(hsCtx, websocket.MessageText, okBytes); err != nil {
			_ = conn.CloseNow()
			return
		}

		mac := &mockAgentConn{
			conn:       conn,
			reqExtHdr:  reqExt,
			respExtHdr: rw.Header().Get("Sec-WebSocket-Extensions"),
			done:       make(chan struct{}),
		}
		acceptedCh <- mac
		<-mac.done
		_ = conn.CloseNow()
	}))
	t.Cleanup(srv.Close)
	return srv, acceptedCh
}

// headerCaptureResponseWriter delegates ResponseWriter + Hijacker so
// coder/websocket can upgrade while letting tests inspect negotiated headers.
type headerCaptureResponseWriter struct {
	http.ResponseWriter
}

func (w *headerCaptureResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func newTestTunnelConfig(t *testing.T, hubURL, machineID string) (*config.Config, ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	ownerPub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair owner: %v", err)
	}
	mPub, mPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair machine: %v", err)
	}
	cfg := &config.Config{
		HubURL:       hubURL,
		MachineID:    machineID,
		MachineName:  "test-machine",
		OwnerPubKey:  crypto.EncodePublicKey(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{t.TempDir()},
		EnabledCLIs:  []string{"codex"},
	}
	return cfg, mPub, mPriv
}

func makeLargeSessionSummaries(machineID string, count int) []protocol.SessionSummary {
	out := make([]protocol.SessionSummary, count)
	pad := strings.Repeat("compressible-session-context-", 6)
	for i := 0; i < count; i++ {
		out[i] = protocol.SessionSummary{
			MachineID:   machineID,
			AgentType:   "codex",
			ProjectName: "demo-project",
			ProjectPath: "/workspace/demo-project",
			SessionID:   fmt.Sprintf("sess-%04d", i),
			Title:       fmt.Sprintf("Session %d: %s", i, pad),
			Status:      "idle",
		}
	}
	return out
}

func TestHandleRPCDropsExpiredResponseWithoutKillingConn(t *testing.T) {
	if pingInterval != 25*time.Second || pingTimeout != 20*time.Second || writeTimeout != 20*time.Second {
		t.Fatalf("unexpected agent tunnel timeout constants: pingInterval=%v pingTimeout=%v writeTimeout=%v", pingInterval, pingTimeout, writeTimeout)
	}

	const machineID = "m_expire_test"
	cfg, mPub, mPriv := newTestTunnelConfig(t, "", machineID)
	srv, acceptedCh := newMockAgentWSServer(t, machineID, mPub, &websocket.AcceptOptions{
		CompressionMode: websocket.CompressionNoContextTakeover,
	})
	cfg.HubURL = srv.URL

	g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}

	dispatchEntered := make(chan struct{}, 4)
	dispatchReturned := make(chan struct{}, 4)
	var gateMu sync.Mutex
	releaseCh := make(chan struct{})

	baseSP := &mockSessionProvider{
		messages: map[string][]protocol.ContentMessage{
			"codex:s1": {{Seq: 1, Role: "assistant", Markdown: "healthy", Timestamp: 1}},
		},
	}
	sp := &blockingSessionProvider{
		mockSessionProvider: baseSP,
		listFn: func(_ context.Context) ([]protocol.SessionSummary, error) {
			dispatchEntered <- struct{}{}
			gateMu.Lock()
			ch := releaseCh
			gateMu.Unlock()
			if ch != nil {
				<-ch
			}
			dispatchReturned <- struct{}{}
			return makeLargeSessionSummaries(machineID, 50), nil
		},
	}

	tc := NewTunnelClient(cfg, mPriv, g, nil, nil, nil, sp)
	tc.rpcTimeoutOverride = 60 * time.Millisecond
	tc.initialBackoffOverride = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- tc.Run(ctx) }()

	var mac *mockAgentConn
	select {
	case mac = <-acceptedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for TunnelClient handshake")
	}
	defer close(mac.done)

	// Wait until tc.active is populated.
	deadline := time.Now().Add(2 * time.Second)
	var initialActive *activeConn
	for time.Now().Before(deadline) {
		tc.mu.Lock()
		initialActive = tc.active
		tc.mu.Unlock()
		if initialActive != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if initialActive == nil {
		t.Fatalf("expected active connection")
	}

	sendReq := func(id, action string, payload string) {
		t.Helper()
		b, _ := json.Marshal(protocol.WireFrame{
			Type:    protocol.FrameTypeRPCRequest,
			ID:      id,
			Action:  action,
			Payload: json.RawMessage(payload),
		})
		wctx, wcancel := context.WithTimeout(ctx, 2*time.Second)
		defer wcancel()
		if err := mac.conn.Write(wctx, websocket.MessageText, b); err != nil {
			t.Fatalf("write RPC %s: %v", id, err)
		}
	}
	readResp := func() protocol.WireFrame {
		t.Helper()
		rctx, rcancel := context.WithTimeout(ctx, 2*time.Second)
		defer rcancel()
		_, raw, err := mac.conn.Read(rctx)
		if err != nil {
			t.Fatalf("read RPC response: %v", err)
		}
		var wf protocol.WireFrame
		if err := json.Unmarshal(raw, &wf); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		return wf
	}

	// Case A: rpcCtx expires while inside dispatch -> response must be dropped before marshaling/writing.
	sendReq("req-expired-dispatch", protocol.ActionListSessions, `{}`)
	select {
	case <-dispatchEntered:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for ListSessions entry")
	}
	time.Sleep(110 * time.Millisecond) // exceeds 60ms rpcTimeoutOverride
	close(releaseCh)
	select {
	case <-dispatchReturned:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for ListSessions return")
	}
	time.Sleep(25 * time.Millisecond)

	sendReq("req-healthy-1", protocol.ActionReadMessages, `{"agent":"codex","session_id":"s1"}`)
	resp1 := readResp()
	if resp1.ID != "req-healthy-1" || resp1.Error != nil {
		t.Fatalf("expected first frame to be req-healthy-1 (stale expired response must be dropped), got %+v", resp1)
	}

	// Case B: dispatch finishes before timeout, but rpcCtx expires while blocked on ac.writeMu.
	gateMu.Lock()
	releaseCh = nil // do not block inside dispatch
	gateMu.Unlock()

	initialActive.writeMu.Lock()
	sendReq("req-expired-writemu", protocol.ActionListSessions, `{}`)
	select {
	case <-dispatchReturned:
	case <-time.After(2 * time.Second):
		initialActive.writeMu.Unlock()
		t.Fatalf("timed out waiting for fast ListSessions return")
	}
	time.Sleep(110 * time.Millisecond) // let rpcCtx expire while blocked on writeMu
	initialActive.writeMu.Unlock()
	time.Sleep(25 * time.Millisecond)

	sendReq("req-healthy-2", protocol.ActionReadMessages, `{"agent":"codex","session_id":"s1"}`)
	resp2 := readResp()
	if resp2.ID != "req-healthy-2" || resp2.Error != nil {
		t.Fatalf("expected req-healthy-2 without stale writeMu response, got %+v", resp2)
	}

	// Confirm the exact same active connection survived both expired RPCs intact.
	tc.mu.Lock()
	afterActive := tc.active
	tc.mu.Unlock()
	if afterActive != initialActive {
		t.Fatalf("expected healthy active connection to remain intact after expired RPC drops")
	}

	cancel()
	select {
	case <-runDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("TunnelClient.Run did not exit cleanly")
	}
}

func TestStuckRPCDoesNotBlockReconnectAndCapsConcurrency(t *testing.T) {
	const machineID = "m_stuck_reconnect"
	cfg, mPub, mPriv := newTestTunnelConfig(t, "", machineID)
	srv, acceptedCh := newMockAgentWSServer(t, machineID, mPub, &websocket.AcceptOptions{
		CompressionMode: websocket.CompressionNoContextTakeover,
	})
	cfg.HubURL = srv.URL

	g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}

	// Verify NewTunnelClient initializes the global semaphore to maxConcurrentRPCs.
	defaultTC := NewTunnelClient(cfg, mPriv, g, nil, nil, nil, nil)
	if cap(defaultTC.rpcSem) != maxConcurrentRPCs {
		t.Fatalf("expected default rpcSem capacity %d, got %d", maxConcurrentRPCs, cap(defaultTC.rpcSem))
	}

	entered := make(chan struct{}, 4)
	exited := make(chan struct{}, 4)
	releaseStuck := make(chan struct{})
	baseSP := &mockSessionProvider{
		messages: map[string][]protocol.ContentMessage{
			"codex:s1": {{Seq: 1, Role: "assistant", Markdown: "recovered", Timestamp: 1}},
		},
	}
	sp := &blockingSessionProvider{
		mockSessionProvider: baseSP,
		listFn: func(_ context.Context) ([]protocol.SessionSummary, error) {
			// Deliberately ignore ctx to simulate a stuck/uninterruptible RPC.
			entered <- struct{}{}
			<-releaseStuck
			exited <- struct{}{}
			return []protocol.SessionSummary{}, nil
		},
	}

	tc := NewTunnelClient(cfg, mPriv, g, nil, nil, nil, sp)
	tc.rpcSem = make(chan struct{}, 2)
	tc.rpcDrainTimeoutOverride = 40 * time.Millisecond
	tc.initialBackoffOverride = 20 * time.Millisecond
	tc.rpcTimeoutOverride = 5 * time.Second

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- tc.Run(ctx) }()

	// 1. Wait for connection #1 and wedge both global semaphore slots with stuck RPCs.
	var mac1 *mockAgentConn
	select {
	case mac1 = <-acceptedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for connection #1")
	}

	sendReq := func(c *websocket.Conn, id, action, payload string) {
		t.Helper()
		b, _ := json.Marshal(protocol.WireFrame{
			Type:    protocol.FrameTypeRPCRequest,
			ID:      id,
			Action:  action,
			Payload: json.RawMessage(payload),
		})
		wctx, wcancel := context.WithTimeout(ctx, 2*time.Second)
		defer wcancel()
		if err := c.Write(wctx, websocket.MessageText, b); err != nil {
			t.Fatalf("write RPC %s: %v", id, err)
		}
	}

	sendReq(mac1.conn, "stuck-1", protocol.ActionListSessions, `{}`)
	sendReq(mac1.conn, "stuck-2", protocol.ActionListSessions, `{}`)
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for stuck RPC %d to enter dispatch", i+1)
		}
	}

	// 2. Force-close connection #1 while both stuck RPCs are still blocked.
	disconnectAt := time.Now()
	_ = mac1.conn.CloseNow()
	close(mac1.done)

	// 3. TunnelClient must reconnect promptly without waiting for stuck RPCs to finish.
	var mac2 *mockAgentConn
	select {
	case mac2 = <-acceptedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("TunnelClient reconnect was blocked by stuck RPC goroutines")
	}
	defer close(mac2.done)
	if elapsed := time.Since(disconnectAt); elapsed > 1500*time.Millisecond {
		t.Fatalf("reconnect took too long with stuck RPCs: %v", elapsed)
	}

	// 4. On connection #2, global rpcSem (capacity 2) is still full from the 2 lingering RPCs,
	// so a 3rd RPC must immediately be rejected with "too many concurrent RPC requests".
	sendReq(mac2.conn, "req-overflow", protocol.ActionReadMessages, `{"agent":"codex","session_id":"s1"}`)
	rctx, rcancel := context.WithTimeout(ctx, 2*time.Second)
	_, rawOverflow, err := mac2.conn.Read(rctx)
	rcancel()
	if err != nil {
		t.Fatalf("read overflow response: %v", err)
	}
	var overflowResp protocol.WireFrame
	if err := json.Unmarshal(rawOverflow, &overflowResp); err != nil {
		t.Fatalf("unmarshal overflow response: %v", err)
	}
	if overflowResp.ID != "req-overflow" || overflowResp.Error == nil || !strings.Contains(overflowResp.Error.Message, "too many concurrent RPC requests") {
		t.Fatalf("expected global semaphore rejection across reconnect, got %+v", overflowResp)
	}

	// 5. Release the 2 stuck RPCs from connection #1; slots must free cleanly without leaking stale frames onto conn #2.
	close(releaseStuck)
	for i := 0; i < 2; i++ {
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for stuck RPC %d to exit", i+1)
		}
	}
	semDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(semDeadline) && len(tc.rpcSem) > 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if len(tc.rpcSem) != 0 {
		t.Fatalf("expected global rpcSem to drain to 0 after stuck RPCs exited, got %d", len(tc.rpcSem))
	}

	sendReq(mac2.conn, "req-recovered", protocol.ActionReadMessages, `{"agent":"codex","session_id":"s1"}`)
	rctx2, rcancel2 := context.WithTimeout(ctx, 2*time.Second)
	_, rawRec, err := mac2.conn.Read(rctx2)
	rcancel2()
	if err != nil {
		t.Fatalf("read recovered response: %v", err)
	}
	var recResp protocol.WireFrame
	if err := json.Unmarshal(rawRec, &recResp); err != nil {
		t.Fatalf("unmarshal recovered response: %v", err)
	}
	if recResp.ID != "req-recovered" || recResp.Error != nil || !strings.Contains(string(recResp.Payload), "recovered") {
		t.Fatalf("expected clean recovered RPC response on conn #2, got %+v", recResp)
	}

	cancel()
	select {
	case <-runDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("TunnelClient.Run did not exit cleanly")
	}
}

func TestTunnelCompressionLargePayloadHeartbeatAndBackwardCompat(t *testing.T) {
	t.Run("compressed_hub_agent_large_payload_and_heartbeat", func(t *testing.T) {
		hst, err := hubstore.Open(filepath.Join(t.TempDir(), "hub.db"))
		if err != nil {
			t.Fatalf("hubstore.Open: %v", err)
		}
		defer hst.Close()

		pwHash, _ := crypto.HashPassword("owner-pass-123")
		totpSecret, _ := crypto.GenerateTOTPSecret()
		ownerPub, _, _ := crypto.DeriveOwnerKeyFromPassphrase("vault-pass-123", []byte("0123456789abcdef"))
		if err := hst.InitOwner(hubstore.OwnerAuth{
			PasswordHash:   pwHash,
			TOTPSecret:     totpSecret,
			VaultSalt:      []byte("0123456789abcdef"),
			OwnerPubKey:    crypto.EncodePublicKey(ownerPub),
			RecoveryHashes: []string{},
			JWTSecret:      []byte("0123456789abcdef0123456789abcdef"),
		}); err != nil {
			t.Fatalf("InitOwner: %v", err)
		}

		authSvc := auth.NewService(hst, false, nil)
		mux := http.NewServeMux()
		authSvc.RegisterRoutes(mux)

		var sawReqExt, sawRespExt atomic.Value
		wrappedHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ws/agent" {
				sawReqExt.Store(r.Header.Get("Sec-WebSocket-Extensions"))
				rw := &headerCaptureResponseWriter{ResponseWriter: w}
				mux.ServeHTTP(rw, r)
				sawRespExt.Store(rw.Header().Get("Sec-WebSocket-Extensions"))
				return
			}
			mux.ServeHTTP(w, r)
		})

		hubSrv := httptest.NewServer(wrappedHandler)
		defer hubSrv.Close()
		rt := relay.NewRouter(hst, authSvc, nil, hubSrv.URL)
		rt.RegisterRoutes(mux)

		code, _ := crypto.ComputeTOTP(totpSecret, time.Now())
		loginBody, _ := json.Marshal(map[string]string{
			"password":     "owner-pass-123",
			"totp_code":    code,
			"device_label": "CompressionTest",
		})
		lresp, err := http.Post(hubSrv.URL+"/api/auth/login", "application/json", bytes.NewReader(loginBody))
		if err != nil || lresp.StatusCode != http.StatusOK {
			t.Fatalf("login failed: err=%v resp=%v", err, lresp)
		}
		cookies := lresp.Cookies()
		_ = lresp.Body.Close()

		preq, _ := http.NewRequest(http.MethodPost, hubSrv.URL+"/api/machines/pairing-token", nil)
		for _, c := range cookies {
			preq.AddCookie(c)
		}
		presp, err := http.DefaultClient.Do(preq)
		if err != nil || presp.StatusCode != http.StatusOK {
			t.Fatalf("pairing-token failed: err=%v", err)
		}
		var pairData struct {
			Token            string `json:"token"`
			OwnerFingerprint string `json:"owner_fingerprint"`
		}
		_ = json.NewDecoder(presp.Body).Decode(&pairData)
		_ = presp.Body.Close()

		cfgDir := t.TempDir()
		cfg, err := config.Enroll(context.Background(), config.EnrollOptions{
			HubURL:                   hubSrv.URL,
			Token:                    pairData.Token,
			ExpectedOwnerFingerprint: pairData.OwnerFingerprint,
			MachineName:              "comp-box",
			AllowedRoots:             []string{t.TempDir()},
			ConfigDir:                cfgDir,
			HTTPClient:               hubSrv.Client(),
		})
		if err != nil {
			t.Fatalf("Enroll: %v", err)
		}
		_, mPriv, err := config.LoadOrCreateMachineKey(filepath.Join(cfgDir, "machine.key"))
		if err != nil {
			t.Fatalf("LoadOrCreateMachineKey: %v", err)
		}
		g, err := guard.New(cfg, filepath.Join(cfgDir, "audit.jsonl"))
		if err != nil {
			t.Fatalf("guard.New: %v", err)
		}

		largeSessions := makeLargeSessionSummaries(cfg.MachineID, 900)
		mockSP := &mockSessionProvider{sessions: largeSessions}
		tc := NewTunnelClient(cfg, mPriv, g, nil, nil, nil, mockSP)
		tc.pingIntervalOverride = 70 * time.Millisecond
		tc.pingTimeoutOverride = 500 * time.Millisecond

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		runDone := make(chan error, 1)
		go func() { runDone <- tc.Run(ctx) }()

		callList := func() (protocol.WireFrame, bool) {
			rb, _ := json.Marshal(map[string]any{"action": protocol.ActionListSessions, "payload": json.RawMessage(`{}`)})
			req, _ := http.NewRequest(http.MethodPost, hubSrv.URL+"/api/machines/"+cfg.MachineID+"/rpc", bytes.NewReader(rb))
			for _, c := range cookies {
				req.AddCookie(c)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("rpc list_sessions: %v", err)
			}
			defer resp.Body.Close()
			var wf protocol.WireFrame
			if err := json.NewDecoder(resp.Body).Decode(&wf); err != nil {
				t.Fatalf("decode rpc response: %v", err)
			}
			return wf, resp.StatusCode == http.StatusOK && wf.Error == nil
		}

		var wf protocol.WireFrame
		deadline := time.Now().Add(5 * time.Second)
		ok := false
		for time.Now().Before(deadline) {
			wf, ok = callList()
			if ok {
				break
			}
			time.Sleep(40 * time.Millisecond)
		}
		if !ok {
			t.Fatalf("agent did not come online for compressed RPC")
		}
		if len(wf.Payload) < 260*1024 {
			t.Fatalf("expected large payload >= 260KB, got %d bytes", len(wf.Payload))
		}
		var listResp struct {
			Sessions []protocol.SessionSummary `json:"sessions"`
		}
		if err := json.Unmarshal(wf.Payload, &listResp); err != nil || len(listResp.Sessions) != len(largeSessions) {
			t.Fatalf("unexpected decoded large session list: count=%d err=%v", len(listResp.Sessions), err)
		}

		reqExt, _ := sawReqExt.Load().(string)
		if !strings.Contains(reqExt, "permessage-deflate") {
			t.Fatalf("expected TunnelClient to offer permessage-deflate, got Sec-WebSocket-Extensions=%q", reqExt)
		}

		// Wait across multiple heartbeat intervals and confirm connection stays intact.
		tc.mu.Lock()
		activeBefore := tc.active
		tc.mu.Unlock()
		time.Sleep(220 * time.Millisecond)
		tc.mu.Lock()
		activeAfter := tc.active
		tc.mu.Unlock()
		if activeBefore == nil || activeAfter != activeBefore {
			t.Fatalf("expected compressed tunnel connection to survive heartbeat pings without reconnecting")
		}
		if _, ok := callList(); !ok {
			t.Fatalf("expected follow-up large RPC after heartbeats to succeed")
		}

		cancel()
		select {
		case <-runDone:
		case <-time.After(3 * time.Second):
			t.Fatalf("TunnelClient.Run did not exit cleanly")
		}
	})

	t.Run("backward_compat_uncompressed_server", func(t *testing.T) {
		const machineID = "m_legacy_hub"
		cfg, mPub, mPriv := newTestTunnelConfig(t, "", machineID)
		srv, acceptedCh := newMockAgentWSServer(t, machineID, mPub, &websocket.AcceptOptions{
			CompressionMode: websocket.CompressionDisabled,
		})
		cfg.HubURL = srv.URL

		g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
		if err != nil {
			t.Fatalf("guard.New: %v", err)
		}

		largeSessions := makeLargeSessionSummaries(machineID, 900)
		tc := NewTunnelClient(cfg, mPriv, g, nil, nil, nil, &mockSessionProvider{sessions: largeSessions})
		tc.pingIntervalOverride = 70 * time.Millisecond
		tc.pingTimeoutOverride = 500 * time.Millisecond

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		runDone := make(chan error, 1)
		go func() { runDone <- tc.Run(ctx) }()

		var mac *mockAgentConn
		select {
		case mac = <-acceptedCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for uncompressed fallback handshake")
		}
		defer close(mac.done)

		if !strings.Contains(mac.reqExtHdr, "permessage-deflate") {
			t.Fatalf("expected client to advertise permessage-deflate, got %q", mac.reqExtHdr)
		}
		if strings.Contains(mac.respExtHdr, "permessage-deflate") {
			t.Fatalf("expected uncompressed server not to negotiate permessage-deflate, got %q", mac.respExtHdr)
		}

		// coder/websocket requires an active reader to process incoming Pong/Ping control frames.
		respCh := make(chan protocol.WireFrame, 1)
		readErrCh := make(chan error, 1)
		readCtx, readCancel := context.WithCancel(ctx)
		defer readCancel()
		go func() {
			for {
				_, raw, rErr := mac.conn.Read(readCtx)
				if rErr != nil {
					readErrCh <- rErr
					return
				}
				var wf protocol.WireFrame
				if json.Unmarshal(raw, &wf) == nil && wf.Type == protocol.FrameTypeRPCResponse {
					select {
					case respCh <- wf:
					default:
					}
				}
			}
		}()

		reqBytes, _ := json.Marshal(protocol.WireFrame{
			Type:    protocol.FrameTypeRPCRequest,
			ID:      "req-legacy-large",
			Action:  protocol.ActionListSessions,
			Payload: json.RawMessage(`{}`),
		})
		if err := mac.conn.Write(ctx, websocket.MessageText, reqBytes); err != nil {
			t.Fatalf("write legacy RPC: %v", err)
		}
		var resp protocol.WireFrame
		select {
		case resp = <-respCh:
		case rErr := <-readErrCh:
			t.Fatalf("read legacy RPC response: %v", rErr)
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for legacy large RPC response")
		}
		if resp.Error != nil || len(resp.Payload) < 260*1024 {
			t.Fatalf("unexpected legacy large RPC response: rpcErr=%+v payloadLen=%d", resp.Error, len(resp.Payload))
		}

		// Ping from server and verify TunnelClient responds cleanly.
		pctx, pcancel := context.WithTimeout(ctx, 2*time.Second)
		err = mac.conn.Ping(pctx)
		pcancel()
		if err != nil {
			t.Fatalf("server Ping on uncompressed fallback failed: %v", err)
		}
		// Wait across agent heartbeat pings too and verify connection stays intact.
		time.Sleep(180 * time.Millisecond)
		select {
		case rErr := <-readErrCh:
			t.Fatalf("uncompressed fallback connection closed unexpectedly: %v", rErr)
		default:
		}

		cancel()
		select {
		case <-runDone:
		case <-time.After(3 * time.Second):
			t.Fatalf("TunnelClient.Run did not exit cleanly")
		}
	})
}

func TestTunnelSelfUpdateTimeoutAndHubHTTPClientProxyBypass(t *testing.T) {
	if selfUpdateRPCTimeout != 6*time.Minute {
		t.Fatalf("selfUpdateRPCTimeout = %s, want %s", selfUpdateRPCTimeout, 6*time.Minute)
	}

	tc := NewTunnelClient(&config.Config{HubURL: "https://hub.example.com", MachineID: "m-proxy-bypass"}, nil, nil, nil, nil, nil, nil)
	hc := tc.hubHTTPClient()
	if hc == nil {
		t.Fatalf("hubHTTPClient() returned nil")
	}
	if hc != tc.hubHTTPClient() {
		t.Fatalf("hubHTTPClient() should reuse the same client instance")
	}
	tr, ok := hc.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("expected *http.Transport, got %T", hc.Transport)
	}
	if tr.Proxy != nil {
		t.Fatalf("expected Hub transport Proxy == nil so local proxies never break the WSS tunnel")
	}
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion != 0x0303 { // tls.VersionTLS12
		t.Fatalf("expected TLSClientConfig MinVersion TLS 1.2, got %+v", tr.TLSClientConfig)
	}

	// Prove hubHTTPClient ignores hostile HTTP_PROXY/HTTPS_PROXY/ALL_PROXY env vars.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("direct-ok"))
	}))
	defer srv.Close()

	resp, err := hc.Get(srv.URL)
	if err != nil {
		t.Fatalf("hubHTTPClient().Get(%s) failed despite Proxy:nil: %v", srv.URL, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}
}

func TestMachineNetworkConfigRPCsSecurityRedactionAndPersistence(t *testing.T) {
	ctx := context.Background()
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatal(err)
	}
	_, otherPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatal(err)
	}
	_, machinePriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	auditPath := filepath.Join(dir, "audit.jsonl")

	const initialSecret = "super-secret-pass-42"
	cfg := &config.Config{
		HubURL:       "https://hub.example.com:8443",
		MachineID:    "m-netcfg",
		MachineName:  "net-box",
		OwnerPubKey:  crypto.EncodePublicKey(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{dir},
		EnabledCLIs:  []string{"codex"},
		Network: updater.NetworkConfig{
			Mode:            updater.NetworkModeProxy,
			ProxyURL:        "http://alice:" + initialSecret + "@127.0.0.1:7890",
			NoProxy:         "corp.local",
			ApplyToRuntimes: true,
		},
	}
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save initial config: %v", err)
	}
	g, err := guard.New(cfg, auditPath)
	if err != nil {
		t.Fatal(err)
	}

	var cfgMu sync.Mutex
	persistedCfg := *cfg
	upd := updater.New(updater.Options{
		Role:          updater.RoleAgent,
		NetworkConfig: cfg.Network,
	})
	netMgr := NewMachineNetworkManager(
		cfg.HubURL,
		cfg.Network,
		"config",
		func(next updater.NetworkConfig) error {
			cfgMu.Lock()
			defer cfgMu.Unlock()
			c := persistedCfg
			c.Network = next
			if err := config.Save(cfgPath, &c); err != nil {
				return err
			}
			persistedCfg = c
			return nil
		},
		upd.SetNetworkConfig,
	)

	tc := NewTunnelClient(cfg, machinePriv, g, nil, nil, files.NewService(g, nil), nil)
	tc.SetUpdater(upd)
	tc.SetNetworkConfigHandlers(netMgr.View, netMgr.Update)

	// 1. get_machine_network_config returns redacted proxy_url + has_proxy_credentials=true.
	gotAny, rpcErr := tc.dispatch(ctx, protocol.ActionGetMachineNetworkConfig, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("get_machine_network_config failed: %+v", rpcErr)
	}
	gotView, ok := gotAny.(protocol.NetworkAccelConfigView)
	if !ok {
		t.Fatalf("expected NetworkAccelConfigView, got %T", gotAny)
	}
	if gotView.Mode != "proxy" || gotView.ProxyURL != "http://alice:***@127.0.0.1:7890" || !gotView.HasProxyCredentials || !gotView.ApplyToRuntimes || gotView.EffectiveSource != "config" {
		t.Fatalf("unexpected initial NetworkAccelConfigView: %+v", gotView)
	}
	if strings.Contains(gotView.ProxyURL, initialSecret) {
		t.Fatalf("plaintext proxy password leaked in get_machine_network_config: %q", gotView.ProxyURL)
	}

	// 2. Security negative tests: unsigned payload rejected.
	rawUnsigned, _ := json.Marshal(protocol.SetMachineNetworkConfigPayload{Mode: "direct"})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSetMachineNetworkConfig, rawUnsigned); rpcErr == nil {
		t.Fatalf("expected unsigned set_machine_network_config to be rejected")
	}

	// 3. Forged signature -> ERR_INVALID_SIGNATURE.
	forgedEnv := signUpdateEnvelope(t, otherPriv, cfg.MachineID, protocol.ActionSetMachineNetworkConfig, "n-forged", protocol.SetMachineNetworkConfigPayload{
		Mode: "direct",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSetMachineNetworkConfig, forgedEnv); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected ERR_INVALID_SIGNATURE, got %+v", rpcErr)
	}

	// 4. Preserve credentials when preserve_proxy_credentials=true and proxy_url is empty.
	preserveEmptyEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSetMachineNetworkConfig, "n-preserve-empty", protocol.SetMachineNetworkConfigPayload{
		Mode:                     "proxy",
		ProxyURL:                 "",
		PreserveProxyCredentials: true,
		NoProxy:                  "corp.local, extra.internal",
		ApplyToRuntimes:          true,
	})
	respAny, rpcErr := tc.dispatch(ctx, protocol.ActionSetMachineNetworkConfig, preserveEmptyEnv)
	if rpcErr != nil {
		t.Fatalf("preserve_proxy_credentials with empty proxy_url failed: %+v", rpcErr)
	}
	respView := respAny.(protocol.NetworkAccelConfigView)
	if respView.ProxyURL != "http://alice:***@127.0.0.1:7890" || !respView.HasProxyCredentials || respView.NoProxy != "corp.local, extra.internal" {
		t.Fatalf("unexpected preserved view: %+v", respView)
	}
	if upd.NetworkConfig().ProxyURL != "http://alice:"+initialSecret+"@127.0.0.1:7890" {
		t.Fatalf("live updater lost preserved credentials: %+v", upd.NetworkConfig())
	}
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("reload config.yaml: %v", err)
	}
	if reloaded.Network.ProxyURL != "http://alice:"+initialSecret+"@127.0.0.1:7890" || reloaded.Network.NoProxy != "corp.local, extra.internal" {
		t.Fatalf("persisted config.yaml mismatch: %+v", reloaded.Network)
	}

	// 5. Replayed nonce -> ERR_REPLAY_NONCE.
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSetMachineNetworkConfig, preserveEmptyEnv); rpcErr == nil || rpcErr.Code != protocol.ErrReplayNonce {
		t.Fatalf("expected ERR_REPLAY_NONCE on replay, got %+v", rpcErr)
	}

	// 6. Preserve credentials when proxy_url matches the redacted display URL.
	preserveRedactedEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSetMachineNetworkConfig, "n-preserve-redacted", protocol.SetMachineNetworkConfigPayload{
		Mode:                     "proxy",
		ProxyURL:                 "http://alice:***@127.0.0.1:7890",
		PreserveProxyCredentials: true,
		NoProxy:                  "corp.local",
		ApplyToRuntimes:          false,
	})
	respAny, rpcErr = tc.dispatch(ctx, protocol.ActionSetMachineNetworkConfig, preserveRedactedEnv)
	if rpcErr != nil {
		t.Fatalf("preserve_proxy_credentials with redacted proxy_url failed: %+v", rpcErr)
	}
	if respView = respAny.(protocol.NetworkAccelConfigView); respView.ApplyToRuntimes || !respView.HasProxyCredentials {
		t.Fatalf("unexpected view after redacted preserve: %+v", respView)
	}
	if upd.NetworkConfig().ProxyURL != "http://alice:"+initialSecret+"@127.0.0.1:7890" {
		t.Fatalf("live updater should retain original credentials when redacted URL submitted: %+v", upd.NetworkConfig())
	}
	if env := netMgr.RuntimeProxyEnv(); env != nil {
		t.Fatalf("expected nil runtime proxy env when apply_to_runtimes=false, got %v", env)
	}

	// 7. Set new proxy credentials and verify live updater + runtime env + config.yaml update.
	const rotatedSecret = "rotated-secret-99"
	rotateEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSetMachineNetworkConfig, "n-rotate", protocol.SetMachineNetworkConfigPayload{
		Mode:            "proxy",
		ProxyURL:        "socks5://bob:" + rotatedSecret + "@127.0.0.1:1080",
		NoProxy:         "team.internal",
		ApplyToRuntimes: true,
	})
	respAny, rpcErr = tc.dispatch(ctx, protocol.ActionSetMachineNetworkConfig, rotateEnv)
	if rpcErr != nil {
		t.Fatalf("set rotated proxy credentials failed: %+v", rpcErr)
	}
	respView = respAny.(protocol.NetworkAccelConfigView)
	if respView.ProxyURL != "socks5://bob:***@127.0.0.1:1080" || !respView.HasProxyCredentials || respView.UpdatedAt == 0 {
		t.Fatalf("unexpected rotated view: %+v", respView)
	}
	if upd.NetworkConfig().ProxyURL != "socks5://bob:"+rotatedSecret+"@127.0.0.1:1080" {
		t.Fatalf("live updater not updated: %+v", upd.NetworkConfig())
	}
	rtEnv := netMgr.RuntimeProxyEnv()
	if len(rtEnv) != 8 || !strings.Contains(strings.Join(rtEnv, "\n"), "ALL_PROXY=socks5://bob:"+rotatedSecret+"@127.0.0.1:1080") {
		t.Fatalf("unexpected runtime proxy env: %v", rtEnv)
	}

	// 8. Readonly mode rejects set_machine_network_config -> ERR_MACHINE_READONLY.
	if err := g.SetMode(config.ModeReadOnly); err != nil {
		t.Fatal(err)
	}
	roEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSetMachineNetworkConfig, "n-readonly", protocol.SetMachineNetworkConfigPayload{
		Mode: "direct",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSetMachineNetworkConfig, roEnv); rpcErr == nil || rpcErr.Code != protocol.ErrMachineReadOnly {
		t.Fatalf("expected ERR_MACHINE_READONLY in readonly mode, got %+v", rpcErr)
	}
	if err := g.SetMode(config.ModeControl); err != nil {
		t.Fatal(err)
	}

	// 9. Switch to direct (clearing stored credentials), then preserve_proxy_credentials with empty proxy_url must be rejected.
	directEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSetMachineNetworkConfig, "n-direct", protocol.SetMachineNetworkConfigPayload{
		Mode: "direct",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSetMachineNetworkConfig, directEnv); rpcErr != nil {
		t.Fatalf("switch to direct failed: %+v", rpcErr)
	}
	if upd.NetworkConfig().Mode != updater.NetworkModeDirect || upd.NetworkConfig().ProxyURL != "" {
		t.Fatalf("expected updater switched to direct without proxy, got %+v", upd.NetworkConfig())
	}
	preserveMissingEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSetMachineNetworkConfig, "n-preserve-missing", protocol.SetMachineNetworkConfigPayload{
		Mode:                     "proxy",
		ProxyURL:                 "",
		PreserveProxyCredentials: true,
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSetMachineNetworkConfig, preserveMissingEnv); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST when preserving non-existent credentials, got %+v", rpcErr)
	}

	// 10. Invalid proxy with credentials must fail cleanly without leaking secret to audit.jsonl.
	const leakedCandidateSecret = "never-log-this-token-777"
	badProxyEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSetMachineNetworkConfig, "n-bad-proxy", protocol.SetMachineNetworkConfigPayload{
		Mode:     "proxy",
		ProxyURL: "ftp://carol:" + leakedCandidateSecret + "@127.0.0.1:7890",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSetMachineNetworkConfig, badProxyEnv); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for unsupported proxy scheme, got %+v", rpcErr)
	} else if strings.Contains(rpcErr.Message, leakedCandidateSecret) {
		t.Fatalf("RPC error leaked proxy secret: %q", rpcErr.Message)
	}

	// 11. Inspect audit.jsonl: credentials MUST NEVER appear in plaintext, and redacted ok/failed/rejected records exist.
	auditRaw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit.jsonl: %v", err)
	}
	auditText := string(auditRaw)
	for _, secret := range []string{initialSecret, rotatedSecret, leakedCandidateSecret} {
		if strings.Contains(auditText, secret) {
			t.Fatalf("audit.jsonl leaked plaintext proxy secret %q:\n%s", secret, auditText)
		}
	}
	var sawRedactedOK, sawFailed, sawReadOnly, sawReplay bool
	sc := bufio.NewScanner(bytes.NewReader(auditRaw))
	for sc.Scan() {
		var rec map[string]any
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("corrupt audit JSONL: %v", err)
		}
		if rec["action"] != protocol.ActionSetMachineNetworkConfig {
			continue
		}
		status, _ := rec["status"].(string)
		detail, _ := rec["detail"].(string)
		switch status {
		case "ok":
			if strings.Contains(detail, "socks5://bob:***@127.0.0.1:1080") {
				sawRedactedOK = true
			}
		case "failed":
			sawFailed = true
		case "rejected":
			if detail == "machine_readonly" {
				sawReadOnly = true
			}
			if detail == "replay_nonce" {
				sawReplay = true
			}
		}
	}
	if !sawRedactedOK || !sawFailed || !sawReadOnly || !sawReplay {
		t.Fatalf("missing expected network config audit entries: redactedOK=%v failed=%v readonly=%v replay=%v\n%s",
			sawRedactedOK, sawFailed, sawReadOnly, sawReplay, auditText)
	}
}
