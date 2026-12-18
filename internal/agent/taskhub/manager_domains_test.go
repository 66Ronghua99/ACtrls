package taskhub

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestTruncateRunes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		in       string
		maxRunes int
		want     string
	}{
		{name: "empty", in: "", maxRunes: 10, want: ""},
		{name: "whitespace_only", in: "  \t\n ", maxRunes: 10, want: ""},
		{name: "non_positive_limit", in: "hello", maxRunes: 0, want: ""},
		{name: "negative_limit", in: "hello", maxRunes: -3, want: ""},
		{name: "shorter_than_limit", in: "  hello  ", maxRunes: 10, want: "hello"},
		{name: "exact_limit", in: "hello", maxRunes: 5, want: "hello"},
		{name: "ascii_truncated", in: "  abcdef  ", maxRunes: 3, want: "abc"},
		{name: "utf8_multibyte_truncated", in: "  你好世界abc  ", maxRunes: 3, want: "你好世"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := truncateRunes(tc.in, tc.maxRunes); got != tc.want {
				t.Fatalf("truncateRunes(%q, %d) = %q, want %q", tc.in, tc.maxRunes, got, tc.want)
			}
		})
	}
}

func TestScopeFilterKind(t *testing.T) {
	t.Parallel()

	if got := scopeFilterKind(""); got != "global" {
		t.Fatalf("scopeFilterKind(\"\") = %q, want %q", got, "global")
	}
	if got := scopeFilterKind("/tmp/repo"); got != "project" {
		t.Fatalf("scopeFilterKind(\"/tmp/repo\") = %q, want %q", got, "project")
	}
}

func TestMatchBotInRegistry(t *testing.T) {
	t.Parallel()

	if got := matchBotInRegistry(nil, "dev.code", ""); got != nil {
		t.Fatalf("expected nil for nil registry, got %+v", got)
	}

	reg := &ScopeRegistry{
		Bots: map[string]BotSpec{
			"zeta-bot": {
				ID:      "zeta-bot",
				Accepts: []string{"dev.code", "code.review"},
			},
			"alpha-bot": {
				ID:      "alpha-bot",
				Accepts: []string{"dev.code"},
			},
			"review-only": {
				ID:      "review-only",
				Accepts: []string{"code.review"},
			},
		},
	}

	// Deterministic lexicographical match when targetBotID is empty.
	got := matchBotInRegistry(reg, "dev.code", "")
	if got == nil || got.ID != "alpha-bot" {
		t.Fatalf("expected alpha-bot for dev.code, got %+v", got)
	}
	// Mutating the returned copy must not mutate the registry entry.
	got.ID = "mutated"
	if reg.Bots["alpha-bot"].ID != "alpha-bot" {
		t.Fatalf("registry BotSpec was mutated through returned pointer")
	}

	// Explicit targetBotID selects that bot when it accepts the taskType.
	got = matchBotInRegistry(reg, "dev.code", "zeta-bot")
	if got == nil || got.ID != "zeta-bot" {
		t.Fatalf("expected zeta-bot for targeted dev.code, got %+v", got)
	}

	// Explicit targetBotID that does not accept the taskType returns nil.
	if got := matchBotInRegistry(reg, "dev.code", "review-only"); got != nil {
		t.Fatalf("expected nil when target bot does not accept taskType, got %+v", got)
	}

	// Explicit targetBotID that does not exist returns nil.
	if got := matchBotInRegistry(reg, "dev.code", "missing-bot"); got != nil {
		t.Fatalf("expected nil for unknown target bot, got %+v", got)
	}

	// Unknown taskType returns nil.
	if got := matchBotInRegistry(reg, "unknown.type", ""); got != nil {
		t.Fatalf("expected nil for unknown taskType, got %+v", got)
	}
}

func TestComputeTaskGroupCounts(t *testing.T) {
	t.Parallel()

	if got := computeTaskGroupCounts(nil); got != (protocol.TaskGroupCounts{}) {
		t.Fatalf("expected zero counts for nil tasks, got %+v", got)
	}

	tasks := []Task{
		{Status: TaskStatusStaged},
		{Status: TaskStatusPendingApproval},
		{Status: TaskStatusReady},
		{Status: TaskStatusReady},
		{Status: TaskStatusRunning},
		{Status: TaskStatusGateChecking},
		{Status: TaskStatusNeedsYou},
		{Status: TaskStatusCompleted},
		{Status: TaskStatusFailed},
		{Status: TaskStatusCancelled},
	}
	got := computeTaskGroupCounts(tasks)
	want := protocol.TaskGroupCounts{
		Total:           10,
		Staged:          1,
		PendingApproval: 1,
		Ready:           2,
		Running:         1,
		GateChecking:    1,
		NeedsYou:        1,
		Completed:       1,
		Failed:          1,
		Cancelled:       1,
	}
	if got != want {
		t.Fatalf("computeTaskGroupCounts() = %+v, want %+v", got, want)
	}
}

