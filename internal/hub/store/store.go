package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/crypto"
	_ "modernc.org/sqlite"
)

// ErrNotFound indicates the target record does not exist (or is no longer active).
var ErrNotFound = errors.New("not found")

type OwnerAuth struct {
	PasswordHash   string
	TOTPSecret     string
	VaultSalt      []byte
	OwnerPubKey    string
	RecoveryHashes []string
	JWTSecret      []byte
}

type ClientDevice struct {
	ID               string `json:"id"`
	Label            string `json:"label"`
	RefreshTokenHash string `json:"-"`
	LastIP           string `json:"last_ip"`
	LastUA           string `json:"last_ua"`
	CreatedAt        int64  `json:"created_at"`
	LastUsedAt       int64  `json:"last_used_at"`
	Revoked          bool   `json:"revoked"`
}

type MachineRecord struct {
	ID         string `json:"machine_id"`
	Name       string `json:"name"`
	OS         string `json:"os"`
	PubKey     string `json:"-"`
	LastSeenAt int64  `json:"last_seen_at"`
	Revoked    bool   `json:"revoked"`
}

type NotifierRecord struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // ntfy | bark | webhook
	Name       string `json:"name"`
	ConfigJSON string `json:"config_json"`
	Enabled    bool   `json:"enabled"`
}

type Store struct {
	db *sql.DB
}

func isFileDBPath(dbPath string) bool {
	return dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:")
}

