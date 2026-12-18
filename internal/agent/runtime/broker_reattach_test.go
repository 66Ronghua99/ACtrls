package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// TestHelperBrokerACP acts as a deterministic fake ACP v1 stdio CLI controlled via prompt commands
// and signal files when GO_WANT_BROKER_ACP_HELPER=1.
func TestHelperBrokerACP(t *testing.T) {
	if os.Getenv("GO_WANT_BROKER_ACP_HELPER") != "1" {
		return
	}

	if pidFile := strings.TrimSpace(os.Getenv("BROKER_ACP_PID_FILE")); pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
	}

	var writeMu sync.Mutex
	writeJSON := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		writeMu.Unlock()
	}

	waitForFile := func(path string) {
		for {
			if _, err := os.Stat(path); err == nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	var seenMu sync.Mutex
	seenReqIDs := make(map[string]bool)
	permRespCh := make(chan json.RawMessage, 4)
	var initParamsMu sync.Mutex
	var lastInitParams json.RawMessage

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	sessionCounter := 0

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
			// Client response to a server-initiated permission request.
			select {
			case permRespCh <- append(json.RawMessage(nil), env.Result...):
			default:
			}
			continue
		}

		// Verify client JSON-RPC request IDs never collide across restarts.
		if hasNonNullID(env.ID) {
			key := canonicalJSONID(env.ID)
			seenMu.Lock()
			dup := seenReqIDs[key]
			seenReqIDs[key] = true
			seenMu.Unlock()
			if dup {
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(env.ID),
					"error": map[string]any{
						"code":    -32001,
						"message": "duplicate jsonrpc request id: " + key,
					},
				})
				continue
			}
		}

		switch env.Method {
		case "initialize":
			initParamsMu.Lock()
			lastInitParams = append(json.RawMessage(nil), env.Params...)
			initParamsMu.Unlock()
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result": map[string]any{
					"protocolVersion": 1,
					"agentCapabilities": map[string]any{
						"loadSession": true,
						"promptCapabilities": map[string]any{
							"image":           true,
							"embeddedContext": true,
						},
					},
				},
			})

		case "session/new":
			sessionCounter++
			prefix := "acp-broker-sess-"
			if strings.HasSuffix(os.Getenv("HYDRA_SOCK"), "run.sock") {
				prefix = "bot-acp-broker-sess-"
			}
			sid := fmt.Sprintf("%s%d", prefix, sessionCounter)
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result": map[string]any{
					"sessionId": sid,
					"configOptions": []map[string]any{
						{
							"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "gemini-4-neon",
							"options": []map[string]any{
								{"value": "gemini-4-neon", "name": "Gemini 4 Neon"},
							},
						},
					},
				},
			})

		case "session/resume", "session/load":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result": map[string]any{
					"sessionId": p.SessionID,
				},
			})

		case "session/close":
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result":  map[string]any{},
			})

		case "session/prompt":
			var p struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(env.Params, &p)
			text := ""
			if len(p.Prompt) > 0 {
				text = strings.TrimSpace(p.Prompt[0].Text)
			}
			reqID := append(json.RawMessage(nil), env.ID...)
			sid := p.SessionID

			go func() {
				switch {
				case strings.HasPrefix(text, "overflow:"):
					// Format: overflow:<releaseFloodPath>|<floodDonePath>|<finishPath>
					parts := strings.Split(strings.TrimPrefix(text, "overflow:"), "|")
					releaseFlood := parts[0]
					floodDone := ""
					finishPath := ""
					if len(parts) > 1 {
						floodDone = parts[1]
					}
					if len(parts) > 2 {
						finishPath = parts[2]
					}
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "part1-"},
							},
						},
					})
					waitForFile(releaseFlood)
					pad := strings.Repeat("x", 960)
					for i := 0; i < 1200; i++ {
						writeJSON(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "agent_message_chunk",
									"content":       map[string]any{"type": "text", "text": fmt.Sprintf("[%d:%s]", i, pad)},
								},
							},
						})
					}
					if floodDone != "" {
						_ = os.WriteFile(floodDone, []byte("flooded"), 0o600)
					}
					if finishPath != "" {
						waitForFile(finishPath)
					}
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result":  map[string]any{"stopReason": "end_turn"},
					})

				case strings.HasPrefix(text, "wait:"):
					// Format: wait:<releasePath>[:<doneMarkerPath>]
					parts := strings.SplitN(strings.TrimPrefix(text, "wait:"), "|", 2)
					releasePath := parts[0]
					donePath := ""
					if len(parts) > 1 {
						donePath = parts[1]
					}
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "part1-"},
							},
						},
					})
					waitForFile(releasePath)
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "part2"},
							},
						},
					})
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result":  map[string]any{"stopReason": "end_turn"},
					})
					if donePath != "" {
						_ = os.WriteFile(donePath, []byte("done"), 0o600)
					}

				case strings.HasPrefix(text, "env:"):
					outPath := strings.TrimPrefix(text, "env:")
					_ = os.WriteFile(outPath, []byte(fmt.Sprintf("pid=%d\nhydra_sock=%s\nactrl_sock=%s\n", os.Getpid(), os.Getenv("HYDRA_SOCK"), os.Getenv("ACTRL_SOCK"))), 0o600)
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result":  map[string]any{"stopReason": "end_turn"},
					})

				case strings.HasPrefix(text, "perm:"):
					// Format: perm:<optionalWaitBeforePermFile>|<decisionLogFile>[|<permSentMarkerFile>]
					parts := strings.Split(strings.TrimPrefix(text, "perm:"), "|")
					waitBefore := ""
					decisionLog := ""
					permSentMarker := ""
					if len(parts) > 0 {
						waitBefore = parts[0]
					}
					if len(parts) > 1 {
						decisionLog = parts[1]
					}
					if len(parts) > 2 {
						permSentMarker = parts[2]
					}
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "before-perm-"},
							},
						},
					})
					if waitBefore != "" {
						waitForFile(waitBefore)
					}
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      "acp-perm-1",
						"method":  "session/request_permission",
						"params": map[string]any{
							"sessionId": sid,
							"toolCall": map[string]any{
								"toolCallId": "tc-1",
								"title":      "Run shell command",
								"kind":       "execute",
								"rawInput":   map[string]any{"command": "echo hello"},
							},
							"options": []map[string]any{
								{"optionId": "allow-once", "name": "Allow once", "kind": "allow_once"},
								{"optionId": "reject-once", "name": "Reject", "kind": "reject_once"},
							},
						},
					})
					if permSentMarker != "" {
						_ = os.WriteFile(permSentMarker, []byte("sent"), 0o600)
					}
					respRaw := <-permRespCh
					if decisionLog != "" {
						_ = os.WriteFile(decisionLog, respRaw, 0o600)
					}
					var outcome struct {
						Outcome struct {
							Outcome  string `json:"outcome"`
							OptionID string `json:"optionId"`
						} `json:"outcome"`
					}
					_ = json.Unmarshal(respRaw, &outcome)
					if outcome.Outcome.Outcome != "selected" || outcome.Outcome.OptionID != "allow-once" {
						writeJSON(map[string]any{
							"jsonrpc": "2.0",
							"id":      reqID,
							"error": map[string]any{
								"code":    -32002,
								"message": "unexpected permission outcome: " + string(respRaw),
							},
						})
						return
					}
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "approved-done"},
							},
						},
					})
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result":  map[string]any{"stopReason": "end_turn"},
					})

				case strings.HasPrefix(text, "elicit:"):
					// Format: elicit:<decisionLogFile>
					decisionLog := strings.TrimPrefix(text, "elicit:")
					initParamsMu.Lock()
					initRaw := append(json.RawMessage(nil), lastInitParams...)
					initParamsMu.Unlock()
					var initParsed struct {
						ClientCapabilities struct {
							Elicitation struct {
								Form map[string]any `json:"form"`
							} `json:"elicitation"`
						} `json:"clientCapabilities"`
					}
					if err := json.Unmarshal(initRaw, &initParsed); err != nil || initParsed.ClientCapabilities.Elicitation.Form == nil {
						writeJSON(map[string]any{
							"jsonrpc": "2.0",
							"id":      reqID,
							"error": map[string]any{
								"code":    -32003,
								"message": "initialize missing clientCapabilities.elicitation.form: " + string(initRaw),
							},
						})
						return
					}
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      "acp-elicit-req-1",
						"method":  "elicitation/create",
						"params": map[string]any{
							"sessionId": sid,
							"mode":      "form",
							"message":   "Choose deployment target",
							"requestedSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"target": map[string]any{
										"type":  "string",
										"title": "Deployment target",
										"enum":  []string{"staging", "prod"},
									},
								},
								"required": []string{"target"},
							},
						},
					})
					respRaw := <-permRespCh
					if decisionLog != "" {
						_ = os.WriteFile(decisionLog, respRaw, 0o600)
					}
					var elicitResp struct {
						Action  string         `json:"action"`
						Content map[string]any `json:"content"`
					}
					_ = json.Unmarshal(respRaw, &elicitResp)
					if elicitResp.Action != "accept" || elicitResp.Content["target"] != "staging" {
						writeJSON(map[string]any{
							"jsonrpc": "2.0",
							"id":      reqID,
							"error": map[string]any{
								"code":    -32004,
								"message": "unexpected elicitation response: " + string(respRaw),
							},
						})
						return
					}
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result":  map[string]any{"stopReason": "end_turn"},
					})

				case strings.HasPrefix(text, "holdburst:"):
					// Format: holdburst:<burstReleaseFile>|<burstDoneMarker>|<finishReleaseFile>|<count>
					parts := strings.Split(strings.TrimPrefix(text, "holdburst:"), "|")
					burstRelease := parts[0]
					burstDone := parts[1]
					finishRelease := parts[2]
					count, _ := strconv.Atoi(parts[3])
					if count <= 0 {
						count = 40
					}
					waitForFile(burstRelease)
					for i := 0; i < count; i++ {
						writeJSON(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "agent_message_chunk",
									"content":       map[string]any{"type": "text", "text": fmt.Sprintf("b%d-", i)},
								},
							},
						})
					}
					if burstDone != "" {
						_ = os.WriteFile(burstDone, []byte("burst-done"), 0o600)
					}
					waitForFile(finishRelease)
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result":  map[string]any{"stopReason": "end_turn"},
					})

				case strings.HasPrefix(text, "crash:"):
					triggerFile := strings.TrimPrefix(text, "crash:")
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "crashing-soon"},
							},
						},
					})
					waitForFile(triggerFile)
					fmt.Fprintln(os.Stderr, "simulated fatal crash while disconnected")
					os.Exit(2)

				default:
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "echo:" + text},
							},
						},
					})
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result":  map[string]any{"stopReason": "end_turn"},
					})
				}
			}()
		}
	}
	os.Exit(0)
}

