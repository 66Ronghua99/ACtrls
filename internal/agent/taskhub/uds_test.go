package taskhub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/cory/actrls/internal/protocol"
)

func TestUDSPermissionsAndRunTokenEnforcement(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "actrl-uds-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "c.sock")

	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, cfg.EnabledCLIs); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(cfg, g, st, nil, ManagerOptions{GlobalDir: globalDir, SockPath: sockPath})
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	srv := NewUDSServer(sockPath, mgr)
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("UDSServer.Start: %v", err)
	}
	defer srv.Close()

	// Verify 0600 permissions on bound Unix socket.
	info, err := os.Stat(sockPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 unix socket perms, got %o", info.Mode().Perm())
	}

	h := srv.Handler()

	// 1. Create a task over UDS handler.
	createBody, _ := json.Marshal(map[string]any{
		"type":         "dev.code",
		"title":        "Build CLI",
		"project_root": repo,
		"fields":       map[string]any{"acceptance": []string{"works"}},
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://unix/v1/tasks", bytes.NewReader(createBody))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", rec.Code, rec.Body.String())
	}
	var created Task
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	// 2. Missing token on /v1/run/emit -> 401 Unauthorized.
	recNoTok := httptest.NewRecorder()
	h.ServeHTTP(recNoTok, httptest.NewRequest(http.MethodPost, "http://unix/v1/run/emit", bytes.NewReader([]byte(`{"type":"code.review","title":"rev"}`))))
	if recNoTok.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", recNoTok.Code)
	}

	// 3. Register a live run token scoped only to emitting "code.review".
	rc := &RunTokenContext{
		Token:        "rtk_testtoken",
		RunID:        "run-1",
		TaskID:       created.ID,
		BotID:        "dev-bot",
		ScopeRoot:    repo,
		RootID:       created.RootID,
		HopCount:     0,
		MaxHops:      4,
		CanEmit:      true,
		AllowedEmits: map[string]bool{"code.review": true},
		WorkDir:      repo,
		ProjectRoot:  repo,
		State:        runStateActive,
	}
	mgr.mu.Lock()
	mgr.tokens[rc.Token] = rc
	mgr.runsByID[rc.RunID] = rc
	mgr.mu.Unlock()

	// Emitting forbidden type "pr.merge" -> 403 Forbidden.
	recForbid := httptest.NewRecorder()
	reqForbid := httptest.NewRequest(http.MethodPost, "http://unix/v1/run/emit", bytes.NewReader([]byte(`{"type":"pr.merge","title":"sneaky"}`)))
	reqForbid.Header.Set("Authorization", "Bearer "+rc.Token)
	h.ServeHTTP(recForbid, reqForbid)
	if recForbid.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on disallowed emit type, got %d", recForbid.Code)
	}

	// Emitting allowed type "code.review" -> 201 Created (staged).
	recAllow := httptest.NewRecorder()
	reqAllow := httptest.NewRequest(http.MethodPost, "http://unix/v1/run/emit", bytes.NewReader([]byte(`{"type":"code.review","title":"Review CLI","fields":{"branch":"actrl/dev/1"}}`)))
	reqAllow.Header.Set("Authorization", "Bearer "+rc.Token)
	h.ServeHTTP(recAllow, reqAllow)
	if recAllow.Code != http.StatusCreated {
		t.Fatalf("expected 201 on allowed emit, got %d: %s", recAllow.Code, recAllow.Body.String())
	}
	var child Task
	if err := json.Unmarshal(recAllow.Body.Bytes(), &child); err != nil {
		t.Fatal(err)
	}
	if child.Status != TaskStatusStaged {
		t.Fatalf("expected emitted child status staged, got %s", child.Status)
	}
}
