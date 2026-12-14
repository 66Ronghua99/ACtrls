package updater

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestNormalizeNetworkConfig(t *testing.T) {
	got := NormalizeNetworkConfig(NetworkConfig{
		Mode:            "  ",
		ProxyURL:        "  http://127.0.0.1:17890  ",
		MirrorURL:       "  https://mirror.example.com/prefix///  ",
		NoProxy:         "  localhost,127.0.0.1  ",
		ApplyToRuntimes: true,
	})
	if got.Mode != NetworkModeDirect {
		t.Fatalf("expected empty mode normalized to direct, got %q", got.Mode)
	}
	if got.ProxyURL != "http://127.0.0.1:17890" {
		t.Fatalf("unexpected ProxyURL %q", got.ProxyURL)
	}
	if got.MirrorURL != "https://mirror.example.com/prefix" {
		t.Fatalf("unexpected MirrorURL %q", got.MirrorURL)
	}
	if got.NoProxy != "localhost,127.0.0.1" {
		t.Fatalf("unexpected NoProxy %q", got.NoProxy)
	}
	if !got.ApplyToRuntimes {
		t.Fatalf("expected ApplyToRuntimes preserved as true")
	}
}

func TestValidateNetworkConfig(t *testing.T) {
	validCases := []struct {
		name          string
		cfg           NetworkConfig
		allowInsecure bool
	}{
		{
			name: "zero config defaults valid",
			cfg:  NetworkConfig{},
		},
		{
			name: "direct mode",
			cfg:  NetworkConfig{Mode: NetworkModeDirect},
		},
		{
			name: "proxy http loopback with credentials",
			cfg: NetworkConfig{
				Mode:     NetworkModeProxy,
				ProxyURL: "http://alice:secret@127.0.0.1:17890",
				NoProxy:  "localhost,127.0.0.1",
			},
		},
		{
			name: "proxy https without port",
			cfg: NetworkConfig{
				Mode:     NetworkModeProxy,
				ProxyURL: "https://proxy.example.com",
			},
		},
		{
			name: "proxy socks5",
			cfg: NetworkConfig{
				Mode:     NetworkModeProxy,
				ProxyURL: "socks5://127.0.0.1:1080",
			},
		},
		{
			name: "proxy socks5h ipv6",
			cfg: NetworkConfig{
				Mode:     NetworkModeProxy,
				ProxyURL: "socks5h://token@[::1]:1080",
			},
		},
		{
			name: "mirror https public host",
			cfg: NetworkConfig{
				Mode:      NetworkModeMirror,
				MirrorURL: "https://ghproxy.example.com/github/",
			},
		},
		{
			name: "mirror https public literal ip",
			cfg: NetworkConfig{
				Mode:      NetworkModeMirror,
				MirrorURL: "https://140.82.121.4:443",
			},
		},
		{
			name: "mirror http loopback allowed in test mode",
			cfg: NetworkConfig{
				Mode:      NetworkModeMirror,
				MirrorURL: "http://127.0.0.1:8080",
			},
			allowInsecure: true,
		},
	}

	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			if err := ValidateNetworkConfig(tc.cfg, tc.allowInsecure); err != nil {
				t.Fatalf("expected valid config, got error: %v", err)
			}
		})
	}

	invalidCases := []struct {
		name          string
		cfg           NetworkConfig
		allowInsecure bool
		wantSubstr    string
		forbidSubstr  string
	}{
		{
			name:       "unknown mode",
			cfg:        NetworkConfig{Mode: "vpn"},
			wantSubstr: "invalid network mode",
		},
		{
			name:       "control char in mode",
			cfg:        NetworkConfig{Mode: "direct\n"},
			wantSubstr: "control characters",
		},
		{
			name:       "control char in proxy_url",
			cfg:        NetworkConfig{Mode: NetworkModeProxy, ProxyURL: "http://127.0.0.1:8080\r\n"},
			wantSubstr: "control characters",
		},
		{
			name:       "null byte in mirror_url",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "https://mirror.example.com/\x00"},
			wantSubstr: "control characters",
		},
		{
			name:       "control char in no_proxy",
			cfg:        NetworkConfig{Mode: NetworkModeDirect, NoProxy: "localhost\n127.0.0.1"},
			wantSubstr: "control characters",
		},
		{
			name:       "no_proxy exceeds 2048 chars",
			cfg:        NetworkConfig{Mode: NetworkModeDirect, NoProxy: strings.Repeat("a", 2049)},
			wantSubstr: "2048",
		},
		{
			name:       "proxy mode with empty proxy_url",
			cfg:        NetworkConfig{Mode: NetworkModeProxy},
			wantSubstr: "proxy_url is required",
		},
		{
			name:       "proxy unsupported scheme",
			cfg:        NetworkConfig{Mode: NetworkModeProxy, ProxyURL: "ftp://127.0.0.1:21"},
			wantSubstr: "scheme",
		},
		{
			name:       "proxy missing host",
			cfg:        NetworkConfig{Mode: NetworkModeProxy, ProxyURL: "http://:8080"},
			wantSubstr: "hostname",
		},
		{
			name:       "proxy with query",
			cfg:        NetworkConfig{Mode: NetworkModeProxy, ProxyURL: "http://127.0.0.1:8080?a=1"},
			wantSubstr: "query",
		},
		{
			name:       "proxy with fragment",
			cfg:        NetworkConfig{Mode: NetworkModeProxy, ProxyURL: "http://127.0.0.1:8080#frag"},
			wantSubstr: "fragment",
		},
		{
			name:         "proxy invalid port out of range does not leak credentials",
			cfg:          NetworkConfig{Mode: NetworkModeProxy, ProxyURL: "http://alice:supersecret@127.0.0.1:70000"},
			wantSubstr:   "port",
			forbidSubstr: "supersecret",
		},
		{
			name:       "proxy port zero",
			cfg:        NetworkConfig{Mode: NetworkModeProxy, ProxyURL: "http://127.0.0.1:0"},
			wantSubstr: "port",
		},
		{
			name:       "proxy empty trailing colon port",
			cfg:        NetworkConfig{Mode: NetworkModeProxy, ProxyURL: "http://127.0.0.1:"},
			wantSubstr: "port",
		},
		{
			name:         "malformed proxy url does not leak credentials",
			cfg:          NetworkConfig{Mode: NetworkModeProxy, ProxyURL: "http://alice:supersecret@[::1"},
			wantSubstr:   "proxy_url",
			forbidSubstr: "supersecret",
		},
		{
			name:       "invalid proxy_url still rejected in direct mode",
			cfg:        NetworkConfig{Mode: NetworkModeDirect, ProxyURL: "ftp://bad:21"},
			wantSubstr: "scheme",
		},
		{
			name:       "mirror mode with empty mirror_url",
			cfg:        NetworkConfig{Mode: NetworkModeMirror},
			wantSubstr: "mirror_url is required",
		},
		{
			name:       "mirror non-https rejected in prod mode",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "http://mirror.example.com"},
			wantSubstr: "https",
		},
		{
			name:       "mirror with userinfo rejected",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "https://user:pass@mirror.example.com"},
			wantSubstr: "userinfo",
		},
		{
			name:       "mirror with query rejected",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "https://mirror.example.com?foo=bar"},
			wantSubstr: "query",
		},
		{
			name:       "mirror with fragment rejected",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "https://mirror.example.com#sec"},
			wantSubstr: "fragment",
		},
		{
			name:       "mirror with path traversal rejected",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "https://mirror.example.com/a/../b"},
			wantSubstr: "traversal",
		},
		{
			name:       "mirror with encoded path traversal rejected",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "https://mirror.example.com/%2e%2e/b"},
			wantSubstr: "traversal",
		},
		{
			name:       "mirror literal loopback ipv4 rejected",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "https://127.0.0.1:8443"},
			wantSubstr: "non-public",
		},
		{
			name:       "mirror literal loopback ipv6 rejected",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "https://[::1]:8443"},
			wantSubstr: "non-public",
		},
		{
			name:       "mirror literal private ip rejected",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "https://10.0.0.5"},
			wantSubstr: "non-public",
		},
		{
			name:       "mirror literal link-local metadata ip rejected",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "https://169.254.169.254"},
			wantSubstr: "non-public",
		},
		{
			name:       "mirror literal cgnat ip rejected",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "https://100.64.0.1"},
			wantSubstr: "non-public",
		},
		{
			name:       "mirror literal 0.0.0.0/8 ip rejected",
			cfg:        NetworkConfig{Mode: NetworkModeMirror, MirrorURL: "https://0.1.2.3"},
			wantSubstr: "non-public",
		},
		{
			name:       "invalid mirror_url still rejected in direct mode",
			cfg:        NetworkConfig{Mode: NetworkModeDirect, MirrorURL: "http://mirror.example.com"},
			wantSubstr: "https",
		},
	}

	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			err := ValidateNetworkConfig(tc.cfg, tc.allowInsecure)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSubstr)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantSubstr)) {
				t.Fatalf("expected error %q to contain %q", err.Error(), tc.wantSubstr)
			}
			if tc.forbidSubstr != "" && strings.Contains(err.Error(), tc.forbidSubstr) {
				t.Fatalf("error %q leaked forbidden secret %q", err.Error(), tc.forbidSubstr)
			}
		})
	}
}

