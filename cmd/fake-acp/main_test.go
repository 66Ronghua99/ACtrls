package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters/agy"
)

func startTestServer(t *testing.T, brainDir string) (io.WriteCloser, *bufio.Scanner, <-chan error) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	srv := newServer(inR, outW, brainDir, func(int) {})
	done := make(chan error, 1)
	go func() {
		err := srv.run()
		_ = outW.Close()
		done <- err
	}()
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	t.Cleanup(func() {
		_ = inW.Close()
		_ = outR.Close()
	})
	return inW, sc, done
}

func sendRPC(t *testing.T, w io.Writer, msg map[string]any) {
	t.Helper()
	b, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal rpc: %v", err)
	}
	if _, err := w.Write(append(b, '\n')); err != nil {
		t.Fatalf("write rpc: %v", err)
	}
}

func readRPC(t *testing.T, sc *bufio.Scanner) rpcEnvelope {
	t.Helper()
	if !sc.Scan() {
		t.Fatalf("unexpected EOF reading rpc (err=%v)", sc.Err())
	}
	var env rpcEnvelope
	if err := json.Unmarshal(sc.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal rpc %q: %v", sc.Text(), err)
	}
	return env
}

func TestFakeACPStreamingTranscriptAndContentOnlySync(t *testing.T) {
	brainDir := t.TempDir()
	workDir := t.TempDir()
	inW, sc, _ := startTestServer(t, brainDir)

	sendRPC(t, inW, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	initResp := readRPC(t, sc)
	if initResp.Error != nil {
		t.Fatalf("initialize error: %+v", initResp.Error)
	}

	sendRPC(t, inW, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/new",
		"params":  map[string]any{"cwd": workDir},
	})
	newResp := readRPC(t, sc)
	var newResult struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(newResp.Result, &newResult); err != nil || newResult.SessionID == "" {
		t.Fatalf("invalid session/new result: %s (%v)", string(newResp.Result), err)
	}

	sendRPC(t, inW, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": newResult.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "hello qa [delay:5] [write-file:notes/ok.txt:qa-file-body]"}},
		},
	})

	var sawThought, sawTool, sawChunk, sawResult bool
	var fullText strings.Builder
	for !sawResult {
		env := readRPC(t, sc)
		if env.Method == "session/update" {
			var p struct {
				Update struct {
					SessionUpdate string `json:"sessionUpdate"`
					Content       struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"update"`
			}
			_ = json.Unmarshal(env.Params, &p)
			switch p.Update.SessionUpdate {
			case "agent_thought_chunk":
				sawThought = true
			case "tool_call":
				sawTool = true
			case "agent_message_chunk":
				sawChunk = true
				fullText.WriteString(p.Update.Content.Text)
			}
			continue
		}
		if string(env.ID) == "3" {
			if env.Error != nil {
				t.Fatalf("prompt returned unexpected error: %+v", env.Error)
			}
			sawResult = true
		}
	}

	if !sawThought || !sawTool || !sawChunk {
		t.Fatalf("expected thought=%v tool=%v chunk=%v", sawThought, sawTool, sawChunk)
	}
	if !strings.Contains(fullText.String(), "FAKE_ACP_REPLY:") || !strings.Contains(fullText.String(), "notes/ok.txt") {
		t.Fatalf("unexpected streamed reply: %q", fullText.String())
	}

	// Verify file write inside workspace.
	gotFile, err := os.ReadFile(filepath.Join(workDir, "notes", "ok.txt"))
	if err != nil || string(gotFile) != "qa-file-body" {
		t.Fatalf("expected written workspace file, got %q err=%v", string(gotFile), err)
	}

	// Verify agy adapter cleanly parses the generated transcript and strips thinking/tool noise.
	tp := filepath.Join(brainDir, newResult.SessionID, ".system_generated", "logs", "transcript.jsonl")
	rec, err := agy.New(brainDir, "agy").ParseSessionFile(tp)
	if err != nil {
		t.Fatalf("agy.ParseSessionFile: %v", err)
	}
	if rec.ProjectPath != workDir {
		t.Fatalf("expected ProjectPath=%q got %q", workDir, rec.ProjectPath)
	}
	if len(rec.Messages) != 2 {
		t.Fatalf("expected 2 parsed messages (user+assistant), got %d", len(rec.Messages))
	}
	if strings.Contains(rec.Messages[1].Markdown, "MUST_NOT_LEAK") {
		t.Fatalf("thinking/system content leaked into transcript markdown: %q", rec.Messages[1].Markdown)
	}
}

func TestFakeACPStreamErrorCancelAndPermission(t *testing.T) {
	inW, sc, _ := startTestServer(t, "")
	workDir := t.TempDir()

	sendRPC(t, inW, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]any{"cwd": workDir}})
	var nr struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(readRPC(t, sc).Result, &nr)

	// 1. Stream error directive must return JSON-RPC error after partial chunk.
	sendRPC(t, inW, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": nr.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "[delay:5] [rpc-error:simulated boom]"}},
		},
	})
	var gotErr *rpcError
	for gotErr == nil {
		env := readRPC(t, sc)
		if string(env.ID) == "2" {
			gotErr = env.Error
		}
	}
	if gotErr == nil || !strings.Contains(gotErr.Message, "simulated boom") {
		t.Fatalf("expected simulated boom error, got %+v", gotErr)
	}

	// 2. Permission request roundtrip.
	sendRPC(t, inW, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": nr.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "[need-approval]"}},
		},
	})
	var permDone bool
	for !permDone {
		env := readRPC(t, sc)
		if env.Method == "session/request_permission" {
			var reqID string
			_ = json.Unmarshal(env.ID, &reqID)
			sendRPC(t, inW, map[string]any{
				"jsonrpc": "2.0",
				"id":      reqID,
				"result":  map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow_once"}},
			})
			continue
		}
		if string(env.ID) == "3" {
			permDone = true
		}
	}

	// 3. Cancel in-flight delayed prompt.
	sendRPC(t, inW, map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": nr.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "[delay:5000] slow turn"}},
		},
	})
	time.Sleep(30 * time.Millisecond)
	sendRPC(t, inW, map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/cancel",
		"params":  map[string]any{"sessionId": nr.SessionID},
	})
	for {
		env := readRPC(t, sc)
		if string(env.ID) == "4" {
			if !strings.Contains(string(env.Result), "cancelled") {
				t.Fatalf("expected cancelled stopReason, got %s", string(env.Result))
			}
			break
		}
	}

	// 4. Path traversal must be rejected.
	if err := safeWriteInsideDir(workDir, "../escape.txt", "bad"); err == nil {
		t.Fatalf("expected path traversal rejection")
	}
}

func TestFakeACPDraftAndHangIgnoreCancelDirectives(t *testing.T) {
	inW, sc, _ := startTestServer(t, "")
	workDir := t.TempDir()

	sendRPC(t, inW, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]any{"cwd": workDir}})
	var nr struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(readRPC(t, sc).Result, &nr)

	// 1. [draft-ok:...] emits valid JSON coworker blueprint.
	sendRPC(t, inW, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": nr.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "You are drafting a Hydra AI Coworker blueprint\n[draft-ok:qa-auditor:QA Auditor] [delay:5]"}},
		},
	})
	var draftText strings.Builder
	for {
		env := readRPC(t, sc)
		if env.Method == "session/update" {
			var p struct {
				Update struct {
					SessionUpdate string `json:"sessionUpdate"`
					Content       struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"update"`
			}
			_ = json.Unmarshal(env.Params, &p)
			if p.Update.SessionUpdate == "agent_message_chunk" {
				draftText.WriteString(p.Update.Content.Text)
			}
			continue
		}
		if string(env.ID) == "2" {
			break
		}
	}
	if !strings.Contains(draftText.String(), `"id":"qa-auditor"`) || !strings.Contains(draftText.String(), `"name":"QA Auditor"`) {
		t.Fatalf("expected valid draft JSON, got: %q", draftText.String())
	}

	// 2. [hang-ignore-cancel] ignores session/cancel and unblocks on session/close.
	sendRPC(t, inW, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": nr.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "[hang-ignore-cancel]"}},
		},
	})
	var sawHungChunk bool
	for !sawHungChunk {
		env := readRPC(t, sc)
		if env.Method == "session/update" && strings.Contains(string(env.Params), "HUNG_AFTER_OUTPUT") {
			sawHungChunk = true
		}
	}
	sendRPC(t, inW, map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/cancel",
		"params":  map[string]any{"sessionId": nr.SessionID},
	})
	sendRPC(t, inW, map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "session/close",
		"params":  map[string]any{"sessionId": nr.SessionID},
	})
	for {
		env := readRPC(t, sc)
		if string(env.ID) == "4" {
			break
		}
	}
}
