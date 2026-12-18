package accounts

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var reValidAccountID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// Vault manages encrypted-at-rest-by-OS-permissions (0700/0600) local CLI account storage
// under <configDir>/accounts/.
type Vault struct {
	root string
}

// NewVault creates a Vault rooted at root (e.g. ~/.hydra/accounts).
func NewVault(root string) *Vault {
	return &Vault{root: filepath.Clean(strings.TrimSpace(root))}
}

// Root returns the vault root directory.
func (v *Vault) Root() string {
	return v.root
}

// ValidateCLI checks that cli is one of the supported CLIs ("codex" or "agy").
func ValidateCLI(cli string) error {
	switch cli {
	case CLICodex, CLIAgy:
		return nil
	default:
		return fmt.Errorf("%w: %s", ErrUnsupportedCLI, cli)
	}
}

// ValidateAccountID checks that id is a safe filesystem identifier.
func ValidateAccountID(id string) error {
	if !reValidAccountID.MatchString(id) || strings.Contains(id, "..") {
		return fmt.Errorf("%w: invalid account_id", ErrInvalidInput)
	}
	return nil
}

// ValidateLabel validates a user-supplied account label.
func ValidateLabel(label string) (string, error) {
	trimmed := strings.TrimSpace(label)
	if trimmed == "" {
		return "", fmt.Errorf("%w: label must not be empty", ErrInvalidInput)
	}
	if len(trimmed) > 128 || strings.ContainsAny(trimmed, "\r\n\x00") {
		return "", fmt.Errorf("%w: label is too long or contains control characters", ErrInvalidInput)
	}
	return trimmed, nil
}

// GenerateAccountID returns a random, filesystem-safe account ID.
func GenerateAccountID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("acc-%d", time.Now().UnixNano())
	}
	return "acc-" + hex.EncodeToString(buf[:])
}

// ComputeFingerprint returns a SHA-256 hex digest of normalized credential bytes.
func ComputeFingerprint(data []byte) string {
	trimmed := bytes.TrimSpace(data)
	sum := sha256.Sum256(trimmed)
	return hex.EncodeToString(sum[:])
}

func (v *Vault) cliDir(cli string) string {
	return filepath.Join(v.root, cli)
}

func (v *Vault) statePath(cli string) string {
	return filepath.Join(v.cliDir(cli), "state.json")
}

func (v *Vault) accountDir(cli, accountID string) string {
	return filepath.Join(v.cliDir(cli), accountID)
}

func (v *Vault) metaPath(cli, accountID string) string {
	return filepath.Join(v.accountDir(cli, accountID), "meta.json")
}

func (v *Vault) credPath(cli, accountID string) string {
	return filepath.Join(v.accountDir(cli, accountID), "credential.dat")
}

func ensureSecureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	clean := filepath.Clean(dir)
	if clean != "/" && clean != "." && clean != filepath.Clean(os.TempDir()) {
		if err := os.Chmod(clean, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := ensureSecureDir(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if len(data) > 0 {
		if _, err := tmp.Write(data); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("expected file, found directory: %s", filepath.Base(path))
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("file exceeds size cap (%d bytes)", maxBytes)
	}
	return os.ReadFile(path)
}

// LoadState reads <vault>/<cli>/state.json. Returns empty state if not yet created.
func (v *Vault) LoadState(cli string) (CLIState, error) {
	if err := ValidateCLI(cli); err != nil {
		return CLIState{}, err
	}
	raw, err := readBoundedFile(v.statePath(cli), maxConfigFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return CLIState{}, nil
		}
		return CLIState{}, err
	}
	var st CLIState
	if err := json.Unmarshal(raw, &st); err != nil {
		return CLIState{}, fmt.Errorf("decode cli state: %w", err)
	}
	return st, nil
}

// SaveState atomically persists <vault>/<cli>/state.json with 0600 permissions.
func (v *Vault) SaveState(cli string, st CLIState) error {
	if err := ValidateCLI(cli); err != nil {
		return err
	}
	if err := ensureSecureDir(v.root); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(v.statePath(cli), append(raw, '\n'), 0o600)
}

// ListAccounts returns all stored AccountMetadata entries for cli, sorted deterministically.
func (v *Vault) ListAccounts(cli string) ([]AccountMetadata, error) {
	if err := ValidateCLI(cli); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(v.cliDir(cli))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]AccountMetadata, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		id := entry.Name()
		if ValidateAccountID(id) != nil {
			continue
		}
		meta, err := v.LoadMetadata(cli, id)
		if err != nil {
			continue
		}
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].AccountID < out[j].AccountID
	})
	return out, nil
}