func TestRedactProxyURL(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantMask  string
		wantCreds bool
	}{
		{
			name:      "empty",
			raw:       "   ",
			wantMask:  "",
			wantCreds: false,
		},
		{
			name:      "credential-free http",
			raw:       "  http://127.0.0.1:17890  ",
			wantMask:  "http://127.0.0.1:17890",
			wantCreds: false,
		},
		{
			name:      "user and password masked without percent-encoding stars",
			raw:       "http://alice:s3cr3t!@127.0.0.1:17890",
			wantMask:  "http://alice:***@127.0.0.1:17890",
			wantCreds: true,
		},
		{
			name:      "user with empty password still masked",
			raw:       "http://alice:@127.0.0.1:17890",
			wantMask:  "http://alice:***@127.0.0.1:17890",
			wantCreds: true,
		},
		{
			name:      "username-only token masked completely",
			raw:       "socks5h://secret-token@127.0.0.1:1080",
			wantMask:  "socks5h://***@127.0.0.1:1080",
			wantCreds: true,
		},
		{
			name:      "ipv6 host with credentials",
			raw:       "https://bob:pass@[::1]:8443",
			wantMask:  "https://bob:***@[::1]:8443",
			wantCreds: true,
		},
		{
			name:      "malformed url with credentials does not leak",
			raw:       "http://alice:supersecret@[::1",
			wantMask:  "http://***@[::1",
			wantCreds: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotMask, gotCreds := RedactProxyURL(tc.raw)
			if gotMask != tc.wantMask || gotCreds != tc.wantCreds {
				t.Fatalf("RedactProxyURL(%q) = (%q, %v), want (%q, %v)", tc.raw, gotMask, gotCreds, tc.wantMask, tc.wantCreds)
			}
			if strings.Contains(gotMask, "%2A") || strings.Contains(gotMask, "%2a") {
				t.Fatalf("masked URL %q must not percent-encode ***", gotMask)
			}
		})
	}
}

