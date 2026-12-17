package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestManagerLastErrorLifecycleAndSanitization(t *testing.T) {
	drv := newFakeDriver("agy")
	var mu sync.Mutex
	var liveUpdates []protocol.SessionLiveUpdateEvent
	var finishedErrs []error

	mgr := NewManager(&config.Config{
		MachineID: "m1",
		CLIPolicies: map[string]config.CLIPolicy{
			"agy": {AllowFullAccess: true},
		},
	}, nil, []Driver{drv}, ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			mu.Lock()
			liveUpdates = append(liveUpdates, ev)
			mu.Unlock()
		},
		OnTurnFinished: func(_ context.Context, _, _ string, err error) {
			mu.Lock()
			finishedErrs = append(finishedErrs, err)
			mu.Unlock()
		},
	})
	defer mgr.Shutdown(context.Background())

	now := time.Unix(1_700_000_100, 0)
	mgr.nowFunc = func() time.Time { return now }

	ctx := context.Background()
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-err", "/tmp/repo", PromptInput{Text: "hello"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt failed: %+v", rpcErr)
	}

	// Simulate turn failure with secret-bearing multiline error.
	rawErr := errors.New("API error (attempt 8/8):\nAuthorization: Bearer secret_tok_99999999 failed at https://api.example.com?key=AIzaSySecret1234567890123456: EOF")
	drv.cb.OnTurnFinished(SessionKey{AgentType: "agy", SessionID: "s-err"}, TurnOutcomeFromError("t1", rawErr))

	ov, ok := mgr.OverlaySummary("agy", "s-err")
	if !ok {
		t.Fatalf("expected session overlay")
	}
	if ov.Status != "error" || !ov.HasExecutedTurn {
		t.Fatalf("expected status=error HasExecutedTurn=true, got %+v", ov)
	}
	if strings.Contains(ov.LastError, "secret_tok_99999999") || strings.Contains(ov.LastError, "AIzaSySecret") || strings.Contains(ov.LastError, "\n") {
		t.Fatalf("expected sanitized single-line error, got %q", ov.LastError)
	}
	if !strings.Contains(ov.LastError, "EOF") || ov.LastErrorAt != now.Unix() {
		t.Fatalf("expected EOF and timestamp %d, got err=%q at=%d", now.Unix(), ov.LastError, ov.LastErrorAt)
	}

	live, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "s-err", "/tmp/repo", false)
	if rpcErr != nil {
		t.Fatalf("GetSessionLiveState failed: %+v", rpcErr)
	}
	if live.Status != "error" || live.LastError != ov.LastError || live.LastErrorAt != now.Unix() {
		t.Fatalf("unexpected live state: %+v", live)
	}
	if live.Activity == nil || live.Activity.Phase != "error" {
		t.Fatalf("expected error activity phase, got %+v", live.Activity)
	}

	mu.Lock()
	lastEv := liveUpdates[len(liveUpdates)-1]
	mu.Unlock()
	if lastEv.Activity == nil || lastEv.Activity.Phase != "error" {
		t.Fatalf("expected error live update event, got %+v", lastEv)
	}

	// Subsequent prompt clears error immediately.
	now = now.Add(30 * time.Second)
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-err", "/tmp/repo", PromptInput{Text: "continue"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("retry SendPrompt failed: %+v", rpcErr)
	}
	ov2, _ := mgr.OverlaySummary("agy", "s-err")
	if ov2.Status != "running" || ov2.LastError != "" || ov2.LastErrorAt != 0 {
		t.Fatalf("expected error cleared on retry, got %+v", ov2)
	}

	// Clean turn completion stays idle with empty error.
	drv.cb.OnTurnFinished(SessionKey{AgentType: "agy", SessionID: "s-err"}, TurnOutcomeFromError("t2", nil))
	ov3, _ := mgr.OverlaySummary("agy", "s-err")
	if ov3.Status != "idle" || ov3.LastError != "" || ov3.LastErrorAt != 0 {
		t.Fatalf("expected clean idle after success, got %+v", ov3)
	}

	// Process exit while active fires OnTurnFinished with non-nil error and error activity.
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-err", "/tmp/repo", PromptInput{Text: "boom"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt failed: %+v", rpcErr)
	}
	drv.cb.OnProcessExited("agy", []string{"s-err"}, errors.New("broken pipe"))
	mu.Lock()
	gotFinished := append([]error(nil), finishedErrs...)
	lastEv = liveUpdates[len(liveUpdates)-1]
	mu.Unlock()
	if len(gotFinished) < 3 || gotFinished[len(gotFinished)-1] == nil || !strings.Contains(gotFinished[len(gotFinished)-1].Error(), "broken pipe") {
		t.Fatalf("expected process exit error propagated to OnTurnFinished, got %+v", gotFinished)
	}
	if lastEv.Activity == nil || lastEv.Activity.Phase != "error" || !strings.Contains(lastEv.Activity.Label, "broken pipe") {
		t.Fatalf("expected error live update on process exit, got %+v", lastEv)
	}
}

