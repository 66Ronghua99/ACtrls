package protocol

import (
	"encoding/json"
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
		{
			name:      "redacts json quoted secret keys",
			input:     `{"api_key": "secret123", "access_token": "tok456", "client_secret":"cs_789", "status": "failed"}`,
			wantSub:   []string{`"api_key": "[REDACTED]"`, `"access_token": "[REDACTED]"`, `"client_secret":"[REDACTED]"`, `"status": "failed"`},
			forbidSub: []string{"secret123", "tok456", "cs_789"},
		},
		{
			name:      "redacts single quoted secret keys",
			input:     `{'x-api-key': 'single_secret_1', 'password': 'pw_value_2'}`,
			wantSub:   []string{`'x-api-key': '[REDACTED]'`, `'password': '[REDACTED]'`},
			forbidSub: []string{"single_secret_1", "pw_value_2"},
		},
		{
			name:      "redacts raw non-prefixed authorization header and json authorization",
			input:     `HTTP 401 Authorization: raw_secret_value body={"Authorization": "Bearer json_bearer_secret", "authorization": "raw_json_secret"}`,
			wantSub:   []string{"Authorization: [REDACTED]", `"Authorization": "[REDACTED]"`, `"authorization": "[REDACTED]"`},
			forbidSub: []string{"raw_secret_value", "json_bearer_secret", "raw_json_secret"},
		},
		{
			name:      "redacts cookie and set-cookie headers",
			input:     "upstream failed Cookie: sid=secret_cookie; csrf=secret_csrf\nSet-Cookie: sess=new_secret_cookie; Path=/; HttpOnly\nHost: api.example.com",
			wantSub:   []string{"Cookie: [REDACTED]", "Set-Cookie: [REDACTED]", "Host: api.example.com"},
			forbidSub: []string{"secret_cookie", "secret_csrf", "new_secret_cookie"},
		},
		{
			name:      "redacts json quoted cookie headers",
			input:     `{"cookie": "sid=json_cookie_secret; theme=dark", "set-cookie": "sid=json_set_secret; HttpOnly"}`,
			wantSub:   []string{`"cookie": "[REDACTED]"`, `"set-cookie": "[REDACTED]"`},
			forbidSub: []string{"json_cookie_secret", "json_set_secret"},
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
			// Verify sanitization is idempotent when invoked repeatedly across layers.
			gotTwice := SanitizeErrorSummary(got)
			if gotTwice != got {
				t.Fatalf("SanitizeErrorSummary not idempotent:\nfirst:  %q\nsecond: %q", got, gotTwice)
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

func TestExtractSanitizedError(t *testing.T) {
	gotStr := ExtractSanitizedError(json.RawMessage(`"Authorization: raw_secret failed"`))
	if gotStr != "Authorization: [REDACTED] failed" {
		t.Fatalf("unexpected string error extraction: %q", gotStr)
	}

	gotObj := ExtractSanitizedError(json.RawMessage(`{"message":"Upstream failed","additionalDetails":"Cookie: sid=topsecret"}`))
	if gotObj != "Upstream failed: Cookie: [REDACTED]" {
		t.Fatalf("unexpected object error extraction: %q", gotObj)
	}

	gotFallback := ExtractSanitizedError(json.RawMessage(`{}`), "", `{"api_key": "secret_fb"}`)
	if gotFallback != `{"api_key": "[REDACTED]"}` {
		t.Fatalf("unexpected fallback error extraction: %q", gotFallback)
	}
}