func TestDeriveTaskGroupStatus(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		status string
		counts protocol.TaskGroupCounts
		want   string
	}{
		{
			name:   "non_active_passthrough_draft",
			status: TaskGroupStatusDraft,
			counts: protocol.TaskGroupCounts{Total: 1, NeedsYou: 1},
			want:   TaskGroupStatusDraft,
		},
		{
			name:   "non_active_passthrough_paused",
			status: TaskGroupStatusPaused,
			counts: protocol.TaskGroupCounts{Total: 1, Running: 1},
			want:   TaskGroupStatusPaused,
		},
		{
			name:   "active_empty",
			status: TaskGroupStatusActive,
			counts: protocol.TaskGroupCounts{},
			want:   TaskGroupStatusActive,
		},
		{
			name:   "needs_you_highest_priority",
			status: TaskGroupStatusActive,
			counts: protocol.TaskGroupCounts{Total: 3, NeedsYou: 1, Running: 1, Failed: 1},
			want:   TaskStatusNeedsYou,
		},
		{
			name:   "pending_approval_maps_to_needs_you",
			status: TaskGroupStatusActive,
			counts: protocol.TaskGroupCounts{Total: 2, PendingApproval: 1, Ready: 1},
			want:   TaskStatusNeedsYou,
		},
		{
			name:   "gate_checking_maps_to_running",
			status: TaskGroupStatusActive,
			counts: protocol.TaskGroupCounts{Total: 2, GateChecking: 1, Ready: 1},
			want:   TaskStatusRunning,
		},
		{
			name:   "staged_maps_to_ready",
			status: TaskGroupStatusActive,
			counts: protocol.TaskGroupCounts{Total: 2, Staged: 1, Failed: 1},
			want:   TaskStatusReady,
		},
		{
			name:   "failed_over_completed",
			status: TaskGroupStatusActive,
			counts: protocol.TaskGroupCounts{Total: 2, Failed: 1, Completed: 1},
			want:   TaskStatusFailed,
		},
		{
			name:   "completed_over_cancelled",
			status: TaskGroupStatusActive,
			counts: protocol.TaskGroupCounts{Total: 2, Completed: 1, Cancelled: 1},
			want:   TaskStatusCompleted,
		},
		{
			name:   "all_cancelled",
			status: TaskGroupStatusActive,
			counts: protocol.TaskGroupCounts{Total: 2, Cancelled: 2},
			want:   TaskStatusCancelled,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := deriveTaskGroupStatus(tc.status, tc.counts); got != tc.want {
				t.Fatalf("deriveTaskGroupStatus(%q, %+v) = %q, want %q", tc.status, tc.counts, got, tc.want)
			}
		})
	}
}

func TestFirstNonEmptyStr(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		vals []string
		want string
	}{
		{name: "no_args", vals: nil, want: ""},
		{name: "all_blank", vals: []string{"", "   ", "\t\n"}, want: ""},
		{name: "first_trimmed", vals: []string{"  opt-1  ", "opt-2"}, want: "opt-1"},
		{name: "skips_blanks", vals: []string{"", " \t ", "  approve ", "fallback"}, want: "approve"},
		{name: "last_non_empty", vals: []string{"", "   ", "answered"}, want: "answered"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := firstNonEmptyStr(tc.vals...); got != tc.want {
				t.Fatalf("firstNonEmptyStr(%q) = %q, want %q", tc.vals, got, tc.want)
			}
		})
	}
}

