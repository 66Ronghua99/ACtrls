package watcher

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/adapters/codex"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/agent/tmux"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

type pendingTestDriver struct {
	*stubNativeDriver
	mu           sync.Mutex
	nextID       int
	sendErr      error
	openErr      error
	failNextSend bool
	afterSend    func(sessionID string)
}

func newPendingTestDriver(agent string) *pendingTestDriver {
	return &pendingTestDriver{
		stubNativeDriver: &stubNativeDriver{agent: agent},
	}
}

func (d *pendingTestDriver) OpenSession(ctx context.Context, req runtime.OpenSessionRequest) (*runtime.ActiveSessionSnapshot, error) {
	d.mu.Lock()
	if d.openErr != nil {
		err := d.openErr
		d.mu.Unlock()
		return nil, err
	}
	sid := req.SessionID
	if req.CreateNew || sid == "" {
		d.nextID++
		sid = fmt.Sprintf("%s-pending-%d", d.agent, d.nextID)
	}
	d.mu.Unlock()
	req.SessionID = sid
	return d.stubNativeDriver.OpenSession(ctx, req)
}

func (d *pendingTestDriver) SendPrompt(ctx context.Context, sessionID string, input runtime.PromptInput, patch *runtime.ConfigPatch, policy config.CLIPolicy) error {
	d.mu.Lock()
	err := d.sendErr
	if d.failNextSend {
		d.failNextSend = false
		if err == nil {
			err = errors.New("simulated send failure")
		}
	}
	d.mu.Unlock()
	if err != nil {
		return err
	}
	if err := d.stubNativeDriver.SendPrompt(ctx, sessionID, input, patch, policy); err != nil {
		return err
	}
	d.mu.Lock()
	hook := d.afterSend
	d.afterSend = nil
	d.mu.Unlock()
	if hook != nil {
		hook(sessionID)
	}
	return nil
}

type legacyPendingAdapter struct {
	mu      sync.Mutex
	records map[string]adapters.SessionRecord
	root    string
	cmdErr  error
}

func (a *legacyPendingAdapter) Name() string        { return "codex" }
func (a *legacyPendingAdapter) BinaryName() string  { return "codex" }
func (a *legacyPendingAdapter) WatchRoots() []string { return []string{a.root} }
func (a *legacyPendingAdapter) Discover(_ context.Context, _ []string) ([]adapters.SessionRecord, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]adapters.SessionRecord, 0, len(a.records))
	for _, r := range a.records {
		out = append(out, r)
	}
	return out, nil
}
func (a *legacyPendingAdapter) ParseSessionFile(filePath string) (*adapters.SessionRecord, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, ok := a.records[filePath]
	if !ok {
		return nil, os.ErrNotExist
	}
	cp := r
	cp.Messages = append([]protocol.ContentMessage(nil), r.Messages...)
	return &cp, nil
}
func (a *legacyPendingAdapter) RunFollowUp(ctx context.Context, _ adapters.SessionRecord, _ string, _ adapters.PromptOptions) (*exec.Cmd, error) {
	a.mu.Lock()
	err := a.cmdErr
	a.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, "sleep", "5"), nil
}
func (a *legacyPendingAdapter) RunNewSession(_ context.Context, _, _ string, _ adapters.PromptOptions) (*exec.Cmd, error) {
	return nil, os.ErrInvalid
}

