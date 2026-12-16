package taskhub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

var safeRefRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// ErrBranchCheckedOut indicates that a target Git branch is already checked out in another worktree.
type ErrBranchCheckedOut struct {
	Branch string
	Path   string
}

func (e *ErrBranchCheckedOut) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("branch %q is already checked out at %q", e.Branch, e.Path)
	}
	return fmt.Sprintf("branch %q is already checked out in another worktree", e.Branch)
}

type WorktreeManager struct {
	baseDir     string
	pathAllowed func(string) bool
	mu          sync.Mutex
	repoMu      map[string]*sync.Mutex
}

func NewWorktreeManager(baseDir string, pathAllowed func(string) bool) *WorktreeManager {
	resolvedBase := filepath.Clean(baseDir)
	if abs, err := filepath.Abs(resolvedBase); err == nil {
		resolvedBase = abs
	}
	if eval, err := filepath.EvalSymlinks(resolvedBase); err == nil {
		resolvedBase = filepath.Clean(eval)
	}
	return &WorktreeManager{
		baseDir:     resolvedBase,
		pathAllowed: pathAllowed,
	}
}

func (w *WorktreeManager) BaseDir() string {
	return w.baseDir
}

func (w *WorktreeManager) isPathAllowed(target string) bool {
	if w.pathAllowed == nil {
		// Fail closed when no allowlist predicate is configured.
		return false
	}
	return w.pathAllowed(target)
}

func isSubPath(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func sanitizeSlug(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "item"
	}
	return out
}

func isTwoSegmentSubPath(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	segs := strings.Split(rel, string(filepath.Separator))
	return len(segs) == 2 && segs[0] != "" && segs[1] != "" && segs[0] != "." && segs[0] != ".." && segs[1] != "." && segs[1] != ".."
}

func validateGitRef(ref string) error {
	if ref == "" ||
		strings.HasPrefix(ref, "-") ||
		strings.HasPrefix(ref, "/") ||
		strings.HasSuffix(ref, "/") ||
		strings.HasSuffix(ref, ".") ||
		strings.Contains(ref, "..") ||
		strings.Contains(ref, "//") ||
		!safeRefRe.MatchString(ref) {
		return fmt.Errorf("invalid git ref %q", ref)
	}
	for _, seg := range strings.Split(ref, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") || strings.HasSuffix(seg, ".lock") {
			return fmt.Errorf("invalid git ref %q", ref)
		}
	}
	return nil
}

func parseCheckedOutBranchWorktree(porcelainOutput, targetBranch string) (string, bool) {
	wantRef := "refs/heads/" + targetBranch
	var currentPath string
	for _, rawLine := range strings.Split(porcelainOutput, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if line == "" {
			currentPath = ""
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			currentPath = strings.TrimPrefix(line, "worktree ")
			continue
		}
		if strings.HasPrefix(line, "branch ") && strings.TrimPrefix(line, "branch ") == wantRef {
			return currentPath, true
		}
	}
	return "", false
}

