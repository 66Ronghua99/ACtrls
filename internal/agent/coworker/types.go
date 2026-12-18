package coworker

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
)

// Domain constants matching the frozen wire contract.
const (
	TrustStatusTrusted   = "trusted"
	TrustStatusUntrusted = "untrusted"
	TrustStatusModified  = "modified"

	PermissionDefault        = "default"
	PermissionWorkspaceWrite = "workspace-write"
	PermissionFullAccess     = "full-access"

	WorkspaceAccessRW = "rw"
	WorkspaceAccessRO = "ro"

	MemberStatusIdle         = "idle"
	MemberStatusRunning      = "running"
	MemberStatusWaitingInput = "waiting_input"
	MemberStatusError        = "error"

	WorkroomStatusActive    = "active"
	WorkroomStatusPaused    = "paused"
	WorkroomStatusCompleted = "completed"
	WorkroomStatusArchived  = "archived"

	PauseReasonNone         = ""
	PauseReasonOwnerPaused  = "owner_paused"
	PauseReasonHardFuse     = "hard_fuse"
	PauseReasonNeedsOwner   = "needs_owner"
	PauseReasonReadOnlyMode = "readonly_mode"

	SenderTypeOwner    = "owner"
	SenderTypeCoworker = "coworker"
	SenderTypeSystem   = "system"

	MessageKindMessage        = "message"
	MessageKindHandoff        = "handoff"
	MessageKindEscalation     = "escalation"
	MessageKindCompletion     = "completion"
	MessageKindContextRefresh = "context_refresh"
	MessageKindSystemNotice   = "system_notice"
	MessageKindFallbackReply  = "fallback_reply"

	DefaultMaxAutonomousTurns = 40
	DefaultSoftEscalateTurns  = 10
	DefaultMessagePageLimit   = 50
	MaxMessagePageLimit       = 200
	MaxSoulPreviewRunes       = 240
)

// Sentinel errors for the coworker subsystem.
var (
	ErrNotFound     = errors.New("coworker: not found")
	ErrInvalidInput = errors.New("coworker: invalid input")
	ErrUntrusted    = errors.New("coworker: untrusted")
	ErrReadOnly     = errors.New("coworker: read-only")
	ErrConflict     = errors.New("coworker: conflict")
)

var (
	coworkerIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)
	roomIDPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// ValidateCoworkerID enforces the strict slug pattern ^[a-z0-9][a-z0-9_-]{0,47}$
// which also precludes path separators, traversal segments (".."), and control chars.
func ValidateCoworkerID(id string) error {
	if !coworkerIDPattern.MatchString(id) {
		return fmt.Errorf("%w: invalid coworker id %q (must match ^[a-z0-9][a-z0-9_-]{0,47}$)", ErrInvalidInput, id)
	}
	return nil
}

// ValidateMountID validates a workroom workspace mount ID slug.
func ValidateMountID(id string) error {
	if !coworkerIDPattern.MatchString(id) {
		return fmt.Errorf("%w: invalid mount id %q (must match ^[a-z0-9][a-z0-9_-]{0,47}$)", ErrInvalidInput, id)
	}
	return nil
}

// ValidateRoomID validates a workroom ID slug.
func ValidateRoomID(id string) error {
	if !roomIDPattern.MatchString(id) {
		return fmt.Errorf("%w: invalid room id %q", ErrInvalidInput, id)
	}
	return nil
}

// NormalizeCLIPermission validates and normalizes a CLI permission mode.
func NormalizeCLIPermission(perm string) (string, error) {
	p := strings.TrimSpace(perm)
	if p == "" {
		return PermissionDefault, nil
	}
	switch p {
	case PermissionDefault, PermissionWorkspaceWrite, PermissionFullAccess:
		return p, nil
	default:
		return "", fmt.Errorf("%w: unsupported cli_permission %q", ErrInvalidInput, perm)
	}
}

// ValidateWorkspaceAccess validates a workspace mount access mode ("rw" or "ro").
func ValidateWorkspaceAccess(access string) error {
	switch access {
	case WorkspaceAccessRW, WorkspaceAccessRO:
		return nil
	default:
		return fmt.Errorf("%w: invalid workspace access %q (want rw or ro)", ErrInvalidInput, access)
	}
}

// ValidateWorkroomStatus validates a workroom lifecycle status.
func ValidateWorkroomStatus(status string) error {
	switch status {
	case WorkroomStatusActive, WorkroomStatusPaused, WorkroomStatusCompleted, WorkroomStatusArchived:
		return nil
	default:
		return fmt.Errorf("%w: invalid workroom status %q", ErrInvalidInput, status)
	}
}

