package runtime

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestCodexPermissionsApprovalFailsClosed(t *testing.T) {
	reqParams := json.RawMessage(`{
		"threadId": "thr-perm",
		"reason": "Need network access",
		"permissions": {"network": ["api.example.com"]}
	}`)

	t.Run("denies cancel, empty, decline, unknown, and cancelled context", func(t *testing.T) {
		deniedCases := []struct {
			name     string
			decision string
			cancel   bool
		}{
			{name: "cancel", decision: "cancel"},
			{name: "empty", decision: ""},
			{name: "decline", decision: "decline"},
			{name: "accept_not_allowlisted", decision: "accept"},
			{name: "unknown", decision: "allow_forever"},
			{name: "ctx_cancelled", cancel: true},
		}

		for _, tc := range deniedCases {
			t.Run(tc.name, func(t *testing.T) {
				drv := NewCodexDriver(CodexDriverOptions{})
				defer drv.Shutdown(context.Background())

				drv.mu.Lock()
				drv.threads["thr-perm"] = &codexThreadMeta{
					threadID:     "thr-perm",
					turnActive:   true,
					activeTurnID: "turn-1",
				}
				drv.mu.Unlock()

				reqCh := make(chan protocol.PendingInteraction, 1)
				resolvedCh := make(chan string, 1)
				var decMu sync.Mutex
				var decisions []PermissionDecision
				drv.SetCallbacks(DriverCallbacks{
					OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
						reqCh <- item
					},
					OnInteractionResolved: func(_ SessionKey, interactionID string) {
						resolvedCh <- interactionID
					},
					OnPermissionDecision: func(_ SessionKey, dec PermissionDecision) {
						decMu.Lock()
						decisions = append(decisions, dec)
						decMu.Unlock()
					},
				})

				ctx, cancel := context.WithCancel(withServerRequestID(context.Background(), json.RawMessage(`77`)))
				defer cancel()

				type callRes struct {
					res any
					err error
				}
				done := make(chan callRes, 1)
				go func() {
					r, e := drv.handlePermissionsApproval(ctx, reqParams)
					done <- callRes{res: r, err: e}
				}()

				item := <-reqCh
				wantID := DeterministicInteractionID("codex", "thr-perm", json.RawMessage(`77`))
				if item.InteractionID != wantID {
					t.Fatalf("expected deterministic interaction ID %q, got %q", wantID, item.InteractionID)
				}

				if tc.cancel {
					cancel()
				} else {
					if err := drv.RespondInteraction(context.Background(), "thr-perm", InteractionResponse{
						InteractionID: item.InteractionID,
						Decision:      tc.decision,
					}); err != nil {
						t.Fatalf("RespondInteraction: %v", err)
					}
				}

				out := <-done
				if out.err != nil {
					t.Fatalf("handlePermissionsApproval err: %v", out.err)
				}
				m, ok := out.res.(map[string]any)
				if !ok {
					t.Fatalf("expected map result, got %T", out.res)
				}
				perms, ok := m["permissions"].(map[string]any)
				if !ok || len(perms) != 0 {
					t.Fatalf("expected empty permissions map on denial (%s), got %#v", tc.name, m["permissions"])
				}
				if m["scope"] != "turn" {
					t.Fatalf("expected scope=turn on denial, got %#v", m["scope"])
				}
				if tc.cancel {
					select {
					case rid := <-resolvedCh:
						if rid != wantID {
							t.Fatalf("expected OnInteractionResolved(%q), got %q", wantID, rid)
						}
					case <-time.After(2 * time.Second):
						t.Fatalf("expected OnInteractionResolved when cancelled unanswered")
					}
				}
				decMu.Lock()
				gotDecs := append([]PermissionDecision(nil), decisions...)
				decMu.Unlock()
				if len(gotDecs) < 2 || gotDecs[len(gotDecs)-1].Verdict != "cancelled" {
					t.Fatalf("expected cancelled permission decision audit, got %+v", gotDecs)
				}
			})
		}
	})

	t.Run("grants only turn and session", func(t *testing.T) {
		for _, allowed := range []string{"turn", "session"} {
			t.Run(allowed, func(t *testing.T) {
				drv := NewCodexDriver(CodexDriverOptions{})
				defer drv.Shutdown(context.Background())

				drv.mu.Lock()
				drv.threads["thr-perm"] = &codexThreadMeta{
					threadID:     "thr-perm",
					turnActive:   true,
					activeTurnID: "turn-1",
				}
				drv.mu.Unlock()

				reqCh := make(chan protocol.PendingInteraction, 1)
				drv.SetCallbacks(DriverCallbacks{
					OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
						reqCh <- item
					},
				})

				type callRes struct {
					res any
					err error
				}
				done := make(chan callRes, 1)
				go func() {
					r, e := drv.handlePermissionsApproval(context.Background(), reqParams)
					done <- callRes{res: r, err: e}
				}()

				item := <-reqCh
				if err := drv.RespondInteraction(context.Background(), "thr-perm", InteractionResponse{
					InteractionID: item.InteractionID,
					Decision:      allowed,
				}); err != nil {
					t.Fatalf("RespondInteraction: %v", err)
				}

				out := <-done
				if out.err != nil {
					t.Fatalf("handlePermissionsApproval err: %v", out.err)
				}
				m := out.res.(map[string]any)
				if m["scope"] != allowed {
					t.Fatalf("expected scope=%q, got %#v", allowed, m["scope"])
				}
				perms, ok := m["permissions"].(map[string]any)
				if !ok || len(perms) != 1 {
					t.Fatalf("expected granted permissions map, got %#v", m["permissions"])
				}
			})
		}
	})
}

