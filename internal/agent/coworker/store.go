package coworker

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// CoworkerTrustRecord persists Owner trust approval for a repo-local Coworker blueprint.
type CoworkerTrustRecord struct {
	ScopeRoot  string
	CoworkerID string
	ConfigHash string
	Trusted    bool
	UpdatedAt  int64
}

// CreateWorkroomInput specifies initial fields when creating a Workroom in SQLite.
type CreateWorkroomInput struct {
	ID                 string
	Title              string
	Goal               string
	LeadCoworkerID     string
	Workspaces         []protocol.WorkroomWorkspaceMount
	Members            []protocol.WorkroomMember
	MaxAutonomousTurns int
	SoftEscalateTurns  int
}

// WorkroomPatch updates mutable fields on a Workroom when non-nil.
type WorkroomPatch struct {
	Title                     *string
	Goal                      *string
	Status                    *string
	PauseReason               *string
	LeadCoworkerID            *string
	Workspaces                *[]protocol.WorkroomWorkspaceMount
	MaxAutonomousTurns        *int
	SoftEscalateTurns         *int
	AutonomousTurnsSinceOwner *int
	NeedsOwnerAttention       *bool
	CompletionSummary         *string
	ArchivedAt                *int64
}

// MemberPatch updates mutable fields on a WorkroomMember when non-nil.
type MemberPatch struct {
	DisplayName           *string
	Title                 *string
	Avatar                *string
	Color                 *string
	WorkspaceAccess       *map[string]string
	SessionAgentType      *string
	SessionID             *string
	Status                *string
	LastError             *string
	ConsecutiveFailures   *int
	PendingRefreshSummary *string
	LastActiveAt          *int64
}

// Store persists Coworker trust records, Workrooms, members, session history,
// and messages in a dedicated SQLite database (~/.hydra/coworkers.db).
type Store struct {
	db *sql.DB
}

func isFileDBPath(dbPath string) bool {
	return dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:")
}

