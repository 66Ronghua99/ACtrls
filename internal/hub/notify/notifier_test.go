package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/hub/store"
)

type capturedRequest struct {
	Method  string
	Path    string
	Headers http.Header
	Body    []byte
}

func openTestStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, dbPath
}

func TestDispatcherNtfyBearerAndHeaderSanitization(t *testing.T) {
	st, dbPath := openTestStore(t)

	var (
		mu   sync.Mutex
		reqs []capturedRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, capturedRequest{
			Method:  r.Method,
			Path:    r.URL.Path,
			Headers: r.Header.Clone(),
			Body:    body,
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	cfg, err := json.Marshal(ntfyConfig{
		Endpoint: srv.URL + "/alerts",
		Token:    "tk_secret_123\r\nInjected: bad",
	})
	if err != nil {
		t.Fatalf("marshal ntfy config: %v", err)
	}
	if err := st.SaveNotifier(store.NotifierRecord{
		ID:         "ntfy-1",
		Kind:       "ntfy",
		Name:       "Primary Ntfy",
		ConfigJSON: string(cfg),
		Enabled:    true,
	}); err != nil {
		t.Fatalf("SaveNotifier: %v", err)
	}

	disp := NewDispatcher(st, srv.Client())
	secretBody := "EPHEMERAL_PREVIEW_DO_NOT_PERSIST_98765"
	disp.Send(
		context.Background(),
		"Task Done\r\nX-Evil: injected",
		secretBody,
		"https://hub.local/m/m1/s/s1\r\nX-Click-Evil: injected",
	)

	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 ntfy request, got %d", len(reqs))
	}
	got := reqs[0]
	if got.Method != http.MethodPost {
		t.Fatalf("expected POST, got %s", got.Method)
	}
	if got.Path != "/alerts" {
		t.Fatalf("expected path /alerts, got %s", got.Path)
	}
	if string(got.Body) != secretBody {
		t.Fatalf("expected body %q, got %q", secretBody, string(got.Body))
	}
	if title := got.Headers.Get("Title"); title != "Task DoneX-Evil: injected" {
		t.Fatalf("expected sanitized Title header, got %q", title)
	}
	if click := got.Headers.Get("Click"); click != "https://hub.local/m/m1/s/s1X-Click-Evil: injected" {
		t.Fatalf("expected sanitized Click header, got %q", click)
	}
	if auth := got.Headers.Get("Authorization"); auth != "Bearer tk_secret_123Injected: bad" {
		t.Fatalf("expected sanitized Bearer Authorization header, got %q", auth)
	}
	if got.Headers.Get("X-Evil") != "" || got.Headers.Get("X-Click-Evil") != "" || got.Headers.Get("Injected") != "" {
		t.Fatalf("header injection succeeded: %+v", got.Headers)
	}

	// Pure Relay Hub invariant: transient notification preview must not appear in SQLite files.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, readErr := os.ReadFile(dbPath + suffix)
		if readErr != nil {
			continue
		}
		if bytes.Contains(data, []byte(secretBody)) {
			t.Fatalf("notification body leaked into %s", dbPath+suffix)
		}
	}
}

func TestDispatcherBarkAndWebhook(t *testing.T) {
	st, _ := openTestStore(t)

	var (
		mu   sync.Mutex
		reqs = make(map[string]capturedRequest)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs[r.URL.Path] = capturedRequest{
			Method:  r.Method,
			Path:    r.URL.Path,
			Headers: r.Header.Clone(),
			Body:    body,
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	barkCfg, _ := json.Marshal(barkConfig{Endpoint: srv.URL + "/bark/device-key"})
	hookCfg, _ := json.Marshal(webhookConfig{
		URL: srv.URL + "/webhook",
		Headers: map[string]string{
			"X-Custom-Header": "custom-value\r\nIgnored: nope",
			"X-API-Key":       "key-42",
			"Bad\r\nKey":      "should-be-skipped",
		},
	})

	if err := st.SaveNotifier(store.NotifierRecord{
		ID:         "bark-1",
		Kind:       "bark",
		Name:       "iPhone Bark",
		ConfigJSON: string(barkCfg),
		Enabled:    true,
	}); err != nil {
		t.Fatalf("SaveNotifier bark: %v", err)
	}
	if err := st.SaveNotifier(store.NotifierRecord{
		ID:         "hook-1",
		Kind:       "webhook",
		Name:       "Ops Webhook",
		ConfigJSON: string(hookCfg),
		Enabled:    true,
	}); err != nil {
		t.Fatalf("SaveNotifier webhook: %v", err)
	}

	disp := NewDispatcher(st, srv.Client())
	disp.Send(context.Background(), "Build Complete", "All tests passed", "https://hub.example/m/m1/s/s1")

	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(reqs))
	}

	barkReq, ok := reqs["/bark/device-key"]
	if !ok {
		t.Fatalf("missing bark request")
	}
	if barkReq.Method != http.MethodPost {
		t.Fatalf("bark method: expected POST, got %s", barkReq.Method)
	}
	if ct := barkReq.Headers.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("bark Content-Type: expected application/json, got %q", ct)
	}
	var barkPayload notificationPayload
	if err := json.Unmarshal(barkReq.Body, &barkPayload); err != nil {
		t.Fatalf("unmarshal bark payload: %v", err)
	}
	if barkPayload.Title != "Build Complete" || barkPayload.Body != "All tests passed" || barkPayload.URL != "https://hub.example/m/m1/s/s1" {
		t.Fatalf("unexpected bark payload: %+v", barkPayload)
	}

	hookReq, ok := reqs["/webhook"]
	if !ok {
		t.Fatalf("missing webhook request")
	}
	if hookReq.Method != http.MethodPost {
		t.Fatalf("webhook method: expected POST, got %s", hookReq.Method)
	}
	if ct := hookReq.Headers.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("webhook Content-Type: expected application/json, got %q", ct)
	}
	if got := hookReq.Headers.Get("X-API-Key"); got != "key-42" {
		t.Fatalf("webhook X-API-Key: expected key-42, got %q", got)
	}
	if got := hookReq.Headers.Get("X-Custom-Header"); got != "custom-valueIgnored: nope" {
		t.Fatalf("webhook X-Custom-Header: expected sanitized value, got %q", got)
	}
	var hookPayload notificationPayload
	if err := json.Unmarshal(hookReq.Body, &hookPayload); err != nil {
		t.Fatalf("unmarshal webhook payload: %v", err)
	}
	if hookPayload.Title != "Build Complete" || hookPayload.Body != "All tests passed" || hookPayload.URL != "https://hub.example/m/m1/s/s1" {
		t.Fatalf("unexpected webhook payload: %+v", hookPayload)
	}
}