func findCheckedOutBranchWorktree(ctx context.Context, resolvedRepo, targetBranch string) (string, bool, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", resolvedRepo, "worktree", "list", "--porcelain")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", false, fmt.Errorf("git worktree list failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	path, ok := parseCheckedOutBranchWorktree(stdout.String(), targetBranch)
	return path, ok, nil
}

// Provision creates an isolated Git worktree and dedicated task branch under baseDir.
func (w *WorktreeManager) Provision(
	ctx context.Context,
	repoRoot string,
	botID string,
	taskID string,
	baseBranch string,
	sharedPaths []string,
	opts ...WorktreeOption,
) (string, string, error) {
	resolvedRepo, err := filepath.EvalSymlinks(repoRoot)
	if err != nil {
		return "", "", fmt.Errorf("resolve repo root: %w", err)
	}
	resolvedRepo = filepath.Clean(resolvedRepo)
	if !w.isPathAllowed(resolvedRepo) {
		return "", "", fmt.Errorf("repo root %q outside allowed_roots", resolvedRepo)
	}

	unlock := w.lockRepo(resolvedRepo)
	defer unlock()

	var options worktreeOptions
	for _, opt := range opts {
		opt(&options)
	}

	if err := os.MkdirAll(w.baseDir, 0o700); err != nil {
		return "", "", fmt.Errorf("mkdir worktree base: %w", err)
	}
	resolvedBase := w.baseDir
	if eval, err := filepath.EvalSymlinks(w.baseDir); err == nil {
		resolvedBase = filepath.Clean(eval)
	}

	res, err := w.resolveStartRef(ctx, resolvedRepo, baseBranch, options)
	if err != nil {
		return "", "", err
	}

	repoSum := sha256.Sum256([]byte(resolvedRepo))
	repoKey := hex.EncodeToString(repoSum[:6])
	wtDir := filepath.Join(resolvedBase, repoKey, sanitizeSlug(taskID))
	if !isSubPath(wtDir, resolvedBase) {
		return "", "", fmt.Errorf("worktree path escapes base dir")
	}
	if _, err := os.Lstat(wtDir); err == nil {
		return "", "", fmt.Errorf("worktree path %q already exists", wtDir)
	}
	repoDir := filepath.Dir(wtDir)
	if info, err := os.Lstat(repoDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", "", fmt.Errorf("worktree parent %q must be a real directory", repoDir)
		}
	} else if !os.IsNotExist(err) {
		return "", "", fmt.Errorf("stat worktree parent: %w", err)
	}
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		return "", "", err
	}

	branchName := fmt.Sprintf("hydra/%s/%s", sanitizeSlug(botID), sanitizeSlug(taskID))
	if err := validateGitRef(branchName); err != nil {
		return "", "", err
	}

	cmd := exec.CommandContext(ctx, "git", "-C", resolvedRepo, "worktree", "add", "--no-track", "-b", branchName, wtDir, res.Ref)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("git worktree add failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	if err := w.linkSharedPaths(ctx, resolvedRepo, wtDir, sharedPaths); err != nil {
		return "", "", err
	}
	options.recordBase(&ResolvedBase{Ref: res.DisplayRef, Commit: res.Commit})
	return wtDir, branchName, nil
}

// ProvisionDetached creates a managed detached-HEAD worktree at targetRef under baseDir.
// Used as a safe fallback for inherit_worktree when the parent branch may already be checked out elsewhere.
func (w *WorktreeManager) ProvisionDetached(
	ctx context.Context,
	repoRoot string,
	taskID string,
	targetRef string,
	sharedPaths []string,
	opts ...WorktreeOption,
) (string, error) {
	resolvedRepo, err := filepath.EvalSymlinks(repoRoot)
	if err != nil {
		return "", fmt.Errorf("resolve repo root: %w", err)
	}
	resolvedRepo = filepath.Clean(resolvedRepo)
	if !w.isPathAllowed(resolvedRepo) {
		return "", fmt.Errorf("repo root %q outside allowed_roots", resolvedRepo)
	}

	unlock := w.lockRepo(resolvedRepo)
	defer unlock()

	var options worktreeOptions
	for _, opt := range opts {
		opt(&options)
	}

	if err := os.MkdirAll(w.baseDir, 0o700); err != nil {
		return "", fmt.Errorf("mkdir worktree base: %w", err)
	}
	resolvedBase := w.baseDir
	if eval, err := filepath.EvalSymlinks(w.baseDir); err == nil {
		resolvedBase = filepath.Clean(eval)
	}

	res, err := w.resolveStartRef(ctx, resolvedRepo, targetRef, options)
	if err != nil {
		return "", err
	}

	repoSum := sha256.Sum256([]byte(resolvedRepo))
	repoKey := hex.EncodeToString(repoSum[:6])
	wtDir := filepath.Join(resolvedBase, repoKey, sanitizeSlug(taskID))
	if !isSubPath(wtDir, resolvedBase) {
		return "", fmt.Errorf("worktree path escapes base dir")
	}
	if _, err := os.Lstat(wtDir); err == nil {
		return "", fmt.Errorf("worktree path %q already exists", wtDir)
	}
	if err := os.MkdirAll(filepath.Dir(wtDir), 0o700); err != nil {
		return "", err
	}

	cmd := exec.CommandContext(ctx, "git", "-C", resolvedRepo, "worktree", "add", "--detach", wtDir, res.Ref)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("git worktree add --detach failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if err := w.linkSharedPaths(ctx, resolvedRepo, wtDir, sharedPaths); err != nil {
		return "", err
	}
	options.recordBase(&ResolvedBase{Ref: res.DisplayRef, Commit: res.Commit})
	return wtDir, nil
}

