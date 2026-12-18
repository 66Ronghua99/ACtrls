package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/clidesc"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/66Ronghua99/Hydra/internal/updater"
)

func TestHelperACPServer(t *testing.T) {
	if os.Getenv("GO_WANT_ACP_HELPER") != "1" {
		return
	}
	if logFile := strings.TrimSpace(os.Getenv("ACP_ARGS_LOG")); logFile != "" {
		appDirFlag := ""
		for i := 0; i < len(os.Args)-1; i++ {
			if os.Args[i] == "--app-data-dir" {
				appDirFlag = os.Args[i+1]
			}
		}
		f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = f.WriteString(appDirFlag + "\n")
			_ = f.Close()
		}
	}
	if envLogFile := strings.TrimSpace(os.Getenv("ACP_ENV_LOG")); envLogFile != "" {
		snapshot := map[string]string{
			"HTTP_PROXY":  os.Getenv("HTTP_PROXY"),
			"http_proxy":  os.Getenv("http_proxy"),
			"HTTPS_PROXY": os.Getenv("HTTPS_PROXY"),
			"https_proxy": os.Getenv("https_proxy"),
			"ALL_PROXY":   os.Getenv("ALL_PROXY"),
			"all_proxy":   os.Getenv("all_proxy"),
			"NO_PROXY":    os.Getenv("NO_PROXY"),
			"no_proxy":    os.Getenv("no_proxy"),
		}
		if b, err := json.Marshal(snapshot); err == nil {
			if f, err := os.OpenFile(envLogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
				_, _ = f.Write(append(b, '\n'))
				_ = f.Close()
			}
		}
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
			if initLogFile := strings.TrimSpace(os.Getenv("ACP_INIT_LOG")); initLogFile != "" {
				if f, err := os.OpenFile(initLogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
					_, _ = f.Write(append(append([]byte(nil), env.Params...), '\n'))
					_ = f.Close()
				}
			}
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result": map[string]any{
					"protocolVersion": 1,
					"agentCapabilities": map[string]any{
						"loadSession":         true,
						"sessionCapabilities": map[string]any{"fork": map[string]any{}},
					},
				},
			})
		case "session/fork":
			var p struct {
				SessionID string `json:"sessionId"`
				CWD       string `json:"cwd"`
			}
			_ = json.Unmarshal(env.Params, &p)
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result": map[string]any{
					"sessionId":     p.SessionID + "-forked",
					"configOptions": makeConfigOptions(),
				},
			})
		case "session/list":
			sessions := []map[string]any{{"sessionId": "existing-1", "cwd": "/tmp"}}
			if rawList := strings.TrimSpace(os.Getenv("ACP_LIST_SESSIONS")); rawList != "" {
				var custom []map[string]any
				if json.Unmarshal([]byte(rawList), &custom) == nil {
					sessions = custom
				}
			}
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result": map[string]any{
					"sessions": sessions,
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
				} else if strings.Contains(promptText, "need_elicitation_url") {
					write(map[string]any{
						"jsonrpc": "2.0",
						"id":      "elicit-url-1",
						"method":  "elicitation/create",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"mode":      "url",
							"message":   "Authenticate in browser",
							"url":       "https://example.com/auth",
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
								"content":       map[string]any{"type": "text", "text": "elicit=" + string(resRaw)},
							},
						},
					})
				} else if strings.Contains(promptText, "need_elicitation") {
					write(map[string]any{
						"jsonrpc": "2.0",
						"id":      "elicit-1",
						"method":  "elicitation/create",
						"params": map[string]any{
							"sessionId":  p.SessionID,
							"toolCallId": "tc-ask-1",
							"mode":       "form",
							"message":    "Please clarify your preferences",
							"requestedSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"q0_select": map[string]any{
										"type":        "string",
										"title":       "Database",
										"description": "Which database should we use?",
										"oneOf": []map[string]any{
											{"const": "sqlite", "title": "SQLite", "description": "Single-file embedded DB"},
											{"const": "postgres", "title": "PostgreSQL", "description": "Server RDBMS"},
										},
									},
									"q0_write_in": map[string]any{
										"type":  "string",
										"title": "Other database",
									},
									"q1_select": map[string]any{
										"type":        "array",
										"title":       "Modules",
										"description": "Select modules to enable",
										"items": map[string]any{
											"type": "string",
											"oneOf": []map[string]any{
												{"const": "auth", "title": "Auth"},
												{"const": "metrics", "title": "Metrics"},
											},
										},
									},
									"q1_write_in": map[string]any{
										"type":  "string",
										"title": "Other module",
									},
									"q2_notes": map[string]any{
										"type":        "string",
										"title":       "Notes",
										"description": "Any extra instructions?",
									},
								},
								"propertyOrdering": []string{"q0_select", "q0_write_in", "q1_select", "q1_write_in", "q2_notes"},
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
								"content":       map[string]any{"type": "text", "text": "elicit=" + string(resRaw)},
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
			if closeLog := strings.TrimSpace(os.Getenv("ACP_CLOSE_LOG")); closeLog != "" {
				var p struct {
					SessionID string `json:"sessionId"`
				}
				_ = json.Unmarshal(env.Params, &p)
				if f, err := os.OpenFile(closeLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
					_, _ = f.WriteString(p.SessionID + "\n")
					_ = f.Close()
				}
			}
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
		OnContentDelta: func(_ SessionKey, _, _ string, delta string) {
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
		OnTurnFinished: func(_ SessionKey, outcome protocol.TurnOutcome) {
			if outcome.Error != "" {
				doneCh <- errors.New(outcome.Error)
			} else {
				doneCh <- nil
			}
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
		OnTurnFinished: func(key SessionKey, outcome protocol.TurnOutcome) {
			if outcome.Error != "" {
				t.Errorf("unexpected error in OnTurnFinished: %s", outcome.Error)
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

func TestACPAvailableCommandsParsingAndLiveUpdates(t *testing.T) {
	// 1. Parser sanitization, deduplication, and kind classification across flavors.
	raw := []acpAvailableCommand{
		{Name: "/compact", Description: "Compact context", Input: &struct {
			Hint string `json:"hint"`
		}{Hint: "[focus]"}},
		{Name: "compact", Description: "Duplicate should be skipped"},
		{Name: "bad name", Description: "Whitespace rejected"},
		{Name: "skill:brainstorming", Description: "Design skill"},
		{Name: "frontend-slides", Description: "Slides skill"},
	}
	agyCmds := parseACPAvailableCommands("agy", raw)
	if len(agyCmds) != 3 {
		t.Fatalf("expected 3 sanitized agy commands, got %+v", agyCmds)
	}
	if agyCmds[0].Name != "compact" || agyCmds[0].Kind != "command" || agyCmds[0].InputHint != "[focus]" {
		t.Fatalf("unexpected agy compact cmd: %+v", agyCmds[0])
	}
	if agyCmds[1].Name != "skill:brainstorming" || agyCmds[1].Kind != "skill" {
		t.Fatalf("unexpected agy skill: %+v", agyCmds[1])
	}
	if agyCmds[2].Name != "frontend-slides" || agyCmds[2].Kind != "skill" {
		t.Fatalf("expected agy non-builtin frontend-slides classified as skill, got %+v", agyCmds[2])
	}

	ompCmds := parseACPAvailableCommands("omp", raw)
	if ompCmds[2].Kind != "command" {
		t.Fatalf("expected omp non-skill: command classified as command, got %+v", ompCmds[2])
	}

	// 2. Notification arriving before session registration is captured in sessionCommands,
	//    and mid-session update fires OnCommandsChanged callback.
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
	defer drv.Shutdown(context.Background())

	var gotKey SessionKey
	var gotCmds []protocol.SlashCommand
	drv.SetCallbacks(DriverCallbacks{
		OnCommandsChanged: func(key SessionKey, cmds []protocol.SlashCommand) {
			gotKey = key
			gotCmds = cmds
		},
	})

	earlyParams := json.RawMessage(`{
		"sessionId": "s-early",
		"update": {
			"sessionUpdate": "available_commands_update",
			"availableCommands": [
				{"name": "plan", "description": "Plan carefully"},
				{"name": "brainstorming", "description": "Explore design"}
			]
		}
	}`)
	drv.handleNotification("session/update", earlyParams)
	if len(gotCmds) != 0 {
		t.Fatalf("expected no callback before session registered, got %+v", gotCmds)
	}
	drv.mu.Lock()
	if len(drv.sessionCommands["s-early"]) != 2 || len(drv.projectCommands) != 0 {
		drv.mu.Unlock()
		t.Fatalf("expected early commands captured only in sessionCommands before project binding")
	}
	drv.sessions["s-early"] = &acpSessionMeta{sessionID: "s-early", projectPath: "/tmp/proj-early"}
	drv.mu.Unlock()

	liveParams := json.RawMessage(`{
		"sessionId": "s-early",
		"update": {
			"sessionUpdate": "available_commands_update",
			"availableCommands": [
				{"name": "compact", "description": "Compact now", "input": {"hint": "[focus]"}}
			]
		}
	}`)
	drv.handleNotification("session/update", liveParams)
	if gotKey.SessionID != "s-early" || len(gotCmds) != 1 || gotCmds[0].Name != "compact" || gotCmds[0].InputHint != "[focus]" {
		t.Fatalf("expected OnCommandsChanged callback with compact, got key=%+v cmds=%+v", gotKey, gotCmds)
	}
}

func TestACPDriverForkSession(t *testing.T) {
	if !parseACPInitSupportsFork(json.RawMessage(`{"agentCapabilities":{"sessionCapabilities":{"fork":{}}}}`)) {
		t.Fatalf("expected camelCase fork capability parsed")
	}
	if !parseACPInitSupportsFork(json.RawMessage(`{"agent_capabilities":{"session_capabilities":{"fork":{}}}}`)) {
		t.Fatalf("expected snake_case fork capability parsed")
	}
	if parseACPInitSupportsFork(json.RawMessage(`{"agentCapabilities":{"sessionCapabilities":{"list":{}}}}`)) {
		t.Fatalf("expected missing fork capability to return false")
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	drv := NewACPDriver(ACPDriverOptions{
		AgentType:      "agy",
		DefaultBinary:  exe,
		ACPArgs:        []string{"-test.run=TestHelperACPServer"},
		ExtraEnv:       []string{"GO_WANT_ACP_HELPER=1", "ACP_FLAVOR=agy"},
		InitTimeout:    5 * time.Second,
		RequestTimeout: 5 * time.Second,
	})
	defer drv.Shutdown(context.Background())

	policy := config.CLIPolicy{DefaultPermission: "default", AllowFullAccess: true}
	if drv.SupportsMidHistoryFork() {
		t.Fatalf("ACP v1 driver must report SupportsMidHistoryFork() == false")
	}
	newID, err := drv.ForkSession(context.Background(), "acp-sess-1", "/tmp/proj", "", -1, policy)
	if err != nil || newID != "acp-sess-1-forked" {
		t.Fatalf("ACP ForkSession failed: newID=%q err=%v", newID, err)
	}
}

func TestACPAutoApproveToolsAndCodexPolicy(t *testing.T) {
	// Security invariant: AutoApproveTools must never deserialize from wire JSON.
	var patch ConfigPatch
	if err := json.Unmarshal([]byte(`{"permission_mode":"default","auto_approve_tools":true,"AutoApproveTools":true}`), &patch); err != nil {
		t.Fatalf("unmarshal ConfigPatch: %v", err)
	}
	if patch.AutoApproveTools {
		t.Fatalf("AutoApproveTools must ignore wire JSON deserialization")
	}

	// Codex policy: workspace-write Bot auto-approves inside workspaceWrite sandbox even when allowFull=false.
	ap, sm, _ := codexPolicyArgs("default", false, true)
	if ap != "never" || sm != "workspace-write" {
		t.Fatalf("expected never/workspace-write for autoApproveTools=true, got %q/%q", ap, sm)
	}
	apDef, smDef, _ := codexPolicyArgs("default", false, false)
	if apDef != "on-request" || smDef != "workspace-write" {
		t.Fatalf("expected on-request/workspace-write for interactive default, got %q/%q", apDef, smDef)
	}

	// ACP driver: workspace-write Bot (autoApproveTools=true, allowFull=false) auto-approves tool calls
	// while still refusing to auto-answer interactive questions.
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy"})
	var (
		cbMu          sync.Mutex
		approvedTitle string
		requestedItem *protocol.PendingInteraction
	)
	drv.SetCallbacks(DriverCallbacks{
		OnAutoApproved: func(_ SessionKey, title, _ string) {
			cbMu.Lock()
			approvedTitle = title
			cbMu.Unlock()
		},
		OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
			cp := item
			cbMu.Lock()
			requestedItem = &cp
			cbMu.Unlock()
		},
	})
	drv.mu.Lock()
	drv.sessions["bot-s1"] = &acpSessionMeta{
		sessionID:        "bot-s1",
		permissionMode:   "default",
		allowFull:        false,
		autoApproveTools: true,
	}
	drv.mu.Unlock()

	toolParams := json.RawMessage(`{
		"sessionId": "bot-s1",
		"toolCall": {"toolCallId": "tc-1", "title": "Run git status", "kind": "execute"},
		"options": [
			{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
			{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"}
		]
	}`)
	res, err := drv.handleServerRequest(context.Background(), "session/request_permission", toolParams)
	if err != nil {
		t.Fatalf("handleServerRequest tool error: %v", err)
	}
	cbMu.Lock()
	gotApproved := approvedTitle
	gotReqBefore := requestedItem
	cbMu.Unlock()
	if gotApproved != "Run git status" {
		t.Fatalf("expected OnAutoApproved for tool call, got %q (res=%+v)", gotApproved, res)
	}
	if gotReqBefore != nil {
		t.Fatalf("expected no blocking interaction for auto-approved tool, got %+v", gotReqBefore)
	}

	// Interactive question must never be auto-approved even when autoApproveTools=true.
	qCtx, cancel := context.WithCancel(context.Background())
	qDone := make(chan struct{})
	qParams := json.RawMessage(`{
		"sessionId": "bot-s1",
		"toolCall": {"toolCallId": "tc-q", "title": "Ask User Question", "kind": "ask_user_question", "rawInput": {"question": "Pick option?"}},
		"options": [{"optionId": "opt-a", "name": "Option A", "kind": "allow_once"}]
	}`)
	go func() {
		defer close(qDone)
		_, _ = drv.handleServerRequest(qCtx, "session/request_permission", qParams)
	}()
	deadline := time.Now().Add(2 * time.Second)
	var gotReq *protocol.PendingInteraction
	for time.Now().Before(deadline) {
		cbMu.Lock()
		gotReq = requestedItem
		cbMu.Unlock()
		if gotReq != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-qDone
	if gotReq == nil || gotReq.Kind != "question" {
		t.Fatalf("expected interactive question to trigger PendingInteraction even with autoApproveTools=true, got %+v", gotReq)
	}
}

func TestACPDriverIsolatedAppDataDirRoutingAndLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	root := t.TempDir()
	geminiDir := filepath.Join(root, ".gemini")
	orcaHashDir := filepath.Join(geminiDir, "orca", "agy-sessions", "hash-abc")
	outsideDir := filepath.Join(root, "Library", "Application Support", "orca", "agy-sessions", "hash-abc")
	projDir := filepath.Join(root, "codes", "CoResidentAgents")
	for _, d := range []string{geminiDir, orcaHashDir, outsideDir, projDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	argsLog := filepath.Join(root, "acp-args.log")

	drv := NewACPDriver(ACPDriverOptions{
		AgentType:      "agy",
		DefaultBinary:  exe,
		ACPArgs:        []string{"-test.run=TestHelperACPServer", "--"},
		ExtraEnv:       []string{"GO_WANT_ACP_HELPER=1", "ACP_FLAVOR=agy", "ACP_ARGS_LOG=" + argsLog},
		GeminiDir:      geminiDir,
		InitTimeout:    5 * time.Second,
		RequestTimeout: 5 * time.Second,
	})
	defer drv.Shutdown(context.Background())

	policy := config.CLIPolicy{DefaultPermission: "default", AllowFullAccess: true}
	ctx := context.Background()

	// 1. Open default session (no --app-data-dir).
	if _, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		SessionID:   "default-s1",
		ProjectPath: projDir,
		Policy:      policy,
	}); err != nil {
		t.Fatalf("OpenSession default: %v", err)
	}

	// 2. Open Orca isolated session (spawns separate process with relative --app-data-dir).
	if _, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		SessionID:   "orca-s1",
		ProjectPath: projDir,
		AppDataDir:  orcaHashDir,
		Policy:      policy,
	}); err != nil {
		t.Fatalf("OpenSession orca: %v", err)
	}

	// Verify two distinct connections were spawned, and the Orca one passed a relative --app-data-dir.
	expectedRel, err := filepath.Rel(geminiDir, orcaHashDir)
	if err != nil || filepath.IsAbs(expectedRel) {
		t.Fatalf("expected relative path, got %q err=%v", expectedRel, err)
	}
	rawArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("read args log: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(rawArgs), "\n"), "\n")
	if len(lines) != 2 || lines[0] != "" || lines[1] != expectedRel {
		t.Fatalf("expected 2 spawns (default '', orca %q), got %q", expectedRel, lines)
	}

	// 3. Reject relative, parent-traversal, or symlinked app_data_dir.
	if _, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		SessionID:   "bad-rel",
		ProjectPath: projDir,
		AppDataDir:  "relative/path",
		Policy:      policy,
	}); err == nil {
		t.Fatalf("expected relative app_data_dir rejected")
	}
	if _, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		SessionID:   "bad-outside",
		ProjectPath: projDir,
		AppDataDir:  outsideDir,
		Policy:      policy,
	}); err == nil {
		t.Fatalf("expected parent-traversal app_data_dir outside geminiDir rejected")
	}
	if _, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		SessionID:   "bad-parent",
		ProjectPath: projDir,
		AppDataDir:  root,
		Policy:      policy,
	}); err == nil {
		t.Fatalf("expected parent app_data_dir (rel == '..') rejected")
	}
	symDir := filepath.Join(root, "sym-orca")
	if err := os.Symlink(orcaHashDir, symDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		SessionID:   "bad-sym",
		ProjectPath: projDir,
		AppDataDir:  symDir,
		Policy:      policy,
	}); err == nil {
		t.Fatalf("expected symlinked app_data_dir rejected")
	}

	// 4. Closing Orca session closes its isolated conn while keeping the default conn intact.
	if err := drv.CloseSession(ctx, "orca-s1"); err != nil {
		t.Fatalf("CloseSession orca: %v", err)
	}
	drv.mu.Lock()
	_, hasDefault := drv.conns[acpConnKey{}]
	_, hasOrca := drv.conns[acpConnKey{dirKey: orcaHashDir}]
	drv.mu.Unlock()
	if !hasDefault || hasOrca {
		t.Fatalf("expected default conn alive and orca conn closed, hasDefault=%v hasOrca=%v", hasDefault, hasOrca)
	}
}

