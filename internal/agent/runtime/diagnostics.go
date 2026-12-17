package runtime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	acpStderrRetryMinInterval = 2 * time.Second
	acpStderrRetryLabelChange = 500 * time.Millisecond
	maxRetryActivityRunes     = 140
)

func formatRetryActivityLabel(detail string) string {
	clean := protocol.SanitizeErrorSummaryMax(detail, maxRetryActivityRunes)
	if clean == "" {
		return "Network error, retrying..."
	}
	lower := strings.ToLower(clean)
	if strings.HasPrefix(lower, "retry") || strings.HasPrefix(lower, "reconnect") {
		return clean
	}
	return protocol.SanitizeErrorSummaryMax("Retrying: "+clean, maxRetryActivityRunes)
}

func enrichACPJSONRPCError(err error) error {
	if err == nil {
		return nil
	}
	var rpcErr *JSONRPCError
	if !errors.As(err, &rpcErr) || rpcErr == nil {
		return fmt.Errorf("%s", protocol.SanitizeErrorSummary(err.Error()))
	}
	msg := strings.TrimSpace(rpcErr.Message)
	if len(rpcErr.Data) > 0 {
		if detail := protocol.ExtractSanitizedError(rpcErr.Data); detail != "" && !strings.Contains(msg, detail) {
			if msg == "" {
				msg = detail
			} else {
				msg = msg + ": " + detail
			}
		}
	}
	sanitized := protocol.SanitizeErrorSummary(msg)
	if sanitized == "" {
		sanitized = protocol.SanitizeErrorSummary(err.Error())
	}
	return fmt.Errorf("%s", sanitized)
}

func classifyACPPromptOutcome(turnID string, raw json.RawMessage, callErr error, wasCancelled bool) protocol.TurnOutcome {
	if wasCancelled {
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "cancelled",
			StopReason: "cancelled",
		}
	}
	if callErr != nil {
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "error",
			StopReason: "rpc_error",
			Error:      enrichACPJSONRPCError(callErr).Error(),
		}
	}

	trimmed := bytes.TrimSpace(raw)
	var res struct {
		StopReason      string          `json:"stopReason"`
		StopReasonSnake string          `json:"stop_reason"`
		Error           json.RawMessage `json:"error"`
		Message         string          `json:"message"`
		Reason          string          `json:"reason"`
	}
	if len(trimmed) > 0 {
		if err := json.Unmarshal(trimmed, &res); err != nil {
			return protocol.TurnOutcome{
				TurnID:     turnID,
				State:      "error",
				StopReason: "malformed_result",
				Error:      "agent returned malformed prompt result",
			}
		}
	}

	stopReason := strings.ToLower(strings.TrimSpace(firstNonEmpty(res.StopReason, res.StopReasonSnake)))
	if detail := protocol.ExtractSanitizedError(res.Error); detail != "" {
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "error",
			StopReason: firstNonEmpty(stopReason, "error"),
			Error:      detail,
		}
	}

	detail := protocol.ExtractSanitizedError(nil, res.Message, res.Reason)
	switch stopReason {
	case "", "end_turn", "stop", "completed":
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "completed",
			StopReason: firstNonEmpty(stopReason, "end_turn"),
		}
	case "cancelled", "canceled":
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "cancelled",
			StopReason: "cancelled",
		}
	case "max_tokens", "max_turn_requests":
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "truncated",
			StopReason: stopReason,
			Error:      firstNonEmpty(detail, fmt.Sprintf("agent stopped early (%s)", stopReason)),
		}
	case "refusal":
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "interrupted",
			StopReason: "refusal",
			Error:      firstNonEmpty(detail, "agent refused to complete this request"),
		}
	case "error", "failed", "failure", "timeout", "timed_out", "network_error", "api_error", "rate_limit", "rate_limited", "aborted_error":
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "error",
			StopReason: stopReason,
			Error:      firstNonEmpty(detail, fmt.Sprintf("agent stopped with %s", stopReason)),
		}
	default:
		return protocol.TurnOutcome{
			TurnID:     turnID,
			State:      "error",
			StopReason: "unknown:" + stopReason,
			Error:      firstNonEmpty(detail, fmt.Sprintf("agent stopped with unexpected reason: %s", stopReason)),
		}
	}
}

func parseACPPromptResultError(raw json.RawMessage) error {
	outcome := classifyACPPromptOutcome("", raw, nil, false)
	if outcome.State == "completed" || outcome.State == "cancelled" {
		return nil
	}
	if outcome.Error != "" {
		return fmt.Errorf("%s", outcome.Error)
	}
	return fmt.Errorf("agent stopped with %s", outcome.StopReason)
}

func classifyACPRetryStderr(line string) (string, bool) {
	clean := protocol.SanitizeErrorSummaryMax(line, maxRetryActivityRunes)
	if clean == "" {
		return "", false
	}
	lower := strings.ToLower(clean)
	retrySignals := []string{
		"retrying",
		"retry in",
		"will retry",
		"reconnecting",
		"api error (attempt",
		"unexpected eof",
		"connection reset",
		"econnreset",
		"etimedout",
		"broken pipe",
		"rate limit",
		"too many requests",
		"status 429",
		"status 502",
		"status 503",
		"status 504",
		"http 429",
		"http 502",
		"http 503",
		"http 504",
		"service unavailable",
		"bad gateway",
		"gateway timeout",
		"network error",
	}
	matched := false
	for _, sig := range retrySignals {
		if strings.Contains(lower, sig) {
			matched = true
			break
		}
	}
	if !matched && strings.Contains(lower, "attempt ") && (strings.Contains(lower, "error") || strings.Contains(lower, "eof") || strings.Contains(lower, "timeout")) {
		matched = true
	}
	if !matched {
		return "", false
	}
	return formatRetryActivityLabel(clean), true
}

func (d *ACPDriver) handleStderrLine(line string) {
	d.handleStderrLineForDir("", false, line)
}

func (d *ACPDriver) handleStderrLineForDir(dirKey string, botBroker bool, line string) {
	label, ok := classifyACPRetryStderr(line)
	if !ok {
		return
	}
	now := time.Now()
	d.mu.Lock()
	cb := d.cb
	if cb.OnActivity == nil {
		d.mu.Unlock()
		return
	}
	var active []*acpSessionMeta
	for _, meta := range d.sessions {
		if meta != nil && !meta.turnUpdateSuppressed() && meta.appDataDir == dirKey && meta.botBroker == botBroker {
			active = append(active, meta)
		}
	}
	var targets []string
	switch len(active) {
	case 0:
		d.mu.Unlock()
		return
	case 1:
		meta := active[0]
		elapsed := now.Sub(meta.lastRetryEmit)
		if elapsed >= acpStderrRetryMinInterval || (meta.lastRetryLabel != label && elapsed >= acpStderrRetryLabelChange) {
			meta.lastRetryEmit = now
			meta.lastRetryLabel = label
			targets = append(targets, meta.sessionID)
		}
	default:
		for _, meta := range active {
			if strings.Contains(line, meta.sessionID) {
				elapsed := now.Sub(meta.lastRetryEmit)
				if elapsed >= acpStderrRetryMinInterval || (meta.lastRetryLabel != label && elapsed >= acpStderrRetryLabelChange) {
					meta.lastRetryEmit = now
					meta.lastRetryLabel = label
					targets = append(targets, meta.sessionID)
				}
			}
		}
	}
	d.mu.Unlock()

	for _, sid := range targets {
		cb.OnActivity(SessionKey{AgentType: d.opts.AgentType, SessionID: sid}, protocol.LiveActivity{
			Phase: "retrying",
			Label: label,
		})
	}
}
