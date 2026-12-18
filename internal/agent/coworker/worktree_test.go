package coworker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
)

func initTestGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(fspolicy.SafeGitEnv(nil),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run("init")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# test\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial commit")
}

func TestWorkroomWorktreeCreateAndRemove(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available in PATH")
	}

	tmp := t.TempDir()
	globalDir := filepath.Join(tmp, "hydra-home")
	allowedRoot := filepath.Join(tmp, "projects")
	repoDir := filepath.Join(allowedRoot, "demo-repo")
	nonGitDir := filepath.Join(allowedRoot, "plain-dir")
	outsideDir := filepath.Join(tmp, "outside-repo")

	initTestGitRepo(t, repoDir)
	initTestGitRepo(t, outsideDir)
	if err := os.MkdirAll(nonGitDir, 0o755); err != nil {
		t.Fatalf("mkdir nonGitDir: %v", err)
	}

	policy := fspolicy.New(fspolicy.Options{AllowedRoots: []string{allowedRoot}})
	ctx := context.Background()

	// IsGitRepo checks.
	ok, err := IsGitRepo(ctx, repoDir, policy)
	if err != nil || !ok {
		t.Fatalf("IsGitRepo(repoDir) = (%v, %v), want (true, nil)", ok, err)
	}
	ok, err = IsGitRepo(ctx, nonGitDir, policy)
	if err != nil || ok {
		t.Fatalf("IsGitRepo(nonGitDir) = (%v, %v), want (false, nil)", ok, err)
	}
	if _, err := IsGitRepo(ctx, outsideDir, policy); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for repo outside policy, got %v", err)
	}

	// CreateWorkroomWorktree.
	res, err := CreateWorkroomWorktree(ctx, CreateWorktreeOptions{
		GlobalDir: globalDir,
		RoomID:    "rm-001",
		MountID:   "ws-main",
		RepoPath:  repoDir,
		Policy:    policy,
	})
	if err != nil {
		t.Fatalf("CreateWorkroomWorktree: %v", err)
	}
	if res.Branch != "coworker/rm-001/ws-main" || res.BaseRef != "HEAD" {
		t.Fatalf("unexpected worktree result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(res.WorktreePath, "README.md")); err != nil {
		t.Fatalf("expected README.md in worktree %s: %v", res.WorktreePath, err)
	}

	// Duplicate creation must return ErrConflict.
	if _, err := CreateWorkroomWorktree(ctx, CreateWorktreeOptions{
		GlobalDir: globalDir,
		RoomID:    "rm-001",
		MountID:   "ws-main",
		RepoPath:  repoDir,
		Policy:    policy,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for duplicate worktree, got %v", err)
	}

	// Ref flag injection and path traversal must be rejected.
	if _, err := CreateWorkroomWorktree(ctx, CreateWorktreeOptions{
		GlobalDir: globalDir,
		RoomID:    "rm-001",
		MountID:   "ws-2",
		RepoPath:  repoDir,
		Branch:    "-c=bad",
		Policy:    policy,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for flag-like branch, got %v", err)
	}

	// Refusing to remove paths outside workroom-worktrees root.
	if err := RemoveWorkroomWorktree(ctx, RemoveWorktreeOptions{
		GlobalDir:    globalDir,
		RepoPath:     repoDir,
		WorktreePath: repoDir,
		Policy:       policy,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput removing outside path, got %v", err)
	}

	// RemoveWorkroomWorktree cleanly removes the created worktree.
	if err := RemoveWorkroomWorktree(ctx, RemoveWorktreeOptions{
		GlobalDir: globalDir,
		RoomID:    "rm-001",
		MountID:   "ws-main",
		RepoPath:  repoDir,
		Force:     true,
		Policy:    policy,
	}); err != nil {
		t.Fatalf("RemoveWorkroomWorktree: %v", err)
	}
	if _, err := os.Stat(res.WorktreePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected worktree path to be removed, stat err=%v", err)
	}
}