func TestRewriteMirrorURLAndMirrorHost(t *testing.T) {
	rewritten, err := RewriteMirrorURL(
		"https://ghproxy.example.com/prefix///",
		"https://github.com/66Ronghua99/ACtrls/releases/download/v1.0.0/hub.tar.gz",
	)
	if err != nil {
		t.Fatalf("RewriteMirrorURL failed: %v", err)
	}
	want := "https://ghproxy.example.com/prefix/https://github.com/66Ronghua99/ACtrls/releases/download/v1.0.0/hub.tar.gz"
	if rewritten != want {
		t.Fatalf("got %q, want %q", rewritten, want)
	}

	if host := MirrorHost("https://GHProxy.Example.COM.:8443/prefix/"); host != "ghproxy.example.com" {
		t.Fatalf("MirrorHost = %q, want ghproxy.example.com", host)
	}
	if host := MirrorHost("https://user:pass@ghproxy.example.com"); host != "" {
		t.Fatalf("expected invalid mirror with userinfo to return empty MirrorHost, got %q", host)
	}
	if host := MirrorHost("https://ghproxy.example.com/../escape"); host != "" {
		t.Fatalf("expected invalid mirror with traversal to return empty MirrorHost, got %q", host)
	}

	badRewrites := [][2]string{
		{"https://user:pass@mirror.example.com", "https://github.com/a/b"},
		{"https://mirror.example.com/../escape", "https://github.com/a/b"},
		{"https://mirror.example.com\n", "https://github.com/a/b"},
		{"https://mirror.example.com", "https://user:pass@github.com/a/b"},
		{"https://mirror.example.com", "https://github.com/a/../b"},
		{"https://mirror.example.com", "https://github.com/a/b\r\n"},
	}
	for _, pair := range badRewrites {
		if _, err := RewriteMirrorURL(pair[0], pair[1]); err == nil {
			t.Fatalf("expected RewriteMirrorURL(%q, %q) to fail", pair[0], pair[1])
		}
	}
}

