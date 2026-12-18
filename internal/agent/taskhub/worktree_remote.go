package taskhub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	remoteGitTimeout   = 30 * time.Second
	remoteGitWaitDelay = time.Second
)

// ErrRemoteFetchFailed indicates that fetching a ref from a configured remote failed
// due to a transport, authentication, or timeout error rather than the ref being absent.
type ErrRemoteFetchFailed struct {
	Remote string
	Ref    string
	Err    error
}

func (e *ErrRemoteFetchFailed) Error() string {
	return fmt.Sprintf("remote fetch failed for %s ref %q: %v", e.Remote, e.Ref, e.Err)
}

func (e *ErrRemoteFetchFailed) Unwrap() error {
	return e.Err
}

// ResolvedBase describes the start point used for a provisioned worktree or branch.
type ResolvedBase struct {
	Ref    string
	Commit string
}

type worktreeOptions struct {
	remote             string
	allowLocalFallback bool
	resolvedBase       *ResolvedBase
}

// WorktreeOption customizes a single worktree provisioning call.
type WorktreeOption func(*worktreeOptions)

// WithAllowLocalFallback permits using a local ref when a remote fetch fails with a transport/auth error.
func WithAllowLocalFallback(allow bool) WorktreeOption {
	return func(o *worktreeOptions) {
		o.allowLocalFallback = allow
	}
}

// WithWorktreeRemote overrides the default remote name ("origin").
func WithWorktreeRemote(remote string) WorktreeOption {
	return func(o *worktreeOptions) {
		o.remote = remote
	}
}

// WithResolvedBase records the resolved base ref and commit SHA into out when provisioning succeeds.
func WithResolvedBase(out *ResolvedBase) WorktreeOption {
	return func(o *worktreeOptions) {
		o.resolvedBase = out
	}
}

func (o *worktreeOptions) remoteName() string {
	if strings.TrimSpace(o.remote) == "" {
		return "origin"
	}
	return strings.TrimSpace(o.remote)
}

func (o *worktreeOptions) recordBase(b *ResolvedBase) {
	if o.resolvedBase != nil && b != nil {
		o.resolvedBase.Ref = b.Ref
		o.resolvedBase.Commit = b.Commit
	}
}

