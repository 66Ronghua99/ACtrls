package taskhub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_TERMINAL_PROMPT=0",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %v failed: %v\n%s", dir, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitFile(t *testing.T, repo, name, content, msg string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, name)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", name)
	gitRun(t, repo, "commit", "-m", msg)
	return gitRun(t, repo, "rev-parse", "HEAD")
}

func setupRemoteRepo(t *testing.T, defaultBranch string) (repo, origin string) {
	t.Helper()
	root := t.TempDir()
	origin = filepath.Join(root, "origin.git")
	gitRun(t, root, "init", "--bare", "-b", defaultBranch, origin)
	gitRun(t, root, "clone", origin, "repo")
	repo = filepath.Join(root, "repo")
	gitRun(t, repo, "checkout", "-b", defaultBranch)
	commitFile(t, repo, "README.md", "hello\n", "init")
	gitRun(t, repo, "push", "-u", "origin", defaultBranch)
	return repo, origin
}

func advanceRemoteBranch(t *testing.T, origin, branch, content string) string {
	t.Helper()
	work := t.TempDir()
	gitRun(t, work, "clone", origin, "clone")
	clone := filepath.Join(work, "clone")
	existing := exec.Command("git", "-C", origin, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if existing.Run() == nil {
		gitRun(t, clone, "checkout", "-B", branch, "origin/"+branch)
	} else {
		gitRun(t, clone, "checkout", "-b", branch)
	}
	sha := commitFile(t, clone, "remote.txt", content, "remote commit")
	gitRun(t, clone, "push", "origin", branch)
	return sha
}

func newTestWorktreeManager(t *testing.T, repo string) *WorktreeManager {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	return NewWorktreeManager(filepath.Join(t.TempDir(), "worktrees"), func(p string) bool {
		return isSubPath(p, resolved)
	})
}

func worktreeHead(t *testing.T, wtDir string) string {
	t.Helper()
	return gitRun(t, wtDir, "rev-parse", "HEAD")
}

func tokenFromPrompt(t *testing.T, prompt string) string {
	t.Helper()
	m := tokenFileExtractRe.FindStringSubmatch(prompt)
	if len(m) != 2 {
		t.Fatalf("no token file in prompt:\n%s", prompt)
	}
	data, err := os.ReadFile(m[1])
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	return strings.TrimSpace(string(data))
}

func assertNoUpstream(t *testing.T, wtDir string) {
	t.Helper()
	cmd := exec.Command("git", "-C", wtDir, "rev-parse", "--abbrev-ref", "@{upstream}")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("expected no upstream tracking branch (--no-track), got %q", out)
	}
}

