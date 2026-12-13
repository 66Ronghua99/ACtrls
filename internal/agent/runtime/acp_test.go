package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cory/actrls/internal/agent/config"
	"github.com/cory/actrls/internal/protocol"
)

func TestHelperACPServer(t *testing.T) {
	if os.Getenv("GO_WANT_ACP_HELPER") != "1" {
		return
	}
	flavor := os.Getenv("ACP_FLAVOR") // "agy" | "kimi" | "omp"
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(os.Stdout)

	var mu sync.Mutex
	write := func(v any) {
		mu.Lock()
		_ = enc.Encode(v)
		mu.Unlock()
	}

	pendingPerm := make(chan json.RawMessage, 1)
	curModel := "gemini-4-neon"
	curEffort := "high"
	curMode := "default"

	makeConfigOptions := func() []map[string]any {
		if flavor == "omp" {
			return []map[string]any{
				{
					"id": "mode", "name": "Mode", "category": "mode", "type": "select", "currentValue": curMode,
					"options": []map[string]any{
						{"value": "default", "name": "Default"},
						{"value": "plan", "name": "Plan"},
					},
				},
				{
					"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": curModel,
					"options": []map[string]any{
						{"value": "deepseek/deepseek-v4-pro", "name": "DeepSeek V4 Pro"},
						{"value": "kimi-code/k3", "name": "K3"},
					},
				},
			}
		}
		return []map[string]any{
			{
				"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": curModel,
				"options": []map[string]any{
					{"value": "gemini-4-neon", "name": "Gemini 4 Neon"},
					{"value": "claude-opus-5-5", "name": "Claude Opus 5.5"},
				},
			},
			{
				"id": "thought_level", "name": "Thinking Level", "category": "thought_level", "type": "select", "currentValue": curEffort,
				"options": []map[string]any{
					{"value": "low", "name": "Low"},
					{"value": "high", "name": "High"},
					{"value": "xhigh", "name": "Extra"},
				},
			},
			{
				"id": "mode", "name": "Mode", "category": "mode", "type": "select", "currentValue": curMode,
				"options": []map[string]any{
					{"value": "default", "name": "Default"},
					{"value": "auto", "name": "Auto"},
					{"value": "plan", "name": "Plan"},
				},
			},
		}
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var env rpcEnvelope
		if json.Unmarshal([]byte(line), &env) != nil {
			continue
		}
		if env.Method == "" {
			// Response to our session/request_permission server request.
			select {
			case pendingPerm <- env.Result:
			default:
			}
			continue
		}
		switch env.Method {
		case "initialize":
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result":  map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"loadSession": true}},
			})
		case "session/list":
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result": map[string]any{
					"sessions": []map[string]any{{"sessionId": "existing-1", "cwd": "/tmp"}},
				},
			})
		case "session/new", "session/resume":
			sid := "acp-sess-1"
			var p struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(env.Params, &p) == nil && p.SessionID != "" {
				sid = p.SessionID
			}
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result": map[string]any{
					"sessionId":     sid,
					"configOptions": makeConfigOptions(),
				},
			})
		case "session/set_config_option":
			var p struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(env.Params, &p)
			switch p.ConfigID {
			case "model":
				curModel = p.Value
			case "thought_level":
				curEffort = p.Value
			case "mode":
				curMode = p.Value
			}
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result":  map[string]any{"configOptions": makeConfigOptions()},
			})
		case "session/prompt":
			var p struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(env.Params, &p)
			reqID := append(json.RawMessage(nil), env.ID...)
			promptText := ""
			if len(p.Prompt) > 0 {
				promptText = p.Prompt[0].Text
			}
			go func() {
				// Emit thought (must not appear in streaming markdown), tool activity, permission request, and prose chunk.
				write(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_thought_chunk",
							"content":       map[string]any{"type": "text", "text": "secret reasoning"},
						},
					},
				})
				write(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"title":         "Run go test ./...",
							"kind":          "execute",
						},
					},
				})
				if strings.Contains(promptText, "need_approval") {
					write(map[string]any{
						"jsonrpc": "2.0",
						"id":      "perm-1",
						"method":  "session/request_permission",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"toolCall": map[string]any{
								"toolCallId": "tc-1",
								"title":      "Run shell command",
								"kind":       "execute",
								"rawInput":   map[string]any{"command": "go test ./..."},
							},
							"options": []map[string]any{
								{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
								{"optionId": "allow_always", "name": "Allow always", "kind": "allow_always"},
								{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
							},
						},
					})
					resRaw := <-pendingPerm
					write(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "perm=" + string(resRaw)},
							},
						},
					})
				} else {
					write(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "Final prose answer."},
							},
						},
					})
				}
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
			}()
		case "session/close":
			write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(env.ID), "result": map[string]any{}})
		}
	}
	os.Exit(0)
}

