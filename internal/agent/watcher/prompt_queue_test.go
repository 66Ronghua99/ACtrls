package watcher

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/agent/adapters/agy"
	"github.com/cory/actrls/internal/agent/adapters/codex"
	"github.com/cory/actrls/internal/agent/config"
	"github.com/cory/actrls/internal/agent/files"
	"github.com/cory/actrls/internal/agent/guard"
	"github.com/cory/actrls/internal/agent/runtime"
	"github.com/cory/actrls/internal/agent/store"
	"github.com/cory/actrls/internal/agent/tmux"
	"github.com/cory/actrls/internal/protocol"
)

type queueTestDriver struct {
	agent string
	mu    sync.Mutex
	cb    runtime.DriverCallbacks

	prompts     []runtime.PromptInput
	patches     []runtime.ConfigPatch
	cancelCalls int
	onCancel    func(sessionID string, cb runtime.DriverCallbacks) error
	onSend      func(sessionID string, input runtime.PromptInput, patch *runtime.ConfigPatch, cb runtime.DriverCallbacks) error
	cfg         protocol.SessionConfigState
	sendCh      chan runtime.PromptInput
}

func newQueueTestDriver(agent string) *queueTestDriver {
	return &queueTestDriver{
		agent:  agent,
		sendCh: make(chan runtime.PromptInput, 64),
	}
}

func (d *queueTestDriver) AgentType() string                 { return d.agent }
func (d *queueTestDriver) Available(_ config.CLIPolicy) bool { return true }
func (d *queueTestDriver) SetCallbacks(cb runtime.DriverCallbacks) {
	d.mu.Lock()
	d.cb = cb
	d.mu.Unlock()
}
func (d *queueTestDriver) ListCatalog(_ context.Context, _ config.CLIPolicy, _ string) (*protocol.CLICatalog, error) {
	return &protocol.CLICatalog{
		AgentType:       d.agent,
		NativeSupported: true,
		DefaultModel:    "gpt-6.2-sol",
		Models: []protocol.ModelOption{
			{ID: "gpt-6.2-sol", Name: "GPT-6.2-Sol"},
			{ID: "gpt-6.3-pro", Name: "GPT-6.3-Pro"},
		},
		PromptCapabilities: &protocol.PromptCapabilities{Image: true, EmbeddedContext: true},
	}, nil
}
func (d *queueTestDriver) OpenSession(_ context.Context, req runtime.OpenSessionRequest) (*runtime.ActiveSessionSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	sid := req.SessionID
	if sid == "" {
		sid = "native-created-1"
	}
	d.cfg = protocol.SessionConfigState{
		PermissionMode:     "default",
		CurrentModel:       "gpt-6.2-sol",
		AvailableModels:    []protocol.ModelOption{{ID: "gpt-6.2-sol", Name: "GPT-6.2-Sol"}, {ID: "gpt-6.3-pro", Name: "GPT-6.3-Pro"}},
		PromptCapabilities: &protocol.PromptCapabilities{Image: true, EmbeddedContext: true},
		RuntimeActive:      true,
	}
	return &runtime.ActiveSessionSnapshot{SessionID: sid, Config: d.cfg}, nil
}
func (d *queueTestDriver) UpdateConfig(_ context.Context, _ string, patch runtime.ConfigPatch, _ config.CLIPolicy) (*protocol.SessionConfigState, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if patch.PermissionMode != nil {
		d.cfg.PermissionMode = *patch.PermissionMode
	}
	if patch.Model != nil {
		d.cfg.CurrentModel = *patch.Model
	}
	if patch.Effort != nil {
		d.cfg.CurrentEffort = *patch.Effort
	}
	if patch.AgentMode != nil {
		d.cfg.CurrentAgentMode = *patch.AgentMode
	}
	cp := d.cfg
	return &cp, nil
}
func (d *queueTestDriver) SendPrompt(_ context.Context, sessionID string, input runtime.PromptInput, patch *runtime.ConfigPatch, _ config.CLIPolicy) error {
	d.mu.Lock()
	fn := d.onSend
	cb := d.cb
	d.mu.Unlock()
	if fn != nil {
		if err := fn(sessionID, input, patch, cb); err != nil {
			return err
		}
	}
	d.mu.Lock()
	d.prompts = append(d.prompts, input)
	if patch != nil {
		d.patches = append(d.patches, cloneConfigPatch(*patch))
	} else {
		d.patches = append(d.patches, runtime.ConfigPatch{})
	}
	d.mu.Unlock()
	d.sendCh <- input
	return nil
}
func (d *queueTestDriver) RespondInteraction(_ context.Context, _ string, _ runtime.InteractionResponse) error {
	return nil
}
func (d *queueTestDriver) CancelTurn(_ context.Context, sessionID string) error {
	d.mu.Lock()
	d.cancelCalls++
	fn := d.onCancel
	cb := d.cb
	d.mu.Unlock()
	if fn != nil {
		return fn(sessionID, cb)
	}
	return nil
}
func (d *queueTestDriver) CloseSession(_ context.Context, _ string) error   { return nil }
func (d *queueTestDriver) EvictIdleProcess(_ context.Context, _ time.Duration) {}
func (d *queueTestDriver) Shutdown(_ context.Context) error                 { return nil }

func (d *queueTestDriver) promptCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.prompts)
}

func (d *queueTestDriver) getPrompts() []runtime.PromptInput {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]runtime.PromptInput, len(d.prompts))
	copy(out, d.prompts)
	return out
}

func (d *queueTestDriver) getPatches() []runtime.ConfigPatch {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]runtime.ConfigPatch, len(d.patches))
	copy(out, d.patches)
	return out
}

func (d *queueTestDriver) getCancelCalls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cancelCalls
}

func (d *queueTestDriver) finishTurn(sessionID string, err error) {
	d.mu.Lock()
	cb := d.cb
	d.mu.Unlock()
	if cb.OnTurnFinished != nil {
		cb.OnTurnFinished(runtime.SessionKey{AgentType: d.agent, SessionID: sessionID}, "turn-x", err)
	}
}