// TestHelperBrokerCodex acts as a deterministic fake `codex app-server --stdio` CLI
// when GO_WANT_BROKER_CODEX_HELPER=1.
func TestHelperBrokerCodex(t *testing.T) {
	if os.Getenv("GO_WANT_BROKER_CODEX_HELPER") != "1" {
		return
	}

	if pidFile := strings.TrimSpace(os.Getenv("BROKER_CODEX_PID_FILE")); pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
	}

	var writeMu sync.Mutex
	writeJSON := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		writeMu.Unlock()
	}

	var seenMu sync.Mutex
	seenReqIDs := make(map[string]bool)
	approvalCh := make(chan json.RawMessage, 4)

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	threadCounter := 0
	turnCounter := 0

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
			case approvalCh <- append(json.RawMessage(nil), env.Result...):
			default:
			}
			continue
		}

		if hasNonNullID(env.ID) {
			key := canonicalJSONID(env.ID)
			seenMu.Lock()
			dup := seenReqIDs[key]
			seenReqIDs[key] = true
			seenMu.Unlock()
			if dup {
				writeJSON(map[string]any{
					"id": json.RawMessage(env.ID),
					"error": map[string]any{
						"code":    -32001,
						"message": "duplicate jsonrpc request id: " + key,
					},
				})
				continue
			}
		}

		switch env.Method {
		case "initialize":
			writeJSON(map[string]any{
				"id":     json.RawMessage(env.ID),
				"result": map[string]any{"userAgent": "codex-broker-helper/1.0"},
			})
		case "initialized":
		case "model/list":
			writeJSON(map[string]any{
				"id": json.RawMessage(env.ID),
				"result": map[string]any{
					"data": []map[string]any{
						{
							"id": "gpt-6.2-sol", "model": "gpt-6.2-sol", "displayName": "GPT-6.2-Sol",
							"isDefault": true, "defaultReasoningEffort": "medium",
							"supportedReasoningEfforts": []map[string]any{
								{"reasoningEffort": "medium"},
								{"reasoningEffort": "high"},
							},
						},
					},
				},
			})
		case "skills/list":
			writeJSON(map[string]any{
				"id": json.RawMessage(env.ID),
				"result": map[string]any{
					"data": []map[string]any{
						{
							"skills": []map[string]any{
								{
									"name":        "deploy-check",
									"path":        "/skills/deploy-check/SKILL.md",
									"enabled":     true,
									"description": "Verify deploy readiness",
								},
							},
						},
					},
				},
			})
		case "thread/start":
			threadCounter++
			prefix := "codex-broker-thread-"
			if strings.HasSuffix(os.Getenv("HYDRA_SOCK"), "run.sock") {
				prefix = "bot-codex-broker-thread-"
			}
			tid := fmt.Sprintf("%s%d", prefix, threadCounter)
			writeJSON(map[string]any{
				"id": json.RawMessage(env.ID),
				"result": map[string]any{
					"thread":          map[string]any{"id": tid},
					"model":           "gpt-6.2-sol",
					"reasoningEffort": "medium",
				},
			})
		case "thread/unsubscribe":
			writeJSON(map[string]any{
				"id":     json.RawMessage(env.ID),
				"result": map[string]any{},
			})
		case "turn/interrupt":
			writeJSON(map[string]any{
				"id":     json.RawMessage(env.ID),
				"result": map[string]any{},
			})
		case "turn/start":
			var p struct {
				ThreadID string `json:"threadId"`
				Input    []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"input"`
			}
			_ = json.Unmarshal(env.Params, &p)
			turnCounter++
			turnID := fmt.Sprintf("codex-turn-%d", turnCounter)
			text := ""
			if len(p.Input) > 0 {
				text = strings.TrimSpace(p.Input[0].Text)
			}
			if strings.HasPrefix(text, "delay-start-ok:") || strings.HasPrefix(text, "delay-start-err:") {
				isErr := strings.HasPrefix(text, "delay-start-err:")
				spec := strings.TrimPrefix(strings.TrimPrefix(text, "delay-start-ok:"), "delay-start-err:")
				parts := strings.SplitN(spec, "|", 2)
				releasePath := parts[0]
				startedPath := ""
				if len(parts) > 1 {
					startedPath = parts[1]
				}
				rpcIDCopy := append(json.RawMessage(nil), env.ID...)
				tid := p.ThreadID
				go func() {
					if startedPath != "" {
						_ = os.WriteFile(startedPath, []byte("started"), 0o600)
					}
					for {
						if _, err := os.Stat(releasePath); err == nil {
							break
						}
						time.Sleep(10 * time.Millisecond)
					}
					if isErr {
						writeJSON(map[string]any{
							"id": rpcIDCopy,
							"error": map[string]any{
								"code":    -32000,
								"message": "rate limit exceeded",
							},
						})
						return
					}
					writeJSON(map[string]any{
						"id":     rpcIDCopy,
						"result": map[string]any{"turn": map[string]any{"id": turnID}},
					})
					writeJSON(map[string]any{
						"method": "turn/started",
						"params": map[string]any{
							"threadId": tid,
							"turn":     map[string]any{"id": turnID},
						},
					})
					writeJSON(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{
							"threadId": tid,
							"turnId":   turnID,
							"delta":    "delayed-turn-ok",
						},
					})
					writeJSON(map[string]any{
						"method": "turn/completed",
						"params": map[string]any{
							"threadId": tid,
							"turn":     map[string]any{"id": turnID, "status": "completed"},
						},
					})
				}()
				continue
			}
			writeJSON(map[string]any{
				"id":     json.RawMessage(env.ID),
				"result": map[string]any{"turn": map[string]any{"id": turnID}},
			})

			tid := p.ThreadID
			go func() {
				writeJSON(map[string]any{
					"method": "turn/started",
					"params": map[string]any{
						"threadId": tid,
						"turn":     map[string]any{"id": turnID},
					},
				})
				if strings.HasPrefix(text, "wait:") {
					// Format: wait:<releaseFile>|<doneMarker>
					parts := strings.SplitN(strings.TrimPrefix(text, "wait:"), "|", 2)
					releasePath := parts[0]
					donePath := ""
					if len(parts) > 1 {
						donePath = parts[1]
					}
					writeJSON(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{
							"threadId": tid,
							"turnId":   turnID,
							"delta":    "codex-wait-part1-",
						},
					})
					for {
						if _, err := os.Stat(releasePath); err == nil {
							break
						}
						time.Sleep(10 * time.Millisecond)
					}
					writeJSON(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{
							"threadId": tid,
							"turnId":   turnID,
							"delta":    "codex-wait-part2",
						},
					})
					writeJSON(map[string]any{
						"method": "turn/completed",
						"params": map[string]any{
							"threadId": tid,
							"turn":     map[string]any{"id": turnID, "status": "completed"},
						},
					})
					if donePath != "" {
						_ = os.WriteFile(donePath, []byte("done"), 0o600)
					}
					return
				}

				if strings.HasPrefix(text, "approve:") {
					decisionLog := strings.TrimPrefix(text, "approve:")
					writeJSON(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{
							"threadId": tid,
							"turnId":   turnID,
							"delta":    "codex-part1-",
						},
					})
					writeJSON(map[string]any{
						"id":     "codex-approval-1",
						"method": "item/commandExecution/requestApproval",
						"params": map[string]any{
							"threadId": tid,
							"command":  "go test ./...",
							"cwd":      "/tmp",
							"reason":   "Run test suite",
						},
					})
					respRaw := <-approvalCh
					if decisionLog != "" {
						_ = os.WriteFile(decisionLog, respRaw, 0o600)
					}
					var dec struct {
						Decision string `json:"decision"`
					}
					_ = json.Unmarshal(respRaw, &dec)
					if dec.Decision != "accept" {
						writeJSON(map[string]any{
							"method": "turn/completed",
							"params": map[string]any{
								"threadId": tid,
								"turn": map[string]any{
									"id":     turnID,
									"status": "failed",
									"error":  map[string]any{"message": "unexpected decision: " + string(respRaw)},
								},
							},
						})
						return
					}
					writeJSON(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{
							"threadId": tid,
							"turnId":   turnID,
							"delta":    "codex-part2",
						},
					})
					writeJSON(map[string]any{
						"method": "turn/completed",
						"params": map[string]any{
							"threadId": tid,
							"turn":     map[string]any{"id": turnID, "status": "completed"},
						},
					})
					return
				}

				writeJSON(map[string]any{
					"method": "item/agentMessage/delta",
					"params": map[string]any{
						"threadId": tid,
						"turnId":   turnID,
						"delta":    "codex-echo:" + text,
					},
				})
				writeJSON(map[string]any{
					"method": "turn/completed",
					"params": map[string]any{
						"threadId": tid,
						"turn":     map[string]any{"id": turnID, "status": "completed"},
					},
				})
			}()
		}
	}
	os.Exit(0)
}

type brokerTestEnv struct {
	cfgDir    string
	sockPath  string
	lockPath  string
	projDir   string
	acpBin    string
	codexBin  string
	acpPID    string
	codexPID  string
	cfg       *config.Config
	server    *broker.Server
	cancelSrv context.CancelFunc
	srvDone   chan struct{}
}

func startBrokerTestEnv(t *testing.T) *brokerTestEnv {
	t.Helper()
	// Isolate broker tests from inherited Hydra Bot runtime environment variables
	// (e.g. when `go test` runs inside an autonomous Bot session).
	for _, k := range []string{
		"HYDRA_RUNTIME_BROKER_ROLE",
		"HYDRA_RUNTIME_BROKER_SOCK",
		"HYDRA_RUNTIME_BROKER_LOCK",
		"HYDRA_SOCK",
		"ACTRL_SOCK",
	} {
		t.Setenv(k, "")
	}
	// Use a short /tmp path so Unix domain sockets stay well below the macOS 104-byte sun_path limit.
	baseDir, err := os.MkdirTemp("/tmp", "actrl-rt-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(baseDir)
	})

	cfgDir := filepath.Join(baseDir, "cfg")
	projDir := filepath.Join(baseDir, "proj")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatalf("MkdirAll cfgDir: %v", err)
	}
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatalf("MkdirAll projDir: %v", err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	acpPID := filepath.Join(baseDir, "acp.pid")
	codexPID := filepath.Join(baseDir, "codex.pid")

	acpBin := filepath.Join(baseDir, "fake-acp")
	acpScript := fmt.Sprintf("#!/bin/sh\nGO_WANT_BROKER_ACP_HELPER=1 BROKER_ACP_PID_FILE=%q exec %q -test.run=^TestHelperBrokerACP$ -- \"$@\"\n", acpPID, exe)
	if err := os.WriteFile(acpBin, []byte(acpScript), 0o700); err != nil {
		t.Fatalf("write acp wrapper: %v", err)
	}

	codexBin := filepath.Join(baseDir, "fake-codex")
	codexScript := fmt.Sprintf("#!/bin/sh\nGO_WANT_BROKER_CODEX_HELPER=1 BROKER_CODEX_PID_FILE=%q exec %q -test.run=^TestHelperBrokerCodex$ -- \"$@\"\n", codexPID, exe)
	if err := os.WriteFile(codexBin, []byte(codexScript), 0o700); err != nil {
		t.Fatalf("write codex wrapper: %v", err)
	}

	cfg := &config.Config{
		MachineID:   "m-broker-test",
		MachineName: "broker-test-host",
		Mode:        config.ModeControl,
		EnabledCLIs: []string{"agy", "codex"},
		CLIPolicies: map[string]config.CLIPolicy{
			"agy":   {DefaultPermission: "default", AllowFullAccess: true, BinaryPath: acpBin},
			"codex": {DefaultPermission: "default", AllowFullAccess: true, BinaryPath: codexBin},
		},
	}
	if err := config.Save(filepath.Join(cfgDir, "config.yaml"), cfg); err != nil {
		t.Fatalf("config.Save: %v", err)
	}

	sockPath := broker.DefaultSocketPath(cfgDir)
	lockPath := broker.DefaultLockPath(cfgDir)

	env := &brokerTestEnv{
		cfgDir:   cfgDir,
		sockPath: sockPath,
		lockPath: lockPath,
		projDir:  projDir,
		acpBin:   acpBin,
		codexBin: codexBin,
		acpPID:   acpPID,
		codexPID: codexPID,
		cfg:      cfg,
	}
	env.startServer(t)
	return env
}

func (e *brokerTestEnv) startServer(t *testing.T) {
	t.Helper()
	srv, err := broker.NewServer(broker.Options{
		ConfigDir:      e.cfgDir,
		SocketPath:     e.sockPath,
		LockPath:       e.lockPath,
		IdleExitTTL:    30 * time.Second,
		OrphanEvictTTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("broker.NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})
	go func() {
		_ = srv.Serve(ctx)
		close(doneCh)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(e.sockPath); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := os.Stat(e.sockPath); err != nil {
		cancel()
		<-doneCh
		t.Fatalf("broker socket did not appear at %s: %v", e.sockPath, err)
	}

	e.server = srv
	e.cancelSrv = cancel
	e.srvDone = doneCh
	t.Cleanup(func() {
		cancel()
		select {
		case <-doneCh:
		case <-time.After(5 * time.Second):
		}
	})
}

func (e *brokerTestEnv) newManager(cb ManagerCallbacks) *Manager {
	acpDrv := NewACPDriver(ACPDriverOptions{
		AgentType:      "agy",
		DefaultBinary:  e.acpBin,
		InitTimeout:    15 * time.Second,
		RequestTimeout: 15 * time.Second,
	})
	codexDrv := NewCodexDriver(CodexDriverOptions{
		DefaultBinary:  e.codexBin,
		InitTimeout:    15 * time.Second,
		RequestTimeout: 15 * time.Second,
	})
	mgr := NewManager(e.cfg, nil, []Driver{acpDrv, codexDrv}, cb)
	mgr.streamThrottle = 5 * time.Millisecond
	mgr.SetBrokerConfig(broker.SpawnOptions{
		ConfigDir:  e.cfgDir,
		SocketPath: e.sockPath,
		LockPath:   e.lockPath,
	})
	return mgr
}

func readPIDFile(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid file %s: %v", path, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid pid in %s: %q (%v)", path, string(b), err)
	}
	return pid
}

func processAlive(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}

func waitFileExists(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for file %s", path)
}

func TestACPMidTurnRestartCompletesAfterReattach(t *testing.T) {
	env := startBrokerTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	part1Seen := make(chan uint64, 1)
	mgr1 := env.newManager(ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			if strings.Contains(ev.StreamingMarkdown, "part1-") {
				select {
				case part1Seen <- ev.LiveRevision:
				default:
				}
			}
		},
	})

	releaseFile := filepath.Join(env.cfgDir, "release-after-reattach")
	sid, _, rpcErr := mgr1.CreateSession(ctx, "agy", env.projDir, PromptInput{Text: "wait:" + releaseFile}, ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("CreateSession: %v", rpcErr)
	}

	var revBefore uint64
	select {
	case revBefore = <-part1Seen:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for part1- delta on mgr1")
	}

	pidBefore := readPIDFile(t, env.acpPID)
	if !processAlive(pidBefore) {
		t.Fatalf("expected ACP CLI pid %d to be alive before detach", pidBefore)
	}

	// Simulate agent-server graceful hot-reload detach.
	mgr1.Detach()

	if !processAlive(pidBefore) {
		t.Fatalf("expected ACP CLI pid %d to survive mgr1.Detach()", pidBefore)
	}

	// Start fresh Manager (simulating restarted agent-server).
	var liveMu sync.Mutex
	var liveSnapshots []string
	var liveRevisions []uint64
	var sessionUpdatedCount int
	mgr2 := env.newManager(ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			liveMu.Lock()
			liveRevisions = append(liveRevisions, ev.LiveRevision)
			if ev.StreamingMarkdown != "" {
				liveSnapshots = append(liveSnapshots, ev.StreamingMarkdown)
			}
			liveMu.Unlock()
		},
		OnSessionUpdated: func(_ context.Context, _, _ string) {
			liveMu.Lock()
			sessionUpdatedCount++
			liveMu.Unlock()
		},
	})
	defer mgr2.Shutdown(context.Background())

	if err := mgr2.AttachExisting(ctx); err != nil {
		t.Fatalf("mgr2.AttachExisting: %v", err)
	}
	if !mgr2.HasLiveSession("agy", sid) {
		t.Fatalf("expected mgr2.HasLiveSession(agy, %s) == true after AttachExisting", sid)
	}
	if !mgr2.IsSessionBusy("agy", sid) {
		t.Fatalf("expected reattached ACP session %s to be busy mid-turn", sid)
	}
	restoredLive, rpcErr := mgr2.GetSessionLiveState(ctx, "agy", sid, env.projDir, false)
	if rpcErr != nil {
		t.Fatalf("mgr2.GetSessionLiveState after AttachExisting: %v", rpcErr)
	}
	if !strings.Contains(restoredLive.StreamingMarkdown, "part1-") {
		t.Fatalf("expected restored active-turn snapshot to preserve part1- before ReplayBuffered, got %q", restoredLive.StreamingMarkdown)
	}
	if restoredLive.LiveRevision < revBefore {
		t.Fatalf("expected restored LiveRevision (%d) >= pre-detach rev (%d)", restoredLive.LiveRevision, revBefore)
	}

	turnDoneCh := make(chan error, 2)
	mgr2.AddTurnFinishedListener(func(key SessionKey, err error) {
		if key.AgentType == "agy" && key.SessionID == sid {
			turnDoneCh <- err
		}
	})

	mgr2.ReplayBuffered(ctx)

	// Release fake-ACP to finish the in-flight turn after reattach.
	if err := os.WriteFile(releaseFile, []byte("go"), 0o600); err != nil {
		t.Fatalf("write releaseFile: %v", err)
	}

	select {
	case err := <-turnDoneCh:
		if err != nil {
			t.Fatalf("reattached ACP turn finished with error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for reattached ACP turn to finish")
	}

	if mgr2.IsSessionBusy("agy", sid) {
		t.Fatalf("expected session %s to become idle after turn completion", sid)
	}

	pidAfter := readPIDFile(t, env.acpPID)
	if pidAfter != pidBefore {
		t.Fatalf("ACP CLI PID changed across restart: before=%d after=%d", pidBefore, pidAfter)
	}

	liveMu.Lock()
	joined := strings.Join(liveSnapshots, "|")
	revs := append([]uint64(nil), liveRevisions...)
	updCount := sessionUpdatedCount
	liveMu.Unlock()
	if !strings.Contains(joined, "part1-part2") {
		t.Fatalf("expected mgr2 to recover complete part1-part2 streaming content, got %q", joined)
	}
	if len(revs) == 0 || revs[0] <= revBefore {
		t.Fatalf("expected monotonic LiveRevision > %d after reattach, got %v", revBefore, revs)
	}
	for i := 1; i < len(revs); i++ {
		if revs[i] < revs[i-1] {
			t.Fatalf("expected non-decreasing LiveRevision sequence after reattach, got %v", revs)
		}
	}
	if updCount == 0 {
		t.Fatalf("expected OnSessionUpdated to be invoked")
	}

	// Send a follow-up prompt on mgr2 to verify nextIDFloor avoids JSON-RPC ID collision.
	if rpcErr := mgr2.SendPrompt(ctx, "agy", sid, env.projDir, PromptInput{Text: "followup"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("mgr2.SendPrompt follow-up: %v", rpcErr)
	}
	select {
	case err := <-turnDoneCh:
		if err != nil {
			t.Fatalf("follow-up ACP turn failed (possible RPC ID collision): %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for follow-up ACP turn")
	}
}

func TestACPMidTurnRestartCompletesDuringDisconnect(t *testing.T) {
	env := startBrokerTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	part1Seen := make(chan uint64, 1)
	mgr1 := env.newManager(ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			if strings.Contains(ev.StreamingMarkdown, "part1-") {
				select {
				case part1Seen <- ev.LiveRevision:
				default:
				}
			}
		},
	})

	releaseFile := filepath.Join(env.cfgDir, "release-during-disconnect")
	doneFile := filepath.Join(env.cfgDir, "done-during-disconnect")
	sid, _, rpcErr := mgr1.CreateSession(ctx, "agy", env.projDir, PromptInput{Text: "wait:" + releaseFile + "|" + doneFile}, ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("CreateSession: %v", rpcErr)
	}

	var revBefore uint64
	select {
	case revBefore = <-part1Seen:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for part1- delta on mgr1")
	}

	// Detach BEFORE the turn completes.
	mgr1.Detach()

	// Complete the turn while NO agent-server is attached to the broker.
	if err := os.WriteFile(releaseFile, []byte("go"), 0o600); err != nil {
		t.Fatalf("write releaseFile: %v", err)
	}
	waitFileExists(t, doneFile, 5*time.Second)
	// Allow broker stdoutLoop to ingest the final lines before mgr2 dials.
	time.Sleep(50 * time.Millisecond)

	var deltaMu sync.Mutex
	var sawFull bool
	var maxRev uint64
	mgr2 := env.newManager(ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			deltaMu.Lock()
			if ev.LiveRevision > maxRev {
				maxRev = ev.LiveRevision
			}
			if strings.Contains(ev.StreamingMarkdown, "part1-part2") {
				sawFull = true
			}
			deltaMu.Unlock()
		},
	})
	defer mgr2.Shutdown(context.Background())

	if err := mgr2.AttachExisting(ctx); err != nil {
		t.Fatalf("mgr2.AttachExisting: %v", err)
	}
	if !mgr2.HasLiveSession("agy", sid) {
		t.Fatalf("expected mgr2.HasLiveSession(agy, %s) == true", sid)
	}
	restoredLive, rpcErr := mgr2.GetSessionLiveState(ctx, "agy", sid, env.projDir, false)
	if rpcErr != nil {
		t.Fatalf("mgr2.GetSessionLiveState: %v", rpcErr)
	}
	if !strings.Contains(restoredLive.StreamingMarkdown, "part1-") {
		t.Fatalf("expected restored part1- before ReplayBuffered, got %q", restoredLive.StreamingMarkdown)
	}

	// Register TurnFinished listener AFTER AttachExisting and BEFORE ReplayBuffered (TaskHub startup order).
	turnDoneCh := make(chan error, 2)
	mgr2.AddTurnFinishedListener(func(key SessionKey, err error) {
		if key.AgentType == "agy" && key.SessionID == sid {
			turnDoneCh <- err
		}
	})

	mgr2.ReplayBuffered(ctx)

	select {
	case err := <-turnDoneCh:
		if err != nil {
			t.Fatalf("buffered ACP turn completion returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for buffered ACP turn completion during ReplayBuffered")
	}

	deltaMu.Lock()
	gotFull := sawFull
	gotMaxRev := maxRev
	deltaMu.Unlock()
	if !gotFull {
		t.Fatalf("expected mgr2 to recover complete part1-part2 streaming content during ReplayBuffered")
	}
	if gotMaxRev <= revBefore {
		t.Fatalf("expected monotonic LiveRevision > %d after reattach, got %d", revBefore, gotMaxRev)
	}
	if mgr2.IsSessionBusy("agy", sid) {
		t.Fatalf("expected session %s to be idle after replaying completion", sid)
	}
}

func TestACPPendingPermissionRequestSurvivesRestart(t *testing.T) {
	t.Run("arrives_before_detach", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		req1Ch := make(chan protocol.PendingInteraction, 2)
		mgr1 := env.newManager(ManagerCallbacks{})
		mgr1.AddInteractionRequestedListener(func(_ SessionKey, item protocol.PendingInteraction) {
			req1Ch <- item
		})

		decisionLog := filepath.Join(env.cfgDir, "acp-perm-decision-before.json")
		sid, _, rpcErr := mgr1.CreateSession(ctx, "agy", env.projDir, PromptInput{Text: "perm:|" + decisionLog}, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("CreateSession: %v", rpcErr)
		}

		select {
		case <-req1Ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for permission request on mgr1")
		}

		// Detach WITHOUT answering the pending permission request.
		// Must NOT send a cancellation response to the detached CLI.
		mgr1.Detach()
		if _, err := os.Stat(decisionLog); err == nil {
			t.Fatalf("Detach() must not send a cancellation response to CLI stdin")
		}

		mgr2 := env.newManager(ManagerCallbacks{})
		defer mgr2.Shutdown(context.Background())

		if err := mgr2.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr2.AttachExisting: %v", err)
		}

		req2Ch := make(chan protocol.PendingInteraction, 4)
		turnDoneCh := make(chan error, 2)
		mgr2.AddInteractionRequestedListener(func(key SessionKey, item protocol.PendingInteraction) {
			if key.AgentType == "agy" && key.SessionID == sid {
				req2Ch <- item
			}
		})
		mgr2.AddTurnFinishedListener(func(key SessionKey, err error) {
			if key.AgentType == "agy" && key.SessionID == sid {
				turnDoneCh <- err
			}
		})

		mgr2.ReplayBuffered(ctx)

		var item protocol.PendingInteraction
		select {
		case item = <-req2Ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for replayed ACP permission request on mgr2")
		}

		// Ensure no duplicate interaction is emitted.
		select {
		case dup := <-req2Ch:
			t.Fatalf("unexpected duplicate ACP permission request: %+v", dup)
		case <-time.After(100 * time.Millisecond):
		}

		if rpcErr := mgr2.RespondInteraction(ctx, "agy", sid, InteractionResponse{
			InteractionID: item.InteractionID,
			Decision:      "allow-once",
		}); rpcErr != nil {
			t.Fatalf("mgr2.RespondInteraction: %v", rpcErr)
		}

		select {
		case err := <-turnDoneCh:
			if err != nil {
				t.Fatalf("ACP turn failed after approving replayed permission: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for ACP turn completion after approval")
		}
	})

	t.Run("arrives_during_disconnect_deduplicated", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		beforePermSeen := make(chan struct{}, 1)
		mgr1 := env.newManager(ManagerCallbacks{
			OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
				if strings.Contains(ev.StreamingMarkdown, "before-perm-") {
					select {
					case beforePermSeen <- struct{}{}:
					default:
					}
				}
			},
		})

		triggerPerm := filepath.Join(env.cfgDir, "trigger-perm-during-disconnect")
		decisionLog := filepath.Join(env.cfgDir, "acp-perm-decision-during.json")
		permSentMarker := filepath.Join(env.cfgDir, "acp-perm-sent-during")
		sid, _, rpcErr := mgr1.CreateSession(ctx, "agy", env.projDir, PromptInput{Text: "perm:" + triggerPerm + "|" + decisionLog + "|" + permSentMarker}, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("CreateSession: %v", rpcErr)
		}

		select {
		case <-beforePermSeen:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for before-perm- delta on mgr1")
		}

		mgr1.Detach()

		// Trigger permission request while disconnected (lands in BOTH ring buffer and PendingServerRequests).
		if err := os.WriteFile(triggerPerm, []byte("go"), 0o600); err != nil {
			t.Fatalf("write triggerPerm: %v", err)
		}
		waitFileExists(t, permSentMarker, 5*time.Second)
		time.Sleep(30 * time.Millisecond)

		mgr2 := env.newManager(ManagerCallbacks{})
		defer mgr2.Shutdown(context.Background())

		if err := mgr2.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr2.AttachExisting: %v", err)
		}

		req2Ch := make(chan protocol.PendingInteraction, 4)
		turnDoneCh := make(chan error, 2)
		mgr2.AddInteractionRequestedListener(func(key SessionKey, item protocol.PendingInteraction) {
			if key.AgentType == "agy" && key.SessionID == sid {
				req2Ch <- item
			}
		})
		mgr2.AddTurnFinishedListener(func(key SessionKey, err error) {
			if key.AgentType == "agy" && key.SessionID == sid {
				turnDoneCh <- err
			}
		})

		mgr2.ReplayBuffered(ctx)

		var item protocol.PendingInteraction
		select {
		case item = <-req2Ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for replayed permission request")
		}

		select {
		case dup := <-req2Ch:
			t.Fatalf("duplicate permission request emitted despite deduplication: %+v", dup)
		case <-time.After(100 * time.Millisecond):
		}

		if rpcErr := mgr2.RespondInteraction(ctx, "agy", sid, InteractionResponse{
			InteractionID: item.InteractionID,
			Decision:      "allow-once",
		}); rpcErr != nil {
			t.Fatalf("mgr2.RespondInteraction: %v", rpcErr)
		}

		select {
		case err := <-turnDoneCh:
			if err != nil {
				t.Fatalf("ACP turn failed after approval: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for ACP turn completion")
		}
	})
}

func TestCodexMidTurnRestartAndApprovalSurvives(t *testing.T) {
	env := startBrokerTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	req1Ch := make(chan protocol.PendingInteraction, 2)
	mgr1 := env.newManager(ManagerCallbacks{})
	mgr1.AddInteractionRequestedListener(func(_ SessionKey, item protocol.PendingInteraction) {
		req1Ch <- item
	})

	decisionLog := filepath.Join(env.cfgDir, "codex-decision.json")
	tid, _, rpcErr := mgr1.CreateSession(ctx, "codex", env.projDir, PromptInput{Text: "approve:" + decisionLog}, ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("CreateSession(codex): %v", rpcErr)
	}

	select {
	case <-req1Ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Codex command approval request on mgr1")
	}

	pidBefore := readPIDFile(t, env.codexPID)
	if !processAlive(pidBefore) {
		t.Fatalf("expected Codex CLI pid %d to be alive", pidBefore)
	}

	// Detach mid-turn while approval is pending.
	mgr1.Detach()
	if !processAlive(pidBefore) {
		t.Fatalf("expected Codex CLI pid %d to survive Detach()", pidBefore)
	}
	if _, err := os.Stat(decisionLog); err == nil {
		t.Fatalf("Detach() must not send cancel decision to Codex stdin")
	}

	var deltaMu sync.Mutex
	var deltas []string
	mgr2 := env.newManager(ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			if ev.StreamingMarkdown != "" {
				deltaMu.Lock()
				deltas = append(deltas, ev.StreamingMarkdown)
				deltaMu.Unlock()
			}
		},
	})
	defer mgr2.Shutdown(context.Background())

	if err := mgr2.AttachExisting(ctx); err != nil {
		t.Fatalf("mgr2.AttachExisting: %v", err)
	}
	if !mgr2.HasLiveSession("codex", tid) {
		t.Fatalf("expected mgr2.HasLiveSession(codex, %s) == true", tid)
	}
	if !mgr2.IsSessionBusy("codex", tid) {
		t.Fatalf("expected reattached Codex thread %s to be busy", tid)
	}

	req2Ch := make(chan protocol.PendingInteraction, 4)
	turnDoneCh := make(chan error, 2)
	mgr2.AddInteractionRequestedListener(func(key SessionKey, item protocol.PendingInteraction) {
		if key.AgentType == "codex" && key.SessionID == tid {
			req2Ch <- item
		}
	})
	mgr2.AddTurnFinishedListener(func(key SessionKey, err error) {
		if key.AgentType == "codex" && key.SessionID == tid {
			turnDoneCh <- err
		}
	})

	mgr2.ReplayBuffered(ctx)

	var item protocol.PendingInteraction
	select {
	case item = <-req2Ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for replayed Codex approval request on mgr2")
	}

	select {
	case dup := <-req2Ch:
		t.Fatalf("unexpected duplicate Codex approval request: %+v", dup)
	case <-time.After(100 * time.Millisecond):
	}

	if rpcErr := mgr2.RespondInteraction(ctx, "codex", tid, InteractionResponse{
		InteractionID: item.InteractionID,
		Decision:      "accept",
	}); rpcErr != nil {
		t.Fatalf("mgr2.RespondInteraction(codex): %v", rpcErr)
	}

	select {
	case err := <-turnDoneCh:
		if err != nil {
			t.Fatalf("Codex turn finished with error after approval: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Codex turn completion")
	}

	deltaMu.Lock()
	joined := strings.Join(deltas, "|")
	deltaMu.Unlock()
	if !strings.Contains(joined, "codex-part2") {
		t.Fatalf("expected mgr2 to receive codex-part2 delta, got %q", joined)
	}

	pidAfter := readPIDFile(t, env.codexPID)
	if pidAfter != pidBefore {
		t.Fatalf("Codex CLI PID changed across restart: before=%d after=%d", pidBefore, pidAfter)
	}

	// Follow-up turn on mgr2 verifies NextRPCIDFloor and continued Codex interactivity.
	if rpcErr := mgr2.SendPrompt(ctx, "codex", tid, env.projDir, PromptInput{Text: "after-reattach"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("mgr2.SendPrompt(codex follow-up): %v", rpcErr)
	}
	select {
	case err := <-turnDoneCh:
		if err != nil {
			t.Fatalf("follow-up Codex turn failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for follow-up Codex turn")
	}
}

func TestBrokerAttachExistingDoesNotSpawnWhenAbsent(t *testing.T) {
	baseDir, err := os.MkdirTemp("/tmp", "actrl-nobrk-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(baseDir) })

	sockPath := filepath.Join(baseDir, "missing.sock")
	cfg := &config.Config{MachineID: "m-absent", Mode: config.ModeControl}
	mgr := NewManager(cfg, nil, []Driver{
		NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "/nonexistent"}),
	}, ManagerCallbacks{})
	mgr.SetBrokerConfig(broker.SpawnOptions{
		ConfigDir:  baseDir,
		SocketPath: sockPath,
		LockPath:   filepath.Join(baseDir, "missing.lock"),
		Executable: "/nonexistent-binary-must-not-be-invoked",
	})

	if err := mgr.AttachExisting(context.Background()); err != nil {
		t.Fatalf("AttachExisting with absent broker should return nil, got: %v", err)
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("AttachExisting must not spawn broker or create socket %s", sockPath)
	}
	mgr.Detach()
}

func TestBrokerTombstoneAndKillAllAndDisconnectRecovery(t *testing.T) {
	t.Run("exited_tombstone_during_disconnect", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		deltaSeen := make(chan struct{}, 1)
		mgr1 := env.newManager(ManagerCallbacks{
			OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
				if strings.Contains(ev.StreamingMarkdown, "crashing-soon") {
					select {
					case deltaSeen <- struct{}{}:
					default:
					}
				}
			},
		})

		crashTrigger := filepath.Join(env.cfgDir, "crash-trigger")
		sid, _, rpcErr := mgr1.CreateSession(ctx, "agy", env.projDir, PromptInput{Text: "crash:" + crashTrigger}, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("CreateSession: %v", rpcErr)
		}
		select {
		case <-deltaSeen:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for crashing-soon delta")
		}

		pid := readPIDFile(t, env.acpPID)
		mgr1.Detach()

		// Trigger CLI crash while disconnected so broker records an ExitedTombstone.
		if err := os.WriteFile(crashTrigger, []byte("boom"), 0o600); err != nil {
			t.Fatalf("write crashTrigger: %v", err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && processAlive(pid) {
			time.Sleep(15 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)

		auditCh := make(chan string, 4)
		mgr2 := env.newManager(ManagerCallbacks{
			Audit: func(action, status, detail string) {
				if action == "runtime_process_exit" {
					auditCh <- detail
				}
			},
		})
		defer mgr2.Shutdown(context.Background())

		if err := mgr2.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr2.AttachExisting: %v", err)
		}
		if mgr2.HasLiveSession("agy", sid) {
			t.Fatalf("crashed session %s must not be reported as live", sid)
		}
		mgr2.ReplayBuffered(ctx)

		select {
		case detail := <-auditCh:
			if !strings.Contains(detail, "agy") {
				t.Fatalf("unexpected tombstone audit detail: %q", detail)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for tombstone OnProcessExited audit")
		}
	})

	t.Run("kill_all_terminates_cli_and_clears_sessions", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		mgr := env.newManager(ManagerCallbacks{})
		defer mgr.Shutdown(context.Background())

		sid, _, rpcErr := mgr.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession: %v", rpcErr)
		}
		pid := readPIDFile(t, env.acpPID)
		if !mgr.HasLiveSession("agy", sid) {
			t.Fatalf("expected live session %s before KillAll", sid)
		}

		if err := mgr.KillAll(ctx); err != nil {
			t.Fatalf("KillAll: %v", err)
		}
		if mgr.HasLiveSession("agy", sid) {
			t.Fatalf("expected HasLiveSession == false after KillAll")
		}

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && processAlive(pid) {
			time.Sleep(15 * time.Millisecond)
		}
		if processAlive(pid) {
			t.Fatalf("expected ACP CLI pid %d to be terminated by KillAll", pid)
		}
	})

	t.Run("unexpected_broker_disconnect_triggers_exit_and_recovers", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		exitAuditCh := make(chan string, 2)
		mgr := env.newManager(ManagerCallbacks{
			Audit: func(action, _, detail string) {
				if action == "runtime_process_exit" {
					exitAuditCh <- detail
				}
			},
		})
		defer mgr.Shutdown(context.Background())

		sid, _, rpcErr := mgr.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession: %v", rpcErr)
		}
		if !mgr.HasLiveSession("agy", sid) {
			t.Fatalf("expected live session before broker crash")
		}

		// Simulate unexpected broker crash.
		env.cancelSrv()
		select {
		case <-env.srvDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("broker server did not shut down")
		}

		select {
		case <-exitAuditCh:
		case <-time.After(5 * time.Second):
			t.Fatalf("expected TriggerRemoteExit / OnProcessExited on unexpected broker disconnect")
		}

		if mgr.HasLiveSession("agy", sid) {
			t.Fatalf("expected HasLiveSession == false after unexpected broker disconnect")
		}

		// Restart broker and verify next OpenNewEmptySession transparently reconnects.
		env.startServer(t)
		newSID, _, rpcErr := mgr.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession after broker recovery: %v", rpcErr)
		}
		if !mgr.HasLiveSession("agy", newSID) {
			t.Fatalf("expected new session %s to be live after recovery", newSID)
		}
	})
}

func TestBrokerJSONRPCConnReentrantCloseFromOnExitDoesNotDeadlock(t *testing.T) {
	exitCalled := make(chan struct{}, 1)
	var conn *jsonrpcConn
	conn = newBrokerJSONRPCConn(context.Background(), &broker.Client{}, "agy:", "", 10, rpcHandlers{
		OnExit: func(c *jsonrpcConn, _ error) {
			// Re-entrant Close() from OnExit must return immediately without deadlocking.
			_ = c.Close(context.Background())
			exitCalled <- struct{}{}
		},
	})
	if got := conn.NextID(); got != 11 {
		t.Fatalf("expected NextID() == 11 with floor 10, got %d", got)
	}
	conn.TriggerRemoteExit(fmt.Errorf("simulated remote exit"))
	select {
	case <-exitCalled:
	case <-time.After(2 * time.Second):
		t.Fatalf("re-entrant Close() inside OnExit deadlocked")
	}
}

func TestBrokerReattachHoldWindowDoesNotAutoAckUnreplayedFrames(t *testing.T) {
	env := startBrokerTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	release1 := filepath.Join(env.projDir, "release1.flag")
	done1 := filepath.Join(env.projDir, "done1.flag")
	burstRelease := filepath.Join(env.projDir, "burst-release.flag")
	burstDone := filepath.Join(env.projDir, "burst-done.flag")
	finishRelease := filepath.Join(env.projDir, "finish-release.flag")

	mgr1 := env.newManager(ManagerCallbacks{})
	sid1, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("OpenNewEmptySession sid1: %v", rpcErr)
	}
	sid2, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("OpenNewEmptySession sid2: %v", rpcErr)
	}

	if rpcErr := mgr1.SendPrompt(ctx, "agy", sid1, env.projDir, PromptInput{
		Text: "wait:" + release1 + "|" + done1,
	}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt sid1: %v", rpcErr)
	}
	if rpcErr := mgr1.SendPrompt(ctx, "agy", sid2, env.projDir, PromptInput{
		Text: fmt.Sprintf("holdburst:%s|%s|%s|40", burstRelease, burstDone, finishRelease),
	}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt sid2: %v", rpcErr)
	}

	// Wait until sid1's initial chunk arrives, then detach mgr1.
	waitCondition(t, 5*time.Second, func() bool {
		st, _ := mgr1.GetSessionLiveState(ctx, "agy", sid1, env.projDir, false)
		return st != nil && strings.Contains(st.StreamingMarkdown, "part1-")
	}, "sid1 part1- before detach")

	mgr1.Detach()

	// Complete sid1 while disconnected so its buffered chunk ("part2") and critical
	// session/prompt response sit unacked in the broker buffer.
	if err := os.WriteFile(release1, []byte("go"), 0o600); err != nil {
		t.Fatalf("write release1: %v", err)
	}
	waitFileExists(t, done1, 5*time.Second)

	// Start mgr2 and call AttachExisting (entering the hold window).
	finished := make(map[string]bool)
	streamed := make(map[string]string)
	var finMu sync.Mutex
	mgr2 := env.newManager(ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			if ev.StreamingMarkdown != "" {
				finMu.Lock()
				streamed[ev.SessionID] = ev.StreamingMarkdown
				finMu.Unlock()
			}
		},
		OnTurnFinished: func(_ context.Context, agentType, sessionID string, err error) {
			if err != nil {
				t.Errorf("unexpected turn error for %s/%s: %v", agentType, sessionID, err)
			}
			finMu.Lock()
			finished[sessionID] = true
			finMu.Unlock()
		},
	})
	defer mgr2.Shutdown(context.Background())

	if err := mgr2.AttachExisting(ctx); err != nil {
		t.Fatalf("mgr2.AttachExisting: %v", err)
	}

	// While mgr2 is holding procID (BEFORE ReplayBuffered), trigger 40 live stdout
	// frames (> ackFlushBatchCount=32) and sleep 150ms (> ackFlushInterval=50ms).
	// Auto-ack used to evict sid1's unreplayed chunk + critical response here.
	if err := os.WriteFile(burstRelease, []byte("burst"), 0o600); err != nil {
		t.Fatalf("write burstRelease: %v", err)
	}
	waitFileExists(t, burstDone, 5*time.Second)
	time.Sleep(150 * time.Millisecond)

	// Now replay buffered frames and drain held live frames.
	mgr2.ReplayBuffered(ctx)

	// sid1's disconnected buffered chunk AND critical turn completion must both survive.
	waitCondition(t, 5*time.Second, func() bool {
		finMu.Lock()
		ok := finished[sid1]
		finMu.Unlock()
		return ok
	}, "sid1 critical turn completion replayed after hold window")

	finMu.Lock()
	got1 := streamed[sid1]
	finMu.Unlock()
	if !strings.Contains(got1, "part2") {
		t.Fatalf("expected sid1 buffered chunk part2 to survive hold window, got %q", got1)
	}

	// Verify all 40 held live burst chunks arrived in sid2's live state BEFORE releasing
	// finishRelease (which resets streamingBuf on turn completion).
	waitCondition(t, 5*time.Second, func() bool {
		st2, _ := mgr2.GetSessionLiveState(ctx, "agy", sid2, env.projDir, false)
		return st2 != nil && strings.Contains(st2.StreamingMarkdown, "b0-") && strings.Contains(st2.StreamingMarkdown, "b39-")
	}, "sid2 live burst chunks b0-..b39- in live state")

	// Now complete sid2 cleanly.
	if err := os.WriteFile(finishRelease, []byte("finish"), 0o600); err != nil {
		t.Fatalf("write finishRelease: %v", err)
	}
	waitCondition(t, 5*time.Second, func() bool {
		finMu.Lock()
		ok := finished[sid2]
		finMu.Unlock()
		return ok
	}, "sid2 completion after hold window")
}

func TestBrokerReplaySkipsAlreadyAnsweredServerRequests(t *testing.T) {
	t.Run("acp", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		decisionLog := filepath.Join(env.projDir, "acp-decision.json")
		permSentMarker := filepath.Join(env.projDir, "acp-perm-sent.flag")

		// Dial broker directly with ManualAck=true so the server-initiated request
		// remains in the ring buffer (unacked) even after we answer it on stdin.
		stdoutCh := make(chan string, 64)
		client1, _, err := broker.Dial(ctx, env.sockPath, broker.ClientHandlers{
			ManualAck: true,
			OnStdout: func(_ string, _ uint64, line []byte, _ bool) {
				stdoutCh <- string(line)
			},
		})
		if err != nil {
			t.Fatalf("broker.Dial: %v", err)
		}

		procID := broker.ProcID("agy", "")
		if _, err := client1.EnsureProc(ctx, broker.EnsureProcRequest{
			ProcID:    procID,
			AgentType: "agy",
		}); err != nil {
			t.Fatalf("EnsureProc: %v", err)
		}

		// Initialize + create session.
		if err := client1.SendStdin(procID, []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)); err != nil {
			t.Fatalf("SendStdin initialize: %v", err)
		}
		waitStdoutContains(t, stdoutCh, `"protocolVersion":1`, 5*time.Second)
		if err := client1.SetInitResult(procID, json.RawMessage(`{"protocolVersion":1}`)); err != nil {
			t.Fatalf("SetInitResult: %v", err)
		}
		if err := client1.SendStdin(procID, []byte(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`)); err != nil {
			t.Fatalf("SendStdin session/new: %v", err)
		}
		waitStdoutContains(t, stdoutCh, `"acp-broker-sess-1"`, 5*time.Second)
		if err := client1.UpsertSession(procID, "acp-broker-sess-1", json.RawMessage(`{"session_id":"acp-broker-sess-1","project_path":"/tmp","active_turn":true,"turn_id":"t-1","prompt_rpc_id":3,"config":{"runtime_active":true}}`)); err != nil {
			t.Fatalf("UpsertSession: %v", err)
		}

		// Trigger permission request, wait for it, then answer it WITHOUT acking ring frames.
		promptLine := fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"acp-broker-sess-1","prompt":[{"type":"text","text":"perm:|%s|%s"}]}}`, decisionLog, permSentMarker)
		if err := client1.SendStdin(procID, []byte(promptLine)); err != nil {
			t.Fatalf("SendStdin session/prompt: %v", err)
		}
		waitFileExists(t, permSentMarker, 5*time.Second)
		waitStdoutContains(t, stdoutCh, `"acp-perm-1"`, 5*time.Second)

		// Answer acp-perm-1 on stdin so broker removes it from pendingByKey while leaving it in res.Frames.
		if err := client1.SendStdin(procID, []byte(`{"jsonrpc":"2.0","id":"acp-perm-1","result":{"outcome":{"outcome":"selected","optionId":"allow-once"}}}`)); err != nil {
			t.Fatalf("SendStdin permission response: %v", err)
		}
		waitFileExists(t, decisionLog, 5*time.Second)
		waitStdoutContains(t, stdoutCh, `"end_turn"`, 5*time.Second)

		// Sanity check: broker Replay still contains the answered request in Frames,
		// while PendingServerRequests is empty.
		preReplay, err := client1.Replay(ctx, procID, 0)
		if err != nil {
			t.Fatalf("pre-check Replay: %v", err)
		}
		if len(preReplay.PendingServerRequests) != 0 {
			t.Fatalf("expected 0 pending server requests after answer, got %d", len(preReplay.PendingServerRequests))
		}
		foundInFrames := false
		for _, f := range preReplay.Frames {
			if strings.Contains(string(f.Line), `"acp-perm-1"`) {
				foundInFrames = true
				break
			}
		}
		if !foundInFrames {
			t.Fatalf("expected answered acp-perm-1 frame to still be in unacked res.Frames")
		}
		_ = client1.Close()

		// Attach mgr2 and replay: must NOT emit a ghost approval!
		var interactionCount atomic.Int32
		turnDone := make(chan struct{}, 2)
		mgr2 := env.newManager(ManagerCallbacks{
			OnInteractionRequested: func(_ context.Context, ev protocol.InteractionRequestedEvent) {
				interactionCount.Add(1)
				t.Errorf("unexpected ghost ACP interaction re-emitted: %+v", ev)
			},
			OnTurnFinished: func(_ context.Context, _, sessionID string, _ error) {
				if sessionID == "acp-broker-sess-1" {
					turnDone <- struct{}{}
				}
			},
		})
		defer mgr2.Shutdown(context.Background())

		if err := mgr2.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr2.AttachExisting: %v", err)
		}
		mgr2.ReplayBuffered(ctx)

		select {
		case <-turnDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for replayed ACP turn completion")
		}
		time.Sleep(100 * time.Millisecond)
		if got := interactionCount.Load(); got != 0 {
			t.Fatalf("expected 0 ghost ACP approvals, got %d", got)
		}
	})

	t.Run("codex", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		decisionLog := filepath.Join(env.projDir, "codex-decision.json")
		stdoutCh := make(chan string, 64)
		client1, _, err := broker.Dial(ctx, env.sockPath, broker.ClientHandlers{
			ManualAck: true,
			OnStdout: func(_ string, _ uint64, line []byte, _ bool) {
				stdoutCh <- string(line)
			},
		})
		if err != nil {
			t.Fatalf("broker.Dial: %v", err)
		}

		procID := broker.ProcID("codex", "")
		if _, err := client1.EnsureProc(ctx, broker.EnsureProcRequest{
			ProcID:    procID,
			AgentType: "codex",
		}); err != nil {
			t.Fatalf("EnsureProc: %v", err)
		}
		if err := client1.SendStdin(procID, []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)); err != nil {
			t.Fatalf("SendStdin initialize: %v", err)
		}
		waitStdoutContains(t, stdoutCh, `"codex-broker-helper/1.0"`, 5*time.Second)
		if err := client1.SetInitResult(procID, json.RawMessage(`{"userAgent":"codex-broker-helper/1.0"}`)); err != nil {
			t.Fatalf("SetInitResult: %v", err)
		}
		if err := client1.SendStdin(procID, []byte(`{"jsonrpc":"2.0","id":2,"method":"thread/start","params":{}}`)); err != nil {
			t.Fatalf("SendStdin thread/start: %v", err)
		}
		waitStdoutContains(t, stdoutCh, `"codex-broker-thread-1"`, 5*time.Second)
		if err := client1.UpsertSession(procID, "codex-broker-thread-1", json.RawMessage(`{"thread_id":"codex-broker-thread-1","project_path":"/tmp","active_turn":true,"turn_active":true,"active_turn_id":"codex-turn-1","config":{"runtime_active":true}}`)); err != nil {
			t.Fatalf("UpsertSession: %v", err)
		}

		turnLine := fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"turn/start","params":{"threadId":"codex-broker-thread-1","input":[{"type":"text","text":"approve:%s"}]}}`, decisionLog)
		if err := client1.SendStdin(procID, []byte(turnLine)); err != nil {
			t.Fatalf("SendStdin turn/start: %v", err)
		}
		waitStdoutContains(t, stdoutCh, `"codex-approval-1"`, 5*time.Second)

		// Answer approval on stdin without acking ring frames.
		if err := client1.SendStdin(procID, []byte(`{"jsonrpc":"2.0","id":"codex-approval-1","result":{"decision":"accept"}}`)); err != nil {
			t.Fatalf("SendStdin approval response: %v", err)
		}
		waitFileExists(t, decisionLog, 5*time.Second)
		waitStdoutContains(t, stdoutCh, `"turn/completed"`, 5*time.Second)
		_ = client1.Close()

		var interactionCount atomic.Int32
		turnDone := make(chan struct{}, 2)
		mgr2 := env.newManager(ManagerCallbacks{
			OnInteractionRequested: func(_ context.Context, ev protocol.InteractionRequestedEvent) {
				interactionCount.Add(1)
				t.Errorf("unexpected ghost Codex interaction re-emitted: %+v", ev)
			},
			OnTurnFinished: func(_ context.Context, _, sessionID string, _ error) {
				if sessionID == "codex-broker-thread-1" {
					turnDone <- struct{}{}
				}
			},
		})
		defer mgr2.Shutdown(context.Background())

		if err := mgr2.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr2.AttachExisting: %v", err)
		}
		mgr2.ReplayBuffered(ctx)

		select {
		case <-turnDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for replayed Codex turn completion")
		}
		time.Sleep(100 * time.Millisecond)
		if got := interactionCount.Load(); got != 0 {
			t.Fatalf("expected 0 ghost Codex approvals, got %d", got)
		}
	})
}

