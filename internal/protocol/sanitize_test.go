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
		{
			name:      "redacts quoted auth schemes and preserves base64 trailing text",
			input:     `Authorization: Bearer "quoted_secret_123456" and Authorization: Bearer 'single_secret_789' and Authorization: Basic dXNlcjpwYXNz= failed`,
			wantSub:   []string{"Authorization: Bearer [REDACTED] and Authorization: Bearer [REDACTED] and Authorization: Basic [REDACTED] failed"},
			forbidSub: []string{"quoted_secret_123456", "single_secret_789", "dXNlcjpwYXNz"},
		},
		{
			name:      "redacts standalone quoted bearer token",
			input:     `upstream rejected Bearer "standalone_quoted_secret" with 401`,
			wantSub:   []string{"upstream rejected Bearer [REDACTED] with 401"},
			forbidSub: []string{"standalone_quoted_secret"},
		},
		{
			name:      "redacts digest oauth and aws4 authorization parameters",
			input:     `Authorization: Digest username="admin", realm="my realm, inc.", nonce="abc123", uri="/v1", qop=auth, nc=00000001, response="deadbeefsecret" failed; Authorization: OAuth oauth_consumer_key="ck_secret", oauth_token="tok_secret"; Authorization: AWS4-HMAC-SHA256 Credential=AKIA123456/20261214/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=sig_secret_999`,
			wantSub:   []string{"Authorization: Digest [REDACTED] failed;", "Authorization: OAuth [REDACTED];", "Authorization: AWS4-HMAC-SHA256 [REDACTED]"},
			forbidSub: []string{"admin", "abc123", "deadbeefsecret", "ck_secret", "tok_secret", "AKIA123456", "sig_secret_999"},
		},
		{
			name:      "redacts truncated digest authorization header",
			input:     `Authorization: Digest username="admin", response="truncated_digest_secret`,
			wantSub:   []string{"Authorization: Digest [REDACTED]"},
			forbidSub: []string{"admin", "truncated_digest_secret"},
		},
		{
			name:      "redacts semicolon-separated digest authorization parameters",
			input:     `Authorization: Digest username="admin"; response="deadbeefsecret" failed`,
			wantSub:   []string{"Authorization: Digest [REDACTED] failed"},
			forbidSub: []string{"admin", "deadbeefsecret"},
		},
		{
			name:      "redacts truncated unterminated quoted secret kv",
			input:     `token="unterminated_secret`,
			wantSub:   []string{"token=[REDACTED]"},
			forbidSub: []string{"unterminated_secret"},
		},
		{
			name:      "redacts truncated json api_key",
			input:     `{"api_key": "truncated_secret`,
			wantSub:   []string{`{"api_key": [REDACTED]`},
			forbidSub: []string{"truncated_secret"},
		},
		{
			name:      "redacts truncated single-quoted and escaped-quote secrets",
			input:     "token = 'unterminated_single_secret\n{\"api_key\": \"secret_with_\\\"escaped_quote\n{\"password\": \"dangling_quote\\\"",
			wantSub:   []string{"token = [REDACTED]", `{"api_key": [REDACTED]`, `{"password": [REDACTED]`},
			forbidSub: []string{"unterminated_single_secret", "secret_with_", "escaped_quote", "dangling_quote"},
		},
		{
			name:      "preserves closed json quote ending in escaped backslash",
			input:     `{"api_key": "secret_slash\\", "status": "failed"}`,
			wantSub:   []string{`{"api_key": "[REDACTED]", "status": "failed"}`},
			forbidSub: []string{"secret_slash"},
		},
		{
			name:      "redacts truncated auth and cookie headers across newlines",
			input:     "Authorization: Bearer \"unterminated_bearer\n{\"Authorization\": \"Bearer truncated_json_auth\n{\"cookie\": \"sid=truncated_cookie_val\nHost: safe.example.com",
			wantSub:   []string{"Authorization: Bearer [REDACTED]", `{"Authorization": [REDACTED]`, `{"cookie": [REDACTED]`, "Host: safe.example.com"},
			forbidSub: []string{"unterminated_bearer", "truncated_json_auth", "truncated_cookie_val"},
		},
		{
			name:      "redacts quoted cookie segments",
			input:     `Cookie: sid="quoted_cookie_1"; csrf="quoted_cookie_2" Host: api.example.com`,
			wantSub:   []string{"Cookie: [REDACTED] Host: api.example.com"},
			forbidSub: []string{"quoted_cookie_1", "quoted_cookie_2"},
		},
		{
			name:      "redacts url token query without swallowing sibling params",
			input:     `GET https://api.example.com/v1?token=secret123&alt=sse failed`,
			wantSub:   []string{"https://api.example.com/v1?token=[REDACTED]&alt=sse failed"},
			forbidSub: []string{"secret123"},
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

	gotNested := ExtractSanitizedError(json.RawMessage(`{"error":{"message":"inner EOF"}}`))
	if gotNested != "inner EOF" {
		t.Fatalf("unexpected nested error extraction: %q", gotNested)
	}

	gotSibling := ExtractSanitizedError(json.RawMessage(`{"message":"outer","error":{"code":429}}`))
	if gotSibling != "outer" {
		t.Fatalf("unexpected sibling message extraction with object error: %q", gotSibling)
	}

	gotEmptyMsgNested := ExtractSanitizedError(json.RawMessage(`{"message":"  ","error":{"detail":"Authorization: Digest username=\"admin\", response=\"deadbeef\""}}`))
	if gotEmptyMsgNested != "Authorization: Digest [REDACTED]" {
		t.Fatalf("unexpected empty message fallback to nested error: %q", gotEmptyMsgNested)
	}

	gotNonStringDetails := ExtractSanitizedError(json.RawMessage(`{"message":"quota exceeded","details":[{"reason":"RATE_LIMIT"}]}`))
	if gotNonStringDetails != "quota exceeded" {
		t.Fatalf("unexpected extraction with array details: %q", gotNonStringDetails)
	}

	gotNestedExtra := ExtractSanitizedError(json.RawMessage(`{"error":{"message":"upstream failed","additionalDetails":"token=\"unterminated_secret"}}`))
	if gotNestedExtra != "upstream failed: token=[REDACTED]" {
		t.Fatalf("unexpected nested extra extraction: %q", gotNestedExtra)
	}

	// Verify bounded recursion falls back cleanly on overly deep payloads.
	deep := json.RawMessage(`{"error":{"error":{"error":{"error":{"error":{"error":{"message":"too deep"}}}}}}}`)
	gotDeep := ExtractSanitizedError(deep, "fallback error")
	if gotDeep != "fallback error" {
		t.Fatalf("expected fallback for overly deep nested error, got %q", gotDeep)
	}
}
