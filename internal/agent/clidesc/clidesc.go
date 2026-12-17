package clidesc

import (
	"encoding/json"
	"strings"
)

const (
	// OptionScopeOnce represents a single-use approval option (e.g. allow_once, accept, turn).
	OptionScopeOnce = "once"
	// OptionScopeSession represents a session/persistent approval option (e.g. allow_always, acceptForSession, session).
	OptionScopeSession = "session"
	// OptionScopeReject represents a rejection or cancellation option (e.g. reject_once, reject_always, decline, cancel).
	OptionScopeReject = "reject"
)

// Descriptor captures explicit per-CLI mode, interactive-question, approval-option,
// and streaming/transcript-ownership semantics.
type Descriptor struct {
	AgentType               string
	SafeModes               map[string]struct{}
	PrivilegedModes         map[string]struct{}
	QuestionKinds           map[string]struct{}
	QuestionTitles          map[string]struct{}
	OnceOptions             map[string]struct{}
	SessionOptions          map[string]struct{}
	RejectOptions           map[string]struct{}
	WritesMidTurnTranscript bool
	HasBackgroundRunState   bool
	HasNativeSegmentID      bool
	ParserVersion           int
}

func makeSet(items ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, item := range items {
		m[normalizeIdentifier(item)] = struct{}{}
	}
	return m
}

var (
	commonPrivilegedModes = []string{
		"auto",
		"yolo",
		"bypass",
		"bypassPermissions",
		"full-access",
		"fullAuto",
		"acceptEdits",
		"dontAsk",
		"neverAsk",
		"dangerously-skip-permissions",
		"unrestricted",
	}

	commonACPOptionsOnce = []string{
		"allow_once",
		"allow",
		"approve",
		"accept",
	}

	commonACPOptionsSession = []string{
		"allow_always",
		"allow_session",
		"always",
		"acceptForSession",
	}

	commonACPOptionsReject = []string{
		"reject_once",
		"reject_always",
		"reject",
		"decline",
		"deny",
		"cancel",
	}

	descriptors = map[string]Descriptor{
		"agy": {
			AgentType:               "agy",
			SafeModes:               makeSet("default", "plan", "ask", "edit", "code", "normal", "safe", "review", "chat"),
			PrivilegedModes:         makeSet(commonPrivilegedModes...),
			QuestionKinds:           makeSet("ask_question", "ask_user_question", "ask_user", "request_user_input", "elicitation", "question", "ask"),
			QuestionTitles:          makeSet("ask_question", "ask_user_question", "ask_user", "request_user_input", "elicitation"),
			OnceOptions:             makeSet(commonACPOptionsOnce...),
			SessionOptions:          makeSet(commonACPOptionsSession...),
			RejectOptions:           makeSet(commonACPOptionsReject...),
			WritesMidTurnTranscript: true,
			HasBackgroundRunState:   true,
			HasNativeSegmentID:      false,
			ParserVersion:           0,
		},
		"codex": {
			AgentType:               "codex",
			SafeModes:               makeSet("default", "plan", "ask", "edit", "code", "normal", "safe", "suggest", "read-only", "workspace-write"),
			PrivilegedModes:         makeSet(commonPrivilegedModes...),
			QuestionKinds:           makeSet("requestUserInput", "item/tool/requestUserInput", "ask_user_question", "ask_question", "question", "ask"),
			QuestionTitles:          makeSet("requestUserInput", "item/tool/requestUserInput", "ask_user_question", "ask_question"),
			OnceOptions:             makeSet("accept", "turn", "allow_once", "allow", "approve"),
			SessionOptions:          makeSet("acceptForSession", "acceptWithExecpolicyAmendment", "session", "allow_always", "allow_session"),
			RejectOptions:           makeSet("decline", "cancel", "reject_once", "reject_always", "reject", "deny"),
			WritesMidTurnTranscript: true,
			HasBackgroundRunState:   false,
			HasNativeSegmentID:      true,
			ParserVersion:           0,
		},
		"omp": {
			AgentType:               "omp",
			SafeModes:               makeSet("default", "plan", "ask", "edit", "code", "normal", "safe", "review"),
			PrivilegedModes:         makeSet(commonPrivilegedModes...),
			QuestionKinds:           makeSet("ask_question", "ask_user_question", "ask_user", "request_user_input", "question", "ask"),
			QuestionTitles:          makeSet("ask_question", "ask_user_question", "ask_user", "request_user_input"),
			OnceOptions:             makeSet(commonACPOptionsOnce...),
			SessionOptions:          makeSet(commonACPOptionsSession...),
			RejectOptions:           makeSet(commonACPOptionsReject...),
			WritesMidTurnTranscript: false,
			HasBackgroundRunState:   false,
			HasNativeSegmentID:      false,
			ParserVersion:           0,
		},
		"kimi-code": {
			AgentType:               "kimi-code",
			SafeModes:               makeSet("default", "plan", "ask", "edit", "code", "normal", "safe", "chat"),
			PrivilegedModes:         makeSet(commonPrivilegedModes...),
			QuestionKinds:           makeSet("ask_question", "ask_user_question", "ask_user", "request_user_input", "question", "ask"),
			QuestionTitles:          makeSet("ask_question", "ask_user_question", "ask_user", "request_user_input"),
			OnceOptions:             makeSet(commonACPOptionsOnce...),
			SessionOptions:          makeSet(commonACPOptionsSession...),
			RejectOptions:           makeSet(commonACPOptionsReject...),
			WritesMidTurnTranscript: true,
			HasBackgroundRunState:   false,
			HasNativeSegmentID:      false,
			ParserVersion:           1,
		},
	}
)

