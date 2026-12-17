package clidesc

import (
	"encoding/json"
	"testing"
)

func TestNormalizeAgentTypeAndLookup(t *testing.T) {
	for _, tc := range []struct {
		in     string
		want   string
		wantOK bool
	}{
		{"agy", "agy", true},
		{" AGY ", "agy", true},
		{"codex", "codex", true},
		{"omp", "omp", true},
		{"kimi-code", "kimi-code", true},
		{"kimi", "kimi-code", true},
		{"KIMI", "kimi-code", true},
		{"unknown-cli", "unknown-cli", false},
		{"", "", false},
	} {
		if got := NormalizeAgentType(tc.in); got != tc.want {
			t.Errorf("NormalizeAgentType(%q) = %q, want %q", tc.in, got, tc.want)
		}
		desc, ok := Lookup(tc.in)
		if ok != tc.wantOK {
			t.Errorf("Lookup(%q) ok = %v, want %v", tc.in, ok, tc.wantOK)
		}
		if ok && desc.AgentType != tc.want {
			t.Errorf("Lookup(%q).AgentType = %q, want %q", tc.in, desc.AgentType, tc.want)
		}
	}
}

func TestIsPrivilegedAgentMode(t *testing.T) {
	clis := []string{"agy", "codex", "omp", "kimi-code", "kimi"}
	safeModes := []string{"", "   ", "default", "plan", "ask", "edit", "code", "normal", "safe"}
	privModes := []string{
		"auto",
		"yolo",
		"bypass",
		"bypassPermissions",
		"full-access",
		"acceptEdits",
		"dontAsk",
		"neverAsk",
		"dangerously-skip-permissions",
		"unknown-future-mode",
		"custom_mode",
		"---",
	}

	for _, cli := range clis {
		for _, mode := range safeModes {
			if IsPrivilegedAgentMode(cli, mode) {
				t.Errorf("IsPrivilegedAgentMode(%q, %q) = true, want false (safe)", cli, mode)
			}
		}
		for _, mode := range privModes {
			if !IsPrivilegedAgentMode(cli, mode) {
				t.Errorf("IsPrivilegedAgentMode(%q, %q) = false, want true (privileged/fail-closed)", cli, mode)
			}
		}
	}

	// Codex-specific safe modes
	for _, mode := range []string{"suggest", "read-only", "workspace-write"} {
		if IsPrivilegedAgentMode("codex", mode) {
			t.Errorf("IsPrivilegedAgentMode(codex, %q) = true, want false", mode)
		}
	}

	// Unknown CLI fails closed for non-empty modes, safe for empty mode
	if IsPrivilegedAgentMode("unknown", "") {
		t.Errorf("IsPrivilegedAgentMode(unknown, '') = true, want false")
	}
	if !IsPrivilegedAgentMode("unknown", "default") {
		t.Errorf("IsPrivilegedAgentMode(unknown, 'default') = false, want true (fail-closed)")
	}
}

func TestIsInteractiveQuestion(t *testing.T) {
	tests := []struct {
		name     string
		agent    string
		title    string
		kind     string
		rawInput string
		want     bool
	}{
		{
			name:     "agy ask_question exact title",
			agent:    "agy",
			title:    "ask_question",
			kind:     "",
			rawInput: `{}`,
			want:     true,
		},
		{
			name:     "agy elicitation kind",
			agent:    "agy",
			title:    "Elicitation",
			kind:     "elicitation",
			rawInput: `{}`,
			want:     true,
		},
		{
			name:     "agy elicitation requestedSchema",
			agent:    "agy",
			title:    "Form input",
			kind:     "other",
			rawInput: `{"requestedSchema":{"type":"object"}}`,
			want:     true,
		},
		{
			name:     "codex requestUserInput title",
			agent:    "codex",
			title:    "requestUserInput",
			kind:     "other",
			rawInput: ``,
			want:     true,
		},
		{
			name:     "codex item/tool/requestUserInput kind",
			agent:    "codex",
			title:    "Clarify",
			kind:     "item/tool/requestUserInput",
			rawInput: ``,
			want:     true,
		},
		{
			name:     "omp ask kind",
			agent:    "omp",
			title:    "Need input",
			kind:     "ask",
			rawInput: ``,
			want:     true,
		},
		{
			name:     "kimi-code question payload",
			agent:    "kimi-code",
			title:    "Clarification",
			kind:     "other",
			rawInput: `{"questions":[{"question":"Proceed?"}]}`,
			want:     true,
		},
		{
			name:     "kimi alias single question field",
			agent:    "kimi",
			title:    "Clarify",
			kind:     "other",
			rawInput: `{"question":"Which branch?"}`,
			want:     true,
		},
		{
			name:     "execute command mentioning interactive question is NOT a question",
			agent:    "agy",
			title:    `git commit -m "fix: interactive question"`,
			kind:     "execute",
			rawInput: `{"command":"git commit -m \"fix: interactive question\""}`,
			want:     false,
		},
		{
			name:     "other kind with command payload is NOT a question",
			agent:    "omp",
			title:    "ask_question",
			kind:     "other",
			rawInput: `{"command":"echo ask_question"}`,
			want:     false,
		},
		{
			name:     "other kind with file path payload is NOT a question",
			agent:    "kimi-code",
			title:    "ask_question",
			kind:     "other",
			rawInput: `{"file_path":"/tmp/question.md","question":"ignored"}`,
			want:     false,
		},
		{
			name:     "empty questions array is NOT a question",
			agent:    "agy",
			title:    "metadata tool",
			kind:     "other",
			rawInput: `{"questions":[]}`,
			want:     false,
		},
		{
			name:     "edit tool kind is NOT a question",
			agent:    "codex",
			title:    "requestUserInput",
			kind:     "edit",
			rawInput: `{"questions":["x"]}`,
			want:     false,
		},
		{
			name:     "unknown agent without question payload returns false",
			agent:    "unknown",
			title:    "ask_question",
			kind:     "ask_question",
			rawInput: `{}`,
			want:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := IsInteractiveQuestion(tc.agent, tc.title, tc.kind, json.RawMessage(tc.rawInput))
			if got != tc.want {
				t.Fatalf("IsInteractiveQuestion(%q, %q, %q, %s) = %v, want %v",
					tc.agent, tc.title, tc.kind, tc.rawInput, got, tc.want)
			}
		})
	}
}

