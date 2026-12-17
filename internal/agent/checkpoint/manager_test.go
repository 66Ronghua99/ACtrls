package checkpoint

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
)

func newTestGuard(t *testing.T, allowedRoots []string) *guard.Guard {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	cfg := &config.Config{
		MachineID:    "m-test",
		OwnerPubKey:  base64.StdEncoding.EncodeToString(pub),
		Mode:         config.ModeControl,
		AllowedRoots: allowedRoots,
		EnabledCLIs:  []string{"codex", "agy"},
	}
	g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}
	return g
}

func defaultTestCfg() config.EffectiveCheckpointConfig {
	return config.EffectiveCheckpointConfig{
		Enabled:       true,
		MaxFiles:      1000,
		MaxMB:         50,
		TimeoutSec:    10,
		MaxPerSession: 50,
	}
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("MkdirAll %s: %v", p, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile %s: %v", p, err)
	}
}

func readFileStr(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("ReadFile %s: %v", p, err)
	}
	return string(b)
}

func TestNonGitDirectoryLifecycleAndIgnoredFilesPreserved(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "plain-project")
	cpRoot := filepath.Join(root, "checkpoints")
	writeFile(t, filepath.Join(proj, "main.go"), "package main\nfunc main() { println(\"v1\") }\n")
	writeFile(t, filepath.Join(proj, "keep.txt"), "original\n")
	writeFile(t, filepath.Join(proj, ".env"), "API_KEY=super-secret-1\n")
	writeFile(t, filepath.Join(proj, "node_modules", "pkg", "index.js"), "module.exports = 1;\n")

	g := newTestGuard(t, []string{root})
	mgr := NewManager(cpRoot, defaultTestCfg(), g, nil)
	ctx := context.Background()

	// Capture v1 on non-Git folder.
	treeV1, unavail, err := mgr.Capture(ctx, proj, "cp-v1")
	if err != nil || unavail != "" || len(treeV1) != 40 {
		t.Fatalf("Capture v1 failed: sha=%q unavail=%q err=%v", treeV1, unavail, err)
	}
	// Must NOT create .git inside project directory.
	if _, err := os.Stat(filepath.Join(proj, ".git")); !os.IsNotExist(err) {
		t.Fatalf("expected no .git inside non-git project, stat err=%v", err)
	}

	// Mutate workspace: edit main.go, delete keep.txt, add extra/new.go, modify .env & node_modules.
	writeFile(t, filepath.Join(proj, "main.go"), "package main\nfunc main() { println(\"v2-broken\") }\n")
	if err := os.Remove(filepath.Join(proj, "keep.txt")); err != nil {
		t.Fatalf("remove keep.txt: %v", err)
	}
	writeFile(t, filepath.Join(proj, "extra", "new.go"), "package extra\n")
	writeFile(t, filepath.Join(proj, ".env"), "API_KEY=super-secret-2\n")
	writeFile(t, filepath.Join(proj, "node_modules", "pkg", "index.js"), "module.exports = 2;\n")

	// Diff preview must list main.go, keep.txt, extra/new.go, and NEVER mention .env or node_modules.
	diffResp, err := mgr.DiffToWorkingTree(ctx, proj, treeV1)
	if err != nil || !diffResp.Available {
		t.Fatalf("DiffToWorkingTree: %+v err=%v", diffResp, err)
	}
	if len(diffResp.Files) != 3 {
		t.Fatalf("expected 3 changed files, got %+v", diffResp.Files)
	}
	if strings.Contains(diffResp.Diff, "super-secret") || strings.Contains(diffResp.Diff, "node_modules") {
		t.Fatalf("diff leaked ignored/secret content:\n%s", diffResp.Diff)
	}

	// Restore to v1 -> code restored, extra/new.go & empty extra/ removed, .env & node_modules untouched!
	preRestoreSHA, changes, err := mgr.Restore(ctx, proj, treeV1, "pre-restore-1")
	if err != nil || len(preRestoreSHA) != 40 || len(changes) != 3 {
		t.Fatalf("Restore v1 failed: sha=%q changes=%+v err=%v", preRestoreSHA, changes, err)
	}
	if got := readFileStr(t, filepath.Join(proj, "main.go")); !strings.Contains(got, "v1") {
		t.Fatalf("main.go not restored: %q", got)
	}
	if got := readFileStr(t, filepath.Join(proj, "keep.txt")); got != "original\n" {
		t.Fatalf("keep.txt not restored: %q", got)
	}
	if _, err := os.Stat(filepath.Join(proj, "extra", "new.go")); !os.IsNotExist(err) {
		t.Fatalf("extra/new.go should have been deleted on restore")
	}
	if _, err := os.Stat(filepath.Join(proj, "extra")); !os.IsNotExist(err) {
		t.Fatalf("empty parent dir extra/ should have been pruned on restore")
	}
	if got := readFileStr(t, filepath.Join(proj, ".env")); got != "API_KEY=super-secret-2\n" {
		t.Fatalf(".env was mutated by restore: %q", got)
	}
	if got := readFileStr(t, filepath.Join(proj, "node_modules", "pkg", "index.js")); got != "module.exports = 2;\n" {
		t.Fatalf("node_modules was mutated by restore: %q", got)
	}

	// Undo restore using preRestoreSHA -> v2 state comes back cleanly.
	_, _, err = mgr.Restore(ctx, proj, preRestoreSHA, "pre-restore-2")
	if err != nil {
		t.Fatalf("undo restore failed: %v", err)
	}
	if got := readFileStr(t, filepath.Join(proj, "main.go")); !strings.Contains(got, "v2-broken") {
		t.Fatalf("undo restore did not bring back v2: %q", got)
	}
	if got := readFileStr(t, filepath.Join(proj, "extra", "new.go")); got != "package extra\n" {
		t.Fatalf("undo restore did not bring back extra/new.go: %q", got)
	}
}

