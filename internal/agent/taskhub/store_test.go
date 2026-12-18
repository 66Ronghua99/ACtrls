package taskhub

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func testBot(id string, accepts []string, maxConc int) BotSpec {
	return BotSpec{
		ID:      id,
		Accepts: accepts,
		Budget:  BotBudgetSpec{MaxConcurrency: maxConc},
	}
}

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

	devBot := testBot("dev-bot", []string{"dev.code"}, 1)

	// Claim should return A, not B (B's dependency is not completed).
	claimed, runA, err := st.ClaimNextReady(ctx, "/repo/a", false, devBot, "grp-1", devBot.Accepts)
	if err != nil {
		t.Fatalf("ClaimNextReady 1: %v", err)
	}
	if claimed == nil || claimed.ID != taskA.ID || runA == nil {
		t.Fatalf("expected task A claimed, got %+v", claimed)
	}

	// Concurrency cap=1 blocks claiming another task while A is running.
	claimed2, _, err := st.ClaimNextReady(ctx, "/repo/a", false, devBot, "grp-1", devBot.Accepts)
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
	claimedB, runB, err := st.ClaimNextReady(ctx, "/repo/a", false, devBot, "grp-1", devBot.Accepts)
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
	// A (completed) has ready child C, and B (failed, depends on A) -> D (cancelled) are all
	// connected to C; ArchiveTasks must NOT archive any part of the chain while C is still ready.
	archivedWhileActive, purgedWhileActive, err := st.ArchiveTasks(ctx, "/repo/a", 0, false)
	if err != nil {
		t.Fatalf("ArchiveTasks (active chain): %v", err)
	}
	if archivedWhileActive != 0 || purgedWhileActive != 0 {
		t.Fatalf("expected 0 archived while linked child C is ready, got archived=%d purged=%d", archivedWhileActive, purgedWhileActive)
	}

	// Once child C completes, the entire connected workflow (A, B, C, D) archives atomically.
	if err := st.UpdateTaskStatus(ctx, childC.ID, TaskStatusCompleted); err != nil {
		t.Fatalf("UpdateTaskStatus C: %v", err)
	}
	archived, purged, err := st.ArchiveTasks(ctx, "/repo/a", 0, false)
	if err != nil {
		t.Fatalf("ArchiveTasks: %v", err)
	}
	if archived != 4 || purged != 0 {
		t.Fatalf("expected 4 archived (A, B, C, D), got archived=%d purged=%d", archived, purged)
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

	dagBot := testBot("dev-bot", []string{"dev.code"}, 3)

	// Even though dev1 is completed, rev1 is still ready -> wave2 MUST remain blocked.
	claimed, _, err := st.ClaimNextReady(ctx, "/repo/dag", false, dagBot, "grp", dagBot.Accepts)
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
	if c, _, _ := st.ClaimNextReady(ctx, "/repo/dag", false, dagBot, "grp", dagBot.Accepts); c != nil {
		t.Fatalf("expected wave2 blocked while merge1 is running, got %+v", c)
	}

	// If merge1 FAILS -> wave2 MUST stay blocked (even though entire subtree is terminal!).
	_ = st.UpdateTaskStatus(ctx, merge1.ID, TaskStatusFailed)
	if c, _, _ := st.ClaimNextReady(ctx, "/repo/dag", false, dagBot, "grp", dagBot.Accepts); c != nil {
		t.Fatalf("expected wave2 blocked when merge1 failed, got %+v", c)
	}

	// Also verify ArchiveTasks(purgeArchived: true) neither archives nor purges dev1/merge1 while wave2 is ready,
	// and even a pre-archived legacy row (rev1Old) in the referenced chain subtree is protected from purge!
	if _, err := st.db.ExecContext(ctx, `UPDATE tasks SET archived = 1 WHERE id = ?`, rev1Old.ID); err != nil {
		t.Fatal(err)
	}
	archived, purged, err := st.ArchiveTasks(ctx, "/repo/dag", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if archived != 0 || purged != 0 {
		t.Fatalf("expected 0 archived and 0 purged while wave2 holds chain dependency on dev1 subtree, got archived=%d purged=%d", archived, purged)
	}
	if _, err := st.GetTask(ctx, merge1.ID); err != nil {
		t.Fatalf("expected merge1 preserved by chain archive protection: %v", err)
	}
	if _, err := st.GetTask(ctx, rev1Old.ID); err != nil {
		t.Fatalf("expected pre-archived rev1Old preserved by chain purge protection: %v", err)
	}

	// If merge1 is Owner-cancelled (superseded=0) -> wave2 MUST stay blocked!
	_ = st.UpdateTaskStatus(ctx, merge1.ID, TaskStatusCancelled)
	if c, _, _ := st.ClaimNextReady(ctx, "/repo/dag", false, dagBot, "grp", dagBot.Accepts); c != nil {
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

	claimed2, _, err := st.ClaimNextReady(ctx, "/repo/dag", false, dagBot, "grp", dagBot.Accepts)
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

	// Verify legacy migration created task_group_id column, task_groups table, and task_run_locks table.
	if tg, err := st.CreateTaskGroup(ctx, TaskGroup{ProjectRoot: "/repo/m", Title: "Migrated Group"}); err != nil || tg.ID == "" {
		t.Fatalf("CreateTaskGroup on migrated DB: %v", err)
	}
	if locks, err := st.ActiveLockCounts(ctx, "/repo/m"); err != nil || len(locks) != 0 {
		t.Fatalf("ActiveLockCounts on migrated DB: %+v err=%v", locks, err)
	}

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
	mergeBot := testBot("merge-bot", []string{"pr.merge"}, 1)
	claimed, run, err := st.ClaimNextReady(ctx, "/repo/m", false, mergeBot, "grp", mergeBot.Accepts)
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

func TestStoreCrossBotResourceLocksAndNoHeadOfLineStarvation(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	// Bot A uses branch_worktree (implicit git-branch:<target_branch> limit=1).
	devBot := BotSpec{
		ID:        "dev-bot",
		Accepts:   []string{"dev.code"},
		Workspace: BotWorkspaceSpec{Mode: WorkspaceBranchWorktree},
		Budget:    BotBudgetSpec{MaxConcurrency: 4},
	}
	// Bot B uses explicit cross-bot lock on the same git-branch key.
	mergeBot := BotSpec{
		ID:        "merge-bot",
		Accepts:   []string{"pr.merge"},
		Workspace: BotWorkspaceSpec{Mode: WorkspaceReadOnly},
		Budget: BotBudgetSpec{
			MaxConcurrency: 4,
			Locks:          []ResourceLockSpec{{Key: "git-branch:{{fields.target_branch}}", Limit: 1}},
		},
	}

	// 1. Cross-bot serialization on the same branch & parallelization on distinct branches.
	devBusy, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Work on feat/busy",
		ProjectRoot: "/repo/x",
		Status:      TaskStatusReady,
		Fields:      map[string]any{"target_branch": "feat/busy"},
		CreatedAt:   1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	mergeSame, err := st.CreateTask(ctx, Task{
		Type:        "pr.merge",
		Title:       "Merge feat/busy",
		ProjectRoot: "/repo/x",
		Status:      TaskStatusReady,
		Fields:      map[string]any{"target_branch": "feat/busy"},
		CreatedAt:   1001,
	})
	if err != nil {
		t.Fatal(err)
	}
	mergeOther, err := st.CreateTask(ctx, Task{
		Type:        "pr.merge",
		Title:       "Merge feat/other",
		ProjectRoot: "/repo/x",
		Status:      TaskStatusReady,
		Fields:      map[string]any{"target_branch": "feat/other"},
		CreatedAt:   1002,
	})
	if err != nil {
		t.Fatal(err)
	}

	c1, run1, err := st.ClaimNextReady(ctx, "/repo/x", false, devBot, "grp", devBot.Accepts)
	if err != nil || c1 == nil || c1.ID != devBusy.ID {
		t.Fatalf("expected devBusy claimed, got c=%+v err=%v", c1, err)
	}
	counts, err := st.ActiveLockCounts(ctx, "/repo/x")
	if err != nil || counts["git-branch:feat/busy"] != 1 {
		t.Fatalf("expected active lock count 1 for git-branch:feat/busy, got %+v err=%v", counts, err)
	}

	// merge-bot must skip mergeSame (blocked by dev-bot's lock) and claim mergeOther in parallel!
	c2, run2, err := st.ClaimNextReady(ctx, "/repo/x", false, mergeBot, "grp", mergeBot.Accepts)
	if err != nil || c2 == nil || c2.ID != mergeOther.ID {
		t.Fatalf("expected mergeOther claimed in parallel while mergeSame is lock-blocked, got c=%+v err=%v", c2, err)
	}
	// mergeSame is still blocked while run1 is running.
	if c3, _, err := st.ClaimNextReady(ctx, "/repo/x", false, mergeBot, "grp", mergeBot.Accepts); err != nil || c3 != nil {
		t.Fatalf("expected mergeSame blocked while run1 holds lock, got c=%+v err=%v", c3, err)
	}

	// 2. Head-of-line starvation test (>50 queued tasks blocked on feat/busy must NOT starve task #61 on feat/free).
	for i := 0; i < 60; i++ {
		if _, err := st.CreateTask(ctx, Task{
			ID:          fmt.Sprintf("tsk-busy-%03d", i),
			Type:        "dev.code",
			Title:       fmt.Sprintf("Blocked task %d", i),
			ProjectRoot: "/repo/x",
			Status:      TaskStatusReady,
			Fields:      map[string]any{"target_branch": "feat/busy"},
			CreatedAt:   2000 + int64(i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	freeTask, err := st.CreateTask(ctx, Task{
		ID:          "tsk-free-061",
		Type:        "dev.code",
		Title:       "Free branch task after 60 blocked tasks",
		ProjectRoot: "/repo/x",
		Status:      TaskStatusReady,
		Fields:      map[string]any{"target_branch": "feat/free"},
		CreatedAt:   3000,
	})
	if err != nil {
		t.Fatal(err)
	}

	cFree, runFree, err := st.ClaimNextReady(ctx, "/repo/x", false, devBot, "grp", devBot.Accepts)
	if err != nil || cFree == nil || cFree.ID != freeTask.ID {
		t.Fatalf("expected freeTask claimed past 60 blocked tasks, got c=%+v err=%v", cFree, err)
	}

	// Finishing run1 releases git-branch:feat/busy so mergeSame can now be claimed.
	if err := st.FinishRun(ctx, run1.ID, RunStatusCompleted, ""); err != nil {
		t.Fatal(err)
	}
	countsAfter, err := st.ActiveLockCounts(ctx, "/repo/x")
	if err != nil || countsAfter["git-branch:feat/busy"] != 0 || countsAfter["git-branch:feat/free"] != 1 || countsAfter["git-branch:feat/other"] != 1 {
		t.Fatalf("unexpected active lock counts after FinishRun: %+v err=%v", countsAfter, err)
	}
	cMergeSame, _, err := st.ClaimNextReady(ctx, "/repo/x", false, mergeBot, "grp", mergeBot.Accepts)
	if err != nil || cMergeSame == nil || cMergeSame.ID != mergeSame.ID {
		t.Fatalf("expected mergeSame unlocked after run1 finished, got c=%+v err=%v", cMergeSame, err)
	}

	// RecoverInterruptedRuns releases all remaining active locks.
	_ = run2
	_ = runFree
	if _, err := st.RecoverInterruptedRuns(ctx); err != nil {
		t.Fatal(err)
	}
	countsRecovered, err := st.ActiveLockCounts(ctx, "/repo/x")
	if err != nil || len(countsRecovered) != 0 {
		t.Fatalf("expected all locks released after RecoverInterruptedRuns, got %+v err=%v", countsRecovered, err)
	}
}

func TestStoreImplicitDirectLocksMultiLimitAndMissingPlaceholderFailClosed(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	// 1. Two different direct-mode bots serialize on the same project root.
	directA := BotSpec{
		ID:        "direct-a",
		Accepts:   []string{"ops.a"},
		Workspace: BotWorkspaceSpec{Mode: WorkspaceDirect},
		Budget:    BotBudgetSpec{MaxConcurrency: 2},
	}
	directB := BotSpec{
		ID:        "direct-b",
		Accepts:   []string{"ops.b"},
		Workspace: BotWorkspaceSpec{Mode: WorkspaceDirect},
		Budget:    BotBudgetSpec{MaxConcurrency: 2},
	}
	tA, _ := st.CreateTask(ctx, Task{Type: "ops.a", Title: "Direct A", ProjectRoot: "/repo/dir", Status: TaskStatusReady})
	tB, _ := st.CreateTask(ctx, Task{Type: "ops.b", Title: "Direct B", ProjectRoot: "/repo/dir", Status: TaskStatusReady})
	tBOtherProj, _ := st.CreateTask(ctx, Task{Type: "ops.b", Title: "Direct B other", ProjectRoot: "/repo/other", Status: TaskStatusReady})

	cA, runA, err := st.ClaimNextReady(ctx, "/repo/dir", false, directA, "g", directA.Accepts)
	if err != nil || cA == nil || cA.ID != tA.ID {
		t.Fatalf("expected tA claimed, got c=%+v err=%v", cA, err)
	}
	if cB, _, err := st.ClaimNextReady(ctx, "/repo/dir", false, directB, "g", directB.Accepts); err != nil || cB != nil {
		t.Fatalf("expected direct-b blocked by implicit workspace-direct lock, got c=%+v err=%v", cB, err)
	}
	// Different project root runs in parallel.
	if cOther, _, err := st.ClaimNextReady(ctx, "/repo/other", false, directB, "g", directB.Accepts); err != nil || cOther == nil || cOther.ID != tBOtherProj.ID {
		t.Fatalf("expected direct-b on /repo/other to run in parallel, got c=%+v err=%v", cOther, err)
	}
	_ = st.FinishRun(ctx, runA.ID, RunStatusCompleted, "")
	if cB, _, err := st.ClaimNextReady(ctx, "/repo/dir", false, directB, "g", directB.Accepts); err != nil || cB == nil || cB.ID != tB.ID {
		t.Fatalf("expected direct-b unlocked after direct-a finished, got c=%+v err=%v", cB, err)
	}

	// 2. Shared lock with limit=2 allows 2 concurrent runs and blocks the 3rd.
	gpuBot := BotSpec{
		ID:      "gpu-bot",
		Accepts: []string{"ml.train"},
		Budget: BotBudgetSpec{
			MaxConcurrency: 5,
			Locks:          []ResourceLockSpec{{Key: "gpu-pool:{{fields.pool}}", Limit: 2}},
		},
	}
	for i := 0; i < 3; i++ {
		if _, err := st.CreateTask(ctx, Task{
			Type:        "ml.train",
			Title:       fmt.Sprintf("Train %d", i),
			ProjectRoot: "/repo/ml",
			Status:      TaskStatusReady,
			Fields:      map[string]any{"pool": "a100"},
			CreatedAt:   100 + int64(i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if c, _, err := st.ClaimNextReady(ctx, "/repo/ml", false, gpuBot, "g", gpuBot.Accepts); err != nil || c == nil {
		t.Fatalf("expected slot 1 claimed, got c=%+v err=%v", c, err)
	}
	if c, _, err := st.ClaimNextReady(ctx, "/repo/ml", false, gpuBot, "g", gpuBot.Accepts); err != nil || c == nil {
		t.Fatalf("expected slot 2 claimed, got c=%+v err=%v", c, err)
	}
	if c, _, err := st.ClaimNextReady(ctx, "/repo/ml", false, gpuBot, "g", gpuBot.Accepts); err != nil || c != nil {
		t.Fatalf("expected slot 3 blocked by limit=2 lock, got c=%+v err=%v", c, err)
	}

	// 3. Missing lock placeholder fails closed: does not claim bad task, does not starve good task behind it,
	//    and returns *TaskLockResolutionError once only bad task remains.
	badTask, _ := st.CreateTask(ctx, Task{
		ID:          "tsk-bad-lock",
		Type:        "ml.train",
		Title:       "Missing pool field",
		ProjectRoot: "/repo/failclosed",
		Status:      TaskStatusReady,
		CreatedAt:   10,
	})
	goodTask, _ := st.CreateTask(ctx, Task{
		ID:          "tsk-good-lock",
		Type:        "ml.train",
		Title:       "Has pool field",
		ProjectRoot: "/repo/failclosed",
		Status:      TaskStatusReady,
		Fields:      map[string]any{"pool": "h100"},
		CreatedAt:   20,
	})
	cGood, _, err := st.ClaimNextReady(ctx, "/repo/failclosed", false, gpuBot, "g", gpuBot.Accepts)
	if err != nil || cGood == nil || cGood.ID != goodTask.ID {
		t.Fatalf("expected goodTask claimed past badTask, got c=%+v err=%v", cGood, err)
	}
	cBad, _, err := st.ClaimNextReady(ctx, "/repo/failclosed", false, gpuBot, "g", gpuBot.Accepts)
	var lockErr *TaskLockResolutionError
	if cBad != nil || !errors.As(err, &lockErr) || lockErr.TaskID != badTask.ID {
		t.Fatalf("expected *TaskLockResolutionError for badTask, got c=%+v err=%v", cBad, err)
	}
	persistedBad, err := st.GetTask(ctx, badTask.ID)
	if err != nil || persistedBad.Status != TaskStatusReady {
		t.Fatalf("expected badTask never claimed with bypassed locks, got %+v err=%v", persistedBad, err)
	}
}

func TestStoreTaskGroupsCRUDLimitsPromotionAndMigration(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	// 1. Create draft group with context & bot_limits.
	grp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: "/repo/tg",
		Title:       "Issue #5 Rollout",
		Description: "Engine primitives",
		Status:      TaskGroupStatusDraft,
		Context:     map[string]any{"target_branch": "feat/issue-5"},
		BotLimits:   map[string]int{"dev-bot": 1},
	})
	if err != nil {
		t.Fatalf("CreateTaskGroup: %v", err)
	}
	otherGrp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: "/repo/tg",
		Title:       "Other Group",
		Status:      TaskGroupStatusDraft,
	})
	if err != nil {
		t.Fatalf("CreateTaskGroup other: %v", err)
	}
	archivedGrp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: "/repo/tg",
		Title:       "Old Archived Group",
		Status:      TaskGroupStatusArchived,
	})
	if err != nil {
		t.Fatalf("CreateTaskGroup archived: %v", err)
	}

	got, err := st.GetTaskGroup(ctx, grp.ID)
	if err != nil || got.Title != "Issue #5 Rollout" || got.Context["target_branch"] != "feat/issue-5" || got.BotLimits["dev-bot"] != 1 {
		t.Fatalf("GetTaskGroup mismatch: %+v err=%v", got, err)
	}

	// ListTaskGroups hides archived by default and shows all when IncludeArchived=true.
	listed, err := st.ListTaskGroups(ctx, TaskGroupFilter{ProjectRoot: "/repo/tg"})
	if err != nil || len(listed) != 2 {
		t.Fatalf("expected 2 non-archived groups, got %d err=%v", len(listed), err)
	}
	listedAll, err := st.ListTaskGroups(ctx, TaskGroupFilter{ProjectRoot: "/repo/tg", IncludeArchived: true})
	if err != nil || len(listedAll) != 3 {
		t.Fatalf("expected 3 total groups including %s, got %d err=%v", archivedGrp.ID, len(listedAll), err)
	}

	// 2. PromoteDraftGroupTasks must promote ONLY root staged tasks (parent_id = '') in grp.ID,
	//    leaving bot-emitted staged children (parent_id != '') and other groups untouched.
	rootStaged1, _ := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Draft root 1",
		ProjectRoot: "/repo/tg",
		TaskGroupID: grp.ID,
		Status:      TaskStatusStaged,
		CreatedAt:   100,
	})
	rootStaged2, _ := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Draft root 2",
		ProjectRoot: "/repo/tg",
		TaskGroupID: grp.ID,
		Status:      TaskStatusStaged,
		CreatedAt:   101,
	})
	childStaged, _ := st.CreateTask(ctx, Task{
		RootID:      rootStaged1.ID,
		ParentID:    rootStaged1.ID,
		HopCount:    1,
		Type:        "code.review",
		Title:       "Bot-emitted staged child",
		ProjectRoot: "/repo/tg",
		TaskGroupID: grp.ID,
		Status:      TaskStatusStaged,
		CreatedAt:   102,
	})
	otherGrpStaged, _ := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Other group draft root",
		ProjectRoot: "/repo/tg",
		TaskGroupID: otherGrp.ID,
		Status:      TaskStatusStaged,
		CreatedAt:   103,
	})
	standaloneStaged, _ := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Standalone staged",
		ProjectRoot: "/repo/tg",
		Status:      TaskStatusStaged,
		CreatedAt:   104,
	})

	if _, err := st.PromoteDraftGroupTasks(ctx, ""); err == nil {
		t.Fatalf("expected error for empty groupID in PromoteDraftGroupTasks")
	}
	promoted, err := st.PromoteDraftGroupTasks(ctx, grp.ID)
	if err != nil {
		t.Fatalf("PromoteDraftGroupTasks: %v", err)
	}
	if len(promoted) != 2 || promoted[0].ID != rootStaged1.ID || promoted[1].ID != rootStaged2.ID {
		t.Fatalf("unexpected promoted tasks: %+v", promoted)
	}

	// Verify bot-emitted staged child, other group task, and standalone task remain staged.
	for _, id := range []string{childStaged.ID, otherGrpStaged.ID, standaloneStaged.ID} {
		gotTask, err := st.GetTask(ctx, id)
		if err != nil || gotTask.Status != TaskStatusStaged {
			t.Fatalf("expected task %s to remain staged, got %+v err=%v", id, gotTask, err)
		}
	}

	// 3. Tasks in draft/pending_approval/paused/archived groups MUST NOT be claimed.
	devBot := BotSpec{
		ID:      "dev-bot",
		Accepts: []string{"dev.code"},
		Budget:  BotBudgetSpec{MaxConcurrency: 3},
	}
	for _, nonActiveStatus := range []string{TaskGroupStatusDraft, TaskGroupStatusPendingApproval, TaskGroupStatusPaused, TaskGroupStatusArchived} {
		if _, err := st.UpdateTaskGroup(ctx, TaskGroup{ID: grp.ID, Status: nonActiveStatus}); err != nil {
			t.Fatalf("UpdateTaskGroup(%s): %v", nonActiveStatus, err)
		}
		if c, _, err := st.ClaimNextReady(ctx, "/repo/tg", false, devBot, "g", devBot.Accepts); err != nil || c != nil {
			t.Fatalf("expected group status %q to block claiming, got c=%+v err=%v", nonActiveStatus, c, err)
		}
	}

	// 4. Activate group: bot_limits["dev-bot"]=0 pauses dev-bot in this group.
	if _, err := st.UpdateTaskGroup(ctx, TaskGroup{ID: grp.ID, Status: TaskGroupStatusActive, BotLimits: map[string]int{"dev-bot": 0}}); err != nil {
		t.Fatalf("activate group with limit 0: %v", err)
	}
	if c0, _, err := st.ClaimNextReady(ctx, "/repo/tg", false, devBot, "g", devBot.Accepts); err != nil || c0 != nil {
		t.Fatalf("expected bot_limits[dev-bot]=0 to block claiming, got c=%+v err=%v", c0, err)
	}

	// Set bot_limits["dev-bot"]=1: caps concurrency to 1 even though devBot.MaxConcurrency=3.
	if _, err := st.UpdateTaskGroup(ctx, TaskGroup{ID: grp.ID, BotLimits: map[string]int{"dev-bot": 1}}); err != nil {
		t.Fatalf("set bot_limits=1: %v", err)
	}
	c1, run1, err := st.ClaimNextReady(ctx, "/repo/tg", false, devBot, "g", devBot.Accepts)
	if err != nil || c1 == nil || c1.ID != rootStaged1.ID {
		t.Fatalf("expected rootStaged1 claimed in active group, got c=%+v err=%v", c1, err)
	}
	if c2, _, err := st.ClaimNextReady(ctx, "/repo/tg", false, devBot, "g", devBot.Accepts); err != nil || c2 != nil {
		t.Fatalf("expected group bot_limits[dev-bot]=1 to cap second claim, got c=%+v err=%v", c2, err)
	}

	// Raise bot_limits["dev-bot"] to 10 (clamped by bot.EffectiveConcurrency()=3) -> rootStaged2 can now be claimed!
	if _, err := st.UpdateTaskGroup(ctx, TaskGroup{ID: grp.ID, BotLimits: map[string]int{"dev-bot": 10}}); err != nil {
		t.Fatalf("raise bot_limits: %v", err)
	}
	c2, run2, err := st.ClaimNextReady(ctx, "/repo/tg", false, devBot, "g", devBot.Accepts)
	if err != nil || c2 == nil || c2.ID != rootStaged2.ID {
		t.Fatalf("expected rootStaged2 claimed after raising bot_limits, got c=%+v err=%v", c2, err)
	}

	// Verify bot.EffectiveConcurrency() clamp: create 2 more tasks; bot max=3 allows 1 more (3rd) and blocks 4th.
	t3, _ := st.CreateTask(ctx, Task{Type: "dev.code", Title: "Root 3", ProjectRoot: "/repo/tg", TaskGroupID: grp.ID, Status: TaskStatusReady, CreatedAt: 200})
	_, _ = st.CreateTask(ctx, Task{Type: "dev.code", Title: "Root 4", ProjectRoot: "/repo/tg", TaskGroupID: grp.ID, Status: TaskStatusReady, CreatedAt: 201})
	c3, run3, err := st.ClaimNextReady(ctx, "/repo/tg", false, devBot, "g", devBot.Accepts)
	if err != nil || c3 == nil || c3.ID != t3.ID {
		t.Fatalf("expected 3rd task claimed up to bot max_concurrency=3, got c=%+v err=%v", c3, err)
	}
	if c4, _, err := st.ClaimNextReady(ctx, "/repo/tg", false, devBot, "g", devBot.Accepts); err != nil || c4 != nil {
		t.Fatalf("expected 4th task blocked by bot.EffectiveConcurrency=3 clamp, got c=%+v err=%v", c4, err)
	}

	// 5. Group context fallback resolves branch_worktree implicit lock even when task.Fields is empty.
	_ = st.FinishRun(ctx, run1.ID, RunStatusCompleted, "")
	_ = st.FinishRun(ctx, run2.ID, RunStatusCompleted, "")
	_ = st.FinishRun(ctx, run3.ID, RunStatusCompleted, "")
	branchBot := BotSpec{
		ID:        "branch-bot",
		Accepts:   []string{"dev.branch"},
		Workspace: BotWorkspaceSpec{Mode: WorkspaceBranchWorktree},
		Budget:    BotBudgetSpec{MaxConcurrency: 2},
	}
	tb1, _ := st.CreateTask(ctx, Task{Type: "dev.branch", Title: "Inherit group branch 1", ProjectRoot: "/repo/tg", TaskGroupID: grp.ID, Status: TaskStatusReady, CreatedAt: 300})
	_, _ = st.CreateTask(ctx, Task{Type: "dev.branch", Title: "Inherit group branch 2", ProjectRoot: "/repo/tg", TaskGroupID: grp.ID, Status: TaskStatusReady, CreatedAt: 301})
	cb1, _, err := st.ClaimNextReady(ctx, "/repo/tg", false, branchBot, "g", branchBot.Accepts)
	if err != nil || cb1 == nil || cb1.ID != tb1.ID {
		t.Fatalf("expected tb1 claimed using group context target_branch, got c=%+v err=%v", cb1, err)
	}
	if cb2, _, err := st.ClaimNextReady(ctx, "/repo/tg", false, branchBot, "g", branchBot.Accepts); err != nil || cb2 != nil {
		t.Fatalf("expected tb2 serialized by implicit git-branch:feat/issue-5 from group context, got c=%+v err=%v", cb2, err)
	}

	// 6. ListTasks filters by TaskGroupID cleanly.
	groupTasks, err := st.ListTasks(ctx, TaskFilter{TaskGroupID: grp.ID})
	if err != nil || len(groupTasks) != 7 {
		t.Fatalf("expected 7 tasks in group %s, got %d err=%v", grp.ID, len(groupTasks), err)
	}
}