func Open(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, fmt.Errorf("db path must not be empty")
	}

	created := false
	if isFileDBPath(dbPath) {
		dir := filepath.Dir(dbPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("create db directory: %w", err)
			}
		}
		f, err := os.OpenFile(dbPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			created = true
			if closeErr := f.Close(); closeErr != nil {
				_ = os.Remove(dbPath)
				return nil, fmt.Errorf("close new db file: %w", closeErr)
			}
			if chmodErr := os.Chmod(dbPath, 0o600); chmodErr != nil {
				_ = os.Remove(dbPath)
				return nil, fmt.Errorf("chmod new db file: %w", chmodErr)
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("create db file: %w", err)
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
		return nil, err
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		cleanupOnErr()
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
	// Pure Relay Hub invariant: ONLY these 7 minimal tables may exist.
	// hub_settings stores ONLY Hub operational configuration (e.g. network_accel),
	// NEVER session lists, transcripts, project names, or file contents.
	const schema = `
CREATE TABLE IF NOT EXISTS owner_auth (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	password_hash TEXT NOT NULL,
	totp_secret TEXT NOT NULL,
	vault_salt BLOB NOT NULL,
	owner_pubkey TEXT NOT NULL,
	recovery_hashes_json TEXT NOT NULL,
	jwt_secret BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS client_devices (
	id TEXT PRIMARY KEY,
	label TEXT NOT NULL,
	refresh_token_hash TEXT NOT NULL UNIQUE,
	last_ip TEXT NOT NULL,
	last_ua TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	last_used_at INTEGER NOT NULL,
	revoked INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS pairing_tokens (
	token_hash TEXT PRIMARY KEY,
	expires_at INTEGER NOT NULL,
	used INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS machines (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	os TEXT NOT NULL,
	pubkey TEXT NOT NULL,
	last_seen_at INTEGER NOT NULL,
	revoked INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS notifiers (
	id TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	name TEXT NOT NULL,
	config_json TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS audit_logs (
	id INTEGER PRIMARY KEY,
	actor TEXT NOT NULL,
	event TEXT NOT NULL,
	detail TEXT NOT NULL,
	ip TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS hub_settings (
	key TEXT PRIMARY KEY,
	value_json TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);`
	_, err := s.db.Exec(schema)
	return err
}

func (s *Store) InitOwner(o OwnerAuth) error {
	if strings.TrimSpace(o.PasswordHash) == "" {
		return fmt.Errorf("password hash must not be empty")
	}
	if strings.TrimSpace(o.TOTPSecret) == "" {
		return fmt.Errorf("totp secret must not be empty")
	}
	if len(o.VaultSalt) == 0 {
		return fmt.Errorf("vault salt must not be empty")
	}
	if strings.TrimSpace(o.OwnerPubKey) == "" {
		return fmt.Errorf("owner public key must not be empty")
	}
	if len(o.JWTSecret) == 0 {
		return fmt.Errorf("jwt secret must not be empty")
	}

	hashes := o.RecoveryHashes
	if hashes == nil {
		hashes = []string{}
	}
	recJSON, err := json.Marshal(hashes)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO owner_auth (id, password_hash, totp_secret, vault_salt, owner_pubkey, recovery_hashes_json, jwt_secret)
		 VALUES (1, ?, ?, ?, ?, ?, ?)`,
		o.PasswordHash, o.TOTPSecret, o.VaultSalt, o.OwnerPubKey, string(recJSON), o.JWTSecret,
	)
	return err
}

func (s *Store) GetOwner() (*OwnerAuth, error) {
	var o OwnerAuth
	var recJSON string
	err := s.db.QueryRow(
		`SELECT password_hash, totp_secret, vault_salt, owner_pubkey, recovery_hashes_json, jwt_secret FROM owner_auth WHERE id = 1`,
	).Scan(&o.PasswordHash, &o.TOTPSecret, &o.VaultSalt, &o.OwnerPubKey, &recJSON, &o.JWTSecret)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(recJSON), &o.RecoveryHashes); err != nil {
		return nil, err
	}
	if o.RecoveryHashes == nil {
		o.RecoveryHashes = []string{}
	}
	return &o, nil
}

func (s *Store) ConsumeRecoveryCode(code string) (bool, error) {
	normalized := strings.ToUpper(strings.TrimSpace(code))
	if normalized == "" {
		return false, nil
	}

	const maxAttempts = 2
	for attempt := 0; attempt < maxAttempts; attempt++ {
		var recJSON string
		err := s.db.QueryRow(`SELECT recovery_hashes_json FROM owner_auth WHERE id = 1`).Scan(&recJSON)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		var hashes []string
		if err := json.Unmarshal([]byte(recJSON), &hashes); err != nil {
			return false, err
		}
		if len(hashes) == 0 {
			return false, nil
		}

		matchedIdx := -1
		for i, h := range hashes {
			ok, verifyErr := crypto.VerifyPassword(normalized, h)
			if verifyErr == nil && ok && matchedIdx == -1 {
				matchedIdx = i
			}
		}
		if matchedIdx == -1 {
			return false, nil
		}

		remaining := make([]string, 0, len(hashes)-1)
		remaining = append(remaining, hashes[:matchedIdx]...)
		remaining = append(remaining, hashes[matchedIdx+1:]...)

		updated, err := json.Marshal(remaining)
		if err != nil {
			return false, err
		}
		res, err := s.db.Exec(
			`UPDATE owner_auth SET recovery_hashes_json = ? WHERE id = 1 AND recovery_hashes_json = ?`,
			string(updated), recJSON,
		)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, err
		}
		if n == 1 {
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) CreateDevice(d ClientDevice) error {
	if strings.TrimSpace(d.ID) == "" {
		return fmt.Errorf("device id must not be empty")
	}
	if strings.TrimSpace(d.RefreshTokenHash) == "" {
		return fmt.Errorf("refresh token hash must not be empty")
	}
	_, err := s.db.Exec(
		`INSERT INTO client_devices (id, label, refresh_token_hash, last_ip, last_ua, created_at, last_used_at, revoked)
		 VALUES (?, ?, ?, ?, ?, ?, ?, 0)`,
		d.ID, d.Label, d.RefreshTokenHash, d.LastIP, d.LastUA, d.CreatedAt, d.LastUsedAt,
	)
	return err
}

func (s *Store) GetDeviceByRefreshHash(hash string) (*ClientDevice, error) {
	if strings.TrimSpace(hash) == "" {
		return nil, nil
	}
	var d ClientDevice
	var revoked int
	err := s.db.QueryRow(
		`SELECT id, label, refresh_token_hash, last_ip, last_ua, created_at, last_used_at, revoked
		 FROM client_devices WHERE refresh_token_hash = ?`, hash,
	).Scan(&d.ID, &d.Label, &d.RefreshTokenHash, &d.LastIP, &d.LastUA, &d.CreatedAt, &d.LastUsedAt, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.Revoked = revoked != 0
	return &d, nil
}

func (s *Store) RotateDeviceRefresh(id, newHash, ip, ua string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("device id must not be empty")
	}
	if strings.TrimSpace(newHash) == "" {
		return fmt.Errorf("new refresh token hash must not be empty")
	}
	res, err := s.db.Exec(
		`UPDATE client_devices SET refresh_token_hash = ?, last_ip = ?, last_ua = ?, last_used_at = ?
		 WHERE id = ? AND revoked = 0`,
		newHash, ip, ua, time.Now().Unix(), id,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("device not found or revoked: %w", ErrNotFound)
	}
	return nil
}

func (s *Store) ListDevices() ([]ClientDevice, error) {
	rows, err := s.db.Query(
		`SELECT id, label, last_ip, last_ua, created_at, last_used_at, revoked
		 FROM client_devices ORDER BY last_used_at DESC, id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ClientDevice, 0)
	for rows.Next() {
		var d ClientDevice
		var revoked int
		if err := rows.Scan(&d.ID, &d.Label, &d.LastIP, &d.LastUA, &d.CreatedAt, &d.LastUsedAt, &revoked); err != nil {
			return nil, err
		}
		d.Revoked = revoked != 0
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) IsDeviceActive(id string) (bool, error) {
	if strings.TrimSpace(id) == "" {
		return false, nil
	}
	var revoked int
	err := s.db.QueryRow(`SELECT revoked FROM client_devices WHERE id = ?`, id).Scan(&revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return revoked == 0, nil
}

func (s *Store) RevokeDevice(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("device id must not be empty")
	}
	res, err := s.db.Exec(`UPDATE client_devices SET revoked = 1 WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("device not found: %w", ErrNotFound)
	}
	return nil
}

func (s *Store) RevokeAllDevices() error {
	_, err := s.db.Exec(`UPDATE client_devices SET revoked = 1 WHERE revoked = 0`)
	return err
}

func (s *Store) CreatePairingToken(tokenHash string, expiresAt int64) error {
	if strings.TrimSpace(tokenHash) == "" {
		return fmt.Errorf("pairing token hash must not be empty")
	}
	_, err := s.db.Exec(
		`INSERT INTO pairing_tokens (token_hash, expires_at, used) VALUES (?, ?, 0)`,
		tokenHash, expiresAt,
	)
	return err
}

func (s *Store) ConsumePairingToken(tokenHash string, now int64) (bool, error) {
	if strings.TrimSpace(tokenHash) == "" {
		return false, nil
	}
	res, err := s.db.Exec(
		`UPDATE pairing_tokens SET used = 1 WHERE token_hash = ? AND used = 0 AND expires_at >= ?`,
		tokenHash, now,
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

func (s *Store) RegisterMachine(m MachineRecord) error {
	if strings.TrimSpace(m.ID) == "" {
		return fmt.Errorf("machine id must not be empty")
	}
	if strings.TrimSpace(m.Name) == "" {
		return fmt.Errorf("machine name must not be empty")
	}
	if strings.TrimSpace(m.PubKey) == "" {
		return fmt.Errorf("machine public key must not be empty")
	}
	_, err := s.db.Exec(
		`INSERT INTO machines (id, name, os, pubkey, last_seen_at, revoked) VALUES (?, ?, ?, ?, ?, 0)`,
		m.ID, m.Name, m.OS, m.PubKey, m.LastSeenAt,
	)
	return err
}

func (s *Store) GetMachine(id string) (*MachineRecord, error) {
	if strings.TrimSpace(id) == "" {
		return nil, nil
	}
	var m MachineRecord
	var revoked int
	err := s.db.QueryRow(
		`SELECT id, name, os, pubkey, last_seen_at, revoked FROM machines WHERE id = ?`, id,
	).Scan(&m.ID, &m.Name, &m.OS, &m.PubKey, &m.LastSeenAt, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m.Revoked = revoked != 0
	return &m, nil
}

func (s *Store) ListMachines() ([]MachineRecord, error) {
	rows, err := s.db.Query(
		`SELECT id, name, os, pubkey, last_seen_at, revoked FROM machines WHERE revoked = 0 ORDER BY name ASC, id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]MachineRecord, 0)
	for rows.Next() {
		var m MachineRecord
		var revoked int
		if err := rows.Scan(&m.ID, &m.Name, &m.OS, &m.PubKey, &m.LastSeenAt, &revoked); err != nil {
			return nil, err
		}
		m.Revoked = revoked != 0
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) TouchMachine(id string, ts int64) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("machine id must not be empty")
	}
	res, err := s.db.Exec(`UPDATE machines SET last_seen_at = ? WHERE id = ? AND revoked = 0`, ts, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("machine not found or revoked: %w", ErrNotFound)
	}
	return nil
}

