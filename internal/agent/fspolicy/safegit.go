package fspolicy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const maxGitDirFileBytes = 64 << 10 // 64 KiB

var strippedGitEnvKeys = map[string]bool{
	"GIT_DIR":                          true,
	"GIT_WORK_TREE":                    true,
	"GIT_INDEX_FILE":                   true,
	"GIT_COMMON_DIR":                   true,
	"GIT_OBJECT_DIRECTORY":             true,
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_NAMESPACE":                    true,
	"GIT_CONFIG_PARAMETERS":            true,
	"GIT_CONFIG_COUNT":                 true,
	"GIT_CONFIG_GLOBAL":                true,
	"GIT_CONFIG_SYSTEM":                true,
	"GIT_EXTERNAL_DIFF":                true,
	"GIT_EXEC_PATH":                    true,
	"GIT_CEILING_DIRECTORIES":          true,
	"GIT_TERMINAL_PROMPT":              true,
	"GIT_ASKPASS":                      true,
}

var safeGitConfigFlags = []string{
	"-c", "core.fsmonitor=false",
	"-c", "diff.external=",
	"-c", "core.hooksPath=/dev/null",
	"-c", "filter.lfs.clean=",
	"-c", "filter.lfs.smudge=",
	"-c", "protocol.ext.allow=never",
}

// SafeGitEnv returns a sanitized copy of baseEnv with dangerous GIT_* override
// variables stripped and GIT_TERMINAL_PROMPT=0 + GIT_ASKPASS=/bin/false enforced.
func SafeGitEnv(baseEnv []string) []string {
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	out := make([]string, 0, len(baseEnv)+2)
	for _, kv := range baseEnv {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if strippedGitEnvKeys[strings.ToUpper(key)] {
			continue
		}
		out = append(out, kv)
	}
	out = append(out,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=/bin/false",
	)
	return out
}

// SafeGitArgs prepends hardened -c git configuration flags before args so
// untrusted repositories cannot invoke fsmonitor, external diff, hooks, LFS
// filters, or ext:: protocol commands.
func SafeGitArgs(args ...string) []string {
	out := make([]string, 0, len(safeGitConfigFlags)+len(args))
	out = append(out, safeGitConfigFlags...)
	out = append(out, args...)
	return out
}

// ValidateGitDir inspects <repoRoot>/.git (and any resolved gitdir's commondir)
// and rejects external gitdir/commondir escapes, .git symlinks pointing outside
// allowed roots, and host hard-denied targets. Real linked Git worktrees whose
// .git points to a non-hard-denied <mainRepo>/.git/worktrees/<name> with a
// matching <gitdir>/gitdir back-link to <repoRoot>/.git are accepted.
func ValidateGitDir(repoRoot string, allowedWorktreeRoot string) error {
	_, err := validateGitDir(repoRoot, allowedWorktreeRoot, nil)
	return err
}

// ValidateGitDir inspects <repoRoot>/.git using p's allowed roots, managed
// worktree directory, and host hard-deny policy. Linked worktree targets under
// <mainRepo>/.git/worktrees/<name> must also satisfy p.IsPathAllowed.
func (p *Policy) ValidateGitDir(repoRoot string) error {
	if p == nil {
		return fmt.Errorf("fspolicy is required")
	}
	_, err := validateGitDir(repoRoot, p.WorktreeDir(), p)
	return err
}

