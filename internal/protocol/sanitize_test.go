package protocol

import (
	"strings"
	"testing"
)

func TestSanitizeErrorSummary(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		wantSub   []string
		forbidSub []string
	}{
		{
			name:      "collapses multiline and ansi",
			input:     "\x1b[31mAPI error (attempt 8/8):\x1b[0m\n  Post https://api.example.com/v1/chat: EOF\r\n",
			wantSub:   []string{"API error (attempt 8/8): Post https://api.example.com/v1/chat: EOF"},
			forbidSub: []string{"\n", "\r", "\x1b"},
		},
		{
			name:      "redacts bearer and query key",
			input:     "Authorization: Bearer supersecret_jwt_token_12345 failed on https://generativelanguage.googleapis.com/v1?key=AIzaSyDummySecretKey1234567890&alt=sse",
			wantSub:   []string{"Authorization: Bearer [REDACTED]", "key=[REDACTED]", "alt=sse"},
			forbidSub: []string{"supersecret_jwt_token_12345", "AIzaSyDummySecretKey1234567890"},
		},
		{
			name:      "redacts url credentials and api key kv",
			input:     "proxy https://alice:s3cr3t@proxy.local:8080 failed x-api-key=sk-proj-abcdef1234567890 token=tok_secret_value",
			wantSub:   []string{"https://[REDACTED]@proxy.local:8080", "x-api-key=[REDACTED]", "token=[REDACTED]"},
			forbidSub: []string{"s3cr3t", "sk-proj-abcdef1234567890", "tok_secret_value"},
		},
		{
			name:      "redacts bare bearer and known secret prefixes",
			input:     "Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig with sk-1234567890abcdef and ghp_abcdefghijklmnopqrstuvwxyz1234",
			wantSub:   []string{"Bearer [REDACTED]", "[REDACTED]"},
			forbidSub: []string{"eyJhbGciOiJIUzI1NiJ9", "sk-1234567890abcdef", "ghp_abcdefghijklmnopqrstuvwxyz1234"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeErrorSummary(tc.input)
			for _, sub := range tc.wantSub {
				if !strings.Contains(got, sub) {
					t.Fatalf("expected %q to contain %q", got, sub)
				}
			}
			for _, bad := range tc.forbidSub {
				if strings.Contains(got, bad) {
					t.Fatalf("expected %q NOT to contain secret %q", got, bad)
				}
			}
		})
	}

	long := strings.Repeat("a", 300)
	gotLong := SanitizeErrorSummary(long)
	if len([]rune(gotLong)) != MaxErrorSummaryRunes {
		t.Fatalf("expected capped rune length %d, got %d (%q)", MaxErrorSummaryRunes, len([]rune(gotLong)), gotLong)
	}
	if !strings.HasSuffix(gotLong, "...") {
		t.Fatalf("expected ellipsis suffix on truncated error, got %q", gotLong)
	}
}
