package accounts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	agyLinuxUnifiedTokenFile   = "antigravity-oauth-token-unified"
	agyLinuxUnifiedSessionFile = "antigravity-oauth-token-unified-session"
	agyLinuxLegacyTokenFile    = "antigravity-oauth-token"
)

// LinuxFileAgyBackend manages Antigravity OAuth credentials stored in
// ~/.gemini/antigravity-cli/ on headless Linux (supporting both unified and legacy formats).
type LinuxFileAgyBackend struct {
	homeDir string
}

// NewLinuxFileAgyBackend constructs a LinuxFileAgyBackend rooted at homeDir.
func NewLinuxFileAgyBackend(homeDir string) *LinuxFileAgyBackend {
	return &LinuxFileAgyBackend{homeDir: strings.TrimSpace(homeDir)}
}

func (b *LinuxFileAgyBackend) BackendName() string     { return BackendLinuxFile }
func (b *LinuxFileAgyBackend) Supported() bool         { return b.homeDir != "" }
func (b *LinuxFileAgyBackend) SharedActiveStore() bool { return false }

func (b *LinuxFileAgyBackend) tokenDir() string {
	return filepath.Join(b.homeDir, ".gemini", "antigravity-cli")
}

func (b *LinuxFileAgyBackend) unifiedPath() string {
	return filepath.Join(b.tokenDir(), agyLinuxUnifiedTokenFile)
}

func (b *LinuxFileAgyBackend) unifiedSessionPath() string {
	return filepath.Join(b.tokenDir(), agyLinuxUnifiedSessionFile)
}

func (b *LinuxFileAgyBackend) legacyPath() string {
	return filepath.Join(b.tokenDir(), agyLinuxLegacyTokenFile)
}

func (b *LinuxFileAgyBackend) ReadActive(_ context.Context) (*CredentialPayload, error) {
	if b.homeDir == "" {
		return nil, nil
	}
	if raw, err := readBoundedFile(b.unifiedPath(), maxCredentialFileBytes); err == nil && len(bytes.TrimSpace(raw)) > 0 {
		return &CredentialPayload{
			Format: StorageFormatUnified,
			Data:   raw,
		}, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	if raw, err := readBoundedFile(b.legacyPath(), maxCredentialFileBytes); err == nil && len(bytes.TrimSpace(raw)) > 0 {
		return &CredentialPayload{
			Format: StorageFormatLegacy,
			Data:   raw,
		}, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return nil, nil
}

func (b *LinuxFileAgyBackend) WriteActive(_ context.Context, payload CredentialPayload) error {
	if b.homeDir == "" {
		return fmt.Errorf("home directory is not configured")
	}
	if len(bytes.TrimSpace(payload.Data)) == 0 {
		return fmt.Errorf("%w: empty antigravity credential payload", ErrInvalidInput)
	}
	format := payload.Format
	if format == "" {
		format = StorageFormatUnified
	}
	switch format {
	case StorageFormatUnified:
		if err := writeFileAtomic(b.unifiedPath(), payload.Data, 0o600); err != nil {
			return err
		}
		if err := writeFileAtomic(b.unifiedSessionPath(), nil, 0o600); err != nil {
			return err
		}
		if err := os.Remove(b.legacyPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil

	case StorageFormatLegacy:
		if err := writeFileAtomic(b.legacyPath(), payload.Data, 0o600); err != nil {
			return err
		}
		if err := os.Remove(b.unifiedPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Remove(b.unifiedSessionPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil

	default:
		return fmt.Errorf("%w: unsupported antigravity storage format %q", ErrInvalidInput, format)
	}
}

func (b *LinuxFileAgyBackend) ClearActive(_ context.Context) error {
	if b.homeDir == "" {
		return nil
	}
	for _, p := range []string{b.unifiedPath(), b.unifiedSessionPath(), b.legacyPath()} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