func TestWorktreeProvisionRemoteFirstBehindDirtyMainAndNoTrack(t *testing.T) {
	ctx := context.Background()
	repo, origin := setupRemoteRepo(t, "main")
	gitRun(t, repo, "checkout", "-b", "dev")
	commitFile(t, repo, "dev.txt", "dev-v1\n", "dev init")
	gitRun(t, repo, "push", "-u", "origin", "dev")

	// Advance origin/dev twice while local dev stays stale.
	originSHA1 := advanceRemoteBranch(t, origin, "dev", "v2\n")
	originSHA2 := advanceRemoteBranch(t, origin, "dev", "v3\n")
	if originSHA1 == originSHA2 {
		t.Fatal("expected distinct remote commits")
	}

	// Add an unpushed local commit on local dev, then leave a dirty main working tree.
	commitFile(t, repo, "local-wip.txt", "local wip\n", "local wip on dev")
	localDevBefore := gitRun(t, repo, "rev-parse", "refs/heads/dev")
	dirtyPath := filepath.Join(repo, "dev.txt")
	if err := os.WriteFile(dirtyPath, []byte("dirty-wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	untrackedPath := filepath.Join(repo, "wip.txt")
	if err := os.WriteFile(untrackedPath, []byte("untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wtMgr := newTestWorktreeManager(t, repo)
	var base ResolvedBase
	wtDir, _, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-behind", "dev", nil, WithResolvedBase(&base))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if got := worktreeHead(t, wtDir); got != originSHA2 {
		t.Fatalf("worktree HEAD = %s, want remote origin/dev %s", got, originSHA2)
	}
	assertNoUpstream(t, wtDir)
	if base.Ref != "origin/dev" || base.Commit != originSHA2 {
		t.Fatalf("unexpected resolved base: %+v", base)
	}

	// Main repo working tree, HEAD, and local dev ref must be strictly untouched.
	if got := gitRun(t, repo, "rev-parse", "--abbrev-ref", "HEAD"); got != "dev" {
		t.Fatalf("main HEAD branch changed to %q", got)
	}
	if got := gitRun(t, repo, "rev-parse", "refs/heads/dev"); got != localDevBefore {
		t.Fatalf("local dev ref mutated: got %s, want %s", got, localDevBefore)
	}
	if got := gitRun(t, repo, "status", "--porcelain"); !strings.Contains(got, "M dev.txt") || !strings.Contains(got, "?? wip.txt") {
		t.Fatalf("main dirty state altered: %q", got)
	}
	if data, _ := os.ReadFile(dirtyPath); string(data) != "dirty-wip\n" {
		t.Fatalf("main working tree file altered: %q", data)
	}
}

func TestWorktreeProvisionDefaultHeadDiscoversRemoteDefaultBranch(t *testing.T) {
	ctx := context.Background()
	repo, origin := setupRemoteRepo(t, "trunk")
	remoteSHA := advanceRemoteBranch(t, origin, "trunk", "new\n")
	wtMgr := newTestWorktreeManager(t, repo)

	for _, requested := range []string{"", "HEAD", "origin/trunk", "refs/remotes/origin/trunk"} {
		var base ResolvedBase
		wtDir, _, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-"+strings.ReplaceAll(requested, "/", "-"), requested, nil, WithResolvedBase(&base))
		if err != nil {
			t.Fatalf("Provision(%q): %v", requested, err)
		}
		if got := worktreeHead(t, wtDir); got != remoteSHA {
			t.Fatalf("Provision(%q) HEAD = %s, want %s", requested, got, remoteSHA)
		}
		if base.Ref != "origin/trunk" || base.Commit != remoteSHA {
			t.Fatalf("Provision(%q) base = %+v", requested, base)
		}
		assertNoUpstream(t, wtDir)
	}
}

func TestWorktreeProvisionLocalOnlyUnpushedBranchAndDetached(t *testing.T) {
	ctx := context.Background()
	repo, _ := setupRemoteRepo(t, "main")
	wtMgr := newTestWorktreeManager(t, repo)

	unpushedSHA := commitFile(t, repo, "feat.txt", "feat\n", "unpushed feat")
	gitRun(t, repo, "branch", "feat/unpushed", unpushedSHA)

	var base ResolvedBase
	wtDir, _, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-unpushed", "feat/unpushed", nil, WithResolvedBase(&base))
	if err != nil {
		t.Fatalf("Provision(local-only feat/unpushed): %v", err)
	}
	if got := worktreeHead(t, wtDir); got != unpushedSHA {
		t.Fatalf("HEAD = %s, want local unpushed %s", got, unpushedSHA)
	}
	if base.Ref != "feat/unpushed" {
		t.Fatalf("base.Ref = %q, want feat/unpushed", base.Ref)
	}
	assertNoUpstream(t, wtDir)

	taskBranch := "hydra/dev-bot/tsk-parent"
	gitRun(t, repo, "branch", taskBranch, unpushedSHA)
	detDir, err := wtMgr.ProvisionDetached(ctx, repo, "tsk-review", taskBranch, nil, WithResolvedBase(&base))
	if err != nil {
		t.Fatalf("ProvisionDetached(local-only task branch): %v", err)
	}
	if got := worktreeHead(t, detDir); got != unpushedSHA {
		t.Fatalf("detached HEAD = %s, want %s", got, unpushedSHA)
	}

	remoteDir, err := wtMgr.ProvisionDetached(ctx, repo, "tsk-review-remote", "main", nil, WithResolvedBase(&base))
	if err != nil {
		t.Fatalf("ProvisionDetached(remote main): %v", err)
	}
	if base.Ref != "origin/main" {
		t.Fatalf("detached remote base.Ref = %q, want origin/main", base.Ref)
	}
	if _, err := os.Stat(filepath.Join(remoteDir, "README.md")); err != nil {
		t.Fatalf("expected README.md in detached worktree: %v", err)
	}
}

func TestWorktreeProvisionRemoteFetchFailureAndLocalFallbackOption(t *testing.T) {
	ctx := context.Background()
	repo, origin := setupRemoteRepo(t, "main")
	gitRun(t, repo, "checkout", "-b", "dev")
	devLocalSHA := commitFile(t, repo, "dev.txt", "local\n", "local dev")
	gitRun(t, repo, "push", "-u", "origin", "dev")
	advanceRemoteBranch(t, origin, "dev", "remote\n")
	gitRun(t, repo, "fetch", "origin")

	// Repoint origin to a missing path so fetch and ls-remote fail with transport errors.
	gitRun(t, repo, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing-origin.git"))
	wtMgr := newTestWorktreeManager(t, repo)

	for _, ref := range []string{"dev", "HEAD", "", "origin/dev"} {
		_, _, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-fail-"+strings.ReplaceAll(ref, "/", "-"), ref, nil)
		var fetchErr *ErrRemoteFetchFailed
		if !errors.As(err, &fetchErr) {
			t.Fatalf("Provision(%q) expected *ErrRemoteFetchFailed, got %v", ref, err)
		}
		if fetchErr.Remote != "origin" {
			t.Fatalf("expected remote=origin, got %+v", fetchErr)
		}
	}

	var base ResolvedBase
	wtLocal, _, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-fallback-local", "dev", nil,
		WithAllowLocalFallback(true), WithResolvedBase(&base))
	if err != nil {
		t.Fatalf("Provision with local fallback: %v", err)
	}
	if got := worktreeHead(t, wtLocal); got != devLocalSHA {
		t.Fatalf("fallback HEAD = %s, want local dev %s", got, devLocalSHA)
	}
	if base.Ref != "dev" {
		t.Fatalf("fallback base.Ref = %q, want dev", base.Ref)
	}

	wtTracking, _, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-fallback-tracking", "origin/dev", nil, WithAllowLocalFallback(true))
	if err != nil {
		t.Fatalf("Provision origin/dev with local fallback: %v", err)
	}
	if got := worktreeHead(t, wtTracking); got == devLocalSHA {
		t.Fatalf("expected previously fetched tracking ref distinct from local dev, got %s", got)
	}
}

func TestWorktreeProvisionBranchRemoteStates(t *testing.T) {
	ctx := context.Background()
	repo, origin := setupRemoteRepo(t, "main")
	gitRun(t, repo, "checkout", "-b", "dev")
	commitFile(t, repo, "dev.txt", "dev\n", "dev")
	gitRun(t, repo, "push", "-u", "origin", "dev")
	gitRun(t, repo, "checkout", "main")

	wtMgr := newTestWorktreeManager(t, repo)

	t.Run("missing locally exists on remote tracks remote", func(t *testing.T) {
		remoteSHA := advanceRemoteBranch(t, origin, "feat/remote-only", "r\n")
		wtDir, br, err := wtMgr.ProvisionBranch(ctx, repo, "s-track", "feat/remote-only", "", nil)
		if err != nil {
			t.Fatalf("ProvisionBranch: %v", err)
		}
		if br != "feat/remote-only" || worktreeHead(t, wtDir) != remoteSHA {
			t.Fatalf("unexpected branch=%s head=%s want %s", br, worktreeHead(t, wtDir), remoteSHA)
		}
		if up := gitRun(t, wtDir, "rev-parse", "--abbrev-ref", "@{upstream}"); up != "origin/feat/remote-only" {
			t.Fatalf("upstream = %q, want origin/feat/remote-only", up)
		}
	})

	t.Run("missing locally and remotely creates from fresh origin create_from without track", func(t *testing.T) {
		gitRun(t, repo, "fetch", "origin")
		remoteDev := advanceRemoteBranch(t, origin, "dev", "fresh\n")
		var base ResolvedBase
		wtDir, br, err := wtMgr.ProvisionBranch(ctx, repo, "s-create", "feat/brand-new", "dev", nil, WithResolvedBase(&base))
		if err != nil {
			t.Fatalf("ProvisionBranch create_from: %v", err)
		}
		if br != "feat/brand-new" || worktreeHead(t, wtDir) != remoteDev {
			t.Fatalf("created HEAD = %s, want fresh origin/dev %s", worktreeHead(t, wtDir), remoteDev)
		}
		assertNoUpstream(t, wtDir)
		if base.Ref != "origin/dev" || base.Commit != remoteDev {
			t.Fatalf("base = %+v, want origin/dev %s", base, remoteDev)
		}
	})

	t.Run("local behind remote fast-forwards", func(t *testing.T) {
		oldSHA := commitFile(t, repo, "behind.txt", "old\n", "old")
		gitRun(t, repo, "push", "origin", "HEAD:refs/heads/feat/behind")
		gitRun(t, repo, "branch", "feat/behind", oldSHA)
		remoteSHA := advanceRemoteBranch(t, origin, "feat/behind", "new\n")

		wtDir, _, err := wtMgr.ProvisionBranch(ctx, repo, "s-behind", "feat/behind", "", nil)
		if err != nil {
			t.Fatalf("ProvisionBranch behind: %v", err)
		}
		if got := worktreeHead(t, wtDir); got != remoteSHA {
			t.Fatalf("HEAD = %s, want fast-forwarded %s", got, remoteSHA)
		}
		if got := gitRun(t, repo, "rev-parse", "refs/heads/feat/behind"); got != remoteSHA {
			t.Fatalf("local branch not fast-forwarded: %s", got)
		}
	})

	t.Run("local ahead of remote preserves local commits", func(t *testing.T) {
		gitRun(t, repo, "branch", "feat/ahead", "main")
		wtTmp := t.TempDir()
		gitRun(t, repo, "worktree", "add", filepath.Join(wtTmp, "wt"), "feat/ahead")
		commitFile(t, filepath.Join(wtTmp, "wt"), "ahead.txt", "local\n", "local ahead")
		gitRun(t, repo, "push", "origin", "feat/ahead")
		localAhead := commitFile(t, filepath.Join(wtTmp, "wt"), "unpushed.txt", "unpushed\n", "unpushed")
		gitRun(t, repo, "worktree", "remove", "--force", filepath.Join(wtTmp, "wt"))

		wtDir, _, err := wtMgr.ProvisionBranch(ctx, repo, "s-ahead", "feat/ahead", "", nil)
		if err != nil {
			t.Fatalf("ProvisionBranch ahead: %v", err)
		}
		if got := worktreeHead(t, wtDir); got != localAhead {
			t.Fatalf("HEAD = %s, want preserved local-ahead %s", got, localAhead)
		}
	})

	t.Run("diverged local and remote returns explicit error without mutation", func(t *testing.T) {
		baseSHA := gitRun(t, repo, "rev-parse", "refs/heads/main")
		gitRun(t, repo, "branch", "feat/diverged", baseSHA)
		wtTmp := t.TempDir()
		gitRun(t, repo, "worktree", "add", filepath.Join(wtTmp, "wt"), "feat/diverged")
		localDiv := commitFile(t, filepath.Join(wtTmp, "wt"), "local.txt", "local\n", "local div")
		gitRun(t, repo, "worktree", "remove", "--force", filepath.Join(wtTmp, "wt"))
		remoteDiv := advanceRemoteBranch(t, origin, "feat/diverged", "remote\n")

		_, _, err := wtMgr.ProvisionBranch(ctx, repo, "s-diverged", "feat/diverged", "", nil)
		if err == nil || !strings.Contains(err.Error(), "diverged") {
			t.Fatalf("expected divergence error, got %v", err)
		}
		var fetchErr *ErrRemoteFetchFailed
		if errors.As(err, &fetchErr) {
			t.Fatalf("divergence must not be reported as fetch failure: %v", err)
		}
		if got := gitRun(t, repo, "rev-parse", "refs/heads/feat/diverged"); got != localDiv {
			t.Fatalf("local branch mutated on divergence: %s", got)
		}
		if got := gitRun(t, origin, "rev-parse", "refs/heads/feat/diverged"); got != remoteDiv {
			t.Fatalf("remote branch mutated: %s", got)
		}
	})

	t.Run("already checked out returns ErrBranchCheckedOut", func(t *testing.T) {
		_, _, err := wtMgr.ProvisionBranch(ctx, repo, "s-main", "main", "", nil)
		var checkedOut *ErrBranchCheckedOut
		if !errors.As(err, &checkedOut) {
			t.Fatalf("expected *ErrBranchCheckedOut, got %v", err)
		}
	})

	t.Run("remote unreachable raises ErrRemoteFetchFailed unless local fallback approved", func(t *testing.T) {
		gitRun(t, repo, "branch", "feat/local-only", "main")
		gitRun(t, repo, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
		_, _, err := wtMgr.ProvisionBranch(ctx, repo, "s-offline", "feat/local-only", "", nil)
		var fetchErr *ErrRemoteFetchFailed
		if !errors.As(err, &fetchErr) {
			t.Fatalf("expected *ErrRemoteFetchFailed, got %v", err)
		}
		wtDir, _, err := wtMgr.ProvisionBranch(ctx, repo, "s-offline-ok", "feat/local-only", "", nil, WithAllowLocalFallback(true))
		if err != nil || worktreeHead(t, wtDir) != gitRun(t, repo, "rev-parse", "refs/heads/feat/local-only") {
			t.Fatalf("expected local fallback checkout, wt=%s err=%v", wtDir, err)
		}
		_, _, err = wtMgr.ProvisionBranch(ctx, repo, "s-offline-new", "feat/offline-new", "main", nil)
		if !errors.As(err, &fetchErr) {
			t.Fatalf("expected *ErrRemoteFetchFailed when creating while offline, got %v", err)
		}
		wtNew, _, err := wtMgr.ProvisionBranch(ctx, repo, "s-offline-new-ok", "feat/offline-new", "main", nil, WithAllowLocalFallback(true))
		if err != nil {
			t.Fatalf("expected local create_from fallback while offline: %v", err)
		}
		if got := worktreeHead(t, wtNew); got != gitRun(t, repo, "rev-parse", "refs/heads/main") {
			t.Fatalf("offline create_from HEAD = %s", got)
		}
	})
}

func TestWorktreeProvisionLocalTagAndSHAWithRemote(t *testing.T) {
	ctx := context.Background()
	repo, _ := setupRemoteRepo(t, "main")
	wtMgr := newTestWorktreeManager(t, repo)

	tagSHA := gitRun(t, repo, "rev-parse", "HEAD")
	gitRun(t, repo, "tag", "v1.0.0")
	shortSHA := tagSHA[:10]

	for _, ref := range []string{"v1.0.0", tagSHA, shortSHA} {
		var base ResolvedBase
		wtDir, _, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-rev-"+strings.ReplaceAll(ref, ".", "-"), ref, nil, WithResolvedBase(&base))
		if err != nil {
			t.Fatalf("Provision(%q) with remote configured: %v", ref, err)
		}
		if got := worktreeHead(t, wtDir); got != tagSHA {
			t.Fatalf("Provision(%q) HEAD = %s, want %s", ref, got, tagSHA)
		}
		if base.Ref != ref {
			t.Fatalf("Provision(%q) base.Ref = %q", ref, base.Ref)
		}
	}
}

func TestWorktreeProvisionCancelledContextNotMisclassifiedAsFetchFailure(t *testing.T) {
	repo, origin := setupRemoteRepo(t, "main")
	wtMgr := newTestWorktreeManager(t, repo)
	_ = origin

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-cancelled", "main", nil)
	if err == nil {
		t.Fatal("expected cancelled context error")
	}
	var fetchErr *ErrRemoteFetchFailed
	if errors.As(err, &fetchErr) {
		t.Fatalf("cancelled context must not be classified as ErrRemoteFetchFailed: %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled in error chain, got %v", err)
	}
}

func TestWorktreeConcurrentProvisionRace(t *testing.T) {
	repo, origin := setupRemoteRepo(t, "main")
	gitRun(t, repo, "branch", "dev", "main")
	gitRun(t, repo, "push", "-u", "origin", "dev")
	remoteDev := advanceRemoteBranch(t, origin, "dev", "remote-dev\n")
	wtMgr := newTestWorktreeManager(t, repo)

	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			baseRef := "dev"
			if i%2 == 1 {
				baseRef = "main"
			}
			wtDir, _, err := wtMgr.Provision(ctx, repo, "dev-bot", fmt.Sprintf("tsk-concurrent-%d", i), baseRef, nil)
			if err != nil {
				errs <- fmt.Errorf("goroutine %d: %w", i, err)
				return
			}
			if baseRef == "dev" {
				out, headErr := exec.Command("git", "-C", wtDir, "rev-parse", "HEAD").CombinedOutput()
				if headErr != nil || strings.TrimSpace(string(out)) != remoteDev {
					errs <- fmt.Errorf("goroutine %d: unexpected HEAD %s (err=%v)", i, out, headErr)
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestWorktreeRemoteSecurityGuards(t *testing.T) {
	ctx := context.Background()
	repo, _ := setupRemoteRepo(t, "main")
	wtMgr := newTestWorktreeManager(t, repo)

	for _, badRef := range []string{"-flag", "--upload-pack=touch /tmp/x", "origin/-flag", "refs/remotes/-flag/x", "a..b", "feat/.lock/x", "a//b"} {
		if _, _, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-bad", badRef, nil); err == nil {
			t.Fatalf("expected invalid ref %q to be rejected", badRef)
		}
	}

	// Unconfigured remote override falls back to local HEAD without contacting arbitrary URLs.
	var base ResolvedBase
	wtDir, _, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-unconfigured", "HEAD", nil,
		WithWorktreeRemote("upstream"), WithResolvedBase(&base))
	if err != nil || base.Ref != "HEAD" {
		t.Fatalf("expected local fallback for unconfigured remote, base=%+v err=%v", base, err)
	}
	if _, err := os.Stat(wtDir); err != nil {
		t.Fatal(err)
	}

	// Explicit refs/remotes/<unconfigured>/... must be rejected.
	if _, _, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-unconfigured-tracking", "refs/remotes/upstream/main", nil); err == nil {
		t.Fatal("expected unconfigured remote in refs/remotes/... to be rejected")
	}

	// Symlinked repo root escaping allowed_roots is rejected.
	outside := initTempGitRepo(t)
	link := filepath.Join(t.TempDir(), "escape-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := wtMgr.Provision(ctx, link, "dev-bot", "tsk-escape", "main", nil); err == nil {
		t.Fatal("expected symlink escape to be rejected")
	}
}

// installSurvivingChildGitShim installs a fake `git` on PATH that delegates to realGit
// unless HYDRA_TEST_GIT_HANG=1 and the invocation is a remote fetch/ls-remote. In that
// case it spawns a child that inherits stdout/stderr, records its PID, and either waits
// (HYDRA_TEST_GIT_EXIT=0) or exits immediately (HYDRA_TEST_GIT_EXIT=1) while the child
// keeps the output pipes open.
func installSurvivingChildGitShim(t *testing.T, realGit string) string {
	t.Helper()
	binDir := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	script := fmt.Sprintf(`#!/bin/sh
if [ "$HYDRA_TEST_GIT_HANG" = "1" ]; then
  case " $* " in
    *" ls-remote "*|*" fetch "*)
      sleep 30 &
      echo $! >> "$HYDRA_TEST_GIT_CHILD_PID"
      if [ "$HYDRA_TEST_GIT_EXIT" = "1" ]; then
        exit 0
      fi
      wait
      ;;
  esac
fi
exec %s "$@"
`, strconv.Quote(realGit))
	if err := os.WriteFile(filepath.Join(binDir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HYDRA_TEST_GIT_CHILD_PID", pidFile)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(func() {
		for _, pid := range readSurvivingChildPIDs(t, pidFile) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return pidFile
}

func readSurvivingChildPIDs(t *testing.T, pidFile string) []int {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			t.Fatalf("invalid child pid %q: %v", line, err)
		}
		pids = append(pids, pid)
	}
	return pids
}

func assertChildProcessesGone(t *testing.T, pidFile string) {
	t.Helper()
	pids := readSurvivingChildPIDs(t, pidFile)
	if len(pids) == 0 {
		t.Fatalf("expected git shim to record a spawned child pid in %s", pidFile)
	}
	for _, pid := range pids {
		deadline := time.Now().Add(2 * time.Second)
		for {
			err := syscall.Kill(pid, 0)
			if errors.Is(err, syscall.ESRCH) {
				break
			}
			// A killed orphan may briefly remain as a zombie until PID 1 reaps it.
			if out, psErr := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output(); psErr == nil && strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("spawned child process %d survived remote git timeout", pid)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestRunGitRemoteBoundsSurvivingChildPipes(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	pidFile := installSurvivingChildGitShim(t, realGit)
	repo, _ := setupRemoteRepo(t, "main")

	t.Run("parent killed on timeout", func(t *testing.T) {
		t.Setenv("HYDRA_TEST_GIT_HANG", "1")
		t.Setenv("HYDRA_TEST_GIT_EXIT", "0")
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := runGitRemote(ctx, repo, "ls-remote", "origin")
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}
		if elapsed > 5*time.Second {
			t.Fatalf("runGitRemote blocked for %s after timeout on surviving child pipes", elapsed)
		}
		assertChildProcessesGone(t, pidFile)
	})

	t.Run("parent exits while child holds pipes", func(t *testing.T) {
		t.Setenv("HYDRA_TEST_GIT_HANG", "1")
		t.Setenv("HYDRA_TEST_GIT_EXIT", "1")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		start := time.Now()
		_, err := runGitRemote(ctx, repo, "ls-remote", "origin")
		elapsed := time.Since(start)
		if !errors.Is(err, exec.ErrWaitDelay) {
			t.Fatalf("expected exec.ErrWaitDelay when parent exits with open pipes, got %v", err)
		}
		if elapsed > 5*time.Second {
			t.Fatalf("runGitRemote blocked for %s waiting on exited parent's pipes", elapsed)
		}
		assertChildProcessesGone(t, pidFile)
	})
}

func TestWorktreeProvisionRemoteTimeoutReleasesRepoLock(t *testing.T) {
	repo, origin := setupRemoteRepo(t, "main")
	gitRun(t, repo, "checkout", "-b", "dev")
	commitFile(t, repo, "dev.txt", "dev\n", "dev")
	gitRun(t, repo, "push", "-u", "origin", "dev")
	remoteDev := advanceRemoteBranch(t, origin, "dev", "remote-dev\n")

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	pidFile := installSurvivingChildGitShim(t, realGit)
	t.Setenv("HYDRA_TEST_GIT_HANG", "1")
	t.Setenv("HYDRA_TEST_GIT_EXIT", "0")
	wtMgr := newTestWorktreeManager(t, repo)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	_, _, err = wtMgr.Provision(ctx, repo, "dev-bot", "tsk-hang", "dev", nil)
	if elapsed := time.Since(start); elapsed > 6*time.Second {
		t.Fatalf("Provision blocked for %s after remote git timeout", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	var fetchErr *ErrRemoteFetchFailed
	if errors.As(err, &fetchErr) {
		t.Fatalf("caller deadline must not be classified as ErrRemoteFetchFailed: %v", err)
	}
	assertChildProcessesGone(t, pidFile)

	// A subsequent provision on the same repo must acquire lockRepo and succeed.
	t.Setenv("HYDRA_TEST_GIT_HANG", "0")
	var base ResolvedBase
	wtDir, _, err := wtMgr.Provision(context.Background(), repo, "dev-bot", "tsk-after-timeout", "dev", nil, WithResolvedBase(&base))
	if err != nil {
		t.Fatalf("subsequent Provision after timeout failed (repo lock leaked?): %v", err)
	}
	if got := worktreeHead(t, wtDir); got != remoteDev {
		t.Fatalf("subsequent Provision HEAD = %s, want %s", got, remoteDev)
	}
	if base.Ref != "origin/dev" || base.Commit != remoteDev {
		t.Fatalf("unexpected subsequent resolved base: %+v", base)
	}
}

func TestManagerRemoteFetchFailedNeedsYouRetryAndOneShotFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	repo, origin := setupRemoteRepo(t, "main")
	gitRun(t, repo, "checkout", "-b", "dev")
	devLocalSHA := commitFile(t, repo, "dev.txt", "local\n", "dev")
	gitRun(t, repo, "push", "-u", "origin", "dev")
	advanceRemoteBranch(t, origin, "dev", "remote\n")
	gitRun(t, repo, "fetch", "origin")
	gitRun(t, repo, "checkout", "main")

	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	actrlDir := filepath.Join(repo, ".actrl")
	if err := os.MkdirAll(filepath.Join(actrlDir, "bots", "dev-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(actrlDir, "task-types.yaml"), []byte(`version: 1
types:
  dev.code:
    fields:
      base_branch: { type: string }
`), 0o600)
	_ = os.WriteFile(filepath.Join(actrlDir, "bots", "dev-bot", "bot.yaml"), []byte(`id: dev-bot
name: "Dev"
enabled: true
accepts: ["dev.code"]
emits: []
runtime: { cli: "agy", timeout_sec: 120 }
workspace: { mode: "worktree" }
permissions:
  cli_permission: "workspace-write"
  actions: { emit_tasks: false, network: false, notify_owner: false }
budget: { max_concurrency: 1, max_retries: 3, retry_strategy: "fresh" }
`), 0o600)

	// Break the remote URL after the task is created so provisioning hits ErrRemoteFetchFailed.
	gitRun(t, repo, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "unreachable-origin.git"))

	var mu sync.Mutex
	var prompts []string
	frt := &fakeRuntime{}
	frt.onCreate = func(_, _, _, prompt string, _ runtime.ConfigPatch) {
		mu.Lock()
		prompts = append(prompts, prompt)
		mu.Unlock()
	}

	mgr := NewManager(cfg, g, st, frt, ManagerOptions{
		GlobalDir:           globalDir,
		WorktreeDir:         filepath.Join(globalDir, "worktrees"),
		SchedTick:           25 * time.Millisecond,
		CronTick:            time.Hour,
		SessionDrainTimeout: -1,
	})
	mgr.RegisterProject(repo)
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}
	mgr.Start(ctx)
	defer mgr.Shutdown()

	waitStatus := func(taskID, want string) *protocol.TaskDetailResponse {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			det, err := mgr.GetTaskDetail(ctx, taskID)
			if err == nil && det != nil && det.Task.Status == want {
				return det
			}
			time.Sleep(25 * time.Millisecond)
		}
		det, _ := mgr.GetTaskDetail(ctx, taskID)
		t.Fatalf("task %s did not reach status %q (last: %+v)", taskID, want, det)
		return nil
	}

	createTask := func(title string) *Task {
		tk, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "dev.code",
			Title:       title,
			ProjectRoot: repo,
			Fields:      map[string]any{"base_branch": "dev"},
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}

	// Task 1: Retry Remote -> fails again (attempt 2); Use Local Branch -> succeeds on attempt 3 only.
	task1 := createTask("Remote fetch fallback")
	det1 := waitStatus(task1.ID, TaskStatusNeedsYou)
	if len(det1.Runs) != 1 || len(det1.Asks) != 1 {
		t.Fatalf("expected 1 failed run and 1 ask, got runs=%d asks=%d", len(det1.Runs), len(det1.Asks))
	}
	ask1 := det1.Asks[0]
	if ask1.Kind != AskKindBotQuestion || ask1.Context["reason"] != "remote_fetch_failed" ||
		ask1.Context["remote"] != "origin" || ask1.Context["ref"] != "dev" {
		t.Fatalf("unexpected remote_fetch_failed ask: %+v", ask1)
	}
	if fmt.Sprint(ask1.Context["attempt"]) != "1" {
		t.Fatalf("expected attempt=1 in ask context, got %v", ask1.Context["attempt"])
	}

	if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{AskID: ask1.ID, Decision: "retry"}, "owner"); err != nil {
		t.Fatalf("ResolveAsk retry: %v", err)
	}
	det1b := waitStatus(task1.ID, TaskStatusNeedsYou)
	if len(det1b.Runs) != 2 || len(det1b.Asks) != 2 {
		t.Fatalf("expected retry to run attempt 2 and open a second ask, got runs=%d asks=%d", len(det1b.Runs), len(det1b.Asks))
	}
	ask2 := det1b.Asks[1]
	if fmt.Sprint(ask2.Context["attempt"]) != "2" {
		t.Fatalf("expected second ask for attempt=2, got %v", ask2.Context["attempt"])
	}

	if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{AskID: ask2.ID, Decision: "approve"}, "owner"); err != nil {
		t.Fatalf("ResolveAsk approve (Use Local Branch): %v", err)
	}
	var det1c *protocol.TaskDetailResponse
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		plen := len(prompts)
		mu.Unlock()
		det, err := mgr.GetTaskDetail(ctx, task1.ID)
		if err == nil && plen >= 1 && len(det.Runs) == 3 && det.Runs[2].WorktreePath != "" {
			det1c = det
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if det1c == nil {
		t.Fatal("timed out waiting for attempt 3 worktree and session prompt")
	}
	mu.Lock()
	lastPrompt := prompts[len(prompts)-1]
	mu.Unlock()
	if !strings.Contains(lastPrompt, "- Base Ref: `dev` (`"+devLocalSHA[:12]+"`)") {
		t.Fatalf("expected prompt to surface resolved base ref and short commit, got:\n%s", lastPrompt)
	}
	if got := worktreeHead(t, det1c.Runs[2].WorktreePath); got != devLocalSHA {
		t.Fatalf("fallback worktree HEAD = %s, want local dev %s", got, devLocalSHA)
	}
	foundFallbackEvent := false
	for _, ev := range det1c.Events {
		if ev.Kind == "lifecycle" && ev.Detail["local_fallback"] == true {
			foundFallbackEvent = true
		}
		if ev.Kind == "lifecycle" && ev.Detail["base_ref"] != nil && ev.Detail["base_ref"] != "dev" {
			t.Fatalf("unexpected base_ref in lifecycle event: %+v", ev.Detail)
		}
	}
	if !foundFallbackEvent {
		t.Fatal("expected lifecycle event recording Owner-approved local fallback")
	}
	rc, ok := mgr.LookupRunToken(tokenFromPrompt(t, lastPrompt))
	if !ok {
		t.Fatal("expected active run token for attempt 3")
	}
	if _, _, err := mgr.CompleteRun(ctx, rc, "completed with local fallback", nil); err != nil {
		t.Fatalf("CompleteRun attempt 3: %v", err)
	}
	waitStatus(task1.ID, TaskStatusCompleted)

	// Task 2: Cancel decision cancels the task without burning extra attempts.
	task2 := createTask("Cancel remote fetch")
	det2 := waitStatus(task2.ID, TaskStatusNeedsYou)
	if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{AskID: det2.Asks[0].ID, Decision: "cancel"}, "owner"); err != nil {
		t.Fatalf("ResolveAsk cancel: %v", err)
	}
	det2c := waitStatus(task2.ID, TaskStatusCancelled)
	if len(det2c.Runs) != 1 {
		t.Fatalf("cancel should not retry, got %d runs", len(det2c.Runs))
	}
}
