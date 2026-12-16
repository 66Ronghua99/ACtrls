package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultSockPathPrecedenceAndFallback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HYDRA_SOCK", "")
	t.Setenv("ACTRL_SOCK", "")

	wantHydra := filepath.Join(home, ".hydra", "run", "control.sock")
	if got := defaultSockPath(); got != wantHydra {
		t.Fatalf("fresh home defaultSockPath() = %q, want %q", got, wantHydra)
	}

	// Legacy ~/.actrl/run/control.sock fallback when ~/.hydra/run/control.sock is absent.
	legacySock := filepath.Join(home, ".actrl", "run", "control.sock")
	if err := os.MkdirAll(filepath.Dir(legacySock), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacySock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := defaultSockPath(); got != legacySock {
		t.Fatalf("legacy fallback defaultSockPath() = %q, want %q", got, legacySock)
	}

	// Primary ~/.hydra/run/control.sock wins over legacy ~/.actrl when both exist.
	if err := os.MkdirAll(filepath.Dir(wantHydra), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wantHydra, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := defaultSockPath(); got != wantHydra {
		t.Fatalf("hydra primary defaultSockPath() = %q, want %q", got, wantHydra)
	}

	// Legacy ACTRL_SOCK env var works when HYDRA_SOCK is unset.
	t.Setenv("ACTRL_SOCK", "/tmp/legacy.sock")
	if got := defaultSockPath(); got != "/tmp/legacy.sock" {
		t.Fatalf("ACTRL_SOCK fallback = %q, want /tmp/legacy.sock", got)
	}

	// HYDRA_SOCK takes precedence over ACTRL_SOCK.
	t.Setenv("HYDRA_SOCK", "/tmp/hydra.sock")
	if got := defaultSockPath(); got != "/tmp/hydra.sock" {
		t.Fatalf("HYDRA_SOCK precedence = %q, want /tmp/hydra.sock", got)
	}
}

func TestGetenvFallback(t *testing.T) {
	t.Setenv("HYDRA_RUN_TOKEN", "")
	t.Setenv("ACTRL_RUN_TOKEN", "legacy-tok")
	if got := getenvFallback("HYDRA_RUN_TOKEN", "ACTRL_RUN_TOKEN"); got != "legacy-tok" {
		t.Fatalf("legacy token fallback = %q, want legacy-tok", got)
	}
	t.Setenv("HYDRA_RUN_TOKEN", "hydra-tok")
	if got := getenvFallback("HYDRA_RUN_TOKEN", "ACTRL_RUN_TOKEN"); got != "hydra-tok" {
		t.Fatalf("primary token precedence = %q, want hydra-tok", got)
	}
}
