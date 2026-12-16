package client

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/taskhub"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func signTestEnvelope(t *testing.T, priv ed25519.PrivateKey, machineID, action string, payload any) json.RawMessage {
	t.Helper()
	return signTestEnvelopeWithNonce(t, priv, machineID, action, "nonce-"+action, payload)
}

func signTestEnvelopeWithNonce(t *testing.T, priv ed25519.PrivateKey, machineID, action, nonce string, payload any) json.RawMessage {
	t.Helper()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	env := protocol.SignedWriteEnvelope{
		ReqID:     "req-" + nonce,
		MachineID: machineID,
		Action:    action,
		IssuedAt:  time.Now().Unix(),
		Nonce:     nonce,
		Payload:   rawPayload,
	}
	canon, err := protocol.CanonicalWriteBytes(env)
	if err != nil {
		t.Fatal(err)
	}
	env.OwnerSig = crypto.SignBytes(priv, canon)
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTunnelDispatchTaskHubSignedAndReadRPCs(t *testing.T) {
	ctx := context.Background()
	ownerPub, ownerPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, machinePriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	globalDir := t.TempDir()
	cfg := &config.Config{
		MachineID:    "m-taskhub",
		MachineName:  "task-box",
		OwnerPubKey:  base64.StdEncoding.EncodeToString(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{globalDir},
		EnabledCLIs:  []string{"agy"},
	}
	g, err := guard.New(cfg, filepath.Join(globalDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := taskhub.OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	th := taskhub.NewManager(cfg, g, st, nil, taskhub.ManagerOptions{GlobalDir: globalDir})
	tc := NewTunnelClient(cfg, machinePriv, g, nil, nil, files.NewService(g, nil), nil)
	tc.SetTaskHub(th)

	// 1. Unsigned init_bot_pack must fail with ERR_INVALID_SIGNATURE / ERR_BAD_REQUEST.
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionInitBotPack, json.RawMessage(`{"pack":"solo"}`)); rpcErr == nil {
		t.Fatalf("expected unsigned init_bot_pack to be rejected by ControlGuard")
	}

	// 2. Properly signed init_bot_pack succeeds.
	initEnv := signTestEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionInitBotPack, protocol.InitBotPackRequest{
		Pack:      "solo",
		AutoTrust: true,
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionInitBotPack, initEnv); rpcErr != nil {
		t.Fatalf("signed init_bot_pack failed: %v", rpcErr)
	}

	// 3. Unsigned read list_bots succeeds and returns the initialized solo-bot.
	botsAny, rpcErr := tc.dispatch(ctx, protocol.ActionListBots, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("list_bots failed: %v", rpcErr)
	}
	botsResp := botsAny.(*protocol.ListBotsResponse)
	if len(botsResp.Bots) != 1 || botsResp.Bots[0].ID != "solo-bot" {
		t.Fatalf("unexpected bots response: %+v", botsResp.Bots)
	}

	// 4. Signed create_task -> list_tasks -> get_task_detail -> metrics.
	createEnv := signTestEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionCreateTask, protocol.CreateTaskRequest{
		Type:  "general.task",
		Title: "Summarize release notes",
	})
	createdAny, rpcErr := tc.dispatch(ctx, protocol.ActionCreateTask, createEnv)
	if rpcErr != nil {
		t.Fatalf("signed create_task failed: %v", rpcErr)
	}
	createdTask := createdAny.(*taskhub.Task)

	tasksAny, rpcErr := tc.dispatch(ctx, protocol.ActionListTasks, json.RawMessage(`{"scope":"global"}`))
	if rpcErr != nil {
		t.Fatalf("list_tasks failed: %v", rpcErr)
	}
	if len(tasksAny.(*protocol.ListTasksResponse).Tasks) != 1 {
		t.Fatalf("expected 1 task")
	}

	detailReq, _ := json.Marshal(protocol.GetTaskDetailRequest{TaskID: createdTask.ID})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionGetTaskDetail, detailReq); rpcErr != nil {
		t.Fatalf("get_task_detail failed: %v", rpcErr)
	}
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionGetTaskMetrics, json.RawMessage(`{}`)); rpcErr != nil {
		t.Fatalf("get_task_metrics failed: %v", rpcErr)
	}

	// 5. Unsigned resume_task must be rejected; signed resume_task passes ControlGuard and reaches taskhub.
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionResumeTask, json.RawMessage(`{"task_id":"`+createdTask.ID+`"}`)); rpcErr == nil {
		t.Fatalf("expected unsigned resume_task to be rejected by ControlGuard")
	}
	resumeEnv := signTestEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionResumeTask, protocol.ResumeTaskRequest{
		TaskID: createdTask.ID,
		Note:   "continue",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionResumeTask, resumeEnv); rpcErr == nil || rpcErr.Code == protocol.ErrInvalidSignature || rpcErr.Code == protocol.ErrUnauthorized {
		t.Fatalf("expected signed resume_task to pass ControlGuard (and fail in taskhub due to nil runtime/no prior session), got %+v", rpcErr)
	}

	// 6. Unsigned read actions for BotSchema and TaskGroups succeed.
	schemaAny, rpcErr := tc.dispatch(ctx, protocol.ActionGetBotSchema, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("get_bot_schema failed: %v", rpcErr)
	}
	schemaResp, ok := schemaAny.(protocol.BotSchemaResponse)
	if !ok || len(schemaResp.WorkspaceModes) != 6 || len(schemaResp.CLIPermissions) != 4 {
		t.Fatalf("unexpected get_bot_schema response: %#v", schemaAny)
	}

	// 7. All 5 TaskGroup write actions MUST reject unsigned requests via ControlGuard.
	for _, act := range []string{
		protocol.ActionCreateTaskGroup,
		protocol.ActionApproveTaskGroup,
		protocol.ActionUpdateTaskGroup,
		protocol.ActionCancelTaskGroup,
		protocol.ActionArchiveTaskGroup,
	} {
		if _, rpcErr := tc.dispatch(ctx, act, json.RawMessage(`{"title":"unsigned","task_group_id":"tg-x","decision":"approve"}`)); rpcErr == nil {
			t.Fatalf("expected unsigned %s to be rejected by ControlGuard", act)
		}
	}

	// 8. Properly signed TaskGroup write lifecycle + read RPCs succeed end-to-end.
	createTGEnv := signTestEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionCreateTaskGroup, protocol.CreateTaskGroupRequest{
		Title: "Signed RPC Group",
		Draft: true,
		Context: map[string]any{
			"goal": "rpc verification",
		},
	})
	tgAny, rpcErr := tc.dispatch(ctx, protocol.ActionCreateTaskGroup, createTGEnv)
	if rpcErr != nil {
		t.Fatalf("signed create_task_group failed: %v", rpcErr)
	}
	tgSummary := tgAny.(*protocol.TaskGroupSummary)
	if tgSummary.Status != taskhub.TaskGroupStatusDraft {
		t.Fatalf("expected draft status, got %s", tgSummary.Status)
	}

	// Add a task to the draft group (with unique nonce via create_task).
	addTaskPayload, _ := json.Marshal(protocol.CreateTaskRequest{
		Type:        "general.task",
		Title:       "Grouped RPC Task",
		TaskGroupID: tgSummary.ID,
	})
	addTaskEnvObj := protocol.SignedWriteEnvelope{
		ReqID:     "req-create-task-in-group",
		MachineID: cfg.MachineID,
		Action:    protocol.ActionCreateTask,
		IssuedAt:  time.Now().Unix(),
		Nonce:     "nonce-create-task-in-group",
		Payload:   addTaskPayload,
	}
	canonAdd, _ := protocol.CanonicalWriteBytes(addTaskEnvObj)
	addTaskEnvObj.OwnerSig = crypto.SignBytes(ownerPriv, canonAdd)
	addTaskRaw, _ := json.Marshal(addTaskEnvObj)
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionCreateTask, addTaskRaw); rpcErr != nil {
		t.Fatalf("signed create_task in group failed: %v", rpcErr)
	}

	approveTGEnv := signTestEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionApproveTaskGroup, protocol.ApproveTaskGroupRequest{
		TaskGroupID: tgSummary.ID,
		Decision:    "approve",
		BotLimits:   map[string]int{"solo-bot": 1},
	})
	approvedAny, rpcErr := tc.dispatch(ctx, protocol.ActionApproveTaskGroup, approveTGEnv)
	if rpcErr != nil {
		t.Fatalf("signed approve_task_group failed: %v", rpcErr)
	}
	if approvedAny.(*protocol.TaskGroupSummary).Status != taskhub.TaskGroupStatusActive {
		t.Fatalf("expected active after approve_task_group, got %+v", approvedAny)
	}

	updateTGEnv := signTestEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionUpdateTaskGroup, protocol.UpdateTaskGroupRequest{
		TaskGroupID: tgSummary.ID,
		Status:      taskhub.TaskGroupStatusPaused,
		Title:       "Signed RPC Group Updated",
	})
	updatedAny, rpcErr := tc.dispatch(ctx, protocol.ActionUpdateTaskGroup, updateTGEnv)
	if rpcErr != nil {
		t.Fatalf("signed update_task_group failed: %v", rpcErr)
	}
	if updatedAny.(*protocol.TaskGroupSummary).Status != taskhub.TaskGroupStatusPaused {
		t.Fatalf("expected paused after update_task_group, got %+v", updatedAny)
	}

	// Read list_task_groups and get_task_group_detail.
	listTGAny, rpcErr := tc.dispatch(ctx, protocol.ActionListTaskGroups, json.RawMessage(`{"scope":"global"}`))
	if rpcErr != nil {
		t.Fatalf("list_task_groups failed: %v", rpcErr)
	}
	if len(listTGAny.(*protocol.ListTaskGroupsResponse).Groups) != 1 {
		t.Fatalf("expected 1 task group in list_task_groups, got %+v", listTGAny)
	}

	detailTGReq, _ := json.Marshal(protocol.GetTaskGroupDetailRequest{TaskGroupID: tgSummary.ID})
	detailTGAny, rpcErr := tc.dispatch(ctx, protocol.ActionGetTaskGroupDetail, detailTGReq)
	if rpcErr != nil {
		t.Fatalf("get_task_group_detail failed: %v", rpcErr)
	}
	detailTG := detailTGAny.(*protocol.TaskGroupDetailResponse)
	if len(detailTG.Tasks) != 1 || detailTG.Tasks[0].WaitingReason != "waiting_group_paused" {
		t.Fatalf("expected 1 task with waiting_group_paused in detail, got %+v", detailTG.Tasks)
	}
	groupedTaskID := detailTG.Tasks[0].ID

	// Archiving while the paused group still has a non-terminal (ready) task must fail with ErrSessionBusy.
	busyArchiveEnv := signTestEnvelopeWithNonce(t, ownerPriv, cfg.MachineID, protocol.ActionArchiveTaskGroup, "nonce-archive-busy", protocol.ArchiveTaskGroupRequest{
		TaskGroupID: tgSummary.ID,
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionArchiveTaskGroup, busyArchiveEnv); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
		t.Fatalf("expected ErrSessionBusy archiving group with ready task, got %v", rpcErr)
	}

	cancelTGEnv := signTestEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionCancelTaskGroup, protocol.CancelTaskGroupRequest{
		TaskGroupID: tgSummary.ID,
		Reason:      "cleanup test",
	})
	cancelledAny, rpcErr := tc.dispatch(ctx, protocol.ActionCancelTaskGroup, cancelTGEnv)
	if rpcErr != nil {
		t.Fatalf("signed cancel_task_group failed: %v", rpcErr)
	}
	if cancelledAny.(*protocol.TaskGroupSummary).Counts.Cancelled != 1 {
		t.Fatalf("expected 1 cancelled task after cancel_task_group, got %+v", cancelledAny)
	}

	archiveTGEnv := signTestEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionArchiveTaskGroup, protocol.ArchiveTaskGroupRequest{
		TaskGroupID: tgSummary.ID,
	})
	archivedAny, rpcErr := tc.dispatch(ctx, protocol.ActionArchiveTaskGroup, archiveTGEnv)
	if rpcErr != nil {
		t.Fatalf("signed archive_task_group failed: %v", rpcErr)
	}
	if archivedAny.(*protocol.TaskGroupSummary).Status != taskhub.TaskGroupStatusArchived {
		t.Fatalf("expected archived after archive_task_group, got %+v", archivedAny)
	}

	// Default list_tasks must omit cascade-archived group members; include_archived=true must still return them.
	listDefaultAny, rpcErr := tc.dispatch(ctx, protocol.ActionListTasks, json.RawMessage(`{"scope":"global"}`))
	if rpcErr != nil {
		t.Fatalf("list_tasks (default) failed: %v", rpcErr)
	}
	for _, tk := range listDefaultAny.(*protocol.ListTasksResponse).Tasks {
		if tk.ID == groupedTaskID || tk.TaskGroupID == tgSummary.ID {
			t.Fatalf("archived group task %s should not appear in default list_tasks", tk.ID)
		}
	}
	listArchivedAny, rpcErr := tc.dispatch(ctx, protocol.ActionListTasks, json.RawMessage(`{"scope":"global","include_archived":true}`))
	if rpcErr != nil {
		t.Fatalf("list_tasks (include_archived=true) failed: %v", rpcErr)
	}
	foundArchived := false
	for _, tk := range listArchivedAny.(*protocol.ListTasksResponse).Tasks {
		if tk.ID == groupedTaskID {
			if !tk.Archived {
				t.Fatalf("expected archived group task %s to have archived=true", tk.ID)
			}
			foundArchived = true
		}
	}
	if !foundArchived {
		t.Fatalf("expected archived group task %s in list_tasks(include_archived=true)", groupedTaskID)
	}
}

