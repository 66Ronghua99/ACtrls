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

	"github.com/66Ronghua99/Hydra/internal/protocol"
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

func TestUDSBotSchemaAndTaskGroupDraftFlow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	repo := initTempGitRepo(t)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, cfg.EnabledCLIs); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(cfg, g, st, nil, ManagerOptions{GlobalDir: globalDir})
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}

	ctrlSrv := NewUDSServer(filepath.Join(t.TempDir(), "control.sock"), mgr)
	h := ctrlSrv.Handler()

	// 1. GET /v1/bots/schema returns full schema.
	recSchema := httptest.NewRecorder()
	h.ServeHTTP(recSchema, httptest.NewRequest(http.MethodGet, "http://unix/v1/bots/schema", nil))
	if recSchema.Code != http.StatusOK {
		t.Fatalf("expected 200 on /v1/bots/schema, got %d: %s", recSchema.Code, recSchema.Body.String())
	}
	var schema protocol.BotSchemaResponse
	if err := json.Unmarshal(recSchema.Body.Bytes(), &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.WorkspaceModes) != 6 || len(schema.CLIPermissions) != 3 || len(schema.StarterPacks) != 5 {
		t.Fatalf("unexpected bot schema: %+v", schema)
	}

	// 2. POST /v1/task-groups forces draft=true even when caller sends draft=false.
	tgBody, _ := json.Marshal(map[string]any{
		"project_root": repo,
		"title":        "CLI Draft Group",
		"context":      map[string]any{"base_branch": "main"},
		"draft":        false,
	})
	recCreate := httptest.NewRecorder()
	h.ServeHTTP(recCreate, httptest.NewRequest(http.MethodPost, "http://unix/v1/task-groups", bytes.NewReader(tgBody)))
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("expected 201 on POST /v1/task-groups, got %d: %s", recCreate.Code, recCreate.Body.String())
	}
	var createdTG protocol.TaskGroupSummary
	if err := json.Unmarshal(recCreate.Body.Bytes(), &createdTG); err != nil {
		t.Fatal(err)
	}
	if createdTG.Status != TaskGroupStatusDraft || createdTG.CreatedBy != "local-cli" {
		t.Fatalf("expected draft group created by local-cli, got %+v", createdTG)
	}

	// 3. Add a staged task to the draft group via POST /v1/tasks.
	taskBody, _ := json.Marshal(map[string]any{
		"type":          "dev.code",
		"title":         "Task inside draft group",
		"project_root":  repo,
		"task_group_id": createdTG.ID,
		"fields":        map[string]any{"acceptance": []string{"ok"}},
	})
	recTask := httptest.NewRecorder()
	h.ServeHTTP(recTask, httptest.NewRequest(http.MethodPost, "http://unix/v1/tasks", bytes.NewReader(taskBody)))
	if recTask.Code != http.StatusCreated {
		t.Fatalf("expected 201 on POST /v1/tasks, got %d: %s", recTask.Code, recTask.Body.String())
	}
	var createdTask Task
	if err := json.Unmarshal(recTask.Body.Bytes(), &createdTask); err != nil {
		t.Fatal(err)
	}
	if createdTask.Status != TaskStatusStaged || createdTask.TaskGroupID != createdTG.ID {
		t.Fatalf("expected staged task bound to %s, got %+v", createdTG.ID, createdTask)
	}

	// 4. GET /v1/tasks?task_group_id=... filters by task_group_id.
	recTasks := httptest.NewRecorder()
	h.ServeHTTP(recTasks, httptest.NewRequest(http.MethodGet, "http://unix/v1/tasks?task_group_id="+createdTG.ID, nil))
	if recTasks.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET /v1/tasks?task_group_id, got %d", recTasks.Code)
	}
	var tasksResp protocol.ListTasksResponse
	if err := json.Unmarshal(recTasks.Body.Bytes(), &tasksResp); err != nil {
		t.Fatal(err)
	}
	if len(tasksResp.Tasks) != 1 || tasksResp.Tasks[0].TaskGroupID != createdTG.ID {
		t.Fatalf("unexpected filtered tasks: %+v", tasksResp.Tasks)
	}

	// 5. POST /v1/task-groups/<id>/submit transitions write-capable group to pending_approval.
	recSub := httptest.NewRecorder()
	h.ServeHTTP(recSub, httptest.NewRequest(http.MethodPost, "http://unix/v1/task-groups/"+createdTG.ID+"/submit", nil))
	if recSub.Code != http.StatusOK {
		t.Fatalf("expected 200 on submit, got %d: %s", recSub.Code, recSub.Body.String())
	}
	var subTG protocol.TaskGroupSummary
	if err := json.Unmarshal(recSub.Body.Bytes(), &subTG); err != nil {
		t.Fatal(err)
	}
	if subTG.Status != TaskGroupStatusPendingApproval {
		t.Fatalf("expected pending_approval after submit, got %s", subTG.Status)
	}

	// 6. GET /v1/task-groups and GET /v1/task-groups/<id> return list & detail.
	recList := httptest.NewRecorder()
	h.ServeHTTP(recList, httptest.NewRequest(http.MethodGet, "http://unix/v1/task-groups", nil))
	if recList.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET /v1/task-groups, got %d", recList.Code)
	}
	var listResp protocol.ListTaskGroupsResponse
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Groups) != 1 || listResp.Groups[0].ID != createdTG.ID {
		t.Fatalf("unexpected task group list: %+v", listResp.Groups)
	}

	recDet := httptest.NewRecorder()
	h.ServeHTTP(recDet, httptest.NewRequest(http.MethodGet, "http://unix/v1/task-groups/"+createdTG.ID, nil))
	if recDet.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET /v1/task-groups/<id>, got %d", recDet.Code)
	}
	var detResp protocol.TaskGroupDetailResponse
	if err := json.Unmarshal(recDet.Body.Bytes(), &detResp); err != nil {
		t.Fatal(err)
	}
	if detResp.Group.ID != createdTG.ID || len(detResp.Tasks) != 1 {
		t.Fatalf("unexpected task group detail: %+v", detResp)
	}
}
