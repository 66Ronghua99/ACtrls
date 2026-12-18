package taskhub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrConflict  = errors.New("conflict")
	ErrGroupBusy = errors.New("task group has non-terminal tasks")
)

type Store struct {
	db *sql.DB
}

func OpenStore(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, fmt.Errorf("db path must not be empty")
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("mkdir db dir: %w", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open tasks sqlite: %w", err)
	}
	// SQLite WAL works best with a single writer connection pool in Go to avoid SQLITE_BUSY under -race.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	pragmas := []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA busy_timeout=5000;`,
		`PRAGMA foreign_keys=ON;`,
		`PRAGMA synchronous=NORMAL;`,
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS tasks (
			id TEXT PRIMARY KEY,
			root_id TEXT NOT NULL,
			parent_id TEXT NOT NULL DEFAULT '',
			hop_count INTEGER NOT NULL DEFAULT 0,
			extra_hops INTEGER NOT NULL DEFAULT 0,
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
		);`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_status_proj ON tasks(status, project_root, archived);`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_root ON tasks(root_id);`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_parent ON tasks(parent_id);`,

		`CREATE TABLE IF NOT EXISTS task_runs (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			attempt INTEGER NOT NULL,
			agent_type TEXT NOT NULL DEFAULT '',
			session_id TEXT NOT NULL DEFAULT '',
			worktree_path TEXT NOT NULL DEFAULT '',
			worktree_inherited INTEGER NOT NULL DEFAULT 0,
			branch_name TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			error_msg TEXT NOT NULL DEFAULT '',
			checkpoint_json TEXT NOT NULL DEFAULT '',
			started_at INTEGER NOT NULL,
			finished_at INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY(task_id) REFERENCES tasks(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_task_runs_task ON task_runs(task_id, attempt);`,
		`CREATE INDEX IF NOT EXISTS idx_task_runs_bot_status ON task_runs(bot_id, status);`,

		`CREATE TABLE IF NOT EXISTS task_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			task_id TEXT NOT NULL,
			run_id TEXT NOT NULL DEFAULT '',
			seq INTEGER NOT NULL,
			kind TEXT NOT NULL,
			summary TEXT NOT NULL,
			detail_json TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			FOREIGN KEY(task_id) REFERENCES tasks(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_task_events_task_seq ON task_events(task_id, seq);`,

		`CREATE TABLE IF NOT EXISTS task_asks (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL,
			run_id TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL,
			prompt TEXT NOT NULL,
			options_json TEXT NOT NULL DEFAULT '[]',
			context_json TEXT NOT NULL DEFAULT '{}',
			status TEXT NOT NULL,
			resolution_json TEXT NOT NULL DEFAULT '',
			resolved_by TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			resolved_at INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY(task_id) REFERENCES tasks(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_task_asks_status ON task_asks(status, created_at);`,
		`CREATE INDEX IF NOT EXISTS idx_task_asks_task ON task_asks(task_id);`,

		`CREATE TABLE IF NOT EXISTS bot_trust (
			scope_root TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			trusted_hash TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			trusted_by TEXT NOT NULL DEFAULT 'owner',
			trusted_at INTEGER NOT NULL,
			PRIMARY KEY(scope_root, bot_id)
		);`,

		`CREATE TABLE IF NOT EXISTS cron_cursors (
			scope_root TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			trigger_id TEXT NOT NULL,
			last_fired_at INTEGER NOT NULL,
			last_task_id TEXT NOT NULL DEFAULT '',
			PRIMARY KEY(scope_root, bot_id, trigger_id)
		);`,

		`CREATE TABLE IF NOT EXISTS task_groups (
			id TEXT PRIMARY KEY,
			project_root TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active',
			context_json TEXT NOT NULL DEFAULT '{}',
			bot_limits_json TEXT NOT NULL DEFAULT '{}',
			created_by TEXT NOT NULL DEFAULT 'owner',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_task_groups_proj_status ON task_groups(project_root, status);`,

		`CREATE TABLE IF NOT EXISTS task_run_locks (
			run_id TEXT NOT NULL,
			scope_root TEXT NOT NULL DEFAULT '',
			lock_key TEXT NOT NULL,
			PRIMARY KEY(run_id, lock_key),
			FOREIGN KEY(run_id) REFERENCES task_runs(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_task_run_locks_scope_key ON task_run_locks(scope_root, lock_key);`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate tasks.db: %w", err)
		}
	}
	// Idempotent column migrations for existing tasks.db installations.
	migrations := []struct {
		table  string
		column string
		def    string
	}{
		{"tasks", "depends_mode", "TEXT NOT NULL DEFAULT 'task'"},
		{"tasks", "next_attempt_mode", "TEXT NOT NULL DEFAULT ''"},
		{"tasks", "resume_note", "TEXT NOT NULL DEFAULT ''"},
		{"tasks", "superseded", "INTEGER NOT NULL DEFAULT 0"},
		{"tasks", "task_group_id", "TEXT NOT NULL DEFAULT ''"},
		{"tasks", "extra_hops", "INTEGER NOT NULL DEFAULT 0"},
		{"task_runs", "worktree_inherited", "INTEGER NOT NULL DEFAULT 0"},
		{"task_runs", "checkpoint_json", "TEXT NOT NULL DEFAULT ''"},
	}
	for _, mig := range migrations {
		if err := s.ensureColumn(mig.table, mig.column, mig.def); err != nil {
			return err
		}
	}
	postIndexStmts := []string{
		`CREATE INDEX IF NOT EXISTS idx_tasks_task_group ON tasks(task_group_id);`,
		`CREATE INDEX IF NOT EXISTS idx_task_runs_status ON task_runs(status);`,
	}
	for _, stmt := range postIndexStmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate tasks.db index: %w", err)
		}
	}
	if err := s.migratePermissionGrants(); err != nil {
		return err
	}
	return nil
}

// migratePermissionGrants idempotently rewrites persisted legacy permission_grant_json rows:
// - converts "cli_permission": "readonly-auto" -> "workspace-write"
// - strips legacy "network" keys
func (s *Store) migratePermissionGrants() error {
	rows, err := s.db.Query(`SELECT id, permission_grant_json FROM tasks WHERE permission_grant_json != ''`)
	if err != nil {
		return fmt.Errorf("query tasks permission_grant_json: %w", err)
	}
	type grantUpdate struct {
		id      string
		newJSON string
	}
	var updates []grantUpdate
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan tasks permission_grant_json: %w", err)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(raw), &obj); err != nil || obj == nil {
			continue
		}
		changed := false
		if v, ok := obj["cli_permission"].(string); ok && strings.TrimSpace(v) == "readonly-auto" {
			obj["cli_permission"] = CLIPermWorkspaceWrite
			changed = true
		}
		if _, hasNet := obj["network"]; hasNet {
			delete(obj, "network")
			changed = true
		}
		if !changed {
			continue
		}
		b, err := json.Marshal(obj)
		if err != nil {
			_ = rows.Close()
			return fmt.Errorf("marshal migrated permission_grant_json for %s: %w", id, err)
		}
		updates = append(updates, grantUpdate{id: id, newJSON: string(b)})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(updates) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin permission_grant migration tx: %w", err)
	}
	for _, u := range updates {
		if _, err := tx.Exec(`UPDATE tasks SET permission_grant_json = ? WHERE id = ?`, u.newJSON, u.id); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("update migrated permission_grant_json for %s: %w", u.id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit permission_grant migration tx: %w", err)
	}
	log.Printf("taskhub: migrated %d legacy permission_grant rows in tasks.db", len(updates))
	return nil
}

func (s *Store) ensureColumn(table, column, def string) error {
	rows, err := s.db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return fmt.Errorf("pragma table_info(%s): %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return fmt.Errorf("scan table_info(%s): %w", table, err)
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := s.db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, column, def)); err != nil {
		return fmt.Errorf("alter table %s add column %s: %w", table, column, err)
	}
	return nil
}