func TestBrokerHoldWindowUnblocksPostAttachRPCs(t *testing.T) {
	t.Run("acp_close_session_during_hold_unblocks_and_preserves_unreplayed_frames", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		release1 := filepath.Join(env.projDir, "acp-hold-rel1.flag")
		done1 := filepath.Join(env.projDir, "acp-hold-done1.flag")

		mgr1 := env.newManager(ManagerCallbacks{})
		sid1, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession sid1: %v", rpcErr)
		}
		sid2, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession sid2: %v", rpcErr)
		}
		if rpcErr := mgr1.SendPrompt(ctx, "agy", sid1, env.projDir, PromptInput{
			Text: "wait:" + release1 + "|" + done1,
		}, ConfigPatch{}); rpcErr != nil {
			t.Fatalf("SendPrompt sid1: %v", rpcErr)
		}
		waitCondition(t, 5*time.Second, func() bool {
			st, _ := mgr1.GetSessionLiveState(ctx, "agy", sid1, env.projDir, false)
			return st != nil && strings.Contains(st.StreamingMarkdown, "part1-")
		}, "sid1 part1-")

		mgr1.Detach()

		// Complete sid1 while disconnected so its buffered frames sit in the broker.
		if err := os.WriteFile(release1, []byte("go"), 0o600); err != nil {
			t.Fatalf("write release1: %v", err)
		}
		waitFileExists(t, done1, 5*time.Second)

		turnDone := make(chan string, 4)
		var streamMu sync.Mutex
		streamed := make(map[string]string)
		mgr2 := env.newManager(ManagerCallbacks{
			OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
				if ev.StreamingMarkdown != "" {
					streamMu.Lock()
					streamed[ev.SessionID] = ev.StreamingMarkdown
					streamMu.Unlock()
				}
			},
			OnTurnFinished: func(_ context.Context, _, sessionID string, _ error) {
				turnDone <- sessionID
			},
		})
		defer mgr2.Shutdown(context.Background())

		if err := mgr2.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr2.AttachExisting: %v", err)
		}

		// During the hold window (BEFORE ReplayBuffered), CloseSession(sid2) runs a
		// synchronous session/close RPC. It must complete fast instead of hanging 5s.
		start := time.Now()
		closeCtx, closeCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		mgr2.CloseSession(closeCtx, "agy", sid2)
		closeCancel()
		if elapsed := time.Since(start); elapsed >= 1500*time.Millisecond {
			t.Fatalf("CloseSession during hold window took %v, expected immediate unblock", elapsed)
		}

		// Sleep past ackFlushInterval to verify bypassing did not advance broker Ack either.
		time.Sleep(100 * time.Millisecond)

		// Now replay buffered frames for surviving sid1.
		mgr2.ReplayBuffered(ctx)

		select {
		case gotSID := <-turnDone:
			if gotSID != sid1 {
				t.Fatalf("expected sid1 turn completion, got %q", gotSID)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for sid1 replayed turn completion after hold-window CloseSession")
		}
		streamMu.Lock()
		got := streamed[sid1]
		streamMu.Unlock()
		if !strings.Contains(got, "part2") {
			t.Fatalf("expected sid1 part2 preserved after hold-window CloseSession, got %q", got)
		}
	})

	t.Run("codex_cancel_and_close_during_hold_unblock_without_5s_hang", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		release1 := filepath.Join(env.projDir, "codex-hold-rel1.flag")
		release2 := filepath.Join(env.projDir, "codex-hold-rel2.flag")
		done2 := filepath.Join(env.projDir, "codex-hold-done2.flag")

		mgr1 := env.newManager(ManagerCallbacks{})
		tid1, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "codex", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession tid1: %v", rpcErr)
		}
		tid2, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "codex", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession tid2: %v", rpcErr)
		}
		if rpcErr := mgr1.SendPrompt(ctx, "codex", tid1, env.projDir, PromptInput{
			Text: "wait:" + release1 + "|",
		}, ConfigPatch{}); rpcErr != nil {
			t.Fatalf("SendPrompt tid1: %v", rpcErr)
		}
		if rpcErr := mgr1.SendPrompt(ctx, "codex", tid2, env.projDir, PromptInput{
			Text: "wait:" + release2 + "|" + done2,
		}, ConfigPatch{}); rpcErr != nil {
			t.Fatalf("SendPrompt tid2: %v", rpcErr)
		}
		waitCondition(t, 5*time.Second, func() bool {
			st1, _ := mgr1.GetSessionLiveState(ctx, "codex", tid1, env.projDir, false)
			st2, _ := mgr1.GetSessionLiveState(ctx, "codex", tid2, env.projDir, false)
			return st1 != nil && strings.Contains(st1.StreamingMarkdown, "codex-wait-part1-") &&
				st2 != nil && strings.Contains(st2.StreamingMarkdown, "codex-wait-part1-")
		}, "codex tid1 and tid2 part1")

		mgr1.Detach()

		// Complete tid2 while disconnected so its buffered frames wait in the broker.
		if err := os.WriteFile(release2, []byte("go"), 0o600); err != nil {
			t.Fatalf("write release2: %v", err)
		}
		waitFileExists(t, done2, 5*time.Second)

		turnDone := make(chan string, 4)
		var streamMu sync.Mutex
		streamed := make(map[string]string)
		mgr2 := env.newManager(ManagerCallbacks{
			OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
				if ev.StreamingMarkdown != "" {
					streamMu.Lock()
					streamed[ev.SessionID] = ev.StreamingMarkdown
					streamMu.Unlock()
				}
			},
			OnTurnFinished: func(_ context.Context, _, sessionID string, _ error) {
				turnDone <- sessionID
			},
		})
		defer mgr2.Shutdown(context.Background())

		if err := mgr2.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr2.AttachExisting: %v", err)
		}

		// During the hold window (BEFORE ReplayBuffered), simulate rehydrateSurvivingRuns
		// calling CancelTurn (turn/interrupt) + CloseSession (thread/unsubscribe) on tid1.
		start := time.Now()
		opCtx, opCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		if rpcErr := mgr2.CancelTurn(opCtx, "codex", tid1); rpcErr != nil {
			opCancel()
			t.Fatalf("CancelTurn during hold window failed: %v", rpcErr)
		}
		mgr2.CloseSession(opCtx, "codex", tid1)
		opCancel()
		if elapsed := time.Since(start); elapsed >= 1500*time.Millisecond {
			t.Fatalf("Codex CancelTurn+CloseSession during hold window took %v, expected immediate unblock", elapsed)
		}

		// Unblock tid1 goroutine in helper for clean exit, sleep past ackFlushInterval.
		_ = os.WriteFile(release1, []byte("go"), 0o600)
		time.Sleep(100 * time.Millisecond)

		mgr2.ReplayBuffered(ctx)

		select {
		case gotTID := <-turnDone:
			if gotTID != tid2 {
				t.Fatalf("expected tid2 turn completion, got %q", gotTID)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for tid2 replayed turn completion after hold-window CancelTurn+CloseSession")
		}
		streamMu.Lock()
		got := streamed[tid2]
		streamMu.Unlock()
		if !strings.Contains(got, "codex-wait-part2") {
			t.Fatalf("expected tid2 codex-wait-part2 preserved after hold-window RPCs, got %q", got)
		}
	})
}