func TestCodexStaleTurnCompletedAndTurnOutcomes(t *testing.T) {
	drv := NewCodexDriver(CodexDriverOptions{})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var outcomes []protocol.TurnOutcome
	drv.SetCallbacks(DriverCallbacks{
		OnTurnFinished: func(_ SessionKey, outcome protocol.TurnOutcome) {
			mu.Lock()
			outcomes = append(outcomes, outcome)
			mu.Unlock()
		},
	})

	drv.mu.Lock()
	drv.threads["thr-1"] = &codexThreadMeta{
		threadID:     "thr-1",
		turnActive:   true,
		activeTurnID: "turn-new",
	}
	drv.mu.Unlock()

	// Stale turn/completed and turn/failed for old turn MUST NOT terminate turn-new.
	drv.handleNotification("turn/completed", json.RawMessage(`{"threadId":"thr-1","turn":{"id":"turn-old","status":"completed"}}`))
	drv.handleNotification("turn/failed", json.RawMessage(`{"threadId":"thr-1","turn":{"id":"turn-old","error":"old error"}}`))

	mu.Lock()
	if len(outcomes) != 0 {
		mu.Unlock()
		t.Fatalf("stale turn completion/failure must not emit OnTurnFinished, got %+v", outcomes)
	}
	mu.Unlock()

	drv.mu.Lock()
	if !drv.threads["thr-1"].turnActive || drv.threads["thr-1"].activeTurnID != "turn-new" {
		drv.mu.Unlock()
		t.Fatalf("stale turn completion corrupted active turn state: %+v", drv.threads["thr-1"])
	}
	drv.mu.Unlock()

	// Test classification across turn/completed shapes and turn/failed.
	cases := []struct {
		name       string
		method     string
		turnID     string
		payload    string
		wantState  string
		wantReason string
		wantErrSub string
	}{
		{
			name:       "string_error_shape",
			method:     "turn/completed",
			turnID:     "turn-str-err",
			payload:    `{"threadId":"thr-1","turn":{"id":"turn-str-err","status":"failed","error":"upstream rate limit"}}`,
			wantState:  "error",
			wantReason: "failed",
			wantErrSub: "upstream rate limit",
		},
		{
			name:       "completed_with_non_empty_error",
			method:     "turn/completed",
			turnID:     "turn-comp-err",
			payload:    `{"threadId":"thr-1","turn":{"id":"turn-comp-err","status":"completed","error":{"message":"tool crashed","additionalDetails":"exit 137"}}}`,
			wantState:  "error",
			wantReason: "turn_error",
			wantErrSub: "tool crashed: exit 137",
		},
		{
			name:       "interrupted_server_side",
			method:     "turn/completed",
			turnID:     "turn-int",
			payload:    `{"threadId":"thr-1","turn":{"id":"turn-int","status":"interrupted"}}`,
			wantState:  "interrupted",
			wantReason: "interrupted",
		},
		{
			name:       "incomplete_truncated",
			method:     "turn/completed",
			turnID:     "turn-inc",
			payload:    `{"threadId":"thr-1","turn":{"id":"turn-inc","status":"incomplete"}}`,
			wantState:  "truncated",
			wantReason: "incomplete",
		},
		{
			name:       "max_tokens_truncated",
			method:     "turn/completed",
			turnID:     "turn-max",
			payload:    `{"threadId":"thr-1","turn":{"id":"turn-max","status":"MAX_TOKENS"}}`,
			wantState:  "truncated",
			wantReason: "max_tokens",
		},
		{
			name:       "unknown_status_fails_closed",
			method:     "turn/completed",
			turnID:     "turn-unk",
			payload:    `{"threadId":"thr-1","turn":{"id":"turn-unk","status":"timeout"}}`,
			wantState:  "error",
			wantReason: "timeout",
			wantErrSub: "timeout",
		},
		{
			name:       "turn_failed_notification",
			method:     "turn/failed",
			turnID:     "turn-fail",
			payload:    `{"threadId":"thr-1","turn":{"id":"turn-fail","error":"model overloaded"}}`,
			wantState:  "error",
			wantReason: "turn_failed",
			wantErrSub: "model overloaded",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			drv.mu.Lock()
			drv.threads["thr-1"].turnActive = true
			drv.threads["thr-1"].activeTurnID = tc.turnID
			drv.mu.Unlock()

			mu.Lock()
			outcomes = nil
			mu.Unlock()

			drv.handleNotification(tc.method, json.RawMessage(tc.payload))

			mu.Lock()
			got := append([]protocol.TurnOutcome(nil), outcomes...)
			mu.Unlock()
			if len(got) != 1 {
				t.Fatalf("expected 1 outcome, got %+v", got)
			}
			if got[0].TurnID != tc.turnID || got[0].State != tc.wantState || got[0].StopReason != tc.wantReason {
				t.Fatalf("unexpected outcome: got=%+v want=(turn=%q state=%q reason=%q)", got[0], tc.turnID, tc.wantState, tc.wantReason)
			}
			if tc.wantErrSub != "" && !strings.Contains(got[0].Error, tc.wantErrSub) {
				t.Fatalf("expected error containing %q, got %q", tc.wantErrSub, got[0].Error)
			}
		})
	}
}