func marshalJSONString(v any, emptyFallback string) (string, error) {
	if v == nil {
		return emptyFallback, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	if string(b) == "null" {
		return emptyFallback, nil
	}
	return string(b), nil
}

func (s *Store) CreateTask(ctx context.Context, t Task) (*Task, error) {
	now := time.Now().Unix()
	if strings.TrimSpace(t.ID) == "" {
		t.ID = "tsk-" + uuid.NewString()[:8]
	}
	if strings.TrimSpace(t.RootID) == "" {
		t.RootID = t.ID
	}
	if strings.TrimSpace(t.Status) == "" {
		t.Status = TaskStatusReady
	}
	if strings.TrimSpace(t.CreatedBy) == "" {
		t.CreatedBy = "owner"
	}
	if t.CreatedAt == 0 {
		t.CreatedAt = now
	}
	t.UpdatedAt = now

	fieldsJSON, err := marshalJSONString(t.Fields, "{}")
	if err != nil {
		return nil, err
	}
	grantJSON, err := marshalJSONString(t.PermissionGrant, "")
	if err != nil {
		return nil, err
	}
	overrideJSON, err := marshalJSONString(t.RuntimeOverride, "")
	if err != nil {
		return nil, err
	}
	depsJSON, err := marshalJSONString(t.DependsOn, "[]")
	if err != nil {
		return nil, err
	}
	delivJSON, err := marshalJSONString(t.Deliverables, "{}")
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(t.DependsMode) == "" {
		t.DependsMode = DependsModeTask
	}
	if t.ExtraHops < 0 {
		t.ExtraHops = 0
	}
	const insertTaskSQL = `
		INSERT INTO tasks (
			id, root_id, parent_id, hop_count, extra_hops, type, title, project_root, group_id, task_group_id,
			target_bot_id, assigned_bot_id, assigned_cli, status,
			fields_json, body_md, permission_grant_json, runtime_override_json,
			depends_on_json, depends_mode, next_attempt_mode, resume_note, superseded, result_summary, deliverables_json,
			active_run_id, active_session_id, branch_name, created_by, archived, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	insertArgs := []any{
		t.ID, t.RootID, t.ParentID, t.HopCount, t.ExtraHops, t.Type, t.Title, t.ProjectRoot, t.GroupID, t.TaskGroupID,
		t.TargetBotID, t.AssignedBotID, t.AssignedCLI, t.Status,
		fieldsJSON, t.BodyMD, grantJSON, overrideJSON,
		depsJSON, t.DependsMode, t.NextAttemptMode, t.ResumeNote, boolToInt(t.Superseded), t.ResultSummary, delivJSON,
		t.ActiveRunID, t.ActiveSessionID, t.BranchName, t.CreatedBy, boolToInt(t.Archived), t.CreatedAt, t.UpdatedAt,
	}

	if strings.TrimSpace(t.TaskGroupID) != "" {
		tx, txErr := s.db.BeginTx(ctx, nil)
		if txErr != nil {
			return nil, txErr
		}
		defer func() { _ = tx.Rollback() }()

		var tgStatus, tgProjRoot string
		qErr := tx.QueryRowContext(ctx, `SELECT status, project_root FROM task_groups WHERE id = ?`, t.TaskGroupID).Scan(&tgStatus, &tgProjRoot)
		if errors.Is(qErr, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if qErr != nil {
			return nil, qErr
		}
		if tgStatus == TaskGroupStatusArchived {
			return nil, fmt.Errorf("task group %q is archived: %w", t.TaskGroupID, ErrConflict)
		}
		if tgProjRoot != t.ProjectRoot {
			return nil, fmt.Errorf("task project_root %q does not match task group %q project_root %q: %w", t.ProjectRoot, t.TaskGroupID, tgProjRoot, ErrConflict)
		}
		if t.ParentID == "" && t.Status == TaskStatusStaged && tgStatus != TaskGroupStatusDraft {
			return nil, fmt.Errorf("root staged task requires task group %q in draft status (got %q): %w", t.TaskGroupID, tgStatus, ErrConflict)
		}
		if _, err = tx.ExecContext(ctx, insertTaskSQL, insertArgs...); err != nil {
			return nil, fmt.Errorf("insert task: %w", err)
		}
		if err = tx.Commit(); err != nil {
			return nil, err
		}
		out := t
		return &out, nil
	}

	_, err = s.db.ExecContext(ctx, insertTaskSQL, insertArgs...)
	if err != nil {
		return nil, fmt.Errorf("insert task: %w", err)
	}
	out := t
	return &out, nil
}

func scanTask(scanner interface{ Scan(dest ...any) error }) (Task, error) {
	var (
		t             Task
		fieldsJSON    string
		grantJSON     string
		overrideJSON  string
		depsJSON      string
		delivJSON     string
		supersededInt int
		archivedInt   int
	)
	err := scanner.Scan(
		&t.ID, &t.RootID, &t.ParentID, &t.HopCount, &t.ExtraHops, &t.Type, &t.Title, &t.ProjectRoot, &t.GroupID, &t.TaskGroupID,
		&t.TargetBotID, &t.AssignedBotID, &t.AssignedCLI, &t.Status,
		&fieldsJSON, &t.BodyMD, &grantJSON, &overrideJSON,
		&depsJSON, &t.DependsMode, &t.NextAttemptMode, &t.ResumeNote, &supersededInt, &t.ResultSummary, &delivJSON,
		&t.ActiveRunID, &t.ActiveSessionID, &t.BranchName, &t.CreatedBy, &archivedInt, &t.CreatedAt, &t.UpdatedAt,
	)
	if err != nil {
		return Task{}, err
	}
	t.Superseded = supersededInt != 0
	t.Archived = archivedInt != 0
	if strings.TrimSpace(t.DependsMode) == "" {
		t.DependsMode = DependsModeTask
	}
	if fieldsJSON != "" && fieldsJSON != "{}" {
		_ = json.Unmarshal([]byte(fieldsJSON), &t.Fields)
	}
	if grantJSON != "" {
		var g protocol.TaskPermissionGrant
		if json.Unmarshal([]byte(grantJSON), &g) == nil {
			t.PermissionGrant = &g
		}
	}
	if overrideJSON != "" {
		var o protocol.TaskRuntimeOverride
		if json.Unmarshal([]byte(overrideJSON), &o) == nil {
			t.RuntimeOverride = &o
		}
	}
	if depsJSON != "" && depsJSON != "[]" {
		_ = json.Unmarshal([]byte(depsJSON), &t.DependsOn)
	}
	if delivJSON != "" && delivJSON != "{}" {
		_ = json.Unmarshal([]byte(delivJSON), &t.Deliverables)
	}
	return t, nil
}

const taskSelectCols = `
	id, root_id, parent_id, hop_count, extra_hops, type, title, project_root, group_id, task_group_id,
	target_bot_id, assigned_bot_id, assigned_cli, status,
	fields_json, body_md, permission_grant_json, runtime_override_json,
	depends_on_json, depends_mode, next_attempt_mode, resume_note, superseded, result_summary, deliverables_json,
	active_run_id, active_session_id, branch_name, created_by, archived, created_at, updated_at
`

func (s *Store) GetTask(ctx context.Context, taskID string) (*Task, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = ?`, taskID)
	t, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *Store) ListTasks(ctx context.Context, f TaskFilter) ([]Task, error) {
	var where []string
	var args []any

	if !f.IncludeArchived {
		where = append(where, "archived = 0")
	}
	switch f.Scope {
	case "global":
		where = append(where, "project_root = ''")
	case "project":
		if f.ProjectRoot != "" {
			where = append(where, "project_root = ?")
			args = append(args, f.ProjectRoot)
		} else {
			where = append(where, "project_root != ''")
		}
	default:
		if f.ProjectRoot != "" {
			where = append(where, "project_root = ?")
			args = append(args, f.ProjectRoot)
		}
	}
	if f.GroupID != "" {
		where = append(where, "group_id = ?")
		args = append(args, f.GroupID)
	}
	if f.TaskGroupID != "" {
		where = append(where, "task_group_id = ?")
		args = append(args, f.TaskGroupID)
	}
	if f.BotID != "" {
		where = append(where, "(assigned_bot_id = ? OR target_bot_id = ?)")
		args = append(args, f.BotID, f.BotID)
	}
	if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, f.Status)
	}
	if f.RootID != "" {
		where = append(where, "root_id = ?")
		args = append(args, f.RootID)
	}

	query := `SELECT ` + taskSelectCols + ` FROM tasks`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	query += ` ORDER BY created_at DESC, id DESC`
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	query += fmt.Sprintf(" LIMIT %d", limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) ListChildren(ctx context.Context, parentID string) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE parent_id = ? ORDER BY created_at ASC`, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) ListTasksByRoot(ctx context.Context, rootID string) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE root_id = ? ORDER BY created_at ASC`, rootID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListTasksByGroup returns all tasks belonging to groupID without an artificial row limit.
func (s *Store) ListTasksByGroup(ctx context.Context, groupID string, includeArchived bool) ([]Task, error) {
	query := `SELECT ` + taskSelectCols + ` FROM tasks WHERE task_group_id = ?`
	if !includeArchived {
		query += ` AND archived = 0`
	}
	query += ` ORDER BY created_at DESC, id DESC`
	rows, err := s.db.QueryContext(ctx, query, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListRootStagedGroupTasks returns all root staged tasks (parent_id = '' AND status = 'staged')
// belonging to groupID without an artificial row limit.
func (s *Store) ListRootStagedGroupTasks(ctx context.Context, groupID string) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+taskSelectCols+` FROM tasks
		WHERE task_group_id = ? AND parent_id = '' AND status = ?
		ORDER BY created_at ASC, id ASC`,
		groupID, TaskStatusStaged,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CancelTaskIfNonTerminal atomically cancels taskID only if its current status is not already
// terminal (completed, failed, cancelled). It returns the pre-cancellation task snapshot
// (carrying the exact ActiveRunID/ActiveSessionID at the atomic instant), whether a transition
// occurred, and ErrNotFound if the task does not exist.
func (s *Store) CancelTaskIfNonTerminal(ctx context.Context, taskID string) (*Task, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = ?`, taskID)
	t, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, ErrNotFound
	}
	if err != nil {
		return nil, false, err
	}
	if IsTerminalTaskStatus(t.Status) {
		return &t, false, nil
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks SET status = ?, active_run_id = '', updated_at = ?
		WHERE id = ? AND status NOT IN (?, ?, ?)`,
		TaskStatusCancelled, time.Now().Unix(), taskID, TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled,
	); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return &t, true, nil
}

func (s *Store) UpdateTaskStatus(ctx context.Context, taskID, status string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET status = ?, updated_at = ? WHERE id = ?`, status, time.Now().Unix(), taskID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// IncrementTaskExtraHops atomically adds delta to tasks.extra_hops and returns the updated value.
func (s *Store) IncrementTaskExtraHops(ctx context.Context, taskID string, delta int) (int, error) {
	if delta <= 0 {
		t, err := s.GetTask(ctx, taskID)
		if err != nil {
			return 0, err
		}
		return t.ExtraHops, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`UPDATE tasks SET extra_hops = extra_hops + ?, updated_at = ? WHERE id = ?`,
		delta, time.Now().Unix(), taskID,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return 0, ErrNotFound
	}
	var updated int
	if err := tx.QueryRowContext(ctx, `SELECT extra_hops FROM tasks WHERE id = ?`, taskID).Scan(&updated); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return updated, nil
}

func (s *Store) UpdateTaskResult(ctx context.Context, taskID, status, summary string, deliverables map[string]string) error {
	delivJSON, err := marshalJSONString(deliverables, "{}")
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, result_summary = ?, deliverables_json = ?, updated_at = ? WHERE id = ?`,
		status, summary, delivJSON, time.Now().Unix(), taskID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpdateTaskRunBinding(ctx context.Context, taskID, runID, sessionID, branchName, cli string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET active_run_id = ?, active_session_id = ?, branch_name = ?, assigned_cli = ?, updated_at = ? WHERE id = ?`,
		runID, sessionID, branchName, cli, time.Now().Unix(), taskID,
	)
	return err
}

func (s *Store) UpdateRunDetails(ctx context.Context, runID, agentType, sessionID, worktreePath, branchName string, worktreeInherited bool) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE task_runs SET agent_type = ?, session_id = ?, worktree_path = ?, worktree_inherited = ?, branch_name = ? WHERE id = ?`,
		agentType, sessionID, worktreePath, boolToInt(worktreeInherited), branchName, runID,
	)
	return err
}

func (s *Store) UpdateRunCheckpoint(ctx context.Context, runID string, checkpointJSON string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE task_runs SET checkpoint_json = ? WHERE id = ?`,
		checkpointJSON, runID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) FinishRun(ctx context.Context, runID, status, errMsg string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE task_runs SET status = ?, error_msg = ?, finished_at = ?
		WHERE id = ? AND status = ?`,
		status, errMsg, time.Now().Unix(), runID, RunStatusRunning,
	)
	return err
}

const taskRunSelectCols = `id, task_id, bot_id, attempt, agent_type, session_id, worktree_path, worktree_inherited, branch_name, status, error_msg, checkpoint_json, started_at, finished_at`

func scanTaskRun(scanner interface{ Scan(dest ...any) error }) (TaskRun, error) {
	var (
		r      TaskRun
		inhInt int
	)
	err := scanner.Scan(
		&r.ID, &r.TaskID, &r.BotID, &r.Attempt, &r.AgentType, &r.SessionID,
		&r.WorktreePath, &inhInt, &r.BranchName, &r.Status, &r.ErrorMsg,
		&r.CheckpointJSON, &r.StartedAt, &r.FinishedAt,
	)
	if err != nil {
		return TaskRun{}, err
	}
	r.WorktreeInherited = inhInt != 0
	return r, nil
}

func (s *Store) GetRun(ctx context.Context, runID string) (*TaskRun, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+taskRunSelectCols+`
		FROM task_runs WHERE id = ?`, runID)
	r, err := scanTaskRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) ListRuns(ctx context.Context, taskID string) ([]TaskRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+taskRunSelectCols+`
		FROM task_runs WHERE task_id = ? ORDER BY attempt ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TaskRun, 0)
	for rows.Next() {
		r, err := scanTaskRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ListRunningRuns(ctx context.Context) ([]TaskRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+taskRunSelectCols+`
		FROM task_runs WHERE status = ? ORDER BY started_at ASC, id ASC`, RunStatusRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TaskRun, 0)
	for rows.Next() {
		r, err := scanTaskRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) CountActiveRunsForBot(ctx context.Context, botID, scopeRoot string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM task_runs r
		JOIN tasks t ON t.id = r.task_id
		WHERE r.bot_id = ? AND r.status = ? AND (? = '' OR t.project_root = ?)`,
		botID, RunStatusRunning, scopeRoot, scopeRoot,
	).Scan(&count)
	return count, err
}

func (s *Store) CountActiveRunsForBotInGroup(ctx context.Context, botID, taskGroupID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM task_runs r
		JOIN tasks t ON t.id = r.task_id
		WHERE r.bot_id = ? AND r.status = ? AND t.task_group_id = ?`,
		botID, RunStatusRunning, taskGroupID,
	).Scan(&count)
	return count, err
}

func (s *Store) CountBotTasksSince(ctx context.Context, botID, scopeRoot string, sinceUnix int64) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM task_runs r
		JOIN tasks t ON t.id = r.task_id
		WHERE r.bot_id = ? AND r.started_at >= ? AND (? = '' OR t.project_root = ?)`,
		botID, sinceUnix, scopeRoot, scopeRoot,
	).Scan(&count)
	return count, err
}