func TestToProtocolTaskSummary(t *testing.T) {
	t.Parallel()

	globalTask := Task{
		ID:     "tsk-global",
		RootID: "tsk-global",
		Type:   "ops.audit",
		Title:  "Global Audit",
		Status: TaskStatusReady,
	}
	gotGlobal := toProtocolTaskSummary(globalTask)
	if gotGlobal.ProjectName != "Global" {
		t.Fatalf("global ProjectName = %q, want %q", gotGlobal.ProjectName, "Global")
	}
	if gotGlobal.ProjectRoot != "" || gotGlobal.ID != "tsk-global" || gotGlobal.Status != TaskStatusReady {
		t.Fatalf("unexpected global summary: %+v", gotGlobal)
	}

	projTask := Task{
		ID:              "tsk-2",
		RootID:          "tsk-1",
		ParentID:        "tsk-1",
		HopCount:        2,
		Type:            "dev.code",
		Title:           "Implement refactor",
		ProjectRoot:     "/tmp/workspace/hydra-repo",
		GroupID:         "grp-legacy",
		TaskGroupID:     "tg-1",
		TargetBotID:     "dev-bot",
		AssignedBotID:   "dev-bot",
		AssignedCLI:     "agy",
		Status:          TaskStatusRunning,
		ActiveRunID:     "run-1",
		ActiveSessionID: "sess-1",
		BranchName:      "hydra/dev-bot/tsk-2",
		ResultSummary:   "in progress",
		Deliverables:    map[string]string{"branch": "hydra/dev-bot/tsk-2"},
		DependsOn:       []string{"tsk-0"},
		DependsMode:     "all",
		CreatedBy:       "owner",
		Archived:        true,
		CreatedAt:       1000,
		UpdatedAt:       2000,
		RuntimeOverride: &protocol.TaskRuntimeOverride{Model: "o3", Effort: "high"},
	}
	gotProj := toProtocolTaskSummary(projTask)
	if gotProj.ProjectName != "hydra-repo" {
		t.Fatalf("project ProjectName = %q, want %q", gotProj.ProjectName, "hydra-repo")
	}
	if gotProj.ID != projTask.ID ||
		gotProj.RootID != projTask.RootID ||
		gotProj.ParentID != projTask.ParentID ||
		gotProj.HopCount != projTask.HopCount ||
		gotProj.Type != projTask.Type ||
		gotProj.Title != projTask.Title ||
		gotProj.ProjectRoot != projTask.ProjectRoot ||
		gotProj.GroupID != projTask.GroupID ||
		gotProj.TaskGroupID != projTask.TaskGroupID ||
		gotProj.TargetBotID != projTask.TargetBotID ||
		gotProj.AssignedBotID != projTask.AssignedBotID ||
		gotProj.AssignedCLI != projTask.AssignedCLI ||
		gotProj.Status != projTask.Status ||
		gotProj.ActiveRunID != projTask.ActiveRunID ||
		gotProj.ActiveSessionID != projTask.ActiveSessionID ||
		gotProj.BranchName != projTask.BranchName ||
		gotProj.ResultSummary != projTask.ResultSummary ||
		!reflect.DeepEqual(gotProj.Deliverables, projTask.Deliverables) ||
		!reflect.DeepEqual(gotProj.DependsOn, projTask.DependsOn) ||
		gotProj.DependsMode != projTask.DependsMode ||
		gotProj.CreatedBy != projTask.CreatedBy ||
		gotProj.Archived != projTask.Archived ||
		gotProj.CreatedAt != projTask.CreatedAt ||
		gotProj.UpdatedAt != projTask.UpdatedAt ||
		gotProj.RuntimeOverride != projTask.RuntimeOverride {
		t.Fatalf("toProtocolTaskSummary mismatch:\n got=%+v\nwant=%+v", gotProj, projTask)
	}
}

