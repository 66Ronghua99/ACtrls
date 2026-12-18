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

func TestWorkroomWorktreeRoundTripWithSymlinkedGlobalDirAndLeafChecks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available in PATH")
	}

	tmp := t.TempDir()
	realGlobal := filepath.Join(tmp, "real-hydra-home")
	if err := os.MkdirAll(realGlobal, 0o700); err != nil {
		t.Fatalf("mkdir realGlobal: %v", err)
	}
	linkGlobal := filepath.Join(tmp, "link-hydra-home")
	if err := os.Symlink(realGlobal, linkGlobal); err != nil {
		t.Fatalf("symlink linkGlobal: %v", err)
	}

	allowedRoot := filepath.Join(tmp, "projects")
	repoDir := filepath.Join(allowedRoot, "demo-repo")
	initTestGitRepo(t, repoDir)

	policy := fspolicy.New(fspolicy.Options{AllowedRoots: []string{allowedRoot}})
	ctx := context.Background()

	// Create via symlinked GlobalDir (also exercises /var -> /private/var on macOS).
	res, err := CreateWorkroomWorktree(ctx, CreateWorktreeOptions{
		GlobalDir: linkGlobal,
		RoomID:    "rm-sym",
		MountID:   "ws-main",
		RepoPath:  repoDir,
		Policy:    policy,
	})
	if err != nil {
		t.Fatalf("CreateWorkroomWorktree: %v", err)
	}

	wtRoot, err := WorkroomWorktreesRoot(linkGlobal)
	if err != nil {
		t.Fatalf("WorkroomWorktreesRoot: %v", err)
	}

	// Non-leaf paths (root, intermediate room dir, and nested subpath) must be rejected.
	for _, badPath := range []string{
		wtRoot,
		filepath.Join(wtRoot, "rm-sym"),
		filepath.Join(res.WorktreePath, "nested"),
	} {
		if err := RemoveWorkroomWorktree(ctx, RemoveWorktreeOptions{
			GlobalDir:    linkGlobal,
			RepoPath:     repoDir,
			WorktreePath: badPath,
			Force:        true,
			Policy:       policy,
		}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("RemoveWorkroomWorktree(%q) = %v, want ErrInvalidInput", badPath, err)
		}
	}

	// Passing CreateWorkroomWorktree's returned WorktreePath directly to RemoveWorkroomWorktree must succeed.
	if err := RemoveWorkroomWorktree(ctx, RemoveWorktreeOptions{
		GlobalDir:    linkGlobal,
		RepoPath:     repoDir,
		WorktreePath: res.WorktreePath,
		Force:        true,
		Policy:       policy,
	}); err != nil {
		t.Fatalf("RemoveWorkroomWorktree(WorktreePath: res.WorktreePath): %v", err)
	}
	if _, err := os.Stat(res.WorktreePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected worktree path to be removed, stat err=%v", err)
	}
}