func (s *Store) CountQueuedForType(ctx context.Context, projectRoot, taskType string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM tasks
		WHERE archived = 0 AND project_root = ? AND type = ? AND status IN (?, ?)`,
		projectRoot, taskType, TaskStatusReady, TaskStatusPendingApproval,
	).Scan(&count)
	return count, err
}

func (s *Store) CountQueuedAndStagedForType(ctx context.Context, projectRoot, taskType string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM tasks
		WHERE archived = 0 AND project_root = ? AND type = ? AND status IN (?, ?, ?)`,
		projectRoot, taskType, TaskStatusReady, TaskStatusPendingApproval, TaskStatusStaged,
	).Scan(&count)
	return count, err
}

func (s *Store) CountStagedChildrenByParent(ctx context.Context, parentID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM tasks
		WHERE archived = 0 AND parent_id = ? AND status = ?`,
		parentID, TaskStatusStaged,
	).Scan(&count)
	return count, err
}

func (s *Store) HasActiveTaskByCreator(ctx context.Context, projectRoot, createdBy string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM tasks
		WHERE archived = 0 AND project_root = ? AND created_by = ? AND status IN (?, ?, ?, ?, ?)`,
		projectRoot, createdBy, TaskStatusPendingApproval, TaskStatusReady, TaskStatusRunning, TaskStatusGateChecking, TaskStatusNeedsYou,
	).Scan(&count)
	return count > 0, err
}

// HasWorktreeActiveRefs reports whether any non-terminal task directly uses worktreePath
// OR is a non-terminal child task of the worktree's owner (protecting queued/staged/needs_you
// inherit_worktree children before their TaskRun row exists).
func (s *Store) HasWorktreeActiveRefs(ctx context.Context, worktreePath string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT (
			SELECT COUNT(*) FROM task_runs r
			JOIN tasks t ON t.id = r.task_id
			WHERE r.worktree_path = ? AND t.status NOT IN (?, ?, ?)
		) + (
			SELECT COUNT(*) FROM tasks child
			WHERE child.status NOT IN (?, ?, ?)
			  AND child.parent_id IN (
				SELECT DISTINCT r.task_id FROM task_runs r
				WHERE r.worktree_path = ?
			  )
		)`,
		worktreePath, TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled,
		TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled,
		worktreePath,
	).Scan(&count)
	return count > 0, err
}

// HasActiveRunUsingWorktree reports whether ANY other currently-running task run
// (owned or inherited) is actively executing or gate-checking inside worktreePath.
func (s *Store) HasActiveRunUsingWorktree(ctx context.Context, worktreePath, ignoreRunID string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM task_runs r
		JOIN tasks t ON t.id = r.task_id
		WHERE r.worktree_path = ?
		  AND r.status = ?
		  AND (? = '' OR r.id != ?)
		  AND t.status IN (?, ?)`,
		worktreePath, RunStatusRunning, ignoreRunID, ignoreRunID, TaskStatusRunning, TaskStatusGateChecking,
	).Scan(&count)
	return count > 0, err
}

// ListReadyChainDependentsByRoot finds ready tasks with depends_mode='chain' whose depends_on
// references any task belonging to rootID.
func (s *Store) ListReadyChainDependentsByRoot(ctx context.Context, rootID string) ([]Task, error) {
	if strings.TrimSpace(rootID) == "" {
		return nil, nil
	}
	chainRows, err := s.db.QueryContext(ctx, `SELECT id FROM tasks WHERE root_id = ?`, rootID)
	if err != nil {
		return nil, err
	}
	inRoot := make(map[string]bool)
	for chainRows.Next() {
		var id string
		if chainRows.Scan(&id) == nil {
			inRoot[id] = true
		}
	}
	_ = chainRows.Close()
	if len(inRoot) == 0 {
		return nil, nil
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT `+taskSelectCols+` FROM tasks
		WHERE archived = 0 AND status = ? AND depends_mode = ? AND depends_on_json != '[]'`,
		TaskStatusReady, DependsModeChain,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		for _, depID := range t.DependsOn {
			if inRoot[depID] {
				out = append(out, t)
				break
			}
		}
	}
	return out, rows.Err()
}

func (s *Store) LatestWorktreeActivityUnix(ctx context.Context, worktreePath string) (int64, error) {
	var latest sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT MAX(CASE WHEN finished_at > started_at THEN finished_at ELSE started_at END)
		FROM task_runs WHERE worktree_path = ?`, worktreePath,
	).Scan(&latest)
	if err != nil || !latest.Valid {
		return 0, err
	}
	return latest.Int64, nil
}

func (s *Store) HasRunWithSession(ctx context.Context, agentType, sessionID string) (bool, error) {
	if strings.TrimSpace(agentType) == "" || strings.TrimSpace(sessionID) == "" {
		return false, nil
	}
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM task_runs
		WHERE agent_type = ? AND session_id = ?`,
		agentType, sessionID,
	).Scan(&count)
	return count > 0, err
}

// GetRunSessionMeta returns the working directory (worktree_path or project_root) and owning
// project_root for the most recent Bot run matching (agentType, sessionID).
func (s *Store) GetRunSessionMeta(ctx context.Context, agentType, sessionID string) (workDir, projectRoot string, ok bool, err error) {
	if strings.TrimSpace(agentType) == "" || strings.TrimSpace(sessionID) == "" {
		return "", "", false, nil
	}
	var wtPath, projRoot string
	err = s.db.QueryRowContext(ctx, `
		SELECT r.worktree_path, t.project_root
		FROM task_runs r
		JOIN tasks t ON t.id = r.task_id
		WHERE r.agent_type = ? AND r.session_id = ?
		ORDER BY r.started_at DESC, r.id DESC
		LIMIT 1`,
		agentType, sessionID,
	).Scan(&wtPath, &projRoot)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	wd := strings.TrimSpace(wtPath)
	pr := strings.TrimSpace(projRoot)
	if wd == "" {
		wd = pr
	}
	return wd, pr, true, nil
}

func (s *Store) QueueTaskForRetry(ctx context.Context, taskID, expectedStatus, nextAttemptMode string) (bool, error) {
	now := time.Now().Unix()
	var (
		res sql.Result
		err error
	)
	if expectedStatus != "" {
		res, err = s.db.ExecContext(ctx, `
			UPDATE tasks SET status = ?, next_attempt_mode = ?, resume_note = '', result_summary = '', deliverables_json = '{}', active_run_id = '', updated_at = ?
			WHERE id = ? AND status = ?`,
			TaskStatusReady, nextAttemptMode, now, taskID, expectedStatus,
		)
	} else {
		res, err = s.db.ExecContext(ctx, `
			UPDATE tasks SET status = ?, next_attempt_mode = ?, resume_note = '', active_run_id = '', updated_at = ?
			WHERE id = ?`,
			TaskStatusReady, nextAttemptMode, now, taskID,
		)
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) UpdateTaskStatusIfNotCancelled(ctx context.Context, taskID, status, nextAttemptMode string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, next_attempt_mode = ?, resume_note = '', active_run_id = '', updated_at = ?
		WHERE id = ? AND status NOT IN (?, ?)`,
		status, nextAttemptMode, time.Now().Unix(), taskID, TaskStatusCancelled, TaskStatusCompleted,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) UpdateTaskResultIfStatus(ctx context.Context, taskID, expectedStatus, nextStatus, summary string, deliverables map[string]string) (bool, error) {
	delivJSON, err := marshalJSONString(deliverables, "{}")
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, result_summary = ?, deliverables_json = ?, updated_at = ?
		WHERE id = ? AND status = ?`,
		nextStatus, summary, delivJSON, time.Now().Unix(), taskID, expectedStatus,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// FailOrphanedNeedsYouTask transitions a stranded needs_you task (whose active run is
// already dead and whose open runtime_interaction asks have expired) to failed and clears
// its active_run_id so it is never stuck in needs_you with zero open asks.
func (s *Store) FailOrphanedNeedsYouTask(ctx context.Context, taskID, summary string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, active_run_id = '', result_summary = ?, updated_at = ?
		WHERE id = ? AND status = ?`,
		TaskStatusFailed, summary, time.Now().Unix(), taskID, TaskStatusNeedsYou,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) UpdateTaskHumanDelivery(ctx context.Context, taskID, assignedBotID, summary string, deliverables map[string]string) error {
	delivJSON, err := marshalJSONString(deliverables, "{}")
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE tasks SET assigned_bot_id = ?, result_summary = ?, deliverables_json = ?, updated_at = ?
		WHERE id = ?`,
		assignedBotID, summary, delivJSON, time.Now().Unix(), taskID,
	)
	return err
}

const claimPageSize = 50

// ActiveLockCounts returns the number of currently running runs holding each resource lock key
// within scopeRoot.
func (s *Store) ActiveLockCounts(ctx context.Context, scopeRoot string) (map[string]int, error) {
	return activeLockCountsQuery(ctx, s.db, scopeRoot)
}

func activeLockCountsQuery(
	ctx context.Context,
	q interface {
		QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	},
	scopeRoot string,
) (map[string]int, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT l.lock_key, COUNT(*)
		FROM task_run_locks l
		JOIN task_runs r ON r.id = l.run_id
		WHERE r.status = ? AND l.scope_root = ?
		GROUP BY l.lock_key`,
		RunStatusRunning, scopeRoot,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int)
	for rows.Next() {
		var key string
		var cnt int
		if err := rows.Scan(&key, &cnt); err != nil {
			return nil, err
		}
		counts[key] = cnt
	}
	return counts, rows.Err()
}

func scanTaskGroup(scanner interface{ Scan(dest ...any) error }) (TaskGroup, error) {
	var (
		g             TaskGroup
		contextJSON   string
		botLimitsJSON string
	)
	err := scanner.Scan(
		&g.ID, &g.ProjectRoot, &g.Title, &g.Description, &g.Status,
		&contextJSON, &botLimitsJSON, &g.CreatedBy, &g.CreatedAt, &g.UpdatedAt,
	)
	if err != nil {
		return TaskGroup{}, err
	}
	if contextJSON != "" && contextJSON != "{}" {
		_ = json.Unmarshal([]byte(contextJSON), &g.Context)
	}
	if botLimitsJSON != "" && botLimitsJSON != "{}" {
		_ = json.Unmarshal([]byte(botLimitsJSON), &g.BotLimits)
	}
	return g, nil
}

const taskGroupSelectCols = `
	id, project_root, title, description, status, context_json, bot_limits_json, created_by, created_at, updated_at
`

func validateBotLimits(limits map[string]int) error {
	for botID, lim := range limits {
		if strings.TrimSpace(botID) == "" {
			return fmt.Errorf("bot_limits key must not be empty")
		}
		if lim < 0 {
			return fmt.Errorf("bot_limits[%q] must be >= 0 (got %d)", botID, lim)
		}
	}
	return nil
}