func TestSafePublicDialContextBlocksNonPublicRanges(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"::1",
		"::ffff:127.0.0.1",
		"0.0.0.0",
		"0.1.2.3",
		"::ffff:0.1.2.3",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"fe80::1",
		"fc00::1",
		"100.64.0.1",
		"192.0.0.1",
		"198.18.0.1",
		"240.0.0.1",
		"224.0.0.1",
		"ff02::1",
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("failed to parse IP %q", s)
		}
		if !isBlockedIP(ip) {
			t.Fatalf("expected IP %q to be blocked", s)
		}
		addr := net.JoinHostPort(s, "443")
		if _, err := SafePublicDialContext(context.Background(), "tcp", addr); err == nil || !strings.Contains(err.Error(), "non-public") {
			t.Fatalf("expected SafePublicDialContext(%q) to refuse non-public IP, got %v", addr, err)
		}
	}
}

func TestProxyOnlyDialContextEnforcesConfiguredProxyAddress(t *testing.T) {
	// Bind a real local TCP listener to act as the configured proxy endpoint.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	proxyAddr := ln.Addr().String()
	proxyURL, err := url.Parse("http://" + proxyAddr)
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}

	dialFn := proxyOnlyDialContext(proxyURL, 2*time.Second)

	// Dialing the exact configured proxy succeeds.
	conn, err := dialFn(context.Background(), "tcp", proxyAddr)
	if err != nil {
		t.Fatalf("expected dial to configured proxy %s to succeed, got %v", proxyAddr, err)
	}
	_ = conn.Close()

	// Dialing any other host or port MUST be refused.
	forbidden := []string{
		"127.0.0.1:80",
		"127.0.0.1:443",
		"[::1]:" + proxyURL.Port(),
		"169.254.169.254:80",
		"github.com:443",
	}
	for _, target := range forbidden {
		if target == proxyAddr {
			continue
		}
		if c, err := dialFn(context.Background(), "tcp", target); err == nil {
			_ = c.Close()
			t.Fatalf("expected proxyOnlyDialContext to refuse %s", target)
		} else if !strings.Contains(err.Error(), "only configured proxy") {
			t.Fatalf("unexpected error for %s: %v", target, err)
		}
	}

	// Default port normalization for http (80), https (443), socks5/socks5h (1080).
	defaultPortCases := []struct {
		raw       string
		wrongPort string
		wantAllow string
	}{
		{"http://proxy.invalid", "proxy.invalid:8080", "proxy.invalid:80"},
		{"https://proxy.invalid", "proxy.invalid:80", "proxy.invalid:443"},
		{"socks5://proxy.invalid", "proxy.invalid:80", "proxy.invalid:1080"},
		{"socks5h://proxy.invalid", "proxy.invalid:443", "proxy.invalid:1080"},
	}
	for _, tc := range defaultPortCases {
		u, err := url.Parse(tc.raw)
		if err != nil {
			t.Fatalf("parse %s: %v", tc.raw, err)
		}
		d := proxyOnlyDialContext(u, 100*time.Millisecond)
		if _, err := d(context.Background(), "tcp", tc.wrongPort); err == nil || !strings.Contains(err.Error(), "only configured proxy") {
			t.Fatalf("for %s expected refusal on %s, got %v", tc.raw, tc.wrongPort, err)
		}
		// Matching default port passes the allowlist check (fails only at DNS/dial, NOT "only configured proxy").
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		_, dialErr := d(ctx, "tcp", tc.wantAllow)
		cancel()
		if dialErr != nil && strings.Contains(dialErr.Error(), "only configured proxy") {
			t.Fatalf("for %s expected default port %s to pass allowlist check, got %v", tc.raw, tc.wantAllow, dialErr)
		}
	}
}

