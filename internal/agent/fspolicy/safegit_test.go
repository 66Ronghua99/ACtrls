package fspolicy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSafeGitEnvStripsDangerousVarsAndEnforcesPromptGuards(t *testing.T) {
	base := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/Users/dev",
		"GIT_DIR=/tmp/evil-git-dir",
		"GIT_WORK_TREE=/tmp/evil-wt",
		"GIT_INDEX_FILE=/tmp/evil-index",
		"GIT_COMMON_DIR=/tmp/evil-common",
		"GIT_OBJECT_DIRECTORY=/tmp/evil-obj",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=/tmp/evil-alt",
		"GIT_NAMESPACE=evil",
		"GIT_CONFIG_PARAMETERS='core.pager=evil'",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_GLOBAL=/tmp/evil-global",
		"GIT_CONFIG_SYSTEM=/tmp/evil-system",
		"GIT_EXTERNAL_DIFF=/tmp/evil-diff",
		"GIT_EXEC_PATH=/tmp/evil-exec",
		"GIT_CEILING_DIRECTORIES=/tmp/evil-ceiling",
		"GIT_TERMINAL_PROMPT=1",
		"GIT_ASKPASS=/usr/bin/ssh-askpass",
		"CUSTOM_KEEP=ok",
	}

	got := SafeGitEnv(base)
	envMap := make(map[string]string, len(got))
	for _, kv := range got {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("malformed env entry %q", kv)
		}
		envMap[k] = v
	}

	for _, stripped := range []string{
		"GIT_DIR",
		"GIT_WORK_TREE",
		"GIT_INDEX_FILE",
		"GIT_COMMON_DIR",
		"GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_NAMESPACE",
		"GIT_CONFIG_PARAMETERS",
		"GIT_CONFIG_COUNT",
		"GIT_CONFIG_GLOBAL",
		"GIT_CONFIG_SYSTEM",
		"GIT_EXTERNAL_DIFF",
		"GIT_EXEC_PATH",
		"GIT_CEILING_DIRECTORIES",
	} {
		if _, exists := envMap[stripped]; exists {
			t.Fatalf("expected %s to be stripped from SafeGitEnv", stripped)
		}
	}

	if envMap["GIT_TERMINAL_PROMPT"] != "0" {
		t.Fatalf("expected GIT_TERMINAL_PROMPT=0, got %q", envMap["GIT_TERMINAL_PROMPT"])
	}
	if envMap["GIT_ASKPASS"] != "/bin/false" {
		t.Fatalf("expected GIT_ASKPASS=/bin/false, got %q", envMap["GIT_ASKPASS"])
	}
	if envMap["PATH"] != "/usr/bin:/bin" || envMap["CUSTOM_KEEP"] != "ok" {
		t.Fatalf("expected non-git env vars preserved, got %+v", envMap)
	}
}

func TestSafeGitArgsPrependsHardenedFlags(t *testing.T) {
	args := SafeGitArgs("status", "--porcelain")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-c core.fsmonitor=false",
		"-c diff.external=",
		"-c core.hooksPath=/dev/null",
		"-c filter.lfs.clean=",
		"-c filter.lfs.smudge=",
		"-c protocol.ext.allow=never",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("SafeGitArgs missing %q in %q", want, joined)
		}
	}
	if args[len(args)-2] != "status" || args[len(args)-1] != "--porcelain" {
		t.Fatalf("expected trailing args [status --porcelain], got %v", args)
	}
}

