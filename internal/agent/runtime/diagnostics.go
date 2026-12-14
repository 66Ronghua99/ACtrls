package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cory/actrls/internal/protocol"
)

const (
	acpStderrRetryMinInterval = 2 * time.Second
	acpStderrRetryLabelChange = 500 * time.Millisecond
	maxRetryActivityRunes     = 140
)

func extractDiagnosticErrorMessage(rawErr json.RawMessage, fallbacks ...string) string {
	if len(rawErr) > 0 {
		var s string
		if json.Unmarshal(rawErr, &s) == nil {
			if clean := protocol.SanitizeErrorSummary(s); clean != "" {
				return clean
			}
		}
		var obj struct {
			Message           string `json:"message"`
			Error             string `json:"error"`
			Detail            string `json:"detail"`
			Details           string `json:"details"`
			AdditionalDetails string `json:"additionalDetails"`
			Reason            string `json:"reason"`
		}
		if json.Unmarshal(rawErr, &obj) == nil {
			primary := firstNonEmpty(obj.Message, obj.Error, obj.Detail, obj.Details, obj.Reason)
			extra := strings.TrimSpace(obj.AdditionalDetails)
			if primary != "" && extra != "" && !strings.Contains(primary, extra) {
				primary = primary + ": " + extra
			} else if primary == "" {
				primary = extra
			}
			if clean := protocol.SanitizeErrorSummary(primary); clean != "" {
				return clean
			}
		}
	}
	for _, fb := range fallbacks {
		if clean := protocol.SanitizeErrorSummary(fb); clean != "" {
			return clean
		}
	}
	return ""
}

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
		if detail := extractDiagnosticErrorMessage(rpcErr.Data); detail != "" && !strings.Contains(msg, detail) {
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

func parseACPPromptResultError(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var res struct {
		StopReason      string          `json:"stopReason"`
		StopReasonSnake string          `json:"stop_reason"`
		Error           json.RawMessage `json:"error"`
		Message         string          `json:"message"`
		Reason          string          `json:"reason"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return nil
	}
	stopReason := strings.ToLower(strings.TrimSpace(firstNonEmpty(res.StopReason, res.StopReasonSnake)))
	if stopReason == "cancelled" || stopReason == "canceled" {
		return nil
	}
	if detail := extractDiagnosticErrorMessage(res.Error); detail != "" {
		return fmt.Errorf("%s", detail)
	}
	switch stopReason {
	case "error", "failed", "failure", "timeout", "timed_out", "network_error", "api_error", "rate_limit", "rate_limited", "aborted_error":
		detail := extractDiagnosticErrorMessage(nil, res.Message, res.Reason)
		if detail != "" {
			return fmt.Errorf("%s", detail)
		}
		return fmt.Errorf("agent stopped with %s", stopReason)
	}
	return nil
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
		if meta != nil && meta.activeTurn {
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