func TestACPDriverDynamicConfigApprovalsAndFullAccess(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{
		AgentType:     "agy",
		DefaultBinary: os.Args[0],
		ACPArgs:       []string{"-test.run=^TestHelperACPServer$"},
		ExtraEnv:      []string{"GO_WANT_ACP_HELPER=1", "ACP_FLAVOR=agy"},
	})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var deltas []string
	var activities []protocol.LiveActivity
	reqCh := make(chan protocol.PendingInteraction, 4)
	doneCh := make(chan error, 4)

	drv.SetCallbacks(DriverCallbacks{
		OnContentDelta: func(_ SessionKey, _ string, delta string) {
			mu.Lock()
			deltas = append(deltas, delta)
			mu.Unlock()
		},
		OnActivity: func(_ SessionKey, act protocol.LiveActivity) {
			mu.Lock()
			activities = append(activities, act)
			mu.Unlock()
		},
		OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
			reqCh <- item
		},
		OnTurnFinished: func(_ SessionKey, _ string, err error) {
			doneCh <- err
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	policy := config.CLIPolicy{AllowFullAccess: true}

	// 1. OpenSession parses configOptions cleanly.
	snap, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		ProjectPath: "/tmp",
		CreateNew:   true,
		Policy:      policy,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	if snap.Config.CurrentModel != "gemini-4-neon" || snap.Config.CurrentEffort != "high" || len(snap.Config.AvailableModels) != 2 {
		t.Fatalf("unexpected parsed ACP config: %+v", snap.Config)
	}

	// 2. Zero-restart model & effort switch.
	m := "claude-opus-5-5"
	e := "xhigh"
	updated, err := drv.UpdateConfig(ctx, snap.SessionID, ConfigPatch{Model: &m, Effort: &e}, policy)
	if err != nil || updated.CurrentModel != "claude-opus-5-5" || updated.CurrentEffort != "xhigh" {
		t.Fatalf("UpdateConfig failed: cfg=%+v err=%v", updated, err)
	}

	// 3. Default mode: session/request_permission emits PendingInteraction and waits for RespondInteraction.
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "please need_approval"}, nil, policy); err != nil {
		t.Fatalf("SendPrompt default: %v", err)
	}
	var pending protocol.PendingInteraction
	select {
	case pending = <-reqCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for ACP permission interaction")
	}
	if pending.Kind != "approval" || pending.Summary != "go test ./..." || len(pending.Options) != 3 {
		t.Fatalf("unexpected pending ACP approval: %+v", pending)
	}
	if err := drv.RespondInteraction(ctx, snap.SessionID, InteractionResponse{
		InteractionID: pending.InteractionID,
		Decision:      "allow_once",
	}); err != nil {
		t.Fatalf("RespondInteraction: %v", err)
	}
	select {
	case turnErr := <-doneCh:
		if turnErr != nil {
			t.Fatalf("turn failed: %v", turnErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for turn finish")
	}

	mu.Lock()
	joined := strings.Join(deltas, "")
	deltas = nil
	mu.Unlock()
	if strings.Contains(joined, "secret reasoning") {
		t.Fatalf("reasoning leaked into content deltas: %q", joined)
	}
	if !strings.Contains(joined, `"optionId":"allow_once"`) {
		t.Fatalf("expected allow_once echoed back by fake ACP server, got %q", joined)
	}

	// 4. Switch to full-access mid-session (zero restart) -> tool permission auto-approves without prompting!
	full := "full-access"
	if _, err := drv.UpdateConfig(ctx, snap.SessionID, ConfigPatch{PermissionMode: &full}, policy); err != nil {
		t.Fatalf("UpdateConfig full-access: %v", err)
	}
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "again need_approval"}, nil, policy); err != nil {
		t.Fatalf("SendPrompt full-access: %v", err)
	}
	select {
	case unexpected := <-reqCh:
		t.Fatalf("expected auto-approval in full-access, but got interaction: %+v", unexpected)
	case turnErr := <-doneCh:
		if turnErr != nil {
			t.Fatalf("full-access turn failed: %v", turnErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for full-access turn finish")
	}
	mu.Lock()
	joined2 := strings.Join(deltas, "")
	mu.Unlock()
	if !strings.Contains(joined2, `"optionId":"allow_once"`) {
		t.Fatalf("expected allow_once auto-approval in full-access (not persistent allow_always), got %q", joined2)
	}
}

func TestACPDriverCancelTurnWithoutActiveConnNotifiesTurnFinished(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{
		AgentType:     "agy",
		DefaultBinary: "agy",
	})
	defer drv.Shutdown(context.Background())

	doneCh := make(chan SessionKey, 1)
	drv.SetCallbacks(DriverCallbacks{
		OnTurnFinished: func(key SessionKey, _ string, err error) {
			if err != nil {
				t.Errorf("unexpected error in OnTurnFinished: %v", err)
			}
			doneCh <- key
		},
	})

	if err := drv.CancelTurn(context.Background(), "orphan-session"); err != nil {
		t.Fatalf("CancelTurn returned error: %v", err)
	}
	select {
	case key := <-doneCh:
		if key.AgentType != "agy" || key.SessionID != "orphan-session" {
			t.Fatalf("unexpected key: %+v", key)
		}
	case <-time.After(time.Second):
		t.Fatalf("expected OnTurnFinished when CancelTurn called with no active connection")
	}
}