// ValidatePauseReason validates a workroom pause reason.
func ValidatePauseReason(reason string) error {
	switch reason {
	case PauseReasonNone, PauseReasonOwnerPaused, PauseReasonHardFuse, PauseReasonNeedsOwner, PauseReasonReadOnlyMode:
		return nil
	default:
		return fmt.Errorf("%w: invalid pause_reason %q", ErrInvalidInput, reason)
	}
}

// ValidateMemberStatus validates a workroom member runtime status.
func ValidateMemberStatus(status string) error {
	switch status {
	case MemberStatusIdle, MemberStatusRunning, MemberStatusWaitingInput, MemberStatusError:
		return nil
	default:
		return fmt.Errorf("%w: invalid member status %q", ErrInvalidInput, status)
	}
}

// ValidateSenderType validates a workroom message sender_type.
func ValidateSenderType(senderType string) error {
	switch senderType {
	case SenderTypeOwner, SenderTypeCoworker, SenderTypeSystem:
		return nil
	default:
		return fmt.Errorf("%w: invalid sender_type %q", ErrInvalidInput, senderType)
	}
}

// ValidateMessageKind validates a workroom message kind.
func ValidateMessageKind(kind string) error {
	switch kind {
	case MessageKindMessage,
		MessageKindHandoff,
		MessageKindEscalation,
		MessageKindCompletion,
		MessageKindContextRefresh,
		MessageKindSystemNotice,
		MessageKindFallbackReply:
		return nil
	default:
		return fmt.Errorf("%w: invalid message kind %q", ErrInvalidInput, kind)
	}
}

// NormalizeScopeRoot validates and canonicalizes a scope_root path.
// An empty string represents global scope. Non-empty paths must be absolute,
// contain no control characters or ".." traversal components after cleaning,
// and resolve against policy when policy is non-nil.
func NormalizeScopeRoot(scopeRoot string, policy *fspolicy.Policy) (string, error) {
	trimmed := strings.TrimSpace(scopeRoot)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", fmt.Errorf("%w: scope_root contains control characters", ErrInvalidInput)
	}
	if !filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("%w: scope_root must be an absolute path", ErrInvalidInput)
	}
	for _, seg := range strings.Split(filepath.ToSlash(trimmed), "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: scope_root must not contain path traversal segments", ErrInvalidInput)
		}
	}
	clean := filepath.Clean(trimmed)
	if policy != nil {
		if !policy.IsPathAllowed(clean) {
			return "", fmt.Errorf("%w: scope_root %q is outside allowed workspace roots", ErrInvalidInput, clean)
		}
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = filepath.Clean(resolved)
		if policy != nil && !policy.IsPathAllowed(clean) {
			return "", fmt.Errorf("%w: resolved scope_root %q is outside allowed workspace roots", ErrInvalidInput, clean)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: resolve scope_root: %v", ErrInvalidInput, err)
	}
	return clean, nil
}

// ComputeConfigHash returns the deterministic SHA-256 hex digest over canonical
// coworker.yaml and SOUL.md bytes with explicit length-prefixed framing.
func ComputeConfigHash(yamlBytes, soulBytes []byte) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "coworker.yaml:%d\n", len(yamlBytes))
	_, _ = h.Write(yamlBytes)
	_, _ = fmt.Fprintf(h, "\nSOUL.md:%d\n", len(soulBytes))
	_, _ = h.Write(soulBytes)
	return hex.EncodeToString(h.Sum(nil))
}

// SoulPreview extracts a single-line bounded preview from SOUL.md content.
func SoulPreview(soulMD string) string {
	lines := strings.Split(strings.ReplaceAll(soulMD, "\r\n", "\n"), "\n")
	parts := make([]string, 0, 4)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		trimmed = strings.TrimLeft(trimmed, "# ")
		trimmed = strings.TrimSpace(trimmed)
		if trimmed == "" {
			continue
		}
		parts = append(parts, trimmed)
		if len(strings.Join(parts, " ")) >= MaxSoulPreviewRunes {
			break
		}
	}
	joined := strings.Join(parts, " ")
	runes := []rune(joined)
	if len(runes) > MaxSoulPreviewRunes {
		return strings.TrimSpace(string(runes[:MaxSoulPreviewRunes])) + "..."
	}
	return joined
}