// OpenStore opens or initializes the dedicated Coworkers SQLite database at dbPath.
func OpenStore(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, fmt.Errorf("%w: db path must not be empty", ErrInvalidInput)
	}

	created := false
	if isFileDBPath(dbPath) {
		dir := filepath.Dir(dbPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("create coworker db directory: %w", err)
			}
		}
		f, err := os.OpenFile(dbPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			created = true
			if closeErr := f.Close(); closeErr != nil {
				_ = os.Remove(dbPath)
				return nil, fmt.Errorf("close new coworker db file: %w", closeErr)
			}
			if chmodErr := os.Chmod(dbPath, 0o600); chmodErr != nil {
				_ = os.Remove(dbPath)
				return nil, fmt.Errorf("chmod new coworker db file: %w", chmodErr)
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("create coworker db file: %w", err)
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

	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000;`); err != nil {
		_ = db.Close()
		cleanupOnErr()
		return nil, fmt.Errorf("configure coworker sqlite pragmas: %w", err)
	}

	s := &Store{db: db}
	if err := s.initSchema(); err != nil {
		_ = db.Close()
		cleanupOnErr()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) initSchema() error {
	schema := `
CREATE TABLE IF NOT EXISTS coworker_trusts (
	scope_root TEXT NOT NULL,
	coworker_id TEXT NOT NULL,
	config_hash TEXT NOT NULL,
	trusted INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (scope_root, coworker_id)
);

CREATE TABLE IF NOT EXISTS workrooms (
	id TEXT PRIMARY KEY,
	title TEXT NOT NULL,
	goal TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'active',
	pause_reason TEXT NOT NULL DEFAULT '',
	lead_coworker_id TEXT NOT NULL DEFAULT '',
	workspaces_json TEXT NOT NULL DEFAULT '[]',
	max_autonomous_turns INTEGER NOT NULL DEFAULT 40,
	soft_escalate_turns INTEGER NOT NULL DEFAULT 10,
	autonomous_turns_since_owner INTEGER NOT NULL DEFAULT 0,
	soft_escalated_at_turn INTEGER NOT NULL DEFAULT 0,
	watchdog_nudged INTEGER NOT NULL DEFAULT 0,
	needs_owner_attention INTEGER NOT NULL DEFAULT 0,
	completion_summary TEXT NOT NULL DEFAULT '',
	room_token TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	archived_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS workroom_members (
	room_id TEXT NOT NULL REFERENCES workrooms(id) ON DELETE CASCADE,
	coworker_id TEXT NOT NULL,
	scope_root TEXT NOT NULL DEFAULT '',
	display_name TEXT NOT NULL,
	title TEXT NOT NULL DEFAULT '',
	avatar TEXT NOT NULL DEFAULT '',
	color TEXT NOT NULL DEFAULT '',
	workspace_access_json TEXT NOT NULL DEFAULT '{}',
	session_agent_type TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'idle',
	last_error TEXT NOT NULL DEFAULT '',
	consecutive_failures INTEGER NOT NULL DEFAULT 0,
	last_read_msg_id INTEGER NOT NULL DEFAULT 0,
	bootstrap_sent INTEGER NOT NULL DEFAULT 0,
	pending_refresh_summary TEXT NOT NULL DEFAULT '',
	pending_refresh_continue TEXT NOT NULL DEFAULT '',
	joined_at INTEGER NOT NULL,
	last_active_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (room_id, coworker_id)
);

CREATE TABLE IF NOT EXISTS workroom_member_sessions (
	id TEXT PRIMARY KEY,
	room_id TEXT NOT NULL,
	coworker_id TEXT NOT NULL,
	session_agent_type TEXT NOT NULL,
	session_id TEXT NOT NULL,
	handoff_summary TEXT NOT NULL DEFAULT '',
	started_at INTEGER NOT NULL,
	ended_at INTEGER NOT NULL DEFAULT 0,
	FOREIGN KEY (room_id, coworker_id) REFERENCES workroom_members(room_id, coworker_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_workroom_member_sessions_member
	ON workroom_member_sessions(room_id, coworker_id, started_at);

CREATE INDEX IF NOT EXISTS idx_workroom_members_session
	ON workroom_members(session_agent_type, session_id);

CREATE INDEX IF NOT EXISTS idx_workroom_member_sessions_session
	ON workroom_member_sessions(session_agent_type, session_id);

CREATE TABLE IF NOT EXISTS workroom_messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	room_id TEXT NOT NULL REFERENCES workrooms(id) ON DELETE CASCADE,
	sender_type TEXT NOT NULL,
	sender_id TEXT NOT NULL,
	recipients_json TEXT NOT NULL DEFAULT '[]',
	kind TEXT NOT NULL DEFAULT 'message',
	ref_msg_id INTEGER NOT NULL DEFAULT 0,
	body_md TEXT NOT NULL,
	attachments_json TEXT NOT NULL DEFAULT '[]',
	created_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_workroom_messages_room_id
	ON workroom_messages(room_id, id);

CREATE TABLE IF NOT EXISTS coworker_draft_sessions (
	agent_type TEXT NOT NULL,
	session_id TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (agent_type, session_id)
);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("init coworker schema: %w", err)
	}
	if err := s.ensureColumnExists("workrooms", "soft_escalated_at_turn", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumnExists("workrooms", "watchdog_nudged", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumnExists("workroom_members", "bootstrap_sent", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumnExists("workroom_members", "pending_refresh_continue", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return nil
}

func (s *Store) ensureColumnExists(table, column, colDef string) error {
	rows, err := s.db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return fmt.Errorf("inspect %s columns: %w", table, err)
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
			return fmt.Errorf("scan %s column: %w", table, err)
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate %s columns: %w", table, err)
	}
	rows.Close()
	if _, err := s.db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, column, colDef)); err != nil {
		return fmt.Errorf("alter table %s add %s: %w", table, column, err)
	}
	return nil
}

// --- Coworker Trust CRUD ---

// GetCoworkerTrust fetches the Owner trust record for a repo-local Coworker.
func (s *Store) GetCoworkerTrust(scopeRoot, coworkerID string) (CoworkerTrustRecord, bool, error) {
	var rec CoworkerTrustRecord
	var trustedInt int
	err := s.db.QueryRow(
		`SELECT scope_root, coworker_id, config_hash, trusted, updated_at
		 FROM coworker_trusts WHERE scope_root = ? AND coworker_id = ?`,
		scopeRoot, coworkerID,
	).Scan(&rec.ScopeRoot, &rec.CoworkerID, &rec.ConfigHash, &trustedInt, &rec.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return CoworkerTrustRecord{}, false, nil
	}
	if err != nil {
		return CoworkerTrustRecord{}, false, fmt.Errorf("get coworker trust: %w", err)
	}
	rec.Trusted = trustedInt != 0
	return rec, true, nil
}

// SetCoworkerTrust upserts the Owner trust record for a repo-local Coworker.
func (s *Store) SetCoworkerTrust(scopeRoot, coworkerID, configHash string, trusted bool) error {
	if strings.TrimSpace(scopeRoot) == "" {
		return fmt.Errorf("%w: scope_root is required for trust record", ErrInvalidInput)
	}
	if err := ValidateCoworkerID(coworkerID); err != nil {
		return err
	}
	trustedInt := 0
	if trusted {
		trustedInt = 1
	}
	now := time.Now().Unix()
	_, err := s.db.Exec(
		`INSERT INTO coworker_trusts (scope_root, coworker_id, config_hash, trusted, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(scope_root, coworker_id) DO UPDATE SET
			config_hash = excluded.config_hash,
			trusted = excluded.trusted,
			updated_at = excluded.updated_at`,
		scopeRoot, coworkerID, configHash, trustedInt, now,
	)
	if err != nil {
		return fmt.Errorf("set coworker trust: %w", err)
	}
	return nil
}

// DeleteCoworkerTrust removes the trust record for a repo-local Coworker.
func (s *Store) DeleteCoworkerTrust(scopeRoot, coworkerID string) error {
	_, err := s.db.Exec(
		`DELETE FROM coworker_trusts WHERE scope_root = ? AND coworker_id = ?`,
		scopeRoot, coworkerID,
	)
	if err != nil {
		return fmt.Errorf("delete coworker trust: %w", err)
	}
	return nil
}

// --- Workroom CRUD ---

// CreateWorkroom creates a new Workroom with a 32-byte crypto-random hex room_token
// (stored only in SQLite and never serialized into protocol.WorkroomSummary).
func (s *Store) CreateWorkroom(in CreateWorkroomInput) (protocol.WorkroomSummary, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return protocol.WorkroomSummary{}, fmt.Errorf("%w: workroom title is required", ErrInvalidInput)
	}

	roomID := strings.TrimSpace(in.ID)
	if roomID == "" {
		rnd, err := randomHex(8)
		if err != nil {
			return protocol.WorkroomSummary{}, fmt.Errorf("generate room id: %w", err)
		}
		roomID = "rm-" + rnd
	} else if err := ValidateRoomID(roomID); err != nil {
		return protocol.WorkroomSummary{}, err
	}

	roomToken, err := randomHex(32)
	if err != nil {
		return protocol.WorkroomSummary{}, fmt.Errorf("generate room token: %w", err)
	}

	maxTurns := in.MaxAutonomousTurns
	if maxTurns <= 0 {
		maxTurns = DefaultMaxAutonomousTurns
	}
	softTurns := in.SoftEscalateTurns
	if softTurns <= 0 {
		softTurns = DefaultSoftEscalateTurns
	}
	if softTurns > maxTurns {
		softTurns = maxTurns
	}

	leadID := strings.TrimSpace(in.LeadCoworkerID)
	if leadID != "" {
		if err := ValidateCoworkerID(leadID); err != nil {
			return protocol.WorkroomSummary{}, err
		}
	}

	workspaces := in.Workspaces
	if workspaces == nil {
		workspaces = []protocol.WorkroomWorkspaceMount{}
	}
	if err := validateWorkspaces(workspaces); err != nil {
		return protocol.WorkroomSummary{}, err
	}
	wsJSON, err := json.Marshal(workspaces)
	if err != nil {
		return protocol.WorkroomSummary{}, fmt.Errorf("marshal workspaces: %w", err)
	}

	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return protocol.WorkroomSummary{}, err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.Exec(
		`INSERT INTO workrooms (
			id, title, goal, status, pause_reason, lead_coworker_id,
			workspaces_json, max_autonomous_turns, soft_escalate_turns,
			autonomous_turns_since_owner, needs_owner_attention, completion_summary,
			room_token, created_at, updated_at, archived_at
		) VALUES (?, ?, ?, ?, '', ?, ?, ?, ?, 0, 0, '', ?, ?, ?, 0)`,
		roomID, title, strings.TrimSpace(in.Goal), WorkroomStatusActive,
		leadID, string(wsJSON),
		maxTurns, softTurns, roomToken, now, now,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return protocol.WorkroomSummary{}, fmt.Errorf("%w: workroom %q already exists", ErrConflict, roomID)
		}
		return protocol.WorkroomSummary{}, fmt.Errorf("insert workroom: %w", err)
	}

	for _, m := range in.Members {
		if err := insertMemberTx(tx, roomID, m, now); err != nil {
			return protocol.WorkroomSummary{}, err
		}
	}

	if err := tx.Commit(); err != nil {
		return protocol.WorkroomSummary{}, fmt.Errorf("commit create workroom: %w", err)
	}
	return s.GetWorkroom(roomID)
}

// GetWorkroom fetches a Workroom summary including members, member session history, and message count.
func (s *Store) GetWorkroom(roomID string) (protocol.WorkroomSummary, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return protocol.WorkroomSummary{}, err
	}
	row := s.db.QueryRow(
		`SELECT id, title, goal, status, pause_reason, lead_coworker_id,
		        workspaces_json, max_autonomous_turns, soft_escalate_turns,
		        autonomous_turns_since_owner, needs_owner_attention, completion_summary,
		        created_at, updated_at, archived_at
		 FROM workrooms WHERE id = ?`,
		roomID,
	)
	summary, err := scanWorkroomSummary(row)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.WorkroomSummary{}, fmt.Errorf("%w: workroom %q", ErrNotFound, roomID)
	}
	if err != nil {
		return protocol.WorkroomSummary{}, fmt.Errorf("get workroom: %w", err)
	}
	if err := s.hydrateWorkroomSummary(&summary); err != nil {
		return protocol.WorkroomSummary{}, err
	}
	return summary, nil
}

// GetWorkroomToken returns the local UDS authentication token for roomID.
// Callers MUST NOT serialize this token into any protocol DTO or client-facing response.
func (s *Store) GetWorkroomToken(roomID string) (string, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return "", err
	}
	var token string
	err := s.db.QueryRow(`SELECT room_token FROM workrooms WHERE id = ?`, roomID).Scan(&token)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: workroom %q", ErrNotFound, roomID)
	}
	if err != nil {
		return "", fmt.Errorf("get workroom token: %w", err)
	}
	return token, nil
}