func TestCodexMultiItemSegmentsAndBoundaries(t *testing.T) {
	drv := NewCodexDriver(CodexDriverOptions{})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var events []string
	drv.SetCallbacks(DriverCallbacks{
		OnTurnStarted: func(_ SessionKey, turnID string) {
			mu.Lock()
			events = append(events, "turn_started:"+turnID)
			mu.Unlock()
		},
		OnContentDelta: func(_ SessionKey, turnID, segmentID, delta string) {
			mu.Lock()
			events = append(events, "delta:"+turnID+":"+segmentID+":"+delta)
			mu.Unlock()
		},
		OnSegmentBoundary: func(_ SessionKey, turnID, segmentID, reason string) {
			mu.Lock()
			events = append(events, "boundary:"+turnID+":"+segmentID+":"+reason)
			mu.Unlock()
		},
		OnActivity: func(_ SessionKey, act protocol.LiveActivity) {
			mu.Lock()
			events = append(events, "activity:"+act.Phase+":"+act.Label)
			mu.Unlock()
		},
	})

	drv.mu.Lock()
	drv.threads["thr-seg"] = &codexThreadMeta{
		threadID:   "thr-seg",
		turnActive: true,
	}
	drv.mu.Unlock()

	drv.handleNotification("turn/started", json.RawMessage(`{"threadId":"thr-seg","turn":{"id":"turn-1"}}`))
	drv.handleNotification("item/agentMessage/delta", json.RawMessage(`{"threadId":"thr-seg","turnId":"turn-1","itemId":"msg-1","delta":"Part 1"}`))
	drv.handleNotification("item/completed", json.RawMessage(`{"threadId":"thr-seg","turnId":"turn-1","item":{"id":"msg-1","type":"agentMessage"}}`))
	drv.handleNotification("item/started", json.RawMessage(`{"threadId":"thr-seg","turnId":"turn-1","item":{"id":"cmd-1","type":"commandExecution","command":["/bin/zsh","-lc","go test ./..."]}}`))
	drv.handleNotification("item/completed", json.RawMessage(`{"threadId":"thr-seg","turnId":"turn-1","item":{"id":"cmd-1","type":"commandExecution"}}`))
	drv.handleNotification("item/agentMessage/delta", json.RawMessage(`{"threadId":"thr-seg","turnId":"turn-1","itemId":"msg-2","delta":"Part 2"}`))

	want := []string{
		"turn_started:turn-1",
		"delta:turn-1:msg-1:Part 1",
		"boundary:turn-1:msg-1:item_completed",
		"boundary:turn-1:cmd-1:tool_call",
		"activity:tool:Running: /bin/zsh -lc go test ./...",
		"activity:thinking:Thinking...",
		"delta:turn-1:msg-2:Part 2",
	}
	mu.Lock()
	got := append([]string(nil), events...)
	mu.Unlock()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected segment/boundary event sequence:\ngot:  %v\nwant: %v", got, want)
	}
}