func validateGitDir(repoRoot string, allowedWorktreeRoot string, p *Policy) (string, error) {
	rawRepo := strings.TrimSpace(repoRoot)
	if rawRepo == "" {
		return "", fmt.Errorf("repoRoot is required")
	}
	absRepo, err := filepath.Abs(rawRepo)
	if err != nil {
		return "", fmt.Errorf("resolve repoRoot: %w", err)
	}
	realRepo, err := filepath.EvalSymlinks(filepath.Clean(absRepo))
	if err != nil {
		return "", fmt.Errorf("eval repoRoot symlinks: %w", err)
	}
	realRepo = filepath.Clean(realRepo)

	var realWT string
	rawWT := strings.TrimSpace(allowedWorktreeRoot)
	if rawWT == "" && p != nil {
		rawWT = p.WorktreeDir()
	}
	if rawWT != "" {
		if resolved, err := resolveRootPath(rawWT); err == nil {
			realWT = resolved
		}
	}

	hardDenyPolicy := p
	if hardDenyPolicy == nil {
		hardDenyPolicy = New(Options{WorktreeDir: realWT})
	}

	caseInsensitive := hardDenyPolicy.caseInsensitive

	isHardDeniedTarget := func(resolved string) bool {
		return hardDenyPolicy.isHardDeniedForWorktreeTarget(resolved, realWT)
	}

	if isHardDeniedTarget(realRepo) {
		return "", fmt.Errorf("rejected host hard-denied repoRoot: %s", realRepo)
	}

	isDirectAllowedTarget := func(resolved string) bool {
		if isHardDeniedTarget(resolved) {
			return false
		}
		if isSameOrUnder(resolved, realRepo, caseInsensitive) {
			return true
		}
		if realWT != "" && isSameOrUnder(resolved, realWT, caseInsensitive) {
			return true
		}
		return false
	}

	validateLinkedWorktreeGitDir := func(resolvedTarget, dotGit string) (string, bool) {
		if isHardDeniedTarget(resolvedTarget) {
			return "", false
		}
		wtParent := filepath.Dir(resolvedTarget)
		if pathKey(filepath.Base(wtParent), caseInsensitive) != "worktrees" {
			return "", false
		}
		mainGitDir := filepath.Dir(wtParent)
		if pathKey(filepath.Base(mainGitDir), caseInsensitive) != ".git" {
			return "", false
		}
		if isHardDeniedTarget(mainGitDir) {
			return "", false
		}
		if p != nil && (!p.IsPathAllowed(resolvedTarget) || !p.IsPathAllowed(mainGitDir)) {
			return "", false
		}
		backLinkFile := filepath.Join(resolvedTarget, "gitdir")
		blInfo, err := os.Lstat(backLinkFile)
		if err != nil || !blInfo.Mode().IsRegular() {
			return "", false
		}
		rawBackLink, err := readFirstLineBounded(backLinkFile, maxGitDirFileBytes)
		if err != nil || rawBackLink == "" {
			return "", false
		}
		backLinkPath := rawBackLink
		if !filepath.IsAbs(backLinkPath) {
			backLinkPath = filepath.Join(resolvedTarget, backLinkPath)
		}
		resolvedBackLink, err := filepath.EvalSymlinks(filepath.Clean(backLinkPath))
		if err != nil {
			return "", false
		}
		if pathKey(filepath.Clean(resolvedBackLink), caseInsensitive) != pathKey(dotGit, caseInsensitive) {
			return "", false
		}
		return mainGitDir, true
	}

	dotGit := filepath.Join(realRepo, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		if os.IsNotExist(err) {
			return realRepo, nil
		}
		return "", fmt.Errorf("stat .git: %w", err)
	}
	gitFilePath := dotGit
	if info.Mode()&os.ModeSymlink != 0 {
		resolvedLink, err := filepath.EvalSymlinks(dotGit)
		if err != nil {
			return "", fmt.Errorf("resolve .git symlink: %w", err)
		}
		resolvedLink = filepath.Clean(resolvedLink)
		if !isDirectAllowedTarget(resolvedLink) {
			return "", fmt.Errorf("rejected .git symlink pointing outside allowed root: %s", resolvedLink)
		}
		targetInfo, err := os.Stat(resolvedLink)
		if err != nil {
			return "", fmt.Errorf("stat .git symlink target: %w", err)
		}
		if targetInfo.IsDir() {
			if err := validateCommonDir(resolvedLink, isDirectAllowedTarget); err != nil {
				return "", err
			}
			return realRepo, nil
		}
		info = targetInfo
		gitFilePath = resolvedLink
	}
	if info.IsDir() {
		if isHardDeniedTarget(dotGit) {
			return "", fmt.Errorf("rejected host hard-denied .git directory: %s", dotGit)
		}
		if err := validateCommonDir(dotGit, isDirectAllowedTarget); err != nil {
			return "", err
		}
		return realRepo, nil
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("unsupported .git file mode: %s", info.Mode())
	}

	line, err := readFirstLineBounded(gitFilePath, maxGitDirFileBytes)
	if err != nil {
		return "", fmt.Errorf("read .git file: %w", err)
	}
	const prefix = "gitdir:"
	if !strings.HasPrefix(strings.ToLower(line), prefix) {
		return "", fmt.Errorf("invalid .git file: missing gitdir directive")
	}
	rawTarget := strings.TrimSpace(line[len(prefix):])
	if rawTarget == "" {
		return "", fmt.Errorf("invalid .git file: empty gitdir target")
	}
	target := rawTarget
	if !filepath.IsAbs(target) {
		target = filepath.Join(realRepo, target)
	}
	resolvedTarget, err := filepath.EvalSymlinks(filepath.Clean(target))
	if err != nil {
		return "", fmt.Errorf("resolve gitdir target %q: %w", rawTarget, err)
	}
	resolvedTarget = filepath.Clean(resolvedTarget)
	targetInfo, err := os.Stat(resolvedTarget)
	if err != nil {
		return "", fmt.Errorf("stat gitdir target %q: %w", rawTarget, err)
	}
	if !targetInfo.IsDir() {
		return "", fmt.Errorf("invalid gitdir target %q: not a directory", rawTarget)
	}

	isAllowedCommon := isDirectAllowedTarget
	if !isDirectAllowedTarget(resolvedTarget) {
		mainGitDir, ok := validateLinkedWorktreeGitDir(resolvedTarget, dotGit)
		if !ok {
			return "", fmt.Errorf("rejected external gitdir target %q (resolved %s)", rawTarget, resolvedTarget)
		}
		isAllowedCommon = func(resolvedCommon string) bool {
			if isDirectAllowedTarget(resolvedCommon) {
				return true
			}
			if isHardDeniedTarget(resolvedCommon) {
				return false
			}
			if !isSameOrUnder(resolvedCommon, mainGitDir, caseInsensitive) {
				return false
			}
			if p != nil && !p.IsPathAllowed(resolvedCommon) {
				return false
			}
			return true
		}
	}

	if err := validateCommonDir(resolvedTarget, isAllowedCommon); err != nil {
		return "", err
	}
	return realRepo, nil
}

