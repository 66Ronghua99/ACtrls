package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestHelperJSONRPCServer runs as a fake child JSON-RPC server when GO_WANT_JSONRPC_HELPER=1.
func TestHelperJSONRPCServer(t *testing.T) {
	if os.Getenv("GO_WANT_JSONRPC_HELPER") != "1" {
		return
	}
	mode := os.Getenv("HELPER_MODE")
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(os.Stdout)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var env rpcEnvelope
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}
		if env.Method == "" {
			// Response to a server-initiated request -> echo it as a notification so test can observe it.
			_ = enc.Encode(map[string]any{
				"method": "test/observed_response",
				"params": map[string]any{
					"id":     json.RawMessage(env.ID),
					"result": json.RawMessage(env.Result),
					"error":  env.Error,
				},
			})
			continue
		}
		switch env.Method {
		case "echo":
			// Deliberately omit "jsonrpc" field in codex mode to verify compatibility.
			resp := map[string]any{"id": json.RawMessage(env.ID), "result": json.RawMessage(env.Params)}
			if mode != "omit_jsonrpc" {
				resp["jsonrpc"] = "2.0"
			}
			_ = enc.Encode(resp)
		case "trigger_server_request":
			// Send a server-initiated request with a string ID, plus an unknown method request.
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      "srv-req-1",
				"method":  "client/ask",
				"params":  map[string]any{"question": "approve?"},
			})
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      "srv-req-unknown",
				"method":  "unknown/method",
				"params":  map[string]any{},
			})
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(env.ID), "result": map[string]any{"sent": true}})
		case "crash":
			fmt.Fprintln(os.Stderr, "simulated fatal crash")
			os.Exit(2)
		}
	}
	os.Exit(0)
}

func TestJSONRPCConnCallServerRequestAndCrash(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var obsMu sync.Mutex
	observed := make(map[string]rpcEnvelope)
	obsCh := make(chan string, 4)

	conn, err := startJSONRPCProcess(
		ctx,
		os.Args[0],
		[]string{"-test.run=^TestHelperJSONRPCServer$"},
		"",
		[]string{"GO_WANT_JSONRPC_HELPER=1", "HELPER_MODE=omit_jsonrpc"},
		rpcHandlers{
			OnRequest: func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				if method == "client/ask" {
					return map[string]any{"approved": true}, nil
				}
				return nil, ErrRPCMethodNotFound
			},
			OnNotification: func(method string, params json.RawMessage) {
				if method != "test/observed_response" {
					return
				}
				var obs struct {
					ID     string        `json:"id"`
					Result json.RawMessage `json:"result"`
					Error  *JSONRPCError `json:"error"`
				}
				if json.Unmarshal(params, &obs) == nil {
					obsMu.Lock()
					observed[obs.ID] = rpcEnvelope{Result: obs.Result, Error: obs.Error}
					obsMu.Unlock()
					obsCh <- obs.ID
				}
			},
		},
	)
	if err != nil {
		t.Fatalf("startJSONRPCProcess: %v", err)
	}
	defer conn.Close(context.Background())

	var echoOut map[string]string
	if err := conn.Call(ctx, "echo", map[string]string{"hello": "world"}, &echoOut); err != nil {
		t.Fatalf("Call echo: %v", err)
	}
	if echoOut["hello"] != "world" {
		t.Fatalf("unexpected echo result: %+v", echoOut)
	}

	if err := conn.Call(ctx, "trigger_server_request", nil, nil); err != nil {
		t.Fatalf("Call trigger_server_request: %v", err)
	}

	for i := 0; i < 2; i++ {
		select {
		case <-obsCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for server request observation %d", i)
		}
	}

	obsMu.Lock()
	known := observed["srv-req-1"]
	unknown := observed["srv-req-unknown"]
	obsMu.Unlock()

	if !strings.Contains(string(known.Result), `"approved":true`) {
		t.Fatalf("expected approved response for srv-req-1, got %+v", known)
	}
	if unknown.Error == nil || unknown.Error.Code != -32601 {
		t.Fatalf("expected -32601 for unknown method, got %+v", unknown)
	}

	// Trigger crash and verify pending Call fails promptly with stderr diagnostic.
	if err := conn.Call(ctx, "crash", nil, nil); err == nil {
		t.Fatalf("expected error after child crash")
	} else if !strings.Contains(err.Error(), "simulated fatal crash") {
		t.Fatalf("expected stderr tail in crash error, got: %v", err)
	}
}

func TestMergeEnvDeduplicatesAndPreservesCase(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"HTTP_PROXY=http://old-proxy:1111",
		"http_proxy=http://old-proxy:1111",
		"NO_PROXY=old.local",
		"HOME=/Users/test",
	}
	overrides := []string{
		"INVALID_NO_EQUALS",
		"=emptykey",
		"ACTRL_SOCK=/tmp/control.sock",
		"HTTP_PROXY=http://127.0.0.1:7890",
		"http_proxy=http://127.0.0.1:7890",
		"HTTPS_PROXY=http://127.0.0.1:7890",
		"https_proxy=http://127.0.0.1:7890",
		"ALL_PROXY=http://127.0.0.1:7890",
		"all_proxy=http://127.0.0.1:7890",
		"NO_PROXY=127.0.0.1,localhost,::1,hub.example.com",
		"no_proxy=127.0.0.1,localhost,::1,hub.example.com",
		"HTTP_PROXY=http://127.0.0.1:9999",
	}
	merged := mergeEnv(base, overrides)
	counts := make(map[string]int, len(merged))
	values := make(map[string]string, len(merged))
	for _, kv := range merged {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("unexpected malformed entry %q", kv)
		}
		counts[k]++
		values[k] = v
	}
	for k, n := range counts {
		if n != 1 {
			t.Fatalf("duplicate env key %q appeared %d times in %v", k, n, merged)
		}
	}
	if values["PATH"] != "/usr/bin" || values["HOME"] != "/Users/test" {
		t.Fatalf("base env lost: %v", values)
	}
	if values["HTTP_PROXY"] != "http://127.0.0.1:9999" {
		t.Fatalf("HTTP_PROXY = %q, want latest override http://127.0.0.1:9999", values["HTTP_PROXY"])
	}
	if values["http_proxy"] != "http://127.0.0.1:7890" {
		t.Fatalf("http_proxy = %q, want http://127.0.0.1:7890", values["http_proxy"])
	}
	if values["HTTPS_PROXY"] != "http://127.0.0.1:7890" || values["ALL_PROXY"] != "http://127.0.0.1:7890" {
		t.Fatalf("unexpected HTTPS_PROXY/ALL_PROXY: %v", values)
	}
	if values["NO_PROXY"] != "127.0.0.1,localhost,::1,hub.example.com" || values["no_proxy"] != "127.0.0.1,localhost,::1,hub.example.com" {
		t.Fatalf("unexpected NO_PROXY/no_proxy: %v", values)
	}
	if values["ACTRL_SOCK"] != "/tmp/control.sock" {
		t.Fatalf("ACTRL_SOCK = %q, want /tmp/control.sock", values["ACTRL_SOCK"])
	}
}