// LoadMetadata reads meta.json for a specific account.
func (v *Vault) LoadMetadata(cli, accountID string) (AccountMetadata, error) {
	if err := ValidateCLI(cli); err != nil {
		return AccountMetadata{}, err
	}
	if err := ValidateAccountID(accountID); err != nil {
		return AccountMetadata{}, err
	}
	raw, err := readBoundedFile(v.metaPath(cli, accountID), maxConfigFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return AccountMetadata{}, fmt.Errorf("%w: account %s", ErrNotFound, accountID)
		}
		return AccountMetadata{}, err
	}
	var meta AccountMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return AccountMetadata{}, fmt.Errorf("decode account metadata: %w", err)
	}
	meta.CLI = cli
	meta.AccountID = accountID
	return meta, nil
}

// LoadAccount reads both metadata and raw credential payload for an account.
func (v *Vault) LoadAccount(cli, accountID string) (AccountMetadata, *CredentialPayload, error) {
	meta, err := v.LoadMetadata(cli, accountID)
	if err != nil {
		return AccountMetadata{}, nil, err
	}
	credBytes, err := readBoundedFile(v.credPath(cli, accountID), maxCredentialFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return meta, nil, fmt.Errorf("%w: credential missing for account %s", ErrNotFound, accountID)
		}
		return meta, nil, err
	}
	return meta, &CredentialPayload{
		Format: meta.StorageFormat,
		Data:   credBytes,
	}, nil
}

// SaveAccount atomically writes an account's credential (if non-nil) and metadata with 0700/0600 permissions.
func (v *Vault) SaveAccount(cli string, meta AccountMetadata, payload *CredentialPayload) error {
	if err := ValidateCLI(cli); err != nil {
		return err
	}
	if err := ValidateAccountID(meta.AccountID); err != nil {
		return err
	}
	if err := ensureSecureDir(v.root); err != nil {
		return err
	}
	if err := ensureSecureDir(v.cliDir(cli)); err != nil {
		return err
	}
	if err := ensureSecureDir(v.accountDir(cli, meta.AccountID)); err != nil {
		return err
	}
	meta.CLI = cli
	if payload != nil {
		if payload.Format != "" {
			meta.StorageFormat = payload.Format
		}
		meta.Fingerprint = ComputeFingerprint(payload.Data)
		if err := writeFileAtomic(v.credPath(cli, meta.AccountID), payload.Data, 0o600); err != nil {
			return err
		}
	}
	rawMeta, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(v.metaPath(cli, meta.AccountID), append(rawMeta, '\n'), 0o600)
}

// DeleteAccount removes an account directory from the vault.
func (v *Vault) DeleteAccount(cli, accountID string) error {
	if err := ValidateCLI(cli); err != nil {
		return err
	}
	if err := ValidateAccountID(accountID); err != nil {
		return err
	}
	if _, err := os.Stat(v.accountDir(cli, accountID)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: account %s", ErrNotFound, accountID)
		}
		return err
	}
	return os.RemoveAll(v.accountDir(cli, accountID))
}