func TestWorkroomWorktreeRejectsDanglingSymlink(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available in PATH")
	}

	tmp := t.TempDir()
	globalDir := filepath.Join(tmp, "hydra-home")
	allowedRoot := filepath.Join(tmp, "projects")
	repoDir := filepath.Join(allowedRoot, "demo-repo")
	initTestGitRepo(t, repoDir)

	policy := fspolicy.New(fspolicy.Options{AllowedRoots: []string{allowedRoot}})
	ctx := context.Background()

	// Dangling symlink at leaf <roomID>/<mountID>.
	roomDir := filepath.Join(globalDir, workroomWorktreesDirName, "rm-dang")
	if err := os.MkdirAll(roomDir, 0o700); err != nil {
		t.Fatalf("mkdir roomDir: %v", err)
	}
	if err := os.Symlink(filepath.Join(tmp, "nonexistent-outside"), filepath.Join(roomDir, "ws-1")); err != nil {
		t.Fatalf("symlink dangling leaf: %v", err)
	}
	if _, err := CreateWorkroomWorktree(ctx, CreateWorktreeOptions{
		GlobalDir: globalDir,
		RoomID:    "rm-dang",
		MountID:   "ws-1",
		RepoPath:  repoDir,
		Policy:    policy,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("CreateWorkroomWorktree(dangling leaf) = %v, want ErrInvalidInput", err)
	}

	// Dangling symlink at intermediate <roomID>.
	if err := os.Symlink(filepath.Join(tmp, "nonexistent-room"), filepath.Join(globalDir, workroomWorktreesDirName, "rm-dang2")); err != nil {
		t.Fatalf("symlink dangling room dir: %v", err)
	}
	if _, err := CreateWorkroomWorktree(ctx, CreateWorktreeOptions{
		GlobalDir: globalDir,
		RoomID:    "rm-dang2",
		MountID:   "ws-1",
		RepoPath:  repoDir,
		Policy:    policy,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("CreateWorkroomWorktree(dangling room) = %v, want ErrInvalidInput", err)
	}
}

func TestWorkroomWorktreeSafeGitParentTraversalAndMaliciousGitDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available in PATH")
	}

	tmp := t.TempDir()
	globalDir := filepath.Join(tmp, "hydra-home")
	ctx := context.Background()

	// 1. Parent-repo traversal prevention via GIT_CEILING_DIRECTORIES:
	//    outsideParent is a git repo, allowedSub is a plain subdir inside it.
	outsideParent := filepath.Join(tmp, "outside-parent-repo")
	initTestGitRepo(t, outsideParent)
	allowedSub := filepath.Join(outsideParent, "allowed-sub")
	if err := os.MkdirAll(allowedSub, 0o755); err != nil {
		t.Fatalf("mkdir allowedSub: %v", err)
	}
	subPolicy := fspolicy.New(fspolicy.Options{AllowedRoots: []string{allowedSub}})

	isRepo, err := IsGitRepo(ctx, allowedSub, subPolicy)
	if err != nil || isRepo {
		t.Fatalf("IsGitRepo(allowedSub) = (%v, %v), want (false, nil) due to GIT_CEILING_DIRECTORIES", isRepo, err)
	}
	if _, err := CreateWorkroomWorktree(ctx, CreateWorktreeOptions{
		GlobalDir: globalDir,
		RoomID:    "rm-ceil",
		MountID:   "ws-1",
		RepoPath:  allowedSub,
		Policy:    subPolicy,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("CreateWorkroomWorktree(allowedSub) = %v, want ErrInvalidInput", err)
	}

	// 2. Malicious .git gitdir: pointer pointing outside allowed roots.
	allowedRoot := filepath.Join(tmp, "projects")
	evilRepo := filepath.Join(allowedRoot, "evil-gitdir-repo")
	if err := os.MkdirAll(evilRepo, 0o755); err != nil {
		t.Fatalf("mkdir evilRepo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(evilRepo, ".git"), []byte("gitdir: "+filepath.Join(outsideParent, ".git")+"\n"), 0o600); err != nil {
		t.Fatalf("write malicious .git: %v", err)
	}
	policy := fspolicy.New(fspolicy.Options{AllowedRoots: []string{allowedRoot}})

	if _, err := IsGitRepo(ctx, evilRepo, policy); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("IsGitRepo(evilRepo) = %v, want ErrInvalidInput", err)
	}
	if _, err := CreateWorkroomWorktree(ctx, CreateWorktreeOptions{
		GlobalDir: globalDir,
		RoomID:    "rm-evil",
		MountID:   "ws-1",
		RepoPath:  evilRepo,
		Policy:    policy,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("CreateWorkroomWorktree(evilRepo) = %v, want ErrInvalidInput", err)
	}
	if err := RemoveWorkroomWorktree(ctx, RemoveWorktreeOptions{
		GlobalDir: globalDir,
		RoomID:    "rm-evil",
		MountID:   "ws-1",
		RepoPath:  evilRepo,
		Force:     true,
		Policy:    policy,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("RemoveWorkroomWorktree(evilRepo) = %v, want ErrInvalidInput", err)
	}

	// 3. Nil policy must still enforce host hard-deny on non-.git dirs (e.g. /etc).
	if info, statErr := os.Stat("/etc"); statErr == nil && info.IsDir() {
		if _, err := IsGitRepo(ctx, "/etc", nil); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("IsGitRepo(/etc, nil) = %v, want ErrInvalidInput", err)
		}
	}
}
