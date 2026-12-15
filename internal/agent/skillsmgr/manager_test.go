package skillsmgr

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	bundledskills "github.com/66Ronghua99/Hydra/skills"
)

func makeSkill(name, body string) bundledskills.BundledSkill {
	sum := sha256.Sum256([]byte(body))
	return bundledskills.BundledSkill{
		Name:        name,
		Description: "Desc for " + name,
		Content:     []byte(body),
		SHA256:      hex.EncodeToString(sum[:]),
	}
}

func TestBundledSkillsEmbedded(t *testing.T) {
	list, hash, err := bundledskills.List()
	if err != nil {
		t.Fatalf("bundledskills.List() error: %v", err)
	}
	if hash == "" {
		t.Fatalf("expected non-empty bundle hash")
	}
	wantSuffixes := map[string]bool{
		"dispatch": false,
		"bot-init": false,
		"task-ops": false,
	}
	for _, sk := range list {
		for suffix := range wantSuffixes {
			if sk.Name == "hydra-"+suffix || sk.Name == "actrl-"+suffix {
				wantSuffixes[suffix] = true
			}
		}
		if sk.Description == "" {
			t.Errorf("skill %s missing frontmatter description", sk.Name)
		}
		if len(sk.Content) == 0 || sk.SHA256 == "" {
			t.Errorf("skill %s missing content or hash", sk.Name)
		}
	}
	for suffix, seen := range wantSuffixes {
		if !seen {
			t.Errorf("expected bundled skill hydra-%s (or legacy actrl-%s) to be embedded", suffix, suffix)
		}
	}
}