func TestFormatPendingUserMarkdown(t *testing.T) {
	cases := []struct {
		name       string
		text       string
		imageCount int
		files      []runtime.ResolvedFile
		want       string
	}{
		{
			name: "plain text trimmed",
			text: "  hello world  ",
			want: "hello world",
		},
		{
			name:       "text with single image",
			text:       "check screenshot",
			imageCount: 1,
			want:       "check screenshot\n\n[Image]",
		},
		{
			name:       "text with multiple images",
			text:       "compare these",
			imageCount: 3,
			want:       "compare these\n\n[3 images]",
		},
		{
			name:       "image only",
			text:       "   ",
			imageCount: 1,
			want:       "[Image]",
		},
		{
			name: "files only with ranges",
			text: "",
			files: []runtime.ResolvedFile{
				{RelPath: "src/app.ts"},
				{RelPath: "internal/watcher.go", StartLine: 42},
				{RelPath: "web/chat.tsx", StartLine: 10, EndLine: 25},
				{RelPath: "same/line.go", StartLine: 7, EndLine: 7},
			},
			want: "@src/app.ts @internal/watcher.go#L42 @web/chat.tsx#L10-L25 @same/line.go#L7",
		},
		{
			name:       "files and image without text",
			text:       "",
			imageCount: 2,
			files:      []runtime.ResolvedFile{{RelPath: "README.md"}},
			want:       "@README.md\n\n[2 images]",
		},
		{
			name:  "text with files keeps raw text",
			text:  "explain this file",
			files: []runtime.ResolvedFile{{RelPath: "README.md"}},
			want:  "explain this file",
		},
		{
			name: "empty everything",
			text: "  ",
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatPendingUserMarkdown(tc.text, tc.imageCount, tc.files)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPendingUserMessagesNativeSendPromptOverlayAndReconcile(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sf := filepath.Join(codexDir, "rollout-pum-1.jsonl")
	initialLines := []string{
		`{"type":"session_meta","payload":{"session_id":"pum-1","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"first prompt"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"first reply"}]}}`,
		`{"type":"event_msg","payload":{"type":"task_complete"}}`,
	}
	if err := os.WriteFile(sf, []byte(strings.Join(initialLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-pum",
		MachineName:  "pum-box",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, rec.emit)
	drv := newPendingTestDriver("codex")
	var rtMgr *runtime.Manager
	rtMgr = runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnSessionUpdated: func(ctx context.Context, agentType, sessionID string) {
			mgr.NotifySessionStateChanged(ctx, agentType, sessionID)
		},
		OnTurnFinished: func(ctx context.Context, agentType, sessionID string, turnErr error) {
			if turnErr != nil {
				mgr.MarkNativeTurnFailed(ctx, agentType, sessionID, turnErr.Error())
			} else {
				mgr.ClearNativeTurnError(agentType, sessionID)
			}
			mgr.TriggerScan(ctx)
			if rtMgr == nil || !rtMgr.IsSessionBusy(agentType, sessionID) {
				mgr.ClearPendingUserMessages(agentType, sessionID)
			}
		},
	})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "pum-1", "second prompt before flush", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt failed: %+v", rpcErr)
	}

	// 1. ReadMessages must immediately include the transient pending user message before disk write.
	msgs, err := mgr.ReadMessages(ctx, "codex", "pum-1", 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages failed: %v", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages with pending overlay, got %d: %+v", len(msgs), msgs)
	}
	pending := msgs[2]
	if pending.Seq != 3 || pending.Role != "user" || pending.Markdown != "second prompt before flush" || pending.Origin != "remote" || pending.HasCheckpoint || pending.TurnID != "" || !pending.Pending {
		t.Fatalf("unexpected pending overlay message: %+v", pending)
	}

	// 2. readFullDisplayMessages must remain pure (no synthetic pending messages).
	cs, dbSt, rpcErr := mgr.lookupSessionForAction("codex", "pum-1")
	if rpcErr != nil {
		t.Fatalf("lookup failed: %+v", rpcErr)
	}
	rawMsgs, err := mgr.readFullDisplayMessages("codex", "pum-1", cs, dbSt, true)
	if err != nil {
		t.Fatalf("readFullDisplayMessages failed: %v", err)
	}
	if len(rawMsgs) != 2 {
		t.Fatalf("expected readFullDisplayMessages to remain pure (2 msgs), got %d", len(rawMsgs))
	}

	// 3. state.db must NOT be mutated by pending user messages; buildSummary reflects transient LastUserSeq without HasUnread.
	if dbSt == nil || dbSt.LastUserSeq != 1 || dbSt.HasUnread() {
		t.Fatalf("state.db should remain unmutated (LastUserSeq=1, HasUnread=false), got %+v", dbSt)
	}
	summaries, err := mgr.ListSessions(ctx)
	if err != nil || len(summaries) != 1 {
		t.Fatalf("ListSessions failed: %v %+v", err, summaries)
	}
	if summaries[0].LastUserSeq != 3 {
		t.Fatalf("expected transient LastUserSeq=3 in summary, got %d", summaries[0].LastUserSeq)
	}
	if summaries[0].HasUnread {
		t.Fatalf("pending user message must not mark session as unread")
	}

	// 4. Simulate CLI flushing the user message to disk (possibly slightly normalized text).
	flushedLines := append(append([]string(nil), initialLines...),
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"second prompt before flush"}]}}`,
	)
	if err := os.WriteFile(sf, []byte(strings.Join(flushedLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// ReadMessages reconciles by user-message count without duplicating the prompt.
	msgsAfterFlush, err := mgr.ReadMessages(ctx, "codex", "pum-1", 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages after flush failed: %v", err)
	}
	if len(msgsAfterFlush) != 3 || msgsAfterFlush[2].Pending {
		t.Fatalf("expected 3 non-pending messages after disk flush (no duplicates), got %d: %+v", len(msgsAfterFlush), msgsAfterFlush)
	}
	if mgr.hasPendingUserMessages(mgr.runs.Key("codex", "pum-1")) {
		t.Fatalf("expected pending entry to be evicted once disk user count caught up")
	}
}

type failingTmux struct {
	*mockTmux
	mu      sync.Mutex
	sendErr error
}

func (f *failingTmux) SendPrompt(ctx context.Context, paneID, text string) error {
	f.mu.Lock()
	err := f.sendErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.mockTmux.SendPrompt(ctx, paneID, text)
}

func TestPendingUserMessagesTmuxConsecutiveIdenticalAndTTL(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sf := filepath.Join(codexDir, "rollout-tmux-1.jsonl")
	baseLines := []string{
		`{"type":"session_meta","payload":{"session_id":"tmux-1","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"initial"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}}`,
		`{"type":"event_msg","payload":{"type":"task_complete"}}`,
	}
	if err := os.WriteFile(sf, []byte(strings.Join(baseLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mockTB := &failingTmux{
		mockTmux: &mockTmux{
			panes: []tmux.PaneInfo{{
				PaneID:         "%1",
				CurrentCommand: "codex",
				CurrentPath:    projDir,
				BoundSessionID: "tmux-1",
			}},
		},
	}
	cfg := &config.Config{
		MachineID:    "m-tmux",
		MachineName:  "tmux-box",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, mockTB, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, rec.emit)
	now := time.Unix(1700000000, 0)
	var nowMu sync.Mutex
	mgr.nowFunc = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	// Failed tmux SendPrompt must roll back the pending entry.
	mockTB.mu.Lock()
	mockTB.sendErr = errors.New("tmux send failed")
	mockTB.mu.Unlock()
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "tmux-1", "fail tmux", nil, runtime.ConfigPatch{}); rpcErr == nil {
		t.Fatalf("expected tmux SendPrompt error")
	}
	if mgr.hasPendingUserMessages(mgr.runs.Key("codex", "tmux-1")) {
		t.Fatalf("expected failed tmux SendPrompt to roll back pending entry")
	}
	mockTB.mu.Lock()
	mockTB.sendErr = nil
	mockTB.mu.Unlock()

	// Send two consecutive identical prompts before disk catches up.
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "tmux-1", "continue", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("first tmux SendPrompt failed: %+v", rpcErr)
	}
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "tmux-1", "continue", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("second tmux SendPrompt failed: %+v", rpcErr)
	}

	// Verify session.updated was emitted for local_tmux with transient LastUserSeq.
	evs := rec.snapshot()
	var sawUpdatedWithSeq4 bool
	for _, ev := range evs {
		if ev.action == "session.updated" {
			if sum, ok := ev.payload.(protocol.SessionSummary); ok && sum.SessionID == "tmux-1" && sum.LastUserSeq == 4 {
				sawUpdatedWithSeq4 = true
			}
		}
	}
	if !sawUpdatedWithSeq4 {
		t.Fatalf("expected session.updated with transient LastUserSeq=4 for local_tmux")
	}

	// Both identical prompts must appear before disk writes either.
	msgs, err := mgr.ReadMessages(ctx, "codex", "tmux-1", 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages failed: %v", err)
	}
	if len(msgs) != 4 || msgs[2].Markdown != "continue" || msgs[3].Markdown != "continue" {
		t.Fatalf("expected 4 msgs with two consecutive pending prompts, got %+v", msgs)
	}

	// Disk writes the first "continue" -> first pending reconciles, second stays.
	oneWritten := append(append([]string(nil), baseLines...),
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"continue"}]}}`,
	)
	if err := os.WriteFile(sf, []byte(strings.Join(oneWritten, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	msgsOne, err := mgr.ReadMessages(ctx, "codex", "tmux-1", 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages after first write failed: %v", err)
	}
	if len(msgsOne) != 4 || msgsOne[2].Markdown != "continue" || msgsOne[3].Markdown != "continue" {
		t.Fatalf("expected 1 disk + 1 pending 'continue' (total 4), got %+v", msgsOne)
	}

	// Advance clock past non-native TTL (60s) -> remaining pending entry expires cleanly on scanAll.
	nowMu.Lock()
	now = now.Add(pendingNonNativeTTL + time.Second)
	nowMu.Unlock()
	mgr.scanAll(ctx, false)

	msgsExpired, err := mgr.ReadMessages(ctx, "codex", "tmux-1", 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages after TTL failed: %v", err)
	}
	if len(msgsExpired) != 3 {
		t.Fatalf("expected expired non-native pending entry to be cleaned up (3 msgs), got %d: %+v", len(msgsExpired), msgsExpired)
	}
}

func TestPendingUserMessagesCreateSessionAndACPRebind(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sampleFile := filepath.Join(projDir, "main.go")
	if err := os.WriteFile(sampleFile, []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	watchRoot := t.TempDir()
	s1Path := filepath.Join(watchRoot, "s1.jsonl")

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MachineID:    "m-acp",
		MachineName:  "acp-box",
		OwnerPubKey:  base64.StdEncoding.EncodeToString(pub),
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"agy"},
	}
	g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	fileSvc := files.NewService(g, nil)

	adp := &stubRewindAdapter{
		name:       "agy",
		watchRoots: []string{watchRoot},
		records: map[string]adapters.SessionRecord{
			s1Path: {
				AgentType:   "agy",
				SessionID:   "s1",
				Title:       "original task",
				ProjectPath: projDir,
				FilePath:    s1Path,
				Status:      "idle",
				UpdatedAt:   100,
				Messages: []protocol.ContentMessage{
					{Seq: 1, Role: "user", Markdown: "step 1", Timestamp: 90},
					{Seq: 2, Role: "assistant", Markdown: "done 1", Timestamp: 95},
					{Seq: 3, Role: "user", Markdown: "step 2", Timestamp: 98},
					{Seq: 4, Role: "assistant", Markdown: "done 2", Timestamp: 100},
				},
				LatestUserSeq:           3,
				LatestAssistantSeq:      4,
				LatestAssistantMarkdown: "done 2",
			},
		},
	}

	drv := newPendingTestDriver("agy")
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{adp}, nil)
	mgr.SetFileResolver(fileSvc)
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnSessionUpdated: func(ctx context.Context, agentType, sessionID string) {
			mgr.NotifySessionStateChanged(ctx, agentType, sessionID)
		},
	})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	// 1. CreateSession (native) with PNG image + file attachment (no base64 leak).
	tinyPNG := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
		0x89, 0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
		0x42, 0x60, 0x82,
	}
	pngB64 := base64.StdEncoding.EncodeToString(tinyPNG)
	created, rpcErr := mgr.CreateSession(ctx, "agy", projDir, "", []protocol.PromptAttachment{
		{Type: "project_file", Path: "main.go", StartLine: 1, EndLine: 2},
		{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "shot.png"},
	}, runtime.ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("CreateSession failed: %+v", rpcErr)
	}
	if created.LastUserSeq != 1 {
		t.Fatalf("expected created summary LastUserSeq=1, got %d", created.LastUserSeq)
	}
	createdMsgs, err := mgr.ReadMessages(ctx, "agy", created.SessionID, 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages on newly created session failed: %v", err)
	}
	if len(createdMsgs) != 1 {
		t.Fatalf("expected 1 pending user message before transcript discovery, got %+v", createdMsgs)
	}
	if createdMsgs[0].Markdown != "@main.go#L1-L2\n\n[Image]" {
		t.Fatalf("unexpected pending markdown: %q", createdMsgs[0].Markdown)
	}
	if strings.Contains(createdMsgs[0].Markdown, pngB64) {
		t.Fatalf("base64 payload leaked into pending user message")
	}

	// 2. ACP Rewind + Rebind Send: pending prompt must appear on S2 without <actrls_rebind_context> leak,
	// and S1's pending entries must be cleared.
	// Seed a synthetic pending entry on S1 first to confirm RewindSession clears it.
	s1Key := mgr.runs.Key("agy", "s1")
	mgr.enqueuePendingUserMessage(s1Key, "stale s1 pending", 2, 4, false)

	_, rpcErr = mgr.RewindSession(ctx, protocol.RewindSessionPayload{
		Agent:              "agy",
		SessionID:          "s1",
		TargetSeq:          3,
		RewindConversation: true,
	})
	if rpcErr != nil {
		t.Fatalf("RewindSession failed: %+v", rpcErr)
	}
	if mgr.hasPendingUserMessages(s1Key) {
		t.Fatalf("expected RewindSession to clear pending user messages on S1")
	}
	// Even if a pending entry existed while PendingRewindBeforeSeq > 0, ReadMessages must skip overlay.
	mgr.enqueuePendingUserMessage(s1Key, "should be hidden during pending rewind", 1, 2, false)
	rewoundMsgs, err := mgr.ReadMessages(ctx, "agy", "s1", 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages during pending rewind failed: %v", err)
	}
	if len(rewoundMsgs) != 2 {
		t.Fatalf("expected overlay skipped during PendingRewindBeforeSeq > 0 (2 msgs), got %+v", rewoundMsgs)
	}

	// Trigger failed rebind send first -> S2 pending entry must be rolled back.
	drv.mu.Lock()
	drv.failNextSend = true
	drv.mu.Unlock()
	if _, rpcErr := mgr.SendPrompt(ctx, "agy", "s1", "revised prompt fail", nil, runtime.ConfigPatch{}); rpcErr == nil {
		t.Fatalf("expected rebind SendPrompt failure")
	}

	// Now succeed on rebind send.
	rebindResp, rpcErr := mgr.SendPrompt(ctx, "agy", "s1", "revised step 2", nil, runtime.ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("rebind SendPrompt failed: %+v", rpcErr)
	}
	newSID := rebindResp.ReboundSessionID
	if newSID == "" {
		t.Fatalf("expected ReboundSessionID")
	}
	if mgr.hasPendingUserMessages(s1Key) {
		t.Fatalf("expected old S1 pending messages cleared on rebind success")
	}
	if rebindResp.Summary == nil || rebindResp.Summary.LastUserSeq != 3 {
		t.Fatalf("expected rebound summary LastUserSeq=3, got %+v", rebindResp.Summary)
	}

	// ReadMessages on S2 before S2 transcript exists on disk.
	s2Msgs, err := mgr.ReadMessages(ctx, "agy", newSID, 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages on S2 failed: %v", err)
	}
	if len(s2Msgs) != 3 {
		t.Fatalf("expected 3 messages on S2 (2 prefix + 1 pending), got %d: %+v", len(s2Msgs), s2Msgs)
	}
	if s2Msgs[2].Seq != 3 || s2Msgs[2].Markdown != "revised step 2" {
		t.Fatalf("unexpected pending message on S2: %+v", s2Msgs[2])
	}
	if strings.Contains(s2Msgs[2].Markdown, rebindContextStartTag) {
		t.Fatalf("rebind context envelope leaked into pending message: %q", s2Msgs[2].Markdown)
	}

	// Now simulate S2 transcript hitting disk with envelope + revised prompt.
	s2Path := filepath.Join(watchRoot, newSID+".jsonl")
	adp.mu.Lock()
	adp.records[s2Path] = adapters.SessionRecord{
		AgentType:   "agy",
		SessionID:   newSID,
		Title:       "original task",
		ProjectPath: projDir,
		FilePath:    s2Path,
		Status:      "running",
		UpdatedAt:   110,
		Messages: []protocol.ContentMessage{
			{
				Seq:       1,
				Role:      "user",
				Markdown:  rebindContextStartTag + "\nhistory\n" + rebindContextEndTag + "\n\nrevised step 2",
				Timestamp: 110,
			},
		},
		LatestUserSeq: 1,
	}
	adp.mu.Unlock()
	mgr.scanAll(ctx, false)

	s2AfterDisk, err := mgr.ReadMessages(ctx, "agy", newSID, 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages on S2 after disk flush failed: %v", err)
	}
	if len(s2AfterDisk) != 3 || s2AfterDisk[2].Markdown != "revised step 2" {
		t.Fatalf("expected reconciled 3 messages on S2 without duplicates or envelope, got %+v", s2AfterDisk)
	}
	if mgr.hasPendingUserMessages(mgr.runs.Key("agy", newSID)) {
		t.Fatalf("expected S2 pending entry evicted after disk discovery")
	}
}

func TestPendingUserMessagesCleanupOnErrorAbortTurnFinishedAndPrune(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sf := filepath.Join(codexDir, "rollout-clean-1.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"clean-1","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}`,
		`{"type":"event_msg","payload":{"type":"task_complete"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sf, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-clean",
		MachineName:  "clean-box",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, nil)
	drv := newPendingTestDriver("codex")
	var rtMgr *runtime.Manager
	rtMgr = runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnSessionUpdated: func(ctx context.Context, agentType, sessionID string) {
			mgr.NotifySessionStateChanged(ctx, agentType, sessionID)
		},
		OnTurnFinished: func(ctx context.Context, agentType, sessionID string, turnErr error) {
			if turnErr != nil {
				mgr.MarkNativeTurnFailed(ctx, agentType, sessionID, turnErr.Error())
			} else {
				mgr.ClearNativeTurnError(agentType, sessionID)
			}
			mgr.TriggerScan(ctx)
			if rtMgr == nil || !rtMgr.IsSessionBusy(agentType, sessionID) {
				mgr.ClearPendingUserMessages(agentType, sessionID)
			}
		},
	})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)
	key := mgr.runs.Key("codex", "clean-1")

	// 1. Failed SendPrompt rolls back pending entry.
	drv.mu.Lock()
	drv.failNextSend = true
	drv.mu.Unlock()
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "clean-1", "will fail", nil, runtime.ConfigPatch{}); rpcErr == nil {
		t.Fatalf("expected SendPrompt error")
	}
	if mgr.hasPendingUserMessages(key) {
		t.Fatalf("expected failed SendPrompt to roll back pending user message")
	}
	if msgs, _ := mgr.ReadMessages(ctx, "codex", "clean-1", 0, 50); len(msgs) != 2 {
		t.Fatalf("expected 2 msgs after failed send, got %d", len(msgs))
	}

	// 2. OnTurnFinished without disk write (e.g. /compact) clears ghost bubble.
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "clean-1", "/compact", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt /compact failed: %+v", rpcErr)
	}
	if msgs, _ := mgr.ReadMessages(ctx, "codex", "clean-1", 0, 50); len(msgs) != 3 {
		t.Fatalf("expected 3 msgs while /compact running, got %d", len(msgs))
	}
	drv.cb.OnTurnFinished(runtime.SessionKey{AgentType: "codex", SessionID: "clean-1"}, runtime.TurnOutcomeFromError("t-compact", nil))
	if mgr.hasPendingUserMessages(key) {
		t.Fatalf("expected OnTurnFinished to clear unreconciled /compact pending entry")
	}
	if msgs, _ := mgr.ReadMessages(ctx, "codex", "clean-1", 0, 50); len(msgs) != 2 {
		t.Fatalf("expected 2 msgs after /compact finished without disk write, got %d", len(msgs))
	}

	// 3. AbortSession clears pending entry immediately.
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "clean-1", "abort me", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt abort me failed: %+v", rpcErr)
	}
	if !mgr.hasPendingUserMessages(key) {
		t.Fatalf("expected pending entry before abort")
	}
	if rpcErr := mgr.AbortSession(ctx, "codex", "clean-1"); rpcErr != nil {
		t.Fatalf("AbortSession failed: %+v", rpcErr)
	}
	if mgr.hasPendingUserMessages(key) {
		t.Fatalf("expected AbortSession to clear pending entry")
	}
	drv.cb.OnTurnFinished(runtime.SessionKey{AgentType: "codex", SessionID: "clean-1"}, runtime.TurnOutcomeFromError("t-abort", nil))

	// 4. Pruning disappeared session removes pendingUserMsgs[key].
	mgr.enqueuePendingUserMessage(key, "before prune", 1, 2, false)
	if err := os.Remove(sf); err != nil {
		t.Fatal(err)
	}
	mgr.scanAll(ctx, false)
	if mgr.hasPendingUserMessages(key) {
		t.Fatalf("expected session prune to remove pendingUserMsgs[key]")
	}
}

func TestPendingUserMessagesCreateSessionConcurrentProcessExitAndIdle(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-crash",
		MachineName:  "crash-box",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, nil)
	drv := newPendingTestDriver("codex")
	var rtMgr *runtime.Manager
	rtMgr = runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnSessionUpdated: func(ctx context.Context, agentType, sessionID string) {
			mgr.NotifySessionStateChanged(ctx, agentType, sessionID)
		},
		OnTurnFinished: func(ctx context.Context, agentType, sessionID string, turnErr error) {
			if turnErr != nil {
				mgr.MarkNativeTurnFailed(ctx, agentType, sessionID, turnErr.Error())
			} else {
				mgr.ClearNativeTurnError(agentType, sessionID)
			}
			mgr.TriggerScan(ctx)
			if rtMgr == nil || !rtMgr.IsSessionBusy(agentType, sessionID) {
				mgr.ClearPendingUserMessages(agentType, sessionID)
			}
		},
	})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	t.Run("process exit removes runtime overlay before watcher registers pending entry", func(t *testing.T) {
		drv.mu.Lock()
		drv.afterSend = func(sessionID string) {
			// Simulate CLI subprocess crashing between rt.CreateSession sending the prompt
			// and watcher.Manager.CreateSession locking m.mu to register pendingUserMsgs[key].
			// handleProcessExited deletes rt.sessions[key] (so OverlaySummary returns hasOv == false)
			// and invokes OnTurnFinished -> ClearPendingUserMessages before pendingID is inserted.
			drv.cb.OnProcessExited("codex", []string{sessionID}, errors.New("simulated subprocess crash"))
		}
		drv.mu.Unlock()

		created, rpcErr := mgr.CreateSession(ctx, "codex", projDir, "first prompt before crash", nil, runtime.ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("CreateSession failed: %+v", rpcErr)
		}
		key := mgr.runs.Key("codex", created.SessionID)

		if _, hasOv := rtMgr.OverlaySummary("codex", created.SessionID); hasOv {
			t.Fatalf("expected runtime overlay to be absent after process exit")
		}
		if mgr.hasPendingUserMessages(key) {
			t.Fatalf("expected CreateSession post-registration IsSessionBusy check to evict orphaned pending user message")
		}
		if created.LastUserSeq != 0 {
			t.Fatalf("expected created summary LastUserSeq=0 after concurrent exit, got %d", created.LastUserSeq)
		}
		msgs, err := mgr.ReadMessages(ctx, "codex", created.SessionID, 0, 50)
		if err != nil {
			t.Fatalf("ReadMessages failed: %v", err)
		}
		if len(msgs) != 0 {
			t.Fatalf("expected 0 messages after concurrent process exit, got %+v", msgs)
		}

		// Even if a stub session file with 0 user messages exists on disk, scanning must not
		// surface an orphaned pending entry.
		stubFile := filepath.Join(codexDir, "rollout-"+created.SessionID+".jsonl")
		stubContent := `{"type":"session_meta","payload":{"session_id":"` + created.SessionID + `","cwd":"` + projDir + `"}}` + "\n"
		if err := os.WriteFile(stubFile, []byte(stubContent), 0o644); err != nil {
			t.Fatal(err)
		}
		mgr.scanAll(ctx, false)
		if mgr.hasPendingUserMessages(key) {
			t.Fatalf("expected no leaked pending user message after stub transcript scan")
		}
		msgsAfterScan, err := mgr.ReadMessages(ctx, "codex", created.SessionID, 0, 50)
		if err != nil {
			t.Fatalf("ReadMessages after scan failed: %v", err)
		}
		if len(msgsAfterScan) != 0 {
			t.Fatalf("expected 0 messages after stub transcript scan, got %+v", msgsAfterScan)
		}
	})

	t.Run("turn finishing idle before watcher registers pending entry", func(t *testing.T) {
		drv.mu.Lock()
		drv.afterSend = func(sessionID string) {
			drv.cb.OnTurnFinished(runtime.SessionKey{AgentType: "codex", SessionID: sessionID}, runtime.TurnOutcomeFromError("t-fast", nil))
		}
		drv.mu.Unlock()

		created, rpcErr := mgr.CreateSession(ctx, "codex", projDir, "/compact", nil, runtime.ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("CreateSession failed: %+v", rpcErr)
		}
		key := mgr.runs.Key("codex", created.SessionID)
		if mgr.hasPendingUserMessages(key) {
			t.Fatalf("expected fast idle turn during CreateSession to clear pending user message")
		}
		msgs, err := mgr.ReadMessages(ctx, "codex", created.SessionID, 0, 50)
		if err != nil {
			t.Fatalf("ReadMessages failed: %v", err)
		}
		if len(msgs) != 0 {
			t.Fatalf("expected 0 messages after fast idle CreateSession, got %+v", msgs)
		}
	})
}

func TestPendingUserMessagesLegacyFallbackAndConcurrentRace(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	watchRoot := t.TempDir()
	sf := filepath.Join(watchRoot, "legacy-1.jsonl")

	adp := &legacyPendingAdapter{
		root: watchRoot,
		records: map[string]adapters.SessionRecord{
			sf: {
				AgentType:   "codex",
				SessionID:   "legacy-1",
				Title:       "legacy",
				ProjectPath: projDir,
				FilePath:    sf,
				Status:      "idle",
				UpdatedAt:   100,
				Messages: []protocol.ContentMessage{
					{Seq: 1, Role: "user", Markdown: "hi", Timestamp: 90},
					{Seq: 2, Role: "assistant", Markdown: "hello", Timestamp: 95},
				},
				LatestUserSeq:           1,
				LatestAssistantSeq:      2,
				LatestAssistantMarkdown: "hello",
			},
		},
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-legacy",
		MachineName:  "legacy-box",
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{adp}, nil)
	ctx := context.Background()
	mgr.InitBaseline(ctx)

	// Legacy SendPrompt overlays pending user message immediately.
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "legacy-1", "legacy prompt", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("legacy SendPrompt failed: %+v", rpcErr)
	}
	defer func() { _ = mgr.AbortSession(ctx, "codex", "legacy-1") }()

	msgs, err := mgr.ReadMessages(ctx, "codex", "legacy-1", 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages failed: %v", err)
	}
	if len(msgs) != 3 || msgs[2].Markdown != "legacy prompt" {
		t.Fatalf("expected legacy pending overlay, got %+v", msgs)
	}

	// Concurrent ReadMessages + ListSessions + scanAll under -race.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_, _ = mgr.ReadMessages(ctx, "codex", "legacy-1", 0, 50)
				_, _ = mgr.ListSessions(ctx)
				if idx%2 == 0 {
					mgr.scanAll(ctx, false)
				}
			}
		}(i)
	}
	wg.Wait()
}