func TestACPDriverSuppressesTrailingUpdatesWhenInactiveOrCancelled(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var deltas []string
	var activities []protocol.LiveActivity
	var commands []protocol.SlashCommand
	drv.SetCallbacks(DriverCallbacks{
		OnContentDelta: func(_ SessionKey, _, _ string, delta string) {
			mu.Lock()
			deltas = append(deltas, delta)
			mu.Unlock()
		},
		OnActivity: func(_ SessionKey, act protocol.LiveActivity) {
			mu.Lock()
			activities = append(activities, act)
			mu.Unlock()
		},
		OnCommandsChanged: func(_ SessionKey, cmds []protocol.SlashCommand) {
			mu.Lock()
			commands = append(commands, cmds...)
			mu.Unlock()
		},
	})

	drv.mu.Lock()
	drv.sessions["s-cancel"] = &acpSessionMeta{
		sessionID:       "s-cancel",
		activeTurn:      true,
		turnID:          "turn-1",
		cancelledTurnID: "turn-1",
	}
	drv.sessions["s-idle"] = &acpSessionMeta{
		sessionID:  "s-idle",
		activeTurn: false,
		turnID:     "turn-0",
	}
	drv.mu.Unlock()

	for _, sid := range []string{"s-cancel", "s-idle"} {
		drv.handleNotification("session/update", json.RawMessage(`{"sessionId":"`+sid+`","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"stale"}}}`))
		drv.handleNotification("session/update", json.RawMessage(`{"sessionId":"`+sid+`","update":{"sessionUpdate":"agent_thought_chunk"}}`))
		drv.handleNotification("session/update", json.RawMessage(`{"sessionId":"`+sid+`","update":{"sessionUpdate":"tool_call","title":"stale tool"}}`))
		drv.handleNotification("session/update", json.RawMessage(`{"sessionId":"`+sid+`","update":{"sessionUpdate":"retrying","message":"EOF"}}`))
		drv.handleNotification("session/update", json.RawMessage(`{"sessionId":"`+sid+`","update":{"sessionUpdate":"error","message":"stale error"}}`))
		drv.handleNotification("session/error", json.RawMessage(`{"sessionId":"`+sid+`","message":"stale session error"}`))
	}
	// Stderr retry signal must also skip cancelled turns.
	drv.handleStderrLine("API error (attempt 2/8): unexpected EOF; retrying in 4s")

	// Session metadata updates (available_commands_update) must still be processed while idle/cancelled.
	drv.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "s-cancel",
		"update": {
			"sessionUpdate": "available_commands_update",
			"availableCommands": [{"name": "plan", "description": "Plan work"}]
		}
	}`))

	// Trailing permission request on cancelled, idle, or closed sessions must immediately return cancelled without blocking.
	for _, sid := range []string{"s-cancel", "s-idle", "s-closed"} {
		permRes, permErr := drv.handleServerRequest(context.Background(), "session/request_permission", json.RawMessage(`{
			"sessionId": "`+sid+`",
			"toolCall": {"toolCallId": "tc-1", "title": "Run shell"},
			"options": [{"optionId": "allow", "name": "Allow", "kind": "allow_once"}]
		}`))
		if permErr != nil {
			t.Fatalf("handleServerRequest(%s): %v", sid, permErr)
		}
		outcomeMap, _ := permRes.(map[string]any)["outcome"].(map[string]any)
		if outcomeMap["outcome"] != "cancelled" {
			t.Fatalf("expected cancelled permission outcome for %s, got %+v", sid, permRes)
		}
	}

	mu.Lock()
	if len(deltas) != 0 || len(activities) != 0 {
		t.Fatalf("expected all trailing deltas/activities suppressed, got deltas=%+v activities=%+v", deltas, activities)
	}
	if len(commands) != 1 || commands[0].Name != "plan" {
		t.Fatalf("expected available_commands_update to still apply, got %+v", commands)
	}
	mu.Unlock()

	// Starting a fresh turn on s-cancel clears cancelledTurnID and allows deltas again.
	drv.mu.Lock()
	drv.sessions["s-cancel"].activeTurn = true
	drv.sessions["s-cancel"].turnID = "turn-2"
	drv.sessions["s-cancel"].cancelledTurnID = ""
	drv.mu.Unlock()

	drv.handleNotification("session/update", json.RawMessage(`{"sessionId":"s-cancel","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"fresh"}}}`))
	mu.Lock()
	if len(deltas) != 1 || deltas[0] != "fresh" {
		t.Fatalf("expected fresh turn delta delivered, got %+v", deltas)
	}
	mu.Unlock()
}

func TestACPDriverDynamicEnvProvider(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://stale-host-proxy:1111")
	envLog := filepath.Join(t.TempDir(), "acp-env.jsonl")

	var envMu sync.RWMutex
	curNetCfg := updater.NetworkConfig{
		Mode:            updater.NetworkModeProxy,
		ProxyURL:        "http://127.0.0.1:7890",
		NoProxy:         "corp.local",
		ApplyToRuntimes: true,
	}

	drv := NewACPDriver(ACPDriverOptions{
		AgentType:     "agy",
		DefaultBinary: os.Args[0],
		ACPArgs:       []string{"-test.run=^TestHelperACPServer$"},
		ExtraEnv:      []string{"GO_WANT_ACP_HELPER=1", "ACP_FLAVOR=agy", "ACP_ENV_LOG=" + envLog},
		EnvProvider: func() []string {
			envMu.RLock()
			cfg := curNetCfg
			envMu.RUnlock()
			return config.BuildRuntimeProxyEnv(cfg, "https://hub.example.com:8443")
		},
		InitTimeout:    5 * time.Second,
		RequestTimeout: 5 * time.Second,
	})
	defer drv.Shutdown(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	policy := config.CLIPolicy{DefaultPermission: "default", AllowFullAccess: true}

	// First spawn receives initial dynamic proxy env.
	snap1, err := drv.OpenSession(ctx, OpenSessionRequest{ProjectPath: t.TempDir(), CreateNew: true, Policy: policy})
	if err != nil {
		t.Fatalf("OpenSession #1: %v", err)
	}
	if err := drv.CloseSession(ctx, snap1.SessionID); err != nil {
		t.Fatalf("CloseSession #1: %v", err)
	}
	drv.EvictIdleProcess(ctx, 0)

	// Dynamically update proxy config before spawning next process.
	envMu.Lock()
	curNetCfg = updater.NetworkConfig{
		Mode:            updater.NetworkModeProxy,
		ProxyURL:        "socks5://127.0.0.1:1080",
		NoProxy:         "updated.local",
		ApplyToRuntimes: true,
	}
	envMu.Unlock()

	snap2, err := drv.OpenSession(ctx, OpenSessionRequest{ProjectPath: t.TempDir(), CreateNew: true, Policy: policy})
	if err != nil {
		t.Fatalf("OpenSession #2: %v", err)
	}
	_ = drv.CloseSession(ctx, snap2.SessionID)

	raw, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatalf("read env log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 spawned process env snapshots, got %d (%q)", len(lines), string(raw))
	}
	var first, second map[string]string
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("unmarshal snapshot #1: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("unmarshal snapshot #2: %v", err)
	}

	if first["HTTP_PROXY"] != "http://127.0.0.1:7890" || first["HTTPS_PROXY"] != "http://127.0.0.1:7890" || first["ALL_PROXY"] != "http://127.0.0.1:7890" {
		t.Fatalf("unexpected first proxy env: %+v", first)
	}
	if first["NO_PROXY"] != "127.0.0.1,localhost,::1,hub.example.com,corp.local" {
		t.Fatalf("unexpected first NO_PROXY: %q", first["NO_PROXY"])
	}
	if second["HTTP_PROXY"] != "socks5://127.0.0.1:1080" || second["http_proxy"] != "socks5://127.0.0.1:1080" || second["ALL_PROXY"] != "socks5://127.0.0.1:1080" {
		t.Fatalf("unexpected second proxy env: %+v", second)
	}
	if second["NO_PROXY"] != "127.0.0.1,localhost,::1,hub.example.com,updated.local" || second["no_proxy"] != second["NO_PROXY"] {
		t.Fatalf("unexpected second NO_PROXY: %+v", second)
	}
}

