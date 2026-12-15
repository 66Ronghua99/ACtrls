package taskhub

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %v failed: %v\n%s", dir, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestWorktreeProvisionBranchExistingCreateFromCheckedOutAndClean(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)

	// Create a shared path directory inside repo.
	if err := os.MkdirAll(filepath.Join(repo, "vendor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "vendor", "dep.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create a local branch "feat/existing" that is NOT checked out anywhere.
	runGitTest(t, repo, "branch", "feat/existing", "main")

	wtBase := filepath.Join(t.TempDir(), "worktrees")
	wtMgr := NewWorktreeManager(wtBase, func(p string) bool {
		return isSubPath(p, repo)
	})

	// 1. Checking out a branch already checked out in repo root ("main") returns *ErrBranchCheckedOut.
	_, _, err := wtMgr.ProvisionBranch(ctx, repo, "tsk-main", "main", "", nil)
	var checkedOutErr *ErrBranchCheckedOut
	if !errors.As(err, &checkedOutErr) {
		t.Fatalf("expected *ErrBranchCheckedOut for main, got %v", err)
	}
	if checkedOutErr.Branch != "main" || checkedOutErr.Path != repo {
		t.Fatalf("unexpected ErrBranchCheckedOut: %+v (want branch=main path=%s)", checkedOutErr, repo)
	}

	// 2. ProvisionBranch on an existing non-checked-out branch succeeds and links sharedPaths.
	wt1, br1, err := wtMgr.ProvisionBranch(ctx, repo, "tsk-existing", "feat/existing", "", []string{"vendor"})
	if err != nil {
		t.Fatalf("ProvisionBranch existing: %v", err)
	}
	if br1 != "feat/existing" {
		t.Fatalf("got branch %q, want feat/existing", br1)
	}
	if gotHead := runGitTest(t, wt1, "rev-parse", "--abbrev-ref", "HEAD"); gotHead != "feat/existing" {
		t.Fatalf("worktree HEAD branch = %q, want feat/existing", gotHead)
	}
	if data, err := os.ReadFile(filepath.Join(wt1, "vendor", "dep.txt")); err != nil || string(data) != "v1" {
		t.Fatalf("expected linked vendor/dep.txt, err=%v data=%q", err, string(data))
	}

	// 3. Attempting to ProvisionBranch the same branch again returns *ErrBranchCheckedOut pointing to wt1
	//    without stealing or mutating wt1.
	_, _, err = wtMgr.ProvisionBranch(ctx, repo, "tsk-existing-2", "feat/existing", "", nil)
	checkedOutErr = nil
	if !errors.As(err, &checkedOutErr) {
		t.Fatalf("expected *ErrBranchCheckedOut for already-checked-out feat/existing, got %v", err)
	}
	if checkedOutErr.Branch != "feat/existing" || checkedOutErr.Path != wt1 {
		t.Fatalf("unexpected ErrBranchCheckedOut: %+v (want path=%s)", checkedOutErr, wt1)
	}
	if _, err := os.Stat(wt1); err != nil {
		t.Fatalf("expected existing worktree wt1 untouched: %v", err)
	}

	// 4. IsWorktreeClean reflects untracked/dirty files accurately (note vendor symlink is untracked unless ignored).
	if err := os.Remove(filepath.Join(wt1, "vendor")); err != nil {
		t.Fatal(err)
	}
	clean, err := wtMgr.IsWorktreeClean(ctx, wt1)
	if err != nil || !clean {
		t.Fatalf("expected clean worktree, got clean=%v err=%v", clean, err)
	}
	if err := os.WriteFile(filepath.Join(wt1, "dirty.txt"), []byte("untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clean, err = wtMgr.IsWorktreeClean(ctx, wt1)
	if err != nil || clean {
		t.Fatalf("expected dirty worktree with untracked file, got clean=%v err=%v", clean, err)
	}
	runGitTest(t, wt1, "add", "dirty.txt")
	runGitTest(t, wt1, "commit", "-m", "add dirty.txt")
	clean, err = wtMgr.IsWorktreeClean(ctx, wt1)
	if err != nil || !clean {
		t.Fatalf("expected clean worktree after commit, got clean=%v err=%v", clean, err)
	}

	// Cleanup wt1 -> branch is no longer checked out and can be re-provisioned later with commit preserved!
	if err := wtMgr.Cleanup(ctx, repo, wt1); err != nil {
		t.Fatalf("Cleanup wt1: %v", err)
	}
	wt1Again, _, err := wtMgr.ProvisionBranch(ctx, repo, "tsk-existing-3", "feat/existing", "", nil)
	if err != nil {
		t.Fatalf("ProvisionBranch after cleanup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt1Again, "dirty.txt")); err != nil {
		t.Fatalf("expected commit on feat/existing preserved across worktree re-provision: %v", err)
	}
	if err := wtMgr.Cleanup(ctx, repo, wt1Again); err != nil {
		t.Fatalf("Cleanup wt1Again: %v", err)
	}

	// 5. Missing branch without createFromRef fails cleanly.
	if _, _, err := wtMgr.ProvisionBranch(ctx, repo, "tsk-missing", "feat/does-not-exist", "", nil); err == nil {
		t.Fatalf("expected error when branch missing and createFromRef empty")
	}

	// 6. Missing branch WITH createFromRef auto-creates the branch from createFromRef.
	wt2, br2, err := wtMgr.ProvisionBranch(ctx, repo, "tsk-create", "feat/auto-created", "main", nil)
	if err != nil {
		t.Fatalf("ProvisionBranch create_from: %v", err)
	}
	if br2 != "feat/auto-created" {
		t.Fatalf("got branch %q, want feat/auto-created", br2)
	}
	if gotHead := runGitTest(t, wt2, "rev-parse", "--abbrev-ref", "HEAD"); gotHead != "feat/auto-created" {
		t.Fatalf("worktree HEAD branch = %q, want feat/auto-created", gotHead)
	}
	if err := wtMgr.Cleanup(ctx, repo, wt2); err != nil {
		t.Fatalf("Cleanup wt2: %v", err)
	}
}

func TestWorktreeProvisionBranchSecurityGuards(t *testing.T) {
	ctx := context.Background()
	allowedRepo := initTempGitRepo(t)
	outsideRepo := initTempGitRepo(t)

	// Symlink inside allowed dir pointing to outsideRepo.
	symlinkRepo := filepath.Join(t.TempDir(), "link-to-outside")
	if err := os.Symlink(outsideRepo, symlinkRepo); err != nil {
		t.Fatal(err)
	}

	wtMgr := NewWorktreeManager(filepath.Join(t.TempDir(), "worktrees"), func(p string) bool {
		return isSubPath(p, allowedRepo)
	})

	// 1. Repo outside allowed_roots rejected (both direct and via symlink).
	if _, _, err := wtMgr.ProvisionBranch(ctx, outsideRepo, "s1", "feat/x", "main", nil); err == nil {
		t.Fatalf("expected outside repo rejected")
	}
	if _, _, err := wtMgr.ProvisionBranch(ctx, symlinkRepo, "s2", "feat/x", "main", nil); err == nil {
		t.Fatalf("expected symlinked outside repo rejected")
	}

	// 2. Invalid git refs rejected for both targetBranch and createFromRef.
	for _, badRef := range []string{"", "-flag", "../escape", "a..b", "/leading", "trailing/", "a//b", "bad ref", "feat/.hidden", "feat/x.lock", "feat/trail."} {
		if _, _, err := wtMgr.ProvisionBranch(ctx, allowedRepo, "s3", badRef, "main", nil); err == nil {
			t.Fatalf("expected bad targetBranch %q rejected", badRef)
		}
		if badRef != "" {
			if _, _, err := wtMgr.ProvisionBranch(ctx, allowedRepo, "s4", "feat/valid", badRef, nil); err == nil {
				t.Fatalf("expected bad createFromRef %q rejected", badRef)
			}
		}
	}

	// 3. IsWorktreeClean rejects unmanaged path outside baseDir and allowed_roots.
	if _, err := wtMgr.IsWorktreeClean(ctx, outsideRepo); err == nil {
		t.Fatalf("expected IsWorktreeClean on outside repo rejected")
	}
}