// VerifyWorkroomToken checks whether candidate matches the stored room_token in constant time.
func (s *Store) VerifyWorkroomToken(roomID, candidate string) (bool, error) {
	if strings.TrimSpace(candidate) == "" {
		return false, nil
	}
	expected, err := s.GetWorkroomToken(roomID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if len(expected) != len(candidate) {
		return false, nil
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(candidate)) == 1, nil
}

// ListWorkrooms returns all Workrooms matching statusFilter (optional) and includeArchived,
// along with the total count of non-archived Workrooms needing Owner attention.
func (s *Store) ListWorkrooms(statusFilter string, includeArchived bool) ([]protocol.WorkroomSummary, int, error) {
	statusFilter = strings.TrimSpace(statusFilter)
	if statusFilter != "" {
		if err := ValidateWorkroomStatus(statusFilter); err != nil {
			return nil, 0, err
		}
	}

	var needsBossCount int
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM workrooms WHERE status != ? AND needs_owner_attention = 1`,
		WorkroomStatusArchived,
	).Scan(&needsBossCount); err != nil {
		return nil, 0, fmt.Errorf("count needs_owner_attention: %w", err)
	}

	query := `SELECT id, title, goal, status, pause_reason, lead_coworker_id,
		        workspaces_json, max_autonomous_turns, soft_escalate_turns,
		        autonomous_turns_since_owner, needs_owner_attention, completion_summary,
		        created_at, updated_at, archived_at
		 FROM workrooms`
	var args []any
	var conds []string
	if statusFilter != "" {
		conds = append(conds, "status = ?")
		args = append(args, statusFilter)
	} else if !includeArchived {
		conds = append(conds, "status != ?")
		args = append(args, WorkroomStatusArchived)
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY updated_at DESC, created_at DESC, id ASC"

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list workrooms: %w", err)
	}
	defer rows.Close()

	rooms := make([]protocol.WorkroomSummary, 0)
	for rows.Next() {
		rm, err := scanWorkroomSummary(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan workroom: %w", err)
		}
		rooms = append(rooms, rm)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate workrooms: %w", err)
	}
	rows.Close()

	for i := range rooms {
		if err := s.hydrateWorkroomSummary(&rooms[i]); err != nil {
			return nil, 0, err
		}
	}
	return rooms, needsBossCount, nil
}

// UpdateWorkroom applies non-nil patch fields to a Workroom and returns the updated summary.
func (s *Store) UpdateWorkroom(roomID string, patch WorkroomPatch) (protocol.WorkroomSummary, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return protocol.WorkroomSummary{}, err
	}

	setClauses := make([]string, 0, 12)
	args := make([]any, 0, 13)

	if patch.Title != nil {
		t := strings.TrimSpace(*patch.Title)
		if t == "" {
			return protocol.WorkroomSummary{}, fmt.Errorf("%w: title must not be empty", ErrInvalidInput)
		}
		setClauses = append(setClauses, "title = ?")
		args = append(args, t)
	}
	if patch.Goal != nil {
		setClauses = append(setClauses, "goal = ?")
		args = append(args, strings.TrimSpace(*patch.Goal))
	}
	if patch.Status != nil {
		if err := ValidateWorkroomStatus(*patch.Status); err != nil {
			return protocol.WorkroomSummary{}, err
		}
		setClauses = append(setClauses, "status = ?")
		args = append(args, *patch.Status)
	}
	if patch.PauseReason != nil {
		if err := ValidatePauseReason(*patch.PauseReason); err != nil {
			return protocol.WorkroomSummary{}, err
		}
		setClauses = append(setClauses, "pause_reason = ?")
		args = append(args, *patch.PauseReason)
	}
	if patch.LeadCoworkerID != nil {
		lead := strings.TrimSpace(*patch.LeadCoworkerID)
		if lead != "" {
			if err := ValidateCoworkerID(lead); err != nil {
				return protocol.WorkroomSummary{}, err
			}
		}
		setClauses = append(setClauses, "lead_coworker_id = ?")
		args = append(args, lead)
	}
	if patch.Workspaces != nil {
		if err := validateWorkspaces(*patch.Workspaces); err != nil {
			return protocol.WorkroomSummary{}, err
		}
		b, err := json.Marshal(*patch.Workspaces)
		if err != nil {
			return protocol.WorkroomSummary{}, fmt.Errorf("marshal workspaces: %w", err)
		}
		setClauses = append(setClauses, "workspaces_json = ?")
		args = append(args, string(b))
	}
	if patch.MaxAutonomousTurns != nil {
		if *patch.MaxAutonomousTurns < 0 {
			return protocol.WorkroomSummary{}, fmt.Errorf("%w: max_autonomous_turns must be >= 0", ErrInvalidInput)
		}
		setClauses = append(setClauses, "max_autonomous_turns = ?")
		args = append(args, *patch.MaxAutonomousTurns)
	}
	if patch.SoftEscalateTurns != nil {
		if *patch.SoftEscalateTurns < 0 {
			return protocol.WorkroomSummary{}, fmt.Errorf("%w: soft_escalate_turns must be >= 0", ErrInvalidInput)
		}
		setClauses = append(setClauses, "soft_escalate_turns = ?")
		args = append(args, *patch.SoftEscalateTurns)
	}
	if patch.AutonomousTurnsSinceOwner != nil {
		if *patch.AutonomousTurnsSinceOwner < 0 {
			return protocol.WorkroomSummary{}, fmt.Errorf("%w: autonomous_turns_since_owner must be >= 0", ErrInvalidInput)
		}
		setClauses = append(setClauses, "autonomous_turns_since_owner = ?")
		args = append(args, *patch.AutonomousTurnsSinceOwner)
	}
	if patch.NeedsOwnerAttention != nil {
		v := 0
		if *patch.NeedsOwnerAttention {
			v = 1
		}
		setClauses = append(setClauses, "needs_owner_attention = ?")
		args = append(args, v)
	}
	if patch.CompletionSummary != nil {
		setClauses = append(setClauses, "completion_summary = ?")
		args = append(args, *patch.CompletionSummary)
	}
	if patch.ArchivedAt != nil {
		setClauses = append(setClauses, "archived_at = ?")
		args = append(args, *patch.ArchivedAt)
	}

	if len(setClauses) == 0 {
		return s.GetWorkroom(roomID)
	}

	setClauses = append(setClauses, "updated_at = ?")
	args = append(args, time.Now().Unix(), roomID)

	res, err := s.db.Exec(
		`UPDATE workrooms SET `+strings.Join(setClauses, ", ")+` WHERE id = ?`,
		args...,
	)
	if err != nil {
		return protocol.WorkroomSummary{}, fmt.Errorf("update workroom: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return protocol.WorkroomSummary{}, fmt.Errorf("%w: workroom %q", ErrNotFound, roomID)
	}
	return s.GetWorkroom(roomID)
}

// DeleteWorkroom deletes a Workroom and cascades to members, sessions, and messages.
func (s *Store) DeleteWorkroom(roomID string) error {
	if err := ValidateRoomID(roomID); err != nil {
		return err
	}
	res, err := s.db.Exec(`DELETE FROM workrooms WHERE id = ?`, roomID)
	if err != nil {
		return fmt.Errorf("delete workroom: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: workroom %q", ErrNotFound, roomID)
	}
	return nil
}

// --- Workroom Member & Session CRUD ---

// AddWorkroomMember adds a Coworker to an existing Workroom.
func (s *Store) AddWorkroomMember(member protocol.WorkroomMember) (protocol.WorkroomMember, error) {
	if err := ValidateRoomID(member.RoomID); err != nil {
		return protocol.WorkroomMember{}, err
	}
	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return protocol.WorkroomMember{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := insertMemberTx(tx, member.RoomID, member, now); err != nil {
		return protocol.WorkroomMember{}, err
	}
	if _, err := tx.Exec(`UPDATE workrooms SET updated_at = ? WHERE id = ?`, now, member.RoomID); err != nil {
		return protocol.WorkroomMember{}, fmt.Errorf("touch workroom: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return protocol.WorkroomMember{}, err
	}
	return s.GetWorkroomMember(member.RoomID, member.CoworkerID)
}

func insertMemberTx(tx *sql.Tx, roomID string, m protocol.WorkroomMember, now int64) error {
	if err := ValidateCoworkerID(m.CoworkerID); err != nil {
		return err
	}
	displayName := strings.TrimSpace(m.DisplayName)
	if displayName == "" {
		displayName = m.CoworkerID
	}
	status := strings.TrimSpace(m.Status)
	if status == "" {
		status = MemberStatusIdle
	}
	if err := ValidateMemberStatus(status); err != nil {
		return err
	}
	accessMap := m.WorkspaceAccess
	if accessMap == nil {
		accessMap = map[string]string{}
	}
	for mountID, access := range accessMap {
		if err := ValidateMountID(mountID); err != nil {
			return err
		}
		if err := ValidateWorkspaceAccess(access); err != nil {
			return err
		}
	}
	accessJSON, err := json.Marshal(accessMap)
	if err != nil {
		return fmt.Errorf("marshal workspace_access: %w", err)
	}
	joinedAt := m.JoinedAt
	if joinedAt == 0 {
		joinedAt = now
	}
	_, err = tx.Exec(
		`INSERT INTO workroom_members (
			room_id, coworker_id, scope_root, display_name, title, avatar, color,
			workspace_access_json, session_agent_type, session_id, status,
			last_error, consecutive_failures, last_read_msg_id, pending_refresh_summary,
			joined_at, last_active_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		roomID, m.CoworkerID, m.ScopeRoot, displayName, m.Title, m.Avatar, m.Color,
		string(accessJSON), m.SessionAgentType, m.SessionID, status,
		m.LastError, m.ConsecutiveFailures, m.LastReadMsgID, m.PendingRefreshSummary,
		joinedAt, m.LastActiveAt,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return fmt.Errorf("%w: member %q already in workroom %q", ErrConflict, m.CoworkerID, roomID)
		}
		if isForeignKeyError(err) {
			return fmt.Errorf("%w: workroom %q", ErrNotFound, roomID)
		}
		return fmt.Errorf("insert workroom member: %w", err)
	}
	return nil
}

