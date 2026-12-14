package protocol

import (
	"encoding/json"
	"regexp"
	"strings"
)

const MaxErrorSummaryRunes = 240

var (
	ansiEscapeRe     = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	authHeaderRe     = regexp.MustCompile(`(?i)\b(authorization["']?[ \t]*[:=][ \t]*)(?:(bearer|basic|token|apikey|api-key|digest)[ \t]+(\[REDACTED\]|[^\s"',;}\]]+)|(\[REDACTED\]|"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^\s"',;}\]]+))`)
	cookieHeaderRe   = regexp.MustCompile(`(?i)\b((?:set-)?cookie["']?[ \t]*[:=][ \t]*)(\[REDACTED\]|"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^\s"',;}\]]+(?:[ \t]*;[ \t]*[^\s"',;}\]]+)*)`)
	bearerTokenRe    = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	secretHeaderKVRe = regexp.MustCompile(`(?i)\b((?:x-api-key|api[_-]?key|access[_-]?token|refresh[_-]?token|client[_-]?secret|auth[_-]?token|session[_-]?token|token|password|passwd|secret|credential)["']?[ \t]*[:=][ \t]*)(\[REDACTED\]|"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^\s"',;}\]]+)`)
	urlUserInfoRe    = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^\s/@:]+:[^\s/@]+)@`)
	urlQuerySecretRe = regexp.MustCompile(`(?i)([?&](?:key|api_?key|token|access_?token|auth|secret|sig|signature|password|credential|session_?token)=)(\[REDACTED\]|[^&#\s"')\]]+)`)
	knownSecretTokRe = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{12,}|AIza[0-9A-Za-z_-]{20,}|gh[pousr]_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{12,})\b`)
)

func redactQuotedOrRaw(val string) string {
	if len(val) >= 2 {
		if val[0] == '"' && val[len(val)-1] == '"' {
			return `"[REDACTED]"`
		}
		if val[0] == '\'' && val[len(val)-1] == '\'' {
			return `'[REDACTED]'`
		}
	}
	return "[REDACTED]"
}

func redactAuthHeaders(s string) string {
	return authHeaderRe.ReplaceAllStringFunc(s, func(match string) string {
		parts := authHeaderRe.FindStringSubmatch(match)
		if len(parts) < 5 {
			return "[REDACTED]"
		}
		if parts[2] != "" {
			return parts[1] + parts[2] + " [REDACTED]"
		}
		return parts[1] + redactQuotedOrRaw(parts[4])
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
	s = redactKVMatches(secretHeaderKVRe, s)
	s = urlUserInfoRe.ReplaceAllString(s, "${1}[REDACTED]@")
	s = urlQuerySecretRe.ReplaceAllString(s, "${1}[REDACTED]")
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

// ExtractSanitizedError parses a JSON error payload (string or structured object)
// with optional string fallbacks and returns a sanitized single-line summary.
func ExtractSanitizedError(raw json.RawMessage, fallbacks ...string) string {
	if len(raw) > 0 {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if clean := SanitizeErrorSummary(s); clean != "" {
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
		if json.Unmarshal(raw, &obj) == nil {
			var primary string
			for _, v := range []string{obj.Message, obj.Error, obj.Detail, obj.Details, obj.Reason} {
				if t := strings.TrimSpace(v); t != "" {
					primary = t
					break
				}
			}
			extra := strings.TrimSpace(obj.AdditionalDetails)
			if primary != "" && extra != "" && !strings.Contains(primary, extra) {
				primary = primary + ": " + extra
			} else if primary == "" {
				primary = extra
			}
			if clean := SanitizeErrorSummary(primary); clean != "" {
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