func (s *Store) CreateTaskGroup(ctx context.Context, g TaskGroup) (*TaskGroup, error) {
	now := time.Now().Unix()
	if strings.TrimSpace(g.ID) == "" {
		g.ID = "tg-" + uuid.NewString()[:8]
	}
	if strings.TrimSpace(g.Title) == "" {
		return nil, fmt.Errorf("task group title must not be empty")
	}
	if strings.TrimSpace(g.Status) == "" {
		g.Status = TaskGroupStatusActive
	}
	if !IsValidTaskGroupStatus(g.Status) {
		return nil, fmt.Errorf("invalid task group status %q", g.Status)
	}
	if err := validateBotLimits(g.BotLimits); err != nil {
		return nil, err
	}
	if strings.TrimSpace(g.CreatedBy) == "" {
		g.CreatedBy = "owner"
	}
	if g.CreatedAt == 0 {
		g.CreatedAt = now
	}
	g.UpdatedAt = now

	ctxJSON, err := marshalJSONString(g.Context, "{}")
	if err != nil {
		return nil, err
	}
	limitsJSON, err := marshalJSONString(g.BotLimits, "{}")
	if err != nil {
		return nil, err
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO task_groups (
			id, project_root, title, description, status, context_json, bot_limits_json, created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		g.ID, g.ProjectRoot, g.Title, g.Description, g.Status, ctxJSON, limitsJSON, g.CreatedBy, g.CreatedAt, g.UpdatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("insert task group: %w", err)
	}
	out := g
	return &out, nil
}

func (s *Store) GetTaskGroup(ctx context.Context, groupID string) (*TaskGroup, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+taskGroupSelectCols+` FROM task_groups WHERE id = ?`, groupID)
	g, err := scanTaskGroup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

func (s *Store) ListTaskGroups(ctx context.Context, f TaskGroupFilter) ([]TaskGroup, error) {
	var where []string
	var args []any

	if !f.IncludeArchived && f.Status != TaskGroupStatusArchived {
		where = append(where, "status != ?")
		args = append(args, TaskGroupStatusArchived)
	}
	switch f.Scope {
	case "global":
		where = append(where, "project_root = ''")
	case "project":
		if f.ProjectRoot != "" {
			where = append(where, "project_root = ?")
			args = append(args, f.ProjectRoot)
		} else {
			where = append(where, "project_root != ''")
		}
	default:
		if f.ProjectRoot != "" {
			where = append(where, "project_root = ?")
			args = append(args, f.ProjectRoot)
		}
	}
	if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, f.Status)
	}

	query := `SELECT ` + taskGroupSelectCols + ` FROM task_groups`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	query += ` ORDER BY created_at DESC, id DESC`
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	query += fmt.Sprintf(" LIMIT %d", limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]TaskGroup, 0)
	for rows.Next() {
		g, err := scanTaskGroup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) UpdateTaskGroup(ctx context.Context, g TaskGroup) (*TaskGroup, error) {
	if strings.TrimSpace(g.ID) == "" {
		return nil, fmt.Errorf("task group id is required")
	}
	if g.Status != "" && !IsValidTaskGroupStatus(g.Status) {
		return nil, fmt.Errorf("invalid task group status %q", g.Status)
	}
	if g.BotLimits != nil {
		if err := validateBotLimits(g.BotLimits); err != nil {
			return nil, err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `SELECT `+taskGroupSelectCols+` FROM task_groups WHERE id = ?`, g.ID)
	existing, err := scanTaskGroup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(g.Title) != "" {
		existing.Title = g.Title
	}
	if g.Description != "" {
		existing.Description = g.Description
	}
	if g.Status != "" {
		existing.Status = g.Status
	}
	if g.Context != nil {
		existing.Context = g.Context
	}
	if g.BotLimits != nil {
		existing.BotLimits = g.BotLimits
	}
	existing.UpdatedAt = time.Now().Unix()

	ctxJSON, err := marshalJSONString(existing.Context, "{}")
	if err != nil {
		return nil, err
	}
	limitsJSON, err := marshalJSONString(existing.BotLimits, "{}")
	if err != nil {
		return nil, err
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE task_groups
		SET title = ?, description = ?, status = ?, context_json = ?, bot_limits_json = ?, updated_at = ?
		WHERE id = ?`,
		existing.Title, existing.Description, existing.Status, ctxJSON, limitsJSON, existing.UpdatedAt, existing.ID,
	)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &existing, nil
}

type TaskGroupUpdate struct {
	Title       string
	Description string
	Status      string
	Context     map[string]any
	BotLimits   map[string]int
}

func statusInList(status string, allowed []string) bool {
	for _, a := range allowed {
		if status == a {
			return true
		}
	}
	return false
}

// TransitionTaskGroupStatus atomically verifies the task group's current status is in allowedFrom
// (if non-empty) and applies the requested fields inside a single SQLite transaction.
func (s *Store) TransitionTaskGroupStatus(
	ctx context.Context,
	groupID string,
	allowedFrom []string,
	patch TaskGroupUpdate,
) (*TaskGroup, error) {
	if strings.TrimSpace(groupID) == "" {
		return nil, fmt.Errorf("task group id is required")
	}
	if patch.Status != "" && !IsValidTaskGroupStatus(patch.Status) {
		return nil, fmt.Errorf("invalid task group status %q", patch.Status)
	}
	if patch.BotLimits != nil {
		if err := validateBotLimits(patch.BotLimits); err != nil {
			return nil, err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `SELECT `+taskGroupSelectCols+` FROM task_groups WHERE id = ?`, groupID)
	existing, err := scanTaskGroup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(allowedFrom) > 0 && !statusInList(existing.Status, allowedFrom) {
		return nil, fmt.Errorf("task group %q is in status %q: %w", existing.ID, existing.Status, ErrConflict)
	}

	if strings.TrimSpace(patch.Title) != "" {
		existing.Title = patch.Title
	}
	if patch.Description != "" {
		existing.Description = patch.Description
	}
	if patch.Status != "" {
		existing.Status = patch.Status
	}
	if patch.Context != nil {
		existing.Context = patch.Context
	}
	if patch.BotLimits != nil {
		existing.BotLimits = patch.BotLimits
	}
	existing.UpdatedAt = time.Now().Unix()

	ctxJSON, err := marshalJSONString(existing.Context, "{}")
	if err != nil {
		return nil, err
	}
	limitsJSON, err := marshalJSONString(existing.BotLimits, "{}")
	if err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE task_groups
		SET title = ?, description = ?, status = ?, context_json = ?, bot_limits_json = ?, updated_at = ?
		WHERE id = ?`,
		existing.Title, existing.Description, existing.Status, ctxJSON, limitsJSON, existing.UpdatedAt, existing.ID,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &existing, nil
}

// ActivateTaskGroupAndPromote atomically verifies the task group is in allowedFrom, verifies the
// exact set of root staged task IDs (when expectedTaskIDs != nil), transitions the group to active
// (optionally updating botLimits), and promotes those root staged tasks to ready in a single tx.
func (s *Store) ActivateTaskGroupAndPromote(
	ctx context.Context,
	groupID string,
	allowedFrom []string,
	botLimits map[string]int,
	expectedTaskIDs []string,
	requireNonEmpty bool,
) (*TaskGroup, []Task, error) {
	if strings.TrimSpace(groupID) == "" {
		return nil, nil, fmt.Errorf("task group id is required")
	}
	if botLimits != nil {
		if err := validateBotLimits(botLimits); err != nil {
			return nil, nil, err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `SELECT `+taskGroupSelectCols+` FROM task_groups WHERE id = ?`, groupID)
	existing, err := scanTaskGroup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if len(allowedFrom) > 0 && !statusInList(existing.Status, allowedFrom) {
		return nil, nil, fmt.Errorf("task group %q is in status %q: %w", existing.ID, existing.Status, ErrConflict)
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT `+taskSelectCols+` FROM tasks
		WHERE task_group_id = ? AND parent_id = '' AND status = ?
		ORDER BY created_at ASC, id ASC`,
		groupID, TaskStatusStaged,
	)
	if err != nil {
		return nil, nil, err
	}
	staged := make([]Task, 0)
	for rows.Next() {
		t, sErr := scanTask(rows)
		if sErr != nil {
			_ = rows.Close()
			return nil, nil, sErr
		}
		staged = append(staged, t)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	if requireNonEmpty && len(staged) == 0 {
		return nil, nil, fmt.Errorf("task group %q has no staged tasks to promote: %w", existing.ID, ErrConflict)
	}
	if expectedTaskIDs != nil {
		expectedSet := make(map[string]bool, len(expectedTaskIDs))
		for _, id := range expectedTaskIDs {
			expectedSet[id] = true
		}
		if len(staged) != len(expectedSet) {
			return nil, nil, fmt.Errorf("task group %q staged task set changed concurrently (expected %d, found %d): %w", existing.ID, len(expectedSet), len(staged), ErrConflict)
		}
		for _, t := range staged {
			if !expectedSet[t.ID] {
				return nil, nil, fmt.Errorf("task group %q contains uninspected staged task %q: %w", existing.ID, t.ID, ErrConflict)
			}
		}
	}

	now := time.Now().Unix()
	existing.Status = TaskGroupStatusActive
	if botLimits != nil {
		existing.BotLimits = botLimits
	}
	existing.UpdatedAt = now
	limitsJSON, err := marshalJSONString(existing.BotLimits, "{}")
	if err != nil {
		return nil, nil, err
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE task_groups SET status = ?, bot_limits_json = ?, updated_at = ?
		WHERE id = ?`,
		existing.Status, limitsJSON, existing.UpdatedAt, existing.ID,
	); err != nil {
		return nil, nil, err
	}

	if len(staged) > 0 {
		res, err := tx.ExecContext(ctx, `
			UPDATE tasks SET status = ?, updated_at = ?
			WHERE task_group_id = ? AND parent_id = '' AND status = ?`,
			TaskStatusReady, now, groupID, TaskStatusStaged,
		)
		if err != nil {
			return nil, nil, err
		}
		if affected, _ := res.RowsAffected(); affected != int64(len(staged)) {
			return nil, nil, fmt.Errorf("task group %q promoted %d of %d expected tasks: %w", existing.ID, affected, len(staged), ErrConflict)
		}
		for i := range staged {
			staged[i].Status = TaskStatusReady
			staged[i].UpdatedAt = now
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return &existing, staged, nil
}

// ArchiveTaskGroup atomically verifies the task group exists, matches allowedFrom (if non-empty),
// has zero non-terminal member tasks, transitions the group to archived, and cascade-archives
// all unarchived terminal member tasks in the same transaction.
func (s *Store) ArchiveTaskGroup(ctx context.Context, groupID string, allowedFrom []string) (*TaskGroup, error) {
	if strings.TrimSpace(groupID) == "" {
		return nil, fmt.Errorf("task group id is required")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `SELECT `+taskGroupSelectCols+` FROM task_groups WHERE id = ?`, groupID)
	existing, err := scanTaskGroup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(allowedFrom) > 0 && !statusInList(existing.Status, allowedFrom) {
		return nil, fmt.Errorf("task group %q is in status %q: %w", existing.ID, existing.Status, ErrConflict)
	}

	var nonTerminalCount int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM tasks
		WHERE task_group_id = ? AND status NOT IN (?, ?, ?)`,
		groupID, TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled,
	).Scan(&nonTerminalCount); err != nil {
		return nil, err
	}
	if nonTerminalCount > 0 {
		return nil, ErrGroupBusy
	}

	existing.Status = TaskGroupStatusArchived
	existing.UpdatedAt = time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `
		UPDATE task_groups SET status = ?, updated_at = ?
		WHERE id = ?`,
		existing.Status, existing.UpdatedAt, existing.ID,
	); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks SET archived = 1, updated_at = ?
		WHERE task_group_id = ? AND archived = 0 AND status IN (?, ?, ?)`,
		existing.UpdatedAt, existing.ID,
		TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &existing, nil
}

// PromoteDraftGroupTasks atomically promotes only root staged tasks belonging to groupID
// (WHERE task_group_id = ? AND parent_id = '' AND status = 'staged') to ready, strictly
// isolating them from bot-emitted staged child tasks (parent_id != '').
func (s *Store) PromoteDraftGroupTasks(ctx context.Context, groupID string) ([]Task, error) {
	if strings.TrimSpace(groupID) == "" {
		return nil, fmt.Errorf("task group id is required")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
		SELECT `+taskSelectCols+` FROM tasks
		WHERE task_group_id = ? AND parent_id = '' AND status = ?
		ORDER BY created_at ASC, id ASC`,
		groupID, TaskStatusStaged,
	)
	if err != nil {
		return nil, err
	}
	staged := make([]Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		staged = append(staged, t)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	now := time.Now().Unix()
	if len(staged) > 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET status = ?, updated_at = ?
			WHERE task_group_id = ? AND parent_id = '' AND status = ?`,
			TaskStatusReady, now, groupID, TaskStatusStaged,
		); err != nil {
			return nil, err
		}
		for i := range staged {
			staged[i].Status = TaskStatusReady
			staged[i].UpdatedAt = now
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return staged, nil
}

// ClaimNextReady atomically finds the oldest ready task eligible for (scopeRoot, bot, accepts),
// verifies bot trust and enabled state (when bot.ConfigHash is populated), checks Task Group
// status and per-group bot_limits, checks all depends_on tasks are completed, verifies bot
// maxConcurrency and cross-bot resource locks, paginates without head-of-line starvation,
// marks the task running, inserts TaskRun + task_run_locks rows, and commits.
func (s *Store) ClaimNextReady(
	ctx context.Context,
	scopeRoot string,
	isGlobalBot bool,
	bot BotSpec,
	groupID string,
	accepts []string,
) (*Task, *TaskRun, error) {
	if len(accepts) == 0 || !bot.DefaultEnabled() {
		return nil, nil, nil
	}
	if bot.ConfigHash != "" {
		if (isGlobalBot && bot.ScopeRoot != "") || (!isGlobalBot && bot.ScopeRoot != scopeRoot) {
			return nil, nil, nil
		}
	}
	maxConcurrency := bot.Budget.EffectiveConcurrency()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Re-verify bot trust and enabled state atomically inside the claim transaction when
	// ConfigHash is populated (always true for registry-loaded bots). This closes the
	// TOCTOU race between Manager.trustStateForBot and ClaimNextReady (e.g. concurrent
	// SetBotEnabled(false) or trust revocation).
	if bot.ConfigHash != "" {
		var (
			trustedHash string
			enabledInt  int
		)
		err = tx.QueryRowContext(ctx, `
			SELECT trusted_hash, enabled FROM bot_trust
			WHERE scope_root = ? AND bot_id = ?`,
			bot.ScopeRoot, bot.ID,
		).Scan(&trustedHash, &enabledInt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, nil
		}
		if err != nil {
			return nil, nil, err
		}
		if trustedHash != bot.ConfigHash || enabledInt == 0 {
			return nil, nil, nil
		}
	}

	// Check current active runs for this bot (within scope if project bot, or globally if global bot).
	var activeCount int
	if isGlobalBot {
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_runs WHERE bot_id = ? AND status = ?`, bot.ID, RunStatusRunning).Scan(&activeCount)
	} else {
		err = tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM task_runs r
			JOIN tasks t ON t.id = r.task_id
			WHERE r.bot_id = ? AND r.status = ? AND t.project_root = ?`,
			bot.ID, RunStatusRunning, scopeRoot,
		).Scan(&activeCount)
	}
	if err != nil {
		return nil, nil, err
	}
	if activeCount >= maxConcurrency {
		return nil, nil, nil
	}

	activeLocks, err := activeLockCountsQuery(ctx, tx, scopeRoot)
	if err != nil {
		return nil, nil, err
	}

	placeholders := make([]string, len(accepts))
	baseArgs := make([]any, 0, len(accepts)+4)
	baseArgs = append(baseArgs, TaskStatusReady)
	for i, a := range accepts {
		placeholders[i] = "?"
		baseArgs = append(baseArgs, a)
	}
	baseArgs = append(baseArgs, bot.ID)

	baseWhere := `archived = 0 AND status = ? AND type IN (` + strings.Join(placeholders, ",") + `) AND (target_bot_id = '' OR target_bot_id = ?)`
	if !isGlobalBot {
		baseWhere += ` AND project_root = ?`
		baseArgs = append(baseArgs, scopeRoot)
	} else if scopeRoot == "" {
		// Global bots may claim global tasks or project tasks where no project bot claimed them.
		// Manager passes scopeRoot="" for global tasks specifically, or a projectRoot fallback.
		baseWhere += ` AND project_root = ''`
	} else {
		baseWhere += ` AND project_root = ?`
		baseArgs = append(baseArgs, scopeRoot)
	}

	groupCache := make(map[string]*TaskGroup)
	groupLoaded := make(map[string]bool)
	groupBotRunning := make(map[string]int)
	groupBotRunningLoaded := make(map[string]bool)

	var (
		chosen       *Task
		chosenLocks  []ResolvedLock
		firstLockErr *TaskLockResolutionError
		hasCursor    bool
		lastCreated  int64
		lastID       string
	)

	for {
		query := `SELECT ` + taskSelectCols + ` FROM tasks WHERE ` + baseWhere
		args := make([]any, 0, len(baseArgs)+3)
		args = append(args, baseArgs...)
		if hasCursor {
			query += ` AND (created_at > ? OR (created_at = ? AND id > ?))`
			args = append(args, lastCreated, lastCreated, lastID)
		}
		query += fmt.Sprintf(` ORDER BY created_at ASC, id ASC LIMIT %d`, claimPageSize)

		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, nil, err
		}
		candidates := make([]Task, 0, claimPageSize)
		for rows.Next() {
			t, err := scanTask(rows)
			if err != nil {
				_ = rows.Close()
				return nil, nil, err
			}
			candidates = append(candidates, t)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
		if len(candidates) == 0 {
			break
		}

		for i := range candidates {
			c := candidates[i]

			var groupCtx map[string]any
			if c.TaskGroupID != "" {
				if !groupLoaded[c.TaskGroupID] {
					row := tx.QueryRowContext(ctx, `SELECT `+taskGroupSelectCols+` FROM task_groups WHERE id = ?`, c.TaskGroupID)
					tg, gErr := scanTaskGroup(row)
					if errors.Is(gErr, sql.ErrNoRows) {
						groupCache[c.TaskGroupID] = nil
					} else if gErr != nil {
						return nil, nil, gErr
					} else {
						groupCache[c.TaskGroupID] = &tg
					}
					groupLoaded[c.TaskGroupID] = true
				}
				tg := groupCache[c.TaskGroupID]
				if tg == nil || tg.Status != TaskGroupStatusActive {
					continue
				}
				if limit, hasLimit := tg.BotLimits[bot.ID]; hasLimit {
					effLimit := limit
					if effLimit < 0 {
						effLimit = 0
					}
					if effLimit > maxConcurrency {
						effLimit = maxConcurrency
					}
					if !groupBotRunningLoaded[c.TaskGroupID] {
						var cnt int
						if err := tx.QueryRowContext(ctx, `
							SELECT COUNT(*) FROM task_runs r
							JOIN tasks t ON t.id = r.task_id
							WHERE r.bot_id = ? AND r.status = ? AND t.task_group_id = ?`,
							bot.ID, RunStatusRunning, c.TaskGroupID,
						).Scan(&cnt); err != nil {
							return nil, nil, err
						}
						groupBotRunning[c.TaskGroupID] = cnt
						groupBotRunningLoaded[c.TaskGroupID] = true
					}
					if groupBotRunning[c.TaskGroupID] >= effLimit {
						continue
					}
				}
				groupCtx = tg.Context
			}

			ready, err := depsAllCompletedTx(ctx, tx, c.DependsOn, c.DependsMode)
			if err != nil {
				return nil, nil, err
			}
			if !ready {
				continue
			}

			locks, lockErr := ResolveTaskLocks(bot, c, groupCtx)
			if lockErr != nil {
				if firstLockErr == nil {
					firstLockErr = &TaskLockResolutionError{
						TaskID:      c.ID,
						TaskType:    c.Type,
						TargetBotID: c.TargetBotID,
						BotID:       bot.ID,
						Err:         lockErr,
					}
				}
				continue
			}
			blockedByLock := false
			for _, lk := range locks {
				if activeLocks[lk.Key] >= lk.Limit {
					blockedByLock = true
					break
				}
			}
			if blockedByLock {
				continue
			}

			chosen = &c
			chosenLocks = locks
			break
		}

		if chosen != nil || len(candidates) < claimPageSize {
			break
		}
		last := candidates[len(candidates)-1]
		hasCursor = true
		lastCreated = last.CreatedAt
		lastID = last.ID
	}

	if chosen == nil {
		if firstLockErr != nil {
			return nil, nil, firstLockErr
		}
		return nil, nil, nil
	}

	var prevAttempts int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_runs WHERE task_id = ?`, chosen.ID).Scan(&prevAttempts); err != nil {
		return nil, nil, err
	}

	now := time.Now().Unix()
	run := TaskRun{
		ID:        "run-" + uuid.NewString()[:8],
		TaskID:    chosen.ID,
		BotID:     bot.ID,
		Attempt:   prevAttempts + 1,
		Status:    RunStatusRunning,
		StartedAt: now,
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO task_runs (id, task_id, bot_id, attempt, status, started_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		run.ID, run.TaskID, run.BotID, run.Attempt, run.Status, run.StartedAt,
	)
	if err != nil {
		return nil, nil, err
	}

	for _, lk := range chosenLocks {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO task_run_locks (run_id, scope_root, lock_key)
			VALUES (?, ?, ?)`,
			run.ID, scopeRoot, lk.Key,
		); err != nil {
			return nil, nil, err
		}
	}

	chosen.Status = TaskStatusRunning
	chosen.AssignedBotID = bot.ID
	chosen.ActiveRunID = run.ID
	if groupID != "" {
		chosen.GroupID = groupID
	}
	chosen.UpdatedAt = now

	_, err = tx.ExecContext(ctx, `
		UPDATE tasks SET status = ?, assigned_bot_id = ?, active_run_id = ?, group_id = ?, next_attempt_mode = '', resume_note = '', updated_at = ?
		WHERE id = ?`,
		chosen.Status, chosen.AssignedBotID, chosen.ActiveRunID, chosen.GroupID, chosen.UpdatedAt, chosen.ID,
	)
	if err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return chosen, &run, nil
}

// QueueTaskForResume atomically verifies the task is not running, gate_checking, or already
// queued as ready, then transitions it to ready with next_attempt_mode='resume', bot affinity,
// and an optional operator resume note while clearing staged children and open asks.
func (s *Store) QueueTaskForResume(ctx context.Context, taskID, botID, note string) (*Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = ?`, taskID)
	t, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if t.Status == TaskStatusRunning || t.Status == TaskStatusGateChecking || t.Status == TaskStatusReady {
		return nil, ErrConflict
	}

	now := time.Now().Unix()
	t.Status = TaskStatusReady
	t.NextAttemptMode = RetryStrategyResume
	t.ResumeNote = strings.TrimSpace(note)
	if botID != "" {
		t.TargetBotID = botID
		t.AssignedBotID = botID
	}
	t.ActiveRunID = ""
	t.ResultSummary = ""
	t.Deliverables = nil
	t.Archived = false
	t.UpdatedAt = now

	_, err = tx.ExecContext(ctx, `
		UPDATE tasks
		SET status = ?, next_attempt_mode = ?, resume_note = ?, target_bot_id = ?, assigned_bot_id = ?,
		    active_run_id = '', result_summary = '', deliverables_json = '{}', archived = 0, updated_at = ?
		WHERE id = ?`,
		t.Status, t.NextAttemptMode, t.ResumeNote, t.TargetBotID, t.AssignedBotID, t.UpdatedAt, t.ID,
	)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks SET status = ?, superseded = 1, updated_at = ?
		WHERE parent_id = ? AND status = ?`,
		TaskStatusCancelled, now, t.ID, TaskStatusStaged,
	); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE task_asks SET status = ?, resolved_at = ?
		WHERE task_id = ? AND status = ?`,
		AskStatusExpired, now, t.ID, AskStatusOpen,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &t, nil
}

type sqlQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// AreDependenciesCompleted reports whether all dependencies for a task are satisfied
// under the given dependsMode ("task" or "chain").
func (s *Store) AreDependenciesCompleted(ctx context.Context, deps []string, dependsMode string) (bool, error) {
	return depsAllCompletedQuery(ctx, s.db, deps, dependsMode)
}

func depsAllCompletedTx(ctx context.Context, tx *sql.Tx, deps []string, dependsMode string) (bool, error) {
	return depsAllCompletedQuery(ctx, tx, deps, dependsMode)
}

func depsAllCompletedQuery(ctx context.Context, q sqlQueryer, deps []string, dependsMode string) (bool, error) {
	if len(deps) == 0 {
		return true, nil
	}
	chainMode := strings.EqualFold(strings.TrimSpace(dependsMode), DependsModeChain)
	for _, depID := range deps {
		if !chainMode {
			var status string
			err := q.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id = ?`, depID).Scan(&status)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			if status != TaskStatusCompleted {
				return false, nil
			}
			continue
		}

		// Chain-aware mode: hold dependent task until the entire causal subtree rooted at depID
		// reaches successful terminal completion with zero open asks. Superseded staged children
		// cancelled during a prior retry attempt are ignored (unless they somehow have an open ask),
		// while any open ask or active, failed, or non-superseded cancelled descendant blocks unlocking.
		rows, err := q.QueryContext(ctx, `
			WITH RECURSIVE subtree(id, status, superseded) AS (
				SELECT id, status, superseded FROM tasks WHERE id = ?
				UNION ALL
				SELECT t.id, t.status, t.superseded
				FROM tasks t
				JOIN subtree s ON t.parent_id = s.id
			)
			SELECT s.id, s.status, s.superseded,
				EXISTS (
					SELECT 1 FROM task_asks a
					WHERE a.task_id = s.id AND a.status = ?
				) AS has_open_ask
			FROM subtree s`, depID, AskStatusOpen)
		if err != nil {
			return false, err
		}
		rootFound := false
		chainOK := true
		for rows.Next() {
			var (
				id            string
				status        string
				supersededInt int
				hasOpenAskInt int
			)
			if scanErr := rows.Scan(&id, &status, &supersededInt, &hasOpenAskInt); scanErr != nil {
				_ = rows.Close()
				return false, scanErr
			}
			if hasOpenAskInt != 0 {
				chainOK = false
				break
			}
			if id == depID {
				rootFound = true
				if status != TaskStatusCompleted {
					chainOK = false
					break
				}
				continue
			}
			if status == TaskStatusCompleted {
				continue
			}
			if status == TaskStatusCancelled && supersededInt != 0 {
				continue
			}
			chainOK = false
			break
		}
		rowErr := rows.Err()
		_ = rows.Close()
		if rowErr != nil {
			return false, rowErr
		}
		if !rootFound || !chainOK {
			return false, nil
		}
	}
	return true, nil
}