func TestClassifyOptionScope(t *testing.T) {
	tests := []struct {
		agent    string
		optionID string
		kind     string
		want     string
	}{
		// ACP CLIs (agy, omp, kimi-code)
		{"agy", "opt-1", "allow_once", OptionScopeOnce},
		{"agy", "opt-2", "allow_always", OptionScopeSession},
		{"agy", "opt-3", "reject_once", OptionScopeReject},
		{"agy", "opt-4", "reject_always", OptionScopeReject},
		{"omp", "allow_once", "", OptionScopeOnce},
		{"omp", "allow_always", "", OptionScopeSession},
		{"omp", "reject_once", "", OptionScopeReject},
		{"kimi-code", "allow", "", OptionScopeOnce},
		{"kimi", "always", "", OptionScopeSession},
		{"kimi-code", "deny", "", OptionScopeReject},

		// Codex
		{"codex", "accept", "", OptionScopeOnce},
		{"codex", "turn", "", OptionScopeOnce},
		{"codex", "acceptForSession", "", OptionScopeSession},
		{"codex", "acceptWithExecpolicyAmendment", "", OptionScopeSession},
		{"codex", "session", "", OptionScopeSession},
		{"codex", "decline", "", OptionScopeReject},
		{"codex", "cancel", "", OptionScopeReject},

		// Unknown option or CLI
		{"agy", "custom_option", "other", ""},
		{"codex", "unknown_option", "", ""},
		{"unknown-cli", "allow_once", "allow_once", ""},
	}

	for _, tc := range tests {
		got := ClassifyOptionScope(tc.agent, tc.optionID, tc.kind)
		if got != tc.want {
			t.Errorf("ClassifyOptionScope(%q, %q, %q) = %q, want %q",
				tc.agent, tc.optionID, tc.kind, got, tc.want)
		}
	}
}

func TestStreamingAndTranscriptTraits(t *testing.T) {
	tests := []struct {
		agent               string
		writesMidTurn       bool
		hasBackgroundRun    bool
		hasNativeSegmentID  bool
		parserVersion       int
	}{
		{"agy", true, true, false, 0},
		{"kimi-code", true, false, false, 1},
		{"kimi", true, false, false, 1},
		{"codex", true, false, true, 1},
		{"omp", false, false, false, 0},
		{"unknown-cli", false, false, false, 0},
	}
	for _, tc := range tests {
		if got := WritesMidTurnTranscript(tc.agent); got != tc.writesMidTurn {
			t.Errorf("WritesMidTurnTranscript(%q) = %v, want %v", tc.agent, got, tc.writesMidTurn)
		}
		if got := HasBackgroundRunState(tc.agent); got != tc.hasBackgroundRun {
			t.Errorf("HasBackgroundRunState(%q) = %v, want %v", tc.agent, got, tc.hasBackgroundRun)
		}
		if got := HasNativeSegmentID(tc.agent); got != tc.hasNativeSegmentID {
			t.Errorf("HasNativeSegmentID(%q) = %v, want %v", tc.agent, got, tc.hasNativeSegmentID)
		}
		if got := ParserVersion(tc.agent); got != tc.parserVersion {
			t.Errorf("ParserVersion(%q) = %d, want %d", tc.agent, got, tc.parserVersion)
		}
	}
}
