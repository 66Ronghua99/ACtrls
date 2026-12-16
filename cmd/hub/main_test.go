package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/hub/store"
	hubupdater "github.com/66Ronghua99/Hydra/internal/hub/updater"
	"github.com/66Ronghua99/Hydra/internal/updater"
)

func TestDeriveLocalHealthURL(t *testing.T) {
	cases := []struct {
		name       string
		addr       string
		tlsEnabled bool
		want       string
	}{
		{name: "wildcard port", addr: ":8080", tlsEnabled: false, want: "http://127.0.0.1:8080/healthz"},
		{name: "ipv4 wildcard", addr: "0.0.0.0:9090", tlsEnabled: false, want: "http://127.0.0.1:9090/healthz"},
		{name: "ipv6 wildcard", addr: "[::]:8080", tlsEnabled: false, want: "http://127.0.0.1:8080/healthz"},
		{name: "localhost", addr: "localhost:8080", tlsEnabled: false, want: "http://localhost:8080/healthz"},
		{name: "ipv4 loopback", addr: "127.0.0.1:8081", tlsEnabled: false, want: "http://127.0.0.1:8081/healthz"},
		{name: "ipv6 loopback", addr: "[::1]:8082", tlsEnabled: false, want: "http://[::1]:8082/healthz"},
		{name: "non-loopback lan ip", addr: "192.168.1.50:8080", tlsEnabled: false, want: ""},
		{name: "direct tls skips loopback healthz", addr: ":443", tlsEnabled: true, want: ""},
		{name: "invalid addr", addr: "not-an-addr", tlsEnabled: false, want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := deriveLocalHealthURL(tc.addr, tc.tlsEnabled); got != tc.want {
				t.Fatalf("deriveLocalHealthURL(%q, %v) = %q, want %q", tc.addr, tc.tlsEnabled, got, tc.want)
			}
		})
	}
}

func TestResolveInitialNetworkConfigPrecedenceAndValidation(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mapEnv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	// 1. Default when neither store, flags, nor env are set.
	cfg, src, ts, err := resolveInitialNetworkConfig(st, "", "", "", mapEnv(nil))
	if err != nil || src != "default" || ts != 0 || cfg.Mode != updater.NetworkModeDirect {
		t.Fatalf("default resolution: got (%+v, %q, %d, %v)", cfg, src, ts, err)
	}

	// 2a. Legacy ACTRLS_HUB_* env vars fall back cleanly when HYDRA_HUB_* are unset.
	cfg, src, ts, err = resolveInitialNetworkConfig(st, "", "", "", mapEnv(map[string]string{
		"ACTRLS_HUB_UPDATE_MODE":   "mirror",
		"ACTRLS_HUB_UPDATE_MIRROR": "https://legacy-ghproxy.example.com/",
	}))
	if err != nil || src != "env" || ts != 0 || cfg.Mode != updater.NetworkModeMirror || cfg.MirrorURL != "https://legacy-ghproxy.example.com" {
		t.Fatalf("legacy env resolution: got (%+v, %q, %d, %v)", cfg, src, ts, err)
	}

	// 2b. Primary HYDRA_HUB_* env vars take precedence over legacy ACTRLS_HUB_*.
	cfg, src, ts, err = resolveInitialNetworkConfig(st, "", "", "", mapEnv(map[string]string{
		"HYDRA_HUB_UPDATE_MODE":    "mirror",
		"HYDRA_HUB_UPDATE_MIRROR":  "https://ghproxy.example.com/",
		"ACTRLS_HUB_UPDATE_MODE":   "direct",
		"ACTRLS_HUB_UPDATE_MIRROR": "https://legacy-ghproxy.example.com/",
	}))
	if err != nil || src != "env" || ts != 0 || cfg.Mode != updater.NetworkModeMirror || cfg.MirrorURL != "https://ghproxy.example.com" {
		t.Fatalf("env resolution: got (%+v, %q, %d, %v)", cfg, src, ts, err)
	}

	// 3. CLI flags take precedence over env vars.
	cfg, src, ts, err = resolveInitialNetworkConfig(st, "proxy", "http://127.0.0.1:17890", "", mapEnv(map[string]string{
		"HYDRA_HUB_UPDATE_MODE":   "mirror",
		"HYDRA_HUB_UPDATE_MIRROR": "https://ghproxy.example.com",
	}))
	if err != nil || src != "flag" || ts != 0 || cfg.Mode != updater.NetworkModeProxy || cfg.ProxyURL != "http://127.0.0.1:17890" {
		t.Fatalf("flag resolution: got (%+v, %q, %d, %v)", cfg, src, ts, err)
	}

	// 4. Invalid config fails fast without leaking credentials.
	_, _, _, err = resolveInitialNetworkConfig(st, "proxy", "ftp://alice:secret-pw@127.0.0.1:21", "", mapEnv(nil))
	if err == nil {
		t.Fatalf("expected error for invalid proxy scheme")
	}
	if strings.Contains(err.Error(), "secret-pw") {
		t.Fatalf("error leaked proxy credential: %v", err)
	}

	// 5. Persisted hub_settings["network_accel"] takes precedence over both flags and env.
	if err := st.SetHubSetting(hubupdater.HubSettingNetworkAccel, `{"mode":"mirror","mirror_url":"https://stored.example.com/"}`, 1700000999); err != nil {
		t.Fatalf("SetHubSetting: %v", err)
	}
	cfg, src, ts, err = resolveInitialNetworkConfig(st, "proxy", "http://127.0.0.1:17890", "", mapEnv(map[string]string{
		"HYDRA_HUB_UPDATE_MODE": "direct",
	}))
	if err != nil || src != "store" || ts != 1700000999 || cfg.Mode != updater.NetworkModeMirror || cfg.MirrorURL != "https://stored.example.com" {
		t.Fatalf("store precedence resolution: got (%+v, %q, %d, %v)", cfg, src, ts, err)
	}
}
