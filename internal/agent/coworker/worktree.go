package coworker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
)

const workroomWorktreesDirName = "workroom-worktrees"

// CreateWorktreeOptions configures creation of an optional Git worktree for a Workroom mount.
type CreateWorktreeOptions struct {
	GlobalDir string
	RoomID    string
	MountID   string
	RepoPath  string
	Branch    string
	BaseRef   string
	Policy    *fspolicy.Policy
}

// WorktreeResult describes a created Workroom Git worktree.
type WorktreeResult struct {
	WorktreePath string
	Branch       string
	BaseRef      string
}

// RemoveWorktreeOptions configures removal of a Workroom Git worktree.
type RemoveWorktreeOptions struct {
	GlobalDir    string
	RoomID       string
	MountID      string
	RepoPath     string
	WorktreePath string
	Force        bool
	Policy       *fspolicy.Policy
}

// WorkroomWorktreesRoot returns `<globalDir>/workroom-worktrees`.
func WorkroomWorktreesRoot(globalDir string) (string, error) {
	dir := strings.TrimSpace(globalDir)
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			dir = filepath.Join(home, ".hydra")
		} else {
			return "", fmt.Errorf("%w: globalDir is required", ErrInvalidInput)
		}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("%w: resolve globalDir: %v", ErrInvalidInput, err)
	}
	return filepath.Join(filepath.Clean(abs), workroomWorktreesDirName), nil
}

// WorkroomWorktreePath computes and validates `<globalDir>/workroom-worktrees/<roomID>/<mountID>`.
func WorkroomWorktreePath(globalDir, roomID, mountID string) (string, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return "", err
	}
	if err := ValidateMountID(mountID); err != nil {
		return "", err
	}
	root, err := WorkroomWorktreesRoot(globalDir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(root, roomID, mountID)
	if err := ensureContainedPath(root, target); err != nil {
		return "", err
	}
	return target, nil
}