type blockingAttachDriver struct {
	agentType string
	entered   chan struct{}
	release   chan struct{}
	sessions  []ReattachedSession
	detached  atomic.Bool
}

func (b *blockingAttachDriver) AgentType() string               { return b.agentType }
func (b *blockingAttachDriver) Available(config.CLIPolicy) bool { return true }
func (b *blockingAttachDriver) SetCallbacks(DriverCallbacks)    {}
func (b *blockingAttachDriver) ListCatalog(context.Context, config.CLIPolicy, string) (*protocol.CLICatalog, error) {
	return nil, nil
}
func (b *blockingAttachDriver) OpenSession(context.Context, OpenSessionRequest) (*ActiveSessionSnapshot, error) {
	return nil, fmt.Errorf("not implemented")
}
func (b *blockingAttachDriver) UpdateConfig(context.Context, string, ConfigPatch, config.CLIPolicy) (*protocol.SessionConfigState, error) {
	return nil, fmt.Errorf("not implemented")
}
func (b *blockingAttachDriver) SendPrompt(context.Context, string, PromptInput, *ConfigPatch, config.CLIPolicy) error {
	return fmt.Errorf("not implemented")
}
func (b *blockingAttachDriver) RespondInteraction(context.Context, string, InteractionResponse) error {
	return fmt.Errorf("not implemented")
}
func (b *blockingAttachDriver) CancelTurn(context.Context, string) error        { return nil }
func (b *blockingAttachDriver) CloseSession(context.Context, string) error      { return nil }
func (b *blockingAttachDriver) EvictIdleProcess(context.Context, time.Duration) {}
func (b *blockingAttachDriver) Shutdown(context.Context) error                  { return nil }
func (b *blockingAttachDriver) SetBrokerProvider(func(context.Context) (*broker.Client, error), func(string, *jsonrpcConn), func(string, *jsonrpcConn)) {
}
func (b *blockingAttachDriver) AttachFromBroker(_ *broker.Client, _ []broker.ProcSnapshot, _ []broker.ExitedTombstone) []ReattachedSession {
	close(b.entered)
	<-b.release
	return b.sessions
}
func (b *blockingAttachDriver) ReplayFromBroker(context.Context, *broker.Client) error { return nil }
func (b *blockingAttachDriver) Detach()                                                { b.detached.Store(true) }

func TestBrokerAttachExistingPublishesClientAtomicallyAndGuardsStopping(t *testing.T) {
	t.Run("ensureBrokerClient_waits_until_brokerDialHolding_cleared", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		drv := &blockingAttachDriver{
			agentType: "agy",
			entered:   make(chan struct{}),
			release:   make(chan struct{}),
		}
		mgr := NewManager(env.cfg, nil, []Driver{drv}, ManagerCallbacks{})
		mgr.SetBrokerConfig(broker.SpawnOptions{
			ConfigDir:  env.cfgDir,
			SocketPath: env.sockPath,
			LockPath:   env.lockPath,
		})
		defer mgr.Shutdown(context.Background())

		attachDone := make(chan error, 1)
		go func() {
			attachDone <- mgr.AttachExisting(ctx)
		}()

		select {
		case <-drv.entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("AttachFromBroker not entered")
		}

		// While AttachFromBroker is running, m.brokerDialHolding is true and m.brokerClient
		// MUST still be nil so concurrent ensureBrokerClient callers block on brokerDialMu.
		ensureDone := make(chan struct {
			client *broker.Client
			err    error
		}, 1)
		go func() {
			c, err := mgr.ensureBrokerClient(ctx)
			ensureDone <- struct {
				client *broker.Client
				err    error
			}{client: c, err: err}
		}()

		select {
		case res := <-ensureDone:
			t.Fatalf("ensureBrokerClient returned prematurely during AttachExisting (client=%v err=%v)", res.client != nil, res.err)
		case <-time.After(120 * time.Millisecond):
		}

		// Release AttachFromBroker: both AttachExisting and ensureBrokerClient should now succeed
		// with brokerDialHolding == false.
		close(drv.release)

		if err := <-attachDone; err != nil {
			t.Fatalf("AttachExisting: %v", err)
		}
		res := <-ensureDone
		if res.err != nil || res.client == nil {
			t.Fatalf("ensureBrokerClient failed after attach: client=%v err=%v", res.client, res.err)
		}
		mgr.brokerMu.Lock()
		stillHolding := mgr.brokerDialHolding
		mgr.brokerMu.Unlock()
		if stillHolding {
			t.Fatalf("expected brokerDialHolding == false once brokerClient is published")
		}
	})

	t.Run("detach_during_AttachExisting_blocks_session_insert_and_closes_client", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		drv := &blockingAttachDriver{
			agentType: "agy",
			entered:   make(chan struct{}),
			release:   make(chan struct{}),
			sessions: []ReattachedSession{
				{SessionID: "sess-raced", ProjectPath: env.projDir},
			},
		}
		mgr := NewManager(env.cfg, nil, []Driver{drv}, ManagerCallbacks{})
		mgr.SetBrokerConfig(broker.SpawnOptions{
			ConfigDir:  env.cfgDir,
			SocketPath: env.sockPath,
			LockPath:   env.lockPath,
		})

		attachDone := make(chan error, 1)
		go func() {
			attachDone <- mgr.AttachExisting(ctx)
		}()
		<-drv.entered

		// Detach races with in-flight AttachExisting.
		mgr.Detach()
		close(drv.release)

		if err := <-attachDone; err == nil {
			t.Fatalf("expected AttachExisting to fail when racing with Detach")
		}
		if mgr.HasLiveSession("agy", "sess-raced") {
			t.Fatalf("expected m.sessions insert to be guarded against m.stopping")
		}
		mgr.brokerMu.Lock()
		client := mgr.brokerClient
		holding := mgr.brokerDialHolding
		mgr.brokerMu.Unlock()
		if client != nil || holding {
			t.Fatalf("expected brokerClient==nil and brokerDialHolding==false after aborted attach, got client=%v holding=%v", client != nil, holding)
		}
	})

	t.Run("broker_disconnect_after_register_before_session_insert_leaves_no_zombies", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		mgr1 := env.newManager(ManagerCallbacks{})
		sid, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession: %v", rpcErr)
		}
		mgr1.Detach()

		acpDrv := NewACPDriver(ACPDriverOptions{
			AgentType:      "agy",
			DefaultBinary:  env.acpBin,
			InitTimeout:    5 * time.Second,
			RequestTimeout: 5 * time.Second,
		})
		var mgr2 *Manager
		hookDrv := &hookAttachDriver{
			Driver:                 acpDrv,
			BrokerAttachableDriver: acpDrv,
			afterAttach: func() {
				mgr2.brokerMu.Lock()
				genBefore := mgr2.brokerClientGen
				mgr2.brokerMu.Unlock()

				// Disconnect broker AFTER AttachFromBroker registered conn in m.brokerConns
				// and BEFORE AttachExisting inserts m.sessions[key].
				env.cancelSrv()
				select {
				case <-env.srvDone:
				case <-time.After(5 * time.Second):
					t.Errorf("broker server did not shut down")
					return
				}
				waitCondition(t, 5*time.Second, func() bool {
					mgr2.brokerMu.Lock()
					changed := mgr2.brokerClientGen != genBefore
					mgr2.brokerMu.Unlock()
					return changed
				}, "OnDisconnected to invalidate brokerClientGen")
			},
		}
		mgr2 = NewManager(env.cfg, nil, []Driver{hookDrv}, ManagerCallbacks{})
		mgr2.SetBrokerConfig(broker.SpawnOptions{
			ConfigDir:  env.cfgDir,
			SocketPath: env.sockPath,
			LockPath:   env.lockPath,
		})
		defer mgr2.Shutdown(context.Background())

		if err := mgr2.AttachExisting(ctx); err == nil {
			t.Fatalf("expected AttachExisting to fail after mid-attach broker disconnect")
		}
		if mgr2.HasLiveSession("agy", sid) {
			t.Fatalf("expected zero zombie m.sessions for %s after mid-attach disconnect", sid)
		}
		waitCondition(t, 5*time.Second, func() bool {
			acpDrv.mu.Lock()
			connsLen := len(acpDrv.conns)
			sessLen := len(acpDrv.sessions)
			acpDrv.mu.Unlock()
			return connsLen == 0 && sessLen == 0
		}, "ACPDriver conns and sessions cleaned up after mid-attach disconnect")

		mgr2.mu.Lock()
		mgrSessLen := len(mgr2.sessions)
		mgr2.mu.Unlock()
		mgr2.brokerMu.Lock()
		bClient := mgr2.brokerClient
		bConnsLen := len(mgr2.brokerConns)
		bHolding := mgr2.brokerDialHolding
		mgr2.brokerMu.Unlock()
		if mgrSessLen != 0 || bClient != nil || bConnsLen != 0 || bHolding {
			t.Fatalf("unexpected residual manager state: sessions=%d client=%v brokerConns=%d holding=%v",
				mgrSessLen, bClient != nil, bConnsLen, bHolding)
		}
	})

	t.Run("broker_disconnect_before_register_triggers_remote_exit_on_orphan_conns", func(t *testing.T) {
		for _, target := range []string{"acp", "codex"} {
			t.Run(target, func(t *testing.T) {
				env := startBrokerTestEnv(t)
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()

				mgr1 := env.newManager(ManagerCallbacks{})
				var agentType, sessID string
				if target == "acp" {
					agentType = "agy"
					release := filepath.Join(env.projDir, "orphan-release.flag")
					done := filepath.Join(env.projDir, "orphan-done.flag")
					sid, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{})
					if rpcErr != nil {
						t.Fatalf("OpenNewEmptySession agy: %v", rpcErr)
					}
					if rpcErr := mgr1.SendPrompt(ctx, "agy", sid, env.projDir, PromptInput{
						Text: "wait:" + release + "|" + done,
					}, ConfigPatch{}); rpcErr != nil {
						t.Fatalf("SendPrompt agy: %v", rpcErr)
					}
					waitCondition(t, 5*time.Second, func() bool {
						st, _ := mgr1.GetSessionLiveState(ctx, "agy", sid, env.projDir, false)
						return st != nil && strings.Contains(st.StreamingMarkdown, "part1-")
					}, "agy part1- before detach")
					sessID = sid
				} else {
					agentType = "codex"
					tid, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "codex", env.projDir, ConfigPatch{})
					if rpcErr != nil {
						t.Fatalf("OpenNewEmptySession codex: %v", rpcErr)
					}
					sessID = tid
				}
				mgr1.Detach()

				var acpDrv *ACPDriver
				var codexDrv *CodexDriver
				var baseDrv Driver
				var badDrv BrokerAttachableDriver
				if target == "acp" {
					acpDrv = NewACPDriver(ACPDriverOptions{
						AgentType:      "agy",
						DefaultBinary:  env.acpBin,
						InitTimeout:    5 * time.Second,
						RequestTimeout: 5 * time.Second,
					})
					baseDrv, badDrv = acpDrv, acpDrv
				} else {
					codexDrv = NewCodexDriver(CodexDriverOptions{
						DefaultBinary:  env.codexBin,
						InitTimeout:    5 * time.Second,
						RequestTimeout: 5 * time.Second,
					})
					baseDrv, badDrv = codexDrv, codexDrv
				}

				var mgr2 *Manager
				hook := &hookAttachDriver{
					Driver:                 baseDrv,
					BrokerAttachableDriver: badDrv,
					beforeAttach: func() {
						mgr2.brokerMu.Lock()
						genBefore := mgr2.brokerClientGen
						mgr2.brokerMu.Unlock()

						// Disconnect BEFORE AttachFromBroker registers conn in m.brokerConns so
						// OnDisconnected misses it and AttachExisting catches it in orphanConns.
						env.cancelSrv()
						select {
						case <-env.srvDone:
						case <-time.After(5 * time.Second):
							t.Errorf("broker server did not shut down")
							return
						}
						waitCondition(t, 5*time.Second, func() bool {
							mgr2.brokerMu.Lock()
							changed := mgr2.brokerClientGen != genBefore
							mgr2.brokerMu.Unlock()
							return changed
						}, "OnDisconnected to run before registerFn")
					},
				}
				mgr2 = NewManager(env.cfg, nil, []Driver{hook}, ManagerCallbacks{})
				mgr2.SetBrokerConfig(broker.SpawnOptions{
					ConfigDir:  env.cfgDir,
					SocketPath: env.sockPath,
					LockPath:   env.lockPath,
				})
				defer mgr2.Shutdown(context.Background())

				if err := mgr2.AttachExisting(ctx); err == nil {
					t.Fatalf("expected AttachExisting to fail when broker disconnected before registerFn")
				}
				if mgr2.HasLiveSession(agentType, sessID) {
					t.Fatalf("expected zero zombie m.sessions for %s/%s after orphanConn TriggerRemoteExit", agentType, sessID)
				}

				if acpDrv != nil {
					acpDrv.mu.Lock()
					acpConns, acpSess, acpPend := len(acpDrv.conns), len(acpDrv.sessions), len(acpDrv.pending)
					acpDrv.mu.Unlock()
					if acpConns != 0 || acpSess != 0 || acpPend != 0 {
						t.Fatalf("expected ACPDriver clean after orphanConn TriggerRemoteExit, got conns=%d sessions=%d pending=%d",
							acpConns, acpSess, acpPend)
					}
				}
				if codexDrv != nil {
					codexDrv.mu.Lock()
					codexConnNil := codexDrv.conn == nil
					codexThreads, codexPend := len(codexDrv.threads), len(codexDrv.pending)
					codexDrv.mu.Unlock()
					if !codexConnNil || codexThreads != 0 || codexPend != 0 {
						t.Fatalf("expected CodexDriver clean after orphanConn TriggerRemoteExit, got connNil=%v threads=%d pending=%d",
							codexConnNil, codexThreads, codexPend)
					}
				}

				mgr2.mu.Lock()
				mgrSessLen := len(mgr2.sessions)
				mgr2.mu.Unlock()
				mgr2.brokerMu.Lock()
				bClient := mgr2.brokerClient
				bConnsLen := len(mgr2.brokerConns)
				bHolding := mgr2.brokerDialHolding
				mgr2.brokerMu.Unlock()
				if mgrSessLen != 0 || bClient != nil || bConnsLen != 0 || bHolding {
					t.Fatalf("unexpected residual manager state: sessions=%d client=%v brokerConns=%d holding=%v",
						mgrSessLen, bClient != nil, bConnsLen, bHolding)
				}
			})
		}
	})

	t.Run("broker_disconnect_after_first_driver_rolls_back_inserted_sessions", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		mgr1 := env.newManager(ManagerCallbacks{})
		sid, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession agy: %v", rpcErr)
		}
		tid, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "codex", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession codex: %v", rpcErr)
		}
		mgr1.Detach()

		acpDrv := NewACPDriver(ACPDriverOptions{
			AgentType:      "agy",
			DefaultBinary:  env.acpBin,
			InitTimeout:    5 * time.Second,
			RequestTimeout: 5 * time.Second,
		})
		codexDrv := NewCodexDriver(CodexDriverOptions{
			DefaultBinary:  env.codexBin,
			InitTimeout:    5 * time.Second,
			RequestTimeout: 5 * time.Second,
		})

		var mgr2 *Manager
		var callCount atomic.Int32
		disconnectOnSecond := func() {
			if callCount.Add(1) != 2 {
				return
			}
			// At this point driver #1 has already attached AND inserted its session into m.sessions.
			mgr2.brokerMu.Lock()
			genBefore := mgr2.brokerClientGen
			mgr2.brokerMu.Unlock()

			env.cancelSrv()
			select {
			case <-env.srvDone:
			case <-time.After(5 * time.Second):
				t.Errorf("broker server did not shut down")
				return
			}
			waitCondition(t, 5*time.Second, func() bool {
				mgr2.brokerMu.Lock()
				changed := mgr2.brokerClientGen != genBefore
				mgr2.brokerMu.Unlock()
				return changed
			}, "OnDisconnected during second driver attach")
		}

		acpHook := &hookAttachDriver{Driver: acpDrv, BrokerAttachableDriver: acpDrv, beforeAttach: disconnectOnSecond}
		codexHook := &hookAttachDriver{Driver: codexDrv, BrokerAttachableDriver: codexDrv, beforeAttach: disconnectOnSecond}
		mgr2 = NewManager(env.cfg, nil, []Driver{acpHook, codexHook}, ManagerCallbacks{})
		mgr2.SetBrokerConfig(broker.SpawnOptions{
			ConfigDir:  env.cfgDir,
			SocketPath: env.sockPath,
			LockPath:   env.lockPath,
		})
		defer mgr2.Shutdown(context.Background())

		if err := mgr2.AttachExisting(ctx); err == nil {
			t.Fatalf("expected AttachExisting to fail when broker disconnected during second driver")
		}
		if mgr2.HasLiveSession("agy", sid) || mgr2.HasLiveSession("codex", tid) {
			t.Fatalf("expected rolled-back m.sessions after mid-attach disconnect (agy=%v codex=%v)",
				mgr2.HasLiveSession("agy", sid), mgr2.HasLiveSession("codex", tid))
		}
		waitCondition(t, 5*time.Second, func() bool {
			acpDrv.mu.Lock()
			acpEmpty := len(acpDrv.conns) == 0 && len(acpDrv.sessions) == 0
			acpDrv.mu.Unlock()
			codexDrv.mu.Lock()
			codexEmpty := codexDrv.conn == nil && len(codexDrv.threads) == 0
			codexDrv.mu.Unlock()
			return acpEmpty && codexEmpty
		}, "both drivers cleaned up after mid-attach disconnect")
	})
}