// SyncActiveToVault discovers the currently active CLI credential, performs ActiveBackfill
// (saving any rotated refresh tokens back into the vault), and auto-imports untracked active accounts.
func (v *Vault) SyncActiveToVault(ctx context.Context, driver CLIDriver, defaultKeepAlive bool, now time.Time) (CLIState, error) {
	cli := driver.CLI()
	state, err := v.LoadState(cli)
	if err != nil {
		return CLIState{}, err
	}
	if !driver.Supported() {
		return state, nil
	}
	active, err := driver.ReadActive(ctx)
	if err != nil || active == nil || len(bytes.TrimSpace(active.Data)) == 0 {
		// If active credential disappeared, keep vault intact and return current state.
		return state, nil
	}

	fp := ComputeFingerprint(active.Data)
	extracted := driver.ExtractMetadata(*active)
	accounts, err := v.ListAccounts(cli)
	if err != nil {
		return state, err
	}

	byID := make(map[string]AccountMetadata, len(accounts))
	for _, a := range accounts {
		byID[a.AccountID] = a
	}

	var matched *AccountMetadata
	// 1. Exact fingerprint match (prefer ActiveAccountID, then search all vault accounts).
	if state.ActiveAccountID != "" {
		if cur, ok := byID[state.ActiveAccountID]; ok && cur.Fingerprint == fp {
			cp := cur
			matched = &cp
		}
	}
	if matched == nil {
		for _, a := range accounts {
			if a.Fingerprint == fp {
				cp := a
				matched = &cp
				break
			}
		}
	}

	// 2. Exact email match when extracted email is present (prefer ActiveAccountID, then all accounts).
	if matched == nil && extracted.Email != "" {
		if state.ActiveAccountID != "" {
			if cur, ok := byID[state.ActiveAccountID]; ok && cur.Email != "" && strings.EqualFold(cur.Email, extracted.Email) {
				cp := cur
				matched = &cp
			}
		}
	}
	if matched == nil && extracted.Email != "" {
		for _, a := range accounts {
			if a.Email != "" && strings.EqualFold(a.Email, extracted.Email) {
				cp := a
				matched = &cp
				break
			}
		}
	}

	// 3. Fallback to ActiveAccountID only when no vault account matched by fingerprint/email
	// and there is no email conflict (to backfill token rotation for email-less accounts).
	if matched == nil && state.ActiveAccountID != "" {
		if cur, ok := byID[state.ActiveAccountID]; ok {
			noEmailConflict := extracted.Email == "" || cur.Email == ""
			if noEmailConflict {
				cp := cur
				matched = &cp
			}
		}
	}

	nowUnix := now.Unix()
	if matched != nil {
		changed := matched.Fingerprint != fp || matched.StorageFormat != active.Format
		if extracted.Email != "" && matched.Email != extracted.Email {
			matched.Email = extracted.Email
			changed = true
		}
		if extracted.Tier != "" && matched.Tier != extracted.Tier {
			matched.Tier = extracted.Tier
			changed = true
		}
		if extracted.AuthMethod != "" && matched.AuthMethod != extracted.AuthMethod {
			matched.AuthMethod = extracted.AuthMethod
			changed = true
		}
		if extracted.ExpiresAt > 0 && matched.ExpiresAt != extracted.ExpiresAt {
			matched.ExpiresAt = extracted.ExpiresAt
			changed = true
		}
		if matched.Status == "" || matched.Status == StatusUnknown {
			if extracted.Status != "" {
				matched.Status = extracted.Status
				changed = true
			}
		}
		if changed {
			matched.UpdatedAt = nowUnix
			if err := v.SaveAccount(cli, *matched, active); err != nil {
				return state, err
			}
		}
		if state.ActiveAccountID != matched.AccountID {
			state.ActiveAccountID = matched.AccountID
			state.UpdatedAt = nowUnix
			if err := v.SaveState(cli, state); err != nil {
				return state, err
			}
		}
		return state, nil
	}

	// 3. Auto-import untracked active account.
	label := deriveDefaultLabel(cli, extracted.Email, len(accounts))
	status := extracted.Status
	if status == "" {
		status = StatusUnknown
	}
	newMeta := AccountMetadata{
		AccountID:        GenerateAccountID(),
		CLI:              cli,
		Label:            label,
		Email:            extracted.Email,
		Tier:             extracted.Tier,
		AuthMethod:       extracted.AuthMethod,
		StorageFormat:    active.Format,
		KeepAliveEnabled: defaultKeepAlive,
		Status:           status,
		ExpiresAt:        extracted.ExpiresAt,
		CreatedAt:        nowUnix,
		UpdatedAt:        nowUnix,
	}
	if err := v.SaveAccount(cli, newMeta, active); err != nil {
		return state, err
	}
	state.ActiveAccountID = newMeta.AccountID
	state.UpdatedAt = nowUnix
	if err := v.SaveState(cli, state); err != nil {
		return state, err
	}
	return state, nil
}

func deriveDefaultLabel(cli, email string, existingCount int) string {
	if strings.TrimSpace(email) != "" {
		return strings.TrimSpace(email)
	}
	if existingCount == 0 {
		return cli + "-default"
	}
	return fmt.Sprintf("%s-%d", cli, existingCount+1)
}