func (s *Store) ListStagedChildren(ctx context.Context, parentTaskID string) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE parent_id = ? AND status = ? ORDER BY created_at ASC`, parentTaskID, TaskStatusStaged)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) PromoteStagedChildren(ctx context.Context, parentTaskID string, statusByChildID map[string]string) ([]Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE parent_id = ? AND status = ? ORDER BY created_at ASC`, parentTaskID, TaskStatusStaged)
	if err != nil {
		return nil, err
	}
	staged := make([]Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		staged = append(staged, t)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	now := time.Now().Unix()
	promoted := make([]Task, 0, len(staged))
	for _, t := range staged {
		nextStatus := TaskStatusReady
		if st, ok := statusByChildID[t.ID]; ok && st != "" {
			nextStatus = st
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status = ?, updated_at = ? WHERE id = ?`, nextStatus, now, t.ID); err != nil {
			return nil, err
		}
		t.Status = nextStatus
		t.UpdatedAt = now
		promoted = append(promoted, t)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return promoted, nil
}

func (s *Store) CancelStagedChildren(ctx context.Context, parentTaskID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, superseded = 1, updated_at = ? WHERE parent_id = ? AND status = ?`,
		TaskStatusCancelled, time.Now().Unix(), parentTaskID, TaskStatusStaged,
	)
	return err
}

func (s *Store) AppendEvent(ctx context.Context, ev TaskEvent) (*TaskEvent, error) {
	now := time.Now().Unix()
	if ev.CreatedAt == 0 {
		ev.CreatedAt = now
	}
	detailJSON := ""
	if len(ev.Detail) > 0 {
		b, err := json.Marshal(ev.Detail)
		if err != nil {
			b = []byte(`{"error":"marshal_failed"}`)
		}
		if len(b) > MaxEventDetailBytes {
			// Truncate safely while preserving valid JSON.
			truncPayload, _ := json.Marshal(map[string]any{
				"truncated": true,
				"preview":   truncateUTF8(string(b), MaxEventDetailBytes-128),
			})
			detailJSON = string(truncPayload)
		} else {
			detailJSON = string(b)
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var maxSeq int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM task_events WHERE task_id = ?`, ev.TaskID).Scan(&maxSeq); err != nil {
		return nil, err
	}
	ev.Seq = maxSeq + 1
	res, err := tx.ExecContext(ctx, `
		INSERT INTO task_events (task_id, run_id, seq, kind, summary, detail_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		ev.TaskID, ev.RunID, ev.Seq, ev.Kind, truncateUTF8(ev.Summary, 512), detailJSON, ev.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	ev.ID = id
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if detailJSON != "" {
		ev.Detail = nil
		_ = json.Unmarshal([]byte(detailJSON), &ev.Detail)
	}
	return &ev, nil
}

func (s *Store) ListEvents(ctx context.Context, taskID string, limit int) ([]TaskEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, task_id, run_id, seq, kind, summary, detail_json, created_at
		FROM task_events WHERE task_id = ? ORDER BY seq ASC LIMIT ?`, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TaskEvent, 0)
	for rows.Next() {
		var (
			ev         TaskEvent
			detailJSON string
		)
		if err := rows.Scan(&ev.ID, &ev.TaskID, &ev.RunID, &ev.Seq, &ev.Kind, &ev.Summary, &detailJSON, &ev.CreatedAt); err != nil {
			return nil, err
		}
		if detailJSON != "" {
			_ = json.Unmarshal([]byte(detailJSON), &ev.Detail)
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// GetLatestEventByKind returns the most recent event of the given kind for taskID
// ordered by seq DESC, id DESC, or ErrNotFound if no matching event exists.
func (s *Store) GetLatestEventByKind(ctx context.Context, taskID, kind string) (*TaskEvent, error) {
	var (
		ev         TaskEvent
		detailJSON string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, task_id, run_id, seq, kind, summary, detail_json, created_at
		FROM task_events
		WHERE task_id = ? AND kind = ?
		ORDER BY seq DESC, id DESC
		LIMIT 1`, taskID, kind).Scan(
		&ev.ID, &ev.TaskID, &ev.RunID, &ev.Seq, &ev.Kind, &ev.Summary, &detailJSON, &ev.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if detailJSON != "" {
		_ = json.Unmarshal([]byte(detailJSON), &ev.Detail)
	}
	return &ev, nil
}

func (s *Store) CreateAsk(ctx context.Context, ask TaskAsk) (*TaskAsk, error) {
	now := time.Now().Unix()
	if strings.TrimSpace(ask.ID) == "" {
		ask.ID = "ask-" + uuid.NewString()[:8]
	}
	if strings.TrimSpace(ask.Status) == "" {
		ask.Status = AskStatusOpen
	}
	if ask.CreatedAt == 0 {
		ask.CreatedAt = now
	}
	optsJSON, err := marshalJSONString(ask.Options, "[]")
	if err != nil {
		return nil, err
	}
	ctxJSON, err := marshalJSONString(ask.Context, "{}")
	if err != nil {
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO task_asks (id, task_id, run_id, kind, prompt, options_json, context_json, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ask.ID, ask.TaskID, ask.RunID, ask.Kind, ask.Prompt, optsJSON, ctxJSON, ask.Status, ask.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	out := ask
	return &out, nil
}

func scanAsk(scanner interface{ Scan(dest ...any) error }) (TaskAsk, error) {
	var (
		a        TaskAsk
		optsJSON string
		ctxJSON  string
		resJSON  string
	)
	err := scanner.Scan(&a.ID, &a.TaskID, &a.RunID, &a.Kind, &a.Prompt, &optsJSON, &ctxJSON, &a.Status, &resJSON, &a.ResolvedBy, &a.CreatedAt, &a.ResolvedAt)
	if err != nil {
		return TaskAsk{}, err
	}
	if optsJSON != "" && optsJSON != "[]" {
		_ = json.Unmarshal([]byte(optsJSON), &a.Options)
	}
	if ctxJSON != "" && ctxJSON != "{}" {
		_ = json.Unmarshal([]byte(ctxJSON), &a.Context)
	}
	if resJSON != "" {
		_ = json.Unmarshal([]byte(resJSON), &a.Resolution)
	}
	return a, nil
}

func (s *Store) GetAsk(ctx context.Context, askID string) (*TaskAsk, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, task_id, run_id, kind, prompt, options_json, context_json, status, resolution_json, resolved_by, created_at, resolved_at
		FROM task_asks WHERE id = ?`, askID)
	a, err := scanAsk(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *Store) ListAsksByTask(ctx context.Context, taskID string) ([]TaskAsk, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, task_id, run_id, kind, prompt, options_json, context_json, status, resolution_json, resolved_by, created_at, resolved_at
		FROM task_asks WHERE task_id = ? ORDER BY created_at ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TaskAsk, 0)
	for rows.Next() {
		a, err := scanAsk(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) CountOpenAsksForTask(ctx context.Context, taskID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM task_asks WHERE task_id = ? AND status = ?`,
		taskID, AskStatusOpen,
	).Scan(&count)
	return count, err
}

func (s *Store) CountNeedsYou(ctx context.Context) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	var openAsks int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM task_asks a
		JOIN tasks t ON t.id = a.task_id
		WHERE a.status = ? AND t.archived = 0`,
		AskStatusOpen,
	).Scan(&openAsks); err != nil {
		return 0, err
	}
	var pendingGroups int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM task_groups WHERE status = ?`,
		TaskGroupStatusPendingApproval,
	).Scan(&pendingGroups); err != nil {
		return 0, err
	}
	return openAsks + pendingGroups, nil
}

func (s *Store) ListOpenAsks(ctx context.Context, projectRoot string) ([]TaskAsk, error) {
	query := `
		SELECT a.id, a.task_id, a.run_id, a.kind, a.prompt, a.options_json, a.context_json, a.status, a.resolution_json, a.resolved_by, a.created_at, a.resolved_at
		FROM task_asks a
		JOIN tasks t ON t.id = a.task_id
		WHERE a.status = ? AND t.archived = 0`
	args := []any{AskStatusOpen}
	if projectRoot != "" {
		query += ` AND t.project_root = ?`
		args = append(args, projectRoot)
	}
	query += ` ORDER BY a.created_at ASC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TaskAsk, 0)
	for rows.Next() {
		a, err := scanAsk(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) ResolveAsk(ctx context.Context, askID, resolvedBy string, resolution map[string]any) (*TaskAsk, error) {
	resJSON, err := marshalJSONString(resolution, "{}")
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	res, err := s.db.ExecContext(ctx, `
		UPDATE task_asks SET status = ?, resolution_json = ?, resolved_by = ?, resolved_at = ?
		WHERE id = ? AND status = ?`,
		AskStatusResolved, resJSON, resolvedBy, now, askID, AskStatusOpen,
	)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, ErrNotFound
	}
	return s.GetAsk(ctx, askID)
}

func (s *Store) ExpireAsk(ctx context.Context, askID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE task_asks SET status = ?, resolved_at = ? WHERE id = ? AND status = ?`,
		AskStatusExpired, time.Now().Unix(), askID, AskStatusOpen,
	)
	return err
}

func (s *Store) ExpireOpenAsksForTask(ctx context.Context, taskID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE task_asks SET status = ?, resolved_at = ? WHERE task_id = ? AND status = ?`,
		AskStatusExpired, time.Now().Unix(), taskID, AskStatusOpen,
	)
	return err
}

func (s *Store) UpsertBotTrust(ctx context.Context, rec BotTrustRecord) error {
	if rec.TrustedAt == 0 {
		rec.TrustedAt = time.Now().Unix()
	}
	if rec.TrustedBy == "" {
		rec.TrustedBy = "owner"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO bot_trust (scope_root, bot_id, trusted_hash, enabled, trusted_by, trusted_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope_root, bot_id) DO UPDATE SET
			trusted_hash = excluded.trusted_hash,
			enabled = excluded.enabled,
			trusted_by = excluded.trusted_by,
			trusted_at = excluded.trusted_at`,
		rec.ScopeRoot, rec.BotID, rec.TrustedHash, boolToInt(rec.Enabled), rec.TrustedBy, rec.TrustedAt,
	)
	return err
}

func (s *Store) SetBotEnabled(ctx context.Context, scopeRoot, botID string, enabled bool) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE bot_trust SET enabled = ? WHERE scope_root = ? AND bot_id = ?`,
		boolToInt(enabled), scopeRoot, botID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetBotTrust(ctx context.Context, scopeRoot, botID string) (*BotTrustRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT scope_root, bot_id, trusted_hash, enabled, trusted_by, trusted_at
		FROM bot_trust WHERE scope_root = ? AND bot_id = ?`, scopeRoot, botID)
	var (
		rec        BotTrustRecord
		enabledInt int
	)
	err := row.Scan(&rec.ScopeRoot, &rec.BotID, &rec.TrustedHash, &enabledInt, &rec.TrustedBy, &rec.TrustedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rec.Enabled = enabledInt != 0
	return &rec, nil
}