func TestStoreTaskGroupAtomicChecksAndCAS(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	// 1. CreateTask rejects archived group and rejects root staged task on non-draft group,
	//    while allowing bot-emitted staged children (parent_id != '') on active group.
	draftGrp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: "/repo/cas",
		Title:       "CAS Draft",
		Status:      TaskGroupStatusDraft,
	})
	if err != nil {
		t.Fatalf("CreateTaskGroup: %v", err)
	}
	root1, err := st.CreateTask(ctx, Task{
		Type:        "general.task",
		Title:       "RO Task 1",
		ProjectRoot: "/repo/cas",
		TaskGroupID: draftGrp.ID,
		Status:      TaskStatusStaged,
	})
	if err != nil {
		t.Fatalf("CreateTask(root1): %v", err)
	}
	// Simulate concurrent insertion of a second staged task not in expectedTaskIDs.
	root2, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Uninspected Write Task",
		ProjectRoot: "/repo/cas",
		TaskGroupID: draftGrp.ID,
		Status:      TaskStatusStaged,
	})
	if err != nil {
		t.Fatalf("CreateTask(root2): %v", err)
	}

	// ActivateTaskGroupAndPromote with expectedTaskIDs=[root1.ID] MUST fail with ErrConflict
	// and leave BOTH the group (draft) and both tasks (staged) untouched.
	if _, _, err := st.ActivateTaskGroupAndPromote(
		ctx,
		draftGrp.ID,
		[]string{TaskGroupStatusDraft},
		nil,
		[]string{root1.ID},
		true,
	); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict when staged task set differs from expectedTaskIDs, got %v", err)
	}
	if curGrp, _ := st.GetTaskGroup(ctx, draftGrp.ID); curGrp == nil || curGrp.Status != TaskGroupStatusDraft {
		t.Fatalf("expected group still draft after failed CAS promote, got %+v", curGrp)
	}
	for _, id := range []string{root1.ID, root2.ID} {
		if cur, _ := st.GetTask(ctx, id); cur == nil || cur.Status != TaskStatusStaged {
			t.Fatalf("expected task %s still staged after failed CAS promote, got %+v", id, cur)
		}
	}

	// Transition draft -> pending_approval via CAS.
	if _, err := st.TransitionTaskGroupStatus(
		ctx,
		draftGrp.ID,
		[]string{TaskGroupStatusDraft},
		TaskGroupUpdate{Status: TaskGroupStatusPendingApproval},
	); err != nil {
		t.Fatalf("TransitionTaskGroupStatus(pending_approval): %v", err)
	}
	// Root staged task on pending_approval group MUST be rejected atomically by Store.CreateTask.
	if _, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Smuggled Staged Task",
		ProjectRoot: "/repo/cas",
		TaskGroupID: draftGrp.ID,
		Status:      TaskStatusStaged,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict smuggling root staged task into pending_approval group, got %v", err)
	}

	// ActivateTaskGroupAndPromote with allowedFrom=[draft] MUST fail now that status is pending_approval.
	if _, _, err := st.ActivateTaskGroupAndPromote(
		ctx,
		draftGrp.ID,
		[]string{TaskGroupStatusDraft},
		nil,
		nil,
		false,
	); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for mismatched allowedFrom, got %v", err)
	}

	// Activate from pending_approval succeeds and promotes both root staged tasks atomically.
	actGrp, promoted, err := st.ActivateTaskGroupAndPromote(
		ctx,
		draftGrp.ID,
		[]string{TaskGroupStatusDraft, TaskGroupStatusPendingApproval},
		map[string]int{"dev-bot": 1},
		nil,
		false,
	)
	if err != nil || actGrp.Status != TaskGroupStatusActive || len(promoted) != 2 {
		t.Fatalf("ActivateTaskGroupAndPromote failed: grp=%+v promoted=%d err=%v", actGrp, len(promoted), err)
	}

	// Bot-emitted staged child (parent_id != '') IS allowed on active group.
	childStaged, err := st.CreateTask(ctx, Task{
		RootID:      root1.ID,
		ParentID:    root1.ID,
		HopCount:    1,
		Type:        "code.review",
		Title:       "Child staged task",
		ProjectRoot: "/repo/cas",
		TaskGroupID: draftGrp.ID,
		Status:      TaskStatusStaged,
	})
	if err != nil {
		t.Fatalf("expected bot-emitted staged child allowed on active group, got %v", err)
	}

	// Atomic ArchiveTaskGroup MUST fail with ErrGroupBusy when any member task is non-terminal
	// (running, gate_checking, pending_approval, needs_you, ready, staged).
	for _, stVal := range []string{
		TaskStatusRunning,
		TaskStatusGateChecking,
		TaskStatusPendingApproval,
		TaskStatusNeedsYou,
	} {
		if err := st.UpdateTaskStatus(ctx, root1.ID, stVal); err != nil {
			t.Fatal(err)
		}
		if _, err := st.ArchiveTaskGroup(ctx, draftGrp.ID, nil); !errors.Is(err, ErrGroupBusy) {
			t.Fatalf("expected ErrGroupBusy archiving group with %s task, got %v", stVal, err)
		}
	}
	if err := st.UpdateTaskStatus(ctx, root1.ID, TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}
	// root2 is still ready and childStaged is still staged.
	if _, err := st.ArchiveTaskGroup(ctx, draftGrp.ID, nil); !errors.Is(err, ErrGroupBusy) {
		t.Fatalf("expected ErrGroupBusy archiving group with ready/staged tasks, got %v", err)
	}
	if err := st.UpdateTaskStatus(ctx, root2.ID, TaskStatusFailed); err != nil {
		t.Fatal(err)
	}
	// childStaged is still staged.
	if _, err := st.ArchiveTaskGroup(ctx, draftGrp.ID, nil); !errors.Is(err, ErrGroupBusy) {
		t.Fatalf("expected ErrGroupBusy archiving group with staged child task, got %v", err)
	}
	if err := st.UpdateTaskStatus(ctx, childStaged.ID, TaskStatusCancelled); err != nil {
		t.Fatal(err)
	}

	// Archive succeeds once all member tasks are terminal, and cascade-archives them atomically.
	archGrp, err := st.ArchiveTaskGroup(ctx, draftGrp.ID, nil)
	if err != nil || archGrp.Status != TaskGroupStatusArchived {
		t.Fatalf("ArchiveTaskGroup failed: %+v err=%v", archGrp, err)
	}
	unarchivedMembers, err := st.ListTasksByGroup(ctx, draftGrp.ID, false)
	if err != nil || len(unarchivedMembers) != 0 {
		t.Fatalf("expected 0 unarchived member tasks after ArchiveTaskGroup, got %d err=%v", len(unarchivedMembers), err)
	}
	allMembers, err := st.ListTasksByGroup(ctx, draftGrp.ID, true)
	if err != nil || len(allMembers) != 3 {
		t.Fatalf("expected 3 archived member tasks with includeArchived=true, got %d err=%v", len(allMembers), err)
	}
	for _, m := range allMembers {
		if !m.Archived {
			t.Fatalf("expected member task %s (%s) archived=true after ArchiveTaskGroup", m.ID, m.Status)
		}
	}

	// TransitionTaskGroupStatus with non-archived allowedFrom MUST NOT resurrect archived group.
	if _, err := st.TransitionTaskGroupStatus(
		ctx,
		draftGrp.ID,
		[]string{TaskGroupStatusActive, TaskGroupStatusPaused},
		TaskGroupUpdate{Status: TaskGroupStatusActive},
	); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict resurrecting archived group, got %v", err)
	}
	// CreateTask into archived group MUST fail atomically with ErrConflict.
	if _, err := st.CreateTask(ctx, Task{
		Type:        "general.task",
		Title:       "Into archived",
		ProjectRoot: "/repo/cas",
		TaskGroupID: draftGrp.ID,
		Status:      TaskStatusReady,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict creating task in archived group, got %v", err)
	}

	// CancelTaskIfNonTerminal MUST NOT overwrite completed task and returns ErrNotFound for missing task.
	if _, _, err := st.CancelTaskIfNonTerminal(ctx, "tsk-does-not-exist"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing task, got %v", err)
	}
	prev, cancelled, err := st.CancelTaskIfNonTerminal(ctx, root1.ID)
	if err != nil || cancelled || prev == nil || prev.Status != TaskStatusCompleted {
		t.Fatalf("expected completed task untouched by CancelTaskIfNonTerminal, got prev=%+v cancelled=%v err=%v", prev, cancelled, err)
	}
	if cur, _ := st.GetTask(ctx, root1.ID); cur == nil || cur.Status != TaskStatusCompleted {
		t.Fatalf("expected root1 still completed in DB, got %+v", cur)
	}
}

