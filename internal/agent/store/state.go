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

// SessionState tracks per-session content, user, read cursors, and watch/pin/origin flags.
type SessionState struct {
	AgentType               string
	SessionID               string
	LastContentSeq          int64
	LastContentHash         string
	LastUserSeq             int64
	LastReadSeq             int64
	Watched                 bool
	Pinned                  bool
	EverRemote              bool
	CreatedRemotely         bool
	LastOrigin              string // "local" | "remote"
	ManagedPaneID           string
	ManagedPaneCreatedAt    int64
	ManagedPaneLastActiveAt int64
}

// HasUnread reports whether there is assistant content newer than the last read cursor.
func (st SessionState) HasUnread() bool {
	return st.LastContentSeq > st.LastReadSeq
}

// StateStore persists local session cursors and metadata in SQLite (~/.actrl/state.db).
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
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (agent_type, session_id)
);`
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
	var watched, pinned, everRemote, createdRemotely int
	err := q.QueryRow(
		`SELECT agent_type, session_id, last_content_seq, last_content_hash, last_user_seq, last_read_seq, watched, pinned, ever_remote, created_remotely, last_origin, managed_pane_id, managed_pane_created_at, managed_pane_last_active_at
		 FROM session_state WHERE agent_type = ? AND session_id = ?`,
		agentType, sessionID,
	).Scan(&st.AgentType, &st.SessionID, &st.LastContentSeq, &st.LastContentHash, &st.LastUserSeq, &st.LastReadSeq, &watched, &pinned, &everRemote, &createdRemotely, &st.LastOrigin, &st.ManagedPaneID, &st.ManagedPaneCreatedAt, &st.ManagedPaneLastActiveAt)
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
) (SessionState, bool, error) {
	trimmed := strings.TrimSpace(latestAssistantMarkdown)
	contentHash := ""
	if trimmed != "" {
		sum := sha256.Sum256([]byte(trimmed))
		contentHash = hex.EncodeToString(sum[:])
	}
	if latestUserSeq < 0 {
		latestUserSeq = 0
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
		contentSeq := int64(0)
		if trimmed != "" && latestAssistantSeq > 0 {
			contentSeq = latestAssistantSeq
		} else {
			contentHash = ""
		}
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
		}
		if _, err := tx.Exec(
			`INSERT INTO session_state (agent_type, session_id, last_content_seq, last_content_hash, last_user_seq, last_read_seq, watched, last_origin, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, 0, 'local', ?)`,
			st.AgentType, st.SessionID, st.LastContentSeq, st.LastContentHash, st.LastUserSeq, st.LastReadSeq, now,
		); err != nil {
			return SessionState{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return SessionState{}, false, err
		}
		hasNewAssistant := !initialBaseline && contentSeq > 0 && latestUserSeq <= contentSeq
		return st, hasNewAssistant, nil
	}

	dirty := false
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
	if trimmed != "" && latestAssistantSeq > cur.LastContentSeq && (contentHash != cur.LastContentHash || latestUserSeq > prevUserSeq || cur.LastUserSeq > prevContentSeq) {
		cur.LastContentSeq = latestAssistantSeq
		cur.LastContentHash = contentHash
		hasNewAssistant = true
		dirty = true
	} else if trimmed != "" && latestAssistantSeq == cur.LastContentSeq && cur.LastContentSeq > 0 && contentHash != cur.LastContentHash {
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
			`UPDATE session_state SET last_content_seq = ?, last_content_hash = ?, last_user_seq = ?, last_read_seq = ?, updated_at = ?
			 WHERE agent_type = ? AND session_id = ?`,
			cur.LastContentSeq, cur.LastContentHash, cur.LastUserSeq, cur.LastReadSeq, now, agentType, sessionID,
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

// MarkRemoteOrigin sets last_origin to "remote" or "local", upserting the session row if needed.
// Setting remote=true also latches ever_remote=1 monotonically so ACtrls-initiated sessions stay classified as human.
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

// SetManagedPane binds an ACtrls-owned tmux pane ID to (agentType, sessionID) and records creation/activity timestamps.
// It atomically clears any stale row that previously held the same paneID (e.g. after a tmux server restart).
func (s *StateStore) SetManagedPane(agentType, sessionID, paneID string, nowUnix int64) error {
	if nowUnix <= 0 {
		nowUnix = time.Now().Unix()
	}
	paneID = strings.TrimSpace(paneID)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if paneID != "" {
		if _, err := tx.Exec(
			`UPDATE session_state
			 SET managed_pane_id = '',
			     managed_pane_created_at = 0,
			     managed_pane_last_active_at = 0,
			     updated_at = ?
			 WHERE managed_pane_id = ? AND NOT (agent_type = ? AND session_id = ?)`,
			nowUnix, paneID, agentType, sessionID,
		); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(
		`INSERT INTO session_state (agent_type, session_id, last_origin, ever_remote, managed_pane_id, managed_pane_created_at, managed_pane_last_active_at, updated_at)
		 VALUES (?, ?, 'remote', 1, ?, ?, ?, ?)
		 ON CONFLICT(agent_type, session_id) DO UPDATE SET
			last_origin = 'remote',
			ever_remote = 1,
			managed_pane_id = excluded.managed_pane_id,
			managed_pane_created_at = excluded.managed_pane_created_at,
			managed_pane_last_active_at = excluded.managed_pane_last_active_at,
			updated_at = excluded.updated_at`,
		agentType, sessionID, paneID, nowUnix, nowUnix, nowUnix,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// TouchManagedPaneActivity updates managed_pane_last_active_at monotonically for an existing managed pane binding.
func (s *StateStore) TouchManagedPaneActivity(agentType, sessionID string, nowUnix int64) error {
	if nowUnix <= 0 {
		nowUnix = time.Now().Unix()
	}
	_, err := s.db.Exec(
		`UPDATE session_state
		 SET managed_pane_last_active_at = MAX(managed_pane_last_active_at, ?),
		     updated_at = ?
		 WHERE agent_type = ? AND session_id = ? AND managed_pane_id != ''`,
		nowUnix, nowUnix, agentType, sessionID,
	)
	return err
}

// ClearManagedPane clears any ACtrls-owned tmux pane binding for (agentType, sessionID).
func (s *StateStore) ClearManagedPane(agentType, sessionID string) error {
	_, err := s.db.Exec(
		`UPDATE session_state
		 SET managed_pane_id = '',
		     managed_pane_created_at = 0,
		     managed_pane_last_active_at = 0,
		     updated_at = ?
		 WHERE agent_type = ? AND session_id = ?`,
		time.Now().Unix(), agentType, sessionID,
	)
	return err
}

// ClearManagedPaneIfMatch clears managed_pane_id only if it still matches expectedPaneID,
// preventing a delayed reaper/close from clobbering a newly re-spawned pane for the same session.
func (s *StateStore) ClearManagedPaneIfMatch(agentType, sessionID, expectedPaneID string) error {
	_, err := s.db.Exec(
		`UPDATE session_state
		 SET managed_pane_id = '',
		     managed_pane_created_at = 0,
		     managed_pane_last_active_at = 0,
		     updated_at = ?
		 WHERE agent_type = ? AND session_id = ? AND managed_pane_id = ?`,
		time.Now().Unix(), agentType, sessionID, strings.TrimSpace(expectedPaneID),
	)
	return err
}

// ListManagedPanes returns all persisted session states that currently hold a non-empty managed_pane_id.
func (s *StateStore) ListManagedPanes() ([]SessionState, error) {
	rows, err := s.db.Query(
		`SELECT agent_type, session_id, last_content_seq, last_content_hash, last_user_seq, last_read_seq, watched, pinned, ever_remote, created_remotely, last_origin, managed_pane_id, managed_pane_created_at, managed_pane_last_active_at
		 FROM session_state WHERE managed_pane_id != ''`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SessionState
	for rows.Next() {
		var st SessionState
		var watched, pinned, everRemote, createdRemotely int
		if err := rows.Scan(
			&st.AgentType, &st.SessionID, &st.LastContentSeq, &st.LastContentHash,
			&st.LastUserSeq, &st.LastReadSeq, &watched, &pinned, &everRemote,
			&createdRemotely, &st.LastOrigin, &st.ManagedPaneID,
			&st.ManagedPaneCreatedAt, &st.ManagedPaneLastActiveAt,
		); err != nil {
			return nil, err
		}
		st.Watched = watched != 0
		st.Pinned = pinned != 0
		st.EverRemote = everRemote != 0
		st.CreatedRemotely = createdRemotely != 0
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
