package taskhub

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cory/actrls/internal/agent/config"
)

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "init")
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return dir
	}
	return resolved
}

func TestCanonicalProjectRootNormalizesSubdirAndWorktree(t *testing.T) {
	repo := initTempGitRepo(t)
	sub := filepath.Join(repo, "nested", "dir")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "wt-1")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-b", "feat/x", wt, "main").CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command("git", "-C", repo, "worktree", "remove", "--force", wt).Run()
	})

	for _, p := range []string{repo, sub, wt} {
		got, isGit, err := CanonicalProjectRoot(p)
		if err != nil {
			t.Fatalf("CanonicalProjectRoot(%s): %v", p, err)
		}
		if !isGit || got != repo {
			t.Fatalf("CanonicalProjectRoot(%s) = (%q, %v), want (%q, true)", p, got, isGit, repo)
		}
	}
}

func TestStarterPacksValidateAndGroupBots(t *testing.T) {
	cfg := &config.Config{
		EnabledCLIs: []string{"agy", "codex"},
		CLIPolicies: map[string]config.CLIPolicy{
			"agy":   {DefaultPermission: "workspace-write", AllowFullAccess: false},
			"codex": {DefaultPermission: "workspace-write", AllowFullAccess: false},
		},
	}

	for _, pack := range []string{PackSolo, PackDevPRFlow, PackCronOps, PackPRCIHardened} {
		t.Run(pack, func(t *testing.T) {
			repo := initTempGitRepo(t)
			if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), pack, cfg.EnabledCLIs); err != nil {
				t.Fatalf("InitStarterPack(%s): %v", pack, err)
			}
			reg, err := LoadScopeRegistry(t.TempDir(), repo)
			if err != nil {
				t.Fatalf("LoadScopeRegistry(%s): %v", pack, err)
			}
			rep := ValidateRegistry(reg, cfg)
			if !rep.Valid {
				t.Fatalf("pack %s failed validation: %v", pack, rep.Errors)
			}
			for id, b := range reg.Bots {
				if b.Runtime.CLI != "agy" || b.Runtime.Model != "gemini-4-neon" || b.Runtime.Effort != "high" {
					t.Fatalf("pack %s bot %s expected default agy/gemini-4-neon/high, got %+v", pack, id, b.Runtime)
				}
			}
			if pack == PackPRCIHardened {
				if len(reg.Groups) != 2 {
					t.Fatalf("expected 2 groups in pr-ci-hardened (dev->review->merge + ci-watch), got %d: %+v", len(reg.Groups), reg.Groups)
				}
			}
		})
	}
}

func TestConfigHashDetectsTamperingAndCycleRequiresMaxHops(t *testing.T) {
	repo := initTempGitRepo(t)
	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, []string{"agy"}); err != nil {
		t.Fatal(err)
	}
	reg1, err := LoadScopeRegistry(t.TempDir(), repo)
	if err != nil {
		t.Fatal(err)
	}
	h1 := reg1.Bots["dev-bot"].ConfigHash

	// Modify SOUL.md and verify hash changes.
	soulPath := filepath.Join(repo, ".actrl", "bots", "dev-bot", "SOUL.md")
	if err := os.WriteFile(soulPath, []byte("# Tampered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg2, err := LoadScopeRegistry(t.TempDir(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if reg2.Bots["dev-bot"].ConfigHash == h1 {
		t.Fatalf("expected ConfigHash to change after SOUL.md edit")
	}

	// Zero out max_hops on cyclic dev-bot -> ValidateRegistry must reject.
	dev := reg2.Bots["dev-bot"]
	dev.Budget.MaxHops = 0
	reg2.Bots["dev-bot"] = dev
	rep := ValidateRegistry(reg2, &config.Config{EnabledCLIs: []string{"agy"}})
	if rep.Valid {
		t.Fatalf("expected cyclic bot with max_hops=0 to fail validation")
	}
}

func TestBuiltinFinishTaskTypeValidationAndHumanFlowEdge(t *testing.T) {
	repo := initTempGitRepo(t)
	if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, []string{"agy"}); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadScopeRegistry(t.TempDir(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.TaskTypes[DefaultTaskTypeFinish]; !ok {
		t.Fatalf("expected built-in %q task type in scope registry", DefaultTaskTypeFinish)
	}
	rep := ValidateRegistry(reg, &config.Config{EnabledCLIs: []string{"agy"}})
	if !rep.Valid {
		t.Fatalf("expected valid dev-pr-flow with finish emit, got errors: %v", rep.Errors)
	}
	for _, w := range rep.Warnings {
		if strings.Contains(w, `"finish"`) {
			t.Fatalf("finish task type must not trigger dead-end warning: %q", w)
		}
	}

	foundHumanEdge := false
	for _, g := range reg.Groups {
		for _, e := range g.Edges {
			if e.FromBotID == "merge-bot" && e.TaskType == DefaultTaskTypeFinish && e.ToBotID == HumanConsumerID {
				foundHumanEdge = true
			}
		}
	}
	if !foundHumanEdge {
		t.Fatalf("expected merge-bot -> finish -> human edge in BotGroups, got %+v", reg.Groups)
	}

	// Any bot declaring accepts: ["finish"] must fail validation.
	m := reg.Bots["merge-bot"]
	m.Accepts = append(m.Accepts, DefaultTaskTypeFinish)
	reg.Bots["merge-bot"] = m
	rep2 := ValidateRegistry(reg, &config.Config{EnabledCLIs: []string{"agy"}})
	if rep2.Valid {
		t.Fatalf("expected bot accepting %q to fail validation", DefaultTaskTypeFinish)
	}
}