func (w *WorktreeManager) lockRepo(resolvedRepo string) func() {
	w.mu.Lock()
	if w.repoMu == nil {
		w.repoMu = make(map[string]*sync.Mutex)
	}
	mu, ok := w.repoMu[resolvedRepo]
	if !ok {
		mu = &sync.Mutex{}
		w.repoMu[resolvedRepo] = mu
	}
	w.mu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func withRemoteGitTimeout(ctx context.Context) (context.Context, context.CancelFunc, time.Duration) {
	timeout := remoteGitTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining < timeout {
			timeout = remaining
		}
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	return rctx, cancel, timeout
}

func gitExitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func runGitRemote(ctx context.Context, resolvedRepo string, args ...string) (string, error) {
	rctx, cancel, timeout := withRemoteGitTimeout(ctx)
	defer cancel()
	cmd := exec.CommandContext(rctx, "git", append([]string{"-C", resolvedRepo}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil || cmd.Process.Pid <= 0 {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = remoteGitWaitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrWaitDelay) && cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		if ctx.Err() != nil {
			return "", fmt.Errorf("%w: %w", ctx.Err(), err)
		}
		if rctx.Err() != nil {
			return "", fmt.Errorf("remote git command timed out after %s: %w", timeout, err)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}
	return stdout.String(), nil
}

func runGitLocal(ctx context.Context, resolvedRepo string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", resolvedRepo}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("%w: %w", ctx.Err(), err)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}
	return stdout.String(), nil
}

func gitRemoteConfigured(ctx context.Context, resolvedRepo, remote string) (bool, error) {
	if err := validateGitRef(remote); err != nil {
		return false, err
	}
	_, err := runGitLocal(ctx, resolvedRepo, "remote", "get-url", remote)
	if err == nil {
		return true, nil
	}
	if gitExitCode(err) == 2 {
		return false, nil
	}
	return false, fmt.Errorf("git remote get-url %q failed: %w", remote, err)
}

func gitRefExists(ctx context.Context, resolvedRepo, ref string) bool {
	if err := validateGitRef(ref); err != nil {
		return false
	}
	_, err := runGitLocal(ctx, resolvedRepo, "show-ref", "--verify", "--quiet", ref)
	return err == nil
}

func localBranchOrRefExists(ctx context.Context, resolvedRepo, ref string) bool {
	if !strings.HasPrefix(ref, "refs/") && gitRefExists(ctx, resolvedRepo, "refs/heads/"+ref) {
		return true
	}
	if gitRefExists(ctx, resolvedRepo, ref) {
		return true
	}
	_, err := revParseCommit(ctx, resolvedRepo, ref)
	return err == nil
}

func revParseCommit(ctx context.Context, resolvedRepo, ref string) (string, error) {
	if err := validateGitRef(ref); err != nil {
		return "", err
	}
	out, err := runGitLocal(ctx, resolvedRepo, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("git ref %q does not resolve to a commit: %w", ref, err)
	}
	return strings.TrimSpace(out), nil
}

func isGitAncestor(ctx context.Context, resolvedRepo, ancestor, descendant string) (bool, error) {
	if err := validateGitRef(ancestor); err != nil {
		return false, err
	}
	if err := validateGitRef(descendant); err != nil {
		return false, err
	}
	_, err := runGitLocal(ctx, resolvedRepo, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	if gitExitCode(err) == 1 {
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor %s %s failed: %w", ancestor, descendant, err)
}

func remoteDefaultBranch(ctx context.Context, resolvedRepo, remote string) (string, error) {
	out, err := runGitRemote(ctx, resolvedRepo, "ls-remote", "--symref", "--no-tags", remote, "HEAD")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "ref:"); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				if branch, ok := strings.CutPrefix(fields[0], "refs/heads/"); ok && branch != "" {
					return branch, nil
				}
			}
		}
	}
	if symOut, symErr := runGitLocal(ctx, resolvedRepo, "symbolic-ref", "--quiet", "refs/remotes/"+remote+"/HEAD"); symErr == nil {
		if branch, ok := strings.CutPrefix(strings.TrimSpace(symOut), "refs/remotes/"+remote+"/"); ok && branch != "" {
			return branch, nil
		}
	}
	return "", nil
}

// fetchRemoteBranch updates refs/remotes/<remote>/<branch> from <remote>.
// Returns (false, nil) when the remote is reachable but does not have refs/heads/<branch>.
// Returns *ErrRemoteFetchFailed on transport, authentication, or timeout failures.
func fetchRemoteBranch(ctx context.Context, resolvedRepo, remote, branch string) (bool, error) {
	if err := validateGitRef(remote); err != nil {
		return false, err
	}
	if err := validateGitRef("refs/heads/" + branch); err != nil {
		return false, err
	}
	dstRef := "refs/remotes/" + remote + "/" + branch
	refSpec := "+refs/heads/" + branch + ":" + dstRef
	_, fetchErr := runGitRemote(ctx, resolvedRepo, "fetch", "--no-tags", remote, refSpec)
	if fetchErr == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, fmt.Errorf("fetch %s ref %q interrupted: %w", remote, branch, ctx.Err())
	}
	return false, classifyFailedRemoteFetch(ctx, resolvedRepo, remote, branch, fetchErr)
}

func classifyFailedRemoteFetch(ctx context.Context, resolvedRepo, remote, branch string, fetchErr error) error {
	_, lsErr := runGitRemote(ctx, resolvedRepo, "ls-remote", "--exit-code", "--no-tags", "--heads", remote, "refs/heads/"+branch)
	if ctx.Err() != nil {
		return fmt.Errorf("fetch %s ref %q interrupted: %w", remote, branch, ctx.Err())
	}
	if lsErr == nil {
		return &ErrRemoteFetchFailed{Remote: remote, Ref: branch, Err: fetchErr}
	}
	if gitExitCode(lsErr) == 2 {
		return nil
	}
	return &ErrRemoteFetchFailed{Remote: remote, Ref: branch, Err: fmt.Errorf("%v (ls-remote: %v)", fetchErr, lsErr)}
}

type startRefResolution struct {
	Ref           string
	DisplayRef    string
	Commit        string
	LocalFallback bool
}

func resolveLocalStartRef(ctx context.Context, resolvedRepo, ref string, fallbackCause error) (*startRefResolution, error) {
	sha, err := revParseCommit(ctx, resolvedRepo, ref)
	if err != nil {
		if fallbackCause != nil {
			return nil, errors.Join(fallbackCause, err)
		}
		return nil, err
	}
	return &startRefResolution{
		Ref:           ref,
		DisplayRef:    ref,
		Commit:        sha,
		LocalFallback: fallbackCause != nil,
	}, nil
}

func resolvedRemoteTrackingRef(ctx context.Context, resolvedRepo, remote, branch string) (*startRefResolution, error) {
	trackingRef := "refs/remotes/" + remote + "/" + branch
	sha, err := revParseCommit(ctx, resolvedRepo, trackingRef)
	if err != nil {
		return nil, err
	}
	return &startRefResolution{
		Ref:        trackingRef,
		DisplayRef: remote + "/" + branch,
		Commit:     sha,
	}, nil
}