func TestCodexCommandSliceAndFileChangeApprovalDetail(t *testing.T) {
	drv := NewCodexDriver(CodexDriverOptions{})
	defer drv.Shutdown(context.Background())

	drv.mu.Lock()
	drv.threads["thr-app"] = &codexThreadMeta{
		threadID:     "thr-app",
		turnActive:   true,
		activeTurnID: "turn-1",
	}
	drv.mu.Unlock()

	reqCh := make(chan protocol.PendingInteraction, 2)
	drv.SetCallbacks(DriverCallbacks{
		OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
			reqCh <- item
		},
	})

	// 1. Command approval with []string command.
	doneCmd := make(chan error, 1)
	go func() {
		_, err := drv.handleCommandApproval(context.Background(), json.RawMessage(`{
			"threadId": "thr-app",
			"command": ["/bin/zsh", "-lc", "go test -race ./..."],
			"cwd": "/repo"
		}`))
		doneCmd <- err
	}()
	cmdItem := <-reqCh
	if cmdItem.Summary != "/bin/zsh -lc go test -race ./..." {
		t.Fatalf("expected []string command formatted cleanly, got %q", cmdItem.Summary)
	}
	_ = drv.RespondInteraction(context.Background(), "thr-app", InteractionResponse{
		InteractionID: cmdItem.InteractionID,
		Decision:      "accept",
	})
	if err := <-doneCmd; err != nil {
		t.Fatalf("handleCommandApproval err: %v", err)
	}

	// 2. File change approval does not duplicate Reason into Detail and includes changed paths.
	doneFile := make(chan error, 1)
	go func() {
		_, err := drv.handleFileChangeApproval(context.Background(), json.RawMessage(`{
			"threadId": "thr-app",
			"reason": "Update normalizer",
			"changes": [{"path": "internal/agent/runtime/codex.go"}, {"path": "internal/agent/adapters/codex/adapter.go"}]
		}`))
		doneFile <- err
	}()
	fileItem := <-reqCh
	if fileItem.Summary != "Update normalizer" {
		t.Fatalf("unexpected file approval summary: %q", fileItem.Summary)
	}
	if strings.Contains(fileItem.Detail, "Update normalizer") {
		t.Fatalf("Detail must not duplicate Summary/Reason, got %q", fileItem.Detail)
	}
	if !strings.Contains(fileItem.Detail, "internal/agent/runtime/codex.go") || !strings.Contains(fileItem.Detail, "internal/agent/adapters/codex/adapter.go") {
		t.Fatalf("expected changed paths in Detail, got %q", fileItem.Detail)
	}
	_ = drv.RespondInteraction(context.Background(), "thr-app", InteractionResponse{
		InteractionID: fileItem.InteractionID,
		Decision:      "decline",
	})
	if err := <-doneFile; err != nil {
		t.Fatalf("handleFileChangeApproval err: %v", err)
	}
}