func TestIsACPQuestionRequestClassification(t *testing.T) {
	tests := []struct {
		name     string
		title    string
		kind     string
		rawInput string
		want     bool
	}{
		{
			name:     "execute git commit mentioning interactive question",
			title:    `git commit -m "fix: surface interactive question replies"`,
			kind:     "execute",
			rawInput: `{"command":"git commit -m \"fix: surface interactive question replies\""}`,
			want:     false,
		},
		{
			name:     "execute actrl emit mentioning AskKindBotQuestion",
			title:    `actrl task emit --body "... AskKindBotQuestion ..."`,
			kind:     "execute",
			rawInput: `{"command":"actrl task emit --body \"... AskKindBotQuestion ...\""}`,
			want:     false,
		},
		{
			name:     "execute git grep ask_question",
			title:    "git grep ask_question",
			kind:     "execute",
			rawInput: `{"command":"git grep ask_question"}`,
			want:     false,
		},
		{
			name:     "execute even with ask_user_question title",
			title:    "AskUserQuestion",
			kind:     "execute",
			rawInput: `{"command":"go test -run TestAgyAskQuestion ./..."}`,
			want:     false,
		},
		{
			name:     "edit file named question_handler.go",
			title:    "Edit question_handler.go",
			kind:     "edit",
			rawInput: `{"path":"internal/question_handler.go"}`,
			want:     false,
		},
		{
			name:     "read file named ask_question_test.go",
			title:    "Read ask_question_test.go",
			kind:     "read",
			rawInput: `{"file_path":"internal/ask_question_test.go"}`,
			want:     false,
		},
		{
			name:     "search delete move think fetch never misclassified",
			title:    "search for request_user_input",
			kind:     "search",
			rawInput: `{"query":"request_user_input"}`,
			want:     false,
		},
		{
			name:     "delete kind mentioning question",
			title:    "delete question.tmp",
			kind:     "delete",
			rawInput: `{"path":"question.tmp"}`,
			want:     false,
		},
		{
			name:     "move kind mentioning question",
			title:    "move question.go",
			kind:     "move",
			rawInput: `{"path":"question.go"}`,
			want:     false,
		},
		{
			name:     "think kind mentioning question",
			title:    "thinking about question",
			kind:     "think",
			rawInput: `{}`,
			want:     false,
		},
		{
			name:     "fetch kind mentioning question",
			title:    "fetch https://example.com/questions",
			kind:     "fetch",
			rawInput: `{"url":"https://example.com/questions"}`,
			want:     false,
		},
		{
			name:     "other kind with shell command rawInput",
			title:    "ask_question",
			kind:     "other",
			rawInput: `{"CommandLine":"git grep ask_question"}`,
			want:     false,
		},
		{
			name:     "empty kind with TargetFile rawInput",
			title:    "ask_question",
			kind:     "",
			rawInput: `{"TargetFile":"/repo/question_handler.go"}`,
			want:     false,
		},
		{
			name:     "empty kind with AbsolutePath rawInput and question field",
			title:    "Read file",
			kind:     "",
			rawInput: `{"AbsolutePath":"/repo/question_handler.go","question":"ignored"}`,
			want:     false,
		},
		{
			name:     "other kind with arbitrary description containing question",
			title:    "Run command about interactive question handling",
			kind:     "other",
			rawInput: `{}`,
			want:     false,
		},
		{
			name:     "other kind with empty questions array",
			title:    "metadata tool",
			kind:     "other",
			rawInput: `{"questions":[]}`,
			want:     false,
		},
		{
			name:     "genuine ask_user_question kind with question payload",
			title:    "Ask User Question",
			kind:     "ask_user_question",
			rawInput: `{"question":"Pick option?"}`,
			want:     true,
		},
		{
			name:     "genuine questions array with other kind",
			title:    "Clarification",
			kind:     "other",
			rawInput: `{"questions":[{"question":"Proceed with migration?"}]}`,
			want:     true,
		},
		{
			name:     "genuine exact title ask_question with empty kind",
			title:    "ask_question",
			kind:     "",
			rawInput: `{}`,
			want:     true,
		},
		{
			name:     "genuine exact title requestUserInput with other kind",
			title:    "requestUserInput",
			kind:     "other",
			rawInput: ``,
			want:     true,
		},
		{
			name:     "genuine kind question without rawInput",
			title:    "Clarify requirement",
			kind:     "question",
			rawInput: ``,
			want:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := clidesc.IsInteractiveQuestion("agy", tc.title, tc.kind, json.RawMessage(tc.rawInput))
			if got != tc.want {
				t.Fatalf("IsInteractiveQuestion(agy, %q, %q, %s) = %v, want %v", tc.title, tc.kind, tc.rawInput, got, tc.want)
			}
		})
	}
}

func TestACPDriverQuestionFalsePositiveAndRealQuestionHandling(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy"})
	var (
		cbMu        sync.Mutex
		approved    []string
		requested   []protocol.PendingInteraction
		requestedCh = make(chan protocol.PendingInteraction, 8)
	)
	drv.SetCallbacks(DriverCallbacks{
		OnAutoApproved: func(_ SessionKey, title, _ string) {
			cbMu.Lock()
			approved = append(approved, title)
			cbMu.Unlock()
		},
		OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
			cbMu.Lock()
			requested = append(requested, item)
			cbMu.Unlock()
			requestedCh <- item
		},
	})
	drv.mu.Lock()
	drv.sessions["s-ww"] = &acpSessionMeta{
		sessionID:        "s-ww",
		permissionMode:   "default",
		autoApproveTools: true,
	}
	drv.mu.Unlock()

	makeParams := func(sessionID, title, kind string, rawInput map[string]any) json.RawMessage {
		rawIn, _ := json.Marshal(rawInput)
		p, _ := json.Marshal(map[string]any{
			"sessionId": sessionID,
			"toolCall": map[string]any{
				"toolCallId": "tc-1",
				"title":      title,
				"kind":       kind,
				"rawInput":   json.RawMessage(rawIn),
			},
			"options": []map[string]any{
				{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
				{"optionId": "reject_once", "name": "Reject once", "kind": "reject_once"},
			},
		})
		return p
	}

	// 1. workspace-write auto-approves shell & file tools mentioning question / ask_question / AskKindBotQuestion.
	wwCases := []struct {
		title    string
		kind     string
		rawInput map[string]any
	}{
		{
			title:    `git commit -m "fix: handle interactive question and AskKindBotQuestion"`,
			kind:     "execute",
			rawInput: map[string]any{"command": `git commit -m "fix: handle interactive question and AskKindBotQuestion"`},
		},
		{
			title:    `actrl task emit --type code.review --body "Verify AskUserQuestion and request_user_input"`,
			kind:     "execute",
			rawInput: map[string]any{"command": `actrl task emit --type code.review --body "Verify AskUserQuestion and request_user_input"`},
		},
		{
			title:    "git grep ask_question",
			kind:     "execute",
			rawInput: map[string]any{"command": "git grep ask_question"},
		},
		{
			title:    "edit question_handler.go",
			kind:     "edit",
			rawInput: map[string]any{"path": "internal/question_handler.go"},
		},
	}
	for _, tc := range wwCases {
		res, err := drv.handleServerRequest(context.Background(), "session/request_permission", makeParams("s-ww", tc.title, tc.kind, tc.rawInput))
		if err != nil {
			t.Fatalf("workspace-write handleServerRequest(%q) err: %v", tc.title, err)
		}
		out := res.(map[string]any)["outcome"].(map[string]any)
		if out["optionId"] != "allow_once" {
			t.Fatalf("expected workspace-write auto-approve for %q, got %+v", tc.title, out)
		}
	}

	cbMu.Lock()
	if len(requested) != 0 {
		t.Fatalf("expected zero blocking interactions for non-question tool calls, got %+v", requested)
	}
	cbMu.Unlock()

	// 2. Genuine interactive questions MUST still block for user input even with autoApproveTools=true.
	realQuestions := []struct {
		name      string
		sessionID string
		title     string
		kind      string
		rawInput  map[string]any
	}{
		{
			name:      "questions array in workspace-write",
			sessionID: "s-ww",
			title:     "Clarification",
			kind:      "other",
			rawInput:  map[string]any{"questions": []map[string]any{{"question": "Which branch?"}}},
		},
		{
			name:      "exact title ask_question with empty kind in workspace-write",
			sessionID: "s-ww",
			title:     "ask_question",
			kind:      "",
			rawInput:  map[string]any{},
		},
		{
			name:      "ask_user_question kind in workspace-write",
			sessionID: "s-ww",
			title:     "Ask User Question",
			kind:      "ask_user_question",
			rawInput:  map[string]any{"question": "Confirm scope?"},
		},
	}
	for _, tc := range realQuestions {
		t.Run(tc.name, func(t *testing.T) {
			qCtx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = drv.handleServerRequest(qCtx, "session/request_permission", makeParams(tc.sessionID, tc.title, tc.kind, tc.rawInput))
			}()
			select {
			case item := <-requestedCh:
				cancel()
				<-done
				if item.Kind != "question" {
					t.Fatalf("expected PendingInteraction kind=question, got %+v", item)
				}
			case <-time.After(2 * time.Second):
				cancel()
				<-done
				t.Fatalf("timed out waiting for genuine interactive question %q to block", tc.name)
			}
		})
	}
}

func TestACPElicitationSchemaParsingAndEncoding(t *testing.T) {
	t.Run("single-select oneOf and enum/enumNames, multi-select, free-text, and non-nil options JSON", func(t *testing.T) {
		schema := &acpElicitationSchema{
			Type: "object",
			Properties: map[string]acpElicitProperty{
				"q1": {
					Type:        "string",
					Title:       "Storage",
					Description: "Choose storage backend",
					OneOf: []acpElicitEnumOption{
						{Const: "sqlite", Title: "SQLite", Description: "Local file"},
						{Const: "pg", Title: "Postgres"},
					},
				},
				"q2": {
					Type:      "string",
					Title:     "Pick environment?",
					Enum:      []string{"dev", "prod"},
					EnumNames: []string{"Development", "Production"},
				},
				"q3": {
					Type:        "array",
					Title:       "Features",
					Description: "Choose all that apply",
					Items: &acpElicitItemsSchema{
						Type:      "string",
						Enum:      []string{"tls", "metrics", "audit"},
						EnumNames: []string{"TLS", "Metrics"},
					},
				},
				"q10": {
					Type:        "string",
					Title:       "Extra context",
					Description: "Free-form notes",
				},
			},
		}

		parsed := parseACPElicitationForm("Answer questions", schema)
		if len(parsed.questions) != 4 {
			t.Fatalf("expected 4 questions, got %d: %+v", len(parsed.questions), parsed.questions)
		}
		// Natural numeric order without propertyOrdering: q1, q2, q3, q10 (NOT q1, q10, q2, q3).
		gotOrder := []string{parsed.questions[0].ID, parsed.questions[1].ID, parsed.questions[2].ID, parsed.questions[3].ID}
		wantOrder := []string{"q1", "q2", "q3", "q10"}
		for i := range wantOrder {
			if gotOrder[i] != wantOrder[i] {
				t.Fatalf("unexpected natural order: got %v want %v", gotOrder, wantOrder)
			}
		}

		// q1: single-select oneOf
		q1 := parsed.questions[0]
		if q1.Header != "Storage" || q1.Prompt != "Choose storage backend" || q1.MultiSelect || q1.AllowCustomText {
			t.Fatalf("unexpected q1: %+v", q1)
		}
		if len(q1.Options) != 2 || q1.Options[0].ID != "sqlite" || q1.Options[0].Label != "SQLite" || q1.Options[0].Description != "Local file" {
			t.Fatalf("unexpected q1 options: %+v", q1.Options)
		}

		// q2: single-select enum + enumNames
		q2 := parsed.questions[1]
		if q2.Header != "" || q2.Prompt != "Pick environment?" || len(q2.Options) != 2 || q2.Options[1].Label != "Production" {
			t.Fatalf("unexpected q2: %+v", q2)
		}

		// q3: multi-select array items enum + partial enumNames fallback
		q3 := parsed.questions[2]
		if !q3.MultiSelect || q3.AllowCustomText || len(q3.Options) != 3 || q3.Options[2].Label != "audit" {
			t.Fatalf("unexpected q3: %+v", q3)
		}

		// q10: free-text must serialize options as [] (never null) for InteractionCard
		q10 := parsed.questions[3]
		if !q10.AllowCustomText || q10.Options == nil || len(q10.Options) != 0 {
			t.Fatalf("unexpected q10: %+v", q10)
		}
		rawQ10, err := json.Marshal(q10)
		if err != nil || !strings.Contains(string(rawQ10), `"options":[]`) {
			t.Fatalf("expected non-null empty options JSON for free-text question, got %s (err=%v)", rawQ10, err)
		}

		// Encode partial accept response: omit empty q2 so enum validation never fails on "".
		res := encodeACPElicitationResponse(parsed, InteractionResponse{
			Answers: map[string][]string{
				"q1": {"sqlite"},
				"q3": {"tls", "audit", "tls"},
			},
			CustomTexts: map[string]string{
				"q10": "  keep it simple  ",
			},
		})
		if res["action"] != "accept" {
			t.Fatalf("expected accept action, got %+v", res)
		}
		content := res["content"].(map[string]any)
		if content["q1"] != "sqlite" {
			t.Fatalf("expected q1=sqlite, got %+v", content)
		}
		if _, hasQ2 := content["q2"]; hasQ2 {
			t.Fatalf("expected omitted optional enum key q2, got %+v", content)
		}
		q3Vals, ok := content["q3"].([]string)
		if !ok || len(q3Vals) != 2 || q3Vals[0] != "tls" || q3Vals[1] != "audit" {
			t.Fatalf("expected deduplicated q3 []string{tls, audit}, got %#v", content["q3"])
		}
		if content["q10"] != "keep it simple" {
			t.Fatalf("expected trimmed q10 text, got %#v", content["q10"])
		}

		// Explicit cancel and decline decisions.
		cancelRes := encodeACPElicitationResponse(parsed, InteractionResponse{Decision: "cancel"})
		if cancelRes["action"] != "cancel" || cancelRes["content"] != nil {
			t.Fatalf("expected clean cancel result, got %+v", cancelRes)
		}
		declineRes := encodeACPElicitationResponse(parsed, InteractionResponse{Decision: "decline"})
		if declineRes["action"] != "decline" || declineRes["content"] != nil {
			t.Fatalf("expected clean decline result, got %+v", declineRes)
		}
	})

	t.Run("paired select and write-in folding (single-select, multi-select, reversed order, and non-folding unrelated fields)", func(t *testing.T) {
		schema := &acpElicitationSchema{
			Type: "object",
			Properties: map[string]acpElicitProperty{
				// Deliberately reversed order without propertyOrdering (q0_other sorts before q0_select)
				"q0_other": {
					Type:  "string",
					Title: "Other choice",
				},
				"q0_select": {
					Type:        "string",
					Title:       "Framework",
					Description: "Which framework?",
					OneOf: []acpElicitEnumOption{
						{Const: "react", Title: "React"},
						{Const: "vue", Title: "Vue"},
					},
				},
				"q1_select": {
					Type:  "array",
					Title: "Targets",
					Items: &acpElicitItemsSchema{
						Type: "string",
						OneOf: []acpElicitEnumOption{
							{Const: "linux", Title: "Linux"},
							{Const: "darwin", Title: "macOS"},
						},
					},
				},
				"q1_write_in": {
					Type:  "string",
					Title: "Custom target",
				},
				// Unrelated free-text field must NOT be folded with any select field.
				"project_name": {
					Type:  "string",
					Title: "Project name",
				},
			},
		}

		parsed := parseACPElicitationForm("Configure project", schema)
		if len(parsed.questions) != 3 {
			t.Fatalf("expected 3 folded questions (project_name, q0_select, q1_select), got %d: %+v", len(parsed.questions), parsed.questions)
		}
		if parsed.questions[0].ID != "project_name" || !parsed.questions[0].AllowCustomText || len(parsed.questions[0].Options) != 0 {
			t.Fatalf("expected unrelated project_name preserved as standalone free-text, got %+v", parsed.questions[0])
		}
		if parsed.questions[1].ID != "q0_select" || !parsed.questions[1].AllowCustomText || parsed.questions[1].MultiSelect {
			t.Fatalf("expected q0_select folded with AllowCustomText=true, got %+v", parsed.questions[1])
		}
		if parsed.questions[2].ID != "q1_select" || !parsed.questions[2].AllowCustomText || !parsed.questions[2].MultiSelect {
			t.Fatalf("expected q1_select folded with MultiSelect=true AllowCustomText=true, got %+v", parsed.questions[2])
		}

		// 1. Custom write-in only for q0_select (omits q0_select so enum validation never fails),
		//    multi-select option only for q1_select (omits q1_write_in).
		res1 := encodeACPElicitationResponse(parsed, InteractionResponse{
			Answers: map[string][]string{
				"q1_select": {"linux", "darwin"},
			},
			CustomTexts: map[string]string{
				"q0_select":    "Svelte",
				"project_name": "actrls-demo",
			},
		})
		c1 := res1["content"].(map[string]any)
		if _, hasSel := c1["q0_select"]; hasSel {
			t.Fatalf("expected q0_select omitted when only custom text provided, got %+v", c1)
		}
		if c1["q0_other"] != "Svelte" {
			t.Fatalf("expected q0_other=Svelte, got %+v", c1)
		}
		if _, hasWI := c1["q1_write_in"]; hasWI {
			t.Fatalf("expected q1_write_in omitted when empty, got %+v", c1)
		}
		q1Vals := c1["q1_select"].([]string)
		if len(q1Vals) != 2 || q1Vals[0] != "linux" || q1Vals[1] != "darwin" {
			t.Fatalf("expected q1_select=[linux darwin], got %#v", c1["q1_select"])
		}
		if c1["project_name"] != "actrls-demo" {
			t.Fatalf("expected project_name=actrls-demo, got %+v", c1)
		}

		// 2. Both option and custom text provided on q0_select and q1_select.
		res2 := encodeACPElicitationResponse(parsed, InteractionResponse{
			Answers: map[string][]string{
				"q0_select": {"react"},
				"q1_select": {"linux"},
			},
			CustomTexts: map[string]string{
				"q0_select": "with Vite",
				"q1_select": "freebsd",
			},
		})
		c2 := res2["content"].(map[string]any)
		if c2["q0_select"] != "react" || c2["q0_other"] != "with Vite" || c2["q1_write_in"] != "freebsd" {
			t.Fatalf("expected both select and write-in keys populated, got %+v", c2)
		}
	})

	t.Run("propertyOrdering precedence, single-select generic other pair, and required sentinel option", func(t *testing.T) {
		schema := &acpElicitationSchema{
			Type: "object",
			Properties: map[string]acpElicitProperty{
				"alpha": {Type: "string", Title: "Alpha"},
				"zeta":  {Type: "boolean", Title: "Confirm"},
				"count": {Type: "integer", Title: "Retries"},
				"ratio": {Type: "number", Title: "Ratio"},
			},
			PropertyOrdering: []string{"zeta", "alpha"},
		}
		parsed := parseACPElicitationForm("Ordered form", schema)
		gotIDs := []string{parsed.questions[0].ID, parsed.questions[1].ID, parsed.questions[2].ID, parsed.questions[3].ID}
		wantIDs := []string{"zeta", "alpha", "count", "ratio"}
		for i := range wantIDs {
			if gotIDs[i] != wantIDs[i] {
				t.Fatalf("expected propertyOrdering then natural fallback %v, got %v", wantIDs, gotIDs)
			}
		}
		res := encodeACPElicitationResponse(parsed, InteractionResponse{
			Answers:     map[string][]string{"zeta": {"true"}},
			CustomTexts: map[string]string{"alpha": "ok", "count": "3", "ratio": "0.75"},
		})
		c := res["content"].(map[string]any)
		if c["zeta"] != true || c["alpha"] != "ok" || c["count"] != int64(3) || c["ratio"] != 0.75 {
			t.Fatalf("unexpected typed content encoding: %#v", c)
		}

		// Required select field with __other__ sentinel paired with generic "other" key.
		sentinelSchema := &acpElicitationSchema{
			Type: "object",
			Properties: map[string]acpElicitProperty{
				"choice": {
					Type:  "string",
					Title: "Pick one",
					OneOf: []acpElicitEnumOption{
						{Const: "a", Title: "A"},
						{Const: "__other__", Title: "Other"},
					},
				},
				"other": {Type: "string", Title: "Write in"},
			},
			Required: []string{"choice"},
		}
		sp := parseACPElicitationForm("Single choice", sentinelSchema)
		if len(sp.questions) != 1 || !sp.questions[0].AllowCustomText {
			t.Fatalf("expected generic other folded into single select, got %+v", sp.questions)
		}
		sRes := encodeACPElicitationResponse(sp, InteractionResponse{
			CustomTexts: map[string]string{"choice": "custom val"},
		})
		sc := sRes["content"].(map[string]any)
		if sc["choice"] != "__other__" || sc["other"] != "custom val" {
			t.Fatalf("expected required sentinel option + write-in populated, got %+v", sc)
		}
	})
}

