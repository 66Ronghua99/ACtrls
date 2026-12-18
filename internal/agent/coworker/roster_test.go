package coworker

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestStarterTemplates(t *testing.T) {
	templates := StarterTemplates()
	if len(templates) != 10 {
		t.Fatalf("expected 10 starter templates, got %d", len(templates))
	}

	wantIDs := map[string]string{
		"tech-lead":         "Engineering",
		"software-engineer": "Engineering",
		"code-reviewer":     "Engineering",
		"product-manager":   "Engineering",
		"scriptwriter":      "Content & Media",
		"copywriter":        "Content & Media",
		"video-editor":      "Content & Media",
		"slide-designer":    "Knowledge & Ops",
		"legal-reviewer":    "Knowledge & Ops",
		"research-analyst":  "Knowledge & Ops",
	}

	seen := make(map[string]bool, len(templates))
	for _, tpl := range templates {
		if err := ValidateCoworkerID(tpl.ID); err != nil {
			t.Fatalf("template %q has invalid ID: %v", tpl.ID, err)
		}
		if seen[tpl.ID] {
			t.Fatalf("duplicate template ID %q", tpl.ID)
		}
		seen[tpl.ID] = true

		wantCat, ok := wantIDs[tpl.ID]
		if !ok {
			t.Fatalf("unexpected template ID %q", tpl.ID)
		}
		if tpl.Category != wantCat {
			t.Fatalf("template %q category = %q, want %q", tpl.ID, tpl.Category, wantCat)
		}
		if strings.TrimSpace(tpl.Name) == "" || strings.TrimSpace(tpl.SoulMD) == "" || strings.TrimSpace(tpl.Runtime.CLI) == "" {
			t.Fatalf("template %q missing required fields: %+v", tpl.ID, tpl)
		}
		if _, err := NormalizeCLIPermission(tpl.Permissions.CLIPermission); err != nil {
			t.Fatalf("template %q invalid cli_permission: %v", tpl.ID, err)
		}
	}
}