func TestToProtocolAsk(t *testing.T) {
	t.Parallel()

	t.Run("no_context", func(t *testing.T) {
		ask := TaskAsk{
			ID:      "ask-1",
			TaskID:  "tsk-1",
			RunID:   "run-1",
			Kind:    "question",
			Prompt:  "Proceed?",
			Options: []string{"Yes", "No"},
			Status:  AskStatusOpen,
		}
		got := toProtocolAsk(ask)
		if got.ID != ask.ID || got.TaskID != ask.TaskID || got.Prompt != ask.Prompt || got.Interaction != nil {
			t.Fatalf("unexpected ask without context: %+v", got)
		}
	})

	t.Run("value_pending_interaction", func(t *testing.T) {
		pi := protocol.PendingInteraction{
			InteractionID: "int-val",
			Kind:          "approval",
			Title:         "Run command",
		}
		got := toProtocolAsk(TaskAsk{
			ID:      "ask-val",
			Context: map[string]any{"interaction": pi},
		})
		if got.Interaction == nil || got.Interaction.InteractionID != "int-val" || got.Interaction.Kind != "approval" || got.Interaction.Title != "Run command" {
			t.Fatalf("unexpected value interaction: %+v", got.Interaction)
		}
	})

	t.Run("empty_value_pending_interaction_ignored", func(t *testing.T) {
		got := toProtocolAsk(TaskAsk{
			ID:      "ask-empty-val",
			Context: map[string]any{"interaction": protocol.PendingInteraction{}},
		})
		if got.Interaction != nil {
			t.Fatalf("expected nil interaction for empty struct value, got %+v", got.Interaction)
		}
	})

	t.Run("pointer_pending_interaction_copied", func(t *testing.T) {
		pi := &protocol.PendingInteraction{
			InteractionID: "int-ptr",
			Kind:          "question",
			Title:         "Choose option",
		}
		got := toProtocolAsk(TaskAsk{
			ID:      "ask-ptr",
			Context: map[string]any{"interaction": pi},
		})
		if got.Interaction == nil || got.Interaction.InteractionID != "int-ptr" || got.Interaction.Kind != "question" {
			t.Fatalf("unexpected pointer interaction: %+v", got.Interaction)
		}
		if got.Interaction == pi {
			t.Fatalf("expected defensive copy of *PendingInteraction")
		}
		pi.Title = "mutated"
		if got.Interaction.Title != "Choose option" {
			t.Fatalf("mutating source pointer affected converted interaction: %+v", got.Interaction)
		}
	})

	t.Run("nil_pointer_pending_interaction", func(t *testing.T) {
		var nilPI *protocol.PendingInteraction
		got := toProtocolAsk(TaskAsk{
			ID:      "ask-nil-ptr",
			Context: map[string]any{"interaction": nilPI},
		})
		if got.Interaction != nil {
			t.Fatalf("expected nil interaction for typed nil pointer, got %+v", got.Interaction)
		}
	})

	t.Run("map_json_hydrated_pending_interaction", func(t *testing.T) {
		got := toProtocolAsk(TaskAsk{
			ID: "ask-map",
			Context: map[string]any{
				"interaction": map[string]any{
					"interaction_id": "int-map",
					"kind":           "approval",
					"title":          "Approve write",
					"summary":        "Edit file",
				},
			},
		})
		if got.Interaction == nil {
			t.Fatalf("expected hydrated interaction from map, got nil")
		}
		if got.Interaction.InteractionID != "int-map" || got.Interaction.Kind != "approval" || got.Interaction.Title != "Approve write" || got.Interaction.Summary != "Edit file" {
			t.Fatalf("unexpected map-hydrated interaction: %+v", got.Interaction)
		}
	})

	t.Run("empty_or_unmarshalable_interaction_ignored", func(t *testing.T) {
		gotEmpty := toProtocolAsk(TaskAsk{
			ID:      "ask-empty-map",
			Context: map[string]any{"interaction": map[string]any{"title": "no id or kind"}},
		})
		if gotEmpty.Interaction != nil {
			t.Fatalf("expected nil interaction when both interaction_id and kind are empty, got %+v", gotEmpty.Interaction)
		}

		gotInvalid := toProtocolAsk(TaskAsk{
			ID:      "ask-bad",
			Context: map[string]any{"interaction": make(chan int)},
		})
		if gotInvalid.Interaction != nil {
			t.Fatalf("expected nil interaction for unmarshalable value, got %+v", gotInvalid.Interaction)
		}
	})
}

func TestMapStoreErr(t *testing.T) {
	t.Parallel()

	t.Run("not_found", func(t *testing.T) {
		err := mapStoreErr(fmt.Errorf("wrap: %w", ErrNotFound))
		var rpcErr *protocol.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrNotFound {
			t.Fatalf("expected ErrNotFound RPCError, got %T %v", err, err)
		}
	})

	t.Run("group_busy", func(t *testing.T) {
		err := mapStoreErr(ErrGroupBusy)
		var rpcErr *protocol.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrSessionBusy {
			t.Fatalf("expected ErrSessionBusy RPCError, got %T %v", err, err)
		}
	})

	t.Run("conflict", func(t *testing.T) {
		wrapped := fmt.Errorf("duplicate key: %w", ErrConflict)
		err := mapStoreErr(wrapped)
		var rpcErr *protocol.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrBadRequest || rpcErr.Message != wrapped.Error() {
			t.Fatalf("expected ErrBadRequest RPCError with conflict message, got %T %+v", err, err)
		}
	})

	t.Run("passthrough_and_nil", func(t *testing.T) {
		if got := mapStoreErr(nil); got != nil {
			t.Fatalf("mapStoreErr(nil) = %v, want nil", got)
		}
		sentinel := errors.New("boom")
		if got := mapStoreErr(sentinel); !errors.Is(got, sentinel) {
			t.Fatalf("mapStoreErr(sentinel) = %v, want sentinel", got)
		}
	})
}

func TestIsNotFoundErr(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "store_not_found", err: ErrNotFound, want: true},
		{name: "wrapped_store_not_found", err: fmt.Errorf("lookup: %w", ErrNotFound), want: true},
		{name: "rpc_not_found", err: &protocol.RPCError{Code: protocol.ErrNotFound, Message: "missing"}, want: true},
		{name: "wrapped_rpc_not_found", err: fmt.Errorf("rpc: %w", &protocol.RPCError{Code: protocol.ErrNotFound}), want: true},
		{name: "rpc_other_code", err: &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "bad"}, want: false},
		{name: "other_error", err: errors.New("other"), want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isNotFoundErr(tc.err); got != tc.want {
				t.Fatalf("isNotFoundErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
