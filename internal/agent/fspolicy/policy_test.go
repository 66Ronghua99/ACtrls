package fspolicy

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestHostHardDenyVsRepoHydraBots(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(home, "codes")
	repo := filepath.Join(workspace, "my-repo")
	repoHydraBots := filepath.Join(repo, ".hydra", "bots", "dev-bot")
	if err := os.MkdirAll(repoHydraBots, 0o755); err != nil {
		t.Fatalf("mkdir repo .hydra/bots: %v", err)
	}

	// Create host sensitive directories under $HOME.
	hostSensitive := []string{
		filepath.Join(home, ".hydra"),
		filepath.Join(home, ".actrl"),
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".gnupg"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".kube"),
		filepath.Join(home, ".docker"),
		filepath.Join(home, ".azure"),
		filepath.Join(home, ".config", "gh"),
		filepath.Join(home, ".config", "gcloud"),
		filepath.Join(home, "Library", "Keychains"),
		filepath.Join(home, ".claude"),
		filepath.Join(home, ".codex"),
		filepath.Join(home, ".gemini"),
		filepath.Join(home, ".omp"),
		filepath.Join(home, ".kimi-code"),
	}
	for _, d := range hostSensitive {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// Symlink inside repo pointing to host $HOME/.ssh and $HOME/.hydra.
	linkToHostSSH := filepath.Join(repo, "link-ssh")
	if err := os.Symlink(filepath.Join(home, ".ssh"), linkToHostSSH); err != nil {
		t.Fatalf("symlink ssh: %v", err)
	}
	linkToHostHydra := filepath.Join(repo, "link-hydra")
	if err := os.Symlink(filepath.Join(home, ".hydra"), linkToHostHydra); err != nil {
		t.Fatalf("symlink hydra: %v", err)
	}

	// Even with unrestricted "/" root, host hard-deny paths must be blocked.
	p := New(Options{
		AllowedRoots: []string{string(filepath.Separator)},
		HomeDir:      home,
	})
	if !p.HasUnrestrictedRoot() {
		t.Fatalf("expected HasUnrestrictedRoot() == true for '/'")
	}

	for _, denied := range hostSensitive {
		if p.IsPathAllowed(denied) {
			t.Fatalf("expected host sensitive path %q to be blocked", denied)
		}
		if !p.IsHostHardDenied(denied) {
			t.Fatalf("expected IsHostHardDenied(%q) == true", denied)
		}
	}
	for _, sysPath := range []string{"/etc", "/private/etc", "/proc", "/sys", "/dev", "/var/db", "/private/var/db", "/root", "/private/var/root"} {
		if !p.IsHostHardDenied(sysPath) {
			t.Fatalf("expected IsHostHardDenied(%q) == true", sysPath)
		}
	}
	if p.IsPathAllowed(linkToHostSSH) {
		t.Fatalf("expected symlink to host $HOME/.ssh to be blocked")
	}
	if p.IsPathAllowed(linkToHostHydra) {
		t.Fatalf("expected symlink to host $HOME/.hydra to be blocked")
	}

	// Repo <project>/.hydra/bots/ MUST be allowed!
	if !p.IsPathAllowed(repoHydraBots) {
		t.Fatalf("expected repo .hydra/bots path %q to be allowed", repoHydraBots)
	}
	if p.IsHostHardDenied(repoHydraBots) {
		t.Fatalf("expected IsHostHardDenied(%q) == false for repo .hydra/bots", repoHydraBots)
	}

	// Explicit workspace root policy: HasUnrestrictedRoot() == false, repo allowed, outside blocked.
	pScoped := New(Options{
		AllowedRoots: []string{workspace},
		HomeDir:      home,
	})
	if pScoped.HasUnrestrictedRoot() {
		t.Fatalf("expected HasUnrestrictedRoot() == false for scoped workspace")
	}
	if !pScoped.IsPathAllowed(repoHydraBots) {
		t.Fatalf("expected repo .hydra/bots allowed under scoped workspace")
	}
	outside := t.TempDir()
	if pScoped.IsPathAllowed(outside) {
		t.Fatalf("expected path outside workspace root to be blocked")
	}

	// Empty allowed_roots fails closed.
	pEmpty := New(Options{HomeDir: home})
	if pEmpty.IsPathAllowed(repo) {
		t.Fatalf("expected empty allowed_roots to fail closed")
	}

	// Unset HOME fails closed on sensitive directory segments and subpaths.
	t.Setenv("HOME", "")
	pNoHome := New(Options{AllowedRoots: []string{string(filepath.Separator)}})
	for _, sensitive := range []string{
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".hydra"),
		filepath.Join(home, ".config", "gh"),
	} {
		if pNoHome.IsPathAllowed(sensitive) {
			t.Fatalf("expected %q blocked when HOME is unset", sensitive)
		}
	}
}

