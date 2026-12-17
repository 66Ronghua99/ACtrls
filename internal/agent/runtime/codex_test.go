package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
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

func TestHelperCodexAppServer(t *testing.T) {
	if os.Getenv("GO_WANT_CODEX_HELPER") != "1" {
		return
	}
	if envLogFile := strings.TrimSpace(os.Getenv("CODEX_ENV_LOG")); envLogFile != "" {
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
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(os.Stdout)

	var mu sync.Mutex
	write := func(v any) {
		mu.Lock()
		_ = enc.Encode(v)
		mu.Unlock()
	}

	serverRespCh := make(chan json.RawMessage, 4)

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
			select {
			case serverRespCh <- env.Result:
			default:
			}
			continue
		}
		switch env.Method {
		case "initialize":
			// Omit jsonrpc just like real codex app-server.
			write(map[string]any{"id": json.RawMessage(env.ID), "result": map[string]any{"userAgent": "codex-helper/1.0"}})
		case "initialized":
			// notification
		case "model/list":
			write(map[string]any{
				"id": json.RawMessage(env.ID),
				"result": map[string]any{
					"data": []map[string]any{
						{
							"id": "gpt-6.2-sol", "model": "gpt-6.2-sol", "displayName": "GPT-6.2-Sol",
							"isDefault": true, "defaultReasoningEffort": "medium",
							"supportedReasoningEfforts": []map[string]any{
								{"reasoningEffort": "low"},
								{"reasoningEffort": "medium"},
								{"reasoningEffort": "high"},
							},
						},
						{
							"id": "gpt-6.2-astra", "model": "gpt-6.2-astra", "displayName": "GPT-6.2-Astra",
							"isDefault": false, "defaultReasoningEffort": "high",
							"supportedReasoningEfforts": []map[string]any{
								{"reasoningEffort": "medium"},
								{"reasoningEffort": "high"},
								{"reasoningEffort": "xhigh"},
							},
						},
					},
				},
			})
		case "skills/list":
			var p struct {
				CWDs []string `json:"cwds"`
			}
			_ = json.Unmarshal(env.Params, &p)
			cwd := "/tmp"
			if len(p.CWDs) > 0 && p.CWDs[0] != "" {
				cwd = p.CWDs[0]
			}
			skills := []map[string]any{
				{
					"name":        "brainstorming",
					"description": "Design before coding",
					"path":        cwd + "/skills/brainstorming/SKILL.md",
					"enabled":     true,
				},
				{
					"name":        "disabled-skill",
					"description": "Should be ignored",
					"path":        cwd + "/skills/disabled/SKILL.md",
					"enabled":     false,
				},
			}
			if cwd == "/proj-b" {
				skills = append(skills, map[string]any{
					"name":        "proj-b-only",
					"description": "Project B helper",
					"path":        "/proj-b/skills/proj-b-only/SKILL.md",
					"enabled":     true,
					"interface":   map[string]any{"shortDescription": "Short B desc"},
				})
			}
			write(map[string]any{
				"id": json.RawMessage(env.ID),
				"result": map[string]any{
					"data": []map[string]any{{"cwd": cwd, "skills": skills}},
				},
			})
		case "thread/turns/list":
			write(map[string]any{
				"id": json.RawMessage(env.ID),
				"result": map[string]any{
					"turns": []map[string]any{
						{"id": "turn-0"},
						{"id": "turn-1"},
						{"id": "turn-2"},
					},
				},
			})
		case "thread/revert":
			var p struct {
				ThreadID     string `json:"threadId"`
				BeforeTurnID string `json:"beforeTurnId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			if p.ThreadID == "" || p.BeforeTurnID == "" {
				write(map[string]any{"id": json.RawMessage(env.ID), "error": map[string]any{"code": -32602, "message": "missing params"}})
				continue
			}
			write(map[string]any{"id": json.RawMessage(env.ID), "result": map[string]any{"revertedBefore": p.BeforeTurnID}})
		case "thread/fork":
			var p struct {
				ThreadID   string `json:"threadId"`
				LastTurnID string `json:"lastTurnId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			newID := p.ThreadID + "-fork"
			if p.LastTurnID != "" {
				newID = p.ThreadID + "-fork-" + p.LastTurnID
			}
			write(map[string]any{
				"id": json.RawMessage(env.ID),
				"result": map[string]any{
					"thread":          map[string]any{"id": newID},
					"model":           "gpt-5.4",
					"reasoningEffort": "high",
				},
			})
		case "thread/compact/start":
			var p struct {
				ThreadID string `json:"threadId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			write(map[string]any{"id": json.RawMessage(env.ID), "result": map[string]any{}})
			go func() {
				write(map[string]any{
					"method": "item/started",
					"params": map[string]any{"threadId": p.ThreadID, "item": map[string]any{"type": "contextCompaction"}},
				})
				write(map[string]any{
					"method": "item/agentMessage/delta",
					"params": map[string]any{"threadId": p.ThreadID, "turnId": "compact-turn", "delta": "compacted:" + p.ThreadID},
				})
				write(map[string]any{
					"method": "turn/completed",
					"params": map[string]any{"threadId": p.ThreadID, "turn": map[string]any{"id": "compact-turn", "status": "completed"}},
				})
			}()
		case "review/start":
			var p struct {
				ThreadID string         `json:"threadId"`
				Delivery string         `json:"delivery"`
				Target   map[string]any `json:"target"`
			}
			_ = json.Unmarshal(env.Params, &p)
			write(map[string]any{
				"id": json.RawMessage(env.ID),
				"result": map[string]any{
					"reviewThreadId": p.ThreadID,
					"turn":           map[string]any{"id": "review-turn"},
				},
			})
			targetJSON, _ := json.Marshal(p.Target)
			go func() {
				write(map[string]any{
					"method": "item/started",
					"params": map[string]any{"threadId": p.ThreadID, "item": map[string]any{"type": "enteredReviewMode"}},
				})
				write(map[string]any{
					"method": "item/agentMessage/delta",
					"params": map[string]any{"threadId": p.ThreadID, "turnId": "review-turn", "delta": "review:" + p.Delivery + ":" + string(targetJSON)},
				})
				write(map[string]any{
					"method": "turn/completed",
					"params": map[string]any{"threadId": p.ThreadID, "turn": map[string]any{"id": "review-turn", "status": "completed"}},
				})
			}()
		case "thread/start", "thread/resume":
			tid := "codex-thread-1"
			var p struct {
				ThreadID string `json:"threadId"`
				Model    string `json:"model"`
			}
			_ = json.Unmarshal(env.Params, &p)
			if p.ThreadID != "" {
				tid = p.ThreadID
			}
			model := p.Model
			if model == "" {
				model = "gpt-6.2-sol"
			}
			write(map[string]any{
				"id": json.RawMessage(env.ID),
				"result": map[string]any{
					"thread":          map[string]any{"id": tid},
					"model":           model,
					"reasoningEffort": "medium",
				},
			})
		case "thread/settings/update":
			// Simulate stable codex app-server returning -32601 (method not found);
			// CodexDriver must gracefully treat this as a no-op since turn/start carries all overrides.
			write(map[string]any{
				"id":    json.RawMessage(env.ID),
				"error": map[string]any{"code": -32601, "message": "method not found"},
			})
		case "turn/start":
			var p struct {
				ThreadID       string `json:"threadId"`
				ApprovalPolicy string `json:"approvalPolicy"`
				Model          string `json:"model"`
				Effort         string `json:"effort"`
				Input          []struct {
					Type string `json:"type"`
					Text string `json:"text"`
					Name string `json:"name"`
					Path string `json:"path"`
				} `json:"input"`
			}
			_ = json.Unmarshal(env.Params, &p)
			write(map[string]any{
				"id":     json.RawMessage(env.ID),
				"result": map[string]any{"turn": map[string]any{"id": "turn-1"}},
			})
			text := ""
			var skillEcho []string
			for _, item := range p.Input {
				if item.Type == "text" && text == "" {
					text = item.Text
				}
				if item.Type == "skill" {
					skillEcho = append(skillEcho, item.Name+"="+item.Path)
				}
			}
			go func() {
				if len(skillEcho) > 0 {
					write(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{"threadId": p.ThreadID, "turnId": "turn-1", "delta": "text=" + text + " skills=" + strings.Join(skillEcho, ",")},
					})
					write(map[string]any{
						"method": "turn/completed",
						"params": map[string]any{"threadId": p.ThreadID, "turn": map[string]any{"id": "turn-1", "status": "completed"}},
					})
					return
				}
				if strings.Contains(text, "ask_cmd") {
					write(map[string]any{
						"id":     101,
						"method": "item/commandExecution/requestApproval",
						"params": map[string]any{
							"threadId": p.ThreadID,
							"turnId":   "turn-1",
							"itemId":   "item-1",
							"command":  "rm -rf build",
							"cwd":      "/tmp",
						},
					})
					ans := <-serverRespCh
					write(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{"threadId": p.ThreadID, "turnId": "turn-1", "delta": "cmd=" + string(ans)},
					})
				} else if strings.Contains(text, "ask_question") {
					write(map[string]any{
						"id":     102,
						"method": "item/tool/requestUserInput",
						"params": map[string]any{
							"threadId":   p.ThreadID,
							"turnId":     "turn-1",
							"itemId":     "item-2",
							"isBlocking": true,
							"questions": []map[string]any{
								{
									"id":       "q_env",
									"header":   "Target Environment",
									"question": "Which environment?",
									"isOther":  true,
									"options": []map[string]any{
										{"label": "Staging", "description": "Safe test env"},
										{"label": "Prod", "description": "Production"},
									},
								},
							},
						},
					})
					ans := <-serverRespCh
					write(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{"threadId": p.ThreadID, "turnId": "turn-1", "delta": "q=" + string(ans)},
					})
				} else {
					write(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{
							"threadId": p.ThreadID,
							"turnId":   "turn-1",
							"delta":    "policy=" + p.ApprovalPolicy + " model=" + p.Model + " effort=" + p.Effort,
						},
					})
				}
				write(map[string]any{
					"method": "turn/completed",
					"params": map[string]any{
						"threadId": p.ThreadID,
						"turn":     map[string]any{"id": "turn-1", "status": "completed"},
					},
				})
			}()
		case "turn/interrupt", "thread/unsubscribe":
			write(map[string]any{"id": json.RawMessage(env.ID), "result": map[string]any{}})
		}
	}
	os.Exit(0)
}

func TestCodexDriverCatalogConfigApprovalsAndUserInput(t *testing.T) {
	drv := NewCodexDriver(CodexDriverOptions{
		DefaultBinary: os.Args[0],
		Args:          []string{"-test.run=^TestHelperCodexAppServer$"},
		ExtraEnv:      []string{"GO_WANT_CODEX_HELPER=1"},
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
	policy := config.CLIPolicy{AllowFullAccess: true}

	// 1. Catalog discovery via model/list + skills/list.
	cat, err := drv.ListCatalog(ctx, policy, "/tmp")
	if err != nil {
		t.Fatalf("ListCatalog: %v", err)
	}
	if cat.DefaultModel != "gpt-6.2-sol" || len(cat.Models) != 2 {
		t.Fatalf("unexpected codex catalog: %+v", cat)
	}

	// 2. OpenSession & dynamic UpdateConfig.
	snap, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "codex",
		ProjectPath: "/tmp",
		CreateNew:   true,
		Policy:      policy,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	m := "gpt-6.2-astra"
	e := "xhigh"
	full := "full-access"
	cfg, err := drv.UpdateConfig(ctx, snap.SessionID, ConfigPatch{Model: &m, Effort: &e, PermissionMode: &full}, policy)
	if err != nil || cfg.CurrentModel != "gpt-6.2-astra" || cfg.CurrentEffort != "xhigh" || cfg.PermissionMode != "full-access" {
		t.Fatalf("UpdateConfig unexpected: cfg=%+v err=%v", cfg, err)
	}

	// Verify turn/start receives updated policy/model/effort.
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "check settings"}, nil, policy); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	if err := <-doneCh; err != nil {
		t.Fatalf("turn failed: %v", err)
	}
	mu.Lock()
	out1 := strings.Join(deltas, "")
	deltas = nil
	mu.Unlock()
	if out1 != "policy=never model=gpt-6.2-astra effort=xhigh" {
		t.Fatalf("unexpected turn/start params: %q", out1)
	}

	// 3. Command approval server request round-trip.
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "ask_cmd"}, nil, policy); err != nil {
		t.Fatalf("SendPrompt ask_cmd: %v", err)
	}
	req1 := <-reqCh
	if req1.Kind != "approval" || req1.Summary != "rm -rf build" {
		t.Fatalf("unexpected command approval: %+v", req1)
	}
	if err := drv.RespondInteraction(ctx, snap.SessionID, InteractionResponse{
		InteractionID: req1.InteractionID,
		Decision:      "acceptForSession",
	}); err != nil {
		t.Fatalf("RespondInteraction cmd: %v", err)
	}
	if err := <-doneCh; err != nil {
		t.Fatalf("ask_cmd turn failed: %v", err)
	}
	mu.Lock()
	out2 := strings.Join(deltas, "")
	deltas = nil
	mu.Unlock()
	if !strings.Contains(out2, `"decision":"acceptForSession"`) {
		t.Fatalf("expected acceptForSession echoed, got %q", out2)
	}

	// 4. ask_user_question (item/tool/requestUserInput) round-trip.
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "ask_question"}, nil, policy); err != nil {
		t.Fatalf("SendPrompt ask_question: %v", err)
	}
	req2 := <-reqCh
	if req2.Kind != "question" || len(req2.Questions) != 1 || req2.Questions[0].ID != "q_env" {
		t.Fatalf("unexpected question interaction: %+v", req2)
	}
	if err := drv.RespondInteraction(ctx, snap.SessionID, InteractionResponse{
		InteractionID: req2.InteractionID,
		Answers:       map[string][]string{"q_env": {"Staging"}},
	}); err != nil {
		t.Fatalf("RespondInteraction question: %v", err)
	}
	if err := <-doneCh; err != nil {
		t.Fatalf("ask_question turn failed: %v", err)
	}
	mu.Lock()
	out3 := strings.Join(deltas, "")
	mu.Unlock()
	if !strings.Contains(out3, `"q_env":{"answers":["Staging"]}`) {
		t.Fatalf("expected structured Codex answers echoed, got %q", out3)
	}
}

func TestCodexBuildInputItemsMultimodal(t *testing.T) {
	items := buildCodexInputItems(PromptInput{
		Text: "review",
		Images: []ResolvedImage{
			{MIMEType: "image/jpeg", DataBase64: "/9j/4AAQ"},
		},
		Files: []ResolvedFile{
			{RelPath: "src/x.go", AbsPath: "/repo/src/x.go", StartLine: 5, EndLine: 8, Mode: "embedded", Content: "func x() {}"},
			{RelPath: "src/huge.go", AbsPath: "/repo/src/huge.go", Mode: "link"},
		},
	}, []codexSkillEntry{{Name: "brainstorming", Path: "/repo/skills/brainstorming/SKILL.md"}})
	if len(items) != 5 {
		t.Fatalf("expected 5 Codex input items, got %d: %+v", len(items), items)
	}
	if items[0]["type"] != "text" || items[1]["type"] != "skill" || items[1]["name"] != "brainstorming" || items[1]["path"] != "/repo/skills/brainstorming/SKILL.md" {
		t.Fatalf("unexpected text/skill items: %+v", items[:2])
	}
	if items[2]["type"] != "image" || items[2]["url"] != "data:image/jpeg;base64,/9j/4AAQ" {
		t.Fatalf("unexpected image item: %+v", items[2])
	}
	embeddedText, _ := items[3]["text"].(string)
	if items[3]["type"] != "text" || !strings.Contains(embeddedText, `path="src/x.go" lines="5-8"`) || !strings.Contains(embeddedText, "func x() {}") {
		t.Fatalf("unexpected embedded file item: %+v", items[3])
	}
	if items[4]["type"] != "mention" || items[4]["name"] != "src/huge.go" || items[4]["path"] != "/repo/src/huge.go" {
		t.Fatalf("unexpected mention item: %+v", items[4])
	}
}

func TestCodexSlashCommandsAndSkills(t *testing.T) {
	drv := NewCodexDriver(CodexDriverOptions{
		DefaultBinary: os.Args[0],
		Args:          []string{"-test.run=^TestHelperCodexAppServer$"},
		ExtraEnv:      []string{"GO_WANT_CODEX_HELPER=1"},
	})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var deltas []string
	var activities []string
	doneCh := make(chan error, 8)
	drv.SetCallbacks(DriverCallbacks{
		OnContentDelta: func(_ SessionKey, _, _ string, delta string) {
			mu.Lock()
			deltas = append(deltas, delta)
			mu.Unlock()
		},
		OnActivity: func(_ SessionKey, act protocol.LiveActivity) {
			mu.Lock()
			activities = append(activities, act.Label)
			mu.Unlock()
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

	// 1. Project-scoped skills in ListCatalog (ignores disabled skills, prefers shortDescription).
	catB, err := drv.ListCatalog(ctx, policy, "/proj-b")
	if err != nil {
		t.Fatalf("ListCatalog /proj-b: %v", err)
	}
	var names []string
	for _, c := range catB.Commands {
		names = append(names, c.Kind+":"+c.Name)
	}
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "command:compact") || !strings.Contains(joined, "command:review") ||
		!strings.Contains(joined, "skill:brainstorming") || !strings.Contains(joined, "skill:proj-b-only") ||
		strings.Contains(joined, "disabled-skill") {
		t.Fatalf("unexpected codex catalog commands: %+v", catB.Commands)
	}

	// 2. OpenSession includes built-in commands + project skills.
	snap, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:   "codex",
		ProjectPath: "/proj-b",
		CreateNew:   true,
		Policy:      policy,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	if len(snap.Commands) != 4 {
		t.Fatalf("expected 4 commands on snapshot, got %+v", snap.Commands)
	}

	// 3. /compact rejects extra args or attachments with ERR_BAD_REQUEST.
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "/compact focus"}, nil, policy); err == nil {
		t.Fatalf("expected /compact with args to fail")
	} else {
		var rpcErr *protocol.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("expected ERR_BAD_REQUEST for /compact args, got %v", err)
		}
	}
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{
		Text:   "/compact",
		Images: []ResolvedImage{{MIMEType: "image/png", DataBase64: "abc"}},
	}, nil, policy); err == nil {
		t.Fatalf("expected /compact with image attachment to fail")
	}

	// 4. /compact calls thread/compact/start and maps contextCompaction activity.
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "/compact"}, nil, policy); err != nil {
		t.Fatalf("SendPrompt /compact: %v", err)
	}
	if err := <-doneCh; err != nil {
		t.Fatalf("/compact turn failed: %v", err)
	}
	mu.Lock()
	compactOut := strings.Join(deltas, "")
	deltas = nil
	actJoined := strings.Join(activities, "|")
	activities = nil
	mu.Unlock()
	if !strings.Contains(compactOut, "compacted:"+snap.SessionID) || !strings.Contains(actJoined, "Compacting context...") {
		t.Fatalf("unexpected /compact result: out=%q activities=%q", compactOut, actJoined)
	}

	// 5. /review rejects attachments, invokes review/start for default and custom args.
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{
		Text:  "/review",
		Files: []ResolvedFile{{RelPath: "a.go", AbsPath: "/proj-b/a.go", Mode: "link"}},
	}, nil, policy); err == nil {
		t.Fatalf("expected /review with attachments to fail")
	}
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "/review"}, nil, policy); err != nil {
		t.Fatalf("SendPrompt /review: %v", err)
	}
	if err := <-doneCh; err != nil {
		t.Fatalf("/review turn failed: %v", err)
	}
	mu.Lock()
	revDefault := strings.Join(deltas, "")
	deltas = nil
	mu.Unlock()
	if !strings.Contains(revDefault, `"type":"uncommittedChanges"`) {
		t.Fatalf("expected uncommittedChanges review target, got %q", revDefault)
	}

	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "/review check auth"}, nil, policy); err != nil {
		t.Fatalf("SendPrompt /review custom: %v", err)
	}
	if err := <-doneCh; err != nil {
		t.Fatalf("/review custom turn failed: %v", err)
	}
	mu.Lock()
	revCustom := strings.Join(deltas, "")
	deltas = nil
	mu.Unlock()
	if !strings.Contains(revCustom, `"type":"custom"`) || !strings.Contains(revCustom, `"instructions":"check auth"`) {
		t.Fatalf("expected custom review target, got %q", revCustom)
	}

	// 6. Leading /<skill> rewrites to $<skill> and attaches server-resolved SkillUserInput.
	if err := drv.SendPrompt(ctx, snap.SessionID, PromptInput{Text: "/brainstorming design cache with $proj-b-only"}, nil, policy); err != nil {
		t.Fatalf("SendPrompt skill: %v", err)
	}
	if err := <-doneCh; err != nil {
		t.Fatalf("skill turn failed: %v", err)
	}
	mu.Lock()
	skillOut := strings.Join(deltas, "")
	deltas = nil
	mu.Unlock()
	if !strings.Contains(skillOut, "text=$brainstorming design cache with $proj-b-only") ||
		!strings.Contains(skillOut, "brainstorming=/proj-b/skills/brainstorming/SKILL.md") ||
		!strings.Contains(skillOut, "proj-b-only=/proj-b/skills/proj-b-only/SKILL.md") {
		t.Fatalf("unexpected skill turn output: %q", skillOut)
	}
}

func TestCodexDriverRevertAndFork(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	drv := NewCodexDriver(CodexDriverOptions{
		DefaultBinary:  exe,
		Args:           []string{"-test.run=TestHelperCodexAppServer"},
		ExtraEnv:       []string{"GO_WANT_CODEX_HELPER=1"},
		InitTimeout:    5 * time.Second,
		RequestTimeout: 5 * time.Second,
	})
	defer drv.Shutdown(context.Background())

	ctx := context.Background()
	policy := config.CLIPolicy{DefaultPermission: "default", AllowFullAccess: true}

	// Explicit beforeTurnID revert succeeds.
	if err := drv.RevertSession(ctx, "thr-1", "/tmp/proj", "turn-1", -1, policy); err != nil {
		t.Fatalf("RevertSession explicit turnID: %v", err)
	}
	// Fallback turn index resolution via thread/turns/list succeeds.
	if err := drv.RevertSession(ctx, "thr-1", "/tmp/proj", "", 2, policy); err != nil {
		t.Fatalf("RevertSession index lookup: %v", err)
	}

	// Tail fork omits lastTurnId.
	tailForkID, err := drv.ForkSession(ctx, "thr-1", "/tmp/proj", "", -1, policy)
	if err != nil || tailForkID != "thr-1-fork" {
		t.Fatalf("tail ForkSession: id=%q err=%v", tailForkID, err)
	}
	// Mid-history fork resolves turn index and passes lastTurnId.
	midForkID, err := drv.ForkSession(ctx, "thr-1", "/tmp/proj", "", 1, policy)
	if err != nil || midForkID != "thr-1-fork-turn-1" {
		t.Fatalf("mid ForkSession: id=%q err=%v", midForkID, err)
	}
}

func TestCodexDriverSuppressesTrailingUpdatesAfterCancelOrIdle(t *testing.T) {
	drv := NewCodexDriver(CodexDriverOptions{})
	defer drv.Shutdown(context.Background())

	var mu sync.Mutex
	var deltas []string
	var activities []protocol.LiveActivity
	var finished []error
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
		OnTurnFinished: func(_ SessionKey, outcome protocol.TurnOutcome) {
			mu.Lock()
			if outcome.Error != "" {
				finished = append(finished, errors.New(outcome.Error))
			} else {
				finished = append(finished, nil)
			}
			mu.Unlock()
		},
	})

	drv.mu.Lock()
	drv.threads["thr-cancel"] = &codexThreadMeta{
		threadID:     "thr-cancel",
		turnActive:   true,
		activeTurnID: "turn-1",
	}
	drv.threads["thr-idle"] = &codexThreadMeta{
		threadID: "thr-idle",
	}
	drv.mu.Unlock()

	// Active turn forwards delta and activity normally.
	drv.handleNotification("item/agentMessage/delta", json.RawMessage(`{"threadId":"thr-cancel","turnId":"turn-1","delta":"ok"}`))
	drv.handleNotification("item/started", json.RawMessage(`{"threadId":"thr-cancel","turnId":"turn-1","item":{"type":"reasoning"}}`))

	// Simulate CancelTurn state transition (clears activeTurnID/turnActive, records cancelledTurnID).
	drv.mu.Lock()
	drv.threads["thr-cancel"].activeTurnID = ""
	drv.threads["thr-cancel"].turnActive = false
	drv.threads["thr-cancel"].cancelledTurnID = "turn-1"
	drv.mu.Unlock()

	// Trailing notifications for cancelled or idle threads must be suppressed.
	for _, tid := range []string{"thr-cancel", "thr-idle"} {
		drv.handleNotification("item/agentMessage/delta", json.RawMessage(`{"threadId":"`+tid+`","turnId":"turn-1","delta":"stale"}`))
		drv.handleNotification("item/started", json.RawMessage(`{"threadId":"`+tid+`","turnId":"turn-1","item":{"type":"commandExecution","command":"ls"}}`))
		drv.handleNotification("error", json.RawMessage(`{"threadId":"`+tid+`","turnId":"turn-1","willRetry":true,"message":"EOF"}`))
	}

	// Trailing interaction request on an inactive/cancelled or closed thread returns immediately without blocking.
	if _, ok := drv.waitInteraction(context.Background(), "thr-cancel", "item/commandExecution/requestApproval", nil, protocol.PendingInteraction{}); ok {
		t.Fatalf("expected waitInteraction to reject trailing interaction on cancelled thread")
	}
	if _, ok := drv.waitInteraction(context.Background(), "thr-closed", "item/commandExecution/requestApproval", nil, protocol.PendingInteraction{}); ok {
		t.Fatalf("expected waitInteraction to reject trailing interaction on closed thread")
	}

	// turn/completed for the cancelled turn must finish with nil error even if status=failed.
	drv.handleNotification("turn/completed", json.RawMessage(`{"threadId":"thr-cancel","turn":{"id":"turn-1","status":"failed","error":{"message":"interrupted"}}}`))

	// Cancelling while turn/start is in flight (turnActive=true, activeTurnID="") records pendingCancel
	// so late turn/started does NOT reactivate the turn and trailing deltas remain suppressed.
	drv.markTurnStarting("thr-cancel")
	drv.mu.Lock()
	drv.threads["thr-cancel"].pendingCancel = true
	drv.threads["thr-cancel"].turnActive = false
	drv.mu.Unlock()

	drv.handleNotification("turn/started", json.RawMessage(`{"threadId":"thr-cancel","turn":{"id":"turn-pending"}}`))
	drv.handleNotification("item/agentMessage/delta", json.RawMessage(`{"threadId":"thr-cancel","turnId":"turn-pending","delta":"should-not-emit"}`))
	drv.mu.Lock()
	metaAfterPending := *drv.threads["thr-cancel"]
	drv.mu.Unlock()
	if metaAfterPending.turnActive || metaAfterPending.activeTurnID != "" || metaAfterPending.cancelledTurnID != "turn-pending" {
		t.Fatalf("expected pendingCancel to keep late turn inactive and recorded as cancelled, got %+v", metaAfterPending)
	}
	drv.handleNotification("turn/completed", json.RawMessage(`{"threadId":"thr-cancel","turn":{"id":"turn-pending","status":"interrupted"}}`))

	mu.Lock()
	if len(deltas) != 1 || deltas[0] != "ok" {
		t.Fatalf("expected only pre-cancel delta 'ok', got %+v", deltas)
	}
	if len(activities) != 1 || activities[0].Phase != "thinking" {
		t.Fatalf("expected only pre-cancel thinking activity, got %+v", activities)
	}
	if len(finished) != 2 || finished[0] != nil || finished[1] != nil {
		t.Fatalf("expected clean nil finishes for cancelled turns, got %+v", finished)
	}
	mu.Unlock()

	// Starting a new turn resumes forwarding deltas, while stale turn-1 deltas stay suppressed.
	drv.handleNotification("turn/started", json.RawMessage(`{"threadId":"thr-cancel","turn":{"id":"turn-2"}}`))
	drv.handleNotification("item/agentMessage/delta", json.RawMessage(`{"threadId":"thr-cancel","turnId":"turn-1","delta":"late-turn-1"}`))
	drv.handleNotification("item/agentMessage/delta", json.RawMessage(`{"threadId":"thr-cancel","turnId":"turn-2","delta":"turn-2-ok"}`))

	mu.Lock()
	if len(deltas) != 2 || deltas[1] != "turn-2-ok" {
		t.Fatalf("expected turn-2 delta delivered and late turn-1 delta suppressed, got %+v", deltas)
	}
	mu.Unlock()
}

func TestCodexDriverDynamicEnvProvider(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://stale-host-proxy:2222")
	envLog := filepath.Join(t.TempDir(), "codex-env.jsonl")

	var envMu sync.RWMutex
	curNetCfg := updater.NetworkConfig{
		Mode:            updater.NetworkModeProxy,
		ProxyURL:        "http://127.0.0.1:7890",
		NoProxy:         "internal.corp",
		ApplyToRuntimes: true,
	}

	drv := NewCodexDriver(CodexDriverOptions{
		DefaultBinary: os.Args[0],
		Args:          []string{"-test.run=^TestHelperCodexAppServer$"},
		ExtraEnv:      []string{"GO_WANT_CODEX_HELPER=1", "CODEX_ENV_LOG=" + envLog},
		EnvProvider: func() []string {
			envMu.RLock()
			cfg := curNetCfg
			envMu.RUnlock()
			return config.BuildRuntimeProxyEnv(cfg, "https://hub.example.com")
		},
		InitTimeout:    5 * time.Second,
		RequestTimeout: 5 * time.Second,
	})
	defer drv.Shutdown(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	policy := config.CLIPolicy{DefaultPermission: "workspace-write", AllowFullAccess: true}

	snap1, err := drv.OpenSession(ctx, OpenSessionRequest{ProjectPath: t.TempDir(), CreateNew: true, Policy: policy})
	if err != nil {
		t.Fatalf("OpenSession #1: %v", err)
	}
	if err := drv.CloseSession(ctx, snap1.SessionID); err != nil {
		t.Fatalf("CloseSession #1: %v", err)
	}
	drv.EvictIdleProcess(ctx, 0)

	envMu.Lock()
	curNetCfg = updater.NetworkConfig{
		Mode:            updater.NetworkModeProxy,
		ProxyURL:        "http://127.0.0.1:8888",
		NoProxy:         "next.corp",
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
		t.Fatalf("expected 2 spawned codex env snapshots, got %d (%q)", len(lines), string(raw))
	}
	var first, second map[string]string
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("unmarshal snapshot #1: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("unmarshal snapshot #2: %v", err)
	}

	if first["HTTPS_PROXY"] != "http://127.0.0.1:7890" || first["NO_PROXY"] != "127.0.0.1,localhost,::1,hub.example.com,internal.corp" {
		t.Fatalf("unexpected first codex proxy env: %+v", first)
	}
	if second["HTTPS_PROXY"] != "http://127.0.0.1:8888" || second["ALL_PROXY"] != "http://127.0.0.1:8888" || second["NO_PROXY"] != "127.0.0.1,localhost,::1,hub.example.com,next.corp" {
		t.Fatalf("unexpected second codex proxy env: %+v", second)
	}
}