type hookAttachDriver struct {
	Driver
	BrokerAttachableDriver
	beforeAttach func()
	afterAttach  func()
}

func (h *hookAttachDriver) AttachFromBroker(client *broker.Client, procs []broker.ProcSnapshot, tombstones []broker.ExitedTombstone) []ReattachedSession {
	if h.beforeAttach != nil {
		h.beforeAttach()
	}
	res := h.BrokerAttachableDriver.AttachFromBroker(client, procs, tombstones)
	if h.afterAttach != nil {
		h.afterAttach()
	}
	return res
}

func TestBrokerReplayFromBrokerDetachDoesNotAckUndispatchedFrames(t *testing.T) {
	t.Run("acp", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		release := filepath.Join(env.projDir, "acp-replay-detach-release.flag")
		done := filepath.Join(env.projDir, "acp-replay-detach-done.flag")

		mgr1 := env.newManager(ManagerCallbacks{})
		sid, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession: %v", rpcErr)
		}
		if rpcErr := mgr1.SendPrompt(ctx, "agy", sid, env.projDir, PromptInput{
			Text: "wait:" + release + "|" + done,
		}, ConfigPatch{}); rpcErr != nil {
			t.Fatalf("SendPrompt: %v", rpcErr)
		}
		waitCondition(t, 5*time.Second, func() bool {
			st, _ := mgr1.GetSessionLiveState(ctx, "agy", sid, env.projDir, false)
			return st != nil && strings.Contains(st.StreamingMarkdown, "part1-")
		}, "acp part1- before detach")

		mgr1.Detach()

		// Complete turn while disconnected so part2 + critical session/prompt response sit in broker buffer.
		if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
			t.Fatalf("write release: %v", err)
		}
		waitFileExists(t, done, 5*time.Second)

		// mgr2 attaches, then simulates rapid second restart calling acpDrv.Detach() mid-ReplayFromBroker
		// BEFORE mgr2.brokerClient.Close() closes the UDS socket.
		acpDrv2 := NewACPDriver(ACPDriverOptions{
			AgentType:      "agy",
			DefaultBinary:  env.acpBin,
			InitTimeout:    5 * time.Second,
			RequestTimeout: 5 * time.Second,
		})
		mgr2 := NewManager(env.cfg, nil, []Driver{acpDrv2}, ManagerCallbacks{})
		mgr2.SetBrokerConfig(broker.SpawnOptions{
			ConfigDir:  env.cfgDir,
			SocketPath: env.sockPath,
			LockPath:   env.lockPath,
		})
		if err := mgr2.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr2.AttachExisting: %v", err)
		}

		var detachTriggered atomic.Bool
		acpDrv2.mu.Lock()
		origDelta := acpDrv2.cb.OnContentDelta
		acpDrv2.cb.OnContentDelta = func(key SessionKey, turnID, segmentID, delta string) {
			if strings.Contains(delta, "part2") && detachTriggered.CompareAndSwap(false, true) {
				// Detach driver & conn while mgr2.brokerClient is STILL OPEN!
				// ReplayFromBroker must stop iterating and must NOT send client.Ack.
				acpDrv2.Detach()
				return
			}
			if origDelta != nil {
				origDelta(key, turnID, segmentID, delta)
			}
		}
		acpDrv2.mu.Unlock()

		mgr2.ReplayBuffered(ctx)
		if !detachTriggered.Load() {
			t.Fatalf("expected part2 replay callback to trigger mid-replay Detach")
		}
		mgr2.Detach()

		// mgr3 attaches and replays: both part2 and critical session/prompt completion MUST survive un-acked!
		turnDone := make(chan string, 2)
		var streamMu sync.Mutex
		var streamed strings.Builder
		mgr3 := env.newManager(ManagerCallbacks{
			OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
				if ev.SessionID == sid && ev.StreamingMarkdown != "" {
					streamMu.Lock()
					streamed.WriteString(ev.StreamingMarkdown)
					streamMu.Unlock()
				}
			},
			OnTurnFinished: func(_ context.Context, agentType, sessionID string, err error) {
				if err != nil {
					t.Errorf("unexpected turn error on mgr3 %s/%s: %v", agentType, sessionID, err)
				}
				if agentType == "agy" {
					turnDone <- sessionID
				}
			},
		})
		defer mgr3.Shutdown(context.Background())

		if err := mgr3.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr3.AttachExisting: %v", err)
		}
		mgr3.ReplayBuffered(ctx)

		select {
		case gotSID := <-turnDone:
			if gotSID != sid {
				t.Fatalf("expected turn completion for %s, got %s", sid, gotSID)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for un-acked ACP turn completion on mgr3 (frames were erroneously acked on detach!)")
		}
		streamMu.Lock()
		gotStream := streamed.String()
		streamMu.Unlock()
		if !strings.Contains(gotStream, "part2") {
			t.Fatalf("expected buffered part2 chunk to survive mid-replay detach, got %q", gotStream)
		}
	})

	t.Run("codex", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		release := filepath.Join(env.projDir, "codex-replay-detach-release.flag")
		done := filepath.Join(env.projDir, "codex-replay-detach-done.flag")

		mgr1 := env.newManager(ManagerCallbacks{})
		tid, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "codex", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession: %v", rpcErr)
		}
		if rpcErr := mgr1.SendPrompt(ctx, "codex", tid, env.projDir, PromptInput{
			Text: "wait:" + release + "|" + done,
		}, ConfigPatch{}); rpcErr != nil {
			t.Fatalf("SendPrompt: %v", rpcErr)
		}
		waitCondition(t, 5*time.Second, func() bool {
			st, _ := mgr1.GetSessionLiveState(ctx, "codex", tid, env.projDir, false)
			return st != nil && strings.Contains(st.StreamingMarkdown, "codex-wait-part1-")
		}, "codex-wait-part1- before detach")

		mgr1.Detach()

		if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
			t.Fatalf("write release: %v", err)
		}
		waitFileExists(t, done, 5*time.Second)

		codexDrv2 := NewCodexDriver(CodexDriverOptions{
			DefaultBinary:  env.codexBin,
			InitTimeout:    5 * time.Second,
			RequestTimeout: 5 * time.Second,
		})
		mgr2 := NewManager(env.cfg, nil, []Driver{codexDrv2}, ManagerCallbacks{})
		mgr2.SetBrokerConfig(broker.SpawnOptions{
			ConfigDir:  env.cfgDir,
			SocketPath: env.sockPath,
			LockPath:   env.lockPath,
		})
		if err := mgr2.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr2.AttachExisting: %v", err)
		}

		var detachTriggered atomic.Bool
		codexDrv2.mu.Lock()
		origDelta := codexDrv2.cb.OnContentDelta
		codexDrv2.cb.OnContentDelta = func(key SessionKey, turnID, segmentID, delta string) {
			if strings.Contains(delta, "codex-wait-part2") && detachTriggered.CompareAndSwap(false, true) {
				// Detach driver & conn while mgr2.brokerClient is STILL OPEN!
				codexDrv2.Detach()
				return
			}
			if origDelta != nil {
				origDelta(key, turnID, segmentID, delta)
			}
		}
		codexDrv2.mu.Unlock()

		mgr2.ReplayBuffered(ctx)
		if !detachTriggered.Load() {
			t.Fatalf("expected codex-wait-part2 replay callback to trigger mid-replay Detach")
		}
		mgr2.Detach()

		turnDone := make(chan string, 2)
		var streamMu sync.Mutex
		var streamed strings.Builder
		mgr3 := env.newManager(ManagerCallbacks{
			OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
				if ev.SessionID == tid && ev.StreamingMarkdown != "" {
					streamMu.Lock()
					streamed.WriteString(ev.StreamingMarkdown)
					streamMu.Unlock()
				}
			},
			OnTurnFinished: func(_ context.Context, agentType, sessionID string, err error) {
				if err != nil {
					t.Errorf("unexpected turn error on mgr3 %s/%s: %v", agentType, sessionID, err)
				}
				if agentType == "codex" {
					turnDone <- sessionID
				}
			},
		})
		defer mgr3.Shutdown(context.Background())

		if err := mgr3.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr3.AttachExisting: %v", err)
		}
		mgr3.ReplayBuffered(ctx)

		select {
		case gotTID := <-turnDone:
			if gotTID != tid {
				t.Fatalf("expected turn completion for %s, got %s", tid, gotTID)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for un-acked Codex turn completion on mgr3 (frames were erroneously acked on detach!)")
		}
		streamMu.Lock()
		gotStream := streamed.String()
		streamMu.Unlock()
		if !strings.Contains(gotStream, "codex-wait-part2") {
			t.Fatalf("expected buffered codex-wait-part2 chunk to survive mid-replay detach, got %q", gotStream)
		}
	})

	t.Run("jsonrpcConn_InjectIncomingLineWithSeq_returns_false_on_detach_and_done", func(t *testing.T) {
		notif := []byte(`{"jsonrpc":"2.0","method":"session/update","params":{}}`)
		resp := []byte(`{"jsonrpc":"2.0","id":7,"result":{}}`)
		srvReq := []byte(`{"jsonrpc":"2.0","id":9,"method":"session/request_permission","params":{}}`)

		// 1. Detach racing inside OnNotification causes InjectIncomingLineWithSeq to return false.
		var conn1 *jsonrpcConn
		conn1 = newBrokerJSONRPCConn(context.Background(), &broker.Client{}, "agy:", "", 0, rpcHandlers{
			OnNotification: func(string, json.RawMessage) {
				conn1.Detach()
			},
		})
		if conn1.InjectIncomingLineWithSeq(1, notif) {
			t.Fatalf("expected InjectIncomingLineWithSeq to return false when Detach fires during OnNotification")
		}
		if conn1.InjectIncomingLineWithSeq(2, notif) {
			t.Fatalf("expected InjectIncomingLineWithSeq to return false when already detached")
		}
		if conn1.InjectIncomingLineWithSeq(3, resp) {
			t.Fatalf("expected InjectIncomingLineWithSeq to return false for response when detached")
		}
		if conn1.InjectIncomingLineWithSeq(4, srvReq) {
			t.Fatalf("expected InjectIncomingLineWithSeq to return false for server request when detached")
		}

		// 2. Exited conn (<-done closed via TriggerRemoteExit) returns false.
		conn2 := newBrokerJSONRPCConn(context.Background(), &broker.Client{}, "agy:", "", 0, rpcHandlers{})
		conn2.TriggerRemoteExit(fmt.Errorf("disconnected"))
		if conn2.InjectIncomingLineWithSeq(1, notif) {
			t.Fatalf("expected InjectIncomingLineWithSeq to return false after TriggerRemoteExit")
		}
	})
}

func TestCodexDriverDetachSerializesWithSendPrompt(t *testing.T) {
	env := startBrokerTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	mgr := env.newManager(ManagerCallbacks{})
	tid, _, rpcErr := mgr.OpenNewEmptySession(ctx, "codex", env.projDir, ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("OpenNewEmptySession: %v", rpcErr)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = mgr.SendPrompt(ctx, "codex", tid, env.projDir, PromptInput{Text: "hello-race"}, ConfigPatch{})
	}()
	go func() {
		defer wg.Done()
		time.Sleep(2 * time.Millisecond)
		mgr.Detach()
	}()
	wg.Wait()

	// Ensure broker itself is still healthy and clean up.
	if err := mgr.KillAll(ctx); err != nil {
		t.Fatalf("KillAll after race: %v", err)
	}
}

func TestBrokerLifecycleAndPolishRegressions(t *testing.T) {
	t.Run("skip_uninitialized_empty_procs_in_AttachFromBroker", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		// Spawn empty, uninitialized agy and codex procs on the broker (no SetInitResult, no Sessions).
		c1, _, err := broker.Dial(ctx, env.sockPath, broker.ClientHandlers{})
		if err != nil {
			t.Fatalf("broker.Dial: %v", err)
		}
		if _, err := c1.EnsureProc(ctx, broker.EnsureProcRequest{AgentType: "agy"}); err != nil {
			t.Fatalf("EnsureProc agy: %v", err)
		}
		if _, err := c1.EnsureProc(ctx, broker.EnsureProcRequest{AgentType: "codex"}); err != nil {
			t.Fatalf("EnsureProc codex: %v", err)
		}
		_ = c1.Close()

		mgr := env.newManager(ManagerCallbacks{})
		defer mgr.Shutdown(context.Background())

		if err := mgr.AttachExisting(ctx); err != nil {
			t.Fatalf("AttachExisting: %v", err)
		}
		mgr.brokerMu.Lock()
		attachedCount := len(mgr.brokerConns)
		mgr.brokerMu.Unlock()
		if attachedCount != 0 {
			t.Fatalf("expected uninitialized empty procs to be skipped by AttachFromBroker, got %d attached conns", attachedCount)
		}

		// Opening real sessions afterwards must run initialize and succeed.
		acpSID, _, rpcErr := mgr.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{})
		if rpcErr != nil || acpSID == "" {
			t.Fatalf("OpenNewEmptySession agy after skipping uninitialized proc: sid=%q err=%v", acpSID, rpcErr)
		}
		codexTID, _, rpcErr := mgr.OpenNewEmptySession(ctx, "codex", env.projDir, ConfigPatch{})
		if rpcErr != nil || codexTID == "" {
			t.Fatalf("OpenNewEmptySession codex after skipping uninitialized proc: tid=%q err=%v", codexTID, rpcErr)
		}
	})

	t.Run("detach_closes_non_broker_local_child_processes", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		acpDrv := NewACPDriver(ACPDriverOptions{
			AgentType:      "agy",
			DefaultBinary:  env.acpBin,
			InitTimeout:    5 * time.Second,
			RequestTimeout: 5 * time.Second,
		})
		codexDrv := NewCodexDriver(CodexDriverOptions{
			DefaultBinary:  env.codexBin,
			InitTimeout:    5 * time.Second,
			RequestTimeout: 5 * time.Second,
		})
		// Deliberately do NOT call SetBrokerConfig -> drivers spawn direct local children.
		mgr := NewManager(env.cfg, nil, []Driver{acpDrv, codexDrv}, ManagerCallbacks{})

		if _, _, rpcErr := mgr.OpenNewEmptySession(ctx, "agy", env.projDir, ConfigPatch{}); rpcErr != nil {
			t.Fatalf("OpenNewEmptySession local agy: %v", rpcErr)
		}
		if _, _, rpcErr := mgr.OpenNewEmptySession(ctx, "codex", env.projDir, ConfigPatch{}); rpcErr != nil {
			t.Fatalf("OpenNewEmptySession local codex: %v", rpcErr)
		}

		acpPID := readPIDFile(t, env.acpPID)
		codexPID := readPIDFile(t, env.codexPID)
		if !processAlive(acpPID) || !processAlive(codexPID) {
			t.Fatalf("expected local child processes alive before Detach (acp=%d codex=%d)", acpPID, codexPID)
		}

		mgr.Detach()

		waitCondition(t, 5*time.Second, func() bool {
			return !processAlive(acpPID) && !processAlive(codexPID)
		}, "local non-broker child processes terminated on Detach")
	})

	t.Run("acquireConnForDir_and_ensureConn_reject_when_detached_before_ctx_cancel", func(t *testing.T) {
		acpDrv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "nonexistent"})
		acpDrv.mu.Lock()
		acpDrv.detached = true
		acpDrv.mu.Unlock()
		if _, _, err := acpDrv.acquireConnForDir(context.Background(), config.CLIPolicy{}, "", false); err == nil || !strings.Contains(err.Error(), "detached") {
			t.Fatalf("expected ACP acquireConnForDir detached error, got %v", err)
		}

		codexDrv := NewCodexDriver(CodexDriverOptions{DefaultBinary: "nonexistent"})
		codexDrv.mu.Lock()
		codexDrv.detached = true
		codexDrv.mu.Unlock()
		if _, err := codexDrv.ensureConn(context.Background(), config.CLIPolicy{}); err == nil || !strings.Contains(err.Error(), "detached") {
			t.Fatalf("expected Codex ensureConn detached error, got %v", err)
		}
	})

	t.Run("acp_cancels_turnCancel_on_handleConnExit_and_Shutdown", func(t *testing.T) {
		acpDrv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "nonexistent"})
		conn1 := newBrokerJSONRPCConn(context.Background(), &broker.Client{}, "agy:", "", 0, rpcHandlers{})
		turnCtx1, turnCancel1 := context.WithCancel(context.Background())
		acpDrv.mu.Lock()
		acpDrv.conns[acpConnKey{}] = &acpConnEntry{conn: conn1}
		acpDrv.sessions["s1"] = &acpSessionMeta{sessionID: "s1", conn: conn1, turnCancel: turnCancel1}
		acpDrv.mu.Unlock()

		acpDrv.handleConnExit(conn1, fmt.Errorf("boom"))
		select {
		case <-turnCtx1.Done():
		default:
			t.Fatalf("expected handleConnExit to cancel meta.turnCancel")
		}

		conn2 := newBrokerJSONRPCConn(context.Background(), &broker.Client{}, "agy:", "", 0, rpcHandlers{})
		conn2.Detach()
		turnCtx2, turnCancel2 := context.WithCancel(context.Background())
		acpDrv.mu.Lock()
		acpDrv.conns[acpConnKey{}] = &acpConnEntry{conn: conn2}
		acpDrv.sessions["s2"] = &acpSessionMeta{sessionID: "s2", conn: conn2, turnCancel: turnCancel2}
		acpDrv.mu.Unlock()

		_ = acpDrv.Shutdown(context.Background())
		select {
		case <-turnCtx2.Done():
		default:
			t.Fatalf("expected Shutdown to cancel meta.turnCancel")
		}
	})

	t.Run("jsonrpcConn_noteSeq_returns_CAS_result", func(t *testing.T) {
		conn := newBrokerJSONRPCConn(context.Background(), &broker.Client{}, "agy:", "", 5, rpcHandlers{})
		if conn.InitialIDFloor() != 5 {
			t.Fatalf("InitialIDFloor() = %d, want 5", conn.InitialIDFloor())
		}
		if !conn.noteSeq(0) {
			t.Fatalf("noteSeq(0) = false, want true")
		}
		var winners atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if conn.noteSeq(42) {
					winners.Add(1)
				}
			}()
		}
		wg.Wait()
		if winners.Load() != 1 {
			t.Fatalf("expected exactly 1 CAS winner for seq 42, got %d", winners.Load())
		}
		if conn.noteSeq(42) || conn.noteSeq(41) {
			t.Fatalf("expected stale/duplicate noteSeq to return false")
		}
		if !conn.noteSeq(43) {
			t.Fatalf("expected advancing noteSeq(43) to return true")
		}
	})
}

