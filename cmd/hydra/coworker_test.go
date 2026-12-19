package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/agent/coworker"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func setupCoworkerUDSFixture(t *testing.T) (sockPath, roomID, roomToken, tokenFile string, mgr *coworker.Manager) {
	t.Helper()
	tmp := t.TempDir()
	globalDir := filepath.Join(tmp, ".hydra")
	st, err := coworker.OpenStore(filepath.Join(globalDir, "coworkers.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	roster := coworker.NewRoster(globalDir, st, nil)
	for _, id := range []string{"lead", "dev"} {
		if _, err := roster.Create(protocol.CreateCoworkerRequest{
			ID:      id,
			Name:    strings.ToUpper(id),
			Runtime: protocol.CoworkerRuntimeSpec{CLI: "codex"},
			SoulMD:  "# " + id,
		}); err != nil {
			t.Fatalf("roster.Create(%s): %v", id, err)
		}
	}

	sockDir, err := os.MkdirTemp("/tmp", "hcw-*")
	if err != nil {
		t.Fatalf("MkdirTemp sockDir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath = filepath.Join(sockDir, "cw.sock")
	mgr, err = coworker.NewManager(coworker.ManagerConfig{
		MachineID: "m1",
		GlobalDir: globalDir,
		SockPath:  sockPath,
		Store:     st,
		Roster:    roster,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(mgr.Shutdown)

	room, err := st.CreateWorkroom(coworker.CreateWorkroomInput{
		ID:             "rm-cli-test",
		Title:          "CLI Test Room",
		LeadCoworkerID: "lead",
		Members: []protocol.WorkroomMember{
			{RoomID: "rm-cli-test", CoworkerID: "lead", DisplayName: "LEAD", Status: coworker.MemberStatusIdle},
			{RoomID: "rm-cli-test", CoworkerID: "dev", DisplayName: "DEV", Status: coworker.MemberStatusIdle},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkroom: %v", err)
	}
	roomID = room.ID
	roomToken, err = st.GetWorkroomToken(roomID)
	if err != nil {
		t.Fatalf("GetWorkroomToken: %v", err)
	}
	tokenFile = filepath.Join(tmp, "room.tok")
	if err := os.WriteFile(tokenFile, []byte(roomToken+"\n"), 0o600); err != nil {
		t.Fatalf("write tokenFile: %v", err)
	}

	srv := coworker.NewUDSServer(sockPath, mgr)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("UDSServer.Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	return sockPath, roomID, roomToken, tokenFile, mgr
}

func TestCoworkerCLI_RoundTripEnvAndFlags(t *testing.T) {
	sockPath, roomID, roomToken, tokenFile, _ := setupCoworkerUDSFixture(t)

	t.Setenv("HYDRA_COWORKER_SOCK", sockPath)
	t.Setenv("HYDRA_WORKROOM_ID", roomID)
	t.Setenv("HYDRA_COWORKER_ID", "lead")
	t.Setenv("HYDRA_ROOM_TOKEN", roomToken)

	run := func(stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		err := runCoworkerCmd(args, coworkerGlobalOverrides{
			stdout: &out,
			stdin:  strings.NewReader(stdin),
		})
		return out.String(), err
	}

	// 1. send via positional args + comma-separated --to
	out, err := run("", "send", "--to", "@dev", "--kind", "handoff", "Please", "implement", "T4")
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if !strings.Contains(out, "Sent message #") {
		t.Fatalf("unexpected send output: %q", out)
	}

	// 2. send via --body-file and verify dev receives it via inbox --peek then inbox
	bodyFile := filepath.Join(t.TempDir(), "msg.md")
	if err := os.WriteFile(bodyFile, []byte("Body from file"), 0o600); err != nil {
		t.Fatalf("write bodyFile: %v", err)
	}
	if _, err := run("", "send", "--to", "@dev", "--body-file", bodyFile); err != nil {
		t.Fatalf("send --body-file failed: %v", err)
	}

	// Dev sends a reply while still having unread messages -> verify piggybacked unread notice!
	out, err = run("Replying from stdin", "--coworker", "dev", "--token-file", tokenFile, "send", "--to", "@lead")
	if err != nil {
		t.Fatalf("dev send via stdin failed: %v", err)
	}
	if !strings.Contains(out, "[Inbox Notice: 2 unread message(s)") {
		t.Fatalf("expected piggybacked unread notice in send output, got: %q", out)
	}

	// 3. inbox --peek does not advance watermark; inbox without --peek consumes.
	peekOut, err := run("", "--coworker", "dev", "inbox", "--peek", "--json")
	if err != nil {
		t.Fatalf("inbox --peek failed: %v", err)
	}
	var peekResp struct {
		OK       bool                       `json:"ok"`
		Messages []protocol.WorkroomMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(peekOut), &peekResp); err != nil {
		t.Fatalf("unmarshal peek json: %v (raw=%q)", err, peekOut)
	}
	if !peekResp.OK || len(peekResp.Messages) != 2 {
		t.Fatalf("expected 2 unread messages on peek, got %+v", peekResp)
	}

	consumeOut, err := run("", "--coworker", "dev", "inbox")
	if err != nil {
		t.Fatalf("inbox consume failed: %v", err)
	}
	if !strings.Contains(consumeOut, "Please implement T4") || !strings.Contains(consumeOut, "Body from file") {
		t.Fatalf("expected both messages in inbox output, got: %q", consumeOut)
	}

	emptyOut, err := run("", "--coworker", "dev", "inbox")
	if err != nil {
		t.Fatalf("second inbox failed: %v", err)
	}
	if !strings.Contains(emptyOut, "Inbox is empty.") {
		t.Fatalf("expected empty inbox after consume, got: %q", emptyOut)
	}

	// 4. memory: both flag form (--append / --show) and preamble subcommand form (append / show)
	if _, err := run("", "memory", "--append", "Always verify Ed25519 signatures."); err != nil {
		t.Fatalf("memory --append failed: %v", err)
	}
	if _, err := run("", "memory", "append", "Keep diffs minimal."); err != nil {
		t.Fatalf("memory append failed: %v", err)
	}
	memOut, err := run("", "memory", "--show")
	if err != nil {
		t.Fatalf("memory --show failed: %v", err)
	}
	if !strings.Contains(memOut, "Always verify Ed25519 signatures.") || !strings.Contains(memOut, "Keep diffs minimal.") {
		t.Fatalf("unexpected memory output: %q", memOut)
	}

	// 5. refresh
	refOut, err := run("", "refresh", "--summary", "Completed phase 1", "--continue", "Proceed to phase 2")
	if err != nil {
		t.Fatalf("refresh failed: %v", err)
	}
	if !strings.Contains(refOut, "Context refresh scheduled.") {
		t.Fatalf("unexpected refresh output: %q", refOut)
	}

	// 6. idle
	idleOut, err := run("", "idle", "--note", "waiting for reviewer")
	if err != nil {
		t.Fatalf("idle failed: %v", err)
	}
	if !strings.Contains(idleOut, "Marked idle.") {
		t.Fatalf("unexpected idle output: %q", idleOut)
	}

	// 7. complete (Lead only)
	compOut, err := run("", "complete", "--summary", "All tasks verified and complete.")
	if err != nil {
		t.Fatalf("complete failed: %v", err)
	}
	if !strings.Contains(compOut, "marked completed") {
		t.Fatalf("unexpected complete output: %q", compOut)
	}
}

func TestCoworkerCLI_AuthAndValidationErrors(t *testing.T) {
	sockPath, roomID, _, _, _ := setupCoworkerUDSFixture(t)
	t.Setenv("HYDRA_COWORKER_SOCK", sockPath)
	t.Setenv("HYDRA_WORKROOM_ID", roomID)
	t.Setenv("HYDRA_COWORKER_ID", "lead")
	t.Setenv("HYDRA_ROOM_TOKEN", "wrong-token")

	var out bytes.Buffer
	err := runCoworkerCmd([]string{"inbox"}, coworkerGlobalOverrides{stdout: &out, stdin: strings.NewReader("")})
	if err == nil || !strings.Contains(err.Error(), "invalid room token") {
		t.Fatalf("expected invalid room token error, got: %v", err)
	}

	// Missing --to on send fails locally before hitting socket.
	err = runCoworkerCmd([]string{"send", "--body", "hello"}, coworkerGlobalOverrides{stdout: &out, stdin: strings.NewReader("")})
	if err == nil || !strings.Contains(err.Error(), "--to is required") {
		t.Fatalf("expected --to required error, got: %v", err)
	}
}

func TestCoworkerCLI_AtLeadAndStdinSummaryAndSpecialChars(t *testing.T) {
	sockPath, roomID, _, tokenFile, mgr := setupCoworkerUDSFixture(t)

	run := func(coworkerID, stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		full := append([]string{"--sock", sockPath, "--room", roomID, "--coworker", coworkerID, "--token-file", tokenFile}, args...)
		err := runCoworkerCmd(full, coworkerGlobalOverrides{
			stdout: &out,
			stdin:  strings.NewReader(stdin),
		})
		return out.String(), err
	}

	// Member sends Markdown containing backticks, $VAR, $(cmd), and quotes via --body-file - to @lead.
	specialBody := "Check `internal/agent/coworker/dispatcher.go` and `$HOME` and `$(echo SHOULD_NOT_RUN)`."
	out, err := run("dev", specialBody, "send", "--to", "@lead", "--kind", "handoff", "--body-file", "-")
	if err != nil {
		t.Fatalf("send --to @lead --body-file - failed: %v", err)
	}
	if !strings.Contains(out, "Sent message #") {
		t.Fatalf("unexpected send output: %q", out)
	}

	inbox, err := mgr.InboxForCoworker(roomID, "lead", false, 10)
	if err != nil {
		t.Fatalf("InboxForCoworker: %v", err)
	}
	if len(inbox.Messages) != 1 || inbox.Messages[0].BodyMD != specialBody {
		t.Fatalf("expected exact specialBody delivered to @lead, got %+v", inbox.Messages)
	}
	if len(inbox.Messages[0].Recipients) != 1 || inbox.Messages[0].Recipients[0] != "lead" {
		t.Fatalf("expected @lead normalized to [lead], got %+v", inbox.Messages[0].Recipients)
	}

	// complete --summary-file - reads multiline Markdown from stdin cleanly.
	summary := "Done: verified `hydra coworker` and `$PATH` isolation."
	compOut, err := run("lead", summary, "complete", "--summary-file", "-")
	if err != nil {
		t.Fatalf("complete --summary-file - failed: %v", err)
	}
	if !strings.Contains(compOut, "marked completed") {
		t.Fatalf("unexpected complete output: %q", compOut)
	}
	room, err := mgr.Store().GetWorkroom(roomID)
	if err != nil {
		t.Fatalf("GetWorkroom: %v", err)
	}
	if room.CompletionSummary != summary {
		t.Fatalf("expected completion summary %q, got %q", summary, room.CompletionSummary)
	}
}
