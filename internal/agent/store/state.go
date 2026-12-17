package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// SessionState tracks per-session content, user, read cursors, and watch/pin/origin/rewind flags.
type SessionState struct {
	AgentType              string
	SessionID              string
	LastContentSeq         int64
	LastContentHash        string
	LastUserSeq            int64
	LastReadSeq            int64
	Watched                bool
	Pinned                 bool
	EverRemote             bool
	CreatedRemotely        bool
	LastOrigin             string // "local" | "remote"
	PermissionMode         string
	Model                  string
	Effort                 string
	AgentMode              string
	NativeTakeoverPaneID   string
	Hidden                 bool
	SupersededBy           string
	PendingRewindBeforeSeq int64
	PendingRewindPrompt    string
	HistoryPrefixJSON      string
	PendingContextSeed     bool
	SeededProjectPath      string
	SeededTitle            string
	DismissedErrorAt       int64
	ParserVersion          int
}

// SessionCheckpoint persists a local Shadow Git workspace tree snapshot tied to a session turn.
type SessionCheckpoint struct {
	ID          string
	AgentType   string
	SessionID   string
	UserMsgSeq  int64
	TurnID      string
	ProjectPath string
	TreeSHA     string
	Kind        string // "pre_turn" | "pre_restore"
	CreatedAt   int64
}

// HasUnread reports whether there is assistant content newer than the last read cursor.
func (st SessionState) HasUnread() bool {
	return st.LastContentSeq > st.LastReadSeq
}

// StateStore persists local session cursors and metadata in SQLite (~/.hydra/state.db).
type StateStore struct {
	db *sql.DB
}

func isFileDBPath(dbPath string) bool {
	return dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:")
}