func TestCodexDriverErrorNotificationWillRetry(t *testing.T) {
	drv := NewCodexDriver(CodexDriverOptions{})
	defer drv.Shutdown(context.Background())

	var activities []protocol.LiveActivity
	drv.SetCallbacks(DriverCallbacks{
		OnActivity: func(_ SessionKey, act protocol.LiveActivity) {
			activities = append(activities, act)
		},
	})

	drv.handleNotification("error", json.RawMessage(`{
		"threadId": "thr-1",
		"willRetry": true,
		"error": {
			"message": "Stream disconnected (attempt 2/5)",
			"additionalDetails": "Authorization: Bearer supersecret_12345 unexpected EOF"
		}
	}`))

	drv.handleNotification("error", json.RawMessage(`{
		"threadId": "thr-1",
		"willRetry": false,
		"error": {
			"message": "Upstream connection closed"
		}
	}`))

	if len(activities) != 2 {
		t.Fatalf("expected 2 activities, got %d: %+v", len(activities), activities)
	}
	if activities[0].Phase != "retrying" {
		t.Fatalf("expected phase=retrying, got %+v", activities[0])
	}
	if strings.Contains(activities[0].Label, "supersecret_12345") || !strings.Contains(activities[0].Label, "EOF") {
		t.Fatalf("expected sanitized retry label, got %q", activities[0].Label)
	}
	if activities[1].Phase != "error" || !strings.Contains(activities[1].Label, "Upstream connection closed") {
		t.Fatalf("expected terminal error activity, got %+v", activities[1])
	}
}

