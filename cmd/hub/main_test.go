package main

import "testing"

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