func TestACPElicitationNeverAutoAnsweredAndGuards(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy"})
	defer drv.Shutdown(context.Background())

	var (
		cbMu        sync.Mutex
		autoCount   int
		requestedCh = make(chan protocol.PendingInteraction, 16)
		resolvedCh  = make(chan string, 16)
	)
	drv.SetCallbacks(DriverCallbacks{
		OnAutoApproved: func(_ SessionKey, _, _ string) {
			cbMu.Lock()
			autoCount++
			cbMu.Unlock()
		},
		OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
			requestedCh <- item
		},
		OnInteractionResolved: func(_ SessionKey, interactionID string) {
			resolvedCh <- interactionID
		},
	})

	drv.mu.Lock()
	drv.sessions["s-full"] = &acpSessionMeta{
		sessionID:      "s-full",
		permissionMode: "full-access",
		allowFull:      true,
		activeTurn:     true,
		turnID:         "t-full",
	}
	drv.sessions["s-auto"] = &acpSessionMeta{
		sessionID:        "s-auto",
		permissionMode:   "default",
		autoApproveTools: true,
		toolApprovalMode: ToolApprovalAll,
		activeTurn:       true,
		turnID:           "t-auto",
	}
	drv.sessions["s-def"] = &acpSessionMeta{
		sessionID:      "s-def",
		permissionMode: "default",
		activeTurn:     true,
		turnID:         "t-def",
	}
	drv.sessions["s-cancel"] = &acpSessionMeta{
		sessionID:       "s-cancel",
		activeTurn:      true,
		turnID:          "t-1",
		cancelledTurnID: "t-1",
	}
	drv.sessions["s-idle"] = &acpSessionMeta{
		sessionID:  "s-idle",
		activeTurn: false,
		turnID:     "t-0",
	}
	drv.mu.Unlock()

	makeElicitParams := func(sid, mode string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{
			"sessionId": sid,
			"mode":      mode,
			"message":   "Which path should we take?",
			"requestedSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"choice": map[string]any{
						"type":  "string",
						"title": "Approach",
						"oneOf": []map[string]any{
							{"const": "fast", "title": "Fast"},
							{"const": "safe", "title": "Safe"},
						},
					},
				},
			},
		})
		return raw
	}

	// 1. Non-form mode ("url") is rejected cleanly with decline without blocking or emitting interaction.
	urlRes, urlErr := drv.handleServerRequest(context.Background(), "elicitation/create", makeElicitParams("s-full", "url"))
	if urlErr != nil {
		t.Fatalf("url elicitation returned unexpected error: %v", urlErr)
	}
	if urlRes.(map[string]any)["action"] != "decline" {
		t.Fatalf("expected action=decline for url mode, got %+v", urlRes)
	}

	// 2. Cancelled, idle, and missing sessions return action=cancel immediately without blocking.
	for _, sid := range []string{"s-cancel", "s-idle", "s-missing"} {
		res, err := drv.handleServerRequest(context.Background(), "elicitation/create", makeElicitParams(sid, "form"))
		if err != nil {
			t.Fatalf("elicitation(%s) unexpected error: %v", sid, err)
		}
		if res.(map[string]any)["action"] != "cancel" {
			t.Fatalf("expected action=cancel for %s, got %+v", sid, res)
		}
	}

	// 3. Never auto-answered under full-access, autoApproveTools, or default;
	//    test CancelTurn, CloseSession, and context cancellation each returning cancel + resolving interaction.
	cases := []struct {
		name      string
		sessionID string
		cancelFn  func(ctxCancel context.CancelFunc)
	}{
		{
			name:      "full-access cancelled via context cancel",
			sessionID: "s-full",
			cancelFn:  func(ctxCancel context.CancelFunc) { ctxCancel() },
		},
		{
			name:      "autoApproveTools cancelled via CancelTurn",
			sessionID: "s-auto",
			cancelFn:  func(_ context.CancelFunc) { _ = drv.CancelTurn(context.Background(), "s-auto") },
		},
		{
			name:      "default cancelled via CloseSession",
			sessionID: "s-def",
			cancelFn:  func(_ context.CancelFunc) { _ = drv.CloseSession(context.Background(), "s-def") },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reqCtx, reqCancel := context.WithCancel(context.Background())
			defer reqCancel()
			resCh := make(chan any, 1)
			errCh := make(chan error, 1)
			go func() {
				r, err := drv.handleServerRequest(reqCtx, "elicitation/create", makeElicitParams(tc.sessionID, "form"))
				errCh <- err
				resCh <- r
			}()

			var pending protocol.PendingInteraction
			select {
			case pending = <-requestedCh:
			case <-time.After(2 * time.Second):
				t.Fatalf("expected elicitation/create to block for Owner input in %s", tc.name)
			}
			if pending.Kind != "question" || !strings.HasPrefix(pending.InteractionID, "int-") {
				t.Fatalf("unexpected pending elicitation interaction: %+v", pending)
			}
			drv.mu.Lock()
			pr := drv.pending[pending.InteractionID]
			drv.mu.Unlock()
			if pr == nil || pr.kind != acpPendingElicitation || pr.elicit == nil {
				t.Fatalf("expected elicitation metadata recorded on pending request, got %+v", pr)
			}

			tc.cancelFn(reqCancel)

			select {
			case err := <-errCh:
				if err != nil {
					t.Fatalf("unexpected error on cancel: %v", err)
				}
				res := <-resCh
				if res.(map[string]any)["action"] != "cancel" {
					t.Fatalf("expected action=cancel after %s, got %+v", tc.name, res)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for elicitation handler to return after %s", tc.name)
			}

			select {
			case resolvedID := <-resolvedCh:
				if resolvedID != pending.InteractionID {
					t.Fatalf("expected resolved interaction %q, got %q", pending.InteractionID, resolvedID)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("expected OnInteractionResolved after %s", tc.name)
			}

			drv.mu.Lock()
			_, stillPending := drv.pending[pending.InteractionID]
			drv.mu.Unlock()
			if stillPending {
				t.Fatalf("expected pending interaction %q cleaned up", pending.InteractionID)
			}
		})
	}

	cbMu.Lock()
	if autoCount != 0 {
		t.Fatalf("elicitation/create must never invoke OnAutoApproved, got %d", autoCount)
	}
	cbMu.Unlock()
}

