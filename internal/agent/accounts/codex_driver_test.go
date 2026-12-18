package accounts

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func makeTestJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	bodyBytes, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal jwt claims: %v", err)
	}
	body := base64.RawURLEncoding.EncodeToString(bodyBytes)
	return hdr + "." + body + ".sig1234567890"
}

func TestParseCodexAuthMetadata(t *testing.T) {
	now := time.Unix(1700000000, 0)

	// Nested OpenAI auth claim structure.
	jwtNested := makeTestJWT(t, map[string]any{
		"email": "alice@example.com",
		"exp":   now.Add(2 * time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type": "pro",
		},
	})
	rawNested, _ := json.Marshal(map[string]any{
		"auth_mode": "chatgpt",
		"tokens": map[string]any{
			"id_token":      jwtNested,
			"access_token":  "secret-access-token",
			"refresh_token": "secret-refresh-token",
		},
	})
	meta := ParseCodexAuthMetadata(rawNested, now)
	if meta.Email != "alice@example.com" {
		t.Fatalf("expected email alice@example.com, got %q", meta.Email)
	}
	if meta.Tier != "pro" {
		t.Fatalf("expected tier pro, got %q", meta.Tier)
	}
	if meta.AuthMethod != "chatgpt" {
		t.Fatalf("expected auth_method chatgpt, got %q", meta.AuthMethod)
	}
	if meta.Status != StatusValid {
		t.Fatalf("expected status valid, got %q", meta.Status)
	}

	// Flat claim key + expired timestamp.
	jwtFlat := makeTestJWT(t, map[string]any{
		"email": "bob@example.com",
		"exp":   now.Add(-5 * time.Minute).Unix(),
		"https://api.openai.com/auth.chatgpt_plan_type": "plus",
	})
	rawFlat, _ := json.Marshal(map[string]any{
		"id_token": jwtFlat,
	})
	metaFlat := ParseCodexAuthMetadata(rawFlat, now)
	if metaFlat.Email != "bob@example.com" || metaFlat.Tier != "plus" || metaFlat.Status != StatusExpired {
		t.Fatalf("unexpected flat metadata: %+v", metaFlat)
	}

	// Graceful degradation on invalid JSON.
	metaBad := ParseCodexAuthMetadata([]byte("not-json"), now)
	if metaBad.Status != StatusUnknown {
		t.Fatalf("expected status unknown on invalid JSON, got %q", metaBad.Status)
	}
}

func TestCodexKeyringWarning(t *testing.T) {
	codexHome := t.TempDir()
	drv := NewCodexDriver(CodexDriverOptions{CodexHome: codexHome})

	// No config.toml -> no warning.
	if w := drv.Warning(context.Background()); w != "" {
		t.Fatalf("expected empty warning without config.toml, got %q", w)
	}

	// Commented out keyring -> no warning.
	_ = os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("# cli_auth_credentials_store = \"keyring\"\ncli_auth_credentials_store = \"file\"\n"), 0o600)
	if w := drv.Warning(context.Background()); w != "" {
		t.Fatalf("expected empty warning for file store, got %q", w)
	}

	// Active keyring setting -> warning surfaced.
	_ = os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("cli_auth_credentials_store = \"keyring\" # macOS\n"), 0o600)
	if w := drv.Warning(context.Background()); !strings.Contains(w, "keyring") {
		t.Fatalf("expected keyring warning, got %q", w)
	}
}

func TestCodexDriverProbeAndStartLogin(t *testing.T) {
	codexHome := t.TempDir()
	binDir := t.TempDir()
	mockBin := filepath.Join(binDir, "codex")

	now := time.Now()
	initialJWT := makeTestJWT(t, map[string]any{
		"email": "user1@example.com",
		"exp":   now.Add(1 * time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type": "plus",
		},
	})
	refreshedJWT := makeTestJWT(t, map[string]any{
		"email": "user1@example.com",
		"exp":   now.Add(4 * time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type": "pro",
		},
	})
	initialAuth, _ := json.Marshal(map[string]any{
		"tokens": map[string]any{"id_token": initialJWT, "access_token": "tok-old"},
	})
	refreshedAuth, _ := json.Marshal(map[string]any{
		"tokens": map[string]any{"id_token": refreshedJWT, "access_token": "tok-new"},
	})

	script := `#!/bin/sh
if [ "$1" = "login" ] && [ "$2" = "status" ]; then
  if [ "$CODEX_HOME" = "` + codexHome + `" ]; then
    echo "ERROR: not isolated" >&2
    exit 1
  fi
  if [ "$HTTPS_PROXY" != "http://127.0.0.1:8888" ]; then
    echo "ERROR: missing proxy env" >&2
    exit 1
  fi
  cat > "$CODEX_HOME/auth.json" <<'EOF'
` + string(refreshedAuth) + `
EOF
  echo "Logged in as user1@example.com (token: ` + refreshedJWT + `)"
  exit 0
fi
if [ "$1" = "login" ] && [ "$2" = "--device-auth" ]; then
  echo "Open https://auth.openai.com/codex/device and enter code ABCD-12345"
  sleep 0.05
  cat > "$CODEX_HOME/auth.json" <<'EOF'
` + string(refreshedAuth) + `
EOF
  exit 0
fi
exit 1
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock codex: %v", err)
	}

	drv := NewCodexDriver(CodexDriverOptions{
		Binary:    mockBin,
		CodexHome: codexHome,
		ProxyEnvProvider: func() []string {
			return []string{"HTTPS_PROXY=http://127.0.0.1:8888"}
		},
	})

	// Test isolated probe + token refresh capture + JWT redaction in status message.
	probeRes, err := drv.ProbeAndRefresh(context.Background(), CredentialPayload{
		Format: StorageFormatFile,
		Data:   initialAuth,
	}, false)
	if err != nil {
		t.Fatalf("ProbeAndRefresh failed: %v", err)
	}
	if probeRes.Status != StatusValid {
		t.Fatalf("expected valid status, got %q (%s)", probeRes.Status, probeRes.StatusMessage)
	}
	if probeRes.UpdatedPayload == nil {
		t.Fatalf("expected refreshed auth.json payload to be captured")
	}
	if probeRes.Metadata == nil || probeRes.Metadata.Tier != "pro" {
		t.Fatalf("expected updated tier pro, got %+v", probeRes.Metadata)
	}
	if strings.Contains(probeRes.StatusMessage, refreshedJWT) {
		t.Fatalf("JWT leaked in status message: %q", probeRes.StatusMessage)
	}

	// Test isolated device-auth login.
	updates := make(chan LoginUpdate, 4)
	running, err := drv.StartLogin(context.Background(), LoginStartOptions{
		Timeout: 10 * time.Second,
		OnUpdate: func(u LoginUpdate) {
			updates <- u
		},
	})
	if err != nil {
		t.Fatalf("StartLogin failed: %v", err)
	}
	res := <-running.Done
	if res.State != LoginStateSucceeded || res.Payload == nil {
		t.Fatalf("expected login succeeded with payload, got state=%q err=%v msg=%q", res.State, res.Err, res.Message)
	}
	select {
	case u := <-updates:
		if u.AuthURL != "https://auth.openai.com/codex/device" || u.UserCode != "ABCD-12345" {
			t.Fatalf("unexpected login update: %+v", u)
		}
	default:
		t.Fatalf("expected at least one device-auth LoginUpdate")
	}
}