// GetWorkroomMember fetches a single WorkroomMember along with its session history.
func (s *Store) GetWorkroomMember(roomID, coworkerID string) (protocol.WorkroomMember, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return protocol.WorkroomMember{}, err
	}
	if err := ValidateCoworkerID(coworkerID); err != nil {
		return protocol.WorkroomMember{}, err
	}
	row := s.db.QueryRow(
		`SELECT room_id, coworker_id, scope_root, display_name, title, avatar, color,
		        workspace_access_json, session_agent_type, session_id, status,
		        last_error, consecutive_failures, last_read_msg_id, pending_refresh_summary,
		        joined_at, last_active_at
		 FROM workroom_members WHERE room_id = ? AND coworker_id = ?`,
		roomID, coworkerID,
	)
	m, err := scanWorkroomMember(row)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.WorkroomMember{}, fmt.Errorf("%w: member %q in workroom %q", ErrNotFound, coworkerID, roomID)
	}
	if err != nil {
		return protocol.WorkroomMember{}, fmt.Errorf("get workroom member: %w", err)
	}
	sessions, err := s.ListMemberSessions(roomID, coworkerID)
	if err != nil {
		return protocol.WorkroomMember{}, err
	}
	m.Sessions = sessions
	return m, nil
}

// UpdateWorkroomMember applies non-nil patch fields to a WorkroomMember.
func (s *Store) UpdateWorkroomMember(roomID, coworkerID string, patch MemberPatch) (protocol.WorkroomMember, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return protocol.WorkroomMember{}, err
	}
	if err := ValidateCoworkerID(coworkerID); err != nil {
		return protocol.WorkroomMember{}, err
	}

	setClauses := make([]string, 0, 12)
	args := make([]any, 0, 14)

	if patch.DisplayName != nil {
		setClauses = append(setClauses, "display_name = ?")
		args = append(args, strings.TrimSpace(*patch.DisplayName))
	}
	if patch.Title != nil {
		setClauses = append(setClauses, "title = ?")
		args = append(args, strings.TrimSpace(*patch.Title))
	}
	if patch.Avatar != nil {
		setClauses = append(setClauses, "avatar = ?")
		args = append(args, strings.TrimSpace(*patch.Avatar))
	}
	if patch.Color != nil {
		setClauses = append(setClauses, "color = ?")
		args = append(args, strings.TrimSpace(*patch.Color))
	}
	if patch.WorkspaceAccess != nil {
		for mountID, access := range *patch.WorkspaceAccess {
			if err := ValidateMountID(mountID); err != nil {
				return protocol.WorkroomMember{}, err
			}
			if err := ValidateWorkspaceAccess(access); err != nil {
				return protocol.WorkroomMember{}, err
			}
		}
		b, err := json.Marshal(*patch.WorkspaceAccess)
		if err != nil {
			return protocol.WorkroomMember{}, fmt.Errorf("marshal workspace_access: %w", err)
		}
		setClauses = append(setClauses, "workspace_access_json = ?")
		args = append(args, string(b))
	}
	if patch.SessionAgentType != nil {
		setClauses = append(setClauses, "session_agent_type = ?")
		args = append(args, strings.TrimSpace(*patch.SessionAgentType))
	}
	if patch.SessionID != nil {
		setClauses = append(setClauses, "session_id = ?")
		args = append(args, strings.TrimSpace(*patch.SessionID))
	}
	if patch.Status != nil {
		if err := ValidateMemberStatus(*patch.Status); err != nil {
			return protocol.WorkroomMember{}, err
		}
		setClauses = append(setClauses, "status = ?")
		args = append(args, *patch.Status)
	}
	if patch.LastError != nil {
		setClauses = append(setClauses, "last_error = ?")
		args = append(args, *patch.LastError)
	}
	if patch.ConsecutiveFailures != nil {
		setClauses = append(setClauses, "consecutive_failures = ?")
		args = append(args, *patch.ConsecutiveFailures)
	}
	if patch.PendingRefreshSummary != nil {
		setClauses = append(setClauses, "pending_refresh_summary = ?")
		args = append(args, *patch.PendingRefreshSummary)
	}
	if patch.LastActiveAt != nil {
		setClauses = append(setClauses, "last_active_at = ?")
		args = append(args, *patch.LastActiveAt)
	}

	if len(setClauses) == 0 {
		return s.GetWorkroomMember(roomID, coworkerID)
	}

	args = append(args, roomID, coworkerID)
	res, err := s.db.Exec(
		`UPDATE workroom_members SET `+strings.Join(setClauses, ", ")+` WHERE room_id = ? AND coworker_id = ?`,
		args...,
	)
	if err != nil {
		return protocol.WorkroomMember{}, fmt.Errorf("update workroom member: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return protocol.WorkroomMember{}, fmt.Errorf("%w: member %q in workroom %q", ErrNotFound, coworkerID, roomID)
	}
	return s.GetWorkroomMember(roomID, coworkerID)
}

// RemoveWorkroomMember removes a Coworker from a Workroom (and clears lead_coworker_id if they were lead).
func (s *Store) RemoveWorkroomMember(roomID, coworkerID string) error {
	if err := ValidateRoomID(roomID); err != nil {
		return err
	}
	if err := ValidateCoworkerID(coworkerID); err != nil {
		return err
	}
	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(`DELETE FROM workroom_members WHERE room_id = ? AND coworker_id = ?`, roomID, coworkerID)
	if err != nil {
		return fmt.Errorf("delete workroom member: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: member %q in workroom %q", ErrNotFound, coworkerID, roomID)
	}
	if _, err := tx.Exec(
		`UPDATE workrooms SET lead_coworker_id = CASE WHEN lead_coworker_id = ? THEN '' ELSE lead_coworker_id END, updated_at = ? WHERE id = ?`,
		coworkerID, now, roomID,
	); err != nil {
		return fmt.Errorf("update workroom after member removal: %w", err)
	}
	return tx.Commit()
}

