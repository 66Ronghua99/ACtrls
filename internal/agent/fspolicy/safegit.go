package fspolicy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// ValidateGitDir inspects <repoRoot>/.git and rejects external gitdir: escapes
// (or .git symlinks) pointing outside repoRoot and allowedWorktreeRoot.
func ValidateGitDir(repoRoot string, allowedWorktreeRoot string) error {
	rawRepo := strings.TrimSpace(repoRoot)
	if rawRepo == "" {
		return fmt.Errorf("repoRoot is required")
	}
	absRepo, err := filepath.Abs(rawRepo)
	if err != nil {
		return fmt.Errorf("resolve repoRoot: %w", err)
	}
	realRepo, err := filepath.EvalSymlinks(filepath.Clean(absRepo))
	if err != nil {
		return fmt.Errorf("eval repoRoot symlinks: %w", err)
	}
	realRepo = filepath.Clean(realRepo)

	var realWT string
	if rawWT := strings.TrimSpace(allowedWorktreeRoot); rawWT != "" {
		if resolved, err := resolveRootPath(rawWT); err == nil {
			realWT = resolved
		}
	}

	caseInsensitive := runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	isAllowedTarget := func(resolvedTarget string) bool {
		if isSameOrUnder(resolvedTarget, realRepo, caseInsensitive) {
			return true
		}
		if realWT != "" && isSameOrUnder(resolvedTarget, realWT, caseInsensitive) {
			return true
		}
		return false
	}

	dotGit := filepath.Join(realRepo, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat .git: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolvedLink, err := filepath.EvalSymlinks(dotGit)
		if err != nil {
			return fmt.Errorf("resolve .git symlink: %w", err)
		}
		resolvedLink = filepath.Clean(resolvedLink)
		if !isAllowedTarget(resolvedLink) {
			return fmt.Errorf("rejected .git symlink pointing outside allowed root: %s", resolvedLink)
		}
		targetInfo, err := os.Stat(resolvedLink)
		if err != nil {
			return fmt.Errorf("stat .git symlink target: %w", err)
		}
		if targetInfo.IsDir() {
			return nil
		}
		info = targetInfo
	}
	if info.IsDir() {
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("unsupported .git file mode: %s", info.Mode())
	}

	f, err := os.Open(dotGit)
	if err != nil {
		return fmt.Errorf("open .git file: %w", err)
	}
	defer f.Close()

	r := bufio.NewReader(io.LimitReader(f, maxGitDirFileBytes))
	line, readErr := r.ReadString('\n')
	if readErr != nil && readErr != io.EOF {
		return fmt.Errorf("read .git file: %w", readErr)
	}
	line = strings.TrimSpace(line)
	const prefix = "gitdir:"
	if !strings.HasPrefix(strings.ToLower(line), prefix) {
		return fmt.Errorf("invalid .git file: missing gitdir directive")
	}
	rawTarget := strings.TrimSpace(line[len(prefix):])
	if rawTarget == "" {
		return fmt.Errorf("invalid .git file: empty gitdir target")
	}
	target := rawTarget
	if !filepath.IsAbs(target) {
		target = filepath.Join(realRepo, target)
	}
	resolvedTarget, err := filepath.EvalSymlinks(filepath.Clean(target))
	if err != nil {
		return fmt.Errorf("resolve gitdir target %q: %w", rawTarget, err)
	}
	resolvedTarget = filepath.Clean(resolvedTarget)
	if !isAllowedTarget(resolvedTarget) {
		return fmt.Errorf("rejected external gitdir target %q (resolved %s)", rawTarget, resolvedTarget)
	}
	return nil
}

// SafeGitCommand validates <repoRoot>/.git and builds an *exec.Cmd with SafeGitArgs,
// SafeGitEnv, and optional controlled caller overrides in extraEnv (e.g. shadow GIT_INDEX_FILE).
func SafeGitCommand(ctx context.Context, repoRoot string, allowedWorktreeRoot string, extraEnv []string, args ...string) (*exec.Cmd, error) {
	if err := ValidateGitDir(repoRoot, allowedWorktreeRoot); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "git", SafeGitArgs(args...)...)
	cmd.Dir = repoRoot
	env := SafeGitEnv(os.Environ())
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