func TestActionListSessionsIncludesTasksNeedsYouWhenTaskHubWired(t *testing.T) {
	ctx := context.Background()
	ownerPub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, machinePriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	globalDir := t.TempDir()
	cfg := &config.Config{
		MachineID:    "m-list-ny",
		MachineName:  "ny-box",
		OwnerPubKey:  base64.StdEncoding.EncodeToString(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{globalDir},
		EnabledCLIs:  []string{"agy"},
	}
	g, err := guard.New(cfg, filepath.Join(globalDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := taskhub.OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 1. Without TaskHub wired, tasks_needs_you is omitted (both sp==nil and sp!=nil).
	tc := NewTunnelClient(cfg, machinePriv, g, nil, nil, files.NewService(g, nil), nil)
	resNoTH, rpcErr := tc.dispatch(ctx, protocol.ActionListSessions, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("list_sessions without taskhub failed: %v", rpcErr)
	}
	mNoTH := resNoTH.(map[string]any)
	if _, exists := mNoTH["tasks_needs_you"]; exists {
		t.Fatalf("expected tasks_needs_you omitted when taskhub is nil, got %+v", mNoTH)
	}

	// 2. With TaskHub wired (sp==nil), tasks_needs_you is included (0 initially).
	th := taskhub.NewManager(cfg, g, st, nil, taskhub.ManagerOptions{GlobalDir: globalDir})
	tc.SetTaskHub(th)

	resZero, rpcErr := tc.dispatch(ctx, protocol.ActionListSessions, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("list_sessions with empty taskhub failed: %v", rpcErr)
	}
	mZero := resZero.(map[string]any)
	if got, ok := mZero["tasks_needs_you"].(int); !ok || got != 0 {
		t.Fatalf("expected tasks_needs_you=0 when taskhub wired, got %#v", mZero["tasks_needs_you"])
	}

	// 3. Add 1 open ask on an active task + 1 pending_approval task group -> tasks_needs_you=2.
	tsk, err := st.CreateTask(ctx, taskhub.Task{
		Type:   "general.task",
		Title:  "Needs human input",
		Status: taskhub.TaskStatusNeedsYou,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAsk(ctx, taskhub.TaskAsk{
		TaskID: tsk.ID,
		Kind:   taskhub.AskKindBotQuestion,
		Prompt: "Approve?",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateTaskGroup(ctx, taskhub.TaskGroup{
		Title:  "Pending group",
		Status: taskhub.TaskGroupStatusPendingApproval,
	}); err != nil {
		t.Fatal(err)
	}

	// Test sp==nil path
	resTwoNoSP, rpcErr := tc.dispatch(ctx, protocol.ActionListSessions, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("list_sessions (sp==nil) failed: %v", rpcErr)
	}
	if got, ok := resTwoNoSP.(map[string]any)["tasks_needs_you"].(int); !ok || got != 2 {
		t.Fatalf("expected tasks_needs_you=2 (sp==nil), got %#v", resTwoNoSP.(map[string]any)["tasks_needs_you"])
	}

	// Test sp!=nil path
	tc.SetSessionProvider(&mockSessionProvider{})
	resTwoWithSP, rpcErr := tc.dispatch(ctx, protocol.ActionListSessions, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("list_sessions (sp!=nil) failed: %v", rpcErr)
	}
	if got, ok := resTwoWithSP.(map[string]any)["tasks_needs_you"].(int); !ok || got != 2 {
		t.Fatalf("expected tasks_needs_you=2 (sp!=nil), got %#v", resTwoWithSP.(map[string]any)["tasks_needs_you"])
	}

	// Verify tasks_needs_you is omitted again when taskhub is nil with sp!=nil
	tc.SetTaskHub(nil)
	resNoTHWithSP, rpcErr := tc.dispatch(ctx, protocol.ActionListSessions, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("list_sessions (sp!=nil, th==nil) failed: %v", rpcErr)
	}
	if _, exists := resNoTHWithSP.(map[string]any)["tasks_needs_you"]; exists {
		t.Fatalf("expected tasks_needs_you omitted when taskhub is nil (sp!=nil), got %+v", resNoTHWithSP)
	}
}