func (s *Store) RevokeMachine(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("machine id must not be empty")
	}
	res, err := s.db.Exec(`UPDATE machines SET revoked = 1 WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("machine not found: %w", ErrNotFound)
	}
	return nil
}

func (s *Store) SaveNotifier(n NotifierRecord) error {
	if strings.TrimSpace(n.ID) == "" {
		return fmt.Errorf("notifier id must not be empty")
	}
	if strings.TrimSpace(n.Kind) == "" {
		return fmt.Errorf("notifier kind must not be empty")
	}
	if strings.TrimSpace(n.Name) == "" {
		return fmt.Errorf("notifier name must not be empty")
	}
	if strings.TrimSpace(n.ConfigJSON) == "" {
		return fmt.Errorf("notifier config must not be empty")
	}
	enabled := 0
	if n.Enabled {
		enabled = 1
	}
	_, err := s.db.Exec(
		`INSERT INTO notifiers (id, kind, name, config_json, enabled) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET kind=excluded.kind, name=excluded.name, config_json=excluded.config_json, enabled=excluded.enabled`,
		n.ID, n.Kind, n.Name, n.ConfigJSON, enabled,
	)
	return err
}

func (s *Store) ListEnabledNotifiers() ([]NotifierRecord, error) {
	rows, err := s.db.Query(
		`SELECT id, kind, name, config_json, enabled FROM notifiers WHERE enabled = 1 ORDER BY id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]NotifierRecord, 0)
	for rows.Next() {
		var n NotifierRecord
		var en int
		if err := rows.Scan(&n.ID, &n.Kind, &n.Name, &n.ConfigJSON, &en); err != nil {
			return nil, err
		}
		n.Enabled = en != 0
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) AppendAudit(actor, event, detail, ip string) error {
	if strings.TrimSpace(actor) == "" {
		return fmt.Errorf("audit actor must not be empty")
	}
	if strings.TrimSpace(event) == "" {
		return fmt.Errorf("audit event must not be empty")
	}
	_, err := s.db.Exec(
		`INSERT INTO audit_logs (actor, event, detail, ip, created_at) VALUES (?, ?, ?, ?, ?)`,
		actor, event, detail, ip, time.Now().Unix(),
	)
	return err
}

