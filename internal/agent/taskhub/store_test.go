package taskhub

import (
	"context"
	"database/sql"
	"errors"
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

func TestStoreChainAwareDependenciesAndArchiveProtection(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	// Wave 1: dev1 -> (superseded staged rev1Old from retry) + (rev1 -> merge1 -> finish1)
	dev1, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Wave 1 feature",
		ProjectRoot: "/repo/dag",
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a superseded staged child from attempt 1 retry.
	rev1Old, err := st.CreateTask(ctx, Task{
		RootID:      dev1.RootID,
		ParentID:    dev1.ID,
		HopCount:    1,
		Type:        "code.review",
		Title:       "Stale staged review from attempt 1",
		ProjectRoot: "/repo/dag",
		Status:      TaskStatusStaged,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CancelStagedChildren(ctx, dev1.ID); err != nil {
		t.Fatal(err)
	}
	gotOld, _ := st.GetTask(ctx, rev1Old.ID)
	if !gotOld.Superseded || gotOld.Status != TaskStatusCancelled {
		t.Fatalf("expected superseded cancelled staged child, got %+v", gotOld)
	}

	// Active downstream chain under dev1: rev1 -> merge1 -> finish1.
	rev1, err := st.CreateTask(ctx, Task{
		RootID:      dev1.RootID,
		ParentID:    dev1.ID,
		HopCount:    1,
		Type:        "code.review",
		Title:       "Review Wave 1",
		ProjectRoot: "/repo/dag",
		Status:      TaskStatusReady,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wave 2 depends on Wave 1 CHAIN (not just dev1 task completion!).
	wave2, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Wave 2 feature",
		ProjectRoot: "/repo/dag",
		DependsOn:   []string{dev1.ID},
		DependsMode: DependsModeChain,
		Status:      TaskStatusReady,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Even though dev1 is completed, rev1 is still ready -> wave2 MUST remain blocked.
	claimed, _, err := st.ClaimNextReady(ctx, "/repo/dag", false, "dev-bot", "grp", []string{"dev.code"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if claimed != nil {
		t.Fatalf("expected wave2 blocked while rev1 is still ready, got %+v", claimed)
	}

	// Complete rev1 and emit merge1 (staged -> ready) -> wave2 still blocked!
	_ = st.UpdateTaskStatus(ctx, rev1.ID, TaskStatusCompleted)
	merge1, err := st.CreateTask(ctx, Task{
		RootID:      dev1.RootID,
		ParentID:    rev1.ID,
		HopCount:    2,
		Type:        "pr.merge",
		Title:       "Merge Wave 1",
		ProjectRoot: "/repo/dag",
		Status:      TaskStatusRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	if c, _, _ := st.ClaimNextReady(ctx, "/repo/dag", false, "dev-bot", "grp", []string{"dev.code"}, 3); c != nil {
		t.Fatalf("expected wave2 blocked while merge1 is running, got %+v", c)
	}

	// If merge1 FAILS -> wave2 MUST stay blocked (even though entire subtree is terminal!).
	_ = st.UpdateTaskStatus(ctx, merge1.ID, TaskStatusFailed)
	if c, _, _ := st.ClaimNextReady(ctx, "/repo/dag", false, "dev-bot", "grp", []string{"dev.code"}, 3); c != nil {
		t.Fatalf("expected wave2 blocked when merge1 failed, got %+v", c)
	}

	// Also verify ArchiveTasks(purgeArchived: true) protects the failed descendant merge1 from being purged!
	_, purged, err := st.ArchiveTasks(ctx, "/repo/dag", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if purged != 0 {
		t.Fatalf("expected 0 purged while wave2 holds chain dependency on dev1 subtree, got purged=%d", purged)
	}
	if _, err := st.GetTask(ctx, merge1.ID); err != nil {
		t.Fatalf("expected merge1 preserved by chain archive protection: %v", err)
	}

	// If merge1 is Owner-cancelled (superseded=0) -> wave2 MUST stay blocked!
	_ = st.UpdateTaskStatus(ctx, merge1.ID, TaskStatusCancelled)
	if c, _, _ := st.ClaimNextReady(ctx, "/repo/dag", false, "dev-bot", "grp", []string{"dev.code"}, 3); c != nil {
		t.Fatalf("expected wave2 blocked when non-superseded merge1 was cancelled, got %+v", c)
	}

	// Now merge1 completes and emits finish1 (completed) -> superseded rev1Old must NOT block wave2!
	_ = st.UpdateTaskStatus(ctx, merge1.ID, TaskStatusCompleted)
	if _, err := st.CreateTask(ctx, Task{
		RootID:      dev1.RootID,
		ParentID:    merge1.ID,
		HopCount:    3,
		Type:        DefaultTaskTypeFinish,
		Title:       "Wave 1 merged",
		ProjectRoot: "/repo/dag",
		Status:      TaskStatusCompleted,
	}); err != nil {
		t.Fatal(err)
	}

	claimed2, _, err := st.ClaimNextReady(ctx, "/repo/dag", false, "dev-bot", "grp", []string{"dev.code"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if claimed2 == nil || claimed2.ID != wave2.ID {
		t.Fatalf("expected wave2 unlocked once full Wave 1 chain completed (ignoring superseded staged child), got %+v", claimed2)
	}
}

func TestStoreQueueTaskForResumeAndIdempotentMigration(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy-tasks.db")

	// 1. Seed a legacy tasks table missing the new resume_note column to verify idempotent migration.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	_, err = rawDB.Exec(`
		CREATE TABLE tasks (
			id TEXT PRIMARY KEY,
			root_id TEXT NOT NULL,
			parent_id TEXT NOT NULL DEFAULT '',
			hop_count INTEGER NOT NULL DEFAULT 0,
			type TEXT NOT NULL,
			title TEXT NOT NULL,
			project_root TEXT NOT NULL DEFAULT '',
			group_id TEXT NOT NULL DEFAULT '',
			target_bot_id TEXT NOT NULL DEFAULT '',
			assigned_bot_id TEXT NOT NULL DEFAULT '',
			assigned_cli TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			fields_json TEXT NOT NULL DEFAULT '{}',
			body_md TEXT NOT NULL DEFAULT '',
			permission_grant_json TEXT NOT NULL DEFAULT '',
			runtime_override_json TEXT NOT NULL DEFAULT '',
			depends_on_json TEXT NOT NULL DEFAULT '[]',
			depends_mode TEXT NOT NULL DEFAULT 'task',
			next_attempt_mode TEXT NOT NULL DEFAULT '',
			superseded INTEGER NOT NULL DEFAULT 0,
			result_summary TEXT NOT NULL DEFAULT '',
			deliverables_json TEXT NOT NULL DEFAULT '{}',
			active_run_id TEXT NOT NULL DEFAULT '',
			active_session_id TEXT NOT NULL DEFAULT '',
			branch_name TEXT NOT NULL DEFAULT '',
			created_by TEXT NOT NULL DEFAULT 'owner',
			archived INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);
		INSERT INTO tasks (id, root_id, type, title, project_root, status, created_at, updated_at)
		VALUES ('tsk-legacy', 'tsk-legacy', 'pr.merge', 'Legacy merge task', '/repo/m', 'failed', 1000, 1000);
	`)
	_ = rawDB.Close()
	if err != nil {
		t.Fatalf("seed legacy db: %v", err)
	}

	// OpenStore twice to verify migration succeeds and is idempotent.
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore 1: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close 1: %v", err)
	}
	st, err = OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore 2: %v", err)
	}
	defer st.Close()

	// Seed a staged child and open ask on the legacy task to verify QueueTaskForResume cleans them up.
	stagedChild, err := st.CreateTask(ctx, Task{
		RootID:      "tsk-legacy",
		ParentID:    "tsk-legacy",
		HopCount:    1,
		Type:        "finish",
		Title:       "Staged finish",
		ProjectRoot: "/repo/m",
		Status:      TaskStatusStaged,
	})
	if err != nil {
		t.Fatal(err)
	}
	openAsk, err := st.CreateAsk(ctx, TaskAsk{
		TaskID: "tsk-legacy",
		Kind:   AskKindBotQuestion,
		Prompt: "Need merge decision",
	})
	if err != nil {
		t.Fatal(err)
	}

	queued, err := st.QueueTaskForResume(ctx, "tsk-legacy", "merge-bot", "  rebase onto dev first  ")
	if err != nil {
		t.Fatalf("QueueTaskForResume: %v", err)
	}
	if queued.Status != TaskStatusReady ||
		queued.NextAttemptMode != RetryStrategyResume ||
		queued.ResumeNote != "rebase onto dev first" ||
		queued.TargetBotID != "merge-bot" ||
		queued.AssignedBotID != "merge-bot" {
		t.Fatalf("unexpected queued resume task: %+v", queued)
	}

	// Staged child must be superseded+cancelled, open ask must be expired.
	gotChild, err := st.GetTask(ctx, stagedChild.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotChild.Status != TaskStatusCancelled || !gotChild.Superseded {
		t.Fatalf("expected staged child superseded+cancelled, got %+v", gotChild)
	}
	gotAsk, err := st.GetAsk(ctx, openAsk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotAsk.Status != AskStatusExpired {
		t.Fatalf("expected open ask expired, got %+v", gotAsk)
	}

	// Double-queueing an already-ready task must return ErrConflict.
	if _, err := st.QueueTaskForResume(ctx, "tsk-legacy", "merge-bot", "duplicate"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict when queueing already-ready task, got %v", err)
	}

	// ClaimNextReady returns preserved NextAttemptMode + ResumeNote and clears both in SQLite.
	claimed, run, err := st.ClaimNextReady(ctx, "/repo/m", false, "merge-bot", "grp", []string{"pr.merge"}, 1)
	if err != nil {
		t.Fatalf("ClaimNextReady: %v", err)
	}
	if claimed == nil || run == nil {
		t.Fatalf("expected task to be claimed")
	}
	if claimed.NextAttemptMode != RetryStrategyResume || claimed.ResumeNote != "rebase onto dev first" {
		t.Fatalf("expected claimed task to retain resume metadata, got mode=%q note=%q", claimed.NextAttemptMode, claimed.ResumeNote)
	}
	persisted, err := st.GetTask(ctx, "tsk-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if persisted.NextAttemptMode != "" || persisted.ResumeNote != "" {
		t.Fatalf("expected DB next_attempt_mode and resume_note cleared after claim, got mode=%q note=%q", persisted.NextAttemptMode, persisted.ResumeNote)
	}

	// QueueTaskForResume on a running task must return ErrConflict.
	if _, err := st.QueueTaskForResume(ctx, "tsk-legacy", "merge-bot", "while running"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict when queueing running task, got %v", err)
	}

	// QueueTaskForRetry must clear any pending resume_note.
	_ = st.FinishRun(ctx, run.ID, RunStatusFailed, "boom")
	_ = st.UpdateTaskStatus(ctx, "tsk-legacy", TaskStatusFailed)
	if _, err := st.QueueTaskForResume(ctx, "tsk-legacy", "merge-bot", "stale note"); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.QueueTaskForRetry(ctx, "tsk-legacy", "", RetryStrategyFresh); err != nil || !ok {
		t.Fatalf("QueueTaskForRetry: ok=%v err=%v", ok, err)
	}
	afterRetry, err := st.GetTask(ctx, "tsk-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if afterRetry.NextAttemptMode != RetryStrategyFresh || afterRetry.ResumeNote != "" {
		t.Fatalf("expected QueueTaskForRetry to clear resume_note, got mode=%q note=%q", afterRetry.NextAttemptMode, afterRetry.ResumeNote)
	}
}