func TestCodexStderrRetryDiagnosticsAndCatalogTTL(t *testing.T) {
	drv := NewCodexDriver(CodexDriverOptions{})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var acts []protocol.LiveActivity
	drv.SetCallbacks(DriverCallbacks{
		OnActivity: func(_ SessionKey, act protocol.LiveActivity) {
			mu.Lock()
			acts = append(acts, act)
			mu.Unlock()
		},
	})

	drv.mu.Lock()
	drv.threads["thr-retry"] = &codexThreadMeta{
		threadID:     "thr-retry",
		turnActive:   true,
		activeTurnID: "turn-1",
	}
	drv.mu.Unlock()

	drv.handleStderrLine(false, "WARN http 429 too many requests, retrying in 2s")
	drv.handleStderrLine(false, "WARN http 429 too many requests, retrying in 2s") // rate-limited duplicate

	mu.Lock()
	if len(acts) != 1 || acts[0].Phase != "retrying" || !strings.Contains(acts[0].Label, "429") {
		mu.Unlock()
		t.Fatalf("expected single retrying activity from stderr, got %+v", acts)
	}
	mu.Unlock()

	// Verify catalog clone isolation.
	drv.mu.Lock()
	drv.catalog = &protocol.CLICatalog{
		AgentType: "codex",
		Models:    []protocol.ModelOption{{ID: "m1", Name: "M1"}},
	}
	drv.catalogFetchedAt = time.Now()
	cloned := cloneCLICatalog(drv.catalog)
	drv.mu.Unlock()

	cloned.Models[0].ID = "mutated"
	drv.mu.Lock()
	if drv.catalog.Models[0].ID != "m1" {
		drv.mu.Unlock()
		t.Fatalf("catalog Models slice was not cloned")
	}
	drv.mu.Unlock()
}

func TestCodexConnInUseRefcountAndForkLeakFreeRace(t *testing.T) {
	drv := NewCodexDriver(CodexDriverOptions{
		DefaultBinary:  os.Args[0],
		Args:           []string{"-test.run=^TestHelperCodexAppServer$"},
		ExtraEnv:       []string{"GO_WANT_CODEX_HELPER=1"},
		InitTimeout:    5 * time.Second,
		RequestTimeout: 5 * time.Second,
	})
	defer drv.Shutdown(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	policy := config.CLIPolicy{AllowFullAccess: true}

	// Open initial session, then run concurrent CloseSession + OpenSession + ListCatalog + EvictIdleProcess.
	snap, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "codex",
		ProjectPath: "/tmp",
		CreateNew:   true,
		Policy:      policy,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	// Hold an explicit conn acquisition and verify CloseSession + EvictIdleProcess do NOT tear it down.
	heldConn, releaseHeld, err := drv.acquireConn(ctx, policy)
	if err != nil {
		t.Fatalf("acquireConn: %v", err)
	}
	if err := drv.CloseSession(ctx, snap.SessionID); err != nil {
		t.Fatalf("CloseSession while inUse>0: %v", err)
	}
	drv.EvictIdleProcess(ctx, 0)
	select {
	case <-heldConn.Done():
		t.Fatalf("connection was closed while inUse > 0")
	default:
	}
	releaseHeld()

	// Concurrent stress under -race.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				if _, err := drv.ListCatalog(ctx, policy, "/tmp"); err != nil {
					t.Errorf("concurrent ListCatalog: %v", err)
				}
				return
			}
			s, err := drv.OpenSession(ctx, OpenSessionRequest{
				AgentType:   "codex",
				SessionID:   "thr-race-" + string(rune('a'+idx)),
				ProjectPath: "/tmp",
				Policy:      policy,
			})
			if err != nil {
				t.Errorf("concurrent OpenSession: %v", err)
				return
			}
			_ = drv.CloseSession(ctx, s.SessionID)
		}(i)
	}
	wg.Wait()

	// ForkSession must NOT leak an unowned d.threads[forkID] entry.
	forkID, err := drv.ForkSession(ctx, "thr-base", "/tmp", "", -1, policy)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	drv.mu.Lock()
	_, leaked := drv.threads[forkID]
	drv.mu.Unlock()
	if leaked {
		t.Fatalf("ForkSession leaked unowned d.threads[%q]", forkID)
	}
}