func TestSyncUpdateSharedSymlinkDirAndUninstall(t *testing.T) {
	home := t.TempDir()
	// Mimic real dotfiles setup: ~/.gemini/skills and ~/.omp/agent/skills symlinked to shared dir,
	// while ~/.codex/skills is a real directory.
	dotfilesSkills := filepath.Join(home, "dotfiles", "skills")
	if err := os.MkdirAll(dotfilesSkills, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".gemini"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotfilesSkills, filepath.Join(home, ".gemini", "skills")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".omp", "agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotfilesSkills, filepath.Join(home, ".omp", "agent", "skills")); err != nil {
		t.Fatal(err)
	}

	// Put a user-owned skill in dotfilesSkills to ensure Hydra never touches it.
	userSkillDir := filepath.Join(dotfilesSkills, "my-custom-skill")
	if err := os.MkdirAll(userSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userSkillDir, "SKILL.md"), []byte("user owned"), 0o644); err != nil {
		t.Fatal(err)
	}

	version := 1
	listFn := func() ([]bundledskills.BundledSkill, string, error) {
		if version == 1 {
			return []bundledskills.BundledSkill{
				makeSkill("hydra-alpha", "---\nname: hydra-alpha\ndescription: v1\n---\nhello v1\n"),
				makeSkill("hydra-legacy", "---\nname: hydra-legacy\ndescription: old\n---\nlegacy\n"),
			}, "bundle-v1", nil
		}
		return []bundledskills.BundledSkill{
			makeSkill("hydra-alpha", "---\nname: hydra-alpha\ndescription: v2\n---\nhello v2 updated\n"),
		}, "bundle-v2", nil
	}

	cfg := &config.Config{EnabledCLIs: []string{"agy", "omp", "codex"}}
	mgr := NewManager(cfg, Options{
		HomeDir:    home,
		ListSkills: listFn,
		LookPath: func(name string) (string, error) {
			if name == "hydra" {
				return "/usr/local/bin/hydra", nil
			}
			return "", errors.New("not found")
		},
		NowFunc: func() time.Time { return time.Unix(1700000000, 0) },
	})

	// Initial status: not installed, shared_with detected, needs_update = true.
	st0, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status() error: %v", err)
	}
	if !st0.NeedsUpdate || !st0.ActrlCLIAvailable {
		t.Fatalf("unexpected initial status: needs_update=%v cli=%v", st0.NeedsUpdate, st0.ActrlCLIAvailable)
	}
	var agyTarget, ompTarget, codexTarget int = -1, -1, -1
	for i, tg := range st0.Targets {
		switch tg.Agent {
		case "agy":
			agyTarget = i
		case "omp":
			ompTarget = i
		case "codex":
			codexTarget = i
		}
	}
	if !st0.Targets[agyTarget].IsSymlinkDir || len(st0.Targets[agyTarget].SharedWith) != 1 || st0.Targets[agyTarget].SharedWith[0] != "omp" {
		t.Fatalf("expected agy to detect symlink dir shared with omp, got %+v", st0.Targets[agyTarget])
	}
	if st0.Targets[codexTarget].IsSymlinkDir {
		t.Fatalf("expected codex not symlink dir")
	}

	// Sync default enabled targets (agy, omp, codex).
	st1, err := mgr.Sync(nil)
	if err != nil {
		t.Fatalf("Sync() error: %v", err)
	}
	if st1.NeedsUpdate {
		t.Fatalf("expected needs_update=false after sync, got %+v", st1.Targets)
	}
	for _, idx := range []int{agyTarget, ompTarget, codexTarget} {
		if st1.Targets[idx].Status != "installed" {
			t.Fatalf("target %s expected installed, got %s", st1.Targets[idx].Agent, st1.Targets[idx].Status)
		}
	}
	// Verify symlink inside shared dotfiles directory exists and points into ~/.hydra/skills.
	rawContent, err := os.ReadFile(filepath.Join(dotfilesSkills, "hydra-alpha", "SKILL.md"))
	if err != nil || string(rawContent) != "---\nname: hydra-alpha\ndescription: v1\n---\nhello v1\n" {
		t.Fatalf("unexpected v1 skill content through symlink: %q err=%v", string(rawContent), err)
	}

	// Simulate bundle upgrade to v2 (content updated + hydra-legacy removed).
	version = 2
	stOutdated, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status() after upgrade error: %v", err)
	}
	if !stOutdated.NeedsUpdate {
		t.Fatalf("expected needs_update=true after bundle version bump")
	}
	if stOutdated.Targets[agyTarget].Status != "outdated" {
		t.Fatalf("expected agy target status=outdated, got %s", stOutdated.Targets[agyTarget].Status)
	}

	// Re-sync updates content in ~/.hydra/skills and prunes obsolete hydra-legacy symlinks & dir.
	st2, err := mgr.Sync(nil)
	if err != nil {
		t.Fatalf("Sync() v2 error: %v", err)
	}
	if st2.NeedsUpdate {
		t.Fatalf("expected needs_update=false after v2 sync")
	}
	rawV2, err := os.ReadFile(filepath.Join(home, ".codex", "skills", "hydra-alpha", "SKILL.md"))
	if err != nil || string(rawV2) != "---\nname: hydra-alpha\ndescription: v2\n---\nhello v2 updated\n" {
		t.Fatalf("expected updated v2 content via codex symlink, got %q err=%v", string(rawV2), err)
	}
	if _, err := os.Lstat(filepath.Join(dotfilesSkills, "hydra-legacy")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected obsolete symlink in dotfilesSkills to be pruned, err=%v", err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".codex", "skills", "hydra-legacy")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected obsolete symlink in codex to be pruned, err=%v", err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".hydra", "skills", "hydra-legacy")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected obsolete managed dir to be pruned, err=%v", err)
	}

	// Uninstall everything and ensure user-owned skill stays untouched.
	st3, err := mgr.Uninstall(nil)
	if err != nil {
		t.Fatalf("Uninstall() error: %v", err)
	}
	for _, tg := range st3.Targets {
		if tg.Status != "not_installed" {
			t.Fatalf("expected %s not_installed after uninstall, got %s", tg.Agent, tg.Status)
		}
	}
	if b, err := os.ReadFile(filepath.Join(userSkillDir, "SKILL.md")); err != nil || string(b) != "user owned" {
		t.Fatalf("user-owned skill must remain intact, err=%v content=%q", err, string(b))
	}
}

