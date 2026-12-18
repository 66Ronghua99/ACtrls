package accounts

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	agyKeychainService         = "gemini"
	agyKeychainUnifiedAccount  = "antigravity-unified"
	agyKeychainLegacyAccount   = "antigravity"
	agyMacOSUnifiedSessionFile = "antigravity-unified-session"

	// errSecItemNotFound exit status returned by macOS /usr/bin/security.
	securityExitItemNotFound = 44
)

var reSafeKeychainIdent = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// SecurityKeychainStore implements KeychainStore using macOS /usr/bin/security.
// Writes are strictly executed via `security -i` over stdin using hex-encoded payloads
// so raw OAuth tokens NEVER appear in process argv (`ps aux`) or logs.
type SecurityKeychainStore struct {
	Binary string // defaults to "/usr/bin/security"
}

func (s *SecurityKeychainStore) binaryPath() string {
	if strings.TrimSpace(s.Binary) != "" {
		return strings.TrimSpace(s.Binary)
	}
	return "/usr/bin/security"
}

func validateKeychainIdent(service, account string) error {
	if !reSafeKeychainIdent.MatchString(service) || !reSafeKeychainIdent.MatchString(account) {
		return fmt.Errorf("%w: invalid keychain service or account identifier", ErrInvalidInput)
	}
	return nil
}

func (s *SecurityKeychainStore) Read(ctx context.Context, service, account string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if err := validateKeychainIdent(service, account); err != nil {
		return nil, false, err
	}
	opCtx, cancel := context.WithTimeout(ctx, DefaultKeychainTimeout)
	defer cancel()

	cmd := newGroupCommand(s.binaryPath(), "find-generic-password", "-s", service, "-a", account, "-w")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return nil, false, fmt.Errorf("start security read: %w", err)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	var waitErr error
	select {
	case waitErr = <-waitDone:
	case <-opCtx.Done():
		killProcessGroup(cmd)
		<-waitDone
		return nil, false, fmt.Errorf("keychain read timed out")
	}

	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == securityExitItemNotFound {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("keychain read failed: %s", RedactSecrets(stderr.String()))
	}

	raw := bytes.TrimRight(stdout.Bytes(), "\r\n")
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, false, nil
	}
	// macOS `security -w` prints hex-encoded bytes when the stored value contains
	// newlines or non-printable characters. Decode if it is valid hex JSON.
	if raw[0] != '{' && len(raw)%2 == 0 {
		if decoded, err := hex.DecodeString(string(raw)); err == nil && len(bytes.TrimSpace(decoded)) > 0 {
			if bytes.TrimSpace(decoded)[0] == '{' {
				return decoded, true, nil
			}
		}
	}
	return raw, true, nil
}