func TestIsWorktreePathAllowedGuards(t *testing.T) {
	home := t.TempDir()
	wtDir := filepath.Join(home, ".hydra", "worktrees")
	validWT := filepath.Join(wtDir, "abc123repo", "tsk-001")
	validSub := filepath.Join(validWT, "src", "pkg")
	if err := os.MkdirAll(validSub, 0o755); err != nil {
		t.Fatalf("mkdir validSub: %v", err)
	}

	p := New(Options{
		HomeDir:     home,
		WorktreeDir: wtDir,
	})

	// Valid worktree and subdirectory are allowed (even though wtDir lives under ~/.hydra/worktrees).
	if !p.IsWorktreePathAllowed(validWT) {
		t.Fatalf("expected valid worktree %q allowed", validWT)
	}
	if !p.IsWorktreePathAllowed(validSub) {
		t.Fatalf("expected valid worktree subdir %q allowed", validSub)
	}

	// Pruned / non-existent worktree path (no symlinks) is allowed.
	prunedWT := filepath.Join(wtDir, "abc123repo", "tsk-pruned")
	if !p.IsWorktreePathAllowed(prunedWT) {
		t.Fatalf("expected pruned worktree %q allowed", prunedWT)
	}

	// Fewer than 2 segments (<wt>/<repoKey>) or worktree root itself is rejected.
	if p.IsWorktreePathAllowed(wtDir) {
		t.Fatalf("expected worktree root itself rejected")
	}
	if p.IsWorktreePathAllowed(filepath.Join(wtDir, "abc123repo")) {
		t.Fatalf("expected single-segment worktree path rejected")
	}

	// Sibling sensitive files under ~/.hydra must be rejected.
	if p.IsWorktreePathAllowed(filepath.Join(home, ".hydra", "config.yaml")) {
		t.Fatalf("expected sibling ~/.hydra/config.yaml rejected")
	}

	// Ingress symlink attack: ~/.ssh/link -> wtDir.
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatalf("mkdir .ssh: %v", err)
	}
	sshLink := filepath.Join(sshDir, "wt-link")
	if err := os.Symlink(wtDir, sshLink); err != nil {
		t.Fatalf("symlink .ssh/wt-link: %v", err)
	}
	if p.IsWorktreePathAllowed(filepath.Join(sshLink, "abc123repo", "tsk-001")) {
		t.Fatalf("expected ingress symlink via ~/.ssh to be rejected")
	}

	// Direct symlink base prefix to worktreeDir must be rejected.
	aliasLink := filepath.Join(home, "wt-alias")
	if err := os.Symlink(wtDir, aliasLink); err != nil {
		t.Fatalf("symlink wt-alias: %v", err)
	}
	if p.IsWorktreePathAllowed(filepath.Join(aliasLink, "abc123repo", "tsk-001")) {
		t.Fatalf("expected symlink base prefix to be rejected")
	}

	// Sensitive directory segments inside worktree must be rejected.
	for _, badSeg := range []string{".ssh", ".hydra", ".actrl", ".aws"} {
		badDir := filepath.Join(validWT, badSeg)
		if err := os.MkdirAll(badDir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", badDir, err)
		}
		if p.IsWorktreePathAllowed(badDir) {
			t.Fatalf("expected sensitive segment %q inside worktree to be rejected", badDir)
		}
	}

	// Multi-segment denied subpaths inside worktree must be rejected.
	for _, sub := range []string{".config/gh", ".config/gcloud", "Library/Keychains"} {
		badSub := filepath.Join(validWT, filepath.FromSlash(sub))
		if err := os.MkdirAll(badSub, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", badSub, err)
		}
		if p.IsWorktreePathAllowed(badSub) {
			t.Fatalf("expected denied subpath %q inside worktree to be rejected", badSub)
		}
	}

	// Dangling symlink inside worktree must be rejected.
	dangling := filepath.Join(validWT, "dangling-link")
	if err := os.Symlink(filepath.Join(home, "does-not-exist"), dangling); err != nil {
		t.Fatalf("symlink dangling: %v", err)
	}
	if p.IsWorktreePathAllowed(dangling) {
		t.Fatalf("expected dangling symlink inside worktree to be rejected")
	}

	// Symlink escape inside worktree pointing outside must be rejected.
	outside := t.TempDir()
	escape := filepath.Join(validWT, "escape-link")
	if err := os.Symlink(outside, escape); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}
	if p.IsWorktreePathAllowed(escape) {
		t.Fatalf("expected symlink escape inside worktree to be rejected")
	}
}

