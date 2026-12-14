package taskhub

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreDependenciesConcurrencyStagedAndRecovery(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	// 1. Create parent task A and dependent task B.
	taskA, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Implement A",
		ProjectRoot: "/repo/a",
		Status:      TaskStatusReady,
	})
	if err != nil {
		t.Fatalf("CreateTask A: %v", err)
	}
	taskB, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Implement B after A",
		ProjectRoot: "/repo/a",
		DependsOn:   []string{taskA.ID},
		Status:      TaskStatusReady,
	})
	if err != nil {
		t.Fatalf("CreateTask B: %v", err)
	}

	// Claim should return A, not B (B's dependency is not completed).
	claimed, runA, err := st.ClaimNextReady(ctx, "/repo/a", false, "dev-bot", "grp-1", []string{"dev.code"}, 1)
	if err != nil {
		t.Fatalf("ClaimNextReady 1: %v", err)
	}
	if claimed == nil || claimed.ID != taskA.ID || runA == nil {
		t.Fatalf("expected task A claimed, got %+v", claimed)
	}

	// Concurrency cap=1 blocks claiming another task while A is running.
	claimed2, _, err := st.ClaimNextReady(ctx, "/repo/a", false, "dev-bot", "grp-1", []string{"dev.code"}, 1)
	if err != nil {
		t.Fatalf("ClaimNextReady 2: %v", err)
	}
	if claimed2 != nil {
		t.Fatalf("expected concurrency cap to block claim, got %+v", claimed2)
	}

	// 2. Append oversized event -> truncated safely <= 4096 bytes.
	ev, err := st.AppendEvent(ctx, TaskEvent{
		TaskID:  taskA.ID,
		RunID:   runA.ID,
		Kind:    "gate",
		Summary: "gate passed",
		Detail:  map[string]any{"output": strings.Repeat("x", 8000)},
	})
	if err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if ev.Detail["truncated"] != true {
		t.Fatalf("expected oversized event detail to be truncated, got %+v", ev.Detail)
	}

	// 3. Stage child task C under A, then promote on A completion.
	childC, err := st.CreateTask(ctx, Task{
		RootID:      taskA.RootID,
		ParentID:    taskA.ID,
		HopCount:    1,
		Type:        "code.review",
		Title:       "Review A",
		ProjectRoot: "/repo/a",
		Status:      TaskStatusStaged,
	})
	if err != nil {
		t.Fatalf("CreateTask C: %v", err)
	}
	if err := st.FinishRun(ctx, runA.ID, RunStatusCompleted, ""); err != nil {
		t.Fatalf("FinishRun: %v", err)
	}
	if err := st.UpdateTaskResult(ctx, taskA.ID, TaskStatusCompleted, "done", map[string]string{"pr": "https://example/pr/1"}); err != nil {
		t.Fatalf("UpdateTaskResult: %v", err)
	}
	promoted, err := st.PromoteStagedChildren(ctx, taskA.ID, nil)
	if err != nil {
		t.Fatalf("PromoteStagedChildren: %v", err)
	}
	if len(promoted) != 1 || promoted[0].ID != childC.ID || promoted[0].Status != TaskStatusReady {
		t.Fatalf("unexpected promoted children: %+v", promoted)
	}

	// Now B's dependency A is completed, so B can be claimed.
	claimedB, runB, err := st.ClaimNextReady(ctx, "/repo/a", false, "dev-bot", "grp-1", []string{"dev.code"}, 1)
	if err != nil {
		t.Fatalf("ClaimNextReady B: %v", err)
	}
	if claimedB == nil || claimedB.ID != taskB.ID {
		t.Fatalf("expected task B claimed after A completed, got %+v", claimedB)
	}

	// Stage child D under B, then simulate crash recovery + cancel staged children.
	childD, err := st.CreateTask(ctx, Task{
		RootID:      taskB.RootID,
		ParentID:    taskB.ID,
		HopCount:    1,
		Type:        "code.review",
		Title:       "Review B",
		ProjectRoot: "/repo/a",
		Status:      TaskStatusStaged,
	})
	if err != nil {
		t.Fatalf("CreateTask D: %v", err)
	}
	stale, err := st.RecoverInterruptedRuns(ctx)
	if err != nil {
		t.Fatalf("RecoverInterruptedRuns: %v", err)
	}
	if len(stale) != 1 || stale[0].ID != runB.ID {
		t.Fatalf("expected run B recovered, got %+v", stale)
	}
	if err := st.CancelStagedChildren(ctx, taskB.ID); err != nil {
		t.Fatalf("CancelStagedChildren: %v", err)
	}
	gotD, err := st.GetTask(ctx, childD.ID)
	if err != nil {
		t.Fatalf("GetTask D: %v", err)
	}
	if gotD.Status != TaskStatusCancelled {
		t.Fatalf("expected staged child D cancelled, got %s", gotD.Status)
	}

	// 4. Metrics & archive check.
	m, err := st.GetMetrics(ctx, "m-1", "/repo/a", 24)
	if err != nil {
		t.Fatalf("GetMetrics: %v", err)
	}
	if m.CompletedTasks != 1 || m.FailedTasks != 1 || m.GateRuns != 1 {
		t.Fatalf("unexpected metrics: %+v", m)
	}
	archived, purged, err := st.ArchiveTasks(ctx, "/repo/a", 0, false)
	if err != nil {
		t.Fatalf("ArchiveTasks: %v", err)
	}
	if archived != 3 || purged != 0 {
		t.Fatalf("expected 3 archived (A completed, B failed, D cancelled), got archived=%d purged=%d", archived, purged)
	}
}