func TestACPDriverElicitationEndToEndWithFakeServer(t *testing.T) {
	initLog := filepath.Join(t.TempDir(), "acp-init.jsonl")
	drv := NewACPDriver(ACPDriverOptions{
		AgentType:     "agy",
		DefaultBinary: os.Args[0],
		ACPArgs:       []string{"-test.run=^TestHelperACPServer$"},
		ExtraEnv:      []string{"GO_WANT_ACP_HELPER=1", "ACP_FLAVOR=agy", "ACP_INIT_LOG=" + initLog},
	})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var deltas []string
	reqCh := make(chan protocol.PendingInteraction, 4)
	doneCh := make(chan error, 4)

	drv.SetCallbacks(DriverCallbacks{
		OnContentDelta: func(_ SessionKey, _, _ string, delta string) {
			mu.Lock()
			deltas = append(deltas, delta)
			mu.Unlock()
		},
		OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
			reqCh <- item
		},
		OnTurnFinished: func(_ SessionKey, outcome protocol.TurnOutcome) {
			if outcome.Error != "" {
				doneCh <- errors.New(outcome.Error)
			} else {
				doneCh <- nil
			}
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	full := "full-access"
	policy := config.CLIPolicy{AllowFullAccess: true}

	snap, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		ProjectPath: "/tmp",
		CreateNew:   true,
		Patch:       ConfigPatch{PermissionMode: &full},
		Policy:      policy,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	// 1. Verify initialize advertised clientCapabilities.elicitation.form (and NOT url).
	rawInit, err := os.ReadFile(initLog)
	if err != nil {
		t.Fatalf("read init log: %v", err)
	}
	var initPayload map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(rawInit))), &initPayload); err != nil {
		t.Fatalf("unmarshal init params: %v (%s)", err, rawInit)
	}
	clientCaps, _ := initPayload["clientCapabilities"].(map[string]any)
	elicitCaps, _ := clientCaps["elicitation"].(map[string]any)
	if elicitCaps == nil {
		t.Fatalf("expected clientCapabilities.elicitation in initialize, got %+v", initPayload)
	}
	if _, hasForm := elicitCaps["form"]; !hasForm {
		t.Fatalf("expected clientCapabilities.elicitation.form advertised, got %+v", elicitCaps)
	}
	if _, hasURL := elicitCaps["url"]; hasURL {
		t.Fatalf("must NOT advertise clientCapabilities.elicitation.url, got %+v", elicitCaps)
	}

	// 2. Even in full-access, elicitation/create (form) prompts Owner and folds paired select+write-in fields.
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "please need_elicitation"}, nil, policy); err != nil {
		t.Fatalf("SendPrompt need_elicitation: %v", err)
	}

	var pending protocol.PendingInteraction
	select {
	case pending = <-reqCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for ACP elicitation PendingInteraction")
	}
	if pending.Kind != "question" || !strings.HasPrefix(pending.InteractionID, "int-") {
		t.Fatalf("unexpected pending interaction: %+v", pending)
	}
	if pending.Title != "Please clarify your preferences" {
		t.Fatalf("unexpected title: %q", pending.Title)
	}
	if len(pending.Questions) != 3 {
		t.Fatalf("expected 3 folded questions (q0_select, q1_select, q2_notes), got %d: %+v", len(pending.Questions), pending.Questions)
	}
	if pending.Questions[0].ID != "q0_select" || !pending.Questions[0].AllowCustomText || pending.Questions[0].MultiSelect {
		t.Fatalf("unexpected q0: %+v", pending.Questions[0])
	}
	if pending.Questions[1].ID != "q1_select" || !pending.Questions[1].AllowCustomText || !pending.Questions[1].MultiSelect {
		t.Fatalf("unexpected q1: %+v", pending.Questions[1])
	}
	if pending.Questions[2].ID != "q2_notes" || !pending.Questions[2].AllowCustomText || len(pending.Questions[2].Options) != 0 {
		t.Fatalf("unexpected q2: %+v", pending.Questions[2])
	}

	// Submit custom text for q0 (leaving select empty), multi-select options for q1, and free-text for q2.
	if err := drv.RespondInteraction(ctx, snap.SessionID, InteractionResponse{
		InteractionID: pending.InteractionID,
		Answers: map[string][]string{
			"q1_select": {"auth", "metrics"},
		},
		CustomTexts: map[string]string{
			"q0_select": "DuckDB",
			"q2_notes":  "ship fast",
		},
	}); err != nil {
		t.Fatalf("RespondInteraction: %v", err)
	}

	select {
	case turnErr := <-doneCh:
		if turnErr != nil {
			t.Fatalf("elicitation turn failed: %v", turnErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for elicitation turn finish")
	}

	mu.Lock()
	joined := strings.Join(deltas, "")
	deltas = nil
	mu.Unlock()
	if !strings.HasPrefix(joined, "elicit=") {
		t.Fatalf("expected echoed elicitation result, got %q", joined)
	}
	var echoed struct {
		Action  string         `json:"action"`
		Content map[string]any `json:"content"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(joined, "elicit=")), &echoed); err != nil {
		t.Fatalf("unmarshal echoed elicitation result: %v (%q)", err, joined)
	}
	if echoed.Action != "accept" {
		t.Fatalf("expected action=accept, got %+v", echoed)
	}
	if _, hasQ0Sel := echoed.Content["q0_select"]; hasQ0Sel {
		t.Fatalf("expected empty optional q0_select omitted, got %+v", echoed.Content)
	}
	if echoed.Content["q0_write_in"] != "DuckDB" || echoed.Content["q2_notes"] != "ship fast" {
		t.Fatalf("unexpected content fields: %+v", echoed.Content)
	}
	if _, hasQ1WI := echoed.Content["q1_write_in"]; hasQ1WI {
		t.Fatalf("expected empty optional q1_write_in omitted, got %+v", echoed.Content)
	}
	q1Any, _ := echoed.Content["q1_select"].([]any)
	if len(q1Any) != 2 || q1Any[0] != "auth" || q1Any[1] != "metrics" {
		t.Fatalf("expected q1_select=[auth metrics], got %#v", echoed.Content["q1_select"])
	}

	// 3. Non-form ("url") elicitation is immediately declined without prompting.
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "please need_elicitation_url"}, nil, policy); err != nil {
		t.Fatalf("SendPrompt need_elicitation_url: %v", err)
	}
	select {
	case unexpected := <-reqCh:
		t.Fatalf("expected url elicitation rejected without PendingInteraction, got %+v", unexpected)
	case turnErr := <-doneCh:
		if turnErr != nil {
			t.Fatalf("url elicitation turn failed: %v", turnErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for url elicitation turn finish")
	}
	mu.Lock()
	joinedURL := strings.Join(deltas, "")
	mu.Unlock()
	if !strings.Contains(joinedURL, `"action":"decline"`) {
		t.Fatalf("expected action=decline echoed for url elicitation, got %q", joinedURL)
	}
}

func TestACPPermissionDecisionsAndOptionScopes(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy"})
	var mu sync.Mutex
	var decisions []PermissionDecision
	var interactions []protocol.PendingInteraction
	drv.SetCallbacks(DriverCallbacks{
		OnPermissionDecision: func(_ SessionKey, dec PermissionDecision) {
			mu.Lock()
			decisions = append(decisions, dec)
			mu.Unlock()
		},
		OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
			mu.Lock()
			interactions = append(interactions, item)
			mu.Unlock()
		},
	})
	drv.mu.Lock()
	drv.sessions["s-auto"] = &acpSessionMeta{sessionID: "s-auto", autoApproveTools: true, activeTurn: true, turnID: "t1"}
	drv.sessions["s-ask"] = &acpSessionMeta{sessionID: "s-ask", permissionMode: "default", activeTurn: true, turnID: "t2"}
	drv.sessions["s-cancel"] = &acpSessionMeta{sessionID: "s-cancel", activeTurn: true, turnID: "t3", cancelledTurnID: "t3"}
	drv.mu.Unlock()

	makeReq := func(sid, title, kind string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{
			"sessionId": sid,
			"toolCall": map[string]any{
				"toolCallId": "tc-1",
				"title":      title,
				"kind":       kind,
				"rawInput":   map[string]any{"command": "echo hi"},
			},
			"options": []map[string]any{
				{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
				{"optionId": "allow_always", "name": "Allow always", "kind": "allow_always"},
				{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
			},
		})
		return raw
	}

	// 1. auto_approved
	if _, err := drv.handleServerRequest(context.Background(), "session/request_permission", makeReq("s-auto", "Run echo", "execute")); err != nil {
		t.Fatalf("auto_approved err: %v", err)
	}
	// 2. cancelled (already-cancelled turn)
	if _, err := drv.handleServerRequest(context.Background(), "session/request_permission", makeReq("s-cancel", "Cancelled tool", "execute")); err != nil {
		t.Fatalf("cancelled err: %v", err)
	}
	// 3. escalated -> then cancelled via ctx cancel, verifying InteractionOption.Scope
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = drv.handleServerRequest(ctx, "session/request_permission", makeReq("s-ask", "Edit file", "edit"))
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(interactions)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(interactions) != 1 {
		t.Fatalf("expected 1 escalated interaction, got %d", len(interactions))
	}
	opts := interactions[0].Options
	if len(opts) != 3 || opts[0].Scope != "once" || opts[1].Scope != "session" || opts[2].Scope != "reject" {
		t.Fatalf("expected InteractionOption.Scope once/session/reject, got %+v", opts)
	}
	var sawAuto, sawTurnCancel, sawEscalated, sawCtxCancel bool
	for _, d := range decisions {
		switch {
		case d.Verdict == "auto_approved" && d.OptionID == "allow_once" && d.ToolTitle == "Run echo":
			sawAuto = true
		case d.Verdict == "cancelled" && d.Reason == "turn_cancelled":
			sawTurnCancel = true
		case d.Verdict == "escalated" && d.ToolTitle == "Edit file":
			sawEscalated = true
		case d.Verdict == "cancelled" && d.Reason == "context_cancelled":
			sawCtxCancel = true
		}
	}
	if !sawAuto || !sawTurnCancel || !sawEscalated || !sawCtxCancel {
		t.Fatalf("missing expected permission decisions; got %+v", decisions)
	}
}

func TestConfigPatchInternalFieldsWireDeserializationBlocked(t *testing.T) {
	raw := []byte(`{"permission_mode":"default","auto_approve_tools":true,"AutoApproveTools":true,"tool_approval_mode":"all","ToolApprovalMode":"all","use_bot_broker":true,"UseBotBroker":true}`)
	var patch ConfigPatch
	if err := json.Unmarshal(raw, &patch); err != nil {
		t.Fatalf("json.Unmarshal ConfigPatch: %v", err)
	}
	if patch.AutoApproveTools || patch.ToolApprovalMode != "" || patch.UseBotBroker {
		t.Fatalf("internal ConfigPatch fields must never deserialize from wire JSON, got %+v", patch)
	}
	if patch.EffectiveToolApprovalMode() != ToolApprovalNone {
		t.Fatalf("expected EffectiveToolApprovalMode=%q, got %q", ToolApprovalNone, patch.EffectiveToolApprovalMode())
	}
}

func TestACPKimiToolCallContentFallbackAndFailClosed(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "kimi-code", DefaultBinary: "kimi"})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var requested []protocol.PendingInteraction
	var decisions []PermissionDecision
	drv.SetCallbacks(DriverCallbacks{
		OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
			mu.Lock()
			requested = append(requested, item)
			mu.Unlock()
		},
		OnPermissionDecision: func(_ SessionKey, dec PermissionDecision) {
			mu.Lock()
			decisions = append(decisions, dec)
			mu.Unlock()
		},
	})

	drv.mu.Lock()
	drv.sessions["kimi-s1"] = &acpSessionMeta{
		sessionID:      "kimi-s1",
		projectPath:    "/tmp/sanitized-repo",
		permissionMode: "default",
		activeTurn:     true,
		turnID:         "turn-1",
	}
	drv.mu.Unlock()

	// 1. Kimi-style Bash permission request: rawInput is empty {}, command lives in toolCall.content.
	bashReq := json.RawMessage(`{
		"sessionId": "kimi-s1",
		"toolCall": {
			"toolCallId": "tc-bash-1",
			"title": "Run shell command",
			"kind": "execute",
			"rawInput": {},
			"content": [
				{"type": "content", "content": {"type": "text", "text": "go test -race ./internal/agent/runtime/...\u0000"}}
			],
			"locations": [{"path": "internal/agent/runtime/acp.go", "line": 42}]
		},
		"options": [
			{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
			{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"}
		]
	}`)
	reqCtx, cancel := context.WithCancel(withServerRequestID(context.Background(), json.RawMessage(`101`)))
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = drv.handleServerRequest(reqCtx, "session/request_permission", bashReq)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(requested)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	// 2. Diff block in toolCall.content with absent rawInput and unstructured text trying to mimic an interactive question.
	diffReq := json.RawMessage(`{
		"sessionId": "kimi-s1",
		"toolCall": {
			"toolCallId": "tc-diff-2",
			"title": "Edit config",
			"kind": "edit",
			"content": [
				{"type": "diff", "path": "cmd/app/main.go", "oldText": "ask_user_question: approve?", "newText": "fmt.Println(\"ok\")"}
			]
		},
		"options": [
			{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
			{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"}
		]
	}`)
	reqCtx2, cancel2 := context.WithCancel(withServerRequestID(context.Background(), json.RawMessage(`102`)))
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		_, _ = drv.handleServerRequest(reqCtx2, "session/request_permission", diffReq)
	}()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(requested)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel2()
	<-done2

	mu.Lock()
	defer mu.Unlock()
	if len(requested) != 2 {
		t.Fatalf("expected 2 escalated interactions, got %d", len(requested))
	}
	first := requested[0]
	if first.Kind != "approval" {
		t.Fatalf("expected kind=approval, got %q", first.Kind)
	}
	if !strings.Contains(first.Summary, "go test -race ./internal/agent/runtime/...") || strings.Contains(first.Summary, "\x00") {
		t.Fatalf("expected clean bash command in Summary, got %q", first.Summary)
	}
	if !strings.Contains(first.Detail, "internal/agent/runtime/acp.go:42") {
		t.Fatalf("expected location in Detail, got %q", first.Detail)
	}
	second := requested[1]
	if second.Kind != "approval" {
		t.Fatalf("unstructured content must not reclassify approval as question; got kind=%q", second.Kind)
	}
	if !strings.Contains(second.Summary, "diff cmd/app/main.go") || !strings.Contains(second.Detail, `+ fmt.Println("ok")`) {
		t.Fatalf("expected diff preview in Summary/Detail, got summary=%q detail=%q", second.Summary, second.Detail)
	}
	// Verify fail-closed escalation occurred for both in default mode.
	escalatedCount := 0
	for _, d := range decisions {
		if d.Verdict == "escalated" && d.Reason == "user_approval_required" {
			escalatedCount++
		}
	}
	if escalatedCount != 2 {
		t.Fatalf("expected 2 fail-closed user_approval_required escalations, got %d (%+v)", escalatedCount, decisions)
	}
}

func TestACPToolCallEmitsSegmentBoundaryBeforeActivity(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var events []string
	drv.SetCallbacks(DriverCallbacks{
		OnSegmentBoundary: func(_ SessionKey, turnID, segmentID, reason string) {
			mu.Lock()
			events = append(events, fmt.Sprintf("boundary:%s:%s:%s", turnID, segmentID, reason))
			mu.Unlock()
		},
		OnActivity: func(_ SessionKey, act protocol.LiveActivity) {
			mu.Lock()
			events = append(events, fmt.Sprintf("activity:%s:%s", act.Phase, act.Label))
			mu.Unlock()
		},
	})

	drv.mu.Lock()
	drv.sessions["s-seg"] = &acpSessionMeta{sessionID: "s-seg", activeTurn: true, turnID: "turn-9"}
	drv.mu.Unlock()

	// 1. tool_call emits boundary before activity.
	drv.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "s-seg",
		"update": {"sessionUpdate": "tool_call", "toolCallId": "tc-1", "title": "Read file"}
	}`))
	// 2. tool_call_update for the SAME toolCallId emits activity only (no duplicate boundary).
	drv.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "s-seg",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-1", "title": "Read file (done)"}
	}`))
	// 3. tool_call_update switching to a NEW toolCallId emits boundary before activity.
	drv.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "s-seg",
		"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-2", "title": "Run tests"}
	}`))

	mu.Lock()
	got := append([]string(nil), events...)
	mu.Unlock()

	want := []string{
		"boundary:turn-9::tool_call",
		"activity:tool:Read file",
		"activity:tool:Read file (done)",
		"boundary:turn-9::tool_call",
		"activity:tool:Run tests",
	}
	if len(got) != len(want) {
		t.Fatalf("events=%v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events[%d]=%q, want %q (all=%v)", i, got[i], want[i], got)
		}
	}
}