func TestRealGitRepoAndNestedRepoIsolationAndEnvSanitization(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "git-project")
	cpRoot := filepath.Join(root, "checkpoints")
	writeFile(t, filepath.Join(proj, "app.txt"), "committed-v1\n")

	runGitCmd := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGitCmd(proj, "init")
	runGitCmd(proj, "add", ".")
	runGitCmd(proj, "commit", "-m", "init")
	origHead := runGitCmd(proj, "rev-parse", "HEAD")

	// Add a nested sub-repo inside proj to verify nested .git isolation.
	sub := filepath.Join(proj, "vendor-sub")
	writeFile(t, filepath.Join(sub, "sub.txt"), "sub-v1\n")
	runGitCmd(sub, "init")
	runGitCmd(sub, "add", ".")
	runGitCmd(sub, "commit", "-m", "sub init")

	// Pollute inherited GIT_* environment variables to prove strict env isolation.
	t.Setenv("GIT_DIR", "/nonexistent/bad-git-dir")
	t.Setenv("GIT_WORK_TREE", "/nonexistent/bad-work-tree")
	t.Setenv("GIT_INDEX_FILE", "/nonexistent/bad-index")

	g := newTestGuard(t, []string{root})
	mgr := NewManager(cpRoot, defaultTestCfg(), g, nil)
	ctx := context.Background()

	sha1, unavail, err := mgr.Capture(ctx, proj, "g1")
	if err != nil || unavail != "" || len(sha1) != 40 {
		t.Fatalf("Capture on git repo failed: sha=%q unavail=%q err=%v", sha1, unavail, err)
	}
	writeFile(t, filepath.Join(proj, "app.txt"), "dirty-v2\n")
	if _, _, err := mgr.Restore(ctx, proj, sha1, "g1-undo"); err != nil {
		t.Fatalf("Restore on git repo failed: %v", err)
	}
	if got := readFileStr(t, filepath.Join(proj, "app.txt")); got != "committed-v1\n" {
		t.Fatalf("expected app.txt restored, got %q", got)
	}

	// Clear polluted env before checking real project git HEAD.
	t.Setenv("GIT_DIR", "")
	t.Setenv("GIT_WORK_TREE", "")
	t.Setenv("GIT_INDEX_FILE", "")
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = proj
	cmd.Env = fspolicy.SafeGitEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != origHead {
		t.Fatalf("project git HEAD changed or broken: got=%q want=%q err=%v", string(out), origHead, err)
	}
	// Nested sub-repo must remain untouched.
	if got := readFileStr(t, filepath.Join(sub, "sub.txt")); got != "sub-v1\n" {
		t.Fatalf("nested sub-repo touched: %q", got)
	}
}