// IsGitRepo reports whether dir is a valid Git working tree allowed by policy (when non-nil).
func IsGitRepo(ctx context.Context, dir string, policy *fspolicy.Policy) (bool, error) {
	cleanDir, err := validateRepoPath(dir, policy)
	if err != nil {
		return false, err
	}
	info, err := os.Stat(cleanDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !info.IsDir() {
		return false, nil
	}

	if _, err := os.Lstat(filepath.Join(cleanDir, ".git")); err == nil {
		if policy != nil {
			if err := policy.ValidateGitDir(cleanDir); err != nil {
				return false, fmt.Errorf("%w: %v", ErrInvalidInput, err)
			}
		} else {
			if err := fspolicy.ValidateGitDir(cleanDir, ""); err != nil {
				return false, fmt.Errorf("%w: %v", ErrInvalidInput, err)
			}
		}
	}

	out, err := runSafeGit(ctx, cleanDir, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		return false, nil
	}
	return strings.TrimSpace(out) == "true", nil
}

// CreateWorkroomWorktree creates a Git worktree for a Workroom mount under
// `<GlobalDir>/workroom-worktrees/<room-id>/<mount-id>`.
func CreateWorkroomWorktree(ctx context.Context, opts CreateWorktreeOptions) (WorktreeResult, error) {
	if err := ValidateRoomID(opts.RoomID); err != nil {
		return WorktreeResult{}, err
	}
	if err := ValidateMountID(opts.MountID); err != nil {
		return WorktreeResult{}, err
	}

	repoPath, err := validateRepoPath(opts.RepoPath, opts.Policy)
	if err != nil {
		return WorktreeResult{}, err
	}
	isRepo, err := IsGitRepo(ctx, repoPath, opts.Policy)
	if err != nil {
		return WorktreeResult{}, err
	}
	if !isRepo {
		return WorktreeResult{}, fmt.Errorf("%w: %q is not a git repository", ErrInvalidInput, repoPath)
	}

	branch := strings.TrimSpace(opts.Branch)
	if branch == "" {
		branch = fmt.Sprintf("coworker/%s/%s", opts.RoomID, opts.MountID)
	}
	if err := validateGitRefName(branch); err != nil {
		return WorktreeResult{}, fmt.Errorf("%w: invalid branch %q: %v", ErrInvalidInput, branch, err)
	}

	baseRef := strings.TrimSpace(opts.BaseRef)
	if baseRef == "" {
		baseRef = "HEAD"
	}
	if err := validateGitRefName(baseRef); err != nil {
		return WorktreeResult{}, fmt.Errorf("%w: invalid base_ref %q: %v", ErrInvalidInput, baseRef, err)
	}

	wtPath, err := WorkroomWorktreePath(opts.GlobalDir, opts.RoomID, opts.MountID)
	if err != nil {
		return WorktreeResult{}, err
	}
	if _, err := os.Stat(wtPath); err == nil {
		return WorktreeResult{}, fmt.Errorf("%w: worktree path %q already exists", ErrConflict, wtPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return WorktreeResult{}, err
	}

	if err := os.MkdirAll(filepath.Dir(wtPath), 0o700); err != nil {
		return WorktreeResult{}, fmt.Errorf("create worktree parent dir: %w", err)
	}

	// Check whether branch already exists locally.
	_, refErr := runSafeGit(ctx, repoPath, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if refErr == nil {
		if _, err := runSafeGit(ctx, repoPath, "worktree", "add", wtPath, branch); err != nil {
			return WorktreeResult{}, fmt.Errorf("git worktree add existing branch: %w", err)
		}
	} else {
		if _, err := runSafeGit(ctx, repoPath, "worktree", "add", "-b", branch, wtPath, baseRef); err != nil {
			return WorktreeResult{}, fmt.Errorf("git worktree add new branch: %w", err)
		}
	}

	resolvedWT := wtPath
	if r, err := filepath.EvalSymlinks(wtPath); err == nil {
		resolvedWT = filepath.Clean(r)
	}

	return WorktreeResult{
		WorktreePath: resolvedWT,
		Branch:       branch,
		BaseRef:      baseRef,
	}, nil
}

// RemoveWorkroomWorktree removes a managed Workroom Git worktree strictly contained
// under `<GlobalDir>/workroom-worktrees/`.
func RemoveWorkroomWorktree(ctx context.Context, opts RemoveWorktreeOptions) error {
	wtRoot, err := WorkroomWorktreesRoot(opts.GlobalDir)
	if err != nil {
		return err
	}

	wtPath := strings.TrimSpace(opts.WorktreePath)
	if wtPath == "" {
		wtPath, err = WorkroomWorktreePath(opts.GlobalDir, opts.RoomID, opts.MountID)
		if err != nil {
			return err
		}
	} else {
		if !filepath.IsAbs(wtPath) {
			return fmt.Errorf("%w: worktree_path must be absolute", ErrInvalidInput)
		}
		if err := ensureContainedPath(wtRoot, wtPath); err != nil {
			return err
		}
		// Never allow removing the workroom-worktrees root itself.
		resolvedRoot, _ := resolveExistingPrefix(wtRoot)
		resolvedTarget, _ := resolveExistingPrefix(wtPath)
		if resolvedTarget == resolvedRoot {
			return fmt.Errorf("%w: refusing to remove worktree root", ErrInvalidInput)
		}
	}

	if strings.TrimSpace(opts.RepoPath) != "" {
		repoPath, err := validateRepoPath(opts.RepoPath, opts.Policy)
		if err != nil {
			return err
		}
		args := []string{"worktree", "remove"}
		if opts.Force {
			args = append(args, "--force")
		}
		args = append(args, wtPath)
		if _, err := runSafeGit(ctx, repoPath, args...); err != nil {
			// If directory is already gone, prune stale git worktree metadata.
			if _, statErr := os.Stat(wtPath); errors.Is(statErr, os.ErrNotExist) {
				_, _ = runSafeGit(ctx, repoPath, "worktree", "prune")
			} else {
				return fmt.Errorf("git worktree remove: %w", err)
			}
		}
		_, _ = runSafeGit(ctx, repoPath, "worktree", "prune")
	} else {
		if err := os.RemoveAll(wtPath); err != nil {
			return fmt.Errorf("remove worktree directory: %w", err)
		}
	}

	// Best-effort cleanup of empty parent room directory under workroom-worktrees.
	parentDir := filepath.Dir(wtPath)
	if err := ensureContainedPath(wtRoot, parentDir); err == nil {
		resolvedRoot, _ := resolveExistingPrefix(wtRoot)
		resolvedParent, _ := resolveExistingPrefix(parentDir)
		if resolvedParent != resolvedRoot {
			_ = os.Remove(parentDir)
		}
	}
	return nil
}

func validateRepoPath(raw string, policy *fspolicy.Policy) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: repo path is required", ErrInvalidInput)
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", fmt.Errorf("%w: repo path contains control characters", ErrInvalidInput)
	}
	if !filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("%w: repo path must be absolute", ErrInvalidInput)
	}
	for _, seg := range strings.Split(filepath.ToSlash(trimmed), "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: repo path must not contain traversal segments", ErrInvalidInput)
		}
	}
	clean := filepath.Clean(trimmed)
	if policy != nil {
		if !policy.IsPathAllowed(clean) {
			return "", fmt.Errorf("%w: repo path %q is outside allowed workspace roots", ErrInvalidInput, clean)
		}
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = filepath.Clean(resolved)
		if policy != nil && !policy.IsPathAllowed(clean) {
			return "", fmt.Errorf("%w: resolved repo path %q is outside allowed workspace roots", ErrInvalidInput, clean)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: resolve repo path: %v", ErrInvalidInput, err)
	}
	return clean, nil
}

func validateGitRefName(ref string) error {
	if ref == "" {
		return errors.New("ref must not be empty")
	}
	if strings.HasPrefix(ref, "-") {
		return errors.New("ref must not start with '-'")
	}
	if strings.ContainsAny(ref, " \t\r\n\x00~^:?*[\\") {
		return errors.New("ref contains disallowed characters")
	}
	if strings.Contains(ref, "..") || strings.Contains(ref, "@{") || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".lock") {
		return errors.New("ref contains disallowed sequence")
	}
	return nil
}

func runSafeGit(ctx context.Context, dir string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", dir}, fspolicy.SafeGitArgs(args...)...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Env = fspolicy.SafeGitEnv(nil)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = err.Error()
		}
		return "", fmt.Errorf("%s", errMsg)
	}
	return stdout.String(), nil
}