// ProvisionBranch checks out an existing targetBranch (or creates it from createFromRef when missing)
// into a managed 2-segment leaf worktree under baseDir. If targetBranch is already checked out in
// any worktree (including repoRoot), it returns *ErrBranchCheckedOut without mutating or stealing it.
func (w *WorktreeManager) ProvisionBranch(
	ctx context.Context,
	repoRoot string,
	slug string,
	targetBranch string,
	createFromRef string,
	sharedPaths []string,
	opts ...WorktreeOption,
) (string, string, error) {
	resolvedRepo, err := filepath.EvalSymlinks(repoRoot)
	if err != nil {
		return "", "", fmt.Errorf("resolve repo root: %w", err)
	}
	resolvedRepo = filepath.Clean(resolvedRepo)
	if !w.isPathAllowed(resolvedRepo) {
		return "", "", fmt.Errorf("repo root %q outside allowed_roots", resolvedRepo)
	}

	unlock := w.lockRepo(resolvedRepo)
	defer unlock()

	var options worktreeOptions
	for _, opt := range opts {
		opt(&options)
	}

	if err := validateGitRef(targetBranch); err != nil {
		return "", "", err
	}
	createFromRef = strings.TrimSpace(createFromRef)
	if createFromRef != "" {
		if err := validateGitRef(createFromRef); err != nil {
			return "", "", err
		}
	}

	if err := os.MkdirAll(w.baseDir, 0o700); err != nil {
		return "", "", fmt.Errorf("mkdir worktree base: %w", err)
	}
	resolvedBase := w.baseDir
	if eval, err := filepath.EvalSymlinks(w.baseDir); err == nil {
		resolvedBase = filepath.Clean(eval)
	}

	repoSum := sha256.Sum256([]byte(resolvedRepo))
	repoKey := hex.EncodeToString(repoSum[:6])
	wtDir := filepath.Join(resolvedBase, repoKey, sanitizeSlug(slug))
	if !isTwoSegmentSubPath(wtDir, resolvedBase) {
		return "", "", fmt.Errorf("worktree path escapes base dir")
	}
	if _, err := os.Lstat(wtDir); err == nil {
		return "", "", fmt.Errorf("worktree path %q already exists", wtDir)
	}

	if checkedOutPath, checkedOut, err := findCheckedOutBranchWorktree(ctx, resolvedRepo, targetBranch); err != nil {
		return "", "", err
	} else if checkedOut {
		return "", "", &ErrBranchCheckedOut{Branch: targetBranch, Path: checkedOutPath}
	}

	localBranchRef := "refs/heads/" + targetBranch
	branchExists := false
	showRefOut, showRefErr := runGitLocal(ctx, resolvedRepo, "show-ref", "--verify", "--quiet", localBranchRef)
	if showRefErr == nil {
		branchExists = true
	} else if gitExitCode(showRefErr) != 1 {
		return "", "", fmt.Errorf("git show-ref failed: %w (%s)", showRefErr, strings.TrimSpace(showRefOut))
	}

	plan, err := w.planBranchWorktree(ctx, resolvedRepo, targetBranch, createFromRef, branchExists, options)
	if err != nil {
		return "", "", err
	}

	repoDir := filepath.Dir(wtDir)
	if info, err := os.Lstat(repoDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", "", fmt.Errorf("worktree parent %q must be a real directory", repoDir)
		}
	} else if !os.IsNotExist(err) {
		return "", "", fmt.Errorf("stat worktree parent: %w", err)
	}
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		return "", "", err
	}

	var (
		addCmd *exec.Cmd
		base   ResolvedBase
	)
	switch plan.Mode {
	case branchPlanExistingLocal:
		addCmd = exec.CommandContext(ctx, "git", "-C", resolvedRepo, "worktree", "add", wtDir, targetBranch)
		base.Ref = targetBranch
	case branchPlanTrackRemote:
		addCmd = exec.CommandContext(ctx, "git", "-C", resolvedRepo, "worktree", "add", "-b", targetBranch, "--track", wtDir, plan.Tracking)
		base.Ref = options.remoteName() + "/" + targetBranch
	case branchPlanCreateFrom:
		addCmd = exec.CommandContext(ctx, "git", "-C", resolvedRepo, "worktree", "add", "--no-track", "-b", targetBranch, wtDir, plan.CreateFrom.Ref)
		base.Ref = plan.CreateFrom.DisplayRef
		base.Commit = plan.CreateFrom.Commit
	}
	if out, err := addCmd.CombinedOutput(); err != nil {
		if checkedOutPath, checkedOut, listErr := findCheckedOutBranchWorktree(ctx, resolvedRepo, targetBranch); listErr == nil && checkedOut {
			return "", "", &ErrBranchCheckedOut{Branch: targetBranch, Path: checkedOutPath}
		}
		return "", "", fmt.Errorf("git worktree add failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	if err := w.linkSharedPaths(ctx, resolvedRepo, wtDir, sharedPaths); err != nil {
		return "", "", err
	}
	if base.Commit == "" {
		base.Commit, _ = revParseCommit(ctx, resolvedRepo, localBranchRef)
	}
	options.recordBase(&base)
	return wtDir, targetBranch, nil
}