func TestSecretDenyGlobsMergeValidateAndMatching(t *testing.T) {
	defaults := DefaultSecretDenyGlobs()
	defSet := make(map[string]bool, len(defaults))
	for _, g := range defaults {
		defSet[g] = true
	}
	for _, want := range []string{
		".env*", "*.pem", "*.key", "*.p12", "*.pfx",
		"id_rsa*", "id_ed25519*",
		".git/config", "*.tfvars", "terraform.tfstate*",
		".pgpass", ".my.cnf", "config.local.yaml",
		"*.p8", "*.jks", "*.kdbx",
		"kubeconfig*", "credentials.yaml", "credentials.yml",
	} {
		if !defSet[want] {
			t.Fatalf("DefaultSecretDenyGlobs() missing %q", want)
		}
	}

	// ValidateSecretDenyGlobs rejects malformed patterns and control characters.
	if err := ValidateSecretDenyGlobs([]string{"*.secret", "secrets/*.yaml"}); err != nil {
		t.Fatalf("expected valid globs to pass, got %v", err)
	}
	for _, bad := range []string{"[unclosed", "bad\\", "foo\nbar", "foo\x00bar"} {
		if err := ValidateSecretDenyGlobs([]string{bad}); err == nil {
			t.Fatalf("expected ValidateSecretDenyGlobs(%q) to fail", bad)
		}
	}

	// MergeSecretDenyGlobs merges additively onto defaults and reports dropped malformed globs.
	merged, dropped := MergeSecretDenyGlobs([]string{"*.custom-secret", "[bad-glob", ".env*"})
	if len(dropped) != 1 || dropped[0] != "[bad-glob" {
		t.Fatalf("expected dropped=[[bad-glob], got %v", dropped)
	}
	mergedSet := make(map[string]bool, len(merged))
	for _, g := range merged {
		mergedSet[g] = true
	}
	if !mergedSet["*.custom-secret"] || !mergedSet[".git/config"] || !mergedSet[".env*"] {
		t.Fatalf("expected additive merge with defaults + valid user globs, got %v", merged)
	}

	p := New(Options{
		SecretDenyGlobs: []string{"*.custom-secret"},
	})
	for _, secret := range []string{
		".env",
		".env.production",
		"sub/.env.local",
		".git/config",
		"nested/.git/config",
		"infra/prod.tfvars",
		"terraform.tfstate",
		"terraform.tfstate.backup",
		".pgpass",
		".my.cnf",
		"config.local.yaml",
		"certs/AuthKey.p8",
		"keystore.jks",
		"vault.kdbx",
		"kubeconfig-prod",
		"credentials.yaml",
		"credentials.yml",
		"app.custom-secret",
	} {
		if !p.IsSecretPath(secret) {
			t.Fatalf("expected IsSecretPath(%q) == true", secret)
		}
	}
	for _, benign := range []string{
		"main.go",
		"README.md",
		".hydra/bots/dev-bot/SOUL.md",
		"config.yaml",
		"git/config.go",
	} {
		if p.IsSecretPath(benign) {
			t.Fatalf("expected IsSecretPath(%q) == false", benign)
		}
	}

	// Case-insensitive matching on macOS/Windows.
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		for _, upper := range []string{".ENV", ".GIT/CONFIG", "CONFIG.LOCAL.YAML", "Prod.TFVARS"} {
			if !p.IsSecretPath(upper) {
				t.Fatalf("expected case-insensitive IsSecretPath(%q) == true on %s", upper, runtime.GOOS)
			}
		}
	}

	// WithExtraSecretGlobs does not mutate base policy.
	p2 := p.WithExtraSecretGlobs([]string{"*.extra-only"})
	if p.IsSecretPath("foo.extra-only") {
		t.Fatalf("WithExtraSecretGlobs mutated base policy")
	}
	if !p2.IsSecretPath("foo.extra-only") || !p2.IsSecretPath(".git/config") {
		t.Fatalf("WithExtraSecretGlobs copy missing expected globs")
	}
}