func (w *WorktreeManager) parseRemoteQualifiedRef(ctx context.Context, resolvedRepo, ref string) (remote, branch string, ok bool) {
	explicitTracking := strings.HasPrefix(ref, "refs/remotes/")
	rest := ref
	if explicitTracking {
		rest = strings.TrimPrefix(rest, "refs/remotes/")
	}
	idx := strings.IndexByte(rest, '/')
	if idx <= 0 || idx == len(rest)-1 {
		return "", "", false
	}
	candidate := rest[:idx]
	configured, err := gitRemoteConfigured(ctx, resolvedRepo, candidate)
	if err != nil || !configured {
		return "", "", false
	}
	return candidate, rest[idx+1:], true
}

func (w *WorktreeManager) resolveStartRef(ctx context.Context, resolvedRepo, requestedRef string, opts worktreeOptions) (*startRefResolution, error) {
	remote := opts.remoteName()
	if err := validateGitRef(remote); err != nil {
		return nil, err
	}
	requestedRef = strings.TrimSpace(requestedRef)
	if requestedRef == "" {
		requestedRef = "HEAD"
	} else if err := validateGitRef(requestedRef); err != nil {
		return nil, err
	}

	hasRemote, err := gitRemoteConfigured(ctx, resolvedRepo, remote)
	if err != nil {
		return nil, err
	}
	if !hasRemote {
		return resolveLocalStartRef(ctx, resolvedRepo, requestedRef, nil)
	}

	if requestedRef == "HEAD" {
		defBranch, defErr := remoteDefaultBranch(ctx, resolvedRepo, remote)
		if defErr != nil {
			if opts.allowLocalFallback {
				if res, localErr := resolveLocalStartRef(ctx, resolvedRepo, "HEAD", defErr); localErr == nil {
					return res, nil
				}
			}
			return nil, &ErrRemoteFetchFailed{Remote: remote, Ref: "HEAD", Err: defErr}
		}
		if defBranch == "" {
			return resolveLocalStartRef(ctx, resolvedRepo, "HEAD", nil)
		}
		if err := validateGitRef(defBranch); err != nil {
			return nil, err
		}
		// ls-remote --symref already confirmed the remote is reachable and has refs/heads/<defBranch>,
		// so a failed fetch here is a transport/auth/lock error rather than an absent branch.
		dstRef := "refs/remotes/" + remote + "/" + defBranch
		if _, fetchErr := runGitRemote(ctx, resolvedRepo, "fetch", "--no-tags", remote, "+refs/heads/"+defBranch+":"+dstRef); fetchErr != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("fetch %s default branch %q interrupted: %w", remote, defBranch, ctx.Err())
			}
			if opts.allowLocalFallback {
				if res, localErr := resolveLocalStartRef(ctx, resolvedRepo, "HEAD", fetchErr); localErr == nil {
					return res, nil
				}
			}
			return nil, &ErrRemoteFetchFailed{Remote: remote, Ref: defBranch, Err: fetchErr}
		}
		return resolvedRemoteTrackingRef(ctx, resolvedRepo, remote, defBranch)
	}

	if rname, rbranch, ok := w.parseRemoteQualifiedRef(ctx, resolvedRepo, requestedRef); ok {
		if _, fetchErr := fetchRemoteBranch(ctx, resolvedRepo, rname, rbranch); fetchErr != nil {
			trackingRef := "refs/remotes/" + rname + "/" + rbranch
			if opts.allowLocalFallback && gitRefExists(ctx, resolvedRepo, trackingRef) {
				return resolveLocalStartRef(ctx, resolvedRepo, trackingRef, fetchErr)
			}
			return nil, fetchErr
		}
		return resolvedRemoteTrackingRef(ctx, resolvedRepo, rname, rbranch)
	}
	if strings.HasPrefix(requestedRef, "refs/remotes/") {
		return nil, fmt.Errorf("remote-qualified ref %q uses an unconfigured or invalid remote", requestedRef)
	}

	branch := strings.TrimPrefix(requestedRef, "refs/heads/")
	if branch != requestedRef {
		if err := validateGitRef("refs/heads/" + branch); err != nil {
			return nil, err
		}
	}

	existsOnRemote, fetchErr := fetchRemoteBranch(ctx, resolvedRepo, remote, branch)
	if fetchErr != nil {
		if opts.allowLocalFallback && localBranchOrRefExists(ctx, resolvedRepo, requestedRef) {
			if res, localErr := resolveLocalStartRef(ctx, resolvedRepo, requestedRef, fetchErr); localErr == nil {
				return res, nil
			}
		}
		return nil, fetchErr
	}
	if existsOnRemote {
		return resolvedRemoteTrackingRef(ctx, resolvedRepo, remote, branch)
	}
	// Remote is reachable but has no such branch (e.g. unpushed feat/<slug> or local hydra/<bot>/<task> branch).
	if localBranchOrRefExists(ctx, resolvedRepo, requestedRef) {
		return resolveLocalStartRef(ctx, resolvedRepo, requestedRef, nil)
	}
	return nil, fmt.Errorf("ref %q does not exist on remote %q or locally", requestedRef, remote)
}