func TestConflictPreservationNeverOverwritesUserFiles(t *testing.T) {
	home := t.TempDir()
	codexConflictDir := filepath.Join(home, ".codex", "skills", "actrl-dispatch")
	if err := os.MkdirAll(codexConflictDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexConflictDir, "SKILL.md"), []byte("hand-crafted"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(&config.Config{EnabledCLIs: []string{"codex"}}, Options{
		HomeDir: home,
		ListSkills: func() ([]bundledskills.BundledSkill, string, error) {
			return []bundledskills.BundledSkill{makeSkill("actrl-dispatch", "bundled")}, "h1", nil
		},
	})

	st, err := mgr.Sync([]string{"codex"})
	if err != nil {
		t.Fatalf("Sync() should not hard-fail on conflict, got %v", err)
	}
	if len(st.Conflicts) == 0 {
		t.Fatalf("expected conflict to be reported")
	}
	b, err := os.ReadFile(filepath.Join(codexConflictDir, "SKILL.md"))
	if err != nil || string(b) != "hand-crafted" {
		t.Fatalf("conflict directory was modified! content=%q err=%v", string(b), err)
	}

	// Uninstall must also never delete the conflicting user directory.
	if _, err := mgr.Uninstall([]string{"codex"}); err != nil {
		t.Fatalf("Uninstall() error: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(codexConflictDir, "SKILL.md")); err != nil || string(b) != "hand-crafted" {
		t.Fatalf("conflict directory was deleted on uninstall! content=%q err=%v", string(b), err)
	}
}

func TestUnknownAgentRejectedAndConcurrentSafe(t *testing.T) {
	home := t.TempDir()
	mgr := NewManager(&config.Config{EnabledCLIs: []string{"agy"}}, Options{HomeDir: home})

	if _, err := mgr.Sync([]string{"../etc"}); err == nil {
		t.Fatalf("expected unknown agent path traversal to be rejected")
	}
	if _, err := mgr.Uninstall([]string{"unknown-cli"}); err == nil {
		t.Fatalf("expected unknown agent on uninstall to be rejected")
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := mgr.Sync([]string{"agy", "codex"}); err != nil {
				t.Errorf("concurrent Sync error: %v", err)
			}
			if _, err := mgr.Status(); err != nil {
				t.Errorf("concurrent Status error: %v", err)
			}
		}()
	}
	wg.Wait()
}

func TestTamperedManifestTraversalKeyNeverDeletesOutsideManagedDir(t *testing.T) {
	home := t.TempDir()
	outsideDir := filepath.Join(home, "important-user-data")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(outsideDir, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}

	managedDir := filepath.Join(home, ".hydra", "skills")
	if err := os.MkdirAll(managedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tampered := `{"version":1,"skills":{"../../important-user-data":{"sha256":"deadbeef"}}}`
	if err := os.WriteFile(filepath.Join(managedDir, manifestFileName), []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(&config.Config{EnabledCLIs: []string{"agy"}}, Options{HomeDir: home})
	if _, err := mgr.Sync([]string{"agy"}); err != nil {
		t.Fatalf("Sync() error: %v", err)
	}
	if _, err := mgr.Uninstall([]string{"agy"}); err != nil {
		t.Fatalf("Uninstall() error: %v", err)
	}
	if b, err := os.ReadFile(sentinel); err != nil || string(b) != "precious" {
		t.Fatalf("outside directory was affected by tampered manifest: content=%q err=%v", string(b), err)
	}
}

func TestFindHydraCLIFallbackToLegacyActrl(t *testing.T) {
	home := t.TempDir()
	// 1. Primary hydra preferred over legacy actrl.
	mgrPrimary := NewManager(&config.Config{EnabledCLIs: []string{"agy"}}, Options{
		HomeDir: home,
		LookPath: func(name string) (string, error) {
			if name == "hydra" {
				return "/usr/local/bin/hydra", nil
			}
			if name == "actrl" {
				return "/usr/local/bin/actrl", nil
			}
			return "", errors.New("not found")
		},
	})
	stPrimary, err := mgrPrimary.Status()
	if err != nil {
		t.Fatalf("Status() error: %v", err)
	}
	if !stPrimary.ActrlCLIAvailable || stPrimary.ActrlCLIPath != "/usr/local/bin/hydra" {
		t.Fatalf("expected primary hydra CLI, got available=%v path=%q", stPrimary.ActrlCLIAvailable, stPrimary.ActrlCLIPath)
	}

	// 2. Legacy actrl detected as fallback when hydra is absent.
	mgrLegacy := NewManager(&config.Config{EnabledCLIs: []string{"agy"}}, Options{
		HomeDir: home,
		LookPath: func(name string) (string, error) {
			if name == "actrl" {
				return "/usr/local/bin/actrl", nil
			}
			return "", errors.New("not found")
		},
	})
	stLegacy, err := mgrLegacy.Status()
	if err != nil {
		t.Fatalf("Status() error: %v", err)
	}
	if !stLegacy.ActrlCLIAvailable || stLegacy.ActrlCLIPath != "/usr/local/bin/actrl" {
		t.Fatalf("expected legacy actrl CLI fallback, got available=%v path=%q", stLegacy.ActrlCLIAvailable, stLegacy.ActrlCLIPath)
	}
}