// NormalizeAgentType canonicalizes CLI agent identifiers (for example "kimi" -> "kimi-code").
func NormalizeAgentType(agentType string) string {
	norm := strings.ToLower(strings.TrimSpace(agentType))
	if norm == "kimi" {
		return "kimi-code"
	}
	return norm
}

// Lookup returns the explicit Descriptor for agentType if known.
func Lookup(agentType string) (Descriptor, bool) {
	desc, ok := descriptors[NormalizeAgentType(agentType)]
	return desc, ok
}

// WritesMidTurnTranscript reports whether agentType flushes intermediate assistant
// transcript entries to disk before the active turn finishes.
func WritesMidTurnTranscript(agentType string) bool {
	desc, ok := Lookup(agentType)
	return ok && desc.WritesMidTurnTranscript
}

// HasBackgroundRunState reports whether agentType exposes out-of-band background
// run-state metadata on disk (e.g. agy conversation summaries).
func HasBackgroundRunState(agentType string) bool {
	desc, ok := Lookup(agentType)
	return ok && desc.HasBackgroundRunState
}

// HasNativeSegmentID reports whether agentType's streaming protocol emits stable
// native segment/item identifiers per assistant text block.
func HasNativeSegmentID(agentType string) bool {
	desc, ok := Lookup(agentType)
	return ok && desc.HasNativeSegmentID
}

// ParserVersion returns the transcript parser schema version for agentType (0 if unknown).
func ParserVersion(agentType string) int {
	desc, ok := Lookup(agentType)
	if !ok {
		return 0
	}
	return desc.ParserVersion
}

// IsPrivilegedAgentMode reports whether mode requires allow_full_access=true for agentType.
// Empty or whitespace-only modes are always safe (false). Unknown CLIs, unknown modes, and
// explicitly privileged modes fail closed (true).
func IsPrivilegedAgentMode(agentType, mode string) bool {
	trimmed := strings.TrimSpace(mode)
	if trimmed == "" {
		return false
	}
	norm := normalizeIdentifier(trimmed)
	if norm == "" {
		return true
	}
	desc, ok := Lookup(agentType)
	if !ok {
		return true
	}
	if _, priv := desc.PrivilegedModes[norm]; priv {
		return true
	}
	if _, safe := desc.SafeModes[norm]; safe {
		return false
	}
	return true
}

// IsInteractiveQuestion reports whether a tool/permission request represents an interactive
// user question rather than a regular tool approval (and therefore must never be auto-answered).
func IsInteractiveQuestion(agentType, title, kind string, rawInput json.RawMessage) bool {
	normKind := normalizeIdentifier(kind)
	switch normKind {
	case "execute", "edit", "read", "delete", "move", "search", "think", "fetch":
		return false
	}

	var rawObj map[string]any
	if len(rawInput) > 0 && json.Unmarshal(rawInput, &rawObj) == nil && rawObj != nil {
		if hasNonEmptyQuestions(rawObj["questions"]) {
			return true
		}
		if hasCommandRawInput(rawObj) || hasFilePathRawInput(rawObj) {
			return false
		}
		if q, ok := rawObj["question"].(string); ok && strings.TrimSpace(q) != "" {
			return true
		}
		if _, hasSchema := rawObj["requestedSchema"]; hasSchema {
			return true
		}
	}

	desc, ok := Lookup(agentType)
	if !ok {
		return false
	}
	if _, match := desc.QuestionKinds[normKind]; match {
		return true
	}
	if normKind == "" || normKind == "other" {
		if _, match := desc.QuestionTitles[normalizeIdentifier(title)]; match {
			return true
		}
	}
	return false
}

// ClassifyOptionScope classifies a CLI approval option into OptionScopeOnce ("once"),
// OptionScopeSession ("session"), OptionScopeReject ("reject"), or "" if unknown.
func ClassifyOptionScope(agentType, optionID, kind string) string {
	desc, ok := Lookup(agentType)
	if !ok {
		return ""
	}
	// Check explicit protocol kind first, then fall back to optionID.
	for _, candidate := range []string{normalizeIdentifier(kind), normalizeIdentifier(optionID)} {
		if candidate == "" {
			continue
		}
		if _, match := desc.OnceOptions[candidate]; match {
			return OptionScopeOnce
		}
		if _, match := desc.SessionOptions[candidate]; match {
			return OptionScopeSession
		}
		if _, match := desc.RejectOptions[candidate]; match {
			return OptionScopeReject
		}
	}
	return ""
}

func normalizeIdentifier(s string) string {
	return strings.NewReplacer("_", "", "-", "", " ", "", ".", "", "/", "").Replace(strings.ToLower(strings.TrimSpace(s)))
}

func hasNonEmptyQuestions(v any) bool {
	switch tv := v.(type) {
	case []any:
		return len(tv) > 0
	case map[string]any:
		return len(tv) > 0
	case string:
		return strings.TrimSpace(tv) != ""
	default:
		return false
	}
}

func hasCommandRawInput(obj map[string]any) bool {
	for _, k := range []string{"command", "Command", "CommandLine", "cmd", "script", "shell_command"} {
		v, ok := obj[k]
		if !ok {
			continue
		}
		switch tv := v.(type) {
		case string:
			if strings.TrimSpace(tv) != "" {
				return true
			}
		case []any:
			if len(tv) > 0 {
				return true
			}
		}
	}
	return false
}

func hasFilePathRawInput(obj map[string]any) bool {
	for _, k := range []string{"path", "Path", "file_path", "TargetFile", "AbsolutePath"} {
		if v, ok := obj[k]; ok {
			if s, okStr := v.(string); okStr && strings.TrimSpace(s) != "" {
				return true
			}
		}
	}
	return false
}