func (d *queueTestDriver) requestInteraction(sessionID, interactionID string) {
	d.mu.Lock()
	cb := d.cb
	d.mu.Unlock()
	if cb.OnInteractionRequested != nil {
		cb.OnInteractionRequested(runtime.SessionKey{AgentType: d.agent, SessionID: sessionID}, protocol.PendingInteraction{
			InteractionID: interactionID,
			Kind:          "approval",
			Title:         "Approve command?",
		})
	}
}

func makeTestPNG(t *testing.T, width, height int) (string, int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{
				R: uint8((x*37 + y*13) & 0xff),
				G: uint8((x*17 + y*53) & 0xff),
				B: uint8((x*71 + y*29) & 0xff),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	raw := buf.Bytes()
	return base64.StdEncoding.EncodeToString(raw), len(raw)
}

func makePaddedPNG(t *testing.T, targetBytes int) (string, int) {
	t.Helper()
	baseB64, _ := makeTestPNG(t, 2, 2)
	raw, err := base64.StdEncoding.DecodeString(baseB64)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < targetBytes {
		pad := make([]byte, targetBytes-len(raw))
		raw = append(raw, pad...)
	}
	return base64.StdEncoding.EncodeToString(raw), len(raw)
}

type queueTestHarness struct {
	root     string
	projDir  string
	codexDir string
	st       *store.StateStore
	cfg      *config.Config
	guard    *guard.Guard
	fileSvc  *files.Service
	rec      *eventRecorder
	drv      *queueTestDriver
	rtMgr    *runtime.Manager
	mgr      *Manager
}

func newQueueTestHarness(t *testing.T, sessionIDs ...string) *queueTestHarness {
	t.Helper()
	if len(sessionIDs) == 0 {
		sessionIDs = []string{"q-1"}
	}
	root := t.TempDir()
	projDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(t.TempDir(), "codex-sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, sid := range sessionIDs {
		sf := filepath.Join(codexDir, "rollout-"+sid+".jsonl")
		fixture := strings.Join([]string{
			`{"type":"session_meta","payload":{"session_id":"` + sid + `","cwd":"` + projDir + `"}}`,
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}`,
			`{"type":"event_msg","payload":{"type":"task_complete"}}`,
		}, "\n") + "\n"
		if err := os.WriteFile(sf, []byte(fixture), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ownerPub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MachineID:    "m-queue",
		MachineName:  "queue-box",
		OwnerPubKey:  base64.StdEncoding.EncodeToString(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
		CLIPolicies: map[string]config.CLIPolicy{
			"codex": {
				AllowFullAccess: true,
				AllowedModels:   []string{"gpt-6.2-sol", "gpt-6.3-pro"},
			},
		},
	}
	g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	fileSvc := files.NewService(g, config.DefaultSecretDenyGlobs())
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, rec.emit)
	mgr.SetAuditFunc(g.RecordAudit)
	mgr.SetPolicyChecker(g)
	mgr.SetFileResolver(fileSvc)

	drv := newQueueTestDriver("codex")
	var rtMgr *runtime.Manager
	rtMgr = runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnSessionUpdated: func(evCtx context.Context, agentType, sessionID string) {
			mgr.NotifySessionStateChanged(evCtx, agentType, sessionID)
		},
		OnTurnFinished: func(evCtx context.Context, agentType, sessionID string, turnErr error) {
			if turnErr != nil {
				mgr.MarkNativeTurnFailed(evCtx, agentType, sessionID, turnErr.Error())
			} else {
				mgr.ClearNativeTurnError(agentType, sessionID)
			}
			mgr.TriggerScan(evCtx)
			if rtMgr == nil || !rtMgr.IsSessionBusy(agentType, sessionID) {
				mgr.ClearPendingUserMessages(agentType, sessionID)
			}
			mgr.OnNativeTurnFinished(evCtx, agentType, sessionID, turnErr)
		},
	})
	t.Cleanup(func() {
		mgr.Stop()
		rtMgr.Shutdown(context.Background())
	})
	mgr.SetRuntime(rtMgr)
	mgr.InitBaseline(context.Background())

	return &queueTestHarness{
		root:     root,
		projDir:  projDir,
		codexDir: codexDir,
		st:       st,
		cfg:      cfg,
		guard:    g,
		fileSvc:  fileSvc,
		rec:      rec,
		drv:      drv,
		rtMgr:    rtMgr,
		mgr:      mgr,
	}
}

func waitForDriverPrompt(t *testing.T, drv *queueTestDriver, timeout time.Duration) runtime.PromptInput {
	t.Helper()
	select {
	case in := <-drv.sendCh:
		return in
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for driver SendPrompt")
		return runtime.PromptInput{}
	}
}

func waitUntilCond(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func latestQueueEvents(rec *eventRecorder) []protocol.SessionQueueUpdatedEvent {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var out []protocol.SessionQueueUpdatedEvent
	for _, ev := range rec.events {
		if ev.action == protocol.EventSessionQueueUpdated {
			if qev, ok := ev.payload.(protocol.SessionQueueUpdatedEvent); ok {
				out = append(out, qev)
			}
		}
	}
	return out
}

func TestPromptQueueFIFOAutoDispatchWithAttachmentsAndConfigPatch(t *testing.T) {
	h := newQueueTestHarness(t, "q-fifo")
	ctx := context.Background()

	// Create a project file to attach via @file.
	notesPath := filepath.Join(h.projDir, "notes.txt")
	if err := os.WriteFile(notesPath, []byte("initial content"), 0o644); err != nil {
		t.Fatal(err)
	}
	pngB64, _ := makeTestPNG(t, 4, 4)

	// Start turn 1 (immediate send).
	resp1, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-fifo", "turn 1", nil, runtime.ConfigPatch{})
	if rpcErr != nil || !resp1.OK || resp1.Queued {
		t.Fatalf("expected immediate SendPrompt, got resp=%+v err=%+v", resp1, rpcErr)
	}
	_ = waitForDriverPrompt(t, h.drv, time.Second)

	// Enqueue Q1 with image + @file + ConfigPatch.
	model := "gpt-6.3-pro"
	effort := "high"
	q1Resp, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-fifo", "queued 1", []protocol.PromptAttachment{
		{Type: "image", MIMEType: "image/png", DataBase64: pngB64, Name: "shot.png"},
		{Type: "project_file", Path: "notes.txt"},
	}, runtime.ConfigPatch{Model: &model, Effort: &effort})
	if rpcErr != nil || !q1Resp.OK || !q1Resp.Queued || q1Resp.QueuedPrompt == nil {
		t.Fatalf("expected Q1 queued, got resp=%+v err=%+v", q1Resp, rpcErr)
	}
	if q1Resp.QueuedPrompt.AttachmentCount != 2 || q1Resp.QueuedPrompt.ImageCount != 1 || len(q1Resp.QueuedPrompt.FilePaths) != 1 || q1Resp.QueuedPrompt.FilePaths[0] != "notes.txt" {
		t.Fatalf("unexpected Q1 view: %+v", q1Resp.QueuedPrompt)
	}
	// Mutate caller pointers to verify deep copy.
	model = "mutated-model"
	effort = "mutated-effort"

	// Enqueue Q2 (text-only).
	q2Resp, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-fifo", "queued 2", nil, runtime.ConfigPatch{})
	if rpcErr != nil || !q2Resp.OK || !q2Resp.Queued || len(q2Resp.QueuedPrompts) != 2 {
		t.Fatalf("expected Q2 queued (len=2), got resp=%+v err=%+v", q2Resp, rpcErr)
	}

	// Verify SessionSummary.QueuedPromptCount and GetSessionLiveState reflect 2 queued prompts.
	list, err := h.mgr.ListSessions(ctx)
	if err != nil || len(list) != 1 || list[0].QueuedPromptCount != 2 {
		t.Fatalf("expected QueuedPromptCount=2 in summary, got %+v err=%v", list, err)
	}
	live, rpcErr := h.mgr.GetSessionLiveState(ctx, "codex", "q-fifo")
	if rpcErr != nil || len(live.QueuedPrompts) != 2 || live.QueuePaused {
		t.Fatalf("unexpected live state: %+v err=%+v", live, rpcErr)
	}

	// Update notes.txt on disk BEFORE turn 1 finishes to prove fresh re-read at dispatch time.
	if err := os.WriteFile(notesPath, []byte("updated fresh content"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Clear remote origin to verify auto-dispatch re-marks remote origin.
	_ = h.st.MarkRemoteOrigin("codex", "q-fifo", false)

	// Finish turn 1 -> Q1 must auto-dispatch FIFO with fresh file content & cloned ConfigPatch.
	h.drv.finishTurn("q-fifo", nil)
	gotQ1 := waitForDriverPrompt(t, h.drv, 2*time.Second)
	if gotQ1.Text != "queued 1" || len(gotQ1.Images) != 1 || len(gotQ1.Files) != 1 || !strings.Contains(gotQ1.Files[0].Content, "updated fresh content") {
		t.Fatalf("unexpected auto-dispatched Q1 input: %+v", gotQ1)
	}
	waitUntilCond(t, time.Second, "Q1 dispatch completion & state update", func() bool {
		st, err := h.st.Get("codex", "q-fifo")
		return err == nil && st != nil && st.LastOrigin == "remote" && !h.mgr.isPromptQueueDraining("codex:q-fifo")
	})
	patches := h.drv.getPatches()
	if len(patches) < 2 || patches[1].Model == nil || *patches[1].Model != "gpt-6.3-pro" || patches[1].Effort == nil || *patches[1].Effort != "high" {
		t.Fatalf("expected deep-copied ConfigPatch on Q1, got %+v", patches)
	}

	// Finish Q1's turn -> Q2 must auto-dispatch FIFO.
	h.drv.finishTurn("q-fifo", nil)
	gotQ2 := waitForDriverPrompt(t, h.drv, 2*time.Second)
	if gotQ2.Text != "queued 2" {
		t.Fatalf("expected Q2 text, got %+v", gotQ2)
	}
	waitUntilCond(t, time.Second, "queue drained to 0", func() bool {
		return h.mgr.queuedPromptCount("codex:q-fifo") == 0 && !h.mgr.isPromptQueueDraining("codex:q-fifo")
	})

	// Finish Q2's turn cleanly.
	h.drv.finishTurn("q-fifo", nil)
	live2, rpcErr := h.mgr.GetSessionLiveState(ctx, "codex", "q-fifo")
	if rpcErr != nil || len(live2.QueuedPrompts) != 0 || live2.QueuePaused {
		t.Fatalf("expected empty queue in live state, got %+v err=%+v", live2, rpcErr)
	}
	qEvents := latestQueueEvents(h.rec)
	if len(qEvents) < 3 {
		t.Fatalf("expected session.queue_updated events across enqueue and drain, got %d", len(qEvents))
	}
}

func TestPromptQueueInsertWhileRunningAsyncSettlementNoDoubleDispatch(t *testing.T) {
	h := newQueueTestHarness(t, "q-ins-run")
	ctx := context.Background()

	if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-ins-run", "turn 1", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt turn 1: %+v", rpcErr)
	}
	_ = waitForDriverPrompt(t, h.drv, time.Second)

	r1, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-ins-run", "first queued", nil, runtime.ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("enqueue Q1: %+v", rpcErr)
	}
	r2, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-ins-run", "urgent second", nil, runtime.ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("enqueue Q2: %+v", rpcErr)
	}

	// Insert Q2 while turn 1 is still running (async CancelTurn does not settle yet).
	insResp, rpcErr := h.mgr.InsertQueuedPrompt(ctx, "codex", "q-ins-run", r2.QueuedPrompt.QueueID)
	if rpcErr != nil || !insResp.OK {
		t.Fatalf("InsertQueuedPrompt failed: resp=%+v err=%+v", insResp, rpcErr)
	}
	if h.drv.getCancelCalls() != 1 {
		t.Fatalf("expected CancelTurn called once, got %d", h.drv.getCancelCalls())
	}
	if len(insResp.QueuedPrompts) != 2 || insResp.QueuedPrompts[0].QueueID != r2.QueuedPrompt.QueueID || insResp.QueuedPrompts[0].State != "dispatching" {
		t.Fatalf("expected Q2 moved to front as dispatching, got %+v", insResp.QueuedPrompts)
	}
	if insResp.QueuedPrompts[1].QueueID != r1.QueuedPrompt.QueueID || insResp.QueuedPrompts[1].State != "queued" {
		t.Fatalf("expected Q1 queued behind Q2, got %+v", insResp.QueuedPrompts)
	}
	// Q2 must NOT dispatch before OnTurnFinished settles.
	time.Sleep(50 * time.Millisecond)
	if h.drv.promptCount() != 1 {
		t.Fatalf("expected Q2 to wait for CancelTurn settlement, got promptCount=%d", h.drv.promptCount())
	}

	// Settle cancelled turn 1 with a non-nil cancel error -> Q2 must still dispatch once!
	h.drv.finishTurn("q-ins-run", context.Canceled)
	gotUrgent := waitForDriverPrompt(t, h.drv, 2*time.Second)
	if gotUrgent.Text != "urgent second" {
		t.Fatalf("expected urgent second dispatched first, got %q", gotUrgent.Text)
	}
	waitUntilCond(t, time.Second, "Q2 draining finished", func() bool {
		return !h.mgr.isPromptQueueDraining("codex:q-ins-run")
	})

	// Finish Q2 cleanly -> Q1 auto-dispatches next!
	h.drv.finishTurn("q-ins-run", nil)
	gotFirst := waitForDriverPrompt(t, h.drv, 2*time.Second)
	if gotFirst.Text != "first queued" {
		t.Fatalf("expected first queued dispatched after urgent, got %q", gotFirst.Text)
	}
	if h.drv.promptCount() != 3 {
		t.Fatalf("expected exactly 3 total driver SendPrompt calls, got %d", h.drv.promptCount())
	}
}

func TestPromptQueueInsertWhileWaitingInputSyncIdleNoDoubleDispatch(t *testing.T) {
	// Subtest A: waiting_input -> CancelTurn transitions synchronously to idle without firing OnTurnFinished.
	t.Run("sync_without_turn_finished", func(t *testing.T) {
		h := newQueueTestHarness(t, "q-wait-a")
		ctx := context.Background()

		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-wait-a", "turn 1", nil, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatalf("SendPrompt: %+v", rpcErr)
		}
		_ = waitForDriverPrompt(t, h.drv, time.Second)

		// Transition session into waiting_input.
		h.drv.requestInteraction("q-wait-a", "int-1")
		if !h.rtMgr.IsSessionWaitingInput("codex", "q-wait-a") {
			t.Fatalf("expected session in waiting_input")
		}

		// Enqueue Q1 while waiting_input.
		q1, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-wait-a", "after wait", nil, runtime.ConfigPatch{})
		if rpcErr != nil || !q1.Queued {
			t.Fatalf("expected enqueue while waiting_input, got resp=%+v err=%+v", q1, rpcErr)
		}

		// Insert Q1: runtime.Manager.CancelTurn flips waiting_input -> idle synchronously.
		if _, rpcErr := h.mgr.InsertQueuedPrompt(ctx, "codex", "q-wait-a", q1.QueuedPrompt.QueueID); rpcErr != nil {
			t.Fatalf("InsertQueuedPrompt: %+v", rpcErr)
		}
		got := waitForDriverPrompt(t, h.drv, 2*time.Second)
		if got.Text != "after wait" {
			t.Fatalf("expected 'after wait', got %q", got.Text)
		}
		time.Sleep(50 * time.Millisecond)
		if h.drv.promptCount() != 2 {
			t.Fatalf("expected exactly 2 prompts (no double dispatch), got %d", h.drv.promptCount())
		}
	})

	// Subtest B: waiting_input -> driver ALSO fires OnTurnFinished synchronously inside CancelTurn -> still single dispatch!
	t.Run("sync_with_racing_turn_finished", func(t *testing.T) {
		h := newQueueTestHarness(t, "q-wait-b")
		ctx := context.Background()
		h.drv.onCancel = func(sessionID string, cb runtime.DriverCallbacks) error {
			if cb.OnTurnFinished != nil {
				cb.OnTurnFinished(runtime.SessionKey{AgentType: "codex", SessionID: sessionID}, "turn-c", nil)
			}
			return nil
		}

		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-wait-b", "turn 1", nil, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatalf("SendPrompt: %+v", rpcErr)
		}
		_ = waitForDriverPrompt(t, h.drv, time.Second)
		h.drv.requestInteraction("q-wait-b", "int-2")

		q1, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-wait-b", "single dispatch", nil, runtime.ConfigPatch{})
		if rpcErr != nil || !q1.Queued {
			t.Fatalf("enqueue failed: %+v %+v", q1, rpcErr)
		}
		if _, rpcErr := h.mgr.InsertQueuedPrompt(ctx, "codex", "q-wait-b", q1.QueuedPrompt.QueueID); rpcErr != nil {
			t.Fatalf("InsertQueuedPrompt: %+v", rpcErr)
		}
		got := waitForDriverPrompt(t, h.drv, 2*time.Second)
		if got.Text != "single dispatch" {
			t.Fatalf("unexpected prompt: %q", got.Text)
		}
		time.Sleep(50 * time.Millisecond)
		if h.drv.promptCount() != 2 {
			t.Fatalf("expected exactly 2 prompts without double dispatch, got %d", h.drv.promptCount())
		}
	})
}

func TestPromptQueuePauseOnAbortTurnErrorReadOnlyAndResumeViaInsert(t *testing.T) {
	t.Run("plain_abort_pauses_and_insert_resumes", func(t *testing.T) {
		h := newQueueTestHarness(t, "q-abort")
		ctx := context.Background()

		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-abort", "turn 1", nil, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatal(rpcErr)
		}
		_ = waitForDriverPrompt(t, h.drv, time.Second)

		q1, _ := h.mgr.SendPrompt(ctx, "codex", "q-abort", "queued A", nil, runtime.ConfigPatch{})
		q2, _ := h.mgr.SendPrompt(ctx, "codex", "q-abort", "queued B", nil, runtime.ConfigPatch{})

		// Plain Stop (AbortSession) must pause queue and prevent auto-dispatch.
		if rpcErr := h.mgr.AbortSession(ctx, "codex", "q-abort"); rpcErr != nil {
			t.Fatalf("AbortSession: %+v", rpcErr)
		}
		h.drv.finishTurn("q-abort", context.Canceled)
		time.Sleep(60 * time.Millisecond)
		if h.drv.promptCount() != 1 {
			t.Fatalf("expected no auto-dispatch after plain Stop, got promptCount=%d", h.drv.promptCount())
		}
		live, rpcErr := h.mgr.GetSessionLiveState(ctx, "codex", "q-abort")
		if rpcErr != nil || !live.QueuePaused || live.QueuePauseReason != "Session was stopped" || len(live.QueuedPrompts) != 2 {
			t.Fatalf("expected paused queue after Stop, got %+v err=%+v", live, rpcErr)
		}
		if live.QueuedPrompts[0].State != "paused" || live.QueuedPrompts[1].State != "paused" {
			t.Fatalf("expected paused item states, got %+v", live.QueuedPrompts)
		}

		// Sending another prompt while idle+paused must enqueue behind paused items instead of jumping ahead.
		q3, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-abort", "queued C", nil, runtime.ConfigPatch{})
		if rpcErr != nil || !q3.Queued || !q3.QueuePaused || len(q3.QueuedPrompts) != 3 {
			t.Fatalf("expected SendPrompt while paused to enqueue paused, got resp=%+v err=%+v", q3, rpcErr)
		}

		// Insert Q2 while idle + paused: dispatches Q2 immediately and unpauses Q1 & Q3!
		if _, rpcErr := h.mgr.InsertQueuedPrompt(ctx, "codex", "q-abort", q2.QueuedPrompt.QueueID); rpcErr != nil {
			t.Fatalf("InsertQueuedPrompt while idle+paused: %+v", rpcErr)
		}
		gotB := waitForDriverPrompt(t, h.drv, 2*time.Second)
		if gotB.Text != "queued B" {
			t.Fatalf("expected queued B dispatched, got %q", gotB.Text)
		}
		waitUntilCond(t, time.Second, "Q2 draining done", func() bool {
			return !h.mgr.isPromptQueueDraining("codex:q-abort")
		})

		// Completing Q2 cleanly resumes FIFO for Q1!
		h.drv.finishTurn("q-abort", nil)
		gotA := waitForDriverPrompt(t, h.drv, 2*time.Second)
		if gotA.Text != "queued A" || q1.QueuedPrompt.Text != "queued A" {
			t.Fatalf("expected queued A auto-dispatched after unpause, got %q", gotA.Text)
		}
	})

	t.Run("turn_error_pauses_with_sanitized_reason", func(t *testing.T) {
		h := newQueueTestHarness(t, "q-err")
		ctx := context.Background()

		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-err", "turn 1", nil, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatal(rpcErr)
		}
		_ = waitForDriverPrompt(t, h.drv, time.Second)
		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-err", "queued after err", nil, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatal(rpcErr)
		}

		h.drv.finishTurn("q-err", errors.New("API failure: Bearer secret_token_1234567890 timeout"))
		time.Sleep(60 * time.Millisecond)
		if h.drv.promptCount() != 1 {
			t.Fatalf("expected no auto-dispatch on turn error, got %d", h.drv.promptCount())
		}
		live, rpcErr := h.mgr.GetSessionLiveState(ctx, "codex", "q-err")
		if rpcErr != nil || !live.QueuePaused || len(live.QueuedPrompts) != 1 {
			t.Fatalf("expected paused queue on turn error, got %+v err=%+v", live, rpcErr)
		}
		if strings.Contains(live.QueuePauseReason, "secret_token_1234567890") || !strings.Contains(live.QueuePauseReason, "timeout") {
			t.Fatalf("expected sanitized pause reason, got %q", live.QueuePauseReason)
		}
	})

	t.Run("pause_all_on_readonly", func(t *testing.T) {
		h := newQueueTestHarness(t, "q-ro-1", "q-ro-2")
		ctx := context.Background()

		for _, sid := range []string{"q-ro-1", "q-ro-2"} {
			if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", sid, "turn 1", nil, runtime.ConfigPatch{}); rpcErr != nil {
				t.Fatal(rpcErr)
			}
			_ = waitForDriverPrompt(t, h.drv, time.Second)
			if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", sid, "queued-"+sid, nil, runtime.ConfigPatch{}); rpcErr != nil {
				t.Fatal(rpcErr)
			}
		}

		h.mgr.PauseAllPromptQueues(ctx, "Machine switched to read-only mode")
		h.drv.finishTurn("q-ro-1", nil)
		h.drv.finishTurn("q-ro-2", nil)
		time.Sleep(60 * time.Millisecond)
		if h.drv.promptCount() != 2 {
			t.Fatalf("expected no auto-dispatch after PauseAllPromptQueues, got %d", h.drv.promptCount())
		}
		for _, sid := range []string{"q-ro-1", "q-ro-2"} {
			live, rpcErr := h.mgr.GetSessionLiveState(ctx, "codex", sid)
			if rpcErr != nil || !live.QueuePaused || live.QueuePauseReason != "Machine switched to read-only mode" {
				t.Fatalf("expected %s paused for readonly, got %+v err=%+v", sid, live, rpcErr)
			}
		}
	})
}

func TestPromptQueueCancelValidAndNotFound(t *testing.T) {
	h := newQueueTestHarness(t, "q-cancel")
	ctx := context.Background()

	if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-cancel", "turn 1", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	_ = waitForDriverPrompt(t, h.drv, time.Second)

	q1, _ := h.mgr.SendPrompt(ctx, "codex", "q-cancel", "one", nil, runtime.ConfigPatch{})
	q2, _ := h.mgr.SendPrompt(ctx, "codex", "q-cancel", "two", nil, runtime.ConfigPatch{})

	// Non-existent queue_id returns ERR_NOT_FOUND.
	if _, rpcErr := h.mgr.CancelQueuedPrompt(ctx, "codex", "q-cancel", "qp-does-not-exist"); rpcErr == nil || rpcErr.Code != protocol.ErrNotFound {
		t.Fatalf("expected ERR_NOT_FOUND, got %+v", rpcErr)
	}

	// Cancel Q1 leaves only Q2.
	resp, rpcErr := h.mgr.CancelQueuedPrompt(ctx, "codex", "q-cancel", q1.QueuedPrompt.QueueID)
	if rpcErr != nil || !resp.OK || len(resp.QueuedPrompts) != 1 || resp.QueuedPrompts[0].QueueID != q2.QueuedPrompt.QueueID {
		t.Fatalf("unexpected CancelQueuedPrompt response: %+v err=%+v", resp, rpcErr)
	}

	// Cancel Q2 clears queue completely.
	resp2, rpcErr := h.mgr.CancelQueuedPrompt(ctx, "codex", "q-cancel", q2.QueuedPrompt.QueueID)
	if rpcErr != nil || !resp2.OK || len(resp2.QueuedPrompts) != 0 || resp2.QueuePaused {
		t.Fatalf("expected empty queue after cancelling all items, got %+v err=%+v", resp2, rpcErr)
	}
	list, _ := h.mgr.ListSessions(ctx)
	if len(list) != 1 || list[0].QueuedPromptCount != 0 {
		t.Fatalf("expected QueuedPromptCount=0, got %+v", list)
	}
}

func TestPromptQueuePolicyReCheckAndFileGuardBeforeAutoDispatch(t *testing.T) {
	t.Run("readonly_policy_blocks_auto_dispatch_and_restores_head", func(t *testing.T) {
		h := newQueueTestHarness(t, "q-pol")
		ctx := context.Background()

		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-pol", "turn 1", nil, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatal(rpcErr)
		}
		_ = waitForDriverPrompt(t, h.drv, time.Second)
		q1, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-pol", "will fail readonly", nil, runtime.ConfigPatch{})
		if rpcErr != nil || !q1.Queued {
			t.Fatalf("enqueue failed: %+v %+v", q1, rpcErr)
		}

		// Flip Guard to readonly directly (without calling PauseAllPromptQueues) so auto-dispatch
		// must catch it via PolicyChecker re-verification!
		if err := h.guard.SetMode(config.ModeReadOnly); err != nil {
			t.Fatal(err)
		}
		h.drv.finishTurn("q-pol", nil)

		waitUntilCond(t, 2*time.Second, "failed auto-dispatch restored as paused", func() bool {
			live, err := h.mgr.GetSessionLiveState(ctx, "codex", "q-pol")
			return err == nil && live.QueuePaused && len(live.QueuedPrompts) == 1 && live.QueuedPrompts[0].State == "paused"
		})
		if h.drv.promptCount() != 1 {
			t.Fatalf("expected driver SendPrompt blocked by readonly re-check, got %d", h.drv.promptCount())
		}
		live, _ := h.mgr.GetSessionLiveState(ctx, "codex", "q-pol")
		if live.QueuedPrompts[0].QueueID != q1.QueuedPrompt.QueueID || !strings.Contains(strings.ToLower(live.QueuePauseReason), "read-only") {
			t.Fatalf("expected Q1 restored at head with read-only reason, got %+v", live)
		}
	})

	t.Run("symlink_escape_and_secret_file_blocked", func(t *testing.T) {
		h := newQueueTestHarness(t, "q-file")
		ctx := context.Background()

		// Create a valid file and a secret file + outside file.
		safeFile := filepath.Join(h.projDir, "doc.txt")
		if err := os.WriteFile(safeFile, []byte("safe"), 0o644); err != nil {
			t.Fatal(err)
		}
		secretFile := filepath.Join(h.projDir, ".env")
		if err := os.WriteFile(secretFile, []byte("API_KEY=123"), 0o644); err != nil {
			t.Fatal(err)
		}
		outsideFile := filepath.Join(t.TempDir(), "outside.txt")
		if err := os.WriteFile(outsideFile, []byte("outside secret"), 0o644); err != nil {
			t.Fatal(err)
		}

		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-file", "turn 1", nil, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatal(rpcErr)
		}
		_ = waitForDriverPrompt(t, h.drv, time.Second)

		// Fast-fail: .env secret file rejected immediately on enqueue.
		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-file", "read secret", []protocol.PromptAttachment{
			{Type: "project_file", Path: ".env"},
		}, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected fast-fail ERR_PATH_FORBIDDEN for .env on enqueue, got %+v", rpcErr)
		}

		// Fast-fail: invalid base64 image rejected immediately on enqueue.
		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-file", "bad img", []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: "not-valid-base64!!!"},
		}, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("expected fast-fail ERR_BAD_REQUEST for bad base64, got %+v", rpcErr)
		}

		// Enqueue with valid doc.txt, then replace doc.txt with a symlink escaping allowed_roots before dispatch.
		q1, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-file", "inspect doc", []protocol.PromptAttachment{
			{Type: "project_file", Path: "doc.txt"},
		}, runtime.ConfigPatch{})
		if rpcErr != nil || !q1.Queued {
			t.Fatalf("expected valid @file enqueue, got resp=%+v err=%+v", q1, rpcErr)
		}

		if err := os.Remove(safeFile); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideFile, safeFile); err != nil {
			t.Fatal(err)
		}

		h.drv.finishTurn("q-file", nil)
		waitUntilCond(t, 2*time.Second, "symlink escape paused queue", func() bool {
			live, err := h.mgr.GetSessionLiveState(ctx, "codex", "q-file")
			return err == nil && live.QueuePaused && len(live.QueuedPrompts) == 1 && live.QueuedPrompts[0].State == "paused"
		})
		if h.drv.promptCount() != 1 {
			t.Fatalf("expected symlink escape blocked before driver SendPrompt, got %d", h.drv.promptCount())
		}
	})
}

func TestPromptQueueCapsCountAndImageBytes(t *testing.T) {
	t.Run("max_20_per_session", func(t *testing.T) {
		h := newQueueTestHarness(t, "q-cap-n")
		ctx := context.Background()

		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-cap-n", "turn 1", nil, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatal(rpcErr)
		}
		_ = waitForDriverPrompt(t, h.drv, time.Second)

		for i := 0; i < maxQueuedPromptsPerSession; i++ {
			resp, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-cap-n", fmt.Sprintf("item %d", i+1), nil, runtime.ConfigPatch{})
			if rpcErr != nil || !resp.Queued {
				t.Fatalf("enqueue %d failed: resp=%+v err=%+v", i+1, resp, rpcErr)
			}
		}
		// 21st must fail with ERR_BAD_REQUEST.
		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-cap-n", "item 21", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("expected ERR_BAD_REQUEST on 21st queued prompt, got %+v", rpcErr)
		}
	})

	t.Run("max_24mib_images_across_sessions", func(t *testing.T) {
		h := newQueueTestHarness(t, "q-img-1", "q-img-2")
		ctx := context.Background()

		for _, sid := range []string{"q-img-1", "q-img-2"} {
			if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", sid, "turn 1", nil, runtime.ConfigPatch{}); rpcErr != nil {
				t.Fatal(rpcErr)
			}
			_ = waitForDriverPrompt(t, h.drv, time.Second)
		}

		// Each prompt attaches 3 x 2MiB PNGs = 6 MiB (exact maxTotalImageBytes per prompt).
		img2MiB, imgLen := makePaddedPNG(t, 2<<20)
		if imgLen != 2<<20 {
			t.Fatalf("expected 2MiB image, got %d", imgLen)
		}
		threeImgs := []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: img2MiB, Name: "a.png"},
			{Type: "image", MIMEType: "image/png", DataBase64: img2MiB, Name: "b.png"},
			{Type: "image", MIMEType: "image/png", DataBase64: img2MiB, Name: "c.png"},
		}

		// 2 prompts x 6 MiB on q-img-1 (12 MiB) + 2 prompts x 6 MiB on q-img-2 (12 MiB) = 24 MiB total.
		var firstQID string
		for i := 0; i < 2; i++ {
			r1, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-img-1", "img batch", threeImgs, runtime.ConfigPatch{})
			if rpcErr != nil || !r1.Queued {
				t.Fatalf("q-img-1 batch %d failed: %+v", i, rpcErr)
			}
			if firstQID == "" {
				firstQID = r1.QueuedPrompt.QueueID
			}
			r2, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-img-2", "img batch", threeImgs, runtime.ConfigPatch{})
			if rpcErr != nil || !r2.Queued {
				t.Fatalf("q-img-2 batch %d failed: %+v", i, rpcErr)
			}
		}

		// Next image (even 1 small PNG) exceeds 24 MiB daemon cap -> ERR_BAD_REQUEST.
		smallB64, _ := makeTestPNG(t, 2, 2)
		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-img-1", "over cap", []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: smallB64, Name: "tiny.png"},
		}, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("expected ERR_BAD_REQUEST when exceeding 24 MiB cap, got %+v", rpcErr)
		}

		// Cancelling one 6 MiB queued prompt frees memory so a new image prompt succeeds.
		if _, rpcErr := h.mgr.CancelQueuedPrompt(ctx, "codex", "q-img-1", firstQID); rpcErr != nil {
			t.Fatalf("CancelQueuedPrompt: %+v", rpcErr)
		}
		if resp, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-img-1", "fits now", []protocol.PromptAttachment{
			{Type: "image", MIMEType: "image/png", DataBase64: smallB64, Name: "tiny.png"},
		}, runtime.ConfigPatch{}); rpcErr != nil || !resp.Queued {
			t.Fatalf("expected enqueue to succeed after freeing image budget, got resp=%+v err=%+v", resp, rpcErr)
		}
	})
}

func TestPromptQueueNonNativeRejectedRewindClearsAndStopDrops(t *testing.T) {
	t.Run("non_native_local_tmux_and_orca_still_return_busy", func(t *testing.T) {
		root := t.TempDir()
		projDir := filepath.Join(root, "repo")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		codexDir := filepath.Join(t.TempDir(), "codex")
		if err := os.MkdirAll(codexDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sf := filepath.Join(codexDir, "rollout-tmux-1.jsonl")
		// Running session on disk (unclosed task_started) + local_tmux pane bound.
		fixture := strings.Join([]string{
			`{"type":"session_meta","payload":{"session_id":"tmux-1","cwd":"` + projDir + `"}}`,
			`{"type":"event_msg","payload":{"type":"task_started"}}`,
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"running"}]}}`,
		}, "\n") + "\n"
		if err := os.WriteFile(sf, []byte(fixture), 0o644); err != nil {
			t.Fatal(err)
		}

		// Also create a fallback managed session (no native driver registered for codex when rt=nil).
		// And a session with PendingRewindBeforeSeq > 0.
		sfRewind := filepath.Join(codexDir, "rollout-pending-rw.jsonl")
		rwFixture := strings.Join([]string{
			`{"type":"session_meta","payload":{"session_id":"pending-rw","cwd":"` + projDir + `"}}`,
			`{"type":"event_msg","payload":{"type":"task_started"}}`,
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"running"}]}}`,
		}, "\n") + "\n"
		if err := os.WriteFile(sfRewind, []byte(rwFixture), 0o644); err != nil {
			t.Fatal(err)
		}

		// Also create an external Orca agy session running on disk.
		orcaRoot := filepath.Join(t.TempDir(), "orca-agy")
		orcaLogs := filepath.Join(orcaRoot, "hash123", "brain", "orca-1", ".system_generated", "logs")
		if err := os.MkdirAll(orcaLogs, 0o755); err != nil {
			t.Fatal(err)
		}
		orcaTranscript := `{"type":"USER_INPUT","content":"orca task","project_path":"` + projDir + `","created_at":"2026-12-15T10:00:00Z"}` + "\n"
		if err := os.WriteFile(filepath.Join(orcaLogs, "transcript.jsonl"), []byte(orcaTranscript), 0o644); err != nil {
			t.Fatal(err)
		}

		st, err := store.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.SetPendingRewind("codex", "pending-rw", 1, "revise me"); err != nil {
			t.Fatal(err)
		}
		cfg := &config.Config{
			MachineID:    "m-non",
			AllowedRoots: []string{root},
			EnabledCLIs:  []string{"codex", "agy"},
		}
		mt := &mockTmux{panes: []tmux.PaneInfo{{
			PaneID:         "%5",
			CurrentCommand: "codex",
			CurrentPath:    projDir,
			BoundSessionID: "tmux-1",
		}}}
		mgr := NewManager(cfg, st, mt, []adapters.AgentAdapter{
			codex.New(codexDir, "codex"),
			agy.New(filepath.Join(t.TempDir(), "empty-brain"), "agy").WithOrcaSessionsRoot(orcaRoot),
		}, nil)
		drvCodex := newQueueTestDriver("codex")
		drvAgy := newQueueTestDriver("agy")
		rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drvCodex, drvAgy}, runtime.ManagerCallbacks{})
		defer rtMgr.Shutdown(context.Background())
		mgr.SetRuntime(rtMgr)
		mgr.InitBaseline(context.Background())

		// 1. local_tmux busy session must return ERR_SESSION_BUSY, never enqueue.
		if _, rpcErr := mgr.SendPrompt(context.Background(), "codex", "tmux-1", "hi", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
			t.Fatalf("expected ERR_SESSION_BUSY for local_tmux session, got %+v", rpcErr)
		}
		// 2. External Orca session (AppDataDir != "") must return ERR_SESSION_BUSY when busy, never enqueue.
		if resp, rpcErr := mgr.SendPrompt(context.Background(), "agy", "orca-1", "start orca turn", nil, runtime.ConfigPatch{}); rpcErr != nil || resp.Queued {
			t.Fatalf("expected first SendPrompt on idle Orca session to start turn, got resp=%+v err=%+v", resp, rpcErr)
		}
		if _, rpcErr := mgr.SendPrompt(context.Background(), "agy", "orca-1", "hi while busy", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
			t.Fatalf("expected ERR_SESSION_BUSY for busy external Orca session, got %+v", rpcErr)
		}
		// 3. Session with PendingRewindBeforeSeq > 0 must return ERR_SESSION_BUSY, never enqueue.
		if _, rpcErr := mgr.SendPrompt(context.Background(), "codex", "pending-rw", "hi", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
			t.Fatalf("expected ERR_SESSION_BUSY for pending-rewind session, got %+v", rpcErr)
		}
		// 4. Fallback managed session without native runtime must return ERR_SESSION_BUSY, never enqueue.
		mgrNoRT := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, nil)
		mgrNoRT.InitBaseline(context.Background())
		if _, rpcErr := mgrNoRT.SendPrompt(context.Background(), "codex", "tmux-1", "hi", nil, runtime.ConfigPatch{}); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
			t.Fatalf("expected ERR_SESSION_BUSY for fallback non-native session, got %+v", rpcErr)
		}
	})

	t.Run("rewind_clears_queued_prompts_and_stop_drops_queues", func(t *testing.T) {
		h := newQueueTestHarness(t, "q-rw")
		ctx := context.Background()

		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-rw", "turn 1", nil, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatal(rpcErr)
		}
		_ = waitForDriverPrompt(t, h.drv, time.Second)
		if _, rpcErr := h.mgr.SendPrompt(ctx, "codex", "q-rw", "will be cleared", nil, runtime.ConfigPatch{}); rpcErr != nil {
			t.Fatal(rpcErr)
		}

		// Stop active turn so session is idle with 1 paused queued prompt.
		if rpcErr := h.mgr.AbortSession(ctx, "codex", "q-rw"); rpcErr != nil {
			t.Fatal(rpcErr)
		}
		h.drv.finishTurn("q-rw", nil)

		// Rewind session -> must clear queued prompt and emit session.queue_updated with empty queue.
		rwResp, rpcErr := h.mgr.RewindSession(ctx, protocol.RewindSessionPayload{
			Agent:              "codex",
			SessionID:          "q-rw",
			TargetSeq:          1,
			RewindConversation: true,
		})
		if rpcErr != nil || !rwResp.OK {
			t.Fatalf("RewindSession failed: resp=%+v err=%+v", rwResp, rpcErr)
		}
		if h.mgr.queuedPromptCount("codex:q-rw") != 0 {
			t.Fatalf("expected queue cleared after RewindSession")
		}
		qEvs := latestQueueEvents(h.rec)
		if len(qEvs) == 0 || len(qEvs[len(qEvs)-1].QueuedPrompts) != 0 {
			t.Fatalf("expected final session.queue_updated with empty queue, got %+v", qEvs)
		}

		// Manager.Stop cleanly drops queues and blocks subsequent enqueues.
		h.mgr.Stop()
		if _, rpcErr := h.mgr.InsertQueuedPrompt(ctx, "codex", "q-rw", "qp-any"); rpcErr == nil || rpcErr.Code != protocol.ErrInternal {
			t.Fatalf("expected ERR_INTERNAL after Manager.Stop(), got %+v", rpcErr)
		}
	})
}