// IsWorktreeClean reports whether wtDir has no uncommitted changes or untracked files.
func (w *WorktreeManager) IsWorktreeClean(ctx context.Context, wtDir string) (bool, error) {
	if strings.TrimSpace(wtDir) == "" {
		return false, fmt.Errorf("worktree path is required")
	}
	resolvedWT, err := filepath.EvalSymlinks(wtDir)
	if err != nil {
		return false, fmt.Errorf("resolve worktree path: %w", err)
	}
	resolvedWT = filepath.Clean(resolvedWT)

	resolvedBase := w.baseDir
	if eval, err := filepath.EvalSymlinks(w.baseDir); err == nil {
		resolvedBase = filepath.Clean(eval)
	}
	if !isSubPath(resolvedWT, resolvedBase) && !w.isPathAllowed(resolvedWT) {
		return false, fmt.Errorf("worktree path %q outside managed worktrees and allowed_roots", resolvedWT)
	}

	cmd := exec.CommandContext(ctx, "git", "-C", resolvedWT, "status", "--porcelain", "--untracked-files=all")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return false, fmt.Errorf("git status failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()) == "", nil
}

func (w *WorktreeManager) linkSharedPaths(ctx context.Context, resolvedRepo, wtDir string, sharedPaths []string) error {
	// Safely symlink shared dependency directories inside the repo.
	for _, rel := range sharedPaths {
		rel = strings.TrimSpace(rel)
		if rel == "" {
			continue
		}
		cleanRel := filepath.Clean(rel)
		if filepath.IsAbs(cleanRel) || cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
			_ = w.Cleanup(ctx, resolvedRepo, wtDir)
			return fmt.Errorf("shared_path %q must be relative inside repo", rel)
		}
		src := filepath.Join(resolvedRepo, cleanRel)
		if _, err := os.Lstat(src); os.IsNotExist(err) {
			continue
		}
		evalSrc, err := filepath.EvalSymlinks(src)
		if err != nil {
			_ = w.Cleanup(ctx, resolvedRepo, wtDir)
			return fmt.Errorf("resolve shared_path %q: %w", rel, err)
		}
		evalSrc = filepath.Clean(evalSrc)
		if !isSubPath(evalSrc, resolvedRepo) {
			_ = w.Cleanup(ctx, resolvedRepo, wtDir)
			return fmt.Errorf("shared_path %q resolves outside repo root", rel)
		}

		// Verify no parent component inside wtDir is a symlink pointing outside the worktree.
		parts := strings.Split(cleanRel, string(filepath.Separator))
		cur := wtDir
		for i := 0; i < len(parts)-1; i++ {
			cur = filepath.Join(cur, parts[i])
			if info, err := os.Lstat(cur); err == nil {
				if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
					_ = w.Cleanup(ctx, resolvedRepo, wtDir)
					return fmt.Errorf("shared_path target parent %q is a symlink or non-directory inside worktree", cur)
				}
			} else if os.IsNotExist(err) {
				if err := os.Mkdir(cur, 0o700); err != nil {
					_ = w.Cleanup(ctx, resolvedRepo, wtDir)
					return err
				}
			} else {
				_ = w.Cleanup(ctx, resolvedRepo, wtDir)
				return err
			}
		}

		dst := filepath.Join(wtDir, cleanRel)
		if !isSubPath(dst, wtDir) {
			_ = w.Cleanup(ctx, resolvedRepo, wtDir)
			return fmt.Errorf("shared_path target %q escapes worktree", rel)
		}
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		if err := os.Symlink(evalSrc, dst); err != nil {
			_ = w.Cleanup(ctx, resolvedRepo, wtDir)
			return fmt.Errorf("symlink shared_path %q: %w", rel, err)
		}
	}
	return nil
}