// Open opens or initializes the local state store at dbPath.
func Open(dbPath string) (*StateStore, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, fmt.Errorf("db path must not be empty")
	}

	created := false
	if isFileDBPath(dbPath) {
		dir := filepath.Dir(dbPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("create state db directory: %w", err)
			}
		}
		f, err := os.OpenFile(dbPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			created = true
			if closeErr := f.Close(); closeErr != nil {
				_ = os.Remove(dbPath)
				return nil, fmt.Errorf("close new state db file: %w", closeErr)
			}
			if chmodErr := os.Chmod(dbPath, 0o600); chmodErr != nil {
				_ = os.Remove(dbPath)
				return nil, fmt.Errorf("chmod new state db file: %w", chmodErr)
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("create state db file: %w", err)
		}
	}

	cleanupOnErr := func() {
		if created {
			_ = os.Remove(dbPath)
			_ = os.Remove(dbPath + "-wal")
			_ = os.Remove(dbPath + "-shm")
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		cleanupOnErr()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;`); err != nil {
		_ = db.Close()
		cleanupOnErr()
		return nil, err
	}

	const schema = `
CREATE TABLE IF NOT EXISTS session_state (
	agent_type TEXT NOT NULL,
	session_id TEXT NOT NULL,
	last_content_seq INTEGER NOT NULL DEFAULT 0,
	last_content_hash TEXT NOT NULL DEFAULT '',
	last_user_seq INTEGER NOT NULL DEFAULT 0,
	last_read_seq INTEGER NOT NULL DEFAULT 0,
	watched INTEGER NOT NULL DEFAULT 0,
	pinned INTEGER NOT NULL DEFAULT 0,
	ever_remote INTEGER NOT NULL DEFAULT 0,
	created_remotely INTEGER NOT NULL DEFAULT 0,
	last_origin TEXT NOT NULL DEFAULT 'local',
	managed_pane_id TEXT NOT NULL DEFAULT '',
	managed_pane_created_at INTEGER NOT NULL DEFAULT 0,
	managed_pane_last_active_at INTEGER NOT NULL DEFAULT 0,
	permission_mode TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	effort TEXT NOT NULL DEFAULT '',
	agent_mode TEXT NOT NULL DEFAULT '',
	native_takeover_pane_id TEXT NOT NULL DEFAULT '',
	hidden INTEGER NOT NULL DEFAULT 0,
	superseded_by TEXT NOT NULL DEFAULT '',
	pending_rewind_before_seq INTEGER NOT NULL DEFAULT 0,
	pending_rewind_prompt TEXT NOT NULL DEFAULT '',
	history_prefix_json TEXT NOT NULL DEFAULT '',
	pending_context_seed INTEGER NOT NULL DEFAULT 0,
	seeded_project_path TEXT NOT NULL DEFAULT '',
	seeded_title TEXT NOT NULL DEFAULT '',
	dismissed_error_at INTEGER NOT NULL DEFAULT 0,
	parser_version INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (agent_type, session_id)
);
CREATE TABLE IF NOT EXISTS session_checkpoints (
	id TEXT PRIMARY KEY,
	agent_type TEXT NOT NULL,
	session_id TEXT NOT NULL,
	user_msg_seq INTEGER NOT NULL DEFAULT 0,
	turn_id TEXT NOT NULL DEFAULT '',
	project_path TEXT NOT NULL,
	tree_sha TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'pre_turn',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_session_checkpoints_lookup
	ON session_checkpoints(agent_type, session_id, kind, user_msg_seq);`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		cleanupOnErr()
		return nil, err
	}
	if err := migrateSessionStateColumns(db); err != nil {
		_ = db.Close()
		cleanupOnErr()
		return nil, err
	}
	return &StateStore{db: db}, nil
}

func migrateSessionStateColumns(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(session_state)`)
	if err != nil {
		return err
	}
	cols := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if scanErr := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); scanErr != nil {
			_ = rows.Close()
			return scanErr
		}
		cols[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !cols["pinned"] {
		if _, err := db.Exec(`ALTER TABLE session_state ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if !cols["ever_remote"] {
		if _, err := db.Exec(`ALTER TABLE session_state ADD COLUMN ever_remote INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
		if _, err := db.Exec(`UPDATE session_state SET ever_remote = 1 WHERE last_origin = 'remote'`); err != nil {
			return err
		}
	}
	if !cols["created_remotely"] {
		if _, err := db.Exec(`ALTER TABLE session_state ADD COLUMN created_remotely INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if !cols["managed_pane_id"] {
		if _, err := db.Exec(`ALTER TABLE session_state ADD COLUMN managed_pane_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if !cols["managed_pane_created_at"] {
		if _, err := db.Exec(`ALTER TABLE session_state ADD COLUMN managed_pane_created_at INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if !cols["managed_pane_last_active_at"] {
		if _, err := db.Exec(`ALTER TABLE session_state ADD COLUMN managed_pane_last_active_at INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	for _, col := range []string{
		"permission_mode", "model", "effort", "agent_mode", "native_takeover_pane_id",
		"superseded_by", "pending_rewind_prompt", "history_prefix_json", "seeded_project_path", "seeded_title",
	} {
		if !cols[col] {
			if _, err := db.Exec(`ALTER TABLE session_state ADD COLUMN ` + col + ` TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	for _, col := range []string{"hidden", "pending_rewind_before_seq", "pending_context_seed", "dismissed_error_at", "parser_version"} {
		if !cols[col] {
			if _, err := db.Exec(`ALTER TABLE session_state ADD COLUMN ` + col + ` INTEGER NOT NULL DEFAULT 0`); err != nil {
				return err
			}
		}
	}
	return nil
}

// Close closes the underlying SQLite database.
func (s *StateStore) Close() error {
	return s.db.Close()
}

type rowScanner interface {
	QueryRow(query string, args ...any) *sql.Row
}

func getSessionState(q rowScanner, agentType, sessionID string) (*SessionState, error) {
	var st SessionState
	var watched, pinned, everRemote, createdRemotely, hidden, pendingContextSeed int
	err := q.QueryRow(
		`SELECT agent_type, session_id, last_content_seq, last_content_hash, last_user_seq, last_read_seq,
		        watched, pinned, ever_remote, created_remotely, last_origin,
		        permission_mode, model, effort, agent_mode, native_takeover_pane_id,
		        hidden, superseded_by, pending_rewind_before_seq, pending_rewind_prompt,
		        history_prefix_json, pending_context_seed, seeded_project_path, seeded_title,
		        dismissed_error_at, parser_version
		 FROM session_state WHERE agent_type = ? AND session_id = ?`,
		agentType, sessionID,
	).Scan(
		&st.AgentType, &st.SessionID, &st.LastContentSeq, &st.LastContentHash, &st.LastUserSeq, &st.LastReadSeq,
		&watched, &pinned, &everRemote, &createdRemotely, &st.LastOrigin,
		&st.PermissionMode, &st.Model, &st.Effort, &st.AgentMode, &st.NativeTakeoverPaneID,
		&hidden, &st.SupersededBy, &st.PendingRewindBeforeSeq, &st.PendingRewindPrompt,
		&st.HistoryPrefixJSON, &pendingContextSeed, &st.SeededProjectPath, &st.SeededTitle,
		&st.DismissedErrorAt, &st.ParserVersion,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st.Watched = watched != 0
	st.Pinned = pinned != 0
	st.EverRemote = everRemote != 0
	st.CreatedRemotely = createdRemotely != 0
	st.Hidden = hidden != 0
	st.PendingContextSeed = pendingContextSeed != 0
	return &st, nil
}

// Get returns the persisted SessionState for (agentType, sessionID), or nil if absent.
func (s *StateStore) Get(agentType, sessionID string) (*SessionState, error) {
	return getSessionState(s.db, agentType, sessionID)
}

// SyncSessionBaselineOrUpdate atomically updates persisted content/user cursors
// and returns (state, hasNewAssistantContent, err).
func (s *StateStore) SyncSessionBaselineOrUpdate(
	agentType, sessionID string,
	latestAssistantSeq int64,
	latestAssistantMarkdown string,
	latestUserSeq int64,
	initialBaseline bool,
	parserVersion int,
) (SessionState, bool, error) {
	trimmed := strings.TrimSpace(latestAssistantMarkdown)
	contentHash := ""
	contentSeq := int64(0)
	if trimmed != "" && latestAssistantSeq > 0 {
		sum := sha256.Sum256([]byte(trimmed))
		contentHash = hex.EncodeToString(sum[:])
		contentSeq = latestAssistantSeq
	}
	if latestUserSeq < 0 {
		latestUserSeq = 0
	}
	if parserVersion < 0 {
		parserVersion = 0
	}

	tx, err := s.db.Begin()
	if err != nil {
		return SessionState{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	cur, err := getSessionState(tx, agentType, sessionID)
	if err != nil {
		return SessionState{}, false, err
	}
	now := time.Now().Unix()

	if cur == nil {
		readSeq := int64(0)
		if initialBaseline || latestUserSeq > contentSeq {
			readSeq = contentSeq
		}
		st := SessionState{
			AgentType:       agentType,
			SessionID:       sessionID,
			LastContentSeq:  contentSeq,
			LastContentHash: contentHash,
			LastUserSeq:     latestUserSeq,
			LastReadSeq:     readSeq,
			LastOrigin:      "local",
			ParserVersion:   parserVersion,
		}
		if _, err := tx.Exec(
			`INSERT INTO session_state (agent_type, session_id, last_content_seq, last_content_hash, last_user_seq, last_read_seq, watched, last_origin, parser_version, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, 0, 'local', ?, ?)`,
			st.AgentType, st.SessionID, st.LastContentSeq, st.LastContentHash, st.LastUserSeq, st.LastReadSeq, st.ParserVersion, now,
		); err != nil {
			return SessionState{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return SessionState{}, false, err
		}
		hasNewAssistant := !initialBaseline && contentSeq > 0 && latestUserSeq <= contentSeq
		return st, hasNewAssistant, nil
	}

	hasSyncedCursors := cur.LastContentSeq > 0 || cur.LastUserSeq > 0 || cur.LastReadSeq > 0
	rebaseline := (cur.ParserVersion < parserVersion && hasSyncedCursors) ||
		(cur.ParserVersion == parserVersion && initialBaseline && contentSeq < cur.LastContentSeq && latestUserSeq <= cur.LastUserSeq)
	if rebaseline {
		wasCaughtUp := cur.LastReadSeq >= cur.LastContentSeq || cur.LastUserSeq > cur.LastContentSeq
		cur.LastContentSeq = contentSeq
		cur.LastContentHash = contentHash
		cur.LastUserSeq = latestUserSeq
		cur.ParserVersion = parserVersion
		if wasCaughtUp || cur.LastUserSeq > cur.LastContentSeq || cur.LastContentSeq == 0 {
			cur.LastReadSeq = cur.LastContentSeq
		} else {
			cur.LastReadSeq = cur.LastContentSeq - 1
		}
		if _, err := tx.Exec(
			`UPDATE session_state SET last_content_seq = ?, last_content_hash = ?, last_user_seq = ?, last_read_seq = ?, parser_version = ?, updated_at = ?
			 WHERE agent_type = ? AND session_id = ?`,
			cur.LastContentSeq, cur.LastContentHash, cur.LastUserSeq, cur.LastReadSeq, cur.ParserVersion, now, agentType, sessionID,
		); err != nil {
			return SessionState{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return SessionState{}, false, err
		}
		return *cur, false, nil
	}

	dirty := false
	if cur.ParserVersion < parserVersion {
		cur.ParserVersion = parserVersion
		dirty = true
	}
	prevUserSeq := cur.LastUserSeq
	prevContentSeq := cur.LastContentSeq

	if latestUserSeq > cur.LastUserSeq {
		if prevContentSeq > cur.LastReadSeq {
			cur.LastReadSeq = prevContentSeq
		}
		cur.LastUserSeq = latestUserSeq
		dirty = true
	}

	// Strict "No Change = No Update": advance content cursor only on new, non-empty Markdown
	// that either differs from the previous content or follows a new user turn.
	// Also detect in-place content growth at the same seq (e.g. kimi-code coalescing multiple
	// content.part chunks under one stepUuid) so newly appended final paragraphs are never dropped.
	hasNewAssistant := false
	if contentSeq > cur.LastContentSeq && (contentHash != cur.LastContentHash || latestUserSeq > prevUserSeq || cur.LastUserSeq > prevContentSeq) {
		cur.LastContentSeq = contentSeq
		cur.LastContentHash = contentHash
		hasNewAssistant = true
		dirty = true
	} else if contentSeq == cur.LastContentSeq && cur.LastContentSeq > 0 && contentHash != cur.LastContentHash {
		cur.LastContentHash = contentHash
		if cur.LastReadSeq >= cur.LastContentSeq {
			cur.LastReadSeq = cur.LastContentSeq - 1
		}
		hasNewAssistant = true
		dirty = true
	}

	// Baseline & Rule 1:
	// - initialBaseline suppresses startup notification spam even for existing rows that progressed while stopped.
	// - If the latest user turn occurred after the latest assistant content, all assistant content was already seen.
	if initialBaseline || cur.LastUserSeq > cur.LastContentSeq {
		if cur.LastContentSeq > cur.LastReadSeq {
			cur.LastReadSeq = cur.LastContentSeq
			dirty = true
		}
		hasNewAssistant = false
	}

	if dirty {
		if _, err := tx.Exec(
			`UPDATE session_state SET last_content_seq = ?, last_content_hash = ?, last_user_seq = ?, last_read_seq = ?, parser_version = ?, updated_at = ?
			 WHERE agent_type = ? AND session_id = ?`,
			cur.LastContentSeq, cur.LastContentHash, cur.LastUserSeq, cur.LastReadSeq, cur.ParserVersion, now, agentType, sessionID,
		); err != nil {
			return SessionState{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return SessionState{}, false, err
		}
	}
	return *cur, hasNewAssistant, nil
}

// MarkRead advances last_read_seq monotonically to at least seq, upserting the session row if needed.
func (s *StateStore) MarkRead(agentType, sessionID string, seq int64) error {
	if seq < 0 {
		seq = 0
	}
	_, err := s.db.Exec(
		`INSERT INTO session_state (agent_type, session_id, last_read_seq, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(agent_type, session_id) DO UPDATE SET
			last_read_seq = MAX(session_state.last_read_seq, excluded.last_read_seq),
			updated_at = excluded.updated_at`,
		agentType, sessionID, seq, time.Now().Unix(),
	)
	return err
}

// SetWatched toggles the watched flag for a session, upserting the session row if needed.
func (s *StateStore) SetWatched(agentType, sessionID string, watched bool) error {
	w := 0
	if watched {
		w = 1
	}
	_, err := s.db.Exec(
		`INSERT INTO session_state (agent_type, session_id, watched, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(agent_type, session_id) DO UPDATE SET
			watched = excluded.watched,
			updated_at = excluded.updated_at`,
		agentType, sessionID, w, time.Now().Unix(),
	)
	return err
}

// SetPinned toggles the pinned (resident dashboard) flag for a session, upserting the session row if needed.
func (s *StateStore) SetPinned(agentType, sessionID string, pinned bool) error {
	p := 0
	if pinned {
		p = 1
	}
	_, err := s.db.Exec(
		`INSERT INTO session_state (agent_type, session_id, pinned, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(agent_type, session_id) DO UPDATE SET
			pinned = excluded.pinned,
			updated_at = excluded.updated_at`,
		agentType, sessionID, p, time.Now().Unix(),
	)
	return err
}

// DismissError advances dismissed_error_at monotonically to at least dismissedAt,
// upserting the session row if needed.
func (s *StateStore) DismissError(agentType, sessionID string, dismissedAt int64) error {
	now := time.Now().Unix()
	if dismissedAt <= 0 {
		dismissedAt = now
	}
	_, err := s.db.Exec(
		`INSERT INTO session_state (agent_type, session_id, dismissed_error_at, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(agent_type, session_id) DO UPDATE SET
			dismissed_error_at = MAX(session_state.dismissed_error_at, excluded.dismissed_error_at),
			updated_at = excluded.updated_at`,
		agentType, sessionID, dismissedAt, now,
	)
	return err
}

// MarkRemoteOrigin sets last_origin to "remote" or "local", upserting the session row if needed.
// Setting remote=true also latches ever_remote=1 monotonically so Hydra-initiated sessions stay classified as human.
func (s *StateStore) MarkRemoteOrigin(agentType, sessionID string, remote bool) error {
	origin := "local"
	everRemote := 0
	if remote {
		origin = "remote"
		everRemote = 1
	}
	_, err := s.db.Exec(
		`INSERT INTO session_state (agent_type, session_id, last_origin, ever_remote, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(agent_type, session_id) DO UPDATE SET
			last_origin = excluded.last_origin,
			ever_remote = MAX(session_state.ever_remote, excluded.ever_remote),
			updated_at = excluded.updated_at`,
		agentType, sessionID, origin, everRemote, time.Now().Unix(),
	)
	return err
}

// MarkCreatedRemotely latches created_remotely=1 and ever_remote=1 for a session spawned via CreateSession.
func (s *StateStore) MarkCreatedRemotely(agentType, sessionID string) error {
	_, err := s.db.Exec(
		`INSERT INTO session_state (agent_type, session_id, last_origin, ever_remote, created_remotely, updated_at)
		 VALUES (?, ?, 'remote', 1, 1, ?)
		 ON CONFLICT(agent_type, session_id) DO UPDATE SET
			last_origin = 'remote',
			ever_remote = 1,
			created_remotely = 1,
			updated_at = excluded.updated_at`,
		agentType, sessionID, time.Now().Unix(),
	)
	return err
}

// SetSessionConfig persists non-nil session runtime configuration fields (permission_mode, model, effort, agent_mode).
func (s *StateStore) SetSessionConfig(agentType, sessionID string, permMode, model, effort, agentMode *string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	cur, err := getSessionState(tx, agentType, sessionID)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	var p, m, e, am string
	if cur != nil {
		p, m, e, am = cur.PermissionMode, cur.Model, cur.Effort, cur.AgentMode
	}
	if permMode != nil {
		p = strings.TrimSpace(*permMode)
	}
	if model != nil {
		m = strings.TrimSpace(*model)
	}
	if effort != nil {
		e = strings.TrimSpace(*effort)
	}
	if agentMode != nil {
		am = strings.TrimSpace(*agentMode)
	}
	if _, err := tx.Exec(
		`INSERT INTO session_state (agent_type, session_id, permission_mode, model, effort, agent_mode, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(agent_type, session_id) DO UPDATE SET
			permission_mode = excluded.permission_mode,
			model = excluded.model,
			effort = excluded.effort,
			agent_mode = excluded.agent_mode,
			updated_at = excluded.updated_at`,
		agentType, sessionID, p, m, e, am, now,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// SetNativeTakeover records that (agentType, sessionID) was explicitly taken over by the native runtime
// from local_tmux paneID (or "*" when taken over without a pane), preventing watcher scans from flipping
// control_mode back to local_tmux for that pane.
func (s *StateStore) SetNativeTakeover(agentType, sessionID, paneID string) error {
	paneID = strings.TrimSpace(paneID)
	if paneID == "" {
		paneID = "*"
	}
	_, err := s.db.Exec(
		`INSERT INTO session_state (agent_type, session_id, last_origin, ever_remote, native_takeover_pane_id, updated_at)
		 VALUES (?, ?, 'remote', 1, ?, ?)
		 ON CONFLICT(agent_type, session_id) DO UPDATE SET
			last_origin = 'remote',
			ever_remote = 1,
			native_takeover_pane_id = excluded.native_takeover_pane_id,
			updated_at = excluded.updated_at`,
		agentType, sessionID, paneID, time.Now().Unix(),
	)
	return err
}

// ResetCursorsAfterRewind resets persisted seq/hash/read cursors to match a natively reverted transcript.
func (s *StateStore) ResetCursorsAfterRewind(agentType, sessionID string, lastContentSeq int64, lastContentMarkdown string, lastUserSeq int64) error {
	if lastContentSeq < 0 {
		lastContentSeq = 0
	}
	if lastUserSeq < 0 {
		lastUserSeq = 0
	}
	trimmed := strings.TrimSpace(lastContentMarkdown)
	contentHash := ""
	if trimmed != "" && lastContentSeq > 0 {
		sum := sha256.Sum256([]byte(trimmed))
		contentHash = hex.EncodeToString(sum[:])
	} else {
		lastContentSeq = 0
	}
	_, err := s.db.Exec(
		`INSERT INTO session_state (agent_type, session_id, last_content_seq, last_content_hash, last_user_seq, last_read_seq, pending_rewind_before_seq, pending_rewind_prompt, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, 0, '', ?)
		 ON CONFLICT(agent_type, session_id) DO UPDATE SET
			last_content_seq = excluded.last_content_seq,
			last_content_hash = excluded.last_content_hash,
			last_user_seq = excluded.last_user_seq,
			last_read_seq = excluded.last_read_seq,
			pending_rewind_before_seq = 0,
			pending_rewind_prompt = '',
			updated_at = excluded.updated_at`,
		agentType, sessionID, lastContentSeq, contentHash, lastUserSeq, lastContentSeq, time.Now().Unix(),
	)
	return err
}

// SetPendingRewind records or clears an ACP lazy-rebind truncation point and saved prompt draft.
func (s *StateStore) SetPendingRewind(agentType, sessionID string, beforeSeq int64, prompt string) error {
	if beforeSeq <= 0 {
		beforeSeq = 0
		prompt = ""
	}
	_, err := s.db.Exec(
		`INSERT INTO session_state (agent_type, session_id, pending_rewind_before_seq, pending_rewind_prompt, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(agent_type, session_id) DO UPDATE SET
			pending_rewind_before_seq = excluded.pending_rewind_before_seq,
			pending_rewind_prompt = excluded.pending_rewind_prompt,
			updated_at = excluded.updated_at`,
		agentType, sessionID, beforeSeq, prompt, time.Now().Unix(),
	)
	return err
}

// MarkSuperseded hides oldSessionID from ListSessions and records the replacement session ID.
func (s *StateStore) MarkSuperseded(agentType, oldSessionID, newSessionID string) error {
	_, err := s.db.Exec(
		`INSERT INTO session_state (agent_type, session_id, hidden, superseded_by, pending_rewind_before_seq, pending_rewind_prompt, pending_context_seed, updated_at)
		 VALUES (?, ?, 1, ?, 0, '', 0, ?)
		 ON CONFLICT(agent_type, session_id) DO UPDATE SET
			hidden = 1,
			superseded_by = excluded.superseded_by,
			pending_rewind_before_seq = 0,
			pending_rewind_prompt = '',
			pending_context_seed = 0,
			updated_at = excluded.updated_at`,
		agentType, oldSessionID, strings.TrimSpace(newSessionID), time.Now().Unix(),
	)
	return err
}

// SaveReboundSession initializes a newly created replacement or forked session with inherited metadata and history prefix.
func (s *StateStore) SaveReboundSession(st SessionState) error {
	watched, pinned, everRemote, createdRemotely, hidden, pendingSeed := 0, 0, 0, 0, 0, 0
	if st.Watched {
		watched = 1
	}
	if st.Pinned {
		pinned = 1
	}
	if st.EverRemote {
		everRemote = 1
	}
	if st.CreatedRemotely {
		createdRemotely = 1
	}
	if st.Hidden {
		hidden = 1
	}
	if st.PendingContextSeed {
		pendingSeed = 1
	}
	origin := strings.TrimSpace(st.LastOrigin)
	if origin == "" {
		origin = "remote"
	}
	_, err := s.db.Exec(
		`INSERT INTO session_state (
			agent_type, session_id, last_content_seq, last_content_hash, last_user_seq, last_read_seq,
			watched, pinned, ever_remote, created_remotely, last_origin,
			permission_mode, model, effort, agent_mode, native_takeover_pane_id,
			hidden, superseded_by, pending_rewind_before_seq, pending_rewind_prompt,
			history_prefix_json, pending_context_seed, seeded_project_path, seeded_title, dismissed_error_at, parser_version, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(agent_type, session_id) DO UPDATE SET
			last_content_seq = excluded.last_content_seq,
			last_content_hash = excluded.last_content_hash,
			last_user_seq = excluded.last_user_seq,
			last_read_seq = excluded.last_read_seq,
			watched = excluded.watched,
			pinned = excluded.pinned,
			ever_remote = MAX(session_state.ever_remote, excluded.ever_remote),
			created_remotely = MAX(session_state.created_remotely, excluded.created_remotely),
			last_origin = excluded.last_origin,
			permission_mode = excluded.permission_mode,
			model = excluded.model,
			effort = excluded.effort,
			agent_mode = excluded.agent_mode,
			hidden = excluded.hidden,
			superseded_by = excluded.superseded_by,
			pending_rewind_before_seq = excluded.pending_rewind_before_seq,
			pending_rewind_prompt = excluded.pending_rewind_prompt,
			history_prefix_json = excluded.history_prefix_json,
			pending_context_seed = excluded.pending_context_seed,
			seeded_project_path = excluded.seeded_project_path,
			seeded_title = excluded.seeded_title,
			dismissed_error_at = MAX(session_state.dismissed_error_at, excluded.dismissed_error_at),
			parser_version = MAX(session_state.parser_version, excluded.parser_version),
			updated_at = excluded.updated_at`,
		st.AgentType, st.SessionID, st.LastContentSeq, st.LastContentHash, st.LastUserSeq, st.LastReadSeq,
		watched, pinned, everRemote, createdRemotely, origin,
		st.PermissionMode, st.Model, st.Effort, st.AgentMode, st.NativeTakeoverPaneID,
		hidden, st.SupersededBy, st.PendingRewindBeforeSeq, st.PendingRewindPrompt,
		st.HistoryPrefixJSON, pendingSeed, st.SeededProjectPath, st.SeededTitle, st.DismissedErrorAt, st.ParserVersion, time.Now().Unix(),
	)
	return err
}

// ClearPendingContextSeed clears pending_context_seed after the first prompt is dispatched on a mid-history ACP fork.
func (s *StateStore) ClearPendingContextSeed(agentType, sessionID string) error {
	_, err := s.db.Exec(
		`UPDATE session_state SET pending_context_seed = 0, updated_at = ? WHERE agent_type = ? AND session_id = ?`,
		time.Now().Unix(), agentType, sessionID,
	)
	return err
}

// ListSeededSessions returns all non-hidden sessions awaiting their first prompt (e.g. newly created ACP mid-history forks).
func (s *StateStore) ListSeededSessions() ([]SessionState, error) {
	rows, err := s.db.Query(
		`SELECT agent_type, session_id, last_content_seq, last_content_hash, last_user_seq, last_read_seq,
		        watched, pinned, ever_remote, created_remotely, last_origin,
		        permission_mode, model, effort, agent_mode, native_takeover_pane_id,
		        hidden, superseded_by, pending_rewind_before_seq, pending_rewind_prompt,
		        history_prefix_json, pending_context_seed, seeded_project_path, seeded_title,
		        dismissed_error_at, parser_version
		 FROM session_state WHERE hidden = 0 AND pending_context_seed = 1`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionState
	for rows.Next() {
		var st SessionState
		var watched, pinned, everRemote, createdRemotely, hidden, pendingSeed int
		if err := rows.Scan(
			&st.AgentType, &st.SessionID, &st.LastContentSeq, &st.LastContentHash, &st.LastUserSeq, &st.LastReadSeq,
			&watched, &pinned, &everRemote, &createdRemotely, &st.LastOrigin,
			&st.PermissionMode, &st.Model, &st.Effort, &st.AgentMode, &st.NativeTakeoverPaneID,
			&hidden, &st.SupersededBy, &st.PendingRewindBeforeSeq, &st.PendingRewindPrompt,
			&st.HistoryPrefixJSON, &pendingSeed, &st.SeededProjectPath, &st.SeededTitle,
			&st.DismissedErrorAt, &st.ParserVersion,
		); err != nil {
			return nil, err
		}
		st.Watched = watched != 0
		st.Pinned = pinned != 0
		st.EverRemote = everRemote != 0
		st.CreatedRemotely = createdRemotely != 0
		st.Hidden = hidden != 0
		st.PendingContextSeed = pendingSeed != 0
		out = append(out, st)
	}
	return out, rows.Err()
}

// SaveCheckpoint inserts a local Shadow Git checkpoint record.
func (s *StateStore) SaveCheckpoint(cp SessionCheckpoint) error {
	if strings.TrimSpace(cp.ID) == "" || strings.TrimSpace(cp.AgentType) == "" || strings.TrimSpace(cp.SessionID) == "" || strings.TrimSpace(cp.TreeSHA) == "" {
		return fmt.Errorf("checkpoint id, agent_type, session_id, and tree_sha are required")
	}
	if cp.Kind == "" {
		cp.Kind = "pre_turn"
	}
	if cp.CreatedAt <= 0 {
		cp.CreatedAt = time.Now().Unix()
	}
	_, err := s.db.Exec(
		`INSERT INTO session_checkpoints (id, agent_type, session_id, user_msg_seq, turn_id, project_path, tree_sha, kind, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		cp.ID, cp.AgentType, cp.SessionID, cp.UserMsgSeq, cp.TurnID, cp.ProjectPath, cp.TreeSHA, cp.Kind, cp.CreatedAt,
	)
	return err
}

// FindPreTurnCheckpoint returns the most recent pre_turn checkpoint for (agentType, sessionID, userMsgSeq).
func (s *StateStore) FindPreTurnCheckpoint(agentType, sessionID string, userMsgSeq int64) (*SessionCheckpoint, error) {
	var cp SessionCheckpoint
	err := s.db.QueryRow(
		`SELECT id, agent_type, session_id, user_msg_seq, turn_id, project_path, tree_sha, kind, created_at
		 FROM session_checkpoints
		 WHERE agent_type = ? AND session_id = ? AND kind = 'pre_turn' AND user_msg_seq = ?
		 ORDER BY created_at DESC LIMIT 1`,
		agentType, sessionID, userMsgSeq,
	).Scan(&cp.ID, &cp.AgentType, &cp.SessionID, &cp.UserMsgSeq, &cp.TurnID, &cp.ProjectPath, &cp.TreeSHA, &cp.Kind, &cp.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &cp, nil
}

// GetCheckpointByID fetches a checkpoint by primary key ID.
func (s *StateStore) GetCheckpointByID(id string) (*SessionCheckpoint, error) {
	var cp SessionCheckpoint
	err := s.db.QueryRow(
		`SELECT id, agent_type, session_id, user_msg_seq, turn_id, project_path, tree_sha, kind, created_at
		 FROM session_checkpoints WHERE id = ?`,
		id,
	).Scan(&cp.ID, &cp.AgentType, &cp.SessionID, &cp.UserMsgSeq, &cp.TurnID, &cp.ProjectPath, &cp.TreeSHA, &cp.Kind, &cp.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &cp, nil
}

// ListPreTurnCheckpoints returns all pre_turn checkpoints for (agentType, sessionID) ordered newest first.
func (s *StateStore) ListPreTurnCheckpoints(agentType, sessionID string) ([]SessionCheckpoint, error) {
	rows, err := s.db.Query(
		`SELECT id, agent_type, session_id, user_msg_seq, turn_id, project_path, tree_sha, kind, created_at
		 FROM session_checkpoints
		 WHERE agent_type = ? AND session_id = ? AND kind = 'pre_turn'
		 ORDER BY created_at DESC, rowid DESC`,
		agentType, sessionID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionCheckpoint
	for rows.Next() {
		var cp SessionCheckpoint
		if err := rows.Scan(&cp.ID, &cp.AgentType, &cp.SessionID, &cp.UserMsgSeq, &cp.TurnID, &cp.ProjectPath, &cp.TreeSHA, &cp.Kind, &cp.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, cp)
	}
	return out, rows.Err()
}

// ListPreTurnCheckpointSeqs returns the set of user_msg_seq values that have a pre_turn checkpoint.
func (s *StateStore) ListPreTurnCheckpointSeqs(agentType, sessionID string) (map[int64]bool, error) {
	rows, err := s.db.Query(
		`SELECT DISTINCT user_msg_seq FROM session_checkpoints
		 WHERE agent_type = ? AND session_id = ? AND kind = 'pre_turn' AND user_msg_seq > 0`,
		agentType, sessionID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]bool)
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			return nil, err
		}
		out[seq] = true
	}
	return out, rows.Err()
}

// CopyCheckpoints copies pre_turn checkpoints with user_msg_seq <= maxSeq from oldSessionID to newSessionID
// (assigning fresh IDs with prefix newIDPrefix so both sessions can prune independently without colliding).
// Pass maxSeq <= 0 to copy all pre_turn checkpoints.
func (s *StateStore) CopyCheckpoints(agentType, oldSessionID, newSessionID, newIDPrefix string, maxSeq int64) ([]SessionCheckpoint, error) {
	var rows *sql.Rows
	var err error
	if maxSeq > 0 {
		rows, err = s.db.Query(
			`SELECT id, user_msg_seq, turn_id, project_path, tree_sha, kind, created_at
			 FROM session_checkpoints
			 WHERE agent_type = ? AND session_id = ? AND kind = 'pre_turn' AND user_msg_seq <= ?
			 ORDER BY user_msg_seq ASC, created_at ASC`,
			agentType, oldSessionID, maxSeq,
		)
	} else {
		rows, err = s.db.Query(
			`SELECT id, user_msg_seq, turn_id, project_path, tree_sha, kind, created_at
			 FROM session_checkpoints
			 WHERE agent_type = ? AND session_id = ? AND kind = 'pre_turn'
			 ORDER BY user_msg_seq ASC, created_at ASC`,
			agentType, oldSessionID,
		)
	}
	if err != nil {
		return nil, err
	}
	var src []SessionCheckpoint
	for rows.Next() {
		var cp SessionCheckpoint
		if scanErr := rows.Scan(&cp.ID, &cp.UserMsgSeq, &cp.TurnID, &cp.ProjectPath, &cp.TreeSHA, &cp.Kind, &cp.CreatedAt); scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		src = append(src, cp)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(src) == 0 {
		return nil, nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var created []SessionCheckpoint
	for i, cp := range src {
		next := SessionCheckpoint{
			ID:          fmt.Sprintf("%s-%d", newIDPrefix, i),
			AgentType:   agentType,
			SessionID:   newSessionID,
			UserMsgSeq:  cp.UserMsgSeq,
			TurnID:      cp.TurnID,
			ProjectPath: cp.ProjectPath,
			TreeSHA:     cp.TreeSHA,
			Kind:        cp.Kind,
			CreatedAt:   cp.CreatedAt,
		}
		if _, err := tx.Exec(
			`INSERT INTO session_checkpoints (id, agent_type, session_id, user_msg_seq, turn_id, project_path, tree_sha, kind, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			next.ID, next.AgentType, next.SessionID, next.UserMsgSeq, next.TurnID, next.ProjectPath, next.TreeSHA, next.Kind, next.CreatedAt,
		); err != nil {
			return nil, err
		}
		created = append(created, next)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return created, nil
}

// PruneCheckpointsFromSeq deletes pre_turn checkpoints with user_msg_seq >= fromSeq and returns their deleted IDs.
func (s *StateStore) PruneCheckpointsFromSeq(agentType, sessionID string, fromSeq int64) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(
		`SELECT id FROM session_checkpoints WHERE agent_type = ? AND session_id = ? AND kind = 'pre_turn' AND user_msg_seq >= ?`,
		agentType, sessionID, fromSeq,
	)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if _, err := tx.Exec(
		`DELETE FROM session_checkpoints WHERE agent_type = ? AND session_id = ? AND kind = 'pre_turn' AND user_msg_seq >= ?`,
		agentType, sessionID, fromSeq,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}

// PruneOldCheckpoints retains at most maxKeep newest checkpoints per (agentType, sessionID) and returns pruned IDs.
func (s *StateStore) PruneOldCheckpoints(agentType, sessionID string, maxKeep int) ([]string, error) {
	if maxKeep <= 0 {
		return nil, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(
		`SELECT id FROM session_checkpoints
		 WHERE agent_type = ? AND session_id = ?
		 ORDER BY created_at DESC, rowid DESC
		 LIMIT -1 OFFSET ?`,
		agentType, sessionID, maxKeep,
	)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	for _, id := range ids {
		if _, err := tx.Exec(`DELETE FROM session_checkpoints WHERE id = ?`, id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}

// DeleteSessionCheckpoints removes all checkpoint rows for (agentType, sessionID) and returns their IDs
// so the caller can unpin corresponding Shadow Git refs.
func (s *StateStore) DeleteSessionCheckpoints(agentType, sessionID string) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(
		`SELECT id FROM session_checkpoints WHERE agent_type = ? AND session_id = ?`,
		agentType, sessionID,
	)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if _, err := tx.Exec(`DELETE FROM session_checkpoints WHERE agent_type = ? AND session_id = ?`, agentType, sessionID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}

// DeleteSessionState removes a session_state row (used to clean up an uncommitted replacement session on send failure).
func (s *StateStore) DeleteSessionState(agentType, sessionID string) error {
	_, err := s.db.Exec(`DELETE FROM session_state WHERE agent_type = ? AND session_id = ?`, agentType, sessionID)
	return err
}