// RecordMemberSession atomically closes any previously open session for the member,
// inserts a new session record, and updates the member's active session_agent_type & session_id.
func (s *Store) RecordMemberSession(roomID, coworkerID, agentType, sessionID, handoffSummary string) (protocol.WorkroomMemberSession, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return protocol.WorkroomMemberSession{}, err
	}
	if err := ValidateCoworkerID(coworkerID); err != nil {
		return protocol.WorkroomMemberSession{}, err
	}
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)
	if agentType == "" || sessionID == "" {
		return protocol.WorkroomMemberSession{}, fmt.Errorf("%w: session_agent_type and session_id are required", ErrInvalidInput)
	}

	recID, err := randomHex(8)
	if err != nil {
		return protocol.WorkroomMemberSession{}, fmt.Errorf("generate session record id: %w", err)
	}
	recID = "ms-" + recID
	now := time.Now().Unix()

	tx, err := s.db.Begin()
	if err != nil {
		return protocol.WorkroomMemberSession{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(
		`UPDATE workroom_members
		 SET session_agent_type = ?, session_id = ?, last_active_at = ?
		 WHERE room_id = ? AND coworker_id = ?`,
		agentType, sessionID, now, roomID, coworkerID,
	)
	if err != nil {
		return protocol.WorkroomMemberSession{}, fmt.Errorf("update member active session: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return protocol.WorkroomMemberSession{}, fmt.Errorf("%w: member %q in workroom %q", ErrNotFound, coworkerID, roomID)
	}

	if _, err := tx.Exec(
		`UPDATE workroom_member_sessions
		 SET ended_at = ?
		 WHERE room_id = ? AND coworker_id = ? AND ended_at = 0`,
		now, roomID, coworkerID,
	); err != nil {
		return protocol.WorkroomMemberSession{}, fmt.Errorf("close previous member sessions: %w", err)
	}

	if _, err := tx.Exec(
		`INSERT INTO workroom_member_sessions (
			id, room_id, coworker_id, session_agent_type, session_id, handoff_summary, started_at, ended_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, 0)`,
		recID, roomID, coworkerID, agentType, sessionID, handoffSummary, now,
	); err != nil {
		return protocol.WorkroomMemberSession{}, fmt.Errorf("insert member session: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return protocol.WorkroomMemberSession{}, err
	}

	return protocol.WorkroomMemberSession{
		ID:               recID,
		SessionAgentType: agentType,
		SessionID:        sessionID,
		HandoffSummary:   handoffSummary,
		StartedAt:        now,
	}, nil
}

// ListMemberSessions returns all recorded sessions for a Workroom member ordered by started_at ASC.
func (s *Store) ListMemberSessions(roomID, coworkerID string) ([]protocol.WorkroomMemberSession, error) {
	rows, err := s.db.Query(
		`SELECT id, session_agent_type, session_id, handoff_summary, started_at, ended_at
		 FROM workroom_member_sessions
		 WHERE room_id = ? AND coworker_id = ?
		 ORDER BY started_at ASC, rowid ASC`,
		roomID, coworkerID,
	)
	if err != nil {
		return nil, fmt.Errorf("list member sessions: %w", err)
	}
	defer rows.Close()

	out := make([]protocol.WorkroomMemberSession, 0)
	for rows.Next() {
		var sess protocol.WorkroomMemberSession
		if err := rows.Scan(&sess.ID, &sess.SessionAgentType, &sess.SessionID, &sess.HandoffSummary, &sess.StartedAt, &sess.EndedAt); err != nil {
			return nil, fmt.Errorf("scan member session: %w", err)
		}
		out = append(out, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate member sessions: %w", err)
	}
	return out, nil
}

// --- Messages & Atomic Watermark Queries ---

// AppendMessage inserts a message into a Workroom timeline and bumps workrooms.updated_at.
func (s *Store) AppendMessage(msg protocol.WorkroomMessage) (protocol.WorkroomMessage, error) {
	if err := ValidateRoomID(msg.RoomID); err != nil {
		return protocol.WorkroomMessage{}, err
	}
	if err := ValidateSenderType(msg.SenderType); err != nil {
		return protocol.WorkroomMessage{}, err
	}
	if strings.TrimSpace(msg.SenderID) == "" {
		return protocol.WorkroomMessage{}, fmt.Errorf("%w: sender_id is required", ErrInvalidInput)
	}
	kind := strings.TrimSpace(msg.Kind)
	if kind == "" {
		kind = MessageKindMessage
	}
	if err := ValidateMessageKind(kind); err != nil {
		return protocol.WorkroomMessage{}, err
	}

	recipients := msg.Recipients
	if recipients == nil {
		recipients = []string{}
	}
	recipJSON, err := json.Marshal(recipients)
	if err != nil {
		return protocol.WorkroomMessage{}, fmt.Errorf("marshal recipients: %w", err)
	}

	// Defense in depth: never persist raw base64 image payloads into SQLite.
	attachments := make([]protocol.PromptAttachment, len(msg.Attachments))
	for i, att := range msg.Attachments {
		att.DataBase64 = ""
		attachments[i] = att
	}
	attJSON, err := json.Marshal(attachments)
	if err != nil {
		return protocol.WorkroomMessage{}, fmt.Errorf("marshal attachments: %w", err)
	}

	now := msg.CreatedAt
	if now == 0 {
		now = time.Now().Unix()
	}

	tx, err := s.db.Begin()
	if err != nil {
		return protocol.WorkroomMessage{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(
		`INSERT INTO workroom_messages (
			room_id, sender_type, sender_id, recipients_json, kind, ref_msg_id, body_md, attachments_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		msg.RoomID, msg.SenderType, msg.SenderID, string(recipJSON), kind, msg.RefMsgID, msg.BodyMD, string(attJSON), now,
	)
	if err != nil {
		if isForeignKeyError(err) {
			return protocol.WorkroomMessage{}, fmt.Errorf("%w: workroom %q", ErrNotFound, msg.RoomID)
		}
		return protocol.WorkroomMessage{}, fmt.Errorf("insert workroom message: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return protocol.WorkroomMessage{}, fmt.Errorf("get message id: %w", err)
	}
	if _, err := tx.Exec(`UPDATE workrooms SET updated_at = ? WHERE id = ?`, now, msg.RoomID); err != nil {
		return protocol.WorkroomMessage{}, fmt.Errorf("touch workroom updated_at: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return protocol.WorkroomMessage{}, err
	}

	msg.ID = id
	msg.Kind = kind
	msg.Recipients = recipients
	if len(attachments) == 0 {
		msg.Attachments = nil
	} else {
		msg.Attachments = attachments
	}
	msg.CreatedAt = now
	return msg, nil
}

// ListMessages returns a paginated slice of messages in a Workroom ordered ascending by id.
// - When afterMsgID > 0: returns messages with id > afterMsgID (forward catch-up).
// - When beforeMsgID > 0: returns the latest `limit` messages with id < beforeMsgID (backward scroll).
// - When both are 0: returns the latest `limit` messages in the room.
func (s *Store) ListMessages(roomID string, beforeMsgID, afterMsgID int64, limit int) ([]protocol.WorkroomMessage, bool, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return nil, false, err
	}
	if limit <= 0 {
		limit = DefaultMessagePageLimit
	}
	if limit > MaxMessagePageLimit {
		limit = MaxMessagePageLimit
	}
	fetchLimit := limit + 1

	var (
		rows    *sql.Rows
		err     error
		reverse bool
	)

	switch {
	case afterMsgID > 0:
		rows, err = s.db.Query(
			`SELECT id, room_id, sender_type, sender_id, recipients_json, kind, ref_msg_id, body_md, attachments_json, created_at
			 FROM workroom_messages
			 WHERE room_id = ? AND id > ?
			 ORDER BY id ASC
			 LIMIT ?`,
			roomID, afterMsgID, fetchLimit,
		)
	case beforeMsgID > 0:
		reverse = true
		rows, err = s.db.Query(
			`SELECT id, room_id, sender_type, sender_id, recipients_json, kind, ref_msg_id, body_md, attachments_json, created_at
			 FROM workroom_messages
			 WHERE room_id = ? AND id < ?
			 ORDER BY id DESC
			 LIMIT ?`,
			roomID, beforeMsgID, fetchLimit,
		)
	default:
		reverse = true
		rows, err = s.db.Query(
			`SELECT id, room_id, sender_type, sender_id, recipients_json, kind, ref_msg_id, body_md, attachments_json, created_at
			 FROM workroom_messages
			 WHERE room_id = ?
			 ORDER BY id DESC
			 LIMIT ?`,
			roomID, fetchLimit,
		)
	}
	if err != nil {
		return nil, false, fmt.Errorf("list workroom messages: %w", err)
	}
	defer rows.Close()

	msgs := make([]protocol.WorkroomMessage, 0, limit)
	for rows.Next() {
		m, err := scanWorkroomMessage(rows)
		if err != nil {
			return nil, false, fmt.Errorf("scan workroom message: %w", err)
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate workroom messages: %w", err)
	}

	hasMore := false
	if len(msgs) > limit {
		hasMore = true
		msgs = msgs[:limit]
	}
	if reverse {
		for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
			msgs[i], msgs[j] = msgs[j], msgs[i]
		}
	}
	return msgs, hasMore, nil
}

// UnreadMessagesForMember returns all messages in roomID with id > member.last_read_msg_id,
// ordered ascending by id.
func (s *Store) UnreadMessagesForMember(roomID, coworkerID string, limit int) ([]protocol.WorkroomMessage, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return nil, err
	}
	if err := ValidateCoworkerID(coworkerID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = MaxMessagePageLimit
	}

	var lastRead int64
	err := s.db.QueryRow(
		`SELECT last_read_msg_id FROM workroom_members WHERE room_id = ? AND coworker_id = ?`,
		roomID, coworkerID,
	).Scan(&lastRead)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: member %q in workroom %q", ErrNotFound, coworkerID, roomID)
	}
	if err != nil {
		return nil, fmt.Errorf("read member watermark: %w", err)
	}

	rows, err := s.db.Query(
		`SELECT id, room_id, sender_type, sender_id, recipients_json, kind, ref_msg_id, body_md, attachments_json, created_at
		 FROM workroom_messages
		 WHERE room_id = ? AND id > ?
		 ORDER BY id ASC
		 LIMIT ?`,
		roomID, lastRead, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query unread messages: %w", err)
	}
	defer rows.Close()

	out := make([]protocol.WorkroomMessage, 0)
	for rows.Next() {
		m, err := scanWorkroomMessage(rows)
		if err != nil {
			return nil, fmt.Errorf("scan unread message: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate unread messages: %w", err)
	}
	return out, nil
}

// MessagesAfterID returns up to limit messages in roomID with id > afterID,
// ordered ascending by id. Unlike ListMessages, afterID == 0 starts from the
// beginning of the room timeline in ascending order.
func (s *Store) MessagesAfterID(roomID string, afterID int64, limit int) ([]protocol.WorkroomMessage, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return nil, err
	}
	if afterID < 0 {
		afterID = 0
	}
	if limit <= 0 {
		limit = MaxMessagePageLimit
	}
	if limit > MaxMessagePageLimit {
		limit = MaxMessagePageLimit
	}

	rows, err := s.db.Query(
		`SELECT id, room_id, sender_type, sender_id, recipients_json, kind, ref_msg_id, body_md, attachments_json, created_at
		 FROM workroom_messages
		 WHERE room_id = ? AND id > ?
		 ORDER BY id ASC
		 LIMIT ?`,
		roomID, afterID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query messages after id: %w", err)
	}
	defer rows.Close()

	out := make([]protocol.WorkroomMessage, 0)
	for rows.Next() {
		m, err := scanWorkroomMessage(rows)
		if err != nil {
			return nil, fmt.Errorf("scan message after id: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate messages after id: %w", err)
	}
	return out, nil
}

// AdvanceMemberWatermark atomically advances a member's last_read_msg_id monotonically
// (never moving backwards) and returns the resulting watermark.
func (s *Store) AdvanceMemberWatermark(roomID, coworkerID string, lastReadMsgID int64) (int64, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return 0, err
	}
	if err := ValidateCoworkerID(coworkerID); err != nil {
		return 0, err
	}
	if lastReadMsgID < 0 {
		return 0, fmt.Errorf("%w: last_read_msg_id must be >= 0", ErrInvalidInput)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(
		`UPDATE workroom_members
		 SET last_read_msg_id = MAX(last_read_msg_id, ?)
		 WHERE room_id = ? AND coworker_id = ?`,
		lastReadMsgID, roomID, coworkerID,
	)
	if err != nil {
		return 0, fmt.Errorf("advance member watermark: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return 0, fmt.Errorf("%w: member %q in workroom %q", ErrNotFound, coworkerID, roomID)
	}

	var updated int64
	if err := tx.QueryRow(
		`SELECT last_read_msg_id FROM workroom_members WHERE room_id = ? AND coworker_id = ?`,
		roomID, coworkerID,
	).Scan(&updated); err != nil {
		return 0, fmt.Errorf("read updated watermark: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return updated, nil
}

// WorkroomRuntimeState stores internal orchestration flags for a Workroom.
type WorkroomRuntimeState struct {
	WatchdogNudged      bool
	SoftEscalatedAtTurn int
}

// MemberRuntimeState stores internal orchestration state for a Workroom member.
type MemberRuntimeState struct {
	BootstrapSent          bool
	PendingRefreshSummary  string
	PendingRefreshContinue string
}

// GetWorkroomRuntimeState reads durable watchdog and soft-escalation state for a Workroom.
func (s *Store) GetWorkroomRuntimeState(roomID string) (WorkroomRuntimeState, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return WorkroomRuntimeState{}, err
	}
	var (
		watchdog int
		softTurn int
	)
	err := s.db.QueryRow(
		`SELECT watchdog_nudged, soft_escalated_at_turn FROM workrooms WHERE id = ?`,
		roomID,
	).Scan(&watchdog, &softTurn)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkroomRuntimeState{}, fmt.Errorf("%w: workroom %q", ErrNotFound, roomID)
	}
	if err != nil {
		return WorkroomRuntimeState{}, fmt.Errorf("get workroom runtime state: %w", err)
	}
	return WorkroomRuntimeState{
		WatchdogNudged:      watchdog != 0,
		SoftEscalatedAtTurn: softTurn,
	}, nil
}

// UpdateWorkroomRuntimeState updates durable watchdog and/or soft-escalation state for a Workroom.
func (s *Store) UpdateWorkroomRuntimeState(roomID string, watchdogNudged *bool, softEscalatedAtTurn *int) error {
	if err := ValidateRoomID(roomID); err != nil {
		return err
	}
	setClauses := make([]string, 0, 2)
	args := make([]any, 0, 3)
	if watchdogNudged != nil {
		v := 0
		if *watchdogNudged {
			v = 1
		}
		setClauses = append(setClauses, "watchdog_nudged = ?")
		args = append(args, v)
	}
	if softEscalatedAtTurn != nil {
		setClauses = append(setClauses, "soft_escalated_at_turn = ?")
		args = append(args, *softEscalatedAtTurn)
	}
	if len(setClauses) == 0 {
		return nil
	}
	args = append(args, roomID)
	res, err := s.db.Exec(
		`UPDATE workrooms SET `+strings.Join(setClauses, ", ")+` WHERE id = ?`,
		args...,
	)
	if err != nil {
		return fmt.Errorf("update workroom runtime state: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: workroom %q", ErrNotFound, roomID)
	}
	return nil
}

// IncrementAutonomousTurns atomically increments autonomous_turns_since_owner and returns the new value.
func (s *Store) IncrementAutonomousTurns(roomID string) (int, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(
		`UPDATE workrooms SET autonomous_turns_since_owner = autonomous_turns_since_owner + 1, updated_at = ? WHERE id = ?`,
		time.Now().Unix(), roomID,
	)
	if err != nil {
		return 0, fmt.Errorf("increment autonomous turns: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return 0, fmt.Errorf("%w: workroom %q", ErrNotFound, roomID)
	}
	var turns int
	if err := tx.QueryRow(`SELECT autonomous_turns_since_owner FROM workrooms WHERE id = ?`, roomID).Scan(&turns); err != nil {
		return 0, fmt.Errorf("read autonomous turns: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return turns, nil
}

// TransitionRoomToHardFuse atomically transitions an active workroom to paused/hard_fuse.
// Returns transitioned=true only for the caller that performed the active -> paused transition,
// preventing duplicate notices and notifications under concurrent deliveries.
func (s *Store) TransitionRoomToHardFuse(roomID string) (protocol.WorkroomSummary, bool, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return protocol.WorkroomSummary{}, false, err
	}
	res, err := s.db.Exec(
		`UPDATE workrooms
		 SET status = ?, pause_reason = ?, needs_owner_attention = 1, updated_at = ?
		 WHERE id = ? AND status = ?`,
		WorkroomStatusPaused, PauseReasonHardFuse, time.Now().Unix(), roomID, WorkroomStatusActive,
	)
	if err != nil {
		return protocol.WorkroomSummary{}, false, fmt.Errorf("transition workroom to hard fuse: %w", err)
	}
	n, _ := res.RowsAffected()
	room, err := s.GetWorkroom(roomID)
	if err != nil {
		return protocol.WorkroomSummary{}, false, err
	}
	return room, n > 0, nil
}

// TryMarkSoftEscalated atomically advances soft_escalated_at_turn to turn if turn is
// strictly greater than the recorded value, returning true only for the winning caller.
func (s *Store) TryMarkSoftEscalated(roomID string, turn int) (bool, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return false, err
	}
	res, err := s.db.Exec(
		`UPDATE workrooms
		 SET soft_escalated_at_turn = ?
		 WHERE id = ? AND soft_escalated_at_turn < ?`,
		turn, roomID, turn,
	)
	if err != nil {
		return false, fmt.Errorf("mark soft escalated: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// GetMemberRuntimeState reads durable bootstrap and deferred-refresh state for a member.
func (s *Store) GetMemberRuntimeState(roomID, coworkerID string) (MemberRuntimeState, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return MemberRuntimeState{}, err
	}
	if err := ValidateCoworkerID(coworkerID); err != nil {
		return MemberRuntimeState{}, err
	}
	var (
		boot int
		st   MemberRuntimeState
	)
	err := s.db.QueryRow(
		`SELECT bootstrap_sent, pending_refresh_summary, pending_refresh_continue
		 FROM workroom_members WHERE room_id = ? AND coworker_id = ?`,
		roomID, coworkerID,
	).Scan(&boot, &st.PendingRefreshSummary, &st.PendingRefreshContinue)
	if errors.Is(err, sql.ErrNoRows) {
		return MemberRuntimeState{}, fmt.Errorf("%w: member %q in workroom %q", ErrNotFound, coworkerID, roomID)
	}
	if err != nil {
		return MemberRuntimeState{}, fmt.Errorf("get member runtime state: %w", err)
	}
	st.BootstrapSent = boot != 0
	return st, nil
}

// UpdateMemberRuntimeState updates durable bootstrap and/or deferred-refresh fields for a member.
func (s *Store) UpdateMemberRuntimeState(roomID, coworkerID string, bootstrapSent *bool, pendingSummary, pendingContinue *string) error {
	if err := ValidateRoomID(roomID); err != nil {
		return err
	}
	if err := ValidateCoworkerID(coworkerID); err != nil {
		return err
	}
	setClauses := make([]string, 0, 3)
	args := make([]any, 0, 5)
	if bootstrapSent != nil {
		v := 0
		if *bootstrapSent {
			v = 1
		}
		setClauses = append(setClauses, "bootstrap_sent = ?")
		args = append(args, v)
	}
	if pendingSummary != nil {
		setClauses = append(setClauses, "pending_refresh_summary = ?")
		args = append(args, *pendingSummary)
	}
	if pendingContinue != nil {
		setClauses = append(setClauses, "pending_refresh_continue = ?")
		args = append(args, *pendingContinue)
	}
	if len(setClauses) == 0 {
		return nil
	}
	args = append(args, roomID, coworkerID)
	res, err := s.db.Exec(
		`UPDATE workroom_members SET `+strings.Join(setClauses, ", ")+` WHERE room_id = ? AND coworker_id = ?`,
		args...,
	)
	if err != nil {
		return fmt.Errorf("update member runtime state: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: member %q in workroom %q", ErrNotFound, coworkerID, roomID)
	}
	return nil
}

// ArchiveActiveMemberSession closes any open workroom_member_sessions row, clears the
// member's active session_id, bootstrap_sent, and pending refresh fields, while strictly
// preserving last_read_msg_id.
func (s *Store) ArchiveActiveMemberSession(roomID, coworkerID, handoffSummary string) error {
	if err := ValidateRoomID(roomID); err != nil {
		return err
	}
	if err := ValidateCoworkerID(coworkerID); err != nil {
		return err
	}
	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if handoffSummary != "" {
		if _, err := tx.Exec(
			`UPDATE workroom_member_sessions
			 SET ended_at = ?, handoff_summary = CASE WHEN handoff_summary = '' THEN ? ELSE handoff_summary END
			 WHERE room_id = ? AND coworker_id = ? AND ended_at = 0`,
			now, handoffSummary, roomID, coworkerID,
		); err != nil {
			return fmt.Errorf("archive open member sessions: %w", err)
		}
	} else {
		if _, err := tx.Exec(
			`UPDATE workroom_member_sessions
			 SET ended_at = ?
			 WHERE room_id = ? AND coworker_id = ? AND ended_at = 0`,
			now, roomID, coworkerID,
		); err != nil {
			return fmt.Errorf("archive open member sessions: %w", err)
		}
	}

	// Keep pending_refresh_summary intact until the fresh session is created &
	// bootstrapped so delayed wakeups and retries never lose the handoff summary.
	res, err := tx.Exec(
		`UPDATE workroom_members
		 SET session_id = '', bootstrap_sent = 0, pending_refresh_continue = ''
		 WHERE room_id = ? AND coworker_id = ?`,
		roomID, coworkerID,
	)
	if err != nil {
		return fmt.Errorf("clear member active session: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: member %q in workroom %q", ErrNotFound, coworkerID, roomID)
	}
	return tx.Commit()
}

// --- Internal Hydration & Scan Helpers ---

func (s *Store) hydrateWorkroomSummary(summary *protocol.WorkroomSummary) error {
	var msgCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM workroom_messages WHERE room_id = ?`, summary.ID).Scan(&msgCount); err != nil {
		return fmt.Errorf("count workroom messages: %w", err)
	}
	summary.MessageCount = msgCount

	rows, err := s.db.Query(
		`SELECT room_id, coworker_id, scope_root, display_name, title, avatar, color,
		        workspace_access_json, session_agent_type, session_id, status,
		        last_error, consecutive_failures, last_read_msg_id, pending_refresh_summary,
		        joined_at, last_active_at
		 FROM workroom_members
		 WHERE room_id = ?
		 ORDER BY joined_at ASC, coworker_id ASC`,
		summary.ID,
	)
	if err != nil {
		return fmt.Errorf("list workroom members: %w", err)
	}
	defer rows.Close()

	members := make([]protocol.WorkroomMember, 0)
	for rows.Next() {
		m, err := scanWorkroomMember(rows)
		if err != nil {
			return fmt.Errorf("scan workroom member: %w", err)
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate workroom members: %w", err)
	}
	rows.Close()

	for i := range members {
		sessions, err := s.ListMemberSessions(summary.ID, members[i].CoworkerID)
		if err != nil {
			return err
		}
		members[i].Sessions = sessions
	}
	summary.Members = members
	s.populateMemberUnreadCounts(summary)
	return nil
}

// CountUnreadForMember returns the count of unread messages addressed to coworkerID
// with id > lastReadMsgID in roomID.
func (s *Store) CountUnreadForMember(roomID, leadCoworkerID, coworkerID string, lastReadMsgID int64) int {
	rows, err := s.db.Query(
		`SELECT sender_type, sender_id, recipients_json, kind
		 FROM workroom_messages
		 WHERE room_id = ? AND id > ?
		 ORDER BY id ASC`,
		roomID, lastReadMsgID,
	)
	if err != nil {
		return 0
	}
	defer rows.Close()
	roomStub := protocol.WorkroomSummary{ID: roomID, LeadCoworkerID: leadCoworkerID}
	count := 0
	for rows.Next() {
		var senderType, senderID, recipsJSON, kind string
		if err := rows.Scan(&senderType, &senderID, &recipsJSON, &kind); err != nil {
			continue
		}
		var recips []string
		if recipsJSON != "" {
			_ = json.Unmarshal([]byte(recipsJSON), &recips)
		}
		msg := protocol.WorkroomMessage{
			SenderType: senderType,
			SenderID:   senderID,
			Recipients: recips,
			Kind:       kind,
		}
		if isMessageAddressedTo(roomStub, msg, coworkerID) {
			count++
		}
	}
	return count
}

func (s *Store) populateMemberUnreadCounts(summary *protocol.WorkroomSummary) {
	if summary == nil || len(summary.Members) == 0 || summary.MessageCount == 0 {
		return
	}
	minRead := summary.Members[0].LastReadMsgID
	for _, m := range summary.Members[1:] {
		if m.LastReadMsgID < minRead {
			minRead = m.LastReadMsgID
		}
	}
	rows, err := s.db.Query(
		`SELECT id, sender_type, sender_id, recipients_json, kind
		 FROM workroom_messages
		 WHERE room_id = ? AND id > ?
		 ORDER BY id ASC`,
		summary.ID, minRead,
	)
	if err != nil {
		return
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id         int64
			senderType string
			senderID   string
			recipsJSON string
			kind       string
		)
		if err := rows.Scan(&id, &senderType, &senderID, &recipsJSON, &kind); err != nil {
			continue
		}
		var recips []string
		if recipsJSON != "" {
			_ = json.Unmarshal([]byte(recipsJSON), &recips)
		}
		msg := protocol.WorkroomMessage{
			ID:         id,
			SenderType: senderType,
			SenderID:   senderID,
			Recipients: recips,
			Kind:       kind,
		}
		for i := range summary.Members {
			if id > summary.Members[i].LastReadMsgID && isMessageAddressedTo(*summary, msg, summary.Members[i].CoworkerID) {
				summary.Members[i].UnreadCount++
			}
		}
	}
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanWorkroomSummary(sc rowScanner) (protocol.WorkroomSummary, error) {
	var (
		w          protocol.WorkroomSummary
		wsJSON     string
		needsOwner int
	)
	if err := sc.Scan(
		&w.ID, &w.Title, &w.Goal, &w.Status, &w.PauseReason, &w.LeadCoworkerID,
		&wsJSON, &w.MaxAutonomousTurns, &w.SoftEscalateTurns,
		&w.AutonomousTurnsSinceOwner, &needsOwner, &w.CompletionSummary,
		&w.CreatedAt, &w.UpdatedAt, &w.ArchivedAt,
	); err != nil {
		return protocol.WorkroomSummary{}, err
	}
	w.NeedsOwnerAttention = needsOwner != 0
	if wsJSON != "" {
		if err := json.Unmarshal([]byte(wsJSON), &w.Workspaces); err != nil {
			return protocol.WorkroomSummary{}, fmt.Errorf("unmarshal workspaces_json: %w", err)
		}
	}
	if w.Workspaces == nil {
		w.Workspaces = []protocol.WorkroomWorkspaceMount{}
	}
	w.Members = []protocol.WorkroomMember{}
	return w, nil
}

func scanWorkroomMember(sc rowScanner) (protocol.WorkroomMember, error) {
	var (
		m          protocol.WorkroomMember
		accessJSON string
	)
	if err := sc.Scan(
		&m.RoomID, &m.CoworkerID, &m.ScopeRoot, &m.DisplayName, &m.Title, &m.Avatar, &m.Color,
		&accessJSON, &m.SessionAgentType, &m.SessionID, &m.Status,
		&m.LastError, &m.ConsecutiveFailures, &m.LastReadMsgID, &m.PendingRefreshSummary,
		&m.JoinedAt, &m.LastActiveAt,
	); err != nil {
		return protocol.WorkroomMember{}, err
	}
	if accessJSON != "" && accessJSON != "{}" {
		if err := json.Unmarshal([]byte(accessJSON), &m.WorkspaceAccess); err != nil {
			return protocol.WorkroomMember{}, fmt.Errorf("unmarshal workspace_access_json: %w", err)
		}
	}
	return m, nil
}

func scanWorkroomMessage(sc rowScanner) (protocol.WorkroomMessage, error) {
	var (
		m         protocol.WorkroomMessage
		recipJSON string
		attJSON   string
	)
	if err := sc.Scan(
		&m.ID, &m.RoomID, &m.SenderType, &m.SenderID,
		&recipJSON, &m.Kind, &m.RefMsgID, &m.BodyMD, &attJSON, &m.CreatedAt,
	); err != nil {
		return protocol.WorkroomMessage{}, err
	}
	if recipJSON != "" {
		if err := json.Unmarshal([]byte(recipJSON), &m.Recipients); err != nil {
			return protocol.WorkroomMessage{}, fmt.Errorf("unmarshal recipients_json: %w", err)
		}
	}
	if m.Recipients == nil {
		m.Recipients = []string{}
	}
	if attJSON != "" && attJSON != "[]" {
		if err := json.Unmarshal([]byte(attJSON), &m.Attachments); err != nil {
			return protocol.WorkroomMessage{}, fmt.Errorf("unmarshal attachments_json: %w", err)
		}
	}
	return m, nil
}

func randomHex(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func isUniqueConstraintError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") || strings.Contains(msg, "primary key")
}

func isForeignKeyError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "foreign key constraint failed")
}

func (s *Store) RecordDraftSession(agentType, sessionID string) error {
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)
	if agentType == "" || sessionID == "" {
		return nil
	}
	_, err := s.db.Exec(
		`INSERT OR IGNORE INTO coworker_draft_sessions (agent_type, session_id, created_at) VALUES (?, ?, ?)`,
		agentType, sessionID, time.Now().Unix(),
	)
	if err != nil {
		return fmt.Errorf("record coworker draft session: %w", err)
	}
	return nil
}

// ListAllKnownSessions returns every (agentType, sessionID) pair recorded across
// coworker_draft_sessions, workroom_members, and workroom_member_sessions so
// Manager can serve IsCoworkerSession from an O(1) in-memory index without per-scan SQLite queries.
func (s *Store) ListAllKnownSessions() ([][2]string, error) {
	rows, err := s.db.Query(`
		SELECT agent_type, session_id FROM coworker_draft_sessions WHERE agent_type != '' AND session_id != ''
		UNION
		SELECT session_agent_type, session_id FROM workroom_members WHERE session_agent_type != '' AND session_id != ''
		UNION
		SELECT session_agent_type, session_id FROM workroom_member_sessions WHERE session_agent_type != '' AND session_id != ''`)
	if err != nil {
		return nil, fmt.Errorf("list known coworker sessions: %w", err)
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var agentType, sessionID string
		if err := rows.Scan(&agentType, &sessionID); err != nil {
			return nil, fmt.Errorf("scan known coworker session: %w", err)
		}
		agentType = strings.TrimSpace(agentType)
		sessionID = strings.TrimSpace(sessionID)
		if agentType != "" && sessionID != "" {
			out = append(out, [2]string{agentType, sessionID})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate known coworker sessions: %w", err)
	}
	return out, nil
}

// LookupMemberSessionRoom returns the roomID owning an active or historical
// Workroom member session (agentType, sessionID).
func (s *Store) LookupMemberSessionRoom(agentType, sessionID string) (string, bool, error) {
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)
	if agentType == "" || sessionID == "" {
		return "", false, nil
	}
	var roomID string
	err := s.db.QueryRow(`
		SELECT room_id FROM workroom_members WHERE session_agent_type = ? AND session_id = ?
		UNION ALL
		SELECT room_id FROM workroom_member_sessions WHERE session_agent_type = ? AND session_id = ?
		LIMIT 1`,
		agentType, sessionID,
		agentType, sessionID,
	).Scan(&roomID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("lookup member session room: %w", err)
	}
	return roomID, true, nil
}

// IsKnownSession reports whether (agentType, sessionID) belongs to any Coworker
// Workroom member (active or historical) or AI Coworker draft session.
func (s *Store) IsKnownSession(agentType, sessionID string) (bool, error) {
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)
	if agentType == "" || sessionID == "" {
		return false, nil
	}
	var found int
	err := s.db.QueryRow(`
		SELECT 1 FROM coworker_draft_sessions WHERE agent_type = ? AND session_id = ?
		UNION ALL
		SELECT 1 FROM workroom_members WHERE session_agent_type = ? AND session_id = ?
		UNION ALL
		SELECT 1 FROM workroom_member_sessions WHERE session_agent_type = ? AND session_id = ?
		LIMIT 1`,
		agentType, sessionID,
		agentType, sessionID,
		agentType, sessionID,
	).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lookup coworker session: %w", err)
	}
	return found == 1, nil
}

func validateWorkspaces(workspaces []protocol.WorkroomWorkspaceMount) error {
	seen := make(map[string]struct{}, len(workspaces))
	for _, ws := range workspaces {
		if err := ValidateMountID(ws.ID); err != nil {
			return err
		}
		if _, dup := seen[ws.ID]; dup {
			return fmt.Errorf("%w: duplicate workspace mount id %q", ErrInvalidInput, ws.ID)
		}
		seen[ws.ID] = struct{}{}
		if err := ValidateWorkspaceAccess(ws.Access); err != nil {
			return err
		}
	}
	return nil
}
