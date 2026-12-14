package protocol

import (
	"regexp"
	"strings"
)

const MaxErrorSummaryRunes = 240

var (
	ansiEscapeRe     = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	authHeaderRe     = regexp.MustCompile(`(?i)\b(authorization\s*[:=]\s*)(bearer|basic|token)\s+[^\s"',;}\]]+`)
	bearerTokenRe    = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	secretHeaderKVRe = regexp.MustCompile(`(?i)\b(x-api-key|api[_-]?key|access[_-]?token|refresh[_-]?token|client[_-]?secret|auth[_-]?token|session[_-]?token|token|password|passwd|secret)\s*([:=])\s*("[^"]*"|'[^']*'|[^\s"',;}\]]+)`)
	urlUserInfoRe    = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^\s/@:]+:[^\s/@]+)@`)
	urlQuerySecretRe = regexp.MustCompile(`(?i)([?&](?:key|api_?key|token|access_?token|auth|secret|sig|signature|password|credential|session_?token)=)([^&#\s"')\]]+)`)
	knownSecretTokRe = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{12,}|AIza[0-9A-Za-z_-]{20,}|gh[pousr]_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{12,})\b`)
)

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
	s = authHeaderRe.ReplaceAllString(s, "${1}${2} [REDACTED]")
	s = bearerTokenRe.ReplaceAllString(s, "${1} [REDACTED]")
	s = secretHeaderKVRe.ReplaceAllString(s, "${1}${2}[REDACTED]")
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