func (s *Store) ListKnownProjectRoots(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT project_root FROM (
			SELECT project_root FROM tasks WHERE project_root != ''
			UNION
			SELECT scope_root AS project_root FROM bot_trust WHERE scope_root != ''
			UNION
			SELECT project_root FROM task_groups WHERE project_root != ''
		) ORDER BY project_root ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) GetCronCursor(ctx context.Context, scopeRoot, botID, triggerID string) (*CronCursor, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT scope_root, bot_id, trigger_id, last_fired_at, last_task_id
		FROM cron_cursors WHERE scope_root = ? AND bot_id = ? AND trigger_id = ?`,
		scopeRoot, botID, triggerID)
	var c CronCursor
	err := row.Scan(&c.ScopeRoot, &c.BotID, &c.TriggerID, &c.LastFiredAt, &c.LastTaskID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *Store) UpsertCronCursor(ctx context.Context, c CronCursor) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO cron_cursors (scope_root, bot_id, trigger_id, last_fired_at, last_task_id)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(scope_root, bot_id, trigger_id) DO UPDATE SET
			last_fired_at = excluded.last_fired_at,
			last_task_id = excluded.last_task_id`,
		c.ScopeRoot, c.BotID, c.TriggerID, c.LastFiredAt, c.LastTaskID,
	)
	return err
}