func TestACPProjectScopedCommandsIsolation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	drv := NewACPDriver(ACPDriverOptions{
		AgentType:      "agy",
		DefaultBinary:  exe,
		ACPArgs:        []string{"-test.run=TestHelperACPServer"},
		ExtraEnv:       []string{"GO_WANT_ACP_HELPER=1", "ACP_FLAVOR=agy"},
		InitTimeout:    5 * time.Second,
		RequestTimeout: 5 * time.Second,
	})
	defer drv.Shutdown(context.Background())

	ctx := context.Background()
	policy := config.CLIPolicy{DefaultPermission: "default", AllowFullAccess: true}

	projA := filepath.Join(t.TempDir(), "project-a")
	projB := filepath.Join(t.TempDir(), "project-b")
	if err := os.MkdirAll(projA, 0o755); err != nil {
		t.Fatalf("mkdir projA: %v", err)
	}
	if err := os.MkdirAll(projB, 0o755); err != nil {
		t.Fatalf("mkdir projB: %v", err)
	}

	snapA, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		SessionID:   "sess-proj-a",
		ProjectPath: projA,
		Policy:      policy,
	})
	if err != nil {
		t.Fatalf("OpenSession projA: %v", err)
	}

	// Deliver project-A specific commands.
	drv.handleNotification("session/update", json.RawMessage(fmt.Sprintf(`{
		"sessionId": %q,
		"update": {
			"sessionUpdate": "available_commands_update",
			"availableCommands": [
				{"name": "proj-a-skill", "description": "Only for project A"}
			]
		}
	}`, snapA.SessionID)))

	// Opening another session in Project A inherits Project A's cached commands.
	snapA2, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		SessionID:   "sess-proj-a-2",
		ProjectPath: projA,
		Policy:      policy,
	})
	if err != nil {
		t.Fatalf("OpenSession projA2: %v", err)
	}
	if len(snapA2.Commands) != 1 || snapA2.Commands[0].Name != "proj-a-skill" {
		t.Fatalf("expected second session in project A to receive proj-a-skill, got %+v", snapA2.Commands)
	}

	// Opening a new session in Project B must NOT inherit Project A's commands.
	snapB, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		SessionID:   "sess-proj-b",
		ProjectPath: projB,
		Policy:      policy,
	})
	if err != nil {
		t.Fatalf("OpenSession projB: %v", err)
	}
	if len(snapB.Commands) != 0 {
		t.Fatalf("project A commands leaked into project B OpenSession: %+v", snapB.Commands)
	}

	// Forking into Project B must NOT inherit Project A's commands.
	forkID, err := drv.ForkSession(ctx, snapB.SessionID, projB, "", -1, policy)
	if err != nil {
		t.Fatalf("ForkSession projB: %v", err)
	}
	drv.mu.Lock()
	forkMeta := drv.sessions[forkID]
	drv.mu.Unlock()
	if forkMeta == nil || len(forkMeta.commands) != 0 {
		t.Fatalf("project A commands leaked into project B ForkSession: %+v", forkMeta)
	}

	// ListCatalog for Project A returns Project A's commands; for Project B returns none.
	catA, err := drv.ListCatalog(ctx, policy, projA)
	if err != nil {
		t.Fatalf("ListCatalog projA: %v", err)
	}
	if len(catA.Commands) != 1 || catA.Commands[0].Name != "proj-a-skill" {
		t.Fatalf("expected projA catalog commands, got %+v", catA.Commands)
	}
	catB, err := drv.ListCatalog(ctx, policy, projB)
	if err != nil {
		t.Fatalf("ListCatalog projB: %v", err)
	}
	if len(catB.Commands) != 0 {
		t.Fatalf("project A commands leaked into project B ListCatalog: %+v", catB.Commands)
	}
}

func TestACPDeterministicInteractionIDAndUnansweredResolution(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var requestedIDs []string
	var resolvedIDs []string
	drv.SetCallbacks(DriverCallbacks{
		OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
			mu.Lock()
			requestedIDs = append(requestedIDs, item.InteractionID)
			mu.Unlock()
		},
		OnInteractionResolved: func(_ SessionKey, interactionID string) {
			mu.Lock()
			resolvedIDs = append(resolvedIDs, interactionID)
			mu.Unlock()
		},
	})

	drv.mu.Lock()
	drv.sessions["s-det"] = &acpSessionMeta{sessionID: "s-det", permissionMode: "default", activeTurn: true, turnID: "t1"}
	drv.mu.Unlock()

	permParams := json.RawMessage(`{
		"sessionId": "s-det",
		"toolCall": {"toolCallId": "tc-1", "title": "Edit file", "kind": "edit"},
		"options": [{"optionId": "allow_once", "name": "Allow", "kind": "allow_once"}]
	}`)

	runCancelledPerm := func(rawID json.RawMessage) {
		ctx, cancel := context.WithCancel(withServerRequestID(context.Background(), rawID))
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = drv.handleServerRequest(ctx, "session/request_permission", permParams)
		}()
		wantCount := 0
		mu.Lock()
		wantCount = len(requestedIDs) + 1
		mu.Unlock()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(requestedIDs)
			mu.Unlock()
			if n >= wantCount {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		<-done
	}

	runCancelledPerm(json.RawMessage(`42`))
	runCancelledPerm(json.RawMessage(`42.0`))

	mu.Lock()
	defer mu.Unlock()
	expectedID := DeterministicInteractionID("agy", "s-det", json.RawMessage(`42`))
	if len(requestedIDs) != 2 || requestedIDs[0] != expectedID || requestedIDs[1] != expectedID {
		t.Fatalf("expected deterministic interaction ID %q for both calls, got %+v", expectedID, requestedIDs)
	}
	if len(resolvedIDs) != 2 || resolvedIDs[0] != expectedID || resolvedIDs[1] != expectedID {
		t.Fatalf("expected OnInteractionResolved emitted on unanswered cancellation, got %+v", resolvedIDs)
	}
}

func TestACPCatalogTTLAndForkUnownedEviction(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	drv := NewACPDriver(ACPDriverOptions{
		AgentType:      "agy",
		DefaultBinary:  exe,
		ACPArgs:        []string{"-test.run=TestHelperACPServer"},
		ExtraEnv:       []string{"GO_WANT_ACP_HELPER=1", "ACP_FLAVOR=agy"},
		InitTimeout:    5 * time.Second,
		RequestTimeout: 5 * time.Second,
	})
	defer drv.Shutdown(context.Background())

	policy := config.CLIPolicy{DefaultPermission: "default", AllowFullAccess: true}
	ctx := context.Background()

	// 1. ForkSession marks the unowned fork entry evictable by EvictIdleProcess.
	forkID, err := drv.ForkSession(ctx, "acp-sess-1", "/tmp/proj", "", -1, policy)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	drv.mu.Lock()
	forkMeta := drv.sessions[forkID]
	if forkMeta == nil || !forkMeta.forkUnowned {
		drv.mu.Unlock()
		t.Fatalf("expected forkMeta present with forkUnowned=true, got %+v", forkMeta)
	}
	forkMeta.forkedAt = time.Now().Add(-2 * time.Minute)
	drv.mu.Unlock()

	drv.EvictIdleProcess(ctx, time.Minute)

	drv.mu.Lock()
	_, stillPresent := drv.sessions[forkID]
	drv.mu.Unlock()
	if stillPresent {
		t.Fatalf("expected unowned fork session %q to be evicted after idleTTL", forkID)
	}

	// 2. Catalog TTL: fresh catalog is served from cache; expired catalog triggers refresh.
	drv.mu.Lock()
	drv.catalog = &protocol.CLICatalog{
		AgentType:       "agy",
		NativeSupported: true,
		Models:          []protocol.ModelOption{{ID: "old-model", Name: "Old Model"}},
	}
	drv.catalogFetchedAt = time.Now()
	drv.mu.Unlock()

	freshCat, err := drv.ListCatalog(ctx, policy, "/tmp/proj")
	if err != nil {
		t.Fatalf("ListCatalog fresh: %v", err)
	}
	if len(freshCat.Models) != 1 || freshCat.Models[0].ID != "old-model" {
		t.Fatalf("expected fresh cached catalog, got %+v", freshCat.Models)
	}

	// Expire catalog beyond acpCatalogTTL and verify ListCatalog refreshes from live server.
	drv.mu.Lock()
	drv.catalogFetchedAt = time.Now().Add(-(acpCatalogTTL + time.Minute))
	drv.mu.Unlock()

	refreshedCat, err := drv.ListCatalog(ctx, policy, "/tmp/proj")
	if err != nil {
		t.Fatalf("ListCatalog refreshed: %v", err)
	}
	if len(refreshedCat.Models) == 0 || refreshedCat.Models[0].ID == "old-model" {
		t.Fatalf("expected expired catalog to refresh from ACP server, got %+v", refreshedCat.Models)
	}
}

func TestACPListCatalogTTLRefreshNeverClosesActiveSession(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	policy := config.CLIPolicy{DefaultPermission: "default", AllowFullAccess: true}

	t.Run("all_listed_sessions_active_skips_close_and_preserves_commands", func(t *testing.T) {
		closeLog := filepath.Join(t.TempDir(), "close.log")
		projDir := t.TempDir()
		drv := NewACPDriver(ACPDriverOptions{
			AgentType:      "kimi-code",
			DefaultBinary:  exe,
			ACPArgs:        []string{"-test.run=^TestHelperACPServer$"},
			ExtraEnv:       []string{"GO_WANT_ACP_HELPER=1", "ACP_FLAVOR=kimi", "ACP_CLOSE_LOG=" + closeLog},
			InitTimeout:    5 * time.Second,
			RequestTimeout: 5 * time.Second,
		})
		defer drv.Shutdown(context.Background())

		snap, err := drv.OpenSession(ctx, OpenSessionRequest{
			AgentType:   "kimi-code",
			SessionID:   "existing-1",
			ProjectPath: projDir,
			Policy:      policy,
		})
		if err != nil {
			t.Fatalf("OpenSession: %v", err)
		}
		drv.handleNotification("session/update", json.RawMessage(fmt.Sprintf(`{
			"sessionId": %q,
			"update": {
				"sessionUpdate": "available_commands_update",
				"availableCommands": [{"name": "live-cmd", "description": "Active session command"}]
			}
		}`, snap.SessionID)))

		// Expire catalog so ListCatalog enters the refresh path (non-agy bypasses probeAgyModelsCLI).
		drv.mu.Lock()
		drv.catalog = &protocol.CLICatalog{
			AgentType:       "kimi-code",
			NativeSupported: true,
			Models:          []protocol.ModelOption{{ID: "stale-model", Name: "Stale"}},
		}
		drv.catalogFetchedAt = time.Now().Add(-(acpCatalogTTL + time.Minute))
		drv.mu.Unlock()

		cat, err := drv.ListCatalog(ctx, policy, projDir)
		if err != nil {
			t.Fatalf("ListCatalog: %v", err)
		}
		if len(cat.Models) == 0 || cat.Models[0].ID == "stale-model" {
			t.Fatalf("expected fallback to open session models, got %+v", cat.Models)
		}
		if len(cat.Commands) != 1 || cat.Commands[0].Name != "live-cmd" {
			t.Fatalf("expected project commands preserved, got %+v", cat.Commands)
		}

		// Verify session/close was NEVER called for active session existing-1.
		if raw, err := os.ReadFile(closeLog); err == nil && strings.TrimSpace(string(raw)) != "" {
			t.Fatalf("expected no session/close calls for active session, got %q", string(raw))
		}
		drv.mu.Lock()
		cmds := drv.sessionCommands["existing-1"]
		drv.mu.Unlock()
		if len(cmds) != 1 || cmds[0].Name != "live-cmd" {
			t.Fatalf("expected sessionCommands[existing-1] preserved, got %+v", cmds)
		}

		// When open session has no AvailableModels, fall back to staleCatalog without closing active session.
		drv.mu.Lock()
		drv.sessions["existing-1"].config.AvailableModels = nil
		drv.catalog = &protocol.CLICatalog{
			AgentType:       "kimi-code",
			NativeSupported: true,
			Models:          []protocol.ModelOption{{ID: "stale-fallback", Name: "Stale Fallback"}},
		}
		drv.catalogFetchedAt = time.Now().Add(-(acpCatalogTTL + time.Minute))
		drv.mu.Unlock()

		staleCat, err := drv.ListCatalog(ctx, policy, projDir)
		if err != nil {
			t.Fatalf("ListCatalog stale fallback: %v", err)
		}
		if len(staleCat.Models) != 1 || staleCat.Models[0].ID != "stale-fallback" {
			t.Fatalf("expected staleCatalog fallback, got %+v", staleCat.Models)
		}
		if raw, err := os.ReadFile(closeLog); err == nil && strings.TrimSpace(string(raw)) != "" {
			t.Fatalf("expected no session/close calls on stale fallback, got %q", string(raw))
		}
	})

	t.Run("picks_non_open_session_candidate_and_only_closes_it", func(t *testing.T) {
		closeLog := filepath.Join(t.TempDir(), "close.log")
		projDir := t.TempDir()
		listJSON := `[{"sessionId":"existing-1","cwd":"/tmp"},{"sessionId":"closed-2","cwd":"/tmp"}]`
		drv := NewACPDriver(ACPDriverOptions{
			AgentType:      "kimi-code",
			DefaultBinary:  exe,
			ACPArgs:        []string{"-test.run=^TestHelperACPServer$"},
			ExtraEnv:       []string{"GO_WANT_ACP_HELPER=1", "ACP_FLAVOR=kimi", "ACP_CLOSE_LOG=" + closeLog, "ACP_LIST_SESSIONS=" + listJSON},
			InitTimeout:    5 * time.Second,
			RequestTimeout: 5 * time.Second,
		})
		defer drv.Shutdown(context.Background())

		if _, err := drv.OpenSession(ctx, OpenSessionRequest{
			AgentType:   "kimi-code",
			SessionID:   "existing-1",
			ProjectPath: projDir,
			Policy:      policy,
		}); err != nil {
			t.Fatalf("OpenSession: %v", err)
		}
		drv.handleNotification("session/update", json.RawMessage(`{
			"sessionId": "existing-1",
			"update": {
				"sessionUpdate": "available_commands_update",
				"availableCommands": [{"name": "active-cmd", "description": "Active"}]
			}
		}`))

		drv.mu.Lock()
		drv.catalog = &protocol.CLICatalog{
			AgentType:       "kimi-code",
			NativeSupported: true,
			Models:          []protocol.ModelOption{{ID: "expired-model", Name: "Expired"}},
		}
		drv.catalogFetchedAt = time.Now().Add(-(acpCatalogTTL + time.Minute))
		drv.mu.Unlock()

		cat, err := drv.ListCatalog(ctx, policy, projDir)
		if err != nil {
			t.Fatalf("ListCatalog: %v", err)
		}
		if len(cat.Models) == 0 || cat.Models[0].ID == "expired-model" {
			t.Fatalf("expected refreshed catalog from closed-2, got %+v", cat.Models)
		}

		raw, err := os.ReadFile(closeLog)
		if err != nil {
			t.Fatalf("read close log: %v", err)
		}
		closedIDs := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(closedIDs) != 1 || closedIDs[0] != "closed-2" {
			t.Fatalf("expected only closed-2 closed, got %v", closedIDs)
		}
		drv.mu.Lock()
		cmds := drv.sessionCommands["existing-1"]
		drv.mu.Unlock()
		if len(cmds) != 1 || cmds[0].Name != "active-cmd" {
			t.Fatalf("expected sessionCommands[existing-1] preserved, got %+v", cmds)
		}
	})
}