func TestACPPendingElicitationSurvivesRestart(t *testing.T) {
	env := startBrokerTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	req1Ch := make(chan protocol.PendingInteraction, 2)
	resolvedOnDetachCh := make(chan protocol.InteractionResolvedEvent, 2)
	mgr1 := env.newManager(ManagerCallbacks{
		OnInteractionResolved: func(_ context.Context, ev protocol.InteractionResolvedEvent) {
			resolvedOnDetachCh <- ev
		},
	})
	mgr1.AddInteractionRequestedListener(func(_ SessionKey, item protocol.PendingInteraction) {
		req1Ch <- item
	})

	decisionLog := filepath.Join(env.cfgDir, "acp-elicit-decision.json")
	sid, _, rpcErr := mgr1.CreateSession(ctx, "agy", env.projDir, PromptInput{Text: "elicit:" + decisionLog}, ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("CreateSession: %v", rpcErr)
	}

	var firstItem protocol.PendingInteraction
	select {
	case firstItem = <-req1Ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for elicitation request on mgr1")
	}
	if firstItem.Kind != "question" || len(firstItem.Questions) != 1 {
		t.Fatalf("unexpected elicitation item: %+v", firstItem)
	}

	// Detach WITHOUT answering the pending elicitation request.
	// Must NOT cancel CLI stdin and must NOT emit spurious OnInteractionResolved.
	mgr1.Detach()
	if _, err := os.Stat(decisionLog); err == nil {
		t.Fatalf("Detach() must not send an elicitation cancel response to CLI stdin")
	}
	select {
	case ev := <-resolvedOnDetachCh:
		t.Fatalf("Detach() emitted unexpected OnInteractionResolved: %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}

	mgr2 := env.newManager(ManagerCallbacks{})
	defer mgr2.Shutdown(context.Background())

	if err := mgr2.AttachExisting(ctx); err != nil {
		t.Fatalf("mgr2.AttachExisting: %v", err)
	}

	req2Ch := make(chan protocol.PendingInteraction, 4)
	turnDoneCh := make(chan error, 2)
	mgr2.AddInteractionRequestedListener(func(key SessionKey, item protocol.PendingInteraction) {
		if key.AgentType == "agy" && key.SessionID == sid {
			req2Ch <- item
		}
	})
	mgr2.AddTurnFinishedListener(func(key SessionKey, err error) {
		if key.AgentType == "agy" && key.SessionID == sid {
			turnDoneCh <- err
		}
	})

	mgr2.ReplayBuffered(ctx)

	var replayed protocol.PendingInteraction
	select {
	case replayed = <-req2Ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for replayed ACP elicitation request on mgr2")
	}
	if replayed.Kind != "question" || len(replayed.Questions) != 1 {
		t.Fatalf("unexpected replayed elicitation item: %+v", replayed)
	}

	if rpcErr := mgr2.RespondInteraction(ctx, "agy", sid, InteractionResponse{
		InteractionID: replayed.InteractionID,
		Answers: map[string][]string{
			replayed.Questions[0].ID: {"staging"},
		},
	}); rpcErr != nil {
		t.Fatalf("mgr2.RespondInteraction: %v", rpcErr)
	}

	select {
	case err := <-turnDoneCh:
		if err != nil {
			t.Fatalf("ACP turn failed after answering replayed elicitation: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for ACP turn completion after elicitation response")
	}
}

func waitCondition(t *testing.T, timeout time.Duration, pred func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for %s", timeout, desc)
}

func waitStdoutContains(t *testing.T, ch <-chan string, substr string, timeout time.Duration) string {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case line := <-ch:
			if strings.Contains(line, substr) {
				return line
			}
		case <-deadline:
			t.Fatalf("timed out waiting for stdout containing %q", substr)
		}
	}
}

func TestDedicatedBotBrokerIsolationAndDualReattach(t *testing.T) {
	env := startBrokerTestEnv(t)

	// Start dedicated Bot Broker alongside the human broker.
	botSock := broker.DefaultBotSocketPath(env.cfgDir)
	botLock := broker.DefaultBotLockPath(env.cfgDir)
	botSrv, err := broker.NewServer(broker.Options{
		ConfigDir:      env.cfgDir,
		SocketPath:     botSock,
		LockPath:       botLock,
		BotMode:        true,
		IdleExitTTL:    30 * time.Second,
		OrphanEvictTTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("broker.NewServer(bot): %v", err)
	}
	botCtx, botCancel := context.WithCancel(context.Background())
	botDone := make(chan struct{})
	go func() {
		_ = botSrv.Serve(botCtx)
		close(botDone)
	}()
	t.Cleanup(func() {
		botCancel()
		select {
		case <-botDone:
		case <-time.After(5 * time.Second):
		}
	})
	waitCondition(t, 5*time.Second, func() bool {
		_, err := os.Stat(botSock)
		return err == nil
	}, "bot broker socket creation")

	controlSock := filepath.Join(env.cfgDir, "run", "control.sock")
	wantRunSock := broker.DefaultRunSocketPath(env.cfgDir)

	newDualManager := func(cb ManagerCallbacks) *Manager {
		extraEnv := []string{"HYDRA_SOCK=" + controlSock, "ACTRL_SOCK=" + controlSock}
		acpDrv := NewACPDriver(ACPDriverOptions{
			AgentType:      "agy",
			DefaultBinary:  env.acpBin,
			ExtraEnv:       extraEnv,
			InitTimeout:    5 * time.Second,
			RequestTimeout: 5 * time.Second,
		})
		codexDrv := NewCodexDriver(CodexDriverOptions{
			DefaultBinary:  env.codexBin,
			ExtraEnv:       extraEnv,
			InitTimeout:    5 * time.Second,
			RequestTimeout: 5 * time.Second,
		})
		mgr := NewManager(env.cfg, nil, []Driver{acpDrv, codexDrv}, cb)
		mgr.streamThrottle = 5 * time.Millisecond
		mgr.SetBrokerConfig(broker.SpawnOptions{
			ConfigDir:  env.cfgDir,
			SocketPath: env.sockPath,
			LockPath:   env.lockPath,
		})
		return mgr
	}

	ctx := context.Background()
	var turnDoneMu sync.Mutex
	turnDone1 := make(map[string]bool)
	mgr1 := newDualManager(ManagerCallbacks{
		OnTurnFinished: func(_ context.Context, agentType, sessionID string, err error) {
			if err == nil {
				turnDoneMu.Lock()
				turnDone1[agentType+":"+sessionID] = true
				turnDoneMu.Unlock()
			}
		},
	})

	// 1. Open human agy session (routes to runtime-broker-v1.sock with control.sock).
	humanEnvFile := filepath.Join(env.projDir, "human-env.txt")
	humanSID, _, rpcErr := mgr1.CreateSession(ctx, "agy", env.projDir, PromptInput{Text: "env:" + humanEnvFile}, ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("CreateSession(human agy): %v", rpcErr)
	}
	waitCondition(t, 5*time.Second, func() bool {
		turnDoneMu.Lock()
		defer turnDoneMu.Unlock()
		return turnDone1["agy:"+humanSID]
	}, "human agy env turn finish")

	// 2. Open bot agy session (routes to runtime-broker-bot-v1.sock with HYDRA_SOCK=run.sock).
	botEnvFile := filepath.Join(env.projDir, "bot-env.txt")
	botSID, _, rpcErr := mgr1.CreateSession(ctx, "agy", env.projDir, PromptInput{Text: "env:" + botEnvFile}, ConfigPatch{UseBotBroker: true})
	if rpcErr != nil {
		t.Fatalf("CreateSession(bot agy): %v", rpcErr)
	}
	waitCondition(t, 5*time.Second, func() bool {
		turnDoneMu.Lock()
		defer turnDoneMu.Unlock()
		return turnDone1["agy:"+botSID]
	}, "bot agy env turn finish")

	humanEnvRaw, err := os.ReadFile(humanEnvFile)
	if err != nil {
		t.Fatalf("read human env file: %v", err)
	}
	botEnvRaw, err := os.ReadFile(botEnvFile)
	if err != nil {
		t.Fatalf("read bot env file: %v", err)
	}
	if !strings.Contains(string(humanEnvRaw), "hydra_sock="+controlSock) {
		t.Fatalf("expected human session to receive control.sock, got:\n%s", string(humanEnvRaw))
	}
	if !strings.Contains(string(botEnvRaw), "hydra_sock="+wantRunSock) {
		t.Fatalf("expected bot session to receive run.sock (%s), got:\n%s", wantRunSock, string(botEnvRaw))
	}
	if string(humanEnvRaw) == string(botEnvRaw) {
		t.Fatalf("expected isolated human and bot child processes, got identical output:\n%s", string(humanEnvRaw))
	}

	// Verify human broker and bot broker each host their own isolated proc with unchanged ProcID format ("agy:").
	humanStatus, err := broker.QueryStatus(ctx, env.sockPath)
	if err != nil {
		t.Fatalf("QueryStatus(human): %v", err)
	}
	botStatus, err := broker.QueryStatus(ctx, botSock)
	if err != nil {
		t.Fatalf("QueryStatus(bot): %v", err)
	}
	if len(humanStatus.Procs) != 1 || humanStatus.Procs[0].ProcID != "agy:" {
		t.Fatalf("unexpected human broker procs: %+v", humanStatus.Procs)
	}
	if len(botStatus.Procs) != 1 || botStatus.Procs[0].ProcID != "agy:" {
		t.Fatalf("unexpected bot broker procs: %+v", botStatus.Procs)
	}
	if humanStatus.Procs[0].PID == botStatus.Procs[0].PID {
		t.Fatalf("expected distinct child PIDs across human (%d) and bot (%d) brokers", humanStatus.Procs[0].PID, botStatus.Procs[0].PID)
	}

	// 3. Also open human + bot Codex sessions simultaneously to verify Codex dual-broker isolation.
	humanCodexTID, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "codex", env.projDir, ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("OpenNewEmptySession(human codex): %v", rpcErr)
	}
	botCodexTID, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "codex", env.projDir, ConfigPatch{UseBotBroker: true})
	if rpcErr != nil {
		t.Fatalf("OpenNewEmptySession(bot codex): %v", rpcErr)
	}

	// 4. Start concurrent in-flight turns on BOTH human (simulating pre-upgrade surviving run) and bot agy sessions.
	humanRelease := filepath.Join(env.projDir, "human-release")
	botRelease := filepath.Join(env.projDir, "bot-release")
	if rpcErr := mgr1.SendPrompt(ctx, "agy", humanSID, env.projDir, PromptInput{Text: "wait:" + humanRelease}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt(human wait): %v", rpcErr)
	}
	if rpcErr := mgr1.SendPrompt(ctx, "agy", botSID, env.projDir, PromptInput{Text: "wait:" + botRelease}, ConfigPatch{UseBotBroker: true}); rpcErr != nil {
		t.Fatalf("SendPrompt(bot wait): %v", rpcErr)
	}

	// Wait until both in-flight wait: turns emit part1- (ensuring one-way UpsertSession(ActiveTurn=true)
	// and SendStdin(session/prompt) frames have been processed by both brokers) and both newly opened
	// Codex sessions are persisted in their respective broker snapshots before detaching mgr1.
	waitCondition(t, 5*time.Second, func() bool {
		humanLive, _ := mgr1.GetSessionLiveState(ctx, "agy", humanSID, env.projDir, false)
		botLive, _ := mgr1.GetSessionLiveState(ctx, "agy", botSID, env.projDir, false)
		return humanLive != nil && strings.Contains(humanLive.StreamingMarkdown, "part1-") &&
			botLive != nil && strings.Contains(botLive.StreamingMarkdown, "part1-") &&
			brokerHasSession(ctx, env.sockPath, broker.ProcID("codex", ""), humanCodexTID) &&
			brokerHasSession(ctx, botSock, broker.ProcID("codex", ""), botCodexTID)
	}, "human and bot wait: turns to emit part1- and Codex sessions persisted in brokers before detach")

	// 5. Simulate agent-server restart: detach mgr1 without killing either broker's children.
	mgr1.Detach()
	if !processAlive(humanStatus.Procs[0].PID) || !processAlive(botStatus.Procs[0].PID) {
		t.Fatalf("expected both human (%d) and bot (%d) child processes to survive Detach",
			humanStatus.Procs[0].PID, botStatus.Procs[0].PID)
	}

	// 6. Start mgr2, re-attach BOTH brokers, and verify all 4 sessions survive and finish cleanly.
	turnDone2 := make(map[string]bool)
	mgr2 := newDualManager(ManagerCallbacks{
		OnTurnFinished: func(_ context.Context, agentType, sessionID string, err error) {
			if err == nil {
				turnDoneMu.Lock()
				turnDone2[agentType+":"+sessionID] = true
				turnDoneMu.Unlock()
			}
		},
	})
	defer mgr2.Detach()

	if err := mgr2.AttachExisting(ctx); err != nil {
		t.Fatalf("mgr2.AttachExisting: %v", err)
	}
	mgr2.ReplayBuffered(ctx)

	for _, check := range []struct {
		agent string
		sid   string
		label string
	}{
		{"agy", humanSID, "human/pre-upgrade agy"},
		{"agy", botSID, "bot agy"},
		{"codex", humanCodexTID, "human codex"},
		{"codex", botCodexTID, "bot codex"},
	} {
		if !mgr2.HasLiveSession(check.agent, check.sid) {
			t.Fatalf("expected mgr2 to re-attach %s session (%s:%s)", check.label, check.agent, check.sid)
		}
	}

	// Release both in-flight turns and verify both complete on mgr2!
	_ = os.WriteFile(humanRelease, []byte("go"), 0o600)
	_ = os.WriteFile(botRelease, []byte("go"), 0o600)
	waitCondition(t, 5*time.Second, func() bool {
		turnDoneMu.Lock()
		defer turnDoneMu.Unlock()
		return turnDone2["agy:"+humanSID] && turnDone2["agy:"+botSID]
	}, "both human and bot reattached turns to finish")
}

func brokerHasSession(ctx context.Context, sockPath, procID, sessionID string) bool {
	status, err := broker.QueryStatus(ctx, sockPath)
	if err != nil {
		return false
	}
	for _, p := range status.Procs {
		if p.ProcID != procID {
			continue
		}
		if _, ok := p.Sessions[sessionID]; ok {
			return true
		}
	}
	return false
}

type hookBotAttachDriver struct {
	Driver
	BrokerAttachableDriver
	BotBrokerAwareDriver
	beforeBotAttach func()
}

func (h *hookBotAttachDriver) AttachFromBotBroker(client *broker.Client, procs []broker.ProcSnapshot, tombstones []broker.ExitedTombstone) []ReattachedSession {
	if h.beforeBotAttach != nil {
		h.beforeBotAttach()
	}
	return h.BotBrokerAwareDriver.AttachFromBotBroker(client, procs, tombstones)
}

