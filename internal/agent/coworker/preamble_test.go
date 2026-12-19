package coworker

import (
	"strings"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestBuildBootstrapPreambleFullAndTruncatedMemory(t *testing.T) {
	room := protocol.WorkroomSummary{
		ID:             "rm-alpha",
		Title:          "Release Alpha",
		Goal:           "Ship v1 cleanly with zero regressions",
		LeadCoworkerID: "tech-lead",
		Workspaces: []protocol.WorkroomWorkspaceMount{
			{ID: "backend", Path: "/repo/backend", Label: "Backend", Access: WorkspaceAccessRW, IsPrimary: true},
			{ID: "docs", Path: "/repo/docs", Label: "Docs", Access: WorkspaceAccessRO},
		},
		Members: []protocol.WorkroomMember{
			{CoworkerID: "tech-lead", DisplayName: "Tech Lead", Title: "Architect", WorkspaceAccess: map[string]string{"backend": WorkspaceAccessRW, "docs": WorkspaceAccessRO}},
			{CoworkerID: "reviewer", DisplayName: "Reviewer", Title: "Auditor", WorkspaceAccess: map[string]string{"backend": WorkspaceAccessRO, "docs": WorkspaceAccessRO}},
		},
	}

	// Build a > 8 KiB UTF-8 memory file (including multibyte runes near boundary).
	bigMemory := strings.Repeat("记忆条目-alpha-1234567890\n", 450)
	if len(bigMemory) <= MaxInlineMemoryBytes {
		t.Fatalf("test setup error: expected bigMemory > %d bytes, got %d", MaxInlineMemoryBytes, len(bigMemory))
	}

	out := BuildBootstrapPreamble(BootstrapPreambleInput{
		Room:   room,
		Member: room.Members[0],
		Blueprint: protocol.CoworkerDetail{
			Summary: protocol.CoworkerSummary{ID: "tech-lead", Name: "Tech Lead"},
			SoulMD:  "# Tech Lead\nAlways verify invariants.",
			MemoryMD: bigMemory,
		},
		MemoryPath:       "/home/owner/.hydra/coworkers/tech-lead/MEMORY.md",
		HandoffSummary:   "Completed phase 1 API wiring; next step is UDS tests.",
		CoworkerSockPath: "/home/owner/.hydra/coworker.sock",
		TokenFilePath:    "/home/owner/.hydra/workrooms/_tokens/rm-alpha.tok",
		EffectiveCLI:     "kimi-code",
	})

	checks := []string{
		"Always verify invariants.",
		"Ship v1 cleanly with zero regressions",
		"★ Lead",
		"backend=rw, docs=ro",
		"backend=ro, docs=ro",
		"truncated inline at 8192 bytes (8 KiB)",
		"/home/owner/.hydra/coworkers/tech-lead/MEMORY.md",
		"single `cwd`",
		"[Context Refresh Handoff]",
		"Completed phase 1 API wiring; next step is UDS tests.",
		"ask_question",
		`--sock "/home/owner/.hydra/coworker.sock"`,
		`--room "rm-alpha"`,
		`--coworker "tech-lead"`,
		`--token-file "/home/owner/.hydra/workrooms/_tokens/rm-alpha.tok"`,
		"--body-file - <<'EOF'",
		"@lead",
		"send --to @owner",
		"complete --summary-file -",
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("preamble missing expected substring %q\n--- preamble ---\n%s", want, out)
		}
	}

	// Non-lead member with codex should not see complete command or single-cwd note.
	nonLeadOut := BuildBootstrapPreamble(BootstrapPreambleInput{
		Room:   room,
		Member: room.Members[1],
		Blueprint: protocol.CoworkerDetail{
			Summary:  protocol.CoworkerSummary{ID: "reviewer", Name: "Reviewer"},
			SoulMD:   "# Reviewer\nAudit everything.",
			MemoryMD: "Short note.",
		},
		MemoryPath:   "/home/owner/.hydra/coworkers/reviewer/MEMORY.md",
		EffectiveCLI: "codex",
	})
	if strings.Contains(nonLeadOut, "single `cwd`") {
		t.Errorf("did not expect single-cwd note for codex")
	}
	if strings.Contains(nonLeadOut, "hydra coworker complete") {
		t.Errorf("did not expect complete command for non-lead in multi-member room")
	}
	if strings.Contains(nonLeadOut, "truncated inline") {
		t.Errorf("did not expect memory truncation for short memory")
	}
	if !strings.Contains(nonLeadOut, "Short note.") {
		t.Errorf("expected short memory inline")
	}
}