func TestRosterGlobalCRUDAndMemory(t *testing.T) {
	tmp := t.TempDir()
	globalDir := filepath.Join(tmp, "hydra-home")
	store, err := OpenStore(filepath.Join(tmp, "coworkers.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	roster := NewRoster(globalDir, store, nil)

	created, err := roster.Create(protocol.CreateCoworkerRequest{
		ID:          "tech-lead",
		Name:        "Tech Lead",
		Title:       "Principal Architect",
		Avatar:      "TL",
		Color:       "#6366f1",
		Description: "Leads architecture",
		Runtime:     protocol.CoworkerRuntimeSpec{CLI: "codex", Model: "gpt-5", Effort: "high"},
		Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: PermissionWorkspaceWrite},
		Skills:      []string{"architecture", "review", "architecture"},
		SoulMD:      "# Tech Lead\n\nKeep invariants intact.\n",
		MemoryMD:    "- Initial memory\n",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Summary.TrustStatus != TrustStatusTrusted {
		t.Fatalf("global coworker trust_status = %q, want %q", created.Summary.TrustStatus, TrustStatusTrusted)
	}
	if len(created.Summary.Skills) != 2 {
		t.Fatalf("expected deduplicated skills, got %v", created.Summary.Skills)
	}
	if created.Summary.ConfigHash == "" {
		t.Fatalf("expected non-empty config_hash")
	}

	// Duplicate create must fail with ErrConflict.
	if _, err := roster.Create(protocol.CreateCoworkerRequest{
		ID:      "tech-lead",
		Name:    "Dup",
		Runtime: protocol.CoworkerRuntimeSpec{CLI: "codex"},
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate create, got %v", err)
	}

	// List & Get.
	list, err := roster.List(nil)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != "tech-lead" {
		t.Fatalf("unexpected list: %+v", list)
	}

	got, err := roster.Get("", "tech-lead")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.SoulMD != "# Tech Lead\n\nKeep invariants intact.\n" || got.MemoryMD != "- Initial memory\n" {
		t.Fatalf("Get content mismatch: %+v", got)
	}

	// Update partial fields.
	newTitle := "Staff Architect"
	newSoul := "# Tech Lead\n\nUpdated soul.\n"
	updated, err := roster.Update(protocol.UpdateCoworkerRequest{
		ID:     "tech-lead",
		Title:  &newTitle,
		SoulMD: &newSoul,
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Summary.Title != newTitle || updated.Summary.ConfigHash == created.Summary.ConfigHash {
		t.Fatalf("expected title and config_hash to update: %+v", updated)
	}

	// Memory read/write/append (including concurrent appends under -race).
	if err := roster.WriteMemory("", "tech-lead", "Line 0\n"); err != nil {
		t.Fatalf("WriteMemory: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if _, err := roster.AppendMemory("", "tech-lead", "Entry"); err != nil {
				t.Errorf("AppendMemory %d: %v", idx, err)
			}
		}(i)
	}
	wg.Wait()

	mem, err := roster.ReadMemory("", "tech-lead")
	if err != nil {
		t.Fatalf("ReadMemory: %v", err)
	}
	if strings.Count(mem, "Entry") != 8 {
		t.Fatalf("expected 8 appended entries, got %q", mem)
	}

	// Delete & verify ErrNotFound.
	if err := roster.Delete("", "tech-lead"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := roster.Get("", "tech-lead"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestRosterRepoLocalTrustLifecycleAndPolicy(t *testing.T) {
	tmp := t.TempDir()
	globalDir := filepath.Join(tmp, "hydra-home")
	allowedRoot := filepath.Join(tmp, "workspaces")
	repoRoot := filepath.Join(allowedRoot, "my-repo")
	outsideRoot := filepath.Join(tmp, "outside-repo")
	if err := os.MkdirAll(repoRoot, 0o755); err != nil {
		t.Fatalf("mkdir repoRoot: %v", err)
	}
	if err := os.MkdirAll(outsideRoot, 0o755); err != nil {
		t.Fatalf("mkdir outsideRoot: %v", err)
	}

	store, err := OpenStore(filepath.Join(tmp, "coworkers.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	policy := fspolicy.New(fspolicy.Options{AllowedRoots: []string{allowedRoot}})
	roster := NewRoster(globalDir, store, policy)

	// Repo outside allowed roots must be rejected.
	if _, err := roster.List([]string{outsideRoot}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for outside scope_root, got %v", err)
	}

	// Create repo-local coworker; must start untrusted.
	created, err := roster.Create(protocol.CreateCoworkerRequest{
		ID:        "repo-reviewer",
		ScopeRoot: repoRoot,
		Name:      "Repo Reviewer",
		Runtime:   protocol.CoworkerRuntimeSpec{CLI: "codex"},
		SoulMD:    "# Repo Reviewer\nReview PRs carefully.\n",
	})
	if err != nil {
		t.Fatalf("Create repo-local: %v", err)
	}
	if created.Summary.TrustStatus != TrustStatusUntrusted {
		t.Fatalf("repo-local coworker must start untrusted, got %q", created.Summary.TrustStatus)
	}

	// Empty hash when granting trust must be rejected with ErrInvalidInput.
	if _, err := roster.Trust(repoRoot, "repo-reviewer", "", true); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput on empty hash when trusting, got %v", err)
	}

	// Mismatched hash must be rejected with ErrConflict.
	if _, err := roster.Trust(repoRoot, "repo-reviewer", "deadbeef", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on mismatched hash, got %v", err)
	}

	// Trust with matching hash -> trusted.
	trustedSum, err := roster.Trust(repoRoot, "repo-reviewer", created.Summary.ConfigHash, true)
	if err != nil {
		t.Fatalf("Trust: %v", err)
	}
	if trustedSum.TrustStatus != TrustStatusTrusted {
		t.Fatalf("expected trusted after Trust, got %q", trustedSum.TrustStatus)
	}

	// Modifying SOUL.md on disk must transition trust_status to "modified".
	soulPath := filepath.Join(repoRoot, ".hydra", "coworkers", "repo-reviewer", "SOUL.md")
	if err := os.WriteFile(soulPath, []byte("# Tampered Soul\n"), 0o600); err != nil {
		t.Fatalf("tamper SOUL.md: %v", err)
	}
	afterTamper, err := roster.Get(repoRoot, "repo-reviewer")
	if err != nil {
		t.Fatalf("Get after tamper: %v", err)
	}
	if afterTamper.Summary.TrustStatus != TrustStatusModified {
		t.Fatalf("expected trust_status=%q after SOUL.md modification, got %q", TrustStatusModified, afterTamper.Summary.TrustStatus)
	}

	// Revoking trust -> untrusted.
	revokedSum, err := roster.Trust(repoRoot, "repo-reviewer", "", false)
	if err != nil {
		t.Fatalf("revoke Trust: %v", err)
	}
	if revokedSum.TrustStatus != TrustStatusUntrusted {
		t.Fatalf("expected untrusted after revoke, got %q", revokedSum.TrustStatus)
	}

	// Malformed repo-local coworker should appear with validation_error rather than breaking List.
	badDir := filepath.Join(repoRoot, ".hydra", "coworkers", "broken-bot")
	if err := os.MkdirAll(badDir, 0o700); err != nil {
		t.Fatalf("mkdir badDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "coworker.yaml"), []byte(":::invalid-yaml"), 0o600); err != nil {
		t.Fatalf("write bad yaml: %v", err)
	}
	items, err := roster.List([]string{repoRoot})
	if err != nil {
		t.Fatalf("List with broken coworker: %v", err)
	}
	foundBroken := false
	for _, item := range items {
		if item.ID == "broken-bot" {
			foundBroken = true
			if item.ValidationError == "" {
				t.Fatalf("expected ValidationError for broken-bot")
			}
		}
	}
	if !foundBroken {
		t.Fatalf("expected broken-bot to be reported in List")
	}
}

func TestRosterRejectsPathTraversalAndSymlinkEscape(t *testing.T) {
	tmp := t.TempDir()
	globalDir := filepath.Join(tmp, "hydra-home")
	roster := NewRoster(globalDir, nil, nil)

	badIDs := []string{"", "../escape", "a/b", "a\\b", "-leading", "UpperCase", strings.Repeat("a", 49)}
	for _, id := range badIDs {
		if _, err := roster.Get("", id); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("expected ErrInvalidInput for id %q, got %v", id, err)
		}
	}

	// Symlink inside global coworkers dir pointing outside must be rejected.
	outside := filepath.Join(tmp, "secret-dir")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.MkdirAll(roster.GlobalCoworkersDir(), 0o700); err != nil {
		t.Fatalf("mkdir global coworkers: %v", err)
	}
	linkPath := filepath.Join(roster.GlobalCoworkersDir(), "evil-link")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := roster.Get("", "evil-link"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for symlink escape, got %v", err)
	}
}

func TestRosterRejectsRepoLocalAndGlobalSymlinkEscapes(t *testing.T) {
	tmp := t.TempDir()
	globalDir := filepath.Join(tmp, "hydra-home")
	allowedRoot := filepath.Join(tmp, "workspaces")
	outsideDir := filepath.Join(tmp, "outside-coworkers")
	if err := os.MkdirAll(allowedRoot, 0o755); err != nil {
		t.Fatalf("mkdir allowedRoot: %v", err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir outsideDir: %v", err)
	}

	store, err := OpenStore(filepath.Join(tmp, "coworkers.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	policy := fspolicy.New(fspolicy.Options{AllowedRoots: []string{allowedRoot}})
	roster := NewRoster(globalDir, store, policy)

	// Seed a trusted global coworker so we can verify repo-local .hydra -> globalDir cannot touch it.
	if _, err := roster.Create(protocol.CreateCoworkerRequest{
		ID:       "global-lead",
		Name:     "Global Lead",
		Runtime:  protocol.CoworkerRuntimeSpec{CLI: "codex"},
		SoulMD:   "# Global Lead\n",
		MemoryMD: "global secret\n",
	}); err != nil {
		t.Fatalf("seed global coworker: %v", err)
	}

	// Case 1: repo-local .hydra -> globalDir (trust-isolation bypass attempt).
	repo1 := filepath.Join(allowedRoot, "repo-dot-hydra-link")
	if err := os.MkdirAll(repo1, 0o755); err != nil {
		t.Fatalf("mkdir repo1: %v", err)
	}
	if err := os.Symlink(globalDir, filepath.Join(repo1, ".hydra")); err != nil {
		t.Fatalf("symlink .hydra: %v", err)
	}

	assertAllOpsRejected := func(t *testing.T, r *Roster, scope, existingID, newID string) {
		t.Helper()
		if scope != "" {
			if _, err := r.List([]string{scope}); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("List(%q) = %v, want ErrInvalidInput", scope, err)
			}
		} else {
			if _, err := r.List(nil); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("List(global) = %v, want ErrInvalidInput", err)
			}
		}
		if _, err := r.Get(scope, existingID); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("Get(%q, %q) = %v, want ErrInvalidInput", scope, existingID, err)
		}
		if _, err := r.Create(protocol.CreateCoworkerRequest{
			ID:        newID,
			ScopeRoot: scope,
			Name:      "Injected",
			Runtime:   protocol.CoworkerRuntimeSpec{CLI: "codex"},
		}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("Create(%q, %q) = %v, want ErrInvalidInput", scope, newID, err)
		}
		newName := "Tampered"
		if _, err := r.Update(protocol.UpdateCoworkerRequest{
			ID:        existingID,
			ScopeRoot: scope,
			Name:      &newName,
		}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("Update(%q, %q) = %v, want ErrInvalidInput", scope, existingID, err)
		}
		if err := r.Delete(scope, existingID); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("Delete(%q, %q) = %v, want ErrInvalidInput", scope, existingID, err)
		}
		if _, err := r.ReadMemory(scope, existingID); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("ReadMemory(%q, %q) = %v, want ErrInvalidInput", scope, existingID, err)
		}
		if err := r.WriteMemory(scope, existingID, "pwned"); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("WriteMemory(%q, %q) = %v, want ErrInvalidInput", scope, existingID, err)
		}
		if _, err := r.AppendMemory(scope, existingID, "pwned"); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("AppendMemory(%q, %q) = %v, want ErrInvalidInput", scope, existingID, err)
		}
	}

	assertAllOpsRejected(t, roster, repo1, "global-lead", "injected-bot")

	// Confirm the global coworker was not touched or deleted.
	stillThere, err := roster.Get("", "global-lead")
	if err != nil || stillThere.MemoryMD != "global secret\n" {
		t.Fatalf("global coworker unexpectedly altered: (%+v, %v)", stillThere, err)
	}

	// Case 2: repo-local .hydra/coworkers -> outsideDir.
	repo2 := filepath.Join(allowedRoot, "repo-coworkers-link")
	if err := os.MkdirAll(filepath.Join(repo2, ".hydra"), 0o755); err != nil {
		t.Fatalf("mkdir repo2/.hydra: %v", err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(repo2, ".hydra", "coworkers")); err != nil {
		t.Fatalf("symlink .hydra/coworkers: %v", err)
	}
	assertAllOpsRejected(t, roster, repo2, "ext-bot", "new-bot")

	// Case 3: global <globalDir>/coworkers -> outsideDir.
	evilGlobal := filepath.Join(tmp, "evil-global")
	if err := os.MkdirAll(evilGlobal, 0o755); err != nil {
		t.Fatalf("mkdir evilGlobal: %v", err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(evilGlobal, "coworkers")); err != nil {
		t.Fatalf("symlink global coworkers: %v", err)
	}
	evilRoster := NewRoster(evilGlobal, store, policy)
	assertAllOpsRejected(t, evilRoster, "", "ext-bot", "new-bot")
}

func TestRosterRejectsDanglingSymlinks(t *testing.T) {
	tmp := t.TempDir()
	globalDir := filepath.Join(tmp, "hydra-home")
	allowedRoot := filepath.Join(tmp, "workspaces")
	repoRoot := filepath.Join(allowedRoot, "demo")
	if err := os.MkdirAll(repoRoot, 0o755); err != nil {
		t.Fatalf("mkdir repoRoot: %v", err)
	}

	policy := fspolicy.New(fspolicy.Options{AllowedRoots: []string{allowedRoot}})
	roster := NewRoster(globalDir, nil, policy)

	// Dangling coworker directory symlink in global roster.
	if err := os.MkdirAll(roster.GlobalCoworkersDir(), 0o700); err != nil {
		t.Fatalf("mkdir global coworkers: %v", err)
	}
	danglingTarget := filepath.Join(tmp, "does-not-exist-outside")
	if err := os.Symlink(danglingTarget, filepath.Join(roster.GlobalCoworkersDir(), "dangling-bot")); err != nil {
		t.Fatalf("symlink dangling-bot: %v", err)
	}
	if _, err := roster.Get("", "dangling-bot"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("Get(dangling-bot) = %v, want ErrInvalidInput", err)
	}
	if _, err := roster.Create(protocol.CreateCoworkerRequest{
		ID:      "dangling-bot",
		Name:    "Dangling",
		Runtime: protocol.CoworkerRuntimeSpec{CLI: "codex"},
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("Create(dangling-bot) = %v, want ErrInvalidInput", err)
	}
	if err := roster.Delete("", "dangling-bot"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("Delete(dangling-bot) = %v, want ErrInvalidInput", err)
	}

	// Dangling MEMORY.md symlink inside a real coworker directory.
	if _, err := roster.Create(protocol.CreateCoworkerRequest{
		ID:      "real-bot",
		Name:    "Real Bot",
		Runtime: protocol.CoworkerRuntimeSpec{CLI: "codex"},
	}); err != nil {
		t.Fatalf("Create(real-bot): %v", err)
	}
	memPath := filepath.Join(roster.GlobalCoworkersDir(), "real-bot", coworkerMemoryFile)
	if err := os.Remove(memPath); err != nil {
		t.Fatalf("remove MEMORY.md: %v", err)
	}
	if err := os.Symlink(filepath.Join(tmp, "nonexistent-mem.md"), memPath); err != nil {
		t.Fatalf("symlink dangling MEMORY.md: %v", err)
	}
	if _, err := roster.ReadMemory("", "real-bot"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("ReadMemory(dangling MEMORY.md) = %v, want ErrInvalidInput", err)
	}
	if err := roster.WriteMemory("", "real-bot", "hello"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("WriteMemory(dangling MEMORY.md) = %v, want ErrInvalidInput", err)
	}
	if _, err := roster.AppendMemory("", "real-bot", "hello"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("AppendMemory(dangling MEMORY.md) = %v, want ErrInvalidInput", err)
	}

	// Dangling repo-local .hydra symlink.
	if err := os.Symlink(filepath.Join(tmp, "nonexistent-hydra"), filepath.Join(repoRoot, ".hydra")); err != nil {
		t.Fatalf("symlink dangling .hydra: %v", err)
	}
	if _, err := roster.List([]string{repoRoot}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("List(dangling .hydra) = %v, want ErrInvalidInput", err)
	}
	if _, err := roster.Create(protocol.CreateCoworkerRequest{
		ID:        "repo-bot",
		ScopeRoot: repoRoot,
		Name:      "Repo Bot",
		Runtime:   protocol.CoworkerRuntimeSpec{CLI: "codex"},
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("Create(dangling .hydra) = %v, want ErrInvalidInput", err)
	}
}
