package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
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

	// 2. Notification arriving before session registration is captured in sessionCommands & cachedCommands,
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
	if len(drv.sessionCommands["s-early"]) != 2 || len(drv.cachedCommands) != 2 {
		drv.mu.Unlock()
		t.Fatalf("expected early commands captured in sessionCommands & cachedCommands")
	}
	drv.sessions["s-early"] = &acpSessionMeta{sessionID: "s-early"}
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
	orcaHashDir := filepath.Join(root, "Library", "Application Support", "orca", "agy-sessions", "hash-abc")
	projDir := filepath.Join(root, "codes", "CoResidentAgents")
	for _, d := range []string{geminiDir, orcaHashDir, projDir} {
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

	// 3. Reject relative or symlinked app_data_dir.
	if _, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "agy",
		SessionID:   "bad-rel",
		ProjectPath: projDir,
		AppDataDir:  "relative/path",
		Policy:      policy,
	}); err == nil {
		t.Fatalf("expected relative app_data_dir rejected")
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
	_, hasDefault := drv.conns[""]
	_, hasOrca := drv.conns[orcaHashDir]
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
			got := isACPQuestionRequest(tc.title, tc.kind, json.RawMessage(tc.rawInput))
			if got != tc.want {
				t.Fatalf("isACPQuestionRequest(%q, %q, %s) = %v, want %v", tc.title, tc.kind, tc.rawInput, got, tc.want)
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
	drv.sessions["s-ro"] = &acpSessionMeta{
		sessionID:        "s-ro",
		permissionMode:   "default",
		toolApprovalMode: ToolApprovalReadOnly,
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

	// 2. readonly-auto auto-approves read-only shell/file tools mentioning question,
	//    and auto-rejects mutating shell commands mentioning question (never stalling as a question).
	res, err := drv.handleServerRequest(context.Background(), "session/request_permission", makeParams(
		"s-ro",
		"git grep ask_question",
		"execute",
		map[string]any{"command": "git grep ask_question"},
	))
	if err != nil || res.(map[string]any)["outcome"].(map[string]any)["optionId"] != "allow_once" {
		t.Fatalf("expected readonly-auto to allow git grep ask_question, got res=%+v err=%v", res, err)
	}

	res, err = drv.handleServerRequest(context.Background(), "session/request_permission", makeParams(
		"s-ro",
		"read question_handler.go",
		"read",
		map[string]any{"path": "internal/question_handler.go"},
	))
	if err != nil || res.(map[string]any)["outcome"].(map[string]any)["optionId"] != "allow_once" {
		t.Fatalf("expected readonly-auto to allow read on question_handler.go, got res=%+v err=%v", res, err)
	}

	res, err = drv.handleServerRequest(context.Background(), "session/request_permission", makeParams(
		"s-ro",
		`git commit -m "fix interactive question"`,
		"execute",
		map[string]any{"command": `git commit -m "fix interactive question"`},
	))
	if err != nil || res.(map[string]any)["outcome"].(map[string]any)["optionId"] != "reject_once" {
		t.Fatalf("expected readonly-auto to reject mutating git commit mentioning question without blocking, got res=%+v err=%v", res, err)
	}

	cbMu.Lock()
	if len(requested) != 0 {
		t.Fatalf("expected zero blocking interactions for non-question tool calls, got %+v", requested)
	}
	cbMu.Unlock()

	// 3. Genuine interactive questions MUST still block for user input even with autoApproveTools=true or readonly-auto.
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
			name:      "ask_user_question kind in readonly-auto",
			sessionID: "s-ro",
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