func TestACPInitCapabilitiesAndMultimodalBlocks(t *testing.T) {
	rawInit := json.RawMessage(`{
		"protocolVersion": 1,
		"agentCapabilities": {
			"promptCapabilities": {
				"image": true,
				"embeddedContext": true
			}
		}
	}`)
	caps := parseACPInitPromptCapabilities(rawInit)
	if caps == nil || !caps.Image || !caps.EmbeddedContext {
		t.Fatalf("unexpected parsed prompt capabilities: %+v", caps)
	}

	blocks := buildACPPromptBlocks(PromptInput{
		Text: "explain this",
		Images: []ResolvedImage{
			{MIMEType: "image/png", DataBase64: "iVBORw0KGgo="},
		},
		Files: []ResolvedFile{
			{RelPath: "a.go", URI: "file:///repo/a.go", MIMEType: "text/x-go", Mode: "embedded", Content: "package a"},
			{RelPath: "big.log", URI: "file:///repo/big.log", MIMEType: "text/plain", Mode: "link"},
		},
	}, caps)

	if len(blocks) != 4 {
		t.Fatalf("expected 4 ACP blocks, got %d: %+v", len(blocks), blocks)
	}
	if blocks[0]["type"] != "text" || blocks[1]["type"] != "image" || blocks[1]["mimeType"] != "image/png" {
		t.Fatalf("unexpected text/image blocks: %+v", blocks[:2])
	}
	if blocks[2]["type"] != "resource" {
		t.Fatalf("expected embedded file mapped to resource, got %+v", blocks[2])
	}
	if blocks[3]["type"] != "resource_link" || blocks[3]["name"] != "big.log" {
		t.Fatalf("expected link file mapped to resource_link, got %+v", blocks[3])
	}

	// When CLI does not support embeddedContext, even embedded files downgrade to resource_link.
	noEmbedCaps := &protocol.PromptCapabilities{Image: true, EmbeddedContext: false}
	downgraded := buildACPPromptBlocks(PromptInput{
		Files: []ResolvedFile{
			{RelPath: "a.go", URI: "file:///repo/a.go", MIMEType: "text/x-go", Mode: "embedded", Content: "package a"},
		},
	}, noEmbedCaps)
	if len(downgraded) != 1 || downgraded[0]["type"] != "resource_link" {
		t.Fatalf("expected downgrade to resource_link when embeddedContext=false, got %+v", downgraded)
	}
}