func TestStoreCountNeedsYou(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	// Empty store -> 0
	cnt, err := st.CountNeedsYou(ctx)
	if err != nil || cnt != 0 {
		t.Fatalf("empty CountNeedsYou: got (%d, %v), want (0, nil)", cnt, err)
	}

	// Active tasks vs archived task
	activeTask, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Active task",
		ProjectRoot: "/repo/ny",
		Status:      TaskStatusNeedsYou,
	})
	if err != nil {
		t.Fatalf("CreateTask(active): %v", err)
	}
	archivedTask, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Archived task",
		ProjectRoot: "/repo/ny",
		Status:      TaskStatusNeedsYou,
		Archived:    true,
	})
	if err != nil {
		t.Fatalf("CreateTask(archived): %v", err)
	}

	// 2 open asks on active task, 1 open ask on archived task, 1 resolved ask, 1 expired ask.
	if _, err := st.CreateAsk(ctx, TaskAsk{TaskID: activeTask.ID, Kind: AskKindBotQuestion, Prompt: "Q1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAsk(ctx, TaskAsk{TaskID: activeTask.ID, Kind: AskKindApprovalStart, Prompt: "Q2"}); err != nil {
		t.Fatal(err)
	}
	resolvedAsk, err := st.CreateAsk(ctx, TaskAsk{TaskID: activeTask.ID, Kind: AskKindBotQuestion, Prompt: "Q3"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ResolveAsk(ctx, resolvedAsk.ID, "owner", map[string]any{"decision": "approve"}); err != nil {
		t.Fatal(err)
	}
	expiredTask, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Expired ask task",
		ProjectRoot: "/repo/ny",
		Status:      TaskStatusCancelled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAsk(ctx, TaskAsk{TaskID: expiredTask.ID, Kind: AskKindBotQuestion, Prompt: "Q-exp"}); err != nil {
		t.Fatal(err)
	}
	if err := st.ExpireOpenAsksForTask(ctx, expiredTask.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAsk(ctx, TaskAsk{TaskID: archivedTask.ID, Kind: AskKindBotQuestion, Prompt: "Q-arch"}); err != nil {
		t.Fatal(err)
	}

	// Task groups: 2 pending_approval + 1 each of draft, active, paused, archived.
	for _, stVal := range []string{
		TaskGroupStatusPendingApproval,
		TaskGroupStatusPendingApproval,
		TaskGroupStatusDraft,
		TaskGroupStatusActive,
		TaskGroupStatusPaused,
		TaskGroupStatusArchived,
	} {
		if _, err := st.CreateTaskGroup(ctx, TaskGroup{
			ProjectRoot: "/repo/ny",
			Title:       "Group " + stVal,
			Status:      stVal,
		}); err != nil {
			t.Fatalf("CreateTaskGroup(%s): %v", stVal, err)
		}
	}

	// Expected: 2 open asks on active task + 2 pending_approval task groups = 4.
	cnt, err = st.CountNeedsYou(ctx)
	if err != nil || cnt != 4 {
		t.Fatalf("CountNeedsYou: got (%d, %v), want (4, nil)", cnt, err)
	}
}

func TestArchiveTaskGroupRejectsEveryNonTerminalAndCascadesTerminal(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	const proj = "/repo/archive-guard"

	// 1. Every individual non-terminal task status must cause ErrGroupBusy and leave
	// both the group and any terminal sibling tasks untouched (archived = 0).
	nonTerminalStatuses := []string{
		TaskStatusStaged,
		TaskStatusPendingApproval,
		TaskStatusReady,
		TaskStatusRunning,
		TaskStatusGateChecking,
		TaskStatusNeedsYou,
	}
	for _, ntStatus := range nonTerminalStatuses {
		t.Run("reject_"+ntStatus, func(t *testing.T) {
			grpStatus := TaskGroupStatusActive
			if ntStatus == TaskStatusStaged {
				grpStatus = TaskGroupStatusDraft
			}
			grp, err := st.CreateTaskGroup(ctx, TaskGroup{
				ProjectRoot: proj,
				Title:       "Group " + ntStatus,
				Status:      grpStatus,
			})
			if err != nil {
				t.Fatalf("CreateTaskGroup: %v", err)
			}
			doneSibling, err := st.CreateTask(ctx, Task{
				Type:        "general.task",
				Title:       "Completed sibling",
				ProjectRoot: proj,
				TaskGroupID: grp.ID,
				Status:      TaskStatusCompleted,
			})
			if err != nil {
				t.Fatalf("CreateTask(doneSibling): %v", err)
			}
			ntTask, err := st.CreateTask(ctx, Task{
				Type:        "general.task",
				Title:       "Non-terminal " + ntStatus,
				ProjectRoot: proj,
				TaskGroupID: grp.ID,
				Status:      ntStatus,
			})
			if err != nil {
				t.Fatalf("CreateTask(%s): %v", ntStatus, err)
			}

			if _, err := st.ArchiveTaskGroup(ctx, grp.ID, nil); !errors.Is(err, ErrGroupBusy) {
				t.Fatalf("expected ErrGroupBusy for %s task, got %v", ntStatus, err)
			}
			curGrp, err := st.GetTaskGroup(ctx, grp.ID)
			if err != nil || curGrp.Status != grpStatus {
				t.Fatalf("expected group status %q unchanged after ErrGroupBusy, got %+v err=%v", grpStatus, curGrp, err)
			}
			curSibling, err := st.GetTask(ctx, doneSibling.ID)
			if err != nil || curSibling.Archived {
				t.Fatalf("expected terminal sibling untouched (archived=false) after ErrGroupBusy, got %+v err=%v", curSibling, err)
			}
			curNT, err := st.GetTask(ctx, ntTask.ID)
			if err != nil || curNT.Archived {
				t.Fatalf("expected non-terminal task untouched (archived=false) after ErrGroupBusy, got %+v err=%v", curNT, err)
			}
		})
	}

	// 2. Archiving a group with mixed terminal tasks (completed, failed, cancelled)
	// atomically archives all three without affecting tasks in other groups or standalone tasks.
	targetGrp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: proj,
		Title:       "Terminal Target Group",
		Status:      TaskGroupStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateTaskGroup(target): %v", err)
	}
	otherGrp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: proj,
		Title:       "Other Active Group",
		Status:      TaskGroupStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateTaskGroup(other): %v", err)
	}

	var targetTaskIDs []string
	for _, termStatus := range []string{TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled} {
		tk, err := st.CreateTask(ctx, Task{
			Type:        "general.task",
			Title:       "Target " + termStatus,
			ProjectRoot: proj,
			TaskGroupID: targetGrp.ID,
			Status:      termStatus,
		})
		if err != nil {
			t.Fatalf("CreateTask(target %s): %v", termStatus, err)
		}
		targetTaskIDs = append(targetTaskIDs, tk.ID)
	}
	otherGrpTask, err := st.CreateTask(ctx, Task{
		Type:        "general.task",
		Title:       "Other group completed",
		ProjectRoot: proj,
		TaskGroupID: otherGrp.ID,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateTask(otherGrpTask): %v", err)
	}
	standaloneTask, err := st.CreateTask(ctx, Task{
		Type:        "general.task",
		Title:       "Standalone completed",
		ProjectRoot: proj,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateTask(standaloneTask): %v", err)
	}

	archGrp, err := st.ArchiveTaskGroup(ctx, targetGrp.ID, nil)
	if err != nil || archGrp.Status != TaskGroupStatusArchived {
		t.Fatalf("ArchiveTaskGroup(target): grp=%+v err=%v", archGrp, err)
	}

	// Default ListTasks (IncludeArchived=false) must omit all targetGrp tasks, while keeping otherGrpTask and standaloneTask.
	defaultTasks, err := st.ListTasks(ctx, TaskFilter{ProjectRoot: proj, TaskGroupID: targetGrp.ID})
	if err != nil || len(defaultTasks) != 0 {
		t.Fatalf("expected 0 tasks in default ListTasks for archived group, got %d err=%v", len(defaultTasks), err)
	}
	unarchivedByGroup, err := st.ListTasksByGroup(ctx, targetGrp.ID, false)
	if err != nil || len(unarchivedByGroup) != 0 {
		t.Fatalf("expected 0 tasks in ListTasksByGroup(false), got %d err=%v", len(unarchivedByGroup), err)
	}

	// IncludeArchived=true must still return all 3 terminal target tasks with Archived=true.
	archivedByGroup, err := st.ListTasksByGroup(ctx, targetGrp.ID, true)
	if err != nil || len(archivedByGroup) != len(targetTaskIDs) {
		t.Fatalf("expected %d tasks in ListTasksByGroup(true), got %d err=%v", len(targetTaskIDs), len(archivedByGroup), err)
	}
	for _, tk := range archivedByGroup {
		if !tk.Archived {
			t.Fatalf("expected task %s (%s) to have archived=true", tk.ID, tk.Status)
		}
	}
	withArchived, err := st.ListTasks(ctx, TaskFilter{ProjectRoot: proj, TaskGroupID: targetGrp.ID, IncludeArchived: true})
	if err != nil || len(withArchived) != len(targetTaskIDs) {
		t.Fatalf("expected %d tasks in ListTasks(IncludeArchived=true), got %d err=%v", len(targetTaskIDs), len(withArchived), err)
	}

	// Tasks in other groups and standalone tasks must remain unarchived.
	for _, keepID := range []string{otherGrpTask.ID, standaloneTask.ID} {
		cur, err := st.GetTask(ctx, keepID)
		if err != nil || cur.Archived {
			t.Fatalf("expected unrelated task %s to remain archived=false, got %+v err=%v", keepID, cur, err)
		}
	}
}

func TestArchiveTasksOperatesAtTaskGroupUnitAndCleansPreGuttedGroups(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	const proj = "/repo/group-archive"
	const otherProj = "/repo/other"

	// 1. Fully terminal active group -> must be archived as a whole (group + all tasks).
	doneGrp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: proj,
		Title:       "Done Group",
		Status:      TaskGroupStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	doneT1, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Done T1",
		ProjectRoot: proj,
		TaskGroupID: doneGrp.ID,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	doneT2, err := st.CreateTask(ctx, Task{
		Type:        "code.review",
		Title:       "Done T2",
		ProjectRoot: proj,
		TaskGroupID: doneGrp.ID,
		Status:      TaskStatusCancelled,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Partially completed active group -> neither the group NOR its completed subtask may be archived.
	partialGrp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: proj,
		Title:       "Partial Group",
		Status:      TaskGroupStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	partialDone, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Partial Done Subtask",
		ProjectRoot: proj,
		TaskGroupID: partialGrp.ID,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	partialRunning, err := st.CreateTask(ctx, Task{
		Type:        "code.review",
		Title:       "Partial Running Subtask",
		ProjectRoot: proj,
		TaskGroupID: partialGrp.ID,
		Status:      TaskStatusRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 3. Empty active group & draft group -> must NOT be archived by ArchiveTasks.
	emptyGrp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: proj,
		Title:       "Empty Active Group",
		Status:      TaskGroupStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	draftGrp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: proj,
		Title:       "Draft Group",
		Status:      TaskGroupStatusDraft,
	})
	if err != nil {
		t.Fatal(err)
	}
	draftDoneTask, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Draft cancelled task",
		ProjectRoot: proj,
		TaskGroupID: draftGrp.ID,
		Status:      TaskStatusCancelled,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 4. Legacy pre-gutted group (active status, all member tasks already archived=1 & completed).
	legacyGrp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: proj,
		Title:       "Legacy Gutted Group",
		Status:      TaskGroupStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacyTask, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Legacy already-archived completed task",
		ProjectRoot: proj,
		TaskGroupID: legacyGrp.ID,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE tasks SET archived = 1 WHERE id = ?`, legacyTask.ID); err != nil {
		t.Fatal(err)
	}

	// 5. Standalone terminal task in target project + done group in another project.
	standaloneDone, err := st.CreateTask(ctx, Task{
		Type:        "general.task",
		Title:       "Standalone done",
		ProjectRoot: proj,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	otherProjGrp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: otherProj,
		Title:       "Other Project Done Group",
		Status:      TaskGroupStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	otherProjTask, err := st.CreateTask(ctx, Task{
		Type:        "general.task",
		Title:       "Other project done task",
		ProjectRoot: otherProj,
		TaskGroupID: otherProjGrp.ID,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}

	archived, purged, err := st.ArchiveTasks(ctx, proj, 0, false)
	if err != nil {
		t.Fatalf("ArchiveTasks(%s): %v", proj, err)
	}
	if purged != 0 {
		t.Fatalf("expected purged=0, got %d", purged)
	}
	// Expected archived tasks: doneT1, doneT2 (from doneGrp) + standaloneDone = 3.
	// legacyTask was already archived=1, partialDone & draftDoneTask must stay unarchived.
	if archived != 3 {
		t.Fatalf("expected archived=3 (doneGrp 2 + standalone 1), got %d", archived)
	}

	// Done group & legacy pre-gutted group must now be archived and hidden from default ListTaskGroups.
	for _, gid := range []string{doneGrp.ID, legacyGrp.ID} {
		g, err := st.GetTaskGroup(ctx, gid)
		if err != nil || g.Status != TaskGroupStatusArchived {
			t.Fatalf("expected group %s archived, got %+v err=%v", gid, g, err)
		}
	}
	for _, tid := range []string{doneT1.ID, doneT2.ID, standaloneDone.ID} {
		tk, err := st.GetTask(ctx, tid)
		if err != nil || !tk.Archived {
			t.Fatalf("expected task %s archived=true, got %+v err=%v", tid, tk, err)
		}
	}

	// Partial group, empty active group, draft group, and other-project group must remain active/unarchived.
	for _, want := range []struct {
		id     string
		status string
	}{
		{partialGrp.ID, TaskGroupStatusActive},
		{emptyGrp.ID, TaskGroupStatusActive},
		{draftGrp.ID, TaskGroupStatusDraft},
		{otherProjGrp.ID, TaskGroupStatusActive},
	} {
		g, err := st.GetTaskGroup(ctx, want.id)
		if err != nil || g.Status != want.status {
			t.Fatalf("expected group %s status=%s, got %+v err=%v", want.id, want.status, g, err)
		}
	}

	// Completed subtask inside partial group (and draft/other-project tasks) must remain unarchived!
	for _, keepID := range []string{partialDone.ID, partialRunning.ID, draftDoneTask.ID, otherProjTask.ID} {
		tk, err := st.GetTask(ctx, keepID)
		if err != nil || tk.Archived {
			t.Fatalf("expected task %s to remain archived=false, got %+v err=%v", keepID, tk, err)
		}
	}

	// 6. Cutoff check (olderThanHours > 0): recently updated done group in otherProj must NOT be archived yet.
	archivedCutoff, _, err := st.ArchiveTasks(ctx, otherProj, 24, false)
	if err != nil {
		t.Fatalf("ArchiveTasks(otherProj, 24h): %v", err)
	}
	if archivedCutoff != 0 {
		t.Fatalf("expected 0 archived with 24h cutoff on fresh group, got %d", archivedCutoff)
	}
	stillActive, err := st.GetTaskGroup(ctx, otherProjGrp.ID)
	if err != nil || stillActive.Status != TaskGroupStatusActive {
		t.Fatalf("expected otherProjGrp to stay active under 24h cutoff, got %+v err=%v", stillActive, err)
	}
}

func TestArchiveStandaloneTasksProtectsLinkedChainsAndDependencies(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	const proj = "/repo/standalone-chains"

	// 1. Standalone causal chain: root (completed) -> finishChild (completed) + devChild (running).
	// Neither root nor finishChild may be archived while devChild (or any later descendant) is active.
	rootTask, err := st.CreateTask(ctx, Task{
		Type:        "pr.check",
		Title:       "PR check root",
		ProjectRoot: proj,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	finishChild, err := st.CreateTask(ctx, Task{
		RootID:      rootTask.RootID,
		ParentID:    rootTask.ID,
		HopCount:    1,
		Type:        DefaultTaskTypeFinish,
		Title:       "Dispatched repair notice",
		ProjectRoot: proj,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	devChild, err := st.CreateTask(ctx, Task{
		RootID:      rootTask.RootID,
		ParentID:    rootTask.ID,
		HopCount:    1,
		Type:        "dev.code",
		Title:       "Fix PR",
		ProjectRoot: proj,
		Status:      TaskStatusRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Legacy pre-split chain where root was already archived=1 earlier,
	// child1 is completed, and child2 (grandchild) is still running.
	legacyRoot, err := st.CreateTask(ctx, Task{
		Type:        "pr.check",
		Title:       "Legacy archived root",
		ProjectRoot: proj,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE tasks SET archived = 1 WHERE id = ?`, legacyRoot.ID); err != nil {
		t.Fatal(err)
	}
	legacyDone, err := st.CreateTask(ctx, Task{
		RootID:      legacyRoot.ID,
		ParentID:    legacyRoot.ID,
		HopCount:    1,
		Type:        "dev.code",
		Title:       "Legacy completed child",
		ProjectRoot: proj,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacyRunning, err := st.CreateTask(ctx, Task{
		RootID:      legacyRoot.ID,
		ParentID:    legacyDone.ID,
		HopCount:    2,
		Type:        "code.review",
		Title:       "Legacy running review",
		ProjectRoot: proj,
		Status:      TaskStatusRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 3. Explicit depends_on link: depA (completed) <- depB (ready).
	depA, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Dependency A",
		ProjectRoot: proj,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	depB, err := st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Dependent B",
		ProjectRoot: proj,
		DependsOn:   []string{depA.ID},
		Status:      TaskStatusReady,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 4. Standalone completed task referenced by a completed task in an active (in-progress) Task Group.
	activeGrp, err := st.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: proj,
		Title:       "Active Group",
		Status:      TaskGroupStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	linkedStandalone, err := st.CreateTask(ctx, Task{
		Type:        "general.task",
		Title:       "Standalone prerequisite for group",
		ProjectRoot: proj,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.CreateTask(ctx, Task{
		Type:        "dev.code",
		Title:       "Group completed task depending on standalone",
		ProjectRoot: proj,
		TaskGroupID: activeGrp.ID,
		DependsOn:   []string{linkedStandalone.ID},
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	grpRunning, err := st.CreateTask(ctx, Task{
		Type:        "code.review",
		Title:       "Group still running",
		ProjectRoot: proj,
		TaskGroupID: activeGrp.ID,
		Status:      TaskStatusRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 5. Completely unrelated finished standalone chain (parent completed -> child cancelled).
	doneRoot, err := st.CreateTask(ctx, Task{
		Type:        "general.task",
		Title:       "Finished standalone root",
		ProjectRoot: proj,
		Status:      TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	doneChild, err := st.CreateTask(ctx, Task{
		RootID:      doneRoot.RootID,
		ParentID:    doneRoot.ID,
		HopCount:    1,
		Type:        "general.task",
		Title:       "Finished standalone child",
		ProjectRoot: proj,
		Status:      TaskStatusCancelled,
	})
	if err != nil {
		t.Fatal(err)
	}

	// First ArchiveTasks: ONLY doneRoot + doneChild (2 tasks) should be archived.
	archived, purged, err := st.ArchiveTasks(ctx, proj, 0, false)
	if err != nil {
		t.Fatalf("ArchiveTasks #1: %v", err)
	}
	if archived != 2 || purged != 0 {
		t.Fatalf("ArchiveTasks #1: got archived=%d purged=%d, want archived=2 purged=0", archived, purged)
	}
	for _, id := range []string{doneRoot.ID, doneChild.ID} {
		tk, err := st.GetTask(ctx, id)
		if err != nil || !tk.Archived {
			t.Fatalf("expected finished standalone task %s archived=true, got %+v err=%v", id, tk, err)
		}
	}
	for _, keepID := range []string{rootTask.ID, finishChild.ID, devChild.ID, legacyDone.ID, legacyRunning.ID, depA.ID, depB.ID, linkedStandalone.ID} {
		tk, err := st.GetTask(ctx, keepID)
		if err != nil || tk.Archived {
			t.Fatalf("expected linked task %s to remain archived=false, got %+v err=%v", keepID, tk, err)
		}
	}

	// Transition devChild -> completed and emit reviewChild (running): entire chain #1 must STAY unarchived.
	if err := st.UpdateTaskStatus(ctx, devChild.ID, TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}
	reviewChild, err := st.CreateTask(ctx, Task{
		RootID:      rootTask.RootID,
		ParentID:    devChild.ID,
		HopCount:    2,
		Type:        "code.review",
		Title:       "Review PR fix",
		ProjectRoot: proj,
		Status:      TaskStatusRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	archived, _, err = st.ArchiveTasks(ctx, proj, 0, false)
	if err != nil {
		t.Fatalf("ArchiveTasks #2: %v", err)
	}
	if archived != 0 {
		t.Fatalf("ArchiveTasks #2: expected 0 archived while reviewChild is running, got %d", archived)
	}

	// Complete all remaining active tasks; verify cutoff protects a chain when child is newer than cutoff.
	for _, id := range []string{reviewChild.ID, legacyRunning.ID, depB.ID, grpRunning.ID} {
		if err := st.UpdateTaskStatus(ctx, id, TaskStatusCompleted); err != nil {
			t.Fatal(err)
		}
	}
	// Backdate rootTask/finishChild/devChild to >48h ago while keeping reviewChild fresh -> 24h cutoff must NOT split chain #1.
	oldTS := rootTask.UpdatedAt - 48*3600
	if _, err := st.db.ExecContext(ctx, `UPDATE tasks SET updated_at = ? WHERE id IN (?, ?, ?)`, oldTS, rootTask.ID, finishChild.ID, devChild.ID); err != nil {
		t.Fatal(err)
	}
	archivedCutoff, _, err := st.ArchiveTasks(ctx, proj, 24, false)
	if err != nil {
		t.Fatalf("ArchiveTasks cutoff: %v", err)
	}
	if archivedCutoff != 0 {
		t.Fatalf("expected 0 archived under 24h cutoff when reviewChild is fresh, got %d", archivedCutoff)
	}
	for _, id := range []string{rootTask.ID, finishChild.ID, devChild.ID, reviewChild.ID} {
		tk, err := st.GetTask(ctx, id)
		if err != nil || tk.Archived {
			t.Fatalf("expected chain #1 task %s preserved under cutoff, got %+v err=%v", id, tk, err)
		}
	}

	// Now run ArchiveTasks with olderThanHours=0 -> activeGrp (2 tasks) + chain #1 (4) + legacy (2) + deps (2) + linkedStandalone (1) = 11 tasks archive cleanly!
	archivedAll, _, err := st.ArchiveTasks(ctx, proj, 0, false)
	if err != nil {
		t.Fatalf("ArchiveTasks #3: %v", err)
	}
	if archivedAll != 11 {
		t.Fatalf("ArchiveTasks #3: expected 11 archived (2 group + 9 standalone), got %d", archivedAll)
	}
	rem, err := st.ListTasks(ctx, TaskFilter{ProjectRoot: proj})
	if err != nil || len(rem) != 0 {
		t.Fatalf("expected 0 unarchived tasks remaining, got %d err=%v", len(rem), err)
	}
}

func TestStoreExtraHopsMigrationIncrementAndOpenAskCount(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy-tasks.db")

	// 1. Seed a pre-migration tasks table without the extra_hops column.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	_, err = rawDB.Exec(`CREATE TABLE tasks (
		id TEXT PRIMARY KEY,
		root_id TEXT NOT NULL,
		parent_id TEXT NOT NULL DEFAULT '',
		hop_count INTEGER NOT NULL DEFAULT 0,
		type TEXT NOT NULL,
		title TEXT NOT NULL,
		project_root TEXT NOT NULL DEFAULT '',
		group_id TEXT NOT NULL DEFAULT '',
		task_group_id TEXT NOT NULL DEFAULT '',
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
		resume_note TEXT NOT NULL DEFAULT '',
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
	INSERT INTO tasks (id, root_id, hop_count, type, title, status, created_at, updated_at)
	VALUES ('tsk-legacy', 'tsk-legacy', 2, 'dev.code', 'Legacy task', 'ready', 1000, 1000);`)
	if err != nil {
		_ = rawDB.Close()
		t.Fatalf("seed legacy table: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close rawDB: %v", err)
	}

	// 2. OpenStore must idempotently add extra_hops with default 0 and scan existing rows cleanly.
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore (1st): %v", err)
	}
	legacy, err := st.GetTask(ctx, "tsk-legacy")
	if err != nil {
		_ = st.Close()
		t.Fatalf("GetTask(tsk-legacy): %v", err)
	}
	if legacy.ExtraHops != 0 {
		_ = st.Close()
		t.Fatalf("expected legacy ExtraHops=0, got %d", legacy.ExtraHops)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close st (1st): %v", err)
	}

	// Re-open to verify migration idempotency.
	st, err = OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore (2nd): %v", err)
	}
	defer st.Close()

	// 3. IncrementTaskExtraHops atomically persists increments and rejects missing task IDs.
	got, err := st.IncrementTaskExtraHops(ctx, "tsk-legacy", 2)
	if err != nil || got != 2 {
		t.Fatalf("IncrementTaskExtraHops(+2): got (%d, %v), want (2, nil)", got, err)
	}
	got, err = st.IncrementTaskExtraHops(ctx, "tsk-legacy", 2)
	if err != nil || got != 4 {
		t.Fatalf("IncrementTaskExtraHops(+2 again): got (%d, %v), want (4, nil)", got, err)
	}
	reloaded, err := st.GetTask(ctx, "tsk-legacy")
	if err != nil || reloaded.ExtraHops != 4 {
		t.Fatalf("reloaded ExtraHops: got (%+v, %v), want ExtraHops=4", reloaded, err)
	}
	if _, err := st.IncrementTaskExtraHops(ctx, "tsk-does-not-exist", 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing task, got %v", err)
	}

	// 4. CountOpenAsksForTask counts only open asks.
	cnt, err := st.CountOpenAsksForTask(ctx, "tsk-legacy")
	if err != nil || cnt != 0 {
		t.Fatalf("initial CountOpenAsksForTask: got (%d, %v), want (0, nil)", cnt, err)
	}
	ask1, err := st.CreateAsk(ctx, TaskAsk{TaskID: "tsk-legacy", Kind: AskKindBotQuestion, Prompt: "Q1"})
	if err != nil {
		t.Fatal(err)
	}
	ask2, err := st.CreateAsk(ctx, TaskAsk{TaskID: "tsk-legacy", Kind: AskKindBotQuestion, Prompt: "Q2"})
	if err != nil {
		t.Fatal(err)
	}
	cnt, err = st.CountOpenAsksForTask(ctx, "tsk-legacy")
	if err != nil || cnt != 2 {
		t.Fatalf("CountOpenAsksForTask after 2 creates: got (%d, %v), want (2, nil)", cnt, err)
	}
	if _, err := st.ResolveAsk(ctx, ask1.ID, "owner", map[string]any{"decision": "approve"}); err != nil {
		t.Fatal(err)
	}
	cnt, err = st.CountOpenAsksForTask(ctx, "tsk-legacy")
	if err != nil || cnt != 1 {
		t.Fatalf("CountOpenAsksForTask after 1 resolve: got (%d, %v), want (1, nil)", cnt, err)
	}
	if err := st.ExpireAsk(ctx, ask2.ID); err != nil {
		t.Fatal(err)
	}
	cnt, err = st.CountOpenAsksForTask(ctx, "tsk-legacy")
	if err != nil || cnt != 0 {
		t.Fatalf("CountOpenAsksForTask after expire: got (%d, %v), want (0, nil)", cnt, err)
	}
}

func TestStoreAreDependenciesCompletedChainRequiresZeroOpenAsks(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	root, err := st.CreateTask(ctx, Task{
		Type:   "dev.code",
		Title:  "Root dev task",
		Status: TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := st.CreateTask(ctx, Task{
		RootID:   root.ID,
		ParentID: root.ID,
		HopCount: 1,
		Type:     "code.review",
		Title:    "Review child",
		Status:   TaskStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Superseded cancelled child should be ignored when it has no open asks.
	_, err = st.CreateTask(ctx, Task{
		RootID:     root.ID,
		ParentID:   root.ID,
		HopCount:   1,
		Type:       "code.review",
		Title:      "Superseded review child",
		Status:     TaskStatusCancelled,
		Superseded: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Clean completed subtree -> true.
	ok, err := st.AreDependenciesCompleted(ctx, []string{root.ID}, DependsModeChain)
	if err != nil || !ok {
		t.Fatalf("expected clean completed chain to return true, got (%v, %v)", ok, err)
	}

	// 1. Open ask on root (even with status=completed) -> false.
	rootAsk, err := st.CreateAsk(ctx, TaskAsk{
		TaskID: root.ID,
		Kind:   AskKindBotQuestion,
		Prompt: "Hop limit exceeded on root",
	})
	if err != nil {
		t.Fatal(err)
	}
	ok, err = st.AreDependenciesCompleted(ctx, []string{root.ID}, DependsModeChain)
	if err != nil || ok {
		t.Fatalf("expected chain with open ask on root to return false, got (%v, %v)", ok, err)
	}
	if _, err := st.ResolveAsk(ctx, rootAsk.ID, "owner", map[string]any{"decision": "approve"}); err != nil {
		t.Fatal(err)
	}
	ok, err = st.AreDependenciesCompleted(ctx, []string{root.ID}, DependsModeChain)
	if err != nil || !ok {
		t.Fatalf("expected chain to return true after root ask resolved, got (%v, %v)", ok, err)
	}

	// 2. Open ask on completed descendant -> false.
	childAsk, err := st.CreateAsk(ctx, TaskAsk{
		TaskID: child.ID,
		Kind:   AskKindBotQuestion,
		Prompt: "Hop limit exceeded on child",
	})
	if err != nil {
		t.Fatal(err)
	}
	ok, err = st.AreDependenciesCompleted(ctx, []string{root.ID}, DependsModeChain)
	if err != nil || ok {
		t.Fatalf("expected chain with open ask on descendant to return false, got (%v, %v)", ok, err)
	}
	if err := st.ExpireAsk(ctx, childAsk.ID); err != nil {
		t.Fatal(err)
	}
	ok, err = st.AreDependenciesCompleted(ctx, []string{root.ID}, DependsModeChain)
	if err != nil || !ok {
		t.Fatalf("expected chain to return true after child ask expired, got (%v, %v)", ok, err)
	}

	// 3. Non-superseded incomplete descendant -> false.
	grandchild, err := st.CreateTask(ctx, Task{
		RootID:   root.ID,
		ParentID: child.ID,
		HopCount: 2,
		Type:     "branch.merge",
		Title:    "Merge grandchild",
		Status:   TaskStatusRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	ok, err = st.AreDependenciesCompleted(ctx, []string{root.ID}, DependsModeChain)
	if err != nil || ok {
		t.Fatalf("expected chain with running grandchild to return false, got (%v, %v)", ok, err)
	}
	if err := st.UpdateTaskStatus(ctx, grandchild.ID, TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}
	ok, err = st.AreDependenciesCompleted(ctx, []string{root.ID}, DependsModeChain)
	if err != nil || !ok {
		t.Fatalf("expected chain to return true once grandchild completes, got (%v, %v)", ok, err)
	}
}

func TestClaimNextReadyEnforcesBotTrustAndEnabledAtomically(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	const scope = "/repo/trust-atomic"
	if _, err := st.CreateTask(ctx, Task{
		Type:        "child.capped",
		Title:       "Queued task",
		ProjectRoot: scope,
		Status:      TaskStatusReady,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	bot := BotSpec{
		ID:         "capped-bot",
		ScopeRoot:  scope,
		Accepts:    []string{"child.capped"},
		ConfigHash: "hash-v1",
		Budget:     BotBudgetSpec{MaxConcurrency: 1},
	}

	// 1. Untrusted (no bot_trust row) must not claim.
	if claimed, _, err := st.ClaimNextReady(ctx, scope, false, bot, "grp", bot.Accepts); err != nil || claimed != nil {
		t.Fatalf("expected untrusted bot to not claim, got task=%+v err=%v", claimed, err)
	}

	// 2. Trusted with mismatched hash must not claim.
	if err := st.UpsertBotTrust(ctx, BotTrustRecord{
		ScopeRoot:   scope,
		BotID:       bot.ID,
		TrustedHash: "hash-old",
		Enabled:     true,
	}); err != nil {
		t.Fatalf("UpsertBotTrust(old): %v", err)
	}
	if claimed, _, err := st.ClaimNextReady(ctx, scope, false, bot, "grp", bot.Accepts); err != nil || claimed != nil {
		t.Fatalf("expected modified bot (hash mismatch) to not claim, got task=%+v err=%v", claimed, err)
	}

	// 3. Trusted with matching hash, then disabled via SetBotEnabled(false) must not claim.
	if err := st.UpsertBotTrust(ctx, BotTrustRecord{
		ScopeRoot:   scope,
		BotID:       bot.ID,
		TrustedHash: bot.ConfigHash,
		Enabled:     true,
	}); err != nil {
		t.Fatalf("UpsertBotTrust(v1): %v", err)
	}
	if err := st.SetBotEnabled(ctx, scope, bot.ID, false); err != nil {
		t.Fatalf("SetBotEnabled(false): %v", err)
	}
	if claimed, _, err := st.ClaimNextReady(ctx, scope, false, bot, "grp", bot.Accepts); err != nil || claimed != nil {
		t.Fatalf("expected disabled bot to not claim, got task=%+v err=%v", claimed, err)
	}

	// 4. Bot spec with enabled: false in YAML must not claim even if DB enabled=1.
	if err := st.SetBotEnabled(ctx, scope, bot.ID, true); err != nil {
		t.Fatalf("SetBotEnabled(true): %v", err)
	}
	yamlDisabled := false
	disabledSpec := bot
	disabledSpec.Enabled = &yamlDisabled
	if claimed, _, err := st.ClaimNextReady(ctx, scope, false, disabledSpec, "grp", disabledSpec.Accepts); err != nil || claimed != nil {
		t.Fatalf("expected YAML-disabled bot to not claim, got task=%+v err=%v", claimed, err)
	}

	// 5. Global bot claiming a project fallback task checks trust under bot.ScopeRoot == "",
	// and a project-scoped trust row for the same bot_id must not authorize it.
	globalBot := BotSpec{
		ID:         "global-helper",
		ScopeRoot:  "",
		Accepts:    []string{"child.capped"},
		ConfigHash: "global-hash-v1",
		Budget:     BotBudgetSpec{MaxConcurrency: 1},
	}
	if err := st.UpsertBotTrust(ctx, BotTrustRecord{
		ScopeRoot:   scope,
		BotID:       globalBot.ID,
		TrustedHash: globalBot.ConfigHash,
		Enabled:     true,
	}); err != nil {
		t.Fatalf("UpsertBotTrust(project row for global id): %v", err)
	}
	if err := st.UpsertBotTrust(ctx, BotTrustRecord{
		ScopeRoot:   "",
		BotID:       globalBot.ID,
		TrustedHash: globalBot.ConfigHash,
		Enabled:     false,
	}); err != nil {
		t.Fatalf("UpsertBotTrust(global disabled): %v", err)
	}
	if claimed, _, err := st.ClaimNextReady(ctx, scope, true, globalBot, "grp", globalBot.Accepts); err != nil || claimed != nil {
		t.Fatalf("expected disabled global bot to not claim project task, got task=%+v err=%v", claimed, err)
	}

	// 6. Trusted + enabled project bot claims cleanly.
	claimed, run, err := st.ClaimNextReady(ctx, scope, false, bot, "grp", bot.Accepts)
	if err != nil || claimed == nil || run == nil {
		t.Fatalf("expected trusted+enabled bot to claim task, got task=%+v run=%+v err=%v", claimed, run, err)
	}

	// 7. Trusted + enabled global bot claims a project fallback task under bot.ScopeRoot == "".
	if _, err := st.CreateTask(ctx, Task{
		Type:        "child.capped",
		Title:       "Fallback task",
		ProjectRoot: scope,
		Status:      TaskStatusReady,
	}); err != nil {
		t.Fatalf("CreateTask(fallback): %v", err)
	}
	if err := st.SetBotEnabled(ctx, "", globalBot.ID, true); err != nil {
		t.Fatalf("SetBotEnabled(global true): %v", err)
	}
	globalClaimed, globalRun, err := st.ClaimNextReady(ctx, scope, true, globalBot, "grp", globalBot.Accepts)
	if err != nil || globalClaimed == nil || globalRun == nil {
		t.Fatalf("expected trusted+enabled global bot to claim project fallback task, got task=%+v run=%+v err=%v", globalClaimed, globalRun, err)
	}
}