// GetHubSetting retrieves a Hub operational setting by key from hub_settings.
// Pure Relay Hub invariant: hub_settings stores ONLY Hub operational configuration
// (e.g. network_accel), NEVER session lists, transcripts, project names, or file contents.
func (s *Store) GetHubSetting(key string) (valueJSON string, updatedAt int64, found bool, err error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return "", 0, false, nil
	}
	err = s.db.QueryRow(
		`SELECT value_json, updated_at FROM hub_settings WHERE key = ?`, k,
	).Scan(&valueJSON, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	return valueJSON, updatedAt, true, nil
}

// SetHubSetting upserts a Hub operational JSON setting in hub_settings.
// Pure Relay Hub invariant: hub_settings stores ONLY Hub operational configuration
// (e.g. network_accel), NEVER session lists, transcripts, project names, or file contents.
func (s *Store) SetHubSetting(key, valueJSON string, updatedAt int64) error {
	k := strings.TrimSpace(key)
	if k == "" {
		return fmt.Errorf("hub setting key must not be empty")
	}
	v := strings.TrimSpace(valueJSON)
	if v == "" || !json.Valid([]byte(v)) {
		return fmt.Errorf("hub setting value must be valid JSON")
	}
	_, err := s.db.Exec(
		`INSERT INTO hub_settings (key, value_json, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		k, v, updatedAt,
	)
	return err
}
