package client

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/cory/actrls/internal/agent/config"
	"github.com/cory/actrls/internal/agent/files"
	"github.com/cory/actrls/internal/agent/guard"
	"github.com/cory/actrls/internal/agent/taskhub"
	"github.com/cory/actrls/internal/crypto"
	"github.com/cory/actrls/internal/protocol"
)

func signTestEnvelope(t *testing.T, priv ed25519.PrivateKey, machineID, action string, payload any) json.RawMessage {
	t.Helper()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	env := protocol.SignedWriteEnvelope{
		ReqID:     "req-" + action,
		MachineID: machineID,
		Action:    action,
		IssuedAt:  time.Now().Unix(),
		Nonce:     "nonce-" + action,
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
}