func TestValidateGitDirRejectsExternalEscapes(t *testing.T) {
	base := t.TempDir()
	wtRoot := filepath.Join(base, "worktrees")
	outside := filepath.Join(base, "outside-gitdir")
	if err := os.MkdirAll(wtRoot, 0o755); err != nil {
		t.Fatalf("mkdir wtRoot: %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}

	// 1. Repo without .git is valid.
	noGitRepo := filepath.Join(base, "no-git")
	if err := os.MkdirAll(noGitRepo, 0o755); err != nil {
		t.Fatalf("mkdir noGitRepo: %v", err)
	}
	if err := ValidateGitDir(noGitRepo, wtRoot); err != nil {
		t.Fatalf("expected repo without .git to pass, got %v", err)
	}

	// 2. Normal .git directory is valid.
	normalRepo := filepath.Join(base, "normal")
	if err := os.MkdirAll(filepath.Join(normalRepo, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir normal .git: %v", err)
	}
	if err := ValidateGitDir(normalRepo, wtRoot); err != nil {
		t.Fatalf("expected normal .git dir to pass, got %v", err)
	}

	// 3. .git file pointing to internal subdir inside repoRoot is valid.
	internalRepo := filepath.Join(base, "internal-gitfile")
	internalGit := filepath.Join(internalRepo, ".git-meta")
	if err := os.MkdirAll(internalGit, 0o755); err != nil {
		t.Fatalf("mkdir internalGit: %v", err)
	}
	if err := os.WriteFile(filepath.Join(internalRepo, ".git"), []byte("gitdir: .git-meta\n"), 0o644); err != nil {
		t.Fatalf("write internal .git: %v", err)
	}
	if err := ValidateGitDir(internalRepo, wtRoot); err != nil {
		t.Fatalf("expected internal gitdir to pass, got %v", err)
	}

	// 4. .git file pointing inside allowedWorktreeRoot is valid.
	wtRepo := filepath.Join(wtRoot, "repo-a", "tsk-1")
	wtMeta := filepath.Join(wtRoot, "meta", "tsk-1")
	if err := os.MkdirAll(wtRepo, 0o755); err != nil {
		t.Fatalf("mkdir wtRepo: %v", err)
	}
	if err := os.MkdirAll(wtMeta, 0o755); err != nil {
		t.Fatalf("mkdir wtMeta: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtRepo, ".git"), []byte("gitdir: "+wtMeta+"\n"), 0o644); err != nil {
		t.Fatalf("write wt .git: %v", err)
	}
	if err := ValidateGitDir(wtRepo, wtRoot); err != nil {
		t.Fatalf("expected gitdir inside allowedWorktreeRoot to pass, got %v", err)
	}

	// 5. .git file pointing outside (absolute path) MUST be rejected.
	escapeAbsRepo := filepath.Join(base, "escape-abs")
	if err := os.MkdirAll(escapeAbsRepo, 0o755); err != nil {
		t.Fatalf("mkdir escapeAbsRepo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(escapeAbsRepo, ".git"), []byte("gitdir: "+outside+"\n"), 0o644); err != nil {
		t.Fatalf("write escape abs .git: %v", err)
	}
	if err := ValidateGitDir(escapeAbsRepo, wtRoot); err == nil {
		t.Fatalf("expected absolute external gitdir escape to be rejected")
	}

	// 6. .git file pointing outside via relative traversal (../outside-gitdir) MUST be rejected.
	escapeRelRepo := filepath.Join(base, "escape-rel")
	if err := os.MkdirAll(escapeRelRepo, 0o755); err != nil {
		t.Fatalf("mkdir escapeRelRepo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(escapeRelRepo, ".git"), []byte("gitdir: ../outside-gitdir\n"), 0o644); err != nil {
		t.Fatalf("write escape rel .git: %v", err)
	}
	if err := ValidateGitDir(escapeRelRepo, wtRoot); err == nil {
		t.Fatalf("expected relative external gitdir escape to be rejected")
	}

	// 7. .git file pointing via internal symlink to outside MUST be rejected.
	escapeLinkRepo := filepath.Join(base, "escape-link")
	if err := os.MkdirAll(escapeLinkRepo, 0o755); err != nil {
		t.Fatalf("mkdir escapeLinkRepo: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(escapeLinkRepo, ".git-link")); err != nil {
		t.Fatalf("symlink .git-link: %v", err)
	}
	if err := os.WriteFile(filepath.Join(escapeLinkRepo, ".git"), []byte("gitdir: .git-link\n"), 0o644); err != nil {
		t.Fatalf("write escape link .git: %v", err)
	}
	if err := ValidateGitDir(escapeLinkRepo, wtRoot); err == nil {
		t.Fatalf("expected symlinked external gitdir escape to be rejected")
	}

	// 8. .git itself as a symlink to outside MUST be rejected.
	dotGitLinkRepo := filepath.Join(base, "dotgit-symlink")
	if err := os.MkdirAll(dotGitLinkRepo, 0o755); err != nil {
		t.Fatalf("mkdir dotGitLinkRepo: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dotGitLinkRepo, ".git")); err != nil {
		t.Fatalf("symlink .git: %v", err)
	}
	if err := ValidateGitDir(dotGitLinkRepo, wtRoot); err == nil {
		t.Fatalf("expected .git symlink pointing outside to be rejected")
	}

	// 9. Malformed .git file without gitdir: directive MUST be rejected.
	badFileRepo := filepath.Join(base, "bad-gitfile")
	if err := os.MkdirAll(badFileRepo, 0o755); err != nil {
		t.Fatalf("mkdir badFileRepo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(badFileRepo, ".git"), []byte("not-a-gitdir\n"), 0o644); err != nil {
		t.Fatalf("write bad .git: %v", err)
	}
	if err := ValidateGitDir(badFileRepo, wtRoot); err == nil {
		t.Fatalf("expected malformed .git file to be rejected")
	}
}

func TestSafeGitCommandExecutionAndExtraEnv(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not in PATH")
	}

	repo := t.TempDir()
	initCmd := exec.Command("git", "init")
	initCmd.Dir = repo
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, string(out))
	}

	t.Setenv("GIT_CONFIG_GLOBAL", "/nonexistent/evil")
	cmd, err := SafeGitCommand(context.Background(), repo, "", []string{"GIT_INDEX_FILE=" + filepath.Join(repo, ".git", "index")}, "status", "--porcelain")
	if err != nil {
		t.Fatalf("SafeGitCommand: %v", err)
	}
	envMap := make(map[string]string, len(cmd.Env))
	for _, kv := range cmd.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	if _, exists := envMap["GIT_CONFIG_GLOBAL"]; exists {
		t.Fatalf("expected GIT_CONFIG_GLOBAL stripped in SafeGitCommand")
	}
	if envMap["GIT_TERMINAL_PROMPT"] != "0" || envMap["GIT_ASKPASS"] != "/bin/false" {
		t.Fatalf("expected prompt guards set, got prompt=%q askpass=%q", envMap["GIT_TERMINAL_PROMPT"], envMap["GIT_ASKPASS"])
	}
	if envMap["GIT_INDEX_FILE"] != filepath.Join(repo, ".git", "index") {
		t.Fatalf("expected controlled extraEnv override preserved, got %q", envMap["GIT_INDEX_FILE"])
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("SafeGitCommand git status failed: %v (%s)", err, string(out))
	}
}

func TestValidateGitDirRealGitWorktreeAndPolicy(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not in PATH")
	}

	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	workspace := filepath.Join(fakeHome, "workspace")
	mainRepo := filepath.Join(workspace, "main-repo")
	wtDir := filepath.Join(fakeHome, ".hydra", "worktrees")
	wtPath := filepath.Join(wtDir, "repo-key", "tsk-1")

	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatalf("mkdir mainRepo: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
		t.Fatalf("mkdir wtPath parent: %v", err)
	}

	runGit := func(dir string, args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(SafeGitEnv(os.Environ()),
			"GIT_AUTHOR_NAME=Hydra Test",
			"GIT_AUTHOR_EMAIL=test@hydra.local",
			"GIT_COMMITTER_NAME=Hydra Test",
			"GIT_COMMITTER_EMAIL=test@hydra.local",
		)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s failed: %v (%s)", args, dir, err, string(out))
		}
	}

	runGit(mainRepo, "init")
	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit(mainRepo, "add", "README.md")
	runGit(mainRepo, "commit", "-m", "initial")
	runGit(mainRepo, "worktree", "add", "-b", "wt-branch", wtPath)

	// 1. Standalone ValidateGitDir and SafeGitCommand accept real git worktrees.
	if err := ValidateGitDir(wtPath, wtDir); err != nil {
		t.Fatalf("expected real git worktree to pass ValidateGitDir, got %v", err)
	}
	cmd, err := SafeGitCommand(context.Background(), wtPath, wtDir, nil, "status", "--porcelain")
	if err != nil {
		t.Fatalf("SafeGitCommand on real worktree: %v", err)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git status in real worktree failed: %v (%s)", err, string(out))
	}

	// 2. Policy with mainRepo in AllowedRoots and WorktreeDir under ~/.hydra/worktrees accepts real worktree.
	allowedPolicy := New(Options{
		AllowedRoots: []string{workspace},
		HomeDir:      fakeHome,
		WorktreeDir:  wtDir,
	})
	if err := allowedPolicy.ValidateGitDir(wtPath); err != nil {
		t.Fatalf("expected Policy.ValidateGitDir to accept real worktree, got %v", err)
	}
	pCmd, err := allowedPolicy.SafeGitCommand(context.Background(), wtPath, nil, "status", "--porcelain")
	if err != nil {
		t.Fatalf("Policy.SafeGitCommand on real worktree: %v", err)
	}
	if out, err := pCmd.CombinedOutput(); err != nil {
		t.Fatalf("Policy.SafeGitCommand git status failed: %v (%s)", err, string(out))
	}

	// 3. Policy whose AllowedRoots does NOT include mainRepo MUST reject the linked worktree.
	otherWorkspace := filepath.Join(fakeHome, "other-workspace")
	if err := os.MkdirAll(otherWorkspace, 0o755); err != nil {
		t.Fatalf("mkdir otherWorkspace: %v", err)
	}
	restrictedPolicy := New(Options{
		AllowedRoots: []string{otherWorkspace},
		HomeDir:      fakeHome,
		WorktreeDir:  wtDir,
	})
	if err := restrictedPolicy.ValidateGitDir(wtPath); err == nil {
		t.Fatalf("expected Policy.ValidateGitDir to reject worktree pointing outside AllowedRoots")
	}

	// 4. Forged linked worktree pointing into host hard-denied path (~/.ssh/.git/worktrees/evil) MUST be rejected.
	hardDeniedGitDir := filepath.Join(fakeHome, ".ssh", ".git", "worktrees", "evil")
	forgedWT := filepath.Join(wtDir, "repo-key", "forged-ssh")
	if err := os.MkdirAll(hardDeniedGitDir, 0o755); err != nil {
		t.Fatalf("mkdir hardDeniedGitDir: %v", err)
	}
	if err := os.MkdirAll(forgedWT, 0o755); err != nil {
		t.Fatalf("mkdir forgedWT: %v", err)
	}
	if err := os.WriteFile(filepath.Join(forgedWT, ".git"), []byte("gitdir: "+hardDeniedGitDir+"\n"), 0o644); err != nil {
		t.Fatalf("write forged .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hardDeniedGitDir, "gitdir"), []byte(filepath.Join(forgedWT, ".git")+"\n"), 0o644); err != nil {
		t.Fatalf("write forged back-link: %v", err)
	}
	if err := ValidateGitDir(forgedWT, wtDir); err == nil {
		t.Fatalf("expected host hard-denied linked worktree gitdir to be rejected")
	}
	if err := allowedPolicy.ValidateGitDir(forgedWT); err == nil {
		t.Fatalf("expected Policy.ValidateGitDir to reject host hard-denied linked worktree gitdir")
	}

	// 5. External repo's .git/worktrees/<name> whose back-link does NOT point to this repo MUST be rejected.
	spoofRepo := filepath.Join(workspace, "spoof")
	if err := os.MkdirAll(spoofRepo, 0o755); err != nil {
		t.Fatalf("mkdir spoofRepo: %v", err)
	}
	realWTGitDir := filepath.Join(mainRepo, ".git", "worktrees", "tsk-1")
	if err := os.WriteFile(filepath.Join(spoofRepo, ".git"), []byte("gitdir: "+realWTGitDir+"\n"), 0o644); err != nil {
		t.Fatalf("write spoof .git: %v", err)
	}
	if err := allowedPolicy.ValidateGitDir(spoofRepo); err == nil {
		t.Fatalf("expected mismatched back-link gitdir to be rejected")
	}
}

func TestValidateGitDirRejectsCommondirEscapes(t *testing.T) {
	base := t.TempDir()
	outsideCommon := filepath.Join(base, "evil-git-common")
	if err := os.MkdirAll(outsideCommon, 0o755); err != nil {
		t.Fatalf("mkdir outsideCommon: %v", err)
	}

	// 1. Internal gitdir file (.git-meta) with commondir pointing outside MUST be rejected.
	repo1 := filepath.Join(base, "repo-internal-commondir")
	meta1 := filepath.Join(repo1, ".git-meta")
	if err := os.MkdirAll(meta1, 0o755); err != nil {
		t.Fatalf("mkdir meta1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo1, ".git"), []byte("gitdir: .git-meta\n"), 0o644); err != nil {
		t.Fatalf("write repo1 .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(meta1, "commondir"), []byte("../../evil-git-common\n"), 0o644); err != nil {
		t.Fatalf("write repo1 commondir: %v", err)
	}
	if err := ValidateGitDir(repo1, ""); err == nil {
		t.Fatalf("expected external commondir escape from internal gitdir to be rejected")
	}

	// 2. Normal .git directory with commondir pointing outside MUST be rejected.
	repo2 := filepath.Join(base, "repo-dir-commondir")
	gitDir2 := filepath.Join(repo2, ".git")
	if err := os.MkdirAll(gitDir2, 0o755); err != nil {
		t.Fatalf("mkdir gitDir2: %v", err)
	}
	if err := os.WriteFile(filepath.Join(gitDir2, "commondir"), []byte("../../evil-git-common\n"), 0o644); err != nil {
		t.Fatalf("write repo2 commondir: %v", err)
	}
	if err := ValidateGitDir(repo2, ""); err == nil {
		t.Fatalf("expected external commondir escape from .git directory to be rejected")
	}

	// 3. Symlinked commondir file MUST be rejected.
	repo3 := filepath.Join(base, "repo-symlink-commondir")
	gitDir3 := filepath.Join(repo3, ".git")
	if err := os.MkdirAll(gitDir3, 0o755); err != nil {
		t.Fatalf("mkdir gitDir3: %v", err)
	}
	commondirTarget := filepath.Join(base, "commondir-file")
	if err := os.WriteFile(commondirTarget, []byte(".\n"), 0o644); err != nil {
		t.Fatalf("write commondirTarget: %v", err)
	}
	if err := os.Symlink(commondirTarget, filepath.Join(gitDir3, "commondir")); err != nil {
		t.Fatalf("symlink commondir: %v", err)
	}
	if err := ValidateGitDir(repo3, ""); err == nil {
		t.Fatalf("expected symlinked commondir file to be rejected")
	}
}

func TestSafeGitCommandCeilingPreventsParentGitTraversal(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not in PATH")
	}

	base := t.TempDir()
	parentRepo := filepath.Join(base, "parent")
	subDir := filepath.Join(parentRepo, "untracked-sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir subDir: %v", err)
	}

	// Put a real .git in parentRepo.
	initCmd := exec.Command("git", "init")
	initCmd.Dir = parentRepo
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("git init parentRepo: %v (%s)", err, string(out))
	}

	// Ambient GIT_CEILING_DIRECTORIES must be stripped and replaced with filepath.Dir(realSub).
	t.Setenv("GIT_CEILING_DIRECTORIES", "/nonexistent/ceiling")

	cmd, err := SafeGitCommand(context.Background(), subDir, "", nil, "rev-parse", "--git-dir")
	if err != nil {
		t.Fatalf("SafeGitCommand on subDir: %v", err)
	}

	realSub, err := filepath.EvalSymlinks(subDir)
	if err != nil {
		t.Fatalf("EvalSymlinks subDir: %v", err)
	}
	if cmd.Dir != realSub {
		t.Fatalf("expected cmd.Dir canonicalized to %q, got %q", realSub, cmd.Dir)
	}

	envMap := make(map[string]string, len(cmd.Env))
	for _, kv := range cmd.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	wantCeiling := filepath.Dir(realSub)
	if envMap["GIT_CEILING_DIRECTORIES"] != wantCeiling {
		t.Fatalf("expected GIT_CEILING_DIRECTORIES=%q, got %q", wantCeiling, envMap["GIT_CEILING_DIRECTORIES"])
	}

	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("expected git rev-parse in subDir NOT to traverse parent .git, but succeeded with: %s", string(out))
	}

	// Explicit override via extraEnv must still be respected.
	customCeiling := filepath.Dir(wantCeiling)
	cmdOverride, err := SafeGitCommand(context.Background(), subDir, "", []string{"GIT_CEILING_DIRECTORIES=" + customCeiling}, "rev-parse", "--git-dir")
	if err != nil {
		t.Fatalf("SafeGitCommand with explicit ceiling override: %v", err)
	}
	overrideEnv := make(map[string]string, len(cmdOverride.Env))
	for _, kv := range cmdOverride.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			overrideEnv[k] = v
		}
	}
	if overrideEnv["GIT_CEILING_DIRECTORIES"] != customCeiling {
		t.Fatalf("expected extraEnv GIT_CEILING_DIRECTORIES=%q, got %q", customCeiling, overrideEnv["GIT_CEILING_DIRECTORIES"])
	}
}
