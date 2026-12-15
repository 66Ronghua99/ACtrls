package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func tempUnixSockPath(t *testing.T) string {
	t.Helper()
	// Keep the socket path short to stay well under macOS's 104-byte sun_path limit.
	dir, err := os.MkdirTemp("/tmp", "actrl-dial-*")
	if err != nil {
		t.Fatalf("create temp sock dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "run.sock")
}

func TestDialRetrySucceedsWhenSocketAppears(t *testing.T) {
	sockPath := tempUnixSockPath(t)
	t.Setenv("ACTRL_DIAL_RETRY_MS", "3000")

	var hits atomic.Int32
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}),
	}

	listenErrCh := make(chan error, 1)
	lnCh := make(chan net.Listener, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			listenErrCh <- err
			return
		}
		lnCh <- ln
		listenErrCh <- nil
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		select {
		case ln := <-lnCh:
			_ = ln.Close()
		default:
		}
	})

	start := time.Now()
	client := newCLIClient(sockPath, "", true)
	raw, err := client.doJSON(http.MethodPost, "/v1/run/complete", map[string]any{"summary": "done"})
	elapsed := time.Since(start)

	if lErr := <-listenErrCh; lErr != nil {
		t.Fatalf("failed starting unix listener: %v", lErr)
	}
	if err != nil {
		t.Fatalf("expected request to succeed once socket appeared, got error: %v", err)
	}
	if strings.TrimSpace(string(raw)) != `{"ok":true}` {
		t.Fatalf("unexpected response body: %q", string(raw))
	}
	if hits.Load() != 1 {
		t.Fatalf("expected handler called once, got %d", hits.Load())
	}
	if elapsed < 250*time.Millisecond {
		t.Fatalf("expected retry to wait for delayed socket, elapsed=%v", elapsed)
	}
	if elapsed > 2500*time.Millisecond {
		t.Fatalf("expected prompt recovery after socket appeared, elapsed=%v", elapsed)
	}
}

func TestDialRetryTimesOutCleanly(t *testing.T) {
	sockPath := tempUnixSockPath(t)
	t.Setenv("ACTRL_DIAL_RETRY_MS", "300")

	start := time.Now()
	client := newCLIClient(sockPath, "", true)
	_, err := client.doJSON(http.MethodGet, "/v1/tasks", nil)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("expected dial error for missing socket, got nil")
	}
	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOENT) {
		t.Fatalf("expected ENOENT/ErrNotExist error, got: %v", err)
	}
	if elapsed < 250*time.Millisecond {
		t.Fatalf("expected retries to consume ~300ms budget, elapsed=%v", elapsed)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("expected dial retry to stay bounded near 300ms, elapsed=%v", elapsed)
	}
}

func TestDialRetryDoesNotRetryHTTP500(t *testing.T) {
	sockPath := tempUnixSockPath(t)
	t.Setenv("ACTRL_DIAL_RETRY_MS", "1500")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	var hits atomic.Int32
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"INTERNAL","error":"boom"}`))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})

	client := newCLIClient(sockPath, "", true)
	_, reqErr := client.doJSON(http.MethodPost, "/v1/run/complete", map[string]any{"summary": "done"})
	if reqErr == nil || !strings.Contains(reqErr.Error(), "INTERNAL: boom") {
		t.Fatalf("expected INTERNAL: boom error, got: %v", reqErr)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected HTTP 500 handler invoked exactly once (no post-connect retry), got %d", got)
	}
}

func TestDialRetryContextCancelAndEnvParsing(t *testing.T) {
	t.Run("context cancellation aborts immediately", func(t *testing.T) {
		sockPath := tempUnixSockPath(t)
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := dialUnixWithRetry(ctx, sockPath, 10*time.Second)
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got: %v", err)
		}
		if elapsed > time.Second {
			t.Fatalf("expected prompt abort on context cancellation, elapsed=%v", elapsed)
		}
	})

	t.Run("ACTRL_DIAL_RETRY_MS=0 disables retries", func(t *testing.T) {
		sockPath := tempUnixSockPath(t)
		t.Setenv("ACTRL_DIAL_RETRY_MS", "0")
		if got := dialRetryMaxWait(); got != 0 {
			t.Fatalf("expected 0, got %v", got)
		}

		start := time.Now()
		_, err := newCLIClient(sockPath, "", true).doJSON(http.MethodGet, "/v1/tasks", nil)
		elapsed := time.Since(start)
		if err == nil {
			t.Fatalf("expected error for missing socket")
		}
		if elapsed > 100*time.Millisecond {
			t.Fatalf("expected immediate failure when retries disabled, elapsed=%v", elapsed)
		}
	})

	t.Run("ACTRL_DIAL_RETRY_MS bounds and fallback", func(t *testing.T) {
		t.Setenv("ACTRL_DIAL_RETRY_MS", "")
		if got := dialRetryMaxWait(); got != defaultDialRetryMaxWait {
			t.Fatalf("empty env: got %v, want %v", got, defaultDialRetryMaxWait)
		}
		t.Setenv("ACTRL_DIAL_RETRY_MS", "-50")
		if got := dialRetryMaxWait(); got != defaultDialRetryMaxWait {
			t.Fatalf("negative env: got %v, want %v", got, defaultDialRetryMaxWait)
		}
		t.Setenv("ACTRL_DIAL_RETRY_MS", "not-a-number")
		if got := dialRetryMaxWait(); got != defaultDialRetryMaxWait {
			t.Fatalf("invalid env: got %v, want %v", got, defaultDialRetryMaxWait)
		}
		t.Setenv("ACTRL_DIAL_RETRY_MS", "999999999")
		if got := dialRetryMaxWait(); got != maxDialRetryMaxWait {
			t.Fatalf("huge env: got %v, want %v", got, maxDialRetryMaxWait)
		}
		t.Setenv("ACTRL_DIAL_RETRY_MS", "250")
		if got := dialRetryMaxWait(); got != 250*time.Millisecond {
			t.Fatalf("valid env: got %v, want 250ms", got)
		}
	})
}