func TestNewHTTPTransportModesAndHardening(t *testing.T) {
	modes := []NetworkConfig{
		{Mode: NetworkModeDirect},
		{Mode: NetworkModeMirror, MirrorURL: "https://mirror.example.com"},
		{Mode: NetworkModeProxy, ProxyURL: "http://127.0.0.1:17890"},
		{Mode: NetworkModeProxy, ProxyURL: "https://proxy.example.com:8443"},
		{Mode: NetworkModeProxy, ProxyURL: "socks5://127.0.0.1:1080"},
		{Mode: NetworkModeProxy, ProxyURL: "socks5h://user:pass@127.0.0.1:1080"},
	}

	req, _ := http.NewRequest(http.MethodGet, "https://github.com/66Ronghua99/ACtrls", nil)
	for _, cfg := range modes {
		tr, err := NewHTTPTransport(cfg, false, 5*time.Second, 12*time.Second)
		if err != nil {
			t.Fatalf("NewHTTPTransport(%+v) failed: %v", cfg, err)
		}
		if tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
			t.Fatalf("expected TLS MinVersion 1.2 for %+v", cfg)
		}
		if !tr.ForceAttemptHTTP2 {
			t.Fatalf("expected ForceAttemptHTTP2=true for %+v", cfg)
		}
		if tr.TLSHandshakeTimeout != 15*time.Second {
			t.Fatalf("expected TLSHandshakeTimeout=15s, got %v", tr.TLSHandshakeTimeout)
		}
		if tr.ResponseHeaderTimeout != 12*time.Second {
			t.Fatalf("expected ResponseHeaderTimeout=12s, got %v", tr.ResponseHeaderTimeout)
		}
		if tr.DialContext == nil {
			t.Fatalf("expected non-nil DialContext for %+v", cfg)
		}
		if cfg.Mode == NetworkModeProxy {
			if tr.Proxy == nil {
				t.Fatalf("expected non-nil Proxy for proxy mode")
			}
			gotProxy, err := tr.Proxy(req)
			if err != nil || gotProxy == nil || gotProxy.String() != cfg.ProxyURL {
				t.Fatalf("unexpected Proxy() result: %v, err=%v", gotProxy, err)
			}
		} else {
			if tr.Proxy != nil {
				t.Fatalf("expected nil Proxy for mode %q", cfg.Mode)
			}
			if _, err := tr.DialContext(context.Background(), "tcp", "127.0.0.1:443"); err == nil || !strings.Contains(err.Error(), "non-public") {
				t.Fatalf("expected SSRF block on loopback for mode %q, got %v", cfg.Mode, err)
			}
		}
		tr.CloseIdleConnections()
	}
}

func TestSanitizeProxyErrorRedactsCredentials(t *testing.T) {
	proxyWithPass := "http://alice:topsecret@127.0.0.1:17890"
	err := sanitizeProxyError(errors.New("proxyconnect tcp: http://alice:topsecret@127.0.0.1:17890: connection refused"), proxyWithPass)
	if strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("password leaked in error: %v", err)
	}
	if !strings.Contains(err.Error(), "http://alice:***@127.0.0.1:17890") {
		t.Fatalf("expected redacted proxy URL in error, got: %v", err)
	}

	proxyToken := "socks5h://my-secret-token@127.0.0.1:1080"
	err2 := sanitizeProxyError(errors.New("dial proxy socks5h://my-secret-token@127.0.0.1:1080 failed"), proxyToken)
	if strings.Contains(err2.Error(), "my-secret-token") {
		t.Fatalf("token leaked in error: %v", err2)
	}
	if !strings.Contains(err2.Error(), "socks5h://***@127.0.0.1:1080") {
		t.Fatalf("expected redacted token URL in error, got: %v", err2)
	}
}