func TestACPAttachFromBrokerExcludesForkUnownedAndEvictsCleanly(t *testing.T) {
	env := startBrokerTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Seed a broker proc with:
	// 1) owned-1 (ForkUnowned=false, ActiveTurn=false) -> MUST be in reattached
	// 2) fork-idle (ForkUnowned=true, ActiveTurn=false) -> MUST NOT be in reattached, MUST be evicted by EvictIdleProcess
	// 3) fork-active (ForkUnowned=true, ActiveTurn=true) -> MUST be in reattached
	c1, _, err := broker.Dial(ctx, env.sockPath, broker.ClientHandlers{})
	if err != nil {
		t.Fatalf("broker.Dial: %v", err)
	}
	proc, err := c1.EnsureProc(ctx, broker.EnsureProcRequest{AgentType: "agy"})
	if err != nil {
		t.Fatalf("EnsureProc: %v", err)
	}
	if err := c1.SetInitResult(proc.ProcID, json.RawMessage(`{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"fork":{}}}}`)); err != nil {
		t.Fatalf("SetInitResult: %v", err)
	}
	seedSession := func(ps acpPersistedSession) {
		raw, mErr := json.Marshal(ps)
		if mErr != nil {
			t.Fatalf("marshal %s: %v", ps.SessionID, mErr)
		}
		if err := c1.UpsertSession(proc.ProcID, ps.SessionID, raw); err != nil {
			t.Fatalf("UpsertSession %s: %v", ps.SessionID, err)
		}
	}
	oldForkTime := time.Now().Add(-5 * time.Minute).Unix()
	seedSession(acpPersistedSession{
		SessionID:   "owned-1",
		ProjectPath: env.projDir,
		ForkUnowned: false,
	})
	seedSession(acpPersistedSession{
		SessionID:   "fork-idle",
		ProjectPath: env.projDir,
		ForkUnowned: true,
		ForkedAt:    oldForkTime,
	})
	seedSession(acpPersistedSession{
		SessionID:   "fork-active",
		ProjectPath: env.projDir,
		ForkUnowned: true,
		ForkedAt:    oldForkTime,
		ActiveTurn:  true,
		TurnID:      "turn-active-1",
	})
	// Barrier round-trip so all one-way UpsertSession frames are processed before closing c1.
	if _, err := c1.Replay(ctx, proc.ProcID, 0); err != nil {
		t.Fatalf("Replay barrier: %v", err)
	}
	_ = c1.Close()

	// Attach through Manager so we verify both ACPDriver.AttachFromBroker and Manager.sessions consistency.
	mgr := env.newManager(ManagerCallbacks{})
	defer mgr.Shutdown(context.Background())

	if err := mgr.AttachExisting(ctx); err != nil {
		t.Fatalf("AttachExisting: %v", err)
	}

	mgr.mu.Lock()
	_, hasOwnedInMgr := mgr.sessions[SessionKey{AgentType: "agy", SessionID: "owned-1"}]
	_, hasForkIdleInMgr := mgr.sessions[SessionKey{AgentType: "agy", SessionID: "fork-idle"}]
	_, hasForkActiveInMgr := mgr.sessions[SessionKey{AgentType: "agy", SessionID: "fork-active"}]
	mgr.mu.Unlock()
	if !hasOwnedInMgr {
		t.Fatalf("expected owned-1 registered in Manager.sessions")
	}
	if hasForkIdleInMgr {
		t.Fatalf("expected idle ForkUnowned session fork-idle excluded from Manager.sessions")
	}
	if !hasForkActiveInMgr {
		t.Fatalf("expected active-turn fork-active registered in Manager.sessions")
	}

	drv := mgr.drivers["agy"].(*ACPDriver)
	drv.mu.Lock()
	forkMeta, hasForkIdleInDrv := drv.sessions["fork-idle"]
	forkActiveMeta, hasForkActiveInDrv := drv.sessions["fork-active"]
	drv.mu.Unlock()
	if !hasForkIdleInDrv || forkMeta == nil || !forkMeta.forkUnowned {
		t.Fatalf("expected fork-idle kept in ACPDriver.sessions with forkUnowned=true, got %+v", forkMeta)
	}
	if !hasForkActiveInDrv || forkActiveMeta == nil || forkActiveMeta.forkUnowned {
		t.Fatalf("expected reattached fork-active to clear forkUnowned=false, got %+v", forkActiveMeta)
	}

	// EvictIdleProcess reaps fork-idle cleanly from driver and broker while keeping owned-1 and fork-active intact.
	drv.EvictIdleProcess(ctx, time.Minute)

	// Completing fork-active's turn must NOT allow EvictIdleProcess to evict it while Manager.sessions owns it.
	drv.finishACPTurn("fork-active", "turn-active-1", json.RawMessage(`{"stopReason":"end_turn"}`), nil)
	drv.EvictIdleProcess(ctx, time.Minute)

	drv.mu.Lock()
	_, forkStillInDrv := drv.sessions["fork-idle"]
	_, ownedStillInDrv := drv.sessions["owned-1"]
	forkActiveAfterFinish, forkActiveStillInDrv := drv.sessions["fork-active"]
	drv.mu.Unlock()
	if forkStillInDrv {
		t.Fatalf("expected fork-idle evicted from ACPDriver.sessions")
	}
	if !ownedStillInDrv {
		t.Fatalf("expected owned-1 preserved in ACPDriver.sessions")
	}
	if !forkActiveStillInDrv || forkActiveAfterFinish == nil || forkActiveAfterFinish.activeTurn || forkActiveAfterFinish.forkUnowned {
		t.Fatalf("expected fork-active preserved in ACPDriver.sessions after finishACPTurn + EvictIdleProcess, got %+v", forkActiveAfterFinish)
	}

	// Verify broker deleted fork-idle metadata and Manager can cleanly open/adopt fork-idle later without zombie desync.
	// Use read-only QueryStatus so we do not displace Manager's active broker connection while its one-way DeleteSession frame is in flight.
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, err := broker.QueryStatus(ctx, env.sockPath)
		if err != nil {
			t.Fatalf("broker.QueryStatus verify: %v", err)
		}
		var hasForkIdle, hasOwned bool
		for _, p := range status.Procs {
			if p.ProcID == proc.ProcID {
				_, hasForkIdle = p.Sessions["fork-idle"]
				_, hasOwned = p.Sessions["owned-1"]
			}
		}
		if !hasOwned {
			t.Fatalf("expected owned-1 retained in broker metadata")
		}
		if !hasForkIdle {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected fork-idle deleted from broker metadata after EvictIdleProcess")
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Subsequent SendPrompt on fork-idle via Manager must cleanly open via ensureOpenSession -> OpenSession (not fail with 'acp session not open').
	if rpcErr := mgr.SendPrompt(ctx, "agy", "fork-idle", env.projDir, PromptInput{Text: "adopt after eviction"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("Manager.SendPrompt on evicted fork-idle failed: %v", rpcErr)
	}
}

func TestACPSendPromptOnTurnStartedOrderingAndFinishOutcomes(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	drv := NewACPDriver(ACPDriverOptions{
		AgentType:      "agy",
		DefaultBinary:  exe,
		ACPArgs:        []string{"-test.run=^TestHelperACPServer$"},
		ExtraEnv:       []string{"GO_WANT_ACP_HELPER=1", "ACP_FLAVOR=agy"},
		InitTimeout:    5 * time.Second,
		RequestTimeout: 5 * time.Second,
	})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var events []string
	var startedTurnID string
	var finishedOutcome TurnOutcome
	doneCh := make(chan struct{}, 1)
	drv.SetCallbacks(DriverCallbacks{
		OnTurnStarted: func(_ SessionKey, turnID string) {
			mu.Lock()
			startedTurnID = turnID
			events = append(events, "started:"+turnID)
			mu.Unlock()
		},
		OnTurnFinished: func(_ SessionKey, outcome TurnOutcome) {
			mu.Lock()
			finishedOutcome = outcome
			events = append(events, "finished:"+outcome.TurnID)
			mu.Unlock()
			select {
			case doneCh <- struct{}{}:
			default:
			}
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	policy := config.CLIPolicy{DefaultPermission: "default", AllowFullAccess: true}
	snap, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		CreateNew:   true,
		ProjectPath: t.TempDir(),
		Policy:      policy,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "hello"}, nil, policy); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for OnTurnFinished")
	}

	mu.Lock()
	gotEvents := append([]string(nil), events...)
	gotStarted := startedTurnID
	gotFinished := finishedOutcome
	mu.Unlock()

	if gotStarted == "" {
		t.Fatalf("expected non-empty turnID from OnTurnStarted")
	}
	if gotFinished.TurnID != gotStarted {
		t.Fatalf("OnTurnFinished turnID=%q != OnTurnStarted turnID=%q", gotFinished.TurnID, gotStarted)
	}
	if gotFinished.State != "completed" {
		t.Fatalf("expected State=completed, got %+v", gotFinished)
	}
	if len(gotEvents) != 2 || gotEvents[0] != "started:"+gotStarted || gotEvents[1] != "finished:"+gotStarted {
		t.Fatalf("expected OnTurnStarted before OnTurnFinished with matching turnID, got %v", gotEvents)
	}

	// Verify finishACPTurn emits non-normal TurnOutcomes (truncated, interrupted, cancelled, error).
	cases := []struct {
		name         string
		turnID       string
		cancelled    bool
		promptRes    json.RawMessage
		callErr      error
		wantState    string
		wantStop     string
		wantErrSubst string
	}{
		{
			name:      "truncated_max_tokens",
			turnID:    "t-trunc",
			promptRes: json.RawMessage(`{"stopReason":"max_tokens"}`),
			wantState: "truncated",
			wantStop:  "max_tokens",
		},
		{
			name:      "interrupted_refusal",
			turnID:    "t-int-refusal",
			promptRes: json.RawMessage(`{"stopReason":"refusal"}`),
			wantState: "interrupted",
			wantStop:  "refusal",
		},
		{
			name:      "cancelled_was_cancelled",
			turnID:    "t-cancel-flag",
			cancelled: true,
			callErr:   errors.New("aborted"),
			wantState: "cancelled",
			wantStop:  "cancelled",
		},
		{
			name:         "error_call_err",
			turnID:       "t-err",
			callErr:      errors.New("upstream 502 bad gateway"),
			wantState:    "error",
			wantStop:     "rpc_error",
			wantErrSubst: "502 bad gateway",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got TurnOutcome
			called := false
			drv.SetCallbacks(DriverCallbacks{
				OnTurnFinished: func(_ SessionKey, outcome TurnOutcome) {
					called = true
					got = outcome
				},
			})
			drv.mu.Lock()
			meta := &acpSessionMeta{
				sessionID:  "s-outcome",
				activeTurn: true,
				turnID:     tc.turnID,
			}
			if tc.cancelled {
				meta.cancelledTurnID = tc.turnID
			}
			drv.sessions["s-outcome"] = meta
			drv.mu.Unlock()

			drv.finishACPTurn("s-outcome", tc.turnID, tc.promptRes, tc.callErr)

			if !called {
				t.Fatalf("expected OnTurnFinished called")
			}
			if got.TurnID != tc.turnID {
				t.Fatalf("got TurnID=%q, want %q", got.TurnID, tc.turnID)
			}
			if got.State != tc.wantState {
				t.Fatalf("got State=%q, want %q (full=%+v)", got.State, tc.wantState, got)
			}
			if tc.wantStop != "" && got.StopReason != tc.wantStop {
				t.Fatalf("got StopReason=%q, want %q", got.StopReason, tc.wantStop)
			}
			if tc.wantErrSubst != "" && !strings.Contains(got.Error, tc.wantErrSubst) {
				t.Fatalf("got Error=%q, want substring %q", got.Error, tc.wantErrSubst)
			}
		})
	}
}

func TestSummarizeACPRawInputNULOnlyFallsThrough(t *testing.T) {
	raw := json.RawMessage(`{"command":"\u0000\u0000","path":"internal/agent/runtime/acp.go"}`)
	got := summarizeACPRawInput(raw)
	if got != "internal/agent/runtime/acp.go" {
		t.Fatalf("summarizeACPRawInput(%s) = %q, want %q", string(raw), got, "internal/agent/runtime/acp.go")
	}
}

func TestACPDeterministicInteractionSupersededPendingNoSpuriousResolve(t *testing.T) {
	t.Run("permission_superseded", func(t *testing.T) {
		drv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
		defer drv.Shutdown(context.Background())

		var mu sync.Mutex
		var requestedIDs []string
		var resolvedIDs []string
		reqCh := make(chan string, 4)
		drv.SetCallbacks(DriverCallbacks{
			OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
				mu.Lock()
				requestedIDs = append(requestedIDs, item.InteractionID)
				mu.Unlock()
				reqCh <- item.InteractionID
			},
			OnInteractionResolved: func(_ SessionKey, interactionID string) {
				mu.Lock()
				resolvedIDs = append(resolvedIDs, interactionID)
				mu.Unlock()
			},
		})

		drv.mu.Lock()
		drv.sessions["s-perm"] = &acpSessionMeta{sessionID: "s-perm", permissionMode: "default", activeTurn: true, turnID: "t1"}
		drv.mu.Unlock()

		permParams := json.RawMessage(`{
			"sessionId": "s-perm",
			"toolCall": {"toolCallId": "tc-1", "title": "Edit file", "kind": "edit"},
			"options": [{"optionId": "allow_once", "name": "Allow", "kind": "allow_once"}]
		}`)

		type permResult struct {
			res any
			err error
		}
		res1Ch := make(chan permResult, 1)
		ctx1, cancel1 := context.WithCancel(withServerRequestID(context.Background(), json.RawMessage(`42`)))
		defer cancel1()
		go func() {
			res, err := drv.handleServerRequest(ctx1, "session/request_permission", permParams)
			res1Ch <- permResult{res: res, err: err}
		}()

		select {
		case <-reqCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for first permission request")
		}

		// Second request with canonically identical JSON-RPC ID supersedes the first.
		res2Ch := make(chan permResult, 1)
		ctx2, cancel2 := context.WithCancel(withServerRequestID(context.Background(), json.RawMessage(`42.0`)))
		defer cancel2()
		go func() {
			res, err := drv.handleServerRequest(ctx2, "session/request_permission", permParams)
			res2Ch <- permResult{res: res, err: err}
		}()

		// First goroutine must unblock and exit cleanly with cancelled outcome.
		select {
		case r1 := <-res1Ch:
			if r1.err != nil {
				t.Fatalf("first permission handler returned error: %v", r1.err)
			}
			m, _ := r1.res.(map[string]any)
			out, _ := m["outcome"].(map[string]any)
			if out["outcome"] != "cancelled" {
				t.Fatalf("expected first superseded permission to return cancelled, got %+v", r1.res)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for first superseded permission handler to exit")
		}

		select {
		case <-reqCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for second permission request")
		}

		expectedID := DeterministicInteractionID("agy", "s-perm", json.RawMessage(`42`))

		// Second entry must still be pending and no spurious OnInteractionResolved may have fired.
		drv.mu.Lock()
		_, stillPending := drv.pending[expectedID]
		drv.mu.Unlock()
		if !stillPending {
			t.Fatalf("expected second permission interaction %q to remain pending after first exited", expectedID)
		}

		mu.Lock()
		if len(resolvedIDs) != 0 {
			mu.Unlock()
			t.Fatalf("expected zero spurious OnInteractionResolved events, got %+v", resolvedIDs)
		}
		mu.Unlock()

		// RespondInteraction must deliver the answer to the second handler.
		if err := drv.RespondInteraction(context.Background(), "s-perm", InteractionResponse{
			InteractionID: expectedID,
			Decision:      "allow_once",
		}); err != nil {
			t.Fatalf("RespondInteraction for second permission failed: %v", err)
		}

		select {
		case r2 := <-res2Ch:
			if r2.err != nil {
				t.Fatalf("second permission handler returned error: %v", r2.err)
			}
			m, _ := r2.res.(map[string]any)
			out, _ := m["outcome"].(map[string]any)
			if out["outcome"] != "selected" || out["optionId"] != "allow_once" {
				t.Fatalf("expected second permission selected allow_once, got %+v", r2.res)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for second permission handler to complete")
		}

		mu.Lock()
		defer mu.Unlock()
		if len(requestedIDs) != 2 || requestedIDs[0] != expectedID || requestedIDs[1] != expectedID {
			t.Fatalf("expected both permission requests to use deterministic ID %q, got %+v", expectedID, requestedIDs)
		}
		if len(resolvedIDs) != 0 {
			t.Fatalf("expected zero OnInteractionResolved events when superseded then answered, got %+v", resolvedIDs)
		}
	})

	t.Run("elicitation_superseded", func(t *testing.T) {
		drv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
		defer drv.Shutdown(context.Background())

		var mu sync.Mutex
		var requestedIDs []string
		var resolvedIDs []string
		reqCh := make(chan string, 4)
		drv.SetCallbacks(DriverCallbacks{
			OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
				mu.Lock()
				requestedIDs = append(requestedIDs, item.InteractionID)
				mu.Unlock()
				reqCh <- item.InteractionID
			},
			OnInteractionResolved: func(_ SessionKey, interactionID string) {
				mu.Lock()
				resolvedIDs = append(resolvedIDs, interactionID)
				mu.Unlock()
			},
		})

		drv.mu.Lock()
		drv.sessions["s-elicit"] = &acpSessionMeta{sessionID: "s-elicit", permissionMode: "default", activeTurn: true, turnID: "t1"}
		drv.mu.Unlock()

		elicitParams := json.RawMessage(`{
			"sessionId": "s-elicit",
			"message": "Choose target",
			"requestedSchema": {
				"type": "object",
				"properties": {
					"env": {"type": "string", "title": "Environment", "enum": ["dev", "prod"]}
				},
				"required": ["env"]
			}
		}`)

		type elicitResult struct {
			res any
			err error
		}
		res1Ch := make(chan elicitResult, 1)
		ctx1, cancel1 := context.WithCancel(withServerRequestID(context.Background(), json.RawMessage(`77`)))
		defer cancel1()
		go func() {
			res, err := drv.handleServerRequest(ctx1, "elicitation/create", elicitParams)
			res1Ch <- elicitResult{res: res, err: err}
		}()

		select {
		case <-reqCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for first elicitation request")
		}

		// Second request with canonically identical JSON-RPC ID supersedes the first.
		res2Ch := make(chan elicitResult, 1)
		ctx2, cancel2 := context.WithCancel(withServerRequestID(context.Background(), json.RawMessage(`77.0`)))
		defer cancel2()
		go func() {
			res, err := drv.handleServerRequest(ctx2, "elicitation/create", elicitParams)
			res2Ch <- elicitResult{res: res, err: err}
		}()

		// First goroutine must exit cleanly with action=cancel.
		select {
		case r1 := <-res1Ch:
			if r1.err != nil {
				t.Fatalf("first elicitation handler returned error: %v", r1.err)
			}
			m, _ := r1.res.(map[string]any)
			if m["action"] != "cancel" {
				t.Fatalf("expected first superseded elicitation to return cancel, got %+v", r1.res)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for first superseded elicitation handler to exit")
		}

		select {
		case <-reqCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for second elicitation request")
		}

		expectedID := DeterministicInteractionID("agy", "s-elicit", json.RawMessage(`77`))

		drv.mu.Lock()
		_, stillPending := drv.pending[expectedID]
		drv.mu.Unlock()
		if !stillPending {
			t.Fatalf("expected second elicitation interaction %q to remain pending after first exited", expectedID)
		}

		mu.Lock()
		if len(resolvedIDs) != 0 {
			mu.Unlock()
			t.Fatalf("expected zero spurious OnInteractionResolved events, got %+v", resolvedIDs)
		}
		mu.Unlock()

		if err := drv.RespondInteraction(context.Background(), "s-elicit", InteractionResponse{
			InteractionID: expectedID,
			Decision:      "accept",
			Answers:       map[string][]string{"env": {"dev"}},
		}); err != nil {
			t.Fatalf("RespondInteraction for second elicitation failed: %v", err)
		}

		select {
		case r2 := <-res2Ch:
			if r2.err != nil {
				t.Fatalf("second elicitation handler returned error: %v", r2.err)
			}
			m, _ := r2.res.(map[string]any)
			content, _ := m["content"].(map[string]any)
			if m["action"] != "accept" || content["env"] != "dev" {
				t.Fatalf("expected second elicitation accepted with env=dev, got %+v", r2.res)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for second elicitation handler to complete")
		}

		mu.Lock()
		defer mu.Unlock()
		if len(requestedIDs) != 2 || requestedIDs[0] != expectedID || requestedIDs[1] != expectedID {
			t.Fatalf("expected both elicitation requests to use deterministic ID %q, got %+v", expectedID, requestedIDs)
		}
		if len(resolvedIDs) != 0 {
			t.Fatalf("expected zero OnInteractionResolved events when superseded then answered, got %+v", resolvedIDs)
		}
	})
}

func TestACPDriverReadOnlyDisablesAutoApproveTools(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy"})
	var (
		mu             sync.Mutex
		autoApproved   bool
		requestedItems []protocol.PendingInteraction
	)
	reqCh := make(chan protocol.PendingInteraction, 1)
	drv.SetCallbacks(DriverCallbacks{
		OnAutoApproved: func(_ SessionKey, _ string, _ string) {
			mu.Lock()
			autoApproved = true
			mu.Unlock()
		},
		OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
			mu.Lock()
			requestedItems = append(requestedItems, item)
			mu.Unlock()
			select {
			case reqCh <- item:
			default:
			}
		},
	})

	// Even if a session has autoApproveTools=true and toolApprovalMode=all,
	// permissionMode="read-only" MUST suppress auto-approval and require explicit interaction.
	drv.mu.Lock()
	drv.sessions["s-ro"] = &acpSessionMeta{
		sessionID:        "s-ro",
		permissionMode:   "read-only",
		allowFull:        true,
		autoApproveTools: true,
		toolApprovalMode: ToolApprovalAll,
	}
	drv.mu.Unlock()

	params := json.RawMessage(`{
		"sessionId": "s-ro",
		"toolCall": {"toolCallId": "tc-1", "title": "Write file", "kind": "edit"},
		"options": [
			{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
			{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"}
		]
	}`)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ctx = withServerRequestID(ctx, json.RawMessage(`"req-ro-1"`))

	resCh := make(chan struct {
		res any
		err error
	}, 1)
	go func() {
		res, err := drv.handlePermissionRequest(ctx, params)
		resCh <- struct {
			res any
			err error
		}{res: res, err: err}
	}()

	var pending protocol.PendingInteraction
	select {
	case pending = <-reqCh:
	case <-time.After(1 * time.Second):
		t.Fatal("expected read-only session to surface PendingInteraction instead of auto-approving")
	}

	mu.Lock()
	wasAutoApproved := autoApproved
	mu.Unlock()
	if wasAutoApproved {
		t.Fatal("ACPDriver auto-approved tool request despite permissionMode=read-only")
	}

	if err := drv.RespondInteraction(context.Background(), "s-ro", InteractionResponse{
		InteractionID: pending.InteractionID,
		Decision:      "reject_once",
	}); err != nil {
		t.Fatalf("RespondInteraction: %v", err)
	}

	select {
	case r := <-resCh:
		if r.err != nil {
			t.Fatalf("handlePermissionRequest returned error: %v", r.err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for handlePermissionRequest to finish")
	}

	// Verify mergePatches preserves AdditionalDirs.
	base := ConfigPatch{UseBotBroker: true}
	override := ConfigPatch{AdditionalDirs: []string{"/repo/a", "/repo/b"}}
	merged := mergePatches(base, override)
	if len(merged.AdditionalDirs) != 2 || merged.AdditionalDirs[0] != "/repo/a" || merged.AdditionalDirs[1] != "/repo/b" {
		t.Fatalf("mergePatches dropped AdditionalDirs: got %+v", merged.AdditionalDirs)
	}
}

func TestACPDriverUpdateConfigReadOnlyBlocksAndRevertsAutoMode(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{
		AgentType:     "agy",
		DefaultBinary: os.Args[0],
		ACPArgs:       []string{"-test.run=^TestHelperACPServer$"},
		ExtraEnv:      []string{"GO_WANT_ACP_HELPER=1", "ACP_FLAVOR=agy"},
	})
	defer drv.Shutdown(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	policy := config.CLIPolicy{AllowFullAccess: true}

	// 1. Open session in full-access -> CLI-native mode enters "auto".
	fullPerm := "full-access"
	snap, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		ProjectPath: "/tmp",
		CreateNew:   true,
		Policy:      policy,
		Patch:       ConfigPatch{PermissionMode: &fullPerm},
	})
	if err != nil {
		t.Fatalf("OpenSession(full-access): %v", err)
	}
	if snap.Config.CurrentAgentMode != "auto" {
		t.Fatalf("expected full-access session to enter CLI mode=auto, got %q", snap.Config.CurrentAgentMode)
	}

	// 2. Transition full-access -> read-only: CLI-native mode MUST revert out of "auto" to "default".
	roPerm := "read-only"
	cfg, err := drv.UpdateConfig(ctx, snap.SessionID, ConfigPatch{
		PermissionMode: &roPerm,
	}, policy)
	if err != nil {
		t.Fatalf("UpdateConfig(read-only): %v", err)
	}
	if cfg.PermissionMode != "read-only" {
		t.Fatalf("expected PermissionMode=read-only, got %q", cfg.PermissionMode)
	}
	if cfg.CurrentAgentMode != "default" {
		t.Fatalf("expected read-only transition to revert CLI mode from auto to default, got %q", cfg.CurrentAgentMode)
	}

	// 3. Explicitly passing AgentMode="auto" alongside PermissionMode="read-only" MUST NOT enter "auto".
	autoMode := "auto"
	cfg, err = drv.UpdateConfig(ctx, snap.SessionID, ConfigPatch{
		PermissionMode: &roPerm,
		AgentMode:      &autoMode,
	}, policy)
	if err != nil {
		t.Fatalf("UpdateConfig(read-only + auto): %v", err)
	}
	if strings.EqualFold(cfg.CurrentAgentMode, "auto") {
		t.Fatalf("expected read-only session to reject AgentMode=auto, got %q", cfg.CurrentAgentMode)
	}

	// 4. Passing ONLY AgentMode="auto" on an already read-only session (nil PermissionMode) MUST NOT enter "auto".
	cfg, err = drv.UpdateConfig(ctx, snap.SessionID, ConfigPatch{
		AgentMode: &autoMode,
	}, policy)
	if err != nil {
		t.Fatalf("UpdateConfig(auto on already read-only): %v", err)
	}
	if strings.EqualFold(cfg.CurrentAgentMode, "auto") {
		t.Fatalf("expected already read-only session to reject AgentMode=auto, got %q", cfg.CurrentAgentMode)
	}

	// 5. Non-auto mode like "plan" is still permitted in read-only mode.
	planMode := "plan"
	cfg, err = drv.UpdateConfig(ctx, snap.SessionID, ConfigPatch{
		AgentMode: &planMode,
	}, policy)
	if err != nil {
		t.Fatalf("UpdateConfig(plan on read-only): %v", err)
	}
	if cfg.CurrentAgentMode != "plan" {
		t.Fatalf("expected plan mode to remain allowed in read-only, got %q", cfg.CurrentAgentMode)
	}
}