func TestIsSecretFileSymlinksAndDanglingHopOverflowFailsClosed(t *testing.T) {
	root := t.TempDir()
	p := New(Options{
		AllowedRoots: []string{root},
		HomeDir:      t.TempDir(),
	})

	normalFile := filepath.Join(root, "main.go")
	if err := os.WriteFile(normalFile, []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	if p.IsSecretFile(normalFile, root) {
		t.Fatalf("expected normal file main.go not to be secret")
	}

	// Symlink pointing to .env must be detected as secret.
	envFile := filepath.Join(root, ".env")
	if err := os.WriteFile(envFile, []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	linkToEnv := filepath.Join(root, "innocent.txt")
	if err := os.Symlink(envFile, linkToEnv); err != nil {
		t.Fatalf("symlink to .env: %v", err)
	}
	if !p.IsSecretFile(linkToEnv, root) {
		t.Fatalf("expected symlink to .env to be secret")
	}

	// Symlink pointing to .git/config must be detected as secret.
	gitDir := filepath.Join(root, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	gitCfg := filepath.Join(gitDir, "config")
	if err := os.WriteFile(gitCfg, []byte("[core]\n"), 0o644); err != nil {
		t.Fatalf("write .git/config: %v", err)
	}
	linkToGitCfg := filepath.Join(root, "git-cfg-link")
	if err := os.Symlink(gitCfg, linkToGitCfg); err != nil {
		t.Fatalf("symlink .git/config: %v", err)
	}
	if !p.IsSecretFile(linkToGitCfg, root) {
		t.Fatalf("expected symlink to .git/config to be secret")
	}

	// Dangling symlink chain exceeding 16 hops MUST fail closed (return true).
	chainDir := filepath.Join(root, "chain")
	if err := os.MkdirAll(chainDir, 0o755); err != nil {
		t.Fatalf("mkdir chain: %v", err)
	}
	target := filepath.Join(chainDir, "missing-leaf.txt")
	for i := 18; i >= 0; i-- {
		linkPath := filepath.Join(chainDir, fmt.Sprintf("hop-%02d", i))
		if err := os.Symlink(target, linkPath); err != nil {
			t.Fatalf("symlink hop %d: %v", i, err)
		}
		target = linkPath
	}
	if !p.IsSecretFile(target, root) {
		t.Fatalf("expected dangling symlink chain >16 hops to fail closed (IsSecretFile == true)")
	}
	if !p.IsHostHardDenied(target) {
		t.Fatalf("expected dangling symlink chain >16 hops to fail closed (IsHostHardDenied == true)")
	}

	// Symlink cycle (a -> b -> a) MUST fail closed.
	loopA := filepath.Join(chainDir, "loop-a")
	loopB := filepath.Join(chainDir, "loop-b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatalf("symlink loopA: %v", err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatalf("symlink loopB: %v", err)
	}
	if !p.IsSecretFile(loopA, root) {
		t.Fatalf("expected symlink cycle to fail closed (IsSecretFile == true)")
	}
}

func TestIsSecretFileMultiSegmentWhenRootEmptyOrOutsideRoot(t *testing.T) {
	base := t.TempDir()
	repoA := filepath.Join(base, "repoA")
	repoB := filepath.Join(base, "repoB")
	if err := os.MkdirAll(filepath.Join(repoA), 0o755); err != nil {
		t.Fatalf("mkdir repoA: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(repoB, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir repoB/.git: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(repoB, ".env.d"), 0o755); err != nil {
		t.Fatalf("mkdir repoB/.env.d: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(base, "secrets"), 0o755); err != nil {
		t.Fatalf("mkdir secrets: %v", err)
	}

	gitCfgB := filepath.Join(repoB, ".git", "config")
	if err := os.WriteFile(gitCfgB, []byte("[core]\n"), 0o644); err != nil {
		t.Fatalf("write repoB/.git/config: %v", err)
	}
	envDirToken := filepath.Join(repoB, ".env.d", "token.txt")
	if err := os.WriteFile(envDirToken, []byte("tok\n"), 0o600); err != nil {
		t.Fatalf("write repoB/.env.d/token.txt: %v", err)
	}
	secretAPIYaml := filepath.Join(base, "secrets", "api.yaml")
	if err := os.WriteFile(secretAPIYaml, []byte("key: val\n"), 0o600); err != nil {
		t.Fatalf("write secrets/api.yaml: %v", err)
	}
	normalFile := filepath.Join(repoB, "main.go")
	if err := os.WriteFile(normalFile, []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}

	p := New(Options{
		AllowedRoots:    []string{base},
		SecretDenyGlobs: []string{"secrets/*.yaml"},
		HomeDir:         t.TempDir(),
	})

	// 1. Empty root must still evaluate multi-segment globs and secret parent segments.
	if !p.IsSecretFile(gitCfgB, "") {
		t.Fatalf("expected IsSecretFile(%q, \"\") == true for .git/config", gitCfgB)
	}
	if !p.IsSecretFile(envDirToken, "") {
		t.Fatalf("expected IsSecretFile(%q, \"\") == true for .env.d/token.txt", envDirToken)
	}
	if !p.IsSecretFile(secretAPIYaml, "") {
		t.Fatalf("expected IsSecretFile(%q, \"\") == true for user glob secrets/*.yaml", secretAPIYaml)
	}
	if p.IsSecretFile(normalFile, "") {
		t.Fatalf("expected IsSecretFile(%q, \"\") == false for normal file", normalFile)
	}

	// 2. Cross-repo symlinks resolving outside root=repoA must still match multi-segment globs.
	linkToGitCfgB := filepath.Join(repoA, "link-git-cfg")
	if err := os.Symlink(gitCfgB, linkToGitCfgB); err != nil {
		t.Fatalf("symlink to repoB/.git/config: %v", err)
	}
	if !p.IsSecretFile(linkToGitCfgB, repoA) {
		t.Fatalf("expected cross-repo symlink to repoB/.git/config to be secret under root=repoA")
	}

	linkToEnvDir := filepath.Join(repoA, "link-env-token")
	if err := os.Symlink(envDirToken, linkToEnvDir); err != nil {
		t.Fatalf("symlink to repoB/.env.d/token.txt: %v", err)
	}
	if !p.IsSecretFile(linkToEnvDir, repoA) {
		t.Fatalf("expected cross-repo symlink to .env.d/token.txt to be secret under root=repoA")
	}

	linkToSecretYaml := filepath.Join(repoA, "link-api-yaml")
	if err := os.Symlink(secretAPIYaml, linkToSecretYaml); err != nil {
		t.Fatalf("symlink to secrets/api.yaml: %v", err)
	}
	if !p.IsSecretFile(linkToSecretYaml, repoA) {
		t.Fatalf("expected cross-repo symlink to secrets/api.yaml to be secret under root=repoA")
	}
}

func TestRelUnderRootCaseInsensitiveAndEscapeRejection(t *testing.T) {
	if rel, ok := relUnderRoot("/tmp/MyRepo", "/tmp/myrepo/.git/config", true); !ok || rel != filepath.FromSlash(".git/config") {
		t.Fatalf("expected case-insensitive relUnderRoot=.git/config, got (%q, %v)", rel, ok)
	}
	if rel, ok := relUnderRoot("/tmp/MyRepo", "/tmp/myrepo/.git/config", false); ok {
		t.Fatalf("expected case-sensitive relUnderRoot to reject differing casing, got (%q, %v)", rel, ok)
	}
	if rel, ok := relUnderRoot("/tmp/MyRepo", "/tmp/myrepo", true); !ok || rel != "." {
		t.Fatalf("expected equal path relUnderRoot=(\".\", true), got (%q, %v)", rel, ok)
	}
	if rel, ok := relUnderRoot("/tmp/MyRepo", "/tmp/myrepo2/file.txt", true); ok {
		t.Fatalf("expected sibling prefix to be rejected, got (%q, %v)", rel, ok)
	}
	if rel, ok := relUnderRoot("/tmp/MyRepo", "/tmp/other/file.txt", true); ok {
		t.Fatalf("expected outside path to be rejected, got (%q, %v)", rel, ok)
	}
	if rel, ok := relUnderRoot("", "/tmp/myrepo/a", true); ok {
		t.Fatalf("expected empty root to be rejected, got (%q, %v)", rel, ok)
	}
}

func TestIsSecretFileCaseInsensitiveRootPrefixMismatch(t *testing.T) {
	base := t.TempDir()
	repoUpper := filepath.Join(base, "MyRepo")
	repoLower := filepath.Join(base, "myrepo")

	if err := os.MkdirAll(filepath.Join(repoUpper, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(repoUpper, ".env.d"), 0o755); err != nil {
		t.Fatalf("mkdir .env.d: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(repoUpper, "secrets"), 0o755); err != nil {
		t.Fatalf("mkdir secrets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoUpper, ".git", "config"), []byte("[core]\n"), 0o644); err != nil {
		t.Fatalf("write .git/config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoUpper, ".env.d", "token.txt"), []byte("secret\n"), 0o600); err != nil {
		t.Fatalf("write .env.d/token.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoUpper, "secrets", "api.yaml"), []byte("k: v\n"), 0o600); err != nil {
		t.Fatalf("write secrets/api.yaml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoUpper, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}

	p := New(Options{
		AllowedRoots:    []string{base},
		SecretDenyGlobs: []string{"secrets/*.yaml"},
		HomeDir:         t.TempDir(),
	})
	// Force caseInsensitive=true so this regression is also exercised on Linux CI,
	// while native darwin/windows runs with caseInsensitive=true by default.
	p.caseInsensitive = true

	secretRelPaths := []string{
		filepath.Join(".git", "config"),
		filepath.Join(".env.d", "token.txt"),
		filepath.Join("secrets", "api.yaml"),
	}
	for _, rel := range secretRelPaths {
		if !p.IsSecretFile(filepath.Join(repoLower, rel), repoUpper) {
			t.Fatalf("expected IsSecretFile(%q, %q) == true when root prefix casing differs", filepath.Join(repoLower, rel), repoUpper)
		}
		if !p.IsSecretFile(filepath.Join(repoUpper, rel), repoLower) {
			t.Fatalf("expected IsSecretFile(%q, %q) == true when absPath prefix casing differs", filepath.Join(repoUpper, rel), repoLower)
		}
	}
	if p.IsSecretFile(filepath.Join(repoLower, "main.go"), repoUpper) {
		t.Fatalf("expected benign main.go not to be flagged as secret with differing root prefix casing")
	}

	// On case-insensitive platforms (macOS/Windows), verify with an unmodified default Policy.
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		pNative := New(Options{
			AllowedRoots:    []string{base},
			SecretDenyGlobs: []string{"secrets/*.yaml"},
			HomeDir:         t.TempDir(),
		})
		for _, rel := range secretRelPaths {
			if !pNative.IsSecretFile(filepath.Join(repoLower, rel), repoUpper) {
				t.Fatalf("native %s: expected IsSecretFile(%q, %q) == true", runtime.GOOS, filepath.Join(repoLower, rel), repoUpper)
			}
		}
		if pNative.IsSecretFile(filepath.Join(repoLower, "main.go"), repoUpper) {
			t.Fatalf("native %s: expected main.go not to be secret", runtime.GOOS)
		}
	}
}
