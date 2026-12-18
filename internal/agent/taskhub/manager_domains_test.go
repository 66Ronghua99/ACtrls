package taskhub

import (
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
