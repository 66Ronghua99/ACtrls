package coworker

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestParseAIDraftOutput(t *testing.T) {
	t.Run("fenced JSON", func(t *testing.T) {
		raw := "Here is your coworker:\n```json\n" + `{
			"id": "  Go_Architect!  ",
			"name": "Go Architect",
			"title": "Principal Systems Engineer",
			"avatar": "GA",
			"color": "#6366f1",
			"description": "Designs reliable Go services.",
			"cli_permission": "workspace-write",
			"skills": ["go", " concurrency ", "go"],
			"soul_md": "# Go Architect\n\nFocus on clarity and race safety."
		}` + "\n```\n"

		got, err := parseAIDraftOutput(raw, "codex", "gpt-5")
		if err != nil {
			t.Fatalf("parseAIDraftOutput() error = %v", err)
		}
		if got.Summary.ID != "go_architect" {
			t.Fatalf("Summary.ID = %q, want %q", got.Summary.ID, "go_architect")
		}
		if got.Summary.Name != "Go Architect" {
			t.Fatalf("Summary.Name = %q, want %q", got.Summary.Name, "Go Architect")
		}
		if got.Summary.Runtime.CLI != "codex" || got.Summary.Runtime.Model != "gpt-5" {
			t.Fatalf("Runtime = %+v, want cli=codex model=gpt-5", got.Summary.Runtime)
		}
		if got.Summary.Permissions.CLIPermission != PermissionWorkspaceWrite {
			t.Fatalf("CLIPermission = %q, want %q", got.Summary.Permissions.CLIPermission, PermissionWorkspaceWrite)
		}
		if got.Summary.TrustStatus != TrustStatusTrusted {
			t.Fatalf("TrustStatus = %q, want %q", got.Summary.TrustStatus, TrustStatusTrusted)
		}
		if got.SoulMD != "# Go Architect\n\nFocus on clarity and race safety." {
			t.Fatalf("SoulMD = %q", got.SoulMD)
		}
	})

	t.Run("bare JSON and slug fallback truncation", func(t *testing.T) {
		longName := "Ultra Senior Distributed Systems Reliability & Architecture Specialist"
		raw := `{"name":"` + longName + `","cli_permission":"unknown-mode","soul_md":"# Specialist"}`

		got, err := parseAIDraftOutput(raw, "agy", "")
		if err != nil {
			t.Fatalf("parseAIDraftOutput() error = %v", err)
		}
		if len(got.Summary.ID) > 48 {
			t.Fatalf("Summary.ID length = %d, want <= 48 (%q)", len(got.Summary.ID), got.Summary.ID)
		}
		if !strings.HasPrefix(got.Summary.ID, "ultra-senior-distributed-systems") {
			t.Fatalf("Summary.ID = %q, expected sanitized slug prefix", got.Summary.ID)
		}
		if got.Summary.Permissions.CLIPermission != PermissionDefault {
			t.Fatalf("CLIPermission = %q, want fallback %q", got.Summary.Permissions.CLIPermission, PermissionDefault)
		}
	})

	t.Run("embedded JSON without fence", func(t *testing.T) {
		raw := "Sure!\n{\"id\":\"qa-bot\",\"name\":\"QA Bot\",\"soul_md\":\"# QA\"}\nDone."
		got, err := parseAIDraftOutput(raw, "codex", "")
		if err != nil {
			t.Fatalf("parseAIDraftOutput() error = %v", err)
		}
		if got.Summary.ID != "qa-bot" {
			t.Fatalf("Summary.ID = %q, want %q", got.Summary.ID, "qa-bot")
		}
	})

	t.Run("invalid and missing fields", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
		}{
			{name: "empty", raw: "   "},
			{name: "malformed json", raw: "{not valid json"},
			{name: "missing name", raw: `{"id":"dev","soul_md":"# Dev"}`},
			{name: "invalid id", raw: `{"id":"!!!","name":"Dev","soul_md":"# Dev"}`},
			{name: "missing soul_md", raw: `{"id":"dev","name":"Dev","soul_md":"   "}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := parseAIDraftOutput(tc.raw, "codex", "")
				if !errors.Is(err, ErrInvalidInput) {
					t.Fatalf("parseAIDraftOutput(%s) err = %v, want ErrInvalidInput", tc.name, err)
				}
			})
		}
	})
}

func TestAddressingAndRecipientRouting(t *testing.T) {
	multiRoomWithLead := protocol.WorkroomSummary{
		ID:             "room-1",
		LeadCoworkerID: "lead",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "lead"},
			{CoworkerID: "alice"},
			{CoworkerID: "bob"},
		},
	}
	multiRoomNoLead := protocol.WorkroomSummary{
		ID: "room-2",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "alice"},
			{CoworkerID: "bob"},
		},
	}
	soloRoom := protocol.WorkroomSummary{
		ID: "room-3",
		Members: []protocol.WorkroomMember{
			{CoworkerID: "solo"},
		},
	}

	t.Run("normalizeAndValidateRecipients lead proxy and defaults", func(t *testing.T) {
		got, err := normalizeAndValidateRecipients(multiRoomWithLead, SenderTypeOwner, "owner", nil)
		if err != nil || !reflect.DeepEqual(got, []string{"lead"}) {
			t.Fatalf("owner unaddressed with lead = (%v, %v), want ([lead], nil)", got, err)
		}

		got, err = normalizeAndValidateRecipients(soloRoom, SenderTypeOwner, "owner", nil)
		if err != nil || !reflect.DeepEqual(got, []string{"solo"}) {
			t.Fatalf("owner unaddressed solo = (%v, %v), want ([solo], nil)", got, err)
		}

		got, err = normalizeAndValidateRecipients(multiRoomNoLead, SenderTypeOwner, "owner", nil)
		if err != nil || !reflect.DeepEqual(got, []string{"@all"}) {
			t.Fatalf("owner unaddressed no lead = (%v, %v), want ([@all], nil)", got, err)
		}
	})

	t.Run("normalizeAndValidateRecipients normalization dedup and validation", func(t *testing.T) {
		got, err := normalizeAndValidateRecipients(multiRoomWithLead, SenderTypeCoworker, "alice", []string{
			" @bob ", "bob", "ALL", "@all", "owner", "@owner", "",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"bob", "@all", "@owner"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		if !containsOwnerRecipient(got) {
			t.Fatalf("containsOwnerRecipient(%v) = false, want true", got)
		}

		if _, err := normalizeAndValidateRecipients(multiRoomWithLead, SenderTypeCoworker, "alice", []string{"unknown"}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("unknown member err = %v, want ErrInvalidInput", err)
		}
		if _, err := normalizeAndValidateRecipients(multiRoomWithLead, SenderTypeCoworker, "alice", []string{"bad id!"}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("invalid id err = %v, want ErrInvalidInput", err)
		}
		if _, err := normalizeAndValidateRecipients(multiRoomWithLead, SenderTypeCoworker, "alice", []string{"   "}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("empty coworker recipients err = %v, want ErrInvalidInput", err)
		}
	})

	t.Run("isMessageAddressedTo and resolveDeliveryTargets", func(t *testing.T) {
		// Context refresh markers are never addressed to anyone.
		refreshMsg := protocol.WorkroomMessage{
			SenderType: SenderTypeCoworker,
			SenderID:   "alice",
			Recipients: []string{"@all"},
			Kind:       MessageKindContextRefresh,
		}
		if targets := resolveDeliveryTargets(multiRoomWithLead, refreshMsg); len(targets) != 0 {
			t.Fatalf("refresh targets = %v, want empty", targets)
		}

		// Coworker @all delivers to all other members, excluding sender.
		allMsg := protocol.WorkroomMessage{
			SenderType: SenderTypeCoworker,
			SenderID:   "alice",
			Recipients: []string{"@all"},
			Kind:       MessageKindMessage,
		}
		if targets := resolveDeliveryTargets(multiRoomWithLead, allMsg); !reflect.DeepEqual(targets, []string{"lead", "bob"}) {
			t.Fatalf("coworker @all targets = %v, want [lead bob]", targets)
		}

		// Unaddressed Owner message goes to Lead when present, or all when no Lead.
		ownerMsg := protocol.WorkroomMessage{
			SenderType: SenderTypeOwner,
			SenderID:   "owner",
			Kind:       MessageKindMessage,
		}
		if targets := resolveDeliveryTargets(multiRoomWithLead, ownerMsg); !reflect.DeepEqual(targets, []string{"lead"}) {
			t.Fatalf("owner unaddressed targets (with lead) = %v, want [lead]", targets)
		}
		if targets := resolveDeliveryTargets(multiRoomNoLead, ownerMsg); !reflect.DeepEqual(targets, []string{"alice", "bob"}) {
			t.Fatalf("owner unaddressed targets (no lead) = %v, want [alice bob]", targets)
		}

		// Direct @mention with @ prefix matches member.
		directMsg := protocol.WorkroomMessage{
			SenderType: SenderTypeCoworker,
			SenderID:   "lead",
			Recipients: []string{"@bob"},
			Kind:       MessageKindMessage,
		}
		if !isMessageAddressedTo(multiRoomWithLead, directMsg, "bob") || isMessageAddressedTo(multiRoomWithLead, directMsg, "alice") {
			t.Fatalf("direct @bob addressing mismatch")
		}
	})

	t.Run("isCoworkerTriggeredBatch owner-resets-fuse semantics", func(t *testing.T) {
		if isCoworkerTriggeredBatch(nil) {
			t.Fatalf("empty batch should not be coworker-triggered")
		}
		if isCoworkerTriggeredBatch([]protocol.WorkroomMessage{{SenderType: SenderTypeSystem}}) {
			t.Fatalf("system-only batch should not be coworker-triggered")
		}
		if !isCoworkerTriggeredBatch([]protocol.WorkroomMessage{
			{SenderType: SenderTypeSystem},
			{SenderType: SenderTypeCoworker},
		}) {
			t.Fatalf("coworker+system batch should be coworker-triggered")
		}
		if isCoworkerTriggeredBatch([]protocol.WorkroomMessage{
			{SenderType: SenderTypeCoworker},
			{SenderType: SenderTypeOwner},
		}) {
			t.Fatalf("batch containing Owner message must not charge autonomous fuse")
		}
	})
}

func TestResolveRuntimeWorkspaces(t *testing.T) {
	globalDir := t.TempDir()
	mgr := &Manager{globalDir: globalDir}

	t.Run("empty workspaces creates scratch dir", func(t *testing.T) {
		room := protocol.WorkroomSummary{ID: "rm-scratch"}
		member := protocol.WorkroomMember{CoworkerID: "alice"}

		primary, addDirs, isRO, scratch, err := mgr.resolveRuntimeWorkspaces(room, member, "codex")
		if err != nil {
			t.Fatalf("resolveRuntimeWorkspaces() error = %v", err)
		}
		wantScratch := filepath.Join(globalDir, "workrooms", "rm-scratch", "scratch")
		if primary != wantScratch || scratch != wantScratch {
			t.Fatalf("primary=%q scratch=%q, want %q", primary, scratch, wantScratch)
		}
		if len(addDirs) != 0 || isRO {
			t.Fatalf("addDirs=%v isRO=%v, want empty and false", addDirs, isRO)
		}
		if info, statErr := os.Stat(wantScratch); statErr != nil || !info.IsDir() {
			t.Fatalf("scratch dir not created: err=%v", statErr)
		}
	})

	t.Run("codex writable roots vs agy secondary add-dir and RO derivation", func(t *testing.T) {
		room := protocol.WorkroomSummary{
			ID: "rm-multi",
			Workspaces: []protocol.WorkroomWorkspaceMount{
				{ID: "ws-docs", Path: "/repo/docs", Access: WorkspaceAccessRO, IsPrimary: false},
				{ID: "ws-app", Path: "/repo/app", Access: WorkspaceAccessRW, IsPrimary: true},
				{
					ID:     "ws-lib",
					Path:   "/repo/lib",
					Access: WorkspaceAccessRW,
					GitWorktree: &protocol.WorkroomGitWorktree{
						Enabled:      true,
						WorktreePath: "/wt/lib",
					},
				},
			},
		}

		// Member with default rw on ws-app and ws-lib, ro on ws-docs.
		rwMember := protocol.WorkroomMember{CoworkerID: "dev"}
		primary, addDirs, isRO, scratch, err := mgr.resolveRuntimeWorkspaces(room, rwMember, "codex")
		if err != nil {
			t.Fatalf("codex resolve error = %v", err)
		}
		if primary != "/repo/app" || scratch != "" || isRO {
			t.Fatalf("codex primary=%q scratch=%q isRO=%v", primary, scratch, isRO)
		}
		if !reflect.DeepEqual(addDirs, []string{"/repo/app", "/wt/lib"}) {
			t.Fatalf("codex writable roots = %v, want [/repo/app /wt/lib]", addDirs)
		}

		// Same member on agy: secondary mounts only.
		primary, addDirs, isRO, _, err = mgr.resolveRuntimeWorkspaces(room, rwMember, "agy")
		if err != nil {
			t.Fatalf("agy resolve error = %v", err)
		}
		if primary != "/repo/app" || isRO {
			t.Fatalf("agy primary=%q isRO=%v", primary, isRO)
		}
		if !reflect.DeepEqual(addDirs, []string{"/repo/docs", "/wt/lib"}) {
			t.Fatalf("agy secondary dirs = %v, want [/repo/docs /wt/lib]", addDirs)
		}

		// Member overridden to RO on all RW mounts -> effectively RO.
		roMember := protocol.WorkroomMember{
			CoworkerID: "reviewer",
			WorkspaceAccess: map[string]string{
				"ws-app": WorkspaceAccessRO,
				"ws-lib": WorkspaceAccessRO,
			},
		}
		_, addDirs, isRO, _, err = mgr.resolveRuntimeWorkspaces(room, roMember, "codex")
		if err != nil {
			t.Fatalf("ro member resolve error = %v", err)
		}
		if !isRO || len(addDirs) != 0 {
			t.Fatalf("ro member isRO=%v addDirs=%v, want true and empty", isRO, addDirs)
		}
	})

	t.Run("empty primary mount path rejected", func(t *testing.T) {
		room := protocol.WorkroomSummary{
			ID: "rm-bad",
			Workspaces: []protocol.WorkroomWorkspaceMount{
				{ID: "ws-1", Path: "   ", Access: WorkspaceAccessRW, IsPrimary: true},
			},
		}
		_, _, _, _, err := mgr.resolveRuntimeWorkspaces(room, protocol.WorkroomMember{CoworkerID: "dev"}, "codex")
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("empty primary path err = %v, want ErrInvalidInput", err)
		}
	})
}

func TestWriteRoomTokenFileAndEnsureDirNoSymlink(t *testing.T) {
	t.Run("writes 0600 token file in 0700 dirs and cleans up", func(t *testing.T) {
		globalDir := t.TempDir()
		mgr := &Manager{globalDir: globalDir}

		tokPath, err := mgr.writeRoomTokenFile("rm-1234", "secret-tok-1")
		if err != nil {
			t.Fatalf("writeRoomTokenFile() error = %v", err)
		}
		data, err := os.ReadFile(tokPath)
		if err != nil {
			t.Fatalf("ReadFile(%q) error = %v", tokPath, err)
		}
		if string(data) != "secret-tok-1\n" {
			t.Fatalf("token file content = %q, want %q", string(data), "secret-tok-1\n")
		}

		if fi, err := os.Lstat(tokPath); err != nil {
			t.Fatalf("Lstat(%q) error = %v", tokPath, err)
		} else if fi.Mode().Perm() != 0o600 {
			t.Fatalf("token file perm = %o, want 0600", fi.Mode().Perm())
		}
		if di, err := os.Lstat(mgr.roomTokenDir()); err != nil {
			t.Fatalf("Lstat(tokenDir) error = %v", err)
		} else if di.Mode().Perm() != 0o700 {
			t.Fatalf("token dir perm = %o, want 0700", di.Mode().Perm())
		}

		// Overwrite existing regular file cleanly.
		if _, err := mgr.writeRoomTokenFile("rm-1234", "secret-tok-2"); err != nil {
			t.Fatalf("overwrite writeRoomTokenFile() error = %v", err)
		}
		data, _ = os.ReadFile(tokPath)
		if string(data) != "secret-tok-2\n" {
			t.Fatalf("overwritten content = %q, want %q", string(data), "secret-tok-2\n")
		}

		mgr.CleanupRoomTokenFile("rm-1234")
		if _, err := os.Lstat(tokPath); !os.IsNotExist(err) {
			t.Fatalf("expected token file removed, got err=%v", err)
		}
	})

	t.Run("rejects symlink directory", func(t *testing.T) {
		globalDir := t.TempDir()
		realDir := t.TempDir()
		mgr := &Manager{globalDir: globalDir}

		workroomsDir := filepath.Join(globalDir, "workrooms")
		if err := os.MkdirAll(workroomsDir, 0o700); err != nil {
			t.Fatalf("MkdirAll error = %v", err)
		}
		if err := os.Symlink(realDir, filepath.Join(workroomsDir, "_tokens")); err != nil {
			t.Fatalf("Symlink error = %v", err)
		}

		if _, err := mgr.writeRoomTokenFile("rm-symdir", "tok"); err == nil {
			t.Fatalf("expected error when _tokens dir is a symlink")
		}
	})

	t.Run("rejects symlink leaf token file", func(t *testing.T) {
		globalDir := t.TempDir()
		mgr := &Manager{globalDir: globalDir}

		tokenDir := mgr.roomTokenDir()
		if err := os.MkdirAll(tokenDir, 0o700); err != nil {
			t.Fatalf("MkdirAll error = %v", err)
		}
		victim := filepath.Join(globalDir, "victim.txt")
		if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
			t.Fatalf("WriteFile error = %v", err)
		}
		if err := os.Symlink(victim, filepath.Join(tokenDir, "rm-symfile.tok")); err != nil {
			t.Fatalf("Symlink error = %v", err)
		}

		if _, err := mgr.writeRoomTokenFile("rm-symfile", "tok"); err == nil {
			t.Fatalf("expected error when leaf token file is a symlink")
		}
		got, _ := os.ReadFile(victim)
		if string(got) != "keep" {
			t.Fatalf("victim file was modified: %q", string(got))
		}
	})

	t.Run("ensureDirNoSymlink rejects regular file and symlink", func(t *testing.T) {
		dir := t.TempDir()
		regFile := filepath.Join(dir, "not-a-dir")
		if err := os.WriteFile(regFile, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile error = %v", err)
		}
		if err := ensureDirNoSymlink(regFile); err == nil {
			t.Fatalf("expected error for regular file at dir path")
		}

		targetDir := filepath.Join(dir, "real")
		if err := os.MkdirAll(targetDir, 0o700); err != nil {
			t.Fatalf("MkdirAll error = %v", err)
		}
		symDir := filepath.Join(dir, "sym")
		if err := os.Symlink(targetDir, symDir); err != nil {
			t.Fatalf("Symlink error = %v", err)
		}
		if err := ensureDirNoSymlink(symDir); err == nil {
			t.Fatalf("expected error for symlink dir")
		}
	})
}