func validateCommonDir(gitDir string, isAllowedCommon func(string) bool) error {
	commonFile := filepath.Join(gitDir, "commondir")
	info, err := os.Lstat(commonFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat commondir: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("unsupported commondir file mode: %s", info.Mode())
	}
	rawTarget, err := readFirstLineBounded(commonFile, maxGitDirFileBytes)
	if err != nil {
		return fmt.Errorf("read commondir file: %w", err)
	}
	if rawTarget == "" {
		return fmt.Errorf("invalid commondir file: empty target")
	}
	target := rawTarget
	if !filepath.IsAbs(target) {
		target = filepath.Join(gitDir, target)
	}
	resolvedCommon, err := filepath.EvalSymlinks(filepath.Clean(target))
	if err != nil {
		return fmt.Errorf("resolve commondir target %q: %w", rawTarget, err)
	}
	resolvedCommon = filepath.Clean(resolvedCommon)
	commonInfo, err := os.Stat(resolvedCommon)
	if err != nil {
		return fmt.Errorf("stat commondir target %q: %w", rawTarget, err)
	}
	if !commonInfo.IsDir() {
		return fmt.Errorf("invalid commondir target %q: not a directory", rawTarget)
	}
	if !isAllowedCommon(resolvedCommon) {
		return fmt.Errorf("rejected external commondir target %q (resolved %s)", rawTarget, resolvedCommon)
	}
	return nil
}