func TestBotBrokerDisconnectBeforeRegisterPreservesLiveHumanSession(t *testing.T) {
	for _, target := range []string{"acp", "codex"} {
		t.Run(target, func(t *testing.T) {
			env := startBrokerTestEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()

			// Start dedicated Bot Broker alongside the human broker.
			botSock := broker.DefaultBotSocketPath(env.cfgDir)
			botLock := broker.DefaultBotLockPath(env.cfgDir)
			botSrv, err := broker.NewServer(broker.Options{
				ConfigDir:      env.cfgDir,
				SocketPath:     botSock,
				LockPath:       botLock,
				BotMode:        true,
				IdleExitTTL:    30 * time.Second,
				OrphanEvictTTL: 30 * time.Second,
			})
			if err != nil {
				t.Fatalf("broker.NewServer(bot): %v", err)
			}
			botCtx, botCancel := context.WithCancel(context.Background())
			botDone := make(chan struct{})
			go func() {
				_ = botSrv.Serve(botCtx)
				close(botDone)
			}()
			t.Cleanup(func() {
				botCancel()
				select {
				case <-botDone:
				case <-time.After(5 * time.Second):
				}
			})
			waitCondition(t, 5*time.Second, func() bool {
				_, err := os.Stat(botSock)
				return err == nil
			}, "bot broker socket creation")

			mgr1 := env.newManager(ManagerCallbacks{})
			var agentType, humanSID, botSID string
			if target == "acp" {
				agentType = "agy"
			} else {
				agentType = "codex"
			}
			var rpcErr *protocol.RPCError
			humanSID, _, rpcErr = mgr1.OpenNewEmptySession(ctx, agentType, env.projDir, ConfigPatch{})
			if rpcErr != nil {
				t.Fatalf("OpenNewEmptySession(human %s): %v", agentType, rpcErr)
			}
			botSID, _, rpcErr = mgr1.OpenNewEmptySession(ctx, agentType, env.projDir, ConfigPatch{UseBotBroker: true})
			if rpcErr != nil {
				t.Fatalf("OpenNewEmptySession(bot %s): %v", agentType, rpcErr)
			}
			procID := broker.ProcID(agentType, "")
			waitCondition(t, 5*time.Second, func() bool {
				return brokerHasSession(ctx, env.sockPath, procID, humanSID) &&
					brokerHasSession(ctx, botSock, procID, botSID)
			}, "human and bot sessions persisted in brokers before detach")
			mgr1.Detach()

			var acpDrv *ACPDriver
			var codexDrv *CodexDriver
			var baseDrv Driver
			var badDrv BrokerAttachableDriver
			var bbaDrv BotBrokerAwareDriver
			if target == "acp" {
				acpDrv = NewACPDriver(ACPDriverOptions{
					AgentType:      "agy",
					DefaultBinary:  env.acpBin,
					InitTimeout:    5 * time.Second,
					RequestTimeout: 5 * time.Second,
				})
				baseDrv, badDrv, bbaDrv = acpDrv, acpDrv, acpDrv
			} else {
				codexDrv = NewCodexDriver(CodexDriverOptions{
					DefaultBinary:  env.codexBin,
					InitTimeout:    5 * time.Second,
					RequestTimeout: 5 * time.Second,
				})
				baseDrv, badDrv, bbaDrv = codexDrv, codexDrv, codexDrv
			}

			var mgr2 *Manager
			var humanConnBefore *jsonrpcConn
			hook := &hookBotAttachDriver{
				Driver:                 baseDrv,
				BrokerAttachableDriver: badDrv,
				BotBrokerAwareDriver:   bbaDrv,
				beforeBotAttach: func() {
					mgr2.brokerMu.Lock()
					humanConnBefore = mgr2.brokerConns[procID]
					genBefore := mgr2.botBroker.clientGen
					mgr2.brokerMu.Unlock()

					// Shut down Bot Broker BEFORE AttachFromBotBroker registers botConn so
					// botBrokerClientHandlers.OnDisconnected clears client/attachingClient first.
					botCancel()
					select {
					case <-botDone:
					case <-time.After(5 * time.Second):
						t.Errorf("bot broker server did not shut down")
						return
					}
					waitCondition(t, 5*time.Second, func() bool {
						mgr2.brokerMu.Lock()
						changed := mgr2.botBroker.clientGen != genBefore
						mgr2.brokerMu.Unlock()
						return changed
					}, "bot OnDisconnected to run before registerBotBrokerConn")
				},
			}

			turnDoneCh := make(chan error, 2)
			mgr2 = NewManager(env.cfg, nil, []Driver{hook}, ManagerCallbacks{
				OnTurnFinished: func(_ context.Context, at, sid string, err error) {
					if at == agentType && sid == humanSID {
						turnDoneCh <- err
					}
				},
			})
			mgr2.SetBrokerConfig(broker.SpawnOptions{
				ConfigDir:  env.cfgDir,
				SocketPath: env.sockPath,
				LockPath:   env.lockPath,
			})
			defer mgr2.Shutdown(context.Background())

			if err := mgr2.AttachExisting(ctx); err == nil {
				t.Fatalf("expected AttachExisting to return error when bot broker disconnected before registerFn")
			}

			// 1. Live human session and its m.brokerConns[procID] must be completely undisturbed.
			if humanConnBefore == nil {
				t.Fatalf("expected live human conn in m.brokerConns[%q] before bot attach", procID)
			}
			mgr2.brokerMu.Lock()
			humanConnAfter := mgr2.brokerConns[procID]
			botConnsLen := len(mgr2.botBroker.conns)
			botClientAfter := mgr2.botBroker.client
			mgr2.brokerMu.Unlock()
			if humanConnAfter != humanConnBefore {
				t.Fatalf("human m.brokerConns[%q] was clobbered by disconnected bot conn (before=%p after=%p)",
					procID, humanConnBefore, humanConnAfter)
			}
			if botConnsLen != 0 || botClientAfter != nil {
				t.Fatalf("expected empty bot broker state after disconnect, got conns=%d client=%v", botConnsLen, botClientAfter != nil)
			}
			if !mgr2.HasLiveSession(agentType, humanSID) {
				t.Fatalf("expected human session %s:%s to remain live", agentType, humanSID)
			}
			if mgr2.HasLiveSession(agentType, botSID) {
				t.Fatalf("expected zero zombie bot session %s:%s after orphan TriggerRemoteExit", agentType, botSID)
			}

			// 2. Driver state must have ONLY the live human conn/session and zero orphan bot conns/sessions.
			if acpDrv != nil {
				acpDrv.mu.Lock()
				hasHumanConn := acpDrv.conns[acpConnKey{dirKey: "", botBroker: false}] != nil
				hasBotConn := acpDrv.conns[acpConnKey{dirKey: "", botBroker: true}] != nil
				_, hasHumanMeta := acpDrv.sessions[humanSID]
				_, hasBotMeta := acpDrv.sessions[botSID]
				acpDrv.mu.Unlock()
				if !hasHumanConn || hasBotConn || !hasHumanMeta || hasBotMeta {
					t.Fatalf("unexpected ACPDriver state: hasHumanConn=%v hasBotConn=%v hasHumanMeta=%v hasBotMeta=%v",
						hasHumanConn, hasBotConn, hasHumanMeta, hasBotMeta)
				}
			} else {
				codexDrv.mu.Lock()
				hasHumanConn := codexDrv.conn != nil
				hasBotConn := codexDrv.botConn != nil
				_, hasHumanMeta := codexDrv.threads[humanSID]
				_, hasBotMeta := codexDrv.threads[botSID]
				codexDrv.mu.Unlock()
				if !hasHumanConn || hasBotConn || !hasHumanMeta || hasBotMeta {
					t.Fatalf("unexpected CodexDriver state: hasHumanConn=%v hasBotConn=%v hasHumanMeta=%v hasBotMeta=%v",
						hasHumanConn, hasBotConn, hasHumanMeta, hasBotMeta)
				}
			}

			// 3. Prove the live human session still delivers inbound stdout/turn completion cleanly.
			mgr2.ReplayBuffered(ctx)
			if rpcErr := mgr2.SendPrompt(ctx, agentType, humanSID, env.projDir, PromptInput{Text: "after-bot-disconnect"}, ConfigPatch{}); rpcErr != nil {
				t.Fatalf("SendPrompt on live human session failed after bot broker disconnect: %v", rpcErr)
			}
			select {
			case err := <-turnDoneCh:
				if err != nil {
					t.Fatalf("live human turn failed after bot broker disconnect: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for live human turn completion after bot broker disconnect")
			}
		})
	}
}

func TestUseBotBrokerFailClosed(t *testing.T) {
	t.Run("manager_ensure_bot_broker_disabled", func(t *testing.T) {
		cfg := &config.Config{MachineID: "m-failclosed", Mode: config.ModeControl}
		mgr := NewManager(cfg, nil, nil, ManagerCallbacks{})
		mgr.brokerMu.Lock()
		mgr.brokerEnabled = true
		mgr.botBroker.enabled = false
		mgr.brokerMu.Unlock()

		client, err := mgr.ensureBotBrokerClient(context.Background())
		if err == nil || client != nil {
			t.Fatalf("expected ensureBotBrokerClient to fail closed when botBroker.enabled=false, got client=%v err=%v", client, err)
		}
		if !strings.Contains(err.Error(), "bot runtime broker is not configured") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("acp_driver_missing_bot_provider", func(t *testing.T) {
		humanCalled := false
		drv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "/nonexistent"})
		defer drv.Shutdown(context.Background())
		drv.SetBrokerProvider(func(context.Context) (*broker.Client, error) {
			humanCalled = true
			return nil, fmt.Errorf("human broker should never be called for UseBotBroker=true")
		}, nil, nil)

		_, _, err := drv.acquireConnForDir(context.Background(), config.CLIPolicy{}, "", true)
		if err == nil {
			t.Fatalf("expected ACPDriver.acquireConnForDir(useBotBroker=true) to fail closed when brokerBotEnsureFn is nil")
		}
		if humanCalled {
			t.Fatalf("ACPDriver fell back to human brokerEnsureFn when UseBotBroker=true")
		}
	})

	t.Run("codex_driver_missing_bot_provider", func(t *testing.T) {
		humanCalled := false
		drv := NewCodexDriver(CodexDriverOptions{DefaultBinary: "/nonexistent"})
		defer drv.Shutdown(context.Background())
		drv.SetBrokerProvider(func(context.Context) (*broker.Client, error) {
			humanCalled = true
			return nil, fmt.Errorf("human broker should never be called for UseBotBroker=true")
		}, nil, nil)

		_, err := drv.ensureConnFor(context.Background(), config.CLIPolicy{}, true)
		if err == nil {
			t.Fatalf("expected CodexDriver.ensureConnFor(useBotBroker=true) to fail closed when brokerBotEnsureFn is nil")
		}
		if humanCalled {
			t.Fatalf("CodexDriver fell back to human brokerEnsureFn when UseBotBroker=true")
		}
	})
}

func TestACPDriverForkSessionPreservesBotBrokerAndAppDataDir(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	root := t.TempDir()
	geminiDir := filepath.Join(root, ".gemini")
	isolatedDir := filepath.Join(geminiDir, "sessions", "iso-fork")
	projDir := filepath.Join(root, "proj")
	for _, d := range []string{geminiDir, isolatedDir, projDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	drv := NewACPDriver(ACPDriverOptions{
		AgentType:      "agy",
		DefaultBinary:  exe,
		ACPArgs:        []string{"-test.run=TestHelperACPServer", "--"},
		ExtraEnv:       []string{"GO_WANT_ACP_HELPER=1", "ACP_FLAVOR=agy"},
		GeminiDir:      geminiDir,
		InitTimeout:    5 * time.Second,
		RequestTimeout: 5 * time.Second,
	})
	defer drv.Shutdown(context.Background())

	policy := config.CLIPolicy{DefaultPermission: "default", AllowFullAccess: true}
	ctx := context.Background()

	// Open a bot-broker session with isolated AppDataDir (in direct mode both ensureFns are nil).
	snap, err := drv.OpenSession(ctx, OpenSessionRequest{
		AgentType:    "agy",
		SessionID:    "bot-iso-src",
		ProjectPath:  projDir,
		AppDataDir:   isolatedDir,
		UseBotBroker: true,
		Policy:       policy,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	forkID, err := drv.ForkSession(ctx, snap.SessionID, projDir, "", -1, policy)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}

	drv.mu.Lock()
	forkMeta := drv.sessions[forkID]
	_, hasHumanDefaultConn := drv.conns[acpConnKey{dirKey: "", botBroker: false}]
	botIsoEntry := drv.conns[acpConnKey{dirKey: isolatedDir, botBroker: true}]
	drv.mu.Unlock()

	if forkMeta == nil {
		t.Fatalf("expected forkMeta for %q", forkID)
	}
	if !forkMeta.botBroker || forkMeta.appDataDir != isolatedDir {
		t.Fatalf("forkMeta lost routing attributes: botBroker=%v appDataDir=%q (want true, %q)",
			forkMeta.botBroker, forkMeta.appDataDir, isolatedDir)
	}
	if hasHumanDefaultConn {
		t.Fatalf("ForkSession unexpectedly spawned a human default connection instead of reusing (isolatedDir, botBroker=true)")
	}
	if botIsoEntry == nil || forkMeta.conn != botIsoEntry.conn {
		t.Fatalf("expected forkMeta to share the (isolatedDir, botBroker=true) connection")
	}
}

func startTestBotBroker(t *testing.T, env *brokerTestEnv) {
	t.Helper()
	botSock := broker.DefaultBotSocketPath(env.cfgDir)
	botLock := broker.DefaultBotLockPath(env.cfgDir)
	botSrv, err := broker.NewServer(broker.Options{
		ConfigDir:      env.cfgDir,
		SocketPath:     botSock,
		LockPath:       botLock,
		BotMode:        true,
		IdleExitTTL:    30 * time.Second,
		OrphanEvictTTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("broker.NewServer(bot): %v", err)
	}
	botCtx, botCancel := context.WithCancel(context.Background())
	botDone := make(chan struct{})
	go func() {
		_ = botSrv.Serve(botCtx)
		close(botDone)
	}()
	t.Cleanup(func() {
		botCancel()
		select {
		case <-botDone:
		case <-time.After(5 * time.Second):
		}
	})
	waitCondition(t, 5*time.Second, func() bool {
		_, err := os.Stat(botSock)
		return err == nil
	}, "bot broker socket creation")
}

func TestCodexMidTurnRestartPart1Part2AndSkillsDurability(t *testing.T) {
	for _, tc := range []struct {
		name               string
		useBotBroker       bool
		completeDisconnect bool
	}{
		{name: "primary_completes_after_reattach", useBotBroker: false, completeDisconnect: false},
		{name: "bot_completes_after_reattach", useBotBroker: true, completeDisconnect: false},
		{name: "primary_completes_during_disconnect", useBotBroker: false, completeDisconnect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := startBrokerTestEnv(t)
			if tc.useBotBroker {
				startTestBotBroker(t, env)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()

			part1Seen := make(chan uint64, 1)
			mgr1 := env.newManager(ManagerCallbacks{
				OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
					if strings.Contains(ev.StreamingMarkdown, "codex-wait-part1-") {
						select {
						case part1Seen <- ev.LiveRevision:
						default:
						}
					}
				},
			})

			releaseFile := filepath.Join(env.cfgDir, "codex-release-"+tc.name)
			doneFile := filepath.Join(env.cfgDir, "codex-done-"+tc.name)
			promptText := "wait:" + releaseFile
			if tc.completeDisconnect {
				promptText += "|" + doneFile
			}
			tid, _, rpcErr := mgr1.CreateSession(ctx, "codex", env.projDir, PromptInput{Text: promptText}, ConfigPatch{
				UseBotBroker: tc.useBotBroker,
			})
			if rpcErr != nil {
				t.Fatalf("CreateSession(codex): %v", rpcErr)
			}

			var revBefore uint64
			select {
			case revBefore = <-part1Seen:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for codex-wait-part1- delta on mgr1")
			}

			mgr1.Detach()

			if tc.completeDisconnect {
				if err := os.WriteFile(releaseFile, []byte("go"), 0o600); err != nil {
					t.Fatalf("write releaseFile: %v", err)
				}
				waitFileExists(t, doneFile, 5*time.Second)
				time.Sleep(50 * time.Millisecond)
			}

			var liveMu sync.Mutex
			var liveSnapshots []string
			var maxRev uint64
			mgr2 := env.newManager(ManagerCallbacks{
				OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
					liveMu.Lock()
					if ev.LiveRevision > maxRev {
						maxRev = ev.LiveRevision
					}
					if ev.StreamingMarkdown != "" {
						liveSnapshots = append(liveSnapshots, ev.StreamingMarkdown)
					}
					liveMu.Unlock()
				},
			})
			defer mgr2.Shutdown(context.Background())

			if err := mgr2.AttachExisting(ctx); err != nil {
				t.Fatalf("mgr2.AttachExisting: %v", err)
			}
			restoredLive, rpcErr := mgr2.GetSessionLiveState(ctx, "codex", tid, env.projDir, false)
			if rpcErr != nil {
				t.Fatalf("mgr2.GetSessionLiveState after AttachExisting: %v", rpcErr)
			}
			if !strings.Contains(restoredLive.StreamingMarkdown, "codex-wait-part1-") {
				t.Fatalf("expected restored Codex snapshot to preserve codex-wait-part1-, got %q", restoredLive.StreamingMarkdown)
			}
			if restoredLive.LiveRevision < revBefore {
				t.Fatalf("expected restored LiveRevision (%d) >= pre-detach rev (%d)", restoredLive.LiveRevision, revBefore)
			}
			foundSkill := false
			for _, cmd := range restoredLive.AvailableCommands {
				if cmd.Name == "deploy-check" {
					foundSkill = true
					break
				}
			}
			if !foundSkill {
				t.Fatalf("expected persisted Codex project skill 'deploy-check' in restored AvailableCommands, got %+v", restoredLive.AvailableCommands)
			}

			turnDoneCh := make(chan error, 2)
			mgr2.AddTurnFinishedListener(func(key SessionKey, err error) {
				if key.AgentType == "codex" && key.SessionID == tid {
					turnDoneCh <- err
				}
			})

			mgr2.ReplayBuffered(ctx)

			if !tc.completeDisconnect {
				if err := os.WriteFile(releaseFile, []byte("go"), 0o600); err != nil {
					t.Fatalf("write releaseFile: %v", err)
				}
			}

			select {
			case err := <-turnDoneCh:
				if err != nil {
					t.Fatalf("reattached Codex turn finished with error: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for reattached Codex turn to finish")
			}

			liveMu.Lock()
			joined := strings.Join(liveSnapshots, "|")
			gotMaxRev := maxRev
			liveMu.Unlock()
			if !strings.Contains(joined, "codex-wait-part1-codex-wait-part2") {
				t.Fatalf("expected complete codex-wait-part1-codex-wait-part2 recovery, got %q", joined)
			}
			if gotMaxRev <= revBefore {
				t.Fatalf("expected monotonic LiveRevision > %d after reattach, got %d", revBefore, gotMaxRev)
			}
		})
	}
}

func TestBrokerRingOverflowTriggersReplayDegraded(t *testing.T) {
	env := startBrokerTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	part1Seen := make(chan struct{}, 1)
	mgr1 := env.newManager(ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			if strings.Contains(ev.StreamingMarkdown, "part1-") {
				select {
				case part1Seen <- struct{}{}:
				default:
				}
			}
		},
	})

	releaseFlood := filepath.Join(env.cfgDir, "overflow-release-flood")
	floodDone := filepath.Join(env.cfgDir, "overflow-flood-done")
	finishTurn := filepath.Join(env.cfgDir, "overflow-finish")
	sid, _, rpcErr := mgr1.CreateSession(ctx, "agy", env.projDir, PromptInput{
		Text: "overflow:" + releaseFlood + "|" + floodDone + "|" + finishTurn,
	}, ConfigPatch{})
	if rpcErr != nil {
		t.Fatalf("CreateSession: %v", rpcErr)
	}

	select {
	case <-part1Seen:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for part1- on mgr1")
	}

	mgr1.Detach()

	// Flood >1000 frames (>512 KiB) while disconnected to force broker ring eviction (DroppedFrames > 0).
	if err := os.WriteFile(releaseFlood, []byte("go"), 0o600); err != nil {
		t.Fatalf("write releaseFlood: %v", err)
	}
	waitFileExists(t, floodDone, 10*time.Second)
	time.Sleep(100 * time.Millisecond)

	var degMu sync.Mutex
	var sawDegradedEvent bool
	var degReason string
	var scanCalls atomic.Int32
	mgr2 := env.newManager(ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			if ev.StreamDegraded {
				degMu.Lock()
				sawDegradedEvent = true
				degReason = ev.StreamDegradedReason
				degMu.Unlock()
			}
		},
		ScanSessionNow: func(_ context.Context, agentType, sessionID string) {
			if agentType == "agy" && sessionID == sid {
				scanCalls.Add(1)
			}
		},
	})
	defer mgr2.Shutdown(context.Background())

	if err := mgr2.AttachExisting(ctx); err != nil {
		t.Fatalf("mgr2.AttachExisting: %v", err)
	}
	mgr2.ReplayBuffered(ctx)

	live, rpcErr := mgr2.GetSessionLiveState(ctx, "agy", sid, env.projDir, false)
	if rpcErr != nil {
		t.Fatalf("mgr2.GetSessionLiveState: %v", rpcErr)
	}
	if !live.StreamDegraded {
		t.Fatalf("expected SessionLiveState.StreamDegraded == true after ring overflow, got %+v", live)
	}
	degMu.Lock()
	gotDegEv := sawDegradedEvent
	gotReason := degReason
	degMu.Unlock()
	if !gotDegEv || strings.TrimSpace(gotReason) == "" {
		t.Fatalf("expected OnLiveUpdate with StreamDegraded=true and non-empty reason, got saw=%v reason=%q", gotDegEv, gotReason)
	}
	if scanCalls.Load() == 0 {
		t.Fatalf("expected ScanSessionNow to be triggered on replay degradation")
	}

	// Cleanly release the turn so Shutdown finishes promptly.
	_ = os.WriteFile(finishTurn, []byte("done"), 0o600)
}