func TestDispatcherSkipsDisabledNotifiers(t *testing.T) {
	st, _ := openTestStore(t)

	var (
		mu    sync.Mutex
		paths []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	enabledCfg, _ := json.Marshal(webhookConfig{URL: srv.URL + "/enabled"})
	disabledCfg, _ := json.Marshal(webhookConfig{URL: srv.URL + "/disabled"})

	if err := st.SaveNotifier(store.NotifierRecord{
		ID:         "n-enabled",
		Kind:       "webhook",
		Name:       "Enabled",
		ConfigJSON: string(enabledCfg),
		Enabled:    true,
	}); err != nil {
		t.Fatalf("SaveNotifier enabled: %v", err)
	}
	if err := st.SaveNotifier(store.NotifierRecord{
		ID:         "n-disabled",
		Kind:       "webhook",
		Name:       "Disabled",
		ConfigJSON: string(disabledCfg),
		Enabled:    false,
	}); err != nil {
		t.Fatalf("SaveNotifier disabled: %v", err)
	}

	disp := NewDispatcher(st, srv.Client())
	disp.Send(context.Background(), "Title", "Body", "")

	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 1 || paths[0] != "/enabled" {
		t.Fatalf("expected only /enabled to be called, got %v", paths)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestDispatcherSkipsInvalidURLSchemesAndMalformedConfigs(t *testing.T) {
	st, _ := openTestStore(t)

	invalidRecords := []store.NotifierRecord{
		{ID: "bad-1", Kind: "ntfy", Name: "File scheme", ConfigJSON: `{"endpoint":"file:///etc/passwd"}`, Enabled: true},
		{ID: "bad-2", Kind: "bark", Name: "FTP scheme", ConfigJSON: `{"endpoint":"ftp://example.com/push"}`, Enabled: true},
		{ID: "bad-3", Kind: "webhook", Name: "Gopher scheme", ConfigJSON: `{"url":"gopher://127.0.0.1:6379/_INFO"}`, Enabled: true},
		{ID: "bad-4", Kind: "webhook", Name: "JS scheme", ConfigJSON: `{"url":"javascript:alert(1)"}`, Enabled: true},
		{ID: "bad-5", Kind: "ntfy", Name: "Missing host", ConfigJSON: `{"endpoint":"https:///only-path"}`, Enabled: true},
		{ID: "bad-6", Kind: "bark", Name: "Empty endpoint", ConfigJSON: `{"endpoint":""}`, Enabled: true},
		{ID: "bad-7", Kind: "webhook", Name: "Bad JSON", ConfigJSON: `{not-json`, Enabled: true},
		{ID: "bad-8", Kind: "unknown", Name: "Unknown kind", ConfigJSON: `{"url":"https://example.com/hook"}`, Enabled: true},
	}
	for _, rec := range invalidRecords {
		if err := st.SaveNotifier(rec); err != nil {
			t.Fatalf("SaveNotifier %s: %v", rec.ID, err)
		}
	}

	var calls int
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("ok")),
			}, nil
		}),
	}

	disp := NewDispatcher(st, client)
	disp.Send(context.Background(), "Title", "Body", "https://hub.example/")

	if calls != 0 {
		t.Fatalf("expected 0 HTTP requests for invalid notifiers, got %d", calls)
	}
}

type trackingBody struct {
	data   []byte
	offset int
	readN  int
	closed bool
}

func (b *trackingBody) Read(p []byte) (int, error) {
	if b.offset >= len(b.data) {
		return 0, io.EOF
	}
	n := copy(p, b.data[b.offset:])
	b.offset += n
	b.readN += n
	return n, nil
}

func (b *trackingBody) Close() error {
	b.closed = true
	return nil
}

func TestDispatcherDrainsLimitAndClosesResponseBody(t *testing.T) {
	st, _ := openTestStore(t)

	cfg, _ := json.Marshal(webhookConfig{URL: "https://hooks.example.test/notify"})
	if err := st.SaveNotifier(store.NotifierRecord{
		ID:         "hook-drain",
		Kind:       "webhook",
		Name:       "Drain Test",
		ConfigJSON: string(cfg),
		Enabled:    true,
	}); err != nil {
		t.Fatalf("SaveNotifier: %v", err)
	}

	body := &trackingBody{data: bytes.Repeat([]byte("a"), 8192)}
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       body,
			}, nil
		}),
	}

	disp := NewDispatcher(st, client)
	disp.Send(context.Background(), "Title", "Body", "https://hub.example/")

	if !body.closed {
		t.Fatalf("expected response body to be closed")
	}
	if body.readN != maxDiscardBytes {
		t.Fatalf("expected exactly %d bytes drained from large response body, got %d", maxDiscardBytes, body.readN)
	}
}