const (
	branchPlanExistingLocal = "existing_local"
	branchPlanTrackRemote   = "track_remote"
	branchPlanCreateFrom    = "create_from"
)

type branchWorktreePlan struct {
	Mode       string
	Tracking   string
	CreateFrom *startRefResolution
}

func (w *WorktreeManager) planBranchWorktree(ctx context.Context, resolvedRepo, targetBranch, createFromRef string, branchExists bool, opts worktreeOptions) (*branchWorktreePlan, error) {
	remote := opts.remoteName()
	hasRemote, err := gitRemoteConfigured(ctx, resolvedRepo, remote)
	if err != nil {
		return nil, err
	}
	if !hasRemote {
		if branchExists {
			return &branchWorktreePlan{Mode: branchPlanExistingLocal}, nil
		}
		if createFromRef == "" {
			return nil, fmt.Errorf("branch %q does not exist and no create_from ref was provided", targetBranch)
		}
		res, err := w.resolveStartRef(ctx, resolvedRepo, createFromRef, opts)
		if err != nil {
			return nil, err
		}
		return &branchWorktreePlan{Mode: branchPlanCreateFrom, CreateFrom: res}, nil
	}

	remoteHasTarget, fetchErr := fetchRemoteBranch(ctx, resolvedRepo, remote, targetBranch)
	if fetchErr != nil {
		if !opts.allowLocalFallback {
			return nil, fetchErr
		}
		if branchExists {
			return &branchWorktreePlan{Mode: branchPlanExistingLocal}, nil
		}
		if createFromRef == "" {
			return nil, fetchErr
		}
		res, err := w.resolveStartRef(ctx, resolvedRepo, createFromRef, opts)
		if err != nil {
			return nil, err
		}
		return &branchWorktreePlan{Mode: branchPlanCreateFrom, CreateFrom: res}, nil
	}

	trackingRef := "refs/remotes/" + remote + "/" + targetBranch
	if remoteHasTarget {
		if !branchExists {
			return &branchWorktreePlan{Mode: branchPlanTrackRemote, Tracking: trackingRef}, nil
		}
		localRef := "refs/heads/" + targetBranch
		localSHA, err := revParseCommit(ctx, resolvedRepo, localRef)
		if err != nil {
			return nil, err
		}
		remoteSHA, err := revParseCommit(ctx, resolvedRepo, trackingRef)
		if err != nil {
			return nil, err
		}
		if localSHA == remoteSHA {
			return &branchWorktreePlan{Mode: branchPlanExistingLocal}, nil
		}
		behind, err := isGitAncestor(ctx, resolvedRepo, localRef, trackingRef)
		if err != nil {
			return nil, err
		}
		if behind {
			if _, err := runGitLocal(ctx, resolvedRepo, "branch", "-f", targetBranch, trackingRef); err != nil {
				return nil, fmt.Errorf("fast-forward local branch %q to %s/%s failed: %w", targetBranch, remote, targetBranch, err)
			}
			return &branchWorktreePlan{Mode: branchPlanExistingLocal}, nil
		}
		ahead, err := isGitAncestor(ctx, resolvedRepo, trackingRef, localRef)
		if err != nil {
			return nil, err
		}
		if ahead {
			return &branchWorktreePlan{Mode: branchPlanExistingLocal}, nil
		}
		return nil, fmt.Errorf("local branch %q (%.12s) has diverged from %s/%s (%.12s); refusing to force-reset or discard commits", targetBranch, localSHA, remote, targetBranch, remoteSHA)
	}

	if branchExists {
		return &branchWorktreePlan{Mode: branchPlanExistingLocal}, nil
	}
	if createFromRef == "" {
		return nil, fmt.Errorf("branch %q does not exist on remote %q or locally and no create_from ref was provided", targetBranch, remote)
	}
	res, err := w.resolveStartRef(ctx, resolvedRepo, createFromRef, opts)
	if err != nil {
		return nil, err
	}
	return &branchWorktreePlan{Mode: branchPlanCreateFrom, CreateFrom: res}, nil
}