func (s *SecurityKeychainStore) Write(ctx context.Context, service, account string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateKeychainIdent(service, account); err != nil {
		return err
	}
	if len(data) == 0 {
		return fmt.Errorf("%w: empty keychain payload", ErrInvalidInput)
	}
	opCtx, cancel := context.WithTimeout(ctx, DefaultKeychainTimeout)
	defer cancel()

	// Write exclusively through `security -i` stdin so no secret ever enters argv.
	hexPayload := hex.EncodeToString(data)
	stdinCmd := fmt.Sprintf("add-generic-password -U -s %s -a %s -X %s\n", service, account, hexPayload)

	cmd := newGroupCommand(s.binaryPath(), "-i")
	cmd.Stdin = strings.NewReader(stdinCmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start security write: %w", err)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	var waitErr error
	select {
	case waitErr = <-waitDone:
	case <-opCtx.Done():
		killProcessGroup(cmd)
		<-waitDone
		return fmt.Errorf("keychain write timed out")
	}
	if waitErr != nil {
		return fmt.Errorf("keychain write failed: %s", RedactSecrets(stderr.String(), hexPayload, string(data)))
	}
	return nil
}

func (s *SecurityKeychainStore) Delete(ctx context.Context, service, account string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateKeychainIdent(service, account); err != nil {
		return err
	}
	opCtx, cancel := context.WithTimeout(ctx, DefaultKeychainTimeout)
	defer cancel()

	cmd := newGroupCommand(s.binaryPath(), "delete-generic-password", "-s", service, "-a", account)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start security delete: %w", err)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	var waitErr error
	select {
	case waitErr = <-waitDone:
	case <-opCtx.Done():
		killProcessGroup(cmd)
		<-waitDone
		return fmt.Errorf("keychain delete timed out")
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == securityExitItemNotFound {
			return nil
		}
		return fmt.Errorf("keychain delete failed: %s", RedactSecrets(stderr.String()))
	}
	return nil
}

// MacOSKeychainAgyBackend manages Antigravity OAuth credentials stored in Apple Keychain
// (service="gemini", account="antigravity-unified" or "antigravity") paired with
// ~/.gemini/antigravity-unified-session sentinel.
type MacOSKeychainAgyBackend struct {
	homeDir string
	store   KeychainStore
}

// NewMacOSKeychainAgyBackend constructs a MacOSKeychainAgyBackend.
func NewMacOSKeychainAgyBackend(homeDir string, store KeychainStore) *MacOSKeychainAgyBackend {
	if store == nil {
		store = &SecurityKeychainStore{}
	}
	return &MacOSKeychainAgyBackend{
		homeDir: strings.TrimSpace(homeDir),
		store:   store,
	}
}

func (b *MacOSKeychainAgyBackend) BackendName() string     { return BackendMacOSKeychain }
func (b *MacOSKeychainAgyBackend) Supported() bool         { return b.homeDir != "" && b.store != nil }
func (b *MacOSKeychainAgyBackend) SharedActiveStore() bool { return true }

func (b *MacOSKeychainAgyBackend) unifiedSessionPath() string {
	return filepath.Join(b.homeDir, ".gemini", agyMacOSUnifiedSessionFile)
}

func (b *MacOSKeychainAgyBackend) legacyFilePath() string {
	return filepath.Join(b.homeDir, ".gemini", "antigravity-cli", agyLinuxLegacyTokenFile)
}

func (b *MacOSKeychainAgyBackend) ReadActive(ctx context.Context) (*CredentialPayload, error) {
	if !b.Supported() {
		return nil, nil
	}
	if raw, ok, err := b.store.Read(ctx, agyKeychainService, agyKeychainUnifiedAccount); err != nil {
		return nil, err
	} else if ok && len(bytes.TrimSpace(raw)) > 0 {
		return &CredentialPayload{
			Format: StorageFormatUnified,
			Data:   raw,
		}, nil
	}

	if raw, ok, err := b.store.Read(ctx, agyKeychainService, agyKeychainLegacyAccount); err != nil {
		return nil, err
	} else if ok && len(bytes.TrimSpace(raw)) > 0 {
		return &CredentialPayload{
			Format: StorageFormatLegacy,
			Data:   raw,
		}, nil
	}

	// Fallback: check legacy file if Keychain items are absent.
	if raw, err := readBoundedFile(b.legacyFilePath(), maxCredentialFileBytes); err == nil && len(bytes.TrimSpace(raw)) > 0 {
		return &CredentialPayload{
			Format: StorageFormatLegacy,
			Data:   raw,
		}, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return nil, nil
}

func (b *MacOSKeychainAgyBackend) WriteActive(ctx context.Context, payload CredentialPayload) error {
	if !b.Supported() {
		return fmt.Errorf("macOS keychain backend is not configured")
	}
	if len(bytes.TrimSpace(payload.Data)) == 0 {
		return fmt.Errorf("%w: empty antigravity credential payload", ErrInvalidInput)
	}
	format := payload.Format
	if format == "" || format == StorageFormatKeychain {
		format = StorageFormatUnified
	}

	switch format {
	case StorageFormatUnified:
		if err := b.store.Write(ctx, agyKeychainService, agyKeychainUnifiedAccount, payload.Data); err != nil {
			return err
		}
		if err := writeFileAtomic(b.unifiedSessionPath(), nil, 0o600); err != nil {
			return err
		}
		_ = b.store.Delete(ctx, agyKeychainService, agyKeychainLegacyAccount)
		_ = os.Remove(b.legacyFilePath())
		return nil

	case StorageFormatLegacy:
		if err := b.store.Write(ctx, agyKeychainService, agyKeychainLegacyAccount, payload.Data); err != nil {
			return err
		}
		_ = b.store.Delete(ctx, agyKeychainService, agyKeychainUnifiedAccount)
		_ = os.Remove(b.unifiedSessionPath())
		_ = os.Remove(b.legacyFilePath())
		return nil

	default:
		return fmt.Errorf("%w: unsupported antigravity storage format %q", ErrInvalidInput, format)
	}
}

func (b *MacOSKeychainAgyBackend) ClearActive(ctx context.Context) error {
	if !b.Supported() {
		return nil
	}
	var firstErr error
	if err := b.store.Delete(ctx, agyKeychainService, agyKeychainUnifiedAccount); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := b.store.Delete(ctx, agyKeychainService, agyKeychainLegacyAccount); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := os.Remove(b.unifiedSessionPath()); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
		firstErr = err
	}
	if err := os.Remove(b.legacyFilePath()); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// unsupportedAgyBackend is used on OSes other than Linux and macOS.
type unsupportedAgyBackend struct{}

func (unsupportedAgyBackend) BackendName() string     { return BackendUnsupported }
func (unsupportedAgyBackend) Supported() bool         { return false }
func (unsupportedAgyBackend) SharedActiveStore() bool { return false }
func (unsupportedAgyBackend) ReadActive(context.Context) (*CredentialPayload, error) {
	return nil, nil
}
func (unsupportedAgyBackend) WriteActive(context.Context, CredentialPayload) error {
	return fmt.Errorf("%w: antigravity account switching is unsupported on this OS", ErrUnsupportedCLI)
}
func (unsupportedAgyBackend) ClearActive(context.Context) error { return nil }