func (s *Store) RecoverInterruptedRuns(ctx context.Context) ([]TaskRun, error) {
	return s.RecoverInterruptedRunsExcept(ctx, nil)
}

func (s *Store) RecoverInterruptedRunsExcept(ctx context.Context, keepRunIDs map[string]bool) ([]TaskRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
		SELECT `+taskRunSelectCols+`
		FROM task_runs WHERE status = ?`, RunStatusRunning)
	if err != nil {
		return nil, err
	}
	stale := make([]TaskRun, 0)
	keptTasks := make(map[string]bool)
	for rows.Next() {
		r, err := scanTaskRun(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		if keepRunIDs[r.ID] {
			keptTasks[r.TaskID] = true
			continue
		}
		stale = append(stale, r)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	now := time.Now().Unix()
	for i := range stale {
		stale[i].Status = RunStatusInterrupted
		stale[i].ErrorMsg = "agent-server restarted mid-run"
		stale[i].FinishedAt = now
		if _, err := tx.ExecContext(ctx, `UPDATE task_runs SET status = ?, error_msg = ?, finished_at = ? WHERE id = ?`,
			stale[i].Status, stale[i].ErrorMsg, now, stale[i].ID); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_run_locks WHERE run_id = ?`, stale[i].ID); err != nil {
			return nil, err
		}
		if !keptTasks[stale[i].TaskID] {
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status = ?, active_run_id = '', updated_at = ? WHERE id = ? AND status IN (?, ?)`,
				TaskStatusFailed, now, stale[i].TaskID, TaskStatusRunning, TaskStatusGateChecking); err != nil {
				return nil, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return stale, nil
}

func (s *Store) ListWorktreeRecords(ctx context.Context, projectRoot string) ([]protocol.WorktreeInfo, error) {
	query := `
		SELECT r.task_id, t.title, t.status, r.bot_id, t.project_root, r.worktree_path, r.branch_name, r.started_at
		FROM task_runs r
		JOIN tasks t ON t.id = r.task_id
		WHERE r.worktree_path != ''`
	args := make([]any, 0, 1)
	if projectRoot != "" {
		query += ` AND t.project_root = ?`
		args = append(args, projectRoot)
	}
	// Prefer non-inherited owner runs first so child inherit_worktree runs do not mask owner metadata.
	query += ` ORDER BY r.worktree_inherited ASC, r.started_at DESC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := make(map[string]bool)
	out := make([]protocol.WorktreeInfo, 0)
	for rows.Next() {
		var w protocol.WorktreeInfo
		if err := rows.Scan(&w.TaskID, &w.TaskTitle, &w.TaskStatus, &w.BotID, &w.ProjectRoot, &w.WorktreePath, &w.BranchName, &w.CreatedAt); err != nil {
			return nil, err
		}
		if seen[w.WorktreePath] {
			continue
		}
		seen[w.WorktreePath] = true
		_, statErr := os.Stat(w.WorktreePath)
		w.ExistsOnDisk = statErr == nil
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) GetMetrics(ctx context.Context, machineID, projectRoot string, windowHours int) (*protocol.TaskMetricsResponse, error) {
	since := int64(0)
	if windowHours > 0 {
		since = time.Now().Add(-time.Duration(windowHours) * time.Hour).Unix()
	}
	resp := &protocol.TaskMetricsResponse{
		MachineID:   machineID,
		ProjectRoot: projectRoot,
		ByBot:       make(map[string]int),
		ByStatus:    make(map[string]int),
	}

	where := []string{"1=1"}
	args := make([]any, 0, 2)
	if projectRoot != "" {
		where = append(where, "project_root = ?")
		args = append(args, projectRoot)
	}
	if since > 0 {
		where = append(where, "created_at >= ?")
		args = append(args, since)
	}

	rows, err := s.db.QueryContext(ctx, `SELECT status, assigned_bot_id, archived FROM tasks WHERE `+strings.Join(where, " AND "), args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var status, botID string
		var archived int
		if err := rows.Scan(&status, &botID, &archived); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if archived != 0 {
			resp.ArchivedCount++
			continue
		}
		resp.TotalTasks++
		resp.ByStatus[status]++
		if botID != "" {
			resp.ByBot[botID]++
		}
		switch status {
		case TaskStatusCompleted:
			resp.CompletedTasks++
		case TaskStatusFailed:
			resp.FailedTasks++
		case TaskStatusCancelled:
			resp.CancelledTasks++
		case TaskStatusRunning, TaskStatusGateChecking:
			resp.RunningTasks++
		case TaskStatusReady, TaskStatusPendingApproval, TaskStatusStaged:
			resp.QueuedTasks++
		case TaskStatusNeedsYou:
			resp.NeedsYouTasks++
		}
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	denom := resp.CompletedTasks + resp.FailedTasks
	if denom > 0 {
		resp.SuccessRatePct = float64(resp.CompletedTasks) * 100.0 / float64(denom)
	}

	// Average run duration over finished runs.
	runWhere := []string{"r.finished_at > r.started_at"}
	runArgs := make([]any, 0, 2)
	if projectRoot != "" {
		runWhere = append(runWhere, "t.project_root = ?")
		runArgs = append(runArgs, projectRoot)
	}
	if since > 0 {
		runWhere = append(runWhere, "r.started_at >= ?")
		runArgs = append(runArgs, since)
	}
	var avgDur sql.NullFloat64
	if err := s.db.QueryRowContext(ctx, `
		SELECT AVG(r.finished_at - r.started_at) FROM task_runs r
		JOIN tasks t ON t.id = r.task_id
		WHERE `+strings.Join(runWhere, " AND "), runArgs...).Scan(&avgDur); err == nil && avgDur.Valid {
		resp.AvgDurationSec = avgDur.Float64
	}

	// Gate block rate from task_events.
	evWhere := []string{"e.kind = 'gate'"}
	evArgs := make([]any, 0, 2)
	if projectRoot != "" {
		evWhere = append(evWhere, "t.project_root = ?")
		evArgs = append(evArgs, projectRoot)
	}
	if since > 0 {
		evWhere = append(evWhere, "e.created_at >= ?")
		evArgs = append(evArgs, since)
	}
	evRows, err := s.db.QueryContext(ctx, `
		SELECT e.summary FROM task_events e
		JOIN tasks t ON t.id = e.task_id
		WHERE `+strings.Join(evWhere, " AND "), evArgs...)
	if err == nil {
		for evRows.Next() {
			var summary string
			if evRows.Scan(&summary) == nil {
				lower := strings.ToLower(summary)
				if strings.Contains(lower, "passed") {
					resp.GateRuns++
				} else if strings.Contains(lower, "failed") {
					resp.GateRuns++
					resp.GateFailures++
				}
			}
		}
		_ = evRows.Close()
	}
	if resp.GateRuns > 0 {
		resp.GateBlockPct = float64(resp.GateFailures) * 100.0 / float64(resp.GateRuns)
	}

	return resp, nil
}

func archiveCutoff(olderThanHours int) (int64, bool) {
	if olderThanHours > 0 {
		return time.Now().Add(-time.Duration(olderThanHours) * time.Hour).Unix(), true
	}
	return 0, false
}

// ListArchivableTaskGroupIDs returns IDs of non-archived, non-draft, non-pending_approval
// task groups in scope that have at least one task, zero non-terminal tasks, and (when
// olderThanHours > 0) whose group and member tasks were all last updated at or before the cutoff.
func (s *Store) ListArchivableTaskGroupIDs(ctx context.Context, projectRoot string, olderThanHours int) ([]string, error) {
	cutoff, applyCutoff := archiveCutoff(olderThanHours)
	args := []any{
		TaskGroupStatusArchived,
		TaskGroupStatusDraft,
		TaskGroupStatusPendingApproval,
		TaskStatusCompleted,
		TaskStatusFailed,
		TaskStatusCancelled,
	}
	where := `g.status NOT IN (?, ?, ?)
		AND EXISTS (SELECT 1 FROM tasks t WHERE t.task_group_id = g.id)
		AND NOT EXISTS (
			SELECT 1 FROM tasks t
			WHERE t.task_group_id = g.id
			  AND t.status NOT IN (?, ?, ?)
		)`
	if projectRoot != "" {
		where += ` AND g.project_root = ?`
		args = append(args, projectRoot)
	}
	if applyCutoff {
		where += ` AND g.updated_at <= ? AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.task_group_id = g.id AND t.updated_at > ?)`
		args = append(args, cutoff, cutoff)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT g.id FROM task_groups g WHERE `+where+` ORDER BY g.created_at ASC, g.id ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// ArchiveDoneTaskGroup atomically verifies that groupID is a non-archived active/paused task group
// with at least one task, zero non-terminal tasks, and (when olderThanHours > 0) all timestamps
// at or before the cutoff, then archives the group and cascade-archives all unarchived terminal
// member tasks in the same transaction.
func (s *Store) ArchiveDoneTaskGroup(ctx context.Context, groupID string, olderThanHours int) (*TaskGroup, int, bool, error) {
	if strings.TrimSpace(groupID) == "" {
		return nil, 0, false, nil
	}
	cutoff, applyCutoff := archiveCutoff(olderThanHours)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, false, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `SELECT `+taskGroupSelectCols+` FROM task_groups WHERE id = ?`, groupID)
	existing, err := scanTaskGroup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	if existing.Status == TaskGroupStatusArchived ||
		existing.Status == TaskGroupStatusDraft ||
		existing.Status == TaskGroupStatusPendingApproval {
		return nil, 0, false, nil
	}

	var totalCount, nonTerminalCount int
	var maxUpdatedAt int64
	if err := tx.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN status NOT IN (?, ?, ?) THEN 1 ELSE 0 END), 0),
			COALESCE(MAX(updated_at), 0)
		FROM tasks
		WHERE task_group_id = ?`,
		TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled, groupID,
	).Scan(&totalCount, &nonTerminalCount, &maxUpdatedAt); err != nil {
		return nil, 0, false, err
	}
	if totalCount == 0 || nonTerminalCount > 0 {
		return nil, 0, false, nil
	}
	if applyCutoff && (existing.UpdatedAt > cutoff || maxUpdatedAt > cutoff) {
		return nil, 0, false, nil
	}

	now := time.Now().Unix()
	existing.Status = TaskGroupStatusArchived
	existing.UpdatedAt = now
	if _, err := tx.ExecContext(ctx, `
		UPDATE task_groups SET status = ?, updated_at = ?
		WHERE id = ?`,
		existing.Status, existing.UpdatedAt, existing.ID,
	); err != nil {
		return nil, 0, false, err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE tasks SET archived = 1, updated_at = ?
		WHERE task_group_id = ? AND archived = 0 AND status IN (?, ?, ?)`,
		now, existing.ID,
		TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled,
	)
	if err != nil {
		return nil, 0, false, err
	}
	archivedTasks, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return nil, 0, false, err
	}
	return &existing, int(archivedTasks), true, nil
}

