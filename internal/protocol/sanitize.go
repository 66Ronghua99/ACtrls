package protocol

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

const (
	MaxErrorSummaryRunes = 240
	maxExtractErrorDepth = 5

	doubleQuotedPattern  = `"(?:[^"\\\r\n]|\\[^\r\n]?)*"?`
	singleQuotedPattern  = `'(?:[^'\\\r\n]|\\[^\r\n]?)*'?`
	bareTokenPattern     = `[^\s"',;}\]]+`
	authParamPattern     = `[A-Za-z0-9_.-]+[ \t]*=[ \t]*(?:` + doubleQuotedPattern + `|` + singleQuotedPattern + `|` + bareTokenPattern + `)`
	authParamListPattern = authParamPattern + `(?:[ \t]*[,;][ \t]*` + authParamPattern + `)*`
	cookieSegPattern     = `(?:[^\s"',;}\]]|` + doubleQuotedPattern + `|` + singleQuotedPattern + `)+`
)

var (
	ansiEscapeRe     = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	authHeaderRe     = regexp.MustCompile(`(?i)\b(authorization["']?[ \t]*[:=][ \t]*)(?:(digest|oauth|aws4-hmac-sha256)[ \t]+(\[REDACTED\]|` + authParamListPattern + `|` + doubleQuotedPattern + `|` + singleQuotedPattern + `|` + bareTokenPattern + `)|(bearer|basic|token|apikey|api-key)[ \t]+(\[REDACTED\]|` + doubleQuotedPattern + `|` + singleQuotedPattern + `|` + bareTokenPattern + `)|(\[REDACTED\]|` + doubleQuotedPattern + `|` + singleQuotedPattern + `|` + bareTokenPattern + `))`)
	cookieHeaderRe   = regexp.MustCompile(`(?i)\b((?:set-)?cookie["']?[ \t]*[:=][ \t]*)(\[REDACTED\]|` + doubleQuotedPattern + `|` + singleQuotedPattern + `|` + cookieSegPattern + `(?:[ \t]*;[ \t]*` + cookieSegPattern + `)*)`)
	bearerTokenRe    = regexp.MustCompile(`(?i)\b(bearer|basic)[ \t]+(?:\[REDACTED\]|` + doubleQuotedPattern + `|` + singleQuotedPattern + `|[A-Za-z0-9._~+/=-]{8,})`)
	secretHeaderKVRe = regexp.MustCompile(`(?i)\b((?:x-api-key|api[_-]?key|access[_-]?token|refresh[_-]?token|client[_-]?secret|auth[_-]?token|session[_-]?token|token|password|passwd|secret|credential)["']?[ \t]*[:=][ \t]*)(\[REDACTED\]|` + doubleQuotedPattern + `|` + singleQuotedPattern + `|` + bareTokenPattern + `)`)
	urlUserInfoRe    = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^\s/@:]+:[^\s/@]+)@`)
	urlQuerySecretRe = regexp.MustCompile(`(?i)([?&](?:key|api_?key|token|access_?token|auth|secret|sig|signature|password|credential|session_?token)=)(\[REDACTED\]|[^&#\s"')\]]+)`)
	knownSecretTokRe = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{12,}|AIza[0-9A-Za-z_-]{20,}|gh[pousr]_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{12,})\b`)
)

func isClosedQuoted(val string, q byte) bool {
	if len(val) < 2 || val[0] != q || val[len(val)-1] != q {
		return false
	}
	backslashes := 0
	for i := len(val) - 2; i >= 1 && val[i] == '\\'; i-- {
		backslashes++
	}
	return backslashes%2 == 0
}

func redactQuotedOrRaw(val string) string {
	if isClosedQuoted(val, '"') {
		return `"[REDACTED]"`
	}
	if isClosedQuoted(val, '\'') {
		return `'[REDACTED]'`
	}
	return "[REDACTED]"
}

func redactAuthHeaders(s string) string {
	return authHeaderRe.ReplaceAllStringFunc(s, func(match string) string {
		parts := authHeaderRe.FindStringSubmatch(match)
		if len(parts) < 7 {
			return "[REDACTED]"
		}
		if parts[2] != "" {
			return parts[1] + parts[2] + " [REDACTED]"
		}
		if parts[4] != "" {
			return parts[1] + parts[4] + " [REDACTED]"
		}
		return parts[1] + redactQuotedOrRaw(parts[6])
	})
}

func redactKVMatches(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(match string) string {
		parts := re.FindStringSubmatch(match)
		if len(parts) < 3 {
			return "[REDACTED]"
		}
		return parts[1] + redactQuotedOrRaw(parts[2])
	})
}

// SanitizeErrorSummary normalizes an ephemeral diagnostic error message into a
// safe single-line summary capped at MaxErrorSummaryRunes runes, stripping ANSI
// escape codes, control characters, credentials, and secret query parameters.
func SanitizeErrorSummary(raw string) string {
	return SanitizeErrorSummaryMax(raw, MaxErrorSummaryRunes)
}

// SanitizeErrorSummaryMax normalizes raw into a safe single-line diagnostic
// string capped at maxRunes runes.
func SanitizeErrorSummaryMax(raw string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = MaxErrorSummaryRunes
	}
	s := ansiEscapeRe.ReplaceAllString(raw, "")
	s = redactAuthHeaders(s)
	s = redactKVMatches(cookieHeaderRe, s)
	s = bearerTokenRe.ReplaceAllString(s, "${1} [REDACTED]")
	s = urlUserInfoRe.ReplaceAllString(s, "${1}[REDACTED]@")
	s = urlQuerySecretRe.ReplaceAllString(s, "${1}[REDACTED]")
	s = redactKVMatches(secretHeaderKVRe, s)
	s = knownSecretTokRe.ReplaceAllString(s, "[REDACTED]")

	var b strings.Builder
	b.Grow(len(s))
	prevSpace := true
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' || r == ' ' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	clean := strings.TrimSpace(b.String())
	if clean == "" {
		return ""
	}
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return strings.TrimSpace(string(runes[:maxRunes-3])) + "..."
}

func extractRawError(raw json.RawMessage, depth int) string {
	if depth <= 0 {
		return ""
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		if SanitizeErrorSummary(s) != "" {
			return strings.TrimSpace(s)
		}
		return ""
	}
	var obj struct {
		Message           json.RawMessage `json:"message"`
		Error             json.RawMessage `json:"error"`
		Detail            json.RawMessage `json:"detail"`
		Details           json.RawMessage `json:"details"`
		AdditionalDetails json.RawMessage `json:"additionalDetails"`
		Reason            json.RawMessage `json:"reason"`
	}
	if json.Unmarshal(trimmed, &obj) != nil {
		return ""
	}
	var primary string
	for _, candidate := range []json.RawMessage{obj.Message, obj.Error, obj.Detail, obj.Details, obj.Reason} {
		if v := extractRawError(candidate, depth-1); v != "" {
			primary = v
			break
		}
	}
	extra := extractRawError(obj.AdditionalDetails, depth-1)
	if primary != "" && extra != "" && !strings.Contains(primary, extra) {
		primary = primary + ": " + extra
	} else if primary == "" {
		primary = extra
	}
	return primary
}

// ExtractSanitizedError parses a JSON error payload (string or structured object)
// with optional string fallbacks and returns a sanitized single-line summary.
func ExtractSanitizedError(raw json.RawMessage, fallbacks ...string) string {
	if len(raw) > 0 {
		if extracted := extractRawError(raw, maxExtractErrorDepth); extracted != "" {
			if clean := SanitizeErrorSummary(extracted); clean != "" {
				return clean
			}
		}
	}
	for _, fb := range fallbacks {
		if clean := SanitizeErrorSummary(fb); clean != "" {
			return clean
		}
	}
	return ""
}