func TestCodexMidTurnStartRestartRecovery(t *testing.T) {
	t.Run("success_recovers_turn_id", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		mgr1 := env.newManager(ManagerCallbacks{})
		tid, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "codex", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession(codex): %v", rpcErr)
		}

		releaseFile := filepath.Join(env.cfgDir, "codex-delay-ok-release")
		startedMarker := filepath.Join(env.cfgDir, "codex-delay-ok-started")
		promptErrCh := make(chan *protocol.RPCError, 1)
		go func() {
			promptErrCh <- mgr1.SendPrompt(ctx, "codex", tid, env.projDir, PromptInput{
				Text: "delay-start-ok:" + releaseFile + "|" + startedMarker,
			}, ConfigPatch{})
		}()

		waitFileExists(t, startedMarker, 5*time.Second)

		// Detach while turn/start RPC is still in flight (before response or turn/started).
		mgr1.Detach()
		<-promptErrCh

		// Release turn/start response while disconnected.
		if err := os.WriteFile(releaseFile, []byte("go"), 0o600); err != nil {
			t.Fatalf("write releaseFile: %v", err)
		}
		time.Sleep(80 * time.Millisecond)

		var deltaMu sync.Mutex
		var sawDelta bool
		mgr2 := env.newManager(ManagerCallbacks{
			OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
				if strings.Contains(ev.StreamingMarkdown, "delayed-turn-ok") {
					deltaMu.Lock()
					sawDelta = true
					deltaMu.Unlock()
				}
			},
		})
		defer mgr2.Shutdown(context.Background())

		if err := mgr2.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr2.AttachExisting: %v", err)
		}
		turnDoneCh := make(chan error, 2)
		mgr2.AddTurnFinishedListener(func(key SessionKey, err error) {
			if key.AgentType == "codex" && key.SessionID == tid {
				turnDoneCh <- err
			}
		})

		mgr2.ReplayBuffered(ctx)

		select {
		case err := <-turnDoneCh:
			if err != nil {
				t.Fatalf("expected delayed turn/start to succeed cleanly, got error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for delayed Codex turn completion")
		}
		if mgr2.IsSessionBusy("codex", tid) {
			t.Fatalf("expected Codex session %s to be idle after completion", tid)
		}
		deltaMu.Lock()
		gotDelta := sawDelta
		deltaMu.Unlock()
		if !gotDelta {
			t.Fatalf("expected mgr2 to receive delayed-turn-ok delta")
		}
	})

	t.Run("jsonrpc_error_finishes_with_error", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		mgr1 := env.newManager(ManagerCallbacks{})
		tid, _, rpcErr := mgr1.OpenNewEmptySession(ctx, "codex", env.projDir, ConfigPatch{})
		if rpcErr != nil {
			t.Fatalf("OpenNewEmptySession(codex): %v", rpcErr)
		}

		releaseFile := filepath.Join(env.cfgDir, "codex-delay-err-release")
		startedMarker := filepath.Join(env.cfgDir, "codex-delay-err-started")
		promptErrCh := make(chan *protocol.RPCError, 1)
		go func() {
			promptErrCh <- mgr1.SendPrompt(ctx, "codex", tid, env.projDir, PromptInput{
				Text: "delay-start-err:" + releaseFile + "|" + startedMarker,
			}, ConfigPatch{})
		}()

		waitFileExists(t, startedMarker, 5*time.Second)

		// Detach while turn/start RPC is still in flight.
		mgr1.Detach()
		<-promptErrCh

		// Release turn/start JSON-RPC error response while disconnected.
		if err := os.WriteFile(releaseFile, []byte("go"), 0o600); err != nil {
			t.Fatalf("write releaseFile: %v", err)
		}
		time.Sleep(80 * time.Millisecond)

		mgr2 := env.newManager(ManagerCallbacks{})
		defer mgr2.Shutdown(context.Background())

		if err := mgr2.AttachExisting(ctx); err != nil {
			t.Fatalf("mgr2.AttachExisting: %v", err)
		}
		if !mgr2.IsSessionBusy("codex", tid) {
			t.Fatalf("expected reattached Codex thread %s to be busy before replaying error", tid)
		}

		turnDoneCh := make(chan error, 2)
		mgr2.AddTurnFinishedListener(func(key SessionKey, err error) {
			if key.AgentType == "codex" && key.SessionID == tid {
				turnDoneCh <- err
			}
		})

		mgr2.ReplayBuffered(ctx)

		select {
		case err := <-turnDoneCh:
			if err == nil || !strings.Contains(err.Error(), "rate limit exceeded") {
				t.Fatalf("expected turn/start JSON-RPC error 'rate limit exceeded', got %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for reattached Codex turn/start error recovery (session wedged in running)")
		}

		if mgr2.IsSessionBusy("codex", tid) {
			t.Fatalf("expected Codex session %s not to remain wedged in running after turn/start error", tid)
		}
		live, rpcErr := mgr2.GetSessionLiveState(ctx, "codex", tid, env.projDir, false)
		if rpcErr != nil {
			t.Fatalf("mgr2.GetSessionLiveState: %v", rpcErr)
		}
		if live.Status != "error" || live.LastOutcome == nil || live.LastOutcome.State != "error" {
			t.Fatalf("expected error status and TurnOutcome{State:error}, got status=%q outcome=%+v", live.Status, live.LastOutcome)
		}
	})
}

func TestDeterministicInteractionIDAcrossRestartDualBroker(t *testing.T) {
	for _, tc := range []struct {
		name         string
		agentType    string
		useBotBroker bool
	}{
		{name: "acp_primary", agentType: "agy", useBotBroker: false},
		{name: "acp_bot", agentType: "agy", useBotBroker: true},
		{name: "codex_primary", agentType: "codex", useBotBroker: false},
		{name: "codex_bot", agentType: "codex", useBotBroker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := startBrokerTestEnv(t)
			if tc.useBotBroker {
				startTestBotBroker(t, env)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()

			req1Ch := make(chan protocol.PendingInteraction, 2)
			mgr1 := env.newManager(ManagerCallbacks{})
			mgr1.AddInteractionRequestedListener(func(_ SessionKey, item protocol.PendingInteraction) {
				req1Ch <- item
			})

			decisionLog := filepath.Join(env.cfgDir, "det-decision-"+tc.name+".json")
			promptText := "perm:|" + decisionLog
			decision := "allow-once"
			if tc.agentType == "codex" {
				promptText = "approve:" + decisionLog
				decision = "accept"
			}
			sid, _, rpcErr := mgr1.CreateSession(ctx, tc.agentType, env.projDir, PromptInput{Text: promptText}, ConfigPatch{
				UseBotBroker: tc.useBotBroker,
			})
			if rpcErr != nil {
				t.Fatalf("CreateSession(%s): %v", tc.agentType, rpcErr)
			}

			var item1 protocol.PendingInteraction
			select {
			case item1 = <-req1Ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for pending interaction on mgr1")
			}
			if !strings.HasPrefix(item1.InteractionID, "int-") {
				t.Fatalf("expected deterministic int- prefix, got %q", item1.InteractionID)
			}

			mgr1.Detach()

			mgr2 := env.newManager(ManagerCallbacks{})
			defer mgr2.Shutdown(context.Background())

			if err := mgr2.AttachExisting(ctx); err != nil {
				t.Fatalf("mgr2.AttachExisting: %v", err)
			}

			turnDoneCh := make(chan error, 2)
			mgr2.AddTurnFinishedListener(func(key SessionKey, err error) {
				if key.AgentType == tc.agentType && key.SessionID == sid {
					turnDoneCh <- err
				}
			})

			mgr2.ReplayBuffered(ctx)

			// Immediately after ReplayBuffered returns (no sleep/polling), the pending interaction
			// must already be synchronously registered with the exact same deterministic interaction_id.
			live, rpcErr := mgr2.GetSessionLiveState(ctx, tc.agentType, sid, env.projDir, false)
			if rpcErr != nil {
				t.Fatalf("mgr2.GetSessionLiveState: %v", rpcErr)
			}
			if len(live.PendingInteractions) != 1 {
				t.Fatalf("expected 1 synchronously registered pending interaction immediately after ReplayBuffered, got %d", len(live.PendingInteractions))
			}
			if live.PendingInteractions[0].InteractionID != item1.InteractionID {
				t.Fatalf("interaction_id changed across restart: before=%q after=%q", item1.InteractionID, live.PendingInteractions[0].InteractionID)
			}

			if rpcErr := mgr2.RespondInteraction(ctx, tc.agentType, sid, InteractionResponse{
				InteractionID: item1.InteractionID,
				Decision:      decision,
			}); rpcErr != nil {
				t.Fatalf("mgr2.RespondInteraction: %v", rpcErr)
			}

			select {
			case err := <-turnDoneCh:
				if err != nil {
					t.Fatalf("turn finished with error after deterministic interaction response: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for turn completion after responding to replayed interaction")
			}
		})
	}
}

func TestDetachDrainsInFlightStdoutBeforeSnapshotSync(t *testing.T) {
	env := startBrokerTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Ensure a real broker process via a direct broker client so we can inspect persisted metadata.
	bc, _, err := broker.Dial(ctx, env.sockPath, broker.ClientHandlers{})
	if err != nil {
		t.Fatalf("broker.Dial: %v", err)
	}
	defer bc.Close()

	// Create a manager with an OnLiveUpdate hook that blocks while frame 2 is being dispatched,
	// so Detach() races directly with the in-flight OnStdout dispatch.
	inFlightStarted := make(chan struct{})
	releaseInFlight := make(chan struct{})
	var blockedOnce sync.Once

	mgr := env.newManager(ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			if strings.Contains(ev.StreamingMarkdown, "INFLIGHT-DELTA") {
				blockedOnce.Do(func() {
					close(inFlightStarted)
					<-releaseInFlight
				})
			}
		},
	})
	mgr.streamThrottle = time.Nanosecond // emit immediately on every delta

	// Wire a broker-backed Codex connection into mgr + its CodexDriver.
	drv := mgr.drivers["codex"].(*CodexDriver)
	mgr.brokerMu.Lock()
	mgr.brokerClient = bc
	mgr.brokerClientGen = 1
	mgr.brokerMu.Unlock()

	procSnap, err := bc.EnsureProc(ctx, broker.EnsureProcRequest{
		AgentType: "codex",
	})
	if err != nil {
		t.Fatalf("EnsureProc: %v", err)
	}

	conn := newBrokerJSONRPCConn(ctx, bc, procSnap.ProcID, "", 0, rpcHandlers{
		OnNotification: drv.handleNotification,
	})
	drv.mu.Lock()
	drv.conn = conn
	drv.threads["th-detach-race"] = &codexThreadMeta{
		threadID:     "th-detach-race",
		projectPath:  env.projDir,
		turnActive:   true,
		activeTurnID: "turn-1",
	}
	drv.mu.Unlock()

	key := SessionKey{AgentType: "codex", SessionID: "th-detach-race"}
	mgr.mu.Lock()
	mgr.sessions[key] = &managedSession{
		key:         key,
		projectPath: env.projDir,
		status:      "running",
		pending:     make(map[string]protocol.PendingInteraction),
		activeTurn: &activeTurnState{
			turnID: "turn-1",
		},
	}
	mgr.mu.Unlock()

	mgr.brokerMu.Lock()
	mgr.brokerConns[procSnap.ProcID] = conn
	mgr.brokerMu.Unlock()

	handlers := mgr.brokerClientHandlers(1)
	deltaLine := []byte(`{"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{"threadId":"th-detach-race","turnId":"turn-1","itemId":"item-1","delta":"INFLIGHT-DELTA"}}`)

	// Kick off an in-flight OnStdout dispatch on another goroutine.
	stdoutDone := make(chan struct{})
	go func() {
		defer close(stdoutDone)
		handlers.OnStdout(procSnap.ProcID, 7, deltaLine, false)
	}()

	select {
	case <-inFlightStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for in-flight OnStdout dispatch to reach OnLiveUpdate")
	}

	// Start Detach() while OnStdout(seq=7) is still mid-dispatch.
	detachDone := make(chan struct{})
	go func() {
		defer close(detachDone)
		mgr.Detach()
	}()

	// Detach MUST NOT finish before the in-flight OnStdout dispatch completes.
	select {
	case <-detachDone:
		t.Fatalf("Detach() completed while OnStdout(seq=7) was still in-flight")
	case <-time.After(80 * time.Millisecond):
	}

	// Unblock OnStdout(seq=7) and wait for both OnStdout and Detach to finish.
	close(releaseInFlight)
	select {
	case <-stdoutDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for OnStdout to finish")
	}
	select {
	case <-detachDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for Detach() to finish")
	}

	// Inspect the broker's persisted session metadata via a fresh Status query.
	st, err := broker.QueryStatus(ctx, broker.DefaultSocketPath(env.cfgDir))
	if err != nil {
		t.Fatalf("QueryStatus: %v", err)
	}
	var persisted *codexPersistedThread
	for _, p := range st.Procs {
		if p.ProcID != procSnap.ProcID {
			continue
		}
		if raw, ok := p.Sessions["th-detach-race"]; ok {
			var pt codexPersistedThread
			if err := json.Unmarshal(raw, &pt); err != nil {
				t.Fatalf("unmarshal persisted thread: %v", err)
			}
			persisted = &pt
		}
	}
	if persisted == nil || persisted.ActiveTurnSnapshot == nil {
		t.Fatalf("expected persisted ActiveTurnSnapshot after Detach, got %+v", persisted)
	}
	if persisted.ActiveTurnSnapshot.LastAckedBrokerSeq != 7 {
		t.Fatalf("expected LastAckedBrokerSeq=7, got %d", persisted.ActiveTurnSnapshot.LastAckedBrokerSeq)
	}
	gotMD := joinLiveSegmentsMarkdown(persisted.ActiveTurnSnapshot.Segments)
	if gotMD != "INFLIGHT-DELTA" {
		t.Fatalf("expected persisted snapshot to contain INFLIGHT-DELTA matching seq=7, got %q", gotMD)
	}
}

func TestMultiSessionSharedBrokerReplayDeduplicatesAlreadySnapshottedDeltas(t *testing.T) {
	t.Run("codex_shared_proc", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		// Use a tiny fake script that emits 5 scripted Codex delta frames across thread A and thread B.
		script := filepath.Join(env.cfgDir, "codex-multi-replay.sh")
		scriptBody := `#!/bin/sh
echo '{"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{"threadId":"th-A","turnId":"turn-A","itemId":"iA","delta":"A1-"}}'
echo '{"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{"threadId":"th-B","turnId":"turn-B","itemId":"iB","delta":"B1-"}}'
echo '{"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{"threadId":"th-B","turnId":"turn-B","itemId":"iB","delta":"B2-"}}'
echo '{"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{"threadId":"th-B","turnId":"turn-B","itemId":"iB","delta":"B3"}}'
echo '{"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{"threadId":"th-A","turnId":"turn-A","itemId":"iA","delta":"A2"}}'
sleep 30
`
		if err := os.WriteFile(script, []byte(scriptBody), 0o700); err != nil {
			t.Fatalf("write script: %v", err)
		}

		// Update broker config to allow this script as codex binary.
		env.cfg.CLIPolicies["codex"] = config.CLIPolicy{DefaultPermission: "default", AllowFullAccess: true, BinaryPath: script}
		if err := config.Save(filepath.Join(env.cfgDir, "config.yaml"), env.cfg); err != nil {
			t.Fatalf("config.Save: %v", err)
		}

		// Dial broker, spawn the process, wait until all 5 frames are buffered, and seed metadata:
		//   th-A has LastAckedBrokerSeq=0 (no snapshot yet -> forces proc cursor.afterSeq=0)
		//   th-B has LastAckedBrokerSeq=3 with snapshot already containing "B1-B2-"
		bc, _, err := broker.Dial(ctx, env.sockPath, broker.ClientHandlers{ManualAck: true})
		if err != nil {
			t.Fatalf("broker.Dial: %v", err)
		}
		procSnap, err := bc.EnsureProc(ctx, broker.EnsureProcRequest{
			AgentType: "codex",
		})
		if err != nil {
			t.Fatalf("EnsureProc: %v", err)
		}

		// Wait until broker has buffered all 5 stdout lines from the script.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			st, stErr := bc.Status(ctx)
			if stErr == nil && st != nil {
				found := false
				for _, p := range st.Procs {
					if p.ProcID == procSnap.ProcID && p.BufferEndSeq >= 5 {
						found = true
						break
					}
				}
				if found {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}

		metaA, _ := json.Marshal(codexPersistedThread{
			ThreadID:     "th-A",
			ProjectPath:  env.projDir,
			TurnActive:   true,
			ActiveTurnID: "turn-A",
		})
		metaB, _ := json.Marshal(codexPersistedThread{
			ThreadID:     "th-B",
			ProjectPath:  env.projDir,
			TurnActive:   true,
			ActiveTurnID: "turn-B",
			ActiveTurnSnapshot: &ActiveTurnSnapshot{
				LiveRevision: 4,
				TurnID:       "turn-B",
				Segments: []protocol.LiveSegment{
					{SegmentID: "iB", Status: "streaming", Markdown: "B1-B2-"},
				},
				LastAckedBrokerSeq: 3,
			},
		})
		_ = bc.UpsertSession(procSnap.ProcID, "th-A", metaA)
		_ = bc.UpsertSession(procSnap.ProcID, "th-B", metaB)
		_, _ = bc.Status(ctx) // barrier
		_ = bc.Close()

		// Attach + Replay with a fresh Manager.
		mgr := env.newManager(ManagerCallbacks{})
		defer mgr.Shutdown(context.Background())

		if err := mgr.AttachExisting(ctx); err != nil {
			t.Fatalf("AttachExisting: %v", err)
		}
		mgr.ReplayBuffered(ctx)

		liveA, rpcErr := mgr.GetSessionLiveState(ctx, "codex", "th-A", env.projDir, false)
		if rpcErr != nil {
			t.Fatalf("GetSessionLiveState(th-A): %v", rpcErr)
		}
		if liveA.StreamingMarkdown != "A1-A2" {
			t.Fatalf("expected th-A to receive full replayed text 'A1-A2', got %q", liveA.StreamingMarkdown)
		}

		liveB, rpcErr := mgr.GetSessionLiveState(ctx, "codex", "th-B", env.projDir, false)
		if rpcErr != nil {
			t.Fatalf("GetSessionLiveState(th-B): %v", rpcErr)
		}
		if liveB.StreamingMarkdown != "B1-B2-B3" {
			t.Fatalf("expected th-B to deduplicate already-snapshotted seq<=3 and apply seq=4 ('B1-B2-B3'), got %q", liveB.StreamingMarkdown)
		}
	})

	t.Run("acp_shared_proc", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		script := filepath.Join(env.cfgDir, "acp-multi-replay.sh")
		scriptBody := `#!/bin/sh
echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-A","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"A1-"}}}}'
echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-B","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"B1-"}}}}'
echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-B","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"B2-"}}}}'
echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-B","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"B3"}}}}'
echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-A","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"A2"}}}}'
sleep 30
`
		if err := os.WriteFile(script, []byte(scriptBody), 0o700); err != nil {
			t.Fatalf("write script: %v", err)
		}

		env.cfg.CLIPolicies["agy"] = config.CLIPolicy{DefaultPermission: "default", AllowFullAccess: true, BinaryPath: script}
		if err := config.Save(filepath.Join(env.cfgDir, "config.yaml"), env.cfg); err != nil {
			t.Fatalf("config.Save: %v", err)
		}

		bc, _, err := broker.Dial(ctx, env.sockPath, broker.ClientHandlers{ManualAck: true})
		if err != nil {
			t.Fatalf("broker.Dial: %v", err)
		}
		procSnap, err := bc.EnsureProc(ctx, broker.EnsureProcRequest{
			AgentType: "agy",
		})
		if err != nil {
			t.Fatalf("EnsureProc: %v", err)
		}

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			st, stErr := bc.Status(ctx)
			if stErr == nil && st != nil {
				found := false
				for _, p := range st.Procs {
					if p.ProcID == procSnap.ProcID && p.BufferEndSeq >= 5 {
						found = true
						break
					}
				}
				if found {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}

		metaA, _ := json.Marshal(acpPersistedSession{
			SessionID:   "s-A",
			ProjectPath: env.projDir,
			ActiveTurn:  true,
			TurnID:      "turn-A",
		})
		metaB, _ := json.Marshal(acpPersistedSession{
			SessionID:   "s-B",
			ProjectPath: env.projDir,
			ActiveTurn:  true,
			TurnID:      "turn-B",
			ActiveTurnSnapshot: &ActiveTurnSnapshot{
				LiveRevision: 4,
				TurnID:       "turn-B",
				Segments: []protocol.LiveSegment{
					{SegmentID: "seg-1", Status: "streaming", Markdown: "B1-B2-"},
				},
				LastAckedBrokerSeq: 3,
			},
		})
		_ = bc.UpsertSession(procSnap.ProcID, "s-A", metaA)
		_ = bc.UpsertSession(procSnap.ProcID, "s-B", metaB)
		_, _ = bc.Status(ctx)
		_ = bc.Close()

		mgr := env.newManager(ManagerCallbacks{})
		defer mgr.Shutdown(context.Background())

		if err := mgr.AttachExisting(ctx); err != nil {
			t.Fatalf("AttachExisting: %v", err)
		}
		mgr.ReplayBuffered(ctx)

		liveA, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "s-A", env.projDir, false)
		if rpcErr != nil {
			t.Fatalf("GetSessionLiveState(s-A): %v", rpcErr)
		}
		if liveA.StreamingMarkdown != "A1-A2" {
			t.Fatalf("expected s-A to receive full replayed text 'A1-A2', got %q", liveA.StreamingMarkdown)
		}

		liveB, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "s-B", env.projDir, false)
		if rpcErr != nil {
			t.Fatalf("GetSessionLiveState(s-B): %v", rpcErr)
		}
		if liveB.StreamingMarkdown != "B1-B2-B3" {
			t.Fatalf("expected s-B to deduplicate already-snapshotted seq<=3 and apply seq=4 ('B1-B2-B3'), got %q", liveB.StreamingMarkdown)
		}
	})
}