type taskDisjointSet struct {
	parent map[string]string
}

func newTaskDisjointSet() *taskDisjointSet {
	return &taskDisjointSet{parent: make(map[string]string)}
}

func (d *taskDisjointSet) find(x string) string {
	root := x
	for {
		p, ok := d.parent[root]
		if !ok {
			d.parent[root] = root
			break
		}
		if p == root {
			break
		}
		root = p
	}
	curr := x
	for curr != root {
		next := d.parent[curr]
		d.parent[curr] = root
		curr = next
	}
	return root
}

func (d *taskDisjointSet) union(a, b string) {
	if a == "" || b == "" {
		return
	}
	ra, rb := d.find(a), d.find(b)
	if ra != rb {
		d.parent[rb] = ra
	}
}

// ArchiveStandaloneTasks atomically archives fully terminal standalone workflow chains
// (connected components via root_id, parent_id, and depends_on, plus any orphaned terminal
// tasks belonging to already-archived or missing task groups). If any linked task in a
// connected component is non-terminal or belongs to a non-archived task group, the entire
// component is preserved unarchived. Optionally purges dependency-unreferenced archived tasks.
func (s *Store) ArchiveStandaloneTasks(ctx context.Context, projectRoot string, olderThanHours int, purgeArchived bool) (int, int, error) {
	cutoff, applyCutoff := archiveCutoff(olderThanHours)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	type scanRow struct {
		id          string
		rootID      string
		parentID    string
		projectRoot string
		taskGroupID string
		groupStatus string
		status      string
		dependsRaw  string
		updatedAt   int64
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT
			t.id, t.root_id, t.parent_id, t.project_root,
			t.task_group_id, COALESCE(g.status, ''), t.status, t.depends_on_json, t.updated_at
		FROM tasks t
		LEFT JOIN task_groups g ON g.id = t.task_group_id
		WHERE t.archived = 0`)
	if err != nil {
		return 0, 0, err
	}
	unarchived := make([]scanRow, 0)
	for rows.Next() {
		var r scanRow
		if err := rows.Scan(
			&r.id, &r.rootID, &r.parentID, &r.projectRoot,
			&r.taskGroupID, &r.groupStatus, &r.status, &r.dependsRaw, &r.updatedAt,
		); err != nil {
			_ = rows.Close()
			return 0, 0, err
		}
		unarchived = append(unarchived, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, 0, err
	}
	_ = rows.Close()

	dsu := newTaskDisjointSet()
	for _, r := range unarchived {
		dsu.find(r.id)
		if rid := strings.TrimSpace(r.rootID); rid != "" {
			dsu.union(r.id, rid)
		}
		if pid := strings.TrimSpace(r.parentID); pid != "" {
			dsu.union(r.id, pid)
		}
		if r.dependsRaw != "" && r.dependsRaw != "[]" {
			var deps []string
			if json.Unmarshal([]byte(r.dependsRaw), &deps) == nil {
				for _, dep := range deps {
					if dep = strings.TrimSpace(dep); dep != "" {
						dsu.union(r.id, dep)
					}
				}
			}
		}
	}

	type compState struct {
		blocked  bool
		maxUpdAt int64
		taskIDs  []string
	}
	comps := make(map[string]*compState)
	for _, r := range unarchived {
		rep := dsu.find(r.id)
		st := comps[rep]
		if st == nil {
			st = &compState{}
			comps[rep] = st
		}
		if r.updatedAt > st.maxUpdAt {
			st.maxUpdAt = r.updatedAt
		}
		inActiveGroup := r.taskGroupID != "" && r.groupStatus != "" && r.groupStatus != TaskGroupStatusArchived
		if inActiveGroup || !IsTerminalTaskStatus(r.status) {
			st.blocked = true
			continue
		}
		if projectRoot == "" || r.projectRoot == projectRoot {
			st.taskIDs = append(st.taskIDs, r.id)
		}
	}

	var toArchive []string
	for _, st := range comps {
		if st.blocked || len(st.taskIDs) == 0 {
			continue
		}
		if applyCutoff && st.maxUpdAt > cutoff {
			continue
		}
		toArchive = append(toArchive, st.taskIDs...)
	}

	var archived int64
	const batchSize = 500
	for start := 0; start < len(toArchive); start += batchSize {
		end := start + batchSize
		if end > len(toArchive) {
			end = len(toArchive)
		}
		batch := toArchive[start:end]
		placeholders := make([]string, len(batch))
		uArgs := make([]any, len(batch))
		for i, id := range batch {
			placeholders[i] = "?"
			uArgs[i] = id
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE tasks SET archived = 1 WHERE archived = 0 AND id IN (`+strings.Join(placeholders, ",")+`)`,
			uArgs...,
		)
		if err != nil {
			return 0, 0, err
		}
		n, _ := res.RowsAffected()
		archived += n
	}

	var purged int64
	if purgeArchived {
		// Collect task IDs (and full subtrees for chain dependencies) referenced by any active task's depends_on
		// so purging never blocks or corrupts downstream dependency checks.
		depRefs := make(map[string]bool)
		var chainRoots []string
		depRows, err := tx.QueryContext(ctx, `SELECT depends_on_json, depends_mode FROM tasks WHERE archived = 0 AND depends_on_json != '[]'`)
		if err != nil {
			return 0, 0, err
		}
		for depRows.Next() {
			var raw, mode string
			if depRows.Scan(&raw, &mode) == nil {
				var ids []string
				if json.Unmarshal([]byte(raw), &ids) == nil {
					for _, id := range ids {
						depRefs[id] = true
						if strings.EqualFold(strings.TrimSpace(mode), DependsModeChain) {
							chainRoots = append(chainRoots, id)
						}
					}
				}
			}
		}
		if err := depRows.Err(); err != nil {
			_ = depRows.Close()
			return 0, 0, err
		}
		_ = depRows.Close()
		for _, rootDep := range chainRoots {
			subRows, sErr := tx.QueryContext(ctx, `
				WITH RECURSIVE subtree(id) AS (
					SELECT id FROM tasks WHERE id = ?
					UNION ALL
					SELECT t.id FROM tasks t JOIN subtree s ON t.parent_id = s.id
				)
				SELECT id FROM subtree`, rootDep)
			if sErr != nil {
				return 0, 0, sErr
			}
			for subRows.Next() {
				var subID string
				if subRows.Scan(&subID) == nil && subID != "" {
					depRefs[subID] = true
				}
			}
			if err := subRows.Err(); err != nil {
				_ = subRows.Close()
				return 0, 0, err
			}
			_ = subRows.Close()
		}

		pArgs := []any{}
		pWhere := `archived = 1`
		if projectRoot != "" {
			pWhere += ` AND project_root = ?`
			pArgs = append(pArgs, projectRoot)
		}
		candRows, err := tx.QueryContext(ctx, `SELECT id FROM tasks WHERE `+pWhere, pArgs...)
		if err != nil {
			return 0, 0, err
		}
		var purgeIDs []string
		for candRows.Next() {
			var id string
			if candRows.Scan(&id) == nil && !depRefs[id] {
				purgeIDs = append(purgeIDs, id)
			}
		}
		if err := candRows.Err(); err != nil {
			_ = candRows.Close()
			return 0, 0, err
		}
		_ = candRows.Close()
		for _, id := range purgeIDs {
			if pRes, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, id); err == nil {
				n, _ := pRes.RowsAffected()
				purged += n
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return int(archived), int(purged), nil
}

// ArchiveTasks archives fully terminal task groups as atomic units (never stripping individual
// subtasks from in-progress groups) plus terminal standalone tasks, then optionally purges.
func (s *Store) ArchiveTasks(ctx context.Context, projectRoot string, olderThanHours int, purgeArchived bool) (int, int, error) {
	groupIDs, err := s.ListArchivableTaskGroupIDs(ctx, projectRoot, olderThanHours)
	if err != nil {
		return 0, 0, err
	}
	totalArchived := 0
	for _, gid := range groupIDs {
		_, nTasks, ok, err := s.ArchiveDoneTaskGroup(ctx, gid, olderThanHours)
		if err != nil {
			return totalArchived, 0, err
		}
		if ok {
			totalArchived += nTasks
		}
	}
	standaloneArchived, purged, err := s.ArchiveStandaloneTasks(ctx, projectRoot, olderThanHours, purgeArchived)
	if err != nil {
		return totalArchived, 0, err
	}
	return totalArchived + standaloneArchived, purged, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := 0
	for i := range s {
		if i > maxBytes {
			break
		}
		cut = i
	}
	return s[:cut]
}