func TestGuardsAndConcurrency(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	cpRoot := filepath.Join(root, "checkpoints")
	writeFile(t, filepath.Join(proj, "a.txt"), "1")
	writeFile(t, filepath.Join(proj, "b.txt"), "2")
	writeFile(t, filepath.Join(proj, "c.txt"), "3")

	g := newTestGuard(t, []string{root})
	ctx := context.Background()

	// 1. Disabled config skips cleanly.
	disabledCfg := defaultTestCfg()
	disabledCfg.Enabled = false
	disabledMgr := NewManager(cpRoot, disabledCfg, g, nil)
	sha, reason, err := disabledMgr.Capture(ctx, proj, "x1")
	if err != nil || sha != "" || reason == "" {
		t.Fatalf("expected disabled skip, got sha=%q reason=%q err=%v", sha, reason, err)
	}

	// 2. MaxFiles cap skips gracefully without error.
	capCfg := defaultTestCfg()
	capCfg.MaxFiles = 2
	capMgr := NewManager(cpRoot, capCfg, g, nil)
	sha, reason, err = capMgr.Capture(ctx, proj, "x2")
	if err != nil || sha != "" || !strings.Contains(reason, "checkpoint limit") {
		t.Fatalf("expected max_files skip, got sha=%q reason=%q err=%v", sha, reason, err)
	}

	// 3. $HOME and / are rejected.
	mgr := NewManager(cpRoot, defaultTestCfg(), g, nil)
	if sha, reason, err := mgr.Capture(ctx, "/", "root-ref"); err != nil || sha != "" || reason == "" {
		t.Fatalf("expected root path rejected, got sha=%q reason=%q err=%v", sha, reason, err)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if sha, reason, err := mgr.Capture(ctx, home, "home-ref"); err != nil || sha != "" || reason == "" {
			t.Fatalf("expected $HOME rejected, got sha=%q reason=%q err=%v", sha, reason, err)
		}
	}

	// 4. Symlink directory traversal check on restore target.
	outside := t.TempDir()
	symDir := filepath.Join(proj, "escape")
	if err := os.Symlink(outside, symDir); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	canonicalProj, _ := filepath.EvalSymlinks(proj)
	if _, err := verifySafeRestoreTarget(canonicalProj, "escape/pwned.txt"); err == nil {
		t.Fatalf("expected symlink escape refused")
	}

	// 5. Concurrent captures serialize cleanly under -race.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			s, r, e := mgr.Capture(ctx, proj, "conc-"+string(rune('a'+idx)))
			if e != nil || r != "" || len(s) != 40 {
				t.Errorf("concurrent capture %d failed: sha=%q reason=%q err=%v", idx, s, r, e)
			}
		}(i)
	}
	wg.Wait()

	// 6. DeleteRefs removes pinned refs safely.
	mgr.DeleteRefs(ctx, proj, []string{"conc-a", "conc-b"})

	// 7. Case-insensitive glob generation covers mixed-case secret filenames on case-sensitive filesystems.
	if got := toCaseInsensitiveExcludeGlob(".env*"); got != ".[eE][nN][vV]*" {
		t.Fatalf("unexpected case-insensitive glob for .env*: %q", got)
	}
	if got := toCaseInsensitiveExcludeGlob("*.pem"); got != "*.[pP][eE][mM]" {
		t.Fatalf("unexpected case-insensitive glob for *.pem: %q", got)
	}
}