func TestFormatInboxBatch(t *testing.T) {
	if got := FormatInboxBatch(nil); got != "" {
		t.Fatalf("expected empty string for empty messages, got %q", got)
	}
	batch := FormatInboxBatch([]protocol.WorkroomMessage{
		{
			ID:         11,
			SenderType: SenderTypeOwner,
			SenderID:   "owner",
			Recipients: []string{"tech-lead"},
			Kind:       MessageKindMessage,
			BodyMD:     "Please review the schema.",
			CreatedAt:  1700000000,
		},
		{
			ID:         12,
			SenderType: SenderTypeCoworker,
			SenderID:   "se",
			Recipients: []string{"tech-lead"},
			Kind:       MessageKindHandoff,
			BodyMD:     "PR ready for review.",
			CreatedAt:  1700000060,
		},
	})
	if !strings.HasPrefix(batch, "[Workroom Inbox — 2 new messages]") {
		t.Fatalf("unexpected inbox header: %s", batch)
	}
	if !strings.Contains(batch, "#11 [message] from owner:owner") || !strings.Contains(batch, "Please review the schema.") {
		t.Fatalf("missing message #11 in batch: %s", batch)
	}
	if !strings.Contains(batch, "#12 [handoff] from coworker:se") || !strings.Contains(batch, "PR ready for review.") {
		t.Fatalf("missing message #12 in batch: %s", batch)
	}
}

func TestBuildBootstrapPreambleResolvedHydraBinAndHeredocGuidance(t *testing.T) {
	room := protocol.WorkroomSummary{
		ID:             "rm-shell",
		Title:          "Shell Safety Room",
		LeadCoworkerID: "professor",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "professor", DisplayName: "Professor"},
			{CoworkerID: "danny", DisplayName: "Danny"},
		},
	}
	bin := shellQuoteArg("/Users/cory/My Apps/hydra")
	out := BuildBootstrapPreamble(BootstrapPreambleInput{
		Room:             room,
		Member:           room.Members[0],
		Blueprint:        protocol.CoworkerDetail{Summary: protocol.CoworkerSummary{ID: "professor", Name: "Professor"}},
		CoworkerSockPath: "/tmp/cw.sock",
		TokenFilePath:    "/tmp/rm-shell.tok",
		HydraBin:         bin,
		EffectiveCLI:     "agy",
	})
	wantPrefix := "'/Users/cory/My Apps/hydra' coworker --sock \"/tmp/cw.sock\" --room \"rm-shell\" --coworker \"professor\" --token-file \"/tmp/rm-shell.tok\""
	if !strings.Contains(out, wantPrefix+" send --to") {
		t.Fatalf("expected quoted absolute hydra binary in preamble, got:\n%s", out)
	}
	if !strings.Contains(out, "--body-file - <<'EOF'") {
		t.Fatalf("expected heredoc --body-file - guidance in preamble")
	}

	nudge := FormatSilentTurnNudge(room, room.Members[1], wantPrefix)
	if !strings.Contains(nudge, wantPrefix+" send --to @professor --body-file - <<'EOF'") {
		t.Fatalf("expected FormatSilentTurnNudge to embed cliPrefix and heredoc, got:\n%s", nudge)
	}
	digest := FormatWatchdogDigest(room, nil, wantPrefix)
	if !strings.Contains(digest, wantPrefix+" complete --summary-file -") {
		t.Fatalf("expected FormatWatchdogDigest to embed cliPrefix and --summary-file -, got:\n%s", digest)
	}
}