func TestACPDriverRetryErrorNotificationsAndStderr(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var activities []protocol.LiveActivity
	drv.SetCallbacks(DriverCallbacks{
		OnActivity: func(_ SessionKey, act protocol.LiveActivity) {
			mu.Lock()
			activities = append(activities, act)
			mu.Unlock()
		},
	})

	drv.mu.Lock()
	drv.sessions["s1"] = &acpSessionMeta{sessionID: "s1", activeTurn: true, turnID: "t1"}
	drv.mu.Unlock()

	// 1. session/update retry notice
	drv.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "s1",
		"update": {
			"sessionUpdate": "retrying",
			"attempt": 3,
			"maxAttempts": 8,
			"message": "Post https://api.example.com?key=AIzaSyHiddenKey1234567890123: EOF"
		}
	}`))

	// 2. session/error non-retry notice
	drv.handleNotification("session/error", json.RawMessage(`{
		"sessionId": "s1",
		"willRetry": false,
		"error": {"message": "API request timed out"}
	}`))

	// 3. Stderr retry signal (throttled on duplicate burst)
	drv.handleStderrLine("API error (attempt 4/8): unexpected EOF; retrying in 8s")
	drv.handleStderrLine("API error (attempt 4/8): unexpected EOF; retrying in 8s")
	// Unrelated debug stderr line should be ignored.
	drv.handleStderrLine("debug: loaded config from disk")

	mu.Lock()
	got := append([]protocol.LiveActivity(nil), activities...)
	mu.Unlock()

	if len(got) != 3 {
		t.Fatalf("expected 3 activities (2 notifications + 1 throttled stderr), got %d: %+v", len(got), got)
	}
	if got[0].Phase != "retrying" || !strings.Contains(got[0].Label, "attempt 3/8") || strings.Contains(got[0].Label, "AIzaSyHiddenKey") {
		t.Fatalf("unexpected retry activity: %+v", got[0])
	}
	if got[1].Phase != "error" || !strings.Contains(got[1].Label, "API request timed out") {
		t.Fatalf("unexpected error activity: %+v", got[1])
	}
	if got[2].Phase != "retrying" || !strings.Contains(got[2].Label, "unexpected EOF") {
		t.Fatalf("unexpected stderr retry activity: %+v", got[2])
	}

	// 4. parseACPPromptResultError checks non-normal stopReason and embedded errors
	if err := parseACPPromptResultError(json.RawMessage(`{"stopReason":"end_turn"}`)); err != nil {
		t.Fatalf("end_turn should not error: %v", err)
	}
	if err := parseACPPromptResultError(json.RawMessage(`{"stopReason":"cancelled"}`)); err != nil {
		t.Fatalf("cancelled should not error: %v", err)
	}
	if err := parseACPPromptResultError(json.RawMessage(`{"stopReason":"error","message":"network timeout"}`)); err == nil || !strings.Contains(err.Error(), "network timeout") {
		t.Fatalf("expected stopReason=error failure, got %v", err)
	}
}

func TestACPStderrRetryScopedByDirAndBotBroker(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy"})
	var mu sync.Mutex
	seen := make(map[string][]protocol.LiveActivity)
	drv.SetCallbacks(DriverCallbacks{
		OnActivity: func(key SessionKey, act protocol.LiveActivity) {
			mu.Lock()
			seen[key.SessionID] = append(seen[key.SessionID], act)
			mu.Unlock()
		},
	})

	drv.mu.Lock()
	drv.sessions["human-s1"] = &acpSessionMeta{sessionID: "human-s1", appDataDir: "", botBroker: false, activeTurn: true, turnID: "t1"}
	drv.sessions["bot-s1"] = &acpSessionMeta{sessionID: "bot-s1", appDataDir: "", botBroker: true, activeTurn: true, turnID: "t2"}
	drv.mu.Unlock()

	drv.handleStderrLineForDir("", true, "API error (attempt 2/8): unexpected EOF; retrying in 4s")

	mu.Lock()
	botCount := len(seen["bot-s1"])
	humanCount := len(seen["human-s1"])
	mu.Unlock()
	if botCount != 1 || humanCount != 0 {
		t.Fatalf("expected bot stderr retry attributed only to bot-s1, got bot=%d human=%d", botCount, humanCount)
	}

	drv.handleStderrLineForDir("", false, "API error (attempt 3/8): unexpected EOF; retrying in 6s")

	mu.Lock()
	botCount = len(seen["bot-s1"])
	humanCount = len(seen["human-s1"])
	mu.Unlock()
	if botCount != 1 || humanCount != 1 {
		t.Fatalf("expected human stderr retry attributed only to human-s1, got bot=%d human=%d", botCount, humanCount)
	}
}

func TestClassifyACPPromptOutcome(t *testing.T) {
	tests := []struct {
		name           string
		turnID         string
		raw            json.RawMessage
		callErr        error
		wasCancelled   bool
		wantState      string
		wantStopReason string
		wantErrSubstr  string
	}{
		{
			name:           "was_cancelled_overrides_all",
			turnID:         "t-cancel",
			raw:            json.RawMessage(`{"stopReason":"error","message":"boom"}`),
			callErr:        errors.New("rpc error"),
			wasCancelled:   true,
			wantState:      "cancelled",
			wantStopReason: "cancelled",
		},
		{
			name:           "rpc_call_error",
			turnID:         "t-rpc",
			callErr:        &JSONRPCError{Code: -32000, Message: "upstream failed", Data: json.RawMessage(`{"message":"connection reset"}`)},
			wantState:      "error",
			wantStopReason: "rpc_error",
			wantErrSubstr:  "upstream failed: connection reset",
		},
		{
			name:           "empty_result_completes",
			turnID:         "t-empty",
			raw:            nil,
			wantState:      "completed",
			wantStopReason: "end_turn",
		},
		{
			name:           "end_turn",
			turnID:         "t-end",
			raw:            json.RawMessage(`{"stopReason":"end_turn"}`),
			wantState:      "completed",
			wantStopReason: "end_turn",
		},
		{
			name:           "stop_and_completed_aliases",
			turnID:         "t-stop",
			raw:            json.RawMessage(`{"stop_reason":"completed"}`),
			wantState:      "completed",
			wantStopReason: "completed",
		},
		{
			name:           "cancelled_stop_reason",
			turnID:         "t-c1",
			raw:            json.RawMessage(`{"stopReason":"cancelled"}`),
			wantState:      "cancelled",
			wantStopReason: "cancelled",
		},
		{
			name:           "canceled_us_spelling",
			turnID:         "t-c2",
			raw:            json.RawMessage(`{"stop_reason":"canceled"}`),
			wantState:      "cancelled",
			wantStopReason: "cancelled",
		},
		{
			name:           "max_tokens",
			turnID:         "t-mt",
			raw:            json.RawMessage(`{"stopReason":"max_tokens"}`),
			wantState:      "truncated",
			wantStopReason: "max_tokens",
			wantErrSubstr:  "agent stopped early (max_tokens)",
		},
		{
			name:           "max_turn_requests_with_message",
			turnID:         "t-mtr",
			raw:            json.RawMessage(`{"stopReason":"max_turn_requests","message":"reached 50 tool rounds"}`),
			wantState:      "truncated",
			wantStopReason: "max_turn_requests",
			wantErrSubstr:  "reached 50 tool rounds",
		},
		{
			name:           "refusal_default_message",
			turnID:         "t-ref",
			raw:            json.RawMessage(`{"stopReason":"refusal"}`),
			wantState:      "interrupted",
			wantStopReason: "refusal",
			wantErrSubstr:  "agent refused to complete this request",
		},
		{
			name:           "embedded_error_object",
			turnID:         "t-errobj",
			raw:            json.RawMessage(`{"stopReason":"end_turn","error":{"message":"quota exceeded"}}`),
			wantState:      "error",
			wantStopReason: "end_turn",
			wantErrSubstr:  "quota exceeded",
		},
		{
			name:           "known_error_stop_reason",
			turnID:         "t-rl",
			raw:            json.RawMessage(`{"stopReason":"rate_limited"}`),
			wantState:      "error",
			wantStopReason: "rate_limited",
			wantErrSubstr:  "agent stopped with rate_limited",
		},
		{
			name:           "unknown_stop_reason",
			turnID:         "t-unk",
			raw:            json.RawMessage(`{"stopReason":"context_window_overflow"}`),
			wantState:      "error",
			wantStopReason: "unknown:context_window_overflow",
			wantErrSubstr:  "agent stopped with unexpected reason: context_window_overflow",
		},
		{
			name:           "malformed_json",
			turnID:         "t-bad",
			raw:            json.RawMessage(`{"stopReason":`),
			wantState:      "error",
			wantStopReason: "malformed_result",
			wantErrSubstr:  "agent returned malformed prompt result",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyACPPromptOutcome(tc.turnID, tc.raw, tc.callErr, tc.wasCancelled)
			if got.TurnID != tc.turnID {
				t.Fatalf("TurnID=%q, want %q", got.TurnID, tc.turnID)
			}
			if got.State != tc.wantState {
				t.Fatalf("State=%q, want %q (full=%+v)", got.State, tc.wantState, got)
			}
			if got.StopReason != tc.wantStopReason {
				t.Fatalf("StopReason=%q, want %q (full=%+v)", got.StopReason, tc.wantStopReason, got)
			}
			if tc.wantErrSubstr == "" && got.Error != "" {
				t.Fatalf("unexpected Error=%q", got.Error)
			}
			if tc.wantErrSubstr != "" && !strings.Contains(got.Error, tc.wantErrSubstr) {
				t.Fatalf("Error=%q, want substring %q", got.Error, tc.wantErrSubstr)
			}
		})
	}
}