// Cleanup removes a single managed leaf worktree strictly 2 segments under baseDir (<repoKey>/<slug>)
// and prunes Git metadata.
func (w *WorktreeManager) Cleanup(ctx context.Context, repoRoot, worktreePath string) error {
	if strings.TrimSpace(worktreePath) == "" {
		return fmt.Errorf("worktree path is required")
	}
	resolvedBase := w.baseDir
	if eval, err := filepath.EvalSymlinks(w.baseDir); err == nil {
		resolvedBase = filepath.Clean(eval)
	}
	absWT, err := filepath.Abs(worktreePath)
	if err != nil {
		return err
	}
	cleanWT := filepath.Clean(absWT)
	if eval, err := filepath.EvalSymlinks(cleanWT); err == nil {
		cleanWT = filepath.Clean(eval)
	}
	rel, err := filepath.Rel(resolvedBase, cleanWT)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing to remove unmanaged path %q outside %q", cleanWT, resolvedBase)
	}
	// Require exact 2-level leaf path (<repoKey>/<taskSlug>) so callers cannot delete an entire repoKey parent directory.
	segs := strings.Split(rel, string(filepath.Separator))
	if len(segs) != 2 || segs[0] == "" || segs[1] == "" {
		return fmt.Errorf("refusing to remove non-leaf worktree path %q", cleanWT)
	}

	if strings.TrimSpace(repoRoot) != "" {
		if resolvedRepo, err := filepath.EvalSymlinks(repoRoot); err == nil && w.isPathAllowed(resolvedRepo) {
			_ = exec.CommandContext(ctx, "git", "-C", resolvedRepo, "worktree", "remove", "--force", cleanWT).Run()
			_ = exec.CommandContext(ctx, "git", "-C", resolvedRepo, "worktree", "prune").Run()
		}
	}
	if err := os.RemoveAll(cleanWT); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove worktree dir: %w", err)
	}
	return nil
}