func TestFailClosedWhenGuardNil(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	cpRoot := filepath.Join(root, "checkpoints")
	writeFile(t, filepath.Join(proj, "main.go"), "package main\n")

	mgr := NewManager(cpRoot, defaultTestCfg(), nil, nil)
	ctx := context.Background()

	sha, reason, err := mgr.Capture(ctx, proj, "nil-guard-ref")
	if err != nil || sha != "" || !strings.Contains(reason, "guard") {
		t.Fatalf("expected nil guard Capture to fail closed, got sha=%q reason=%q err=%v", sha, reason, err)
	}

	dummySHA := strings.Repeat("a", 40)
	diffResp, err := mgr.DiffToWorkingTree(ctx, proj, dummySHA)
	if err != nil || diffResp == nil || diffResp.Available || !strings.Contains(diffResp.Reason, "guard") {
		t.Fatalf("expected nil guard DiffToWorkingTree to fail closed, got resp=%+v err=%v", diffResp, err)
	}

	if _, _, err := mgr.Restore(ctx, proj, dummySHA, "pre-restore"); err == nil || !strings.Contains(err.Error(), "guard") {
		t.Fatalf("expected nil guard Restore to return error, got %v", err)
	}
}

func TestGitignoreNegationCannotLeakSecretsIntoShadowIndex(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	cpRoot := filepath.Join(root, "checkpoints")

	// A .gitignore with !.env would bypass `git add -A` + info/exclude.
	writeFile(t, filepath.Join(proj, ".gitignore"), "*\n!.env\n!.env.local\n!main.go\n")
	writeFile(t, filepath.Join(proj, ".env"), "DB_PASSWORD=top-secret-v1\n")
	writeFile(t, filepath.Join(proj, ".env.local"), "API_TOKEN=secret-local-v1\n")
	writeFile(t, filepath.Join(proj, "custom.secret"), "CUSTOM_KEY=secret-custom\n")
	writeFile(t, filepath.Join(proj, "main.go"), "package main\nfunc main() {}\n")

	// Also add a symlink inside proj pointing to an outside file to verify symlink skipping.
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "outside.txt"), "outside-content\n")
	if err := os.Symlink(filepath.Join(outside, "outside.txt"), filepath.Join(proj, "link.txt")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	g := newTestGuard(t, []string{root})
	mgr := NewManager(cpRoot, defaultTestCfg(), g, []string{"*.secret"})
	ctx := context.Background()

	sha1, unavail, err := mgr.Capture(ctx, proj, "neg-1")
	if err != nil || unavail != "" || len(sha1) != 40 {
		t.Fatalf("Capture failed: sha=%q unavail=%q err=%v", sha1, unavail, err)
	}

	// Inspect the actual shadow tree to confirm neither secrets nor symlinks were staged.
	canonicalProj, err := filepath.EvalSymlinks(proj)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	shadowDir := mgr.shadowDirFor(canonicalProj)
	out, err := mgr.runGit(ctx, canonicalProj, shadowDir, "", "", nil, "ls-tree", "-r", "--name-only", sha1)
	if err != nil {
		t.Fatalf("ls-tree: %v", err)
	}
	treeListing := string(out)
	for _, forbidden := range []string{".env", ".env.local", "custom.secret", "link.txt"} {
		if strings.Contains(treeListing, forbidden) {
			t.Fatalf("shadow tree leaked forbidden entry %q:\n%s", forbidden, treeListing)
		}
	}
	if !strings.Contains(treeListing, "main.go") {
		t.Fatalf("expected main.go in shadow tree, got:\n%s", treeListing)
	}

	// Mutate .env and main.go; diff must never include .env, restore must leave .env untouched.
	writeFile(t, filepath.Join(proj, ".env"), "DB_PASSWORD=top-secret-v2\n")
	writeFile(t, filepath.Join(proj, "main.go"), "package main\nfunc main() { println(2) }\n")

	diffResp, err := mgr.DiffToWorkingTree(ctx, proj, sha1)
	if err != nil || !diffResp.Available {
		t.Fatalf("DiffToWorkingTree: %+v err=%v", diffResp, err)
	}
	if strings.Contains(diffResp.Diff, "DB_PASSWORD") || strings.Contains(diffResp.Diff, ".env") {
		t.Fatalf("diff leaked .env:\n%s", diffResp.Diff)
	}
	if _, _, err := mgr.Restore(ctx, proj, sha1, "neg-undo"); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got := readFileStr(t, filepath.Join(proj, ".env")); got != "DB_PASSWORD=top-secret-v2\n" {
		t.Fatalf(".env was overwritten by restore: %q", got)
	}
}