func readFirstLineBounded(path string, maxBytes int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r := bufio.NewReader(io.LimitReader(f, maxBytes))
	line, readErr := r.ReadString('\n')
	if readErr != nil && readErr != io.EOF {
		return "", readErr
	}
	return strings.TrimSpace(line), nil
}

// SafeGitCommand validates <repoRoot>/.git and builds an *exec.Cmd with SafeGitArgs,
// SafeGitEnv, GIT_CEILING_DIRECTORIES pinned to filepath.Dir(realRepo), and optional
// controlled caller overrides in extraEnv (e.g. shadow GIT_INDEX_FILE).
func SafeGitCommand(ctx context.Context, repoRoot string, allowedWorktreeRoot string, extraEnv []string, args ...string) (*exec.Cmd, error) {
	return safeGitCommand(ctx, repoRoot, allowedWorktreeRoot, nil, extraEnv, args...)
}

// SafeGitCommand validates <repoRoot>/.git against p and builds a hardened *exec.Cmd.
func (p *Policy) SafeGitCommand(ctx context.Context, repoRoot string, extraEnv []string, args ...string) (*exec.Cmd, error) {
	if p == nil {
		return nil, fmt.Errorf("fspolicy is required")
	}
	return safeGitCommand(ctx, repoRoot, p.WorktreeDir(), p, extraEnv, args...)
}

// SafeGitCommandWithinManagedRoot validates <repoRoot>/.git against p while
// allowing repoRoot to reside inside a verified managed root (such as a Workroom
// worktree under $HOME/.hydra/workroom-worktrees/<roomID>/<mountID>) when
// managedRoot is non-empty. Linked-worktree back-link checks, p.IsPathAllowed
// on mainRepo/.git, commondir validation, and host hard-deny guards remain enforced.
func (p *Policy) SafeGitCommandWithinManagedRoot(ctx context.Context, repoRoot string, managedRoot string, extraEnv []string, args ...string) (*exec.Cmd, error) {
	if p == nil {
		return nil, fmt.Errorf("fspolicy is required")
	}
	allowedRoot := strings.TrimSpace(managedRoot)
	if allowedRoot == "" {
		allowedRoot = p.WorktreeDir()
	}
	return safeGitCommand(ctx, repoRoot, allowedRoot, p, extraEnv, args...)
}

func safeGitCommand(ctx context.Context, repoRoot string, allowedWorktreeRoot string, p *Policy, extraEnv []string, args ...string) (*exec.Cmd, error) {
	realRepo, err := validateGitDir(repoRoot, allowedWorktreeRoot, p)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "git", SafeGitArgs(args...)...)
	cmd.Dir = realRepo
	env := SafeGitEnv(os.Environ())
	if parent := filepath.Dir(realRepo); parent != realRepo {
		env = append(env, "GIT_CEILING_DIRECTORIES="+parent)
	}
	if len(extraEnv) > 0 {
		overrideKeys := make(map[string]struct{}, len(extraEnv))
		for _, kv := range extraEnv {
			if k, _, ok := strings.Cut(kv, "="); ok {
				overrideKeys[strings.ToUpper(k)] = struct{}{}
			}
		}
		filtered := make([]string, 0, len(env)+len(extraEnv))
		for _, kv := range env {
			if k, _, ok := strings.Cut(kv, "="); ok {
				if _, overridden := overrideKeys[strings.ToUpper(k)]; overridden {
					continue
				}
			}
			filtered = append(filtered, kv)
		}
		env = append(filtered, extraEnv...)
	}
	cmd.Env = env
	return cmd, nil
}