func TestEmptyProjectAndMaxBytesCapAndShadowIndexIsolation(t *testing.T) {
	root := t.TempDir()
	cpRoot := filepath.Join(root, "checkpoints")
	g := newTestGuard(t, []string{root})
	ctx := context.Background()

	// 1. Project containing only a secret file captures a valid empty tree.
	emptyProj := filepath.Join(root, "only-secret")
	writeFile(t, filepath.Join(emptyProj, ".env"), "ONLY_SECRET=1\n")
	mgr := NewManager(cpRoot, defaultTestCfg(), g, nil)
	emptySHA, unavail, err := mgr.Capture(ctx, emptyProj, "empty-1")
	if err != nil || unavail != "" || len(emptySHA) != 40 {
		t.Fatalf("expected empty tree capture to succeed, got sha=%q unavail=%q err=%v", emptySHA, unavail, err)
	}

	// 2. MaxMB cap skips gracefully without error.
	bigProj := filepath.Join(root, "big-proj")
	writeFile(t, filepath.Join(bigProj, "big.bin"), strings.Repeat("x", 2*1024*1024))
	mbCfg := defaultTestCfg()
	mbCfg.MaxMB = 1
	mbMgr := NewManager(cpRoot, mbCfg, g, nil)
	sha, reason, err := mbMgr.Capture(ctx, bigProj, "big-1")
	if err != nil || sha != "" || !strings.Contains(reason, "checkpoint size limit") {
		t.Fatalf("expected maxBytes skip, got sha=%q reason=%q err=%v", sha, reason, err)
	}

	// 3. Shadow index isolation: user's staged .git/index in a real repo is untouched by Capture.
	gitProj := filepath.Join(root, "git-idx-proj")
	writeFile(t, filepath.Join(gitProj, "tracked.txt"), "v1\n")
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = gitProj
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("add", "tracked.txt")
	runGit("commit", "-m", "init")
	// Stage a change in user's .git/index and add an unstaged untracked file.
	writeFile(t, filepath.Join(gitProj, "tracked.txt"), "v2-staged\n")
	runGit("add", "tracked.txt")
	writeFile(t, filepath.Join(gitProj, "untracked.txt"), "untracked\n")
	beforeStatus := runGit("status", "--short")

	if sha, unavail, err := mgr.Capture(ctx, gitProj, "idx-1"); err != nil || unavail != "" || len(sha) != 40 {
		t.Fatalf("Capture on git repo failed: sha=%q unavail=%q err=%v", sha, unavail, err)
	}
	afterStatus := runGit("status", "--short")
	if beforeStatus != afterStatus {
		t.Fatalf("Capture mutated user's .git/index: before=%q after=%q", beforeStatus, afterStatus)
	}
}
