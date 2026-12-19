package protocol

import (
	"bytes"
	"encoding/json"
	"math"
	"os/exec"
	"strings"
	"testing"
)

func TestCanonicalWriteBytesDeterminism(t *testing.T) {
	envA := SignedWriteEnvelope{
		ReqID:     "req-1",
		MachineID: "m-01",
		Action:    ActionSendPrompt,
		IssuedAt:  1796220000,
		Nonce:     "abcd1234",
		Payload:   json.RawMessage(`{"text": "hello", "agent": "codex", "nested": {"b": 2, "a": 1}}`),
		OwnerSig:  "sig-a",
	}
	envB := SignedWriteEnvelope{
		ReqID:     "req-1",
		MachineID: "m-01",
		Action:    ActionSendPrompt,
		IssuedAt:  1796220000,
		Nonce:     "abcd1234",
		Payload:   json.RawMessage("  {  \"nested\": {\"a\":1,\"b\":2}, \"agent\":\"codex\", \"text\":\"hello\" } \n\t "),
		OwnerSig:  "different-sig-must-be-ignored",
	}

	bA, err := CanonicalWriteBytes(envA)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(envA) error: %v", err)
	}
	bB, err := CanonicalWriteBytes(envB)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(envB) error: %v", err)
	}
	if !bytes.Equal(bA, bB) {
		t.Fatalf("canonical bytes mismatch:\nA=%s\nB=%s", bA, bB)
	}
	if bytes.Contains(bA, []byte("owner_sig")) || bytes.Contains(bA, []byte("sig-a")) {
		t.Fatalf("canonical bytes must exclude owner_sig: %s", bA)
	}
}

func TestCanonicalWriteBytesJSParity(t *testing.T) {
	tests := []struct {
		name     string
		env      SignedWriteEnvelope
		expected string
	}{
		{
			name: "html_chars_in_values_and_keys_nested_arrays_numbers",
			env: SignedWriteEnvelope{
				ReqID:     "req-html",
				MachineID: "m-01",
				Action:    ActionSendPrompt,
				IssuedAt:  1796220000,
				Nonce:     "nonce-1",
				Payload: json.RawMessage(`{
					"z_key": [true, false, null, 0, -42, 3.14, 9007199254740991, {"b": "x & y", "a": "<tag>a && b -> c</tag>"}],
					"a<b>&c": "if (a < b && c > d) { return \"ok\"; }",
					"empty_arr": [],
					"empty_obj": {}
				}`),
				OwnerSig: "ignored-sig",
			},
			expected: `{"action":"send_prompt","issued_at":1796220000,"machine_id":"m-01","nonce":"nonce-1","payload":{"a<b>&c":"if (a < b && c > d) { return \"ok\"; }","empty_arr":[],"empty_obj":{},"z_key":[true,false,null,0,-42,3.14,9007199254740991,{"a":"<tag>a && b -> c</tag>","b":"x & y"}]},"req_id":"req-html"}`,
		},
		{
			name: "empty_payload_becomes_null",
			env: SignedWriteEnvelope{
				ReqID:     "req-empty",
				MachineID: "m-02",
				Action:    ActionAbortSession,
				IssuedAt:  1796220001,
				Nonce:     "nonce-2",
				Payload:   nil,
			},
			expected: `{"action":"abort_session","issued_at":1796220001,"machine_id":"m-02","nonce":"nonce-2","payload":null,"req_id":"req-empty"}`,
		},
		{
			name: "whitespace_only_payload_becomes_null",
			env: SignedWriteEnvelope{
				ReqID:     "req-ws",
				MachineID: "m-02",
				Action:    ActionAbortSession,
				IssuedAt:  1796220001,
				Nonce:     "nonce-3",
				Payload:   json.RawMessage("   \t\n "),
			},
			expected: `{"action":"abort_session","issued_at":1796220001,"machine_id":"m-02","nonce":"nonce-3","payload":null,"req_id":"req-ws"}`,
		},
		{
			name: "explicit_null_payload",
			env: SignedWriteEnvelope{
				ReqID:     "req-null",
				MachineID: "m-02",
				Action:    ActionAbortSession,
				IssuedAt:  1796220001,
				Nonce:     "nonce-4",
				Payload:   json.RawMessage(`null`),
			},
			expected: `{"action":"abort_session","issued_at":1796220001,"machine_id":"m-02","nonce":"nonce-4","payload":null,"req_id":"req-null"}`,
		},
		{
			name: "html_chars_in_envelope_fields",
			env: SignedWriteEnvelope{
				ReqID:     "req<1>&2",
				MachineID: "m>01",
				Action:    ActionSendPrompt,
				IssuedAt:  1796220002,
				Nonce:     "n&1",
				Payload:   json.RawMessage(`"raw <string> & value"`),
			},
			expected: `{"action":"send_prompt","issued_at":1796220002,"machine_id":"m>01","nonce":"n&1","payload":"raw <string> & value","req_id":"req<1>&2"}`,
		},
		{
			name: "utf16_supplementary_key_order_matches_js",
			env: SignedWriteEnvelope{
				ReqID:     "req-u16",
				MachineID: "m-01",
				Action:    ActionSendPrompt,
				IssuedAt:  1796220003,
				Nonce:     "nonce-u16",
				Payload:   json.RawMessage("{\"\uE000\":1,\"\U0001F600\":2}"),
			},
			expected: "{\"action\":\"send_prompt\",\"issued_at\":1796220003,\"machine_id\":\"m-01\",\"nonce\":\"nonce-u16\",\"payload\":{\"\U0001F600\":2,\"\uE000\":1},\"req_id\":\"req-u16\"}",
		},
		{
			name: "control_chars_and_line_separators_match_js",
			env: SignedWriteEnvelope{
				ReqID:     "req-esc",
				MachineID: "m-01",
				Action:    ActionSendPrompt,
				IssuedAt:  1796220004,
				Nonce:     "nonce-esc",
				Payload:   json.RawMessage("{\"k\u2028\u2029\":\"\\b\\f\\n\\r\\t\\\"\\\\\\u0000\\u0001\\u000b\\u000e\\u001f\x7f<>&\u2028\u2029\U0001F600中文\"}"),
			},
			expected: "{\"action\":\"send_prompt\",\"issued_at\":1796220004,\"machine_id\":\"m-01\",\"nonce\":\"nonce-esc\",\"payload\":{\"k\u2028\u2029\":\"\\b\\f\\n\\r\\t\\\"\\\\\\u0000\\u0001\\u000b\\u000e\\u001f\x7f<>&\u2028\u2029\U0001F600中文\"},\"req_id\":\"req-esc\"}",
		},
		{
			name: "numbers_match_es6_canonical_format",
			env: SignedWriteEnvelope{
				ReqID:     "req-num",
				MachineID: "m-01",
				Action:    ActionSendPrompt,
				IssuedAt:  1796220005,
				Nonce:     "nonce-num",
				Payload: json.RawMessage(`[
					-0, -0.0, 0.0, 1.0, 1e2, 4.50, 2e-3,
					1e-6, 1e-7, 1.23e-6, 1.23e-7, 9.999999e-7,
					1e20, 1e21, 1.23e20, 1.23e21,
					-1e-6, -1e-7, -1e20, -1e21,
					333333333.33333329, 0.000000000000000000000000001,
					5e-324, 1.7976931348623157e+308
				]`),
			},
			expected: `{"action":"send_prompt","issued_at":1796220005,"machine_id":"m-01","nonce":"nonce-num","payload":[0,0,0,1,100,4.5,0.002,0.000001,1e-7,0.00000123,1.23e-7,9.999999e-7,100000000000000000000,1e+21,123000000000000000000,1.23e+21,-0.000001,-1e-7,-100000000000000000000,-1e+21,333333333.3333333,1e-27,5e-324,1.7976931348623157e+308],"req_id":"req-num"}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CanonicalWriteBytes(tc.env)
			if err != nil {
				t.Fatalf("CanonicalWriteBytes() unexpected error: %v", err)
			}
			if string(got) != tc.expected {
				t.Fatalf("byte parity mismatch:\ngot:  %s\nwant: %s", string(got), tc.expected)
			}
		})
	}
}

func TestCanonicalWriteBytesValidationErrors(t *testing.T) {
	validBase := func() SignedWriteEnvelope {
		return SignedWriteEnvelope{
			ReqID:     "req-1",
			MachineID: "m-01",
			Action:    ActionSendPrompt,
			IssuedAt:  1796220000,
			Nonce:     "nonce-1",
			Payload:   json.RawMessage(`{"text":"ok"}`),
		}
	}

	tests := []struct {
		name   string
		mutate func(*SignedWriteEnvelope)
	}{
		{
			name:   "missing_req_id",
			mutate: func(e *SignedWriteEnvelope) { e.ReqID = "" },
		},
		{
			name:   "missing_machine_id",
			mutate: func(e *SignedWriteEnvelope) { e.MachineID = "" },
		},
		{
			name:   "missing_action",
			mutate: func(e *SignedWriteEnvelope) { e.Action = "" },
		},
		{
			name:   "missing_issued_at",
			mutate: func(e *SignedWriteEnvelope) { e.IssuedAt = 0 },
		},
		{
			name:   "missing_nonce",
			mutate: func(e *SignedWriteEnvelope) { e.Nonce = "" },
		},
		{
			name:   "malformed_payload_json",
			mutate: func(e *SignedWriteEnvelope) { e.Payload = json.RawMessage(`{"text":`) },
		},
		{
			name:   "trailing_json_object",
			mutate: func(e *SignedWriteEnvelope) { e.Payload = json.RawMessage(`{"a":1}{"b":2}`) },
		},
		{
			name:   "trailing_json_primitive",
			mutate: func(e *SignedWriteEnvelope) { e.Payload = json.RawMessage(`{"a":1} null`) },
		},
		{
			name:   "trailing_non_json_garbage",
			mutate: func(e *SignedWriteEnvelope) { e.Payload = json.RawMessage(`{"a":1} garbage`) },
		},
		{
			name:   "trailing_comma",
			mutate: func(e *SignedWriteEnvelope) { e.Payload = json.RawMessage(`{"a":1},`) },
		},
		{
			name:   "overflow_number_rejected",
			mutate: func(e *SignedWriteEnvelope) { e.Payload = json.RawMessage(`{"x":1e400}`) },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := validBase()
			tc.mutate(&env)
			if got, err := CanonicalWriteBytes(env); err == nil {
				t.Fatalf("expected error for %s, got canonical bytes: %s", tc.name, got)
			}
		})
	}
}

func TestWriteCanonicalNumberErrors(t *testing.T) {
	badNumbers := []json.Number{"NaN", "Infinity", "-Infinity", "1e400", "-1e400", "not-a-number"}
	for _, n := range badNumbers {
		var buf bytes.Buffer
		if err := writeCanonicalNumber(&buf, n); err == nil {
			t.Fatalf("writeCanonicalNumber(%q) expected error, got %q", n, buf.String())
		}
	}

	for _, f := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		var buf bytes.Buffer
		if err := writeCanonicalFloat(&buf, f); err == nil {
			t.Fatalf("writeCanonicalFloat(%v) expected error, got %q", f, buf.String())
		}
	}

	var buf bytes.Buffer
	if err := writeCanonicalJSON(&buf, struct{}{}); err == nil {
		t.Fatalf("writeCanonicalJSON(struct{}{}) expected error, got %q", buf.String())
	}
}

func TestCanonicalWriteBytesCrossCheckNode(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available in PATH")
	}

	payloadJSON := `{
		"esc": "\b\f\n\r\t\"\\\u0000\u0001\u0007\u000b\u000e\u001f` + "\x7f" + `<>&` + "\u2028\u2029\U0001F600" + `中文",
		"` + "\uE000" + `": 1,
		"` + "\U0001F600" + `": 2,
		"key` + "\u2028" + `sep` + "\u2029" + `": "v",
		"nums": [
			-0, -0.0, 0.0, 1.0, 1e2, -42.0, 3.14, 0.5, 0.000001,
			1e-6, 1e-7, 1.23e-6, 1.23e-7, 9.999999e-7, 1.0000001e-6,
			1e20, 1e21, 1.23e20, 1.23e21, 9007199254740991,
			-1e-6, -1e-7, -1e20, -1e21,
			333333333.33333329, 0.000000000000000000000000001,
			5e-324, 1.7976931348623157e+308
		]
	}`

	env := SignedWriteEnvelope{
		ReqID:     "req-node-parity",
		MachineID: "m-01",
		Action:    ActionSendPrompt,
		IssuedAt:  1796220099,
		Nonce:     "nonce-node",
		Payload:   json.RawMessage(payloadJSON),
	}

	got, err := CanonicalWriteBytes(env)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes() error: %v", err)
	}

	jsScript := `
const fs = require('fs');
const payload = JSON.parse(fs.readFileSync(0, 'utf8'));
function canonicalize(v) {
  if (v === null || typeof v !== 'object') return JSON.stringify(v);
  if (Array.isArray(v)) return '[' + v.map(canonicalize).join(',') + ']';
  const keys = Object.keys(v).sort();
  return '{' + keys.map(k => JSON.stringify(k) + ':' + canonicalize(v[k])).join(',') + '}';
}
const env = {
  action: "send_prompt",
  issued_at: 1796220099,
  machine_id: "m-01",
  nonce: "nonce-node",
  payload,
  req_id: "req-node-parity",
};
process.stdout.write(canonicalize(env));
`
	cmd := exec.Command(nodePath, "-e", jsScript)
	cmd.Stdin = bytes.NewBufferString(payloadJSON)
	want, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node execution failed: %v\noutput: %s", err, want)
	}

	if !bytes.Equal(got, want) {
		t.Fatalf("Go vs Node JSON.stringify mismatch:\ngo:   %s\nnode: %s", got, want)
	}
}

func TestIsControlWriteAction(t *testing.T) {
	writeActions := []string{
		ActionSendPrompt,
		ActionCreateSession,
		ActionAbortSession,
		ActionTmuxSendKeys,
		ActionSetMachineMode,
		ActionSetSessionConfig,
		ActionRespondInteraction,
		ActionTakeoverNative,
		ActionRewindSession,
		ActionForkSession,
		ActionCancelQueuedPrompt,
		ActionInsertQueuedPrompt,
	}
	for _, a := range writeActions {
		if !IsControlWriteAction(a) {
			t.Fatalf("expected %q to require write signature", a)
		}
	}

	readAndOtherActions := []string{
		ActionListSessions,
		ActionReadMessages,
		ActionMarkRead,
		ActionSetWatch,
		ActionSetPin,
		ActionDismissError,
		ActionGitDiff,
		ActionCheckpointDiff,
		ActionFileTree,
		ActionFileRead,
		ActionTmuxTail,
		ActionGetCLICatalog,
		ActionGetSessionLiveState,
		"",
		"unknown_action",
	}
	for _, a := range readAndOtherActions {
		if IsControlWriteAction(a) {
			t.Fatalf("expected %q to NOT require write signature", a)
		}
	}
}

func TestRPCErrorString(t *testing.T) {
	err := &RPCError{Code: ErrInvalidSignature, Message: "bad sig"}
	want := "ERR_INVALID_SIGNATURE: bad sig"
	if got := err.Error(); got != want {
		t.Fatalf("RPCError.Error() = %q, want %q", got, want)
	}
}

func TestCanonicalRejectsDuplicateJSONKeysAndExcessiveDepth(t *testing.T) {
	validEnv := func(payload string) SignedWriteEnvelope {
		return SignedWriteEnvelope{
			ReqID:     "req-dup",
			MachineID: "m-01",
			Action:    ActionCreateSession,
			IssuedAt:  1796220000,
			Nonce:     "nonce-dup",
			Payload:   json.RawMessage(payload),
		}
	}

	dupCases := []struct {
		name    string
		payload string
	}{
		{
			name:    "top_level_duplicate_with_null",
			payload: `{"permission_mode":"full-access","permission_mode":null}`,
		},
		{
			name:    "top_level_null_then_value",
			payload: `{"permission_mode":null,"permission_mode":"full-access"}`,
		},
		{
			name:    "nested_object_duplicate",
			payload: `{"outer":{"a":1,"b":{"x":"safe","x":"evil"}}}`,
		},
		{
			name:    "nested_inside_array_duplicate",
			payload: `{"items":[{"k":1},{"k":2,"k":3}]}`,
		},
		{
			name:    "unicode_escaped_duplicate_key",
			payload: `{"a":1,"\u0061":2}`,
		},
	}

	for _, tc := range dupCases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := CanonicalWriteBytes(validEnv(tc.payload)); err == nil {
				t.Fatalf("CanonicalWriteBytes(%s) expected duplicate-key error, got %s", tc.name, got)
			} else if !strings.Contains(err.Error(), "duplicate JSON object key") {
				t.Fatalf("CanonicalWriteBytes(%s) expected duplicate key message, got %v", tc.name, err)
			}

			if got, err := CanonicalPayloadBytes(json.RawMessage(tc.payload)); err == nil {
				t.Fatalf("CanonicalPayloadBytes(%s) expected duplicate-key error, got %s", tc.name, got)
			} else if !strings.Contains(err.Error(), "duplicate JSON object key") {
				t.Fatalf("CanonicalPayloadBytes(%s) expected duplicate key message, got %v", tc.name, err)
			}
		})
	}

	// Deep nesting past maxCanonicalJSONDepth must be rejected without crashing.
	deep := strings.Repeat("[", maxCanonicalJSONDepth+2) + strings.Repeat("]", maxCanonicalJSONDepth+2)
	if got, err := CanonicalPayloadBytes(json.RawMessage(deep)); err == nil {
		t.Fatalf("expected depth limit error, got %s", got)
	}
	if got, err := CanonicalWriteBytes(validEnv(deep)); err == nil {
		t.Fatalf("expected depth limit error in CanonicalWriteBytes, got %s", got)
	}
}

func TestCanonicalPayloadBytes(t *testing.T) {
	// Empty and whitespace-only payloads normalize to "null".
	for _, raw := range []json.RawMessage{nil, json.RawMessage(""), json.RawMessage(" \t\n ")} {
		got, err := CanonicalPayloadBytes(raw)
		if err != nil {
			t.Fatalf("CanonicalPayloadBytes(%q) unexpected error: %v", string(raw), err)
		}
		if string(got) != "null" {
			t.Fatalf("CanonicalPayloadBytes(%q) = %q, want %q", string(raw), string(got), "null")
		}
	}

	// Deterministic canonicalization sorts keys and normalizes numbers/strings.
	got, err := CanonicalPayloadBytes(json.RawMessage(`{ "z": 1.0, "a": { "d": true, "c": "<&>" } }`))
	if err != nil {
		t.Fatalf("CanonicalPayloadBytes() unexpected error: %v", err)
	}
	want := `{"a":{"c":"<&>","d":true},"z":1}`
	if string(got) != want {
		t.Fatalf("CanonicalPayloadBytes() = %q, want %q", string(got), want)
	}
}

func TestCanonicalWriteBytesWithAttachmentsParity(t *testing.T) {
	payload := map[string]any{
		"agent":        "agy",
		"session_id":   "s-1",
		"project_path": "/tmp/proj",
		"text":         "check this",
		"attachments": []PromptAttachment{
			{
				Type:       "image",
				MIMEType:   "image/png",
				DataBase64: "iVBORw0KGgo=",
				Name:       "shot.png",
			},
			{
				Type:      "project_file",
				Path:      "src/app.ts",
				StartLine: 10,
				EndLine:   25,
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	got, err := CanonicalWriteBytes(SignedWriteEnvelope{
		ReqID:     "req-att",
		MachineID: "m-01",
		Action:    ActionSendPrompt,
		IssuedAt:  1796220010,
		Nonce:     "nonce-att",
		Payload:   raw,
	})
	if err != nil {
		t.Fatalf("CanonicalWriteBytes error: %v", err)
	}
	want := `{"action":"send_prompt","issued_at":1796220010,"machine_id":"m-01","nonce":"nonce-att","payload":{"agent":"agy","attachments":[{"data_base64":"iVBORw0KGgo=","mime_type":"image/png","name":"shot.png","type":"image"},{"end_line":25,"path":"src/app.ts","start_line":10,"type":"project_file"}],"project_path":"/tmp/proj","session_id":"s-1","text":"check this"},"req_id":"req-att"}`
	if string(got) != want {
		t.Fatalf("canonical mismatch:\ngot:  %s\nwant: %s", string(got), want)
	}
	if IsControlWriteAction(ActionFileSearch) {
		t.Fatalf("ActionFileSearch must remain a read-only action")
	}
}

func TestTaskHubActionClassification(t *testing.T) {
	writes := []string{
		ActionCreateTask,
		ActionCancelTask,
		ActionRetryTask,
		ActionResumeTask,
		ActionResolveTaskAsk,
		ActionTrustBot,
		ActionSetBotEnabled,
		ActionInitBotPack,
		ActionCleanupWorktree,
		ActionSaveBotMemory,
		ActionArchiveTasks,
		ActionSyncMachineSkills,
		ActionUninstallMachineSkills,
		ActionCreateTaskGroup,
		ActionApproveTaskGroup,
		ActionUpdateTaskGroup,
		ActionCancelTaskGroup,
		ActionArchiveTaskGroup,
	}
	for _, a := range writes {
		if !IsControlWriteAction(a) {
			t.Fatalf("expected %s to require signed write", a)
		}
	}
	reads := []string{
		ActionListBots,
		ActionListTasks,
		ActionGetTaskDetail,
		ActionListWorktrees,
		ActionGetBotMemory,
		ActionGetTaskMetrics,
		ActionGetMachineSkillsStatus,
		ActionListTaskGroups,
		ActionGetTaskGroupDetail,
		ActionGetBotSchema,
	}
	for _, a := range reads {
		if IsControlWriteAction(a) {
			t.Fatalf("expected %s to be read-only", a)
		}
	}
}

func TestSelfUpdateProtocolSerializationAndCanonicalization(t *testing.T) {
	if !IsControlWriteAction(ActionSelfUpdate) {
		t.Fatalf("expected %s to require signed write", ActionSelfUpdate)
	}
	if IsControlWriteAction(ActionHubSelfUpdate) {
		t.Fatalf("expected %s to be hub-verified rather than an agent machine RPC write", ActionHubSelfUpdate)
	}

	req := SelfUpdateRequest{
		Channel:  "release",
		Version:  "v0.2.0",
		Commit:   "5026a8b91234567890abcdef1234567890abcdef",
		AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-linux-amd64.tar.gz",
		SHA256:   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	rawReq, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal SelfUpdateRequest: %v", err)
	}

	var decodedReq SelfUpdateRequest
	if err := json.Unmarshal(rawReq, &decodedReq); err != nil {
		t.Fatalf("unmarshal SelfUpdateRequest: %v", err)
	}
	if decodedReq != req {
		t.Fatalf("SelfUpdateRequest round-trip mismatch: got %+v, want %+v", decodedReq, req)
	}

	agentEnv := SignedWriteEnvelope{
		ReqID:     "req-su-1",
		MachineID: "m-01",
		Action:    ActionSelfUpdate,
		IssuedAt:  1796220100,
		Nonce:     "nonce-su-1",
		Payload:   rawReq,
		OwnerSig:  "sig-agent",
	}
	canonAgent, err := CanonicalWriteBytes(agentEnv)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(self_update): %v", err)
	}
	wantAgent := `{"action":"self_update","issued_at":1796220100,"machine_id":"m-01","nonce":"nonce-su-1","payload":{"asset_url":"https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-linux-amd64.tar.gz","channel":"release","commit":"5026a8b91234567890abcdef1234567890abcdef","sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","version":"v0.2.0"},"req_id":"req-su-1"}`
	if string(canonAgent) != wantAgent {
		t.Fatalf("canonical self_update mismatch:\ngot:  %s\nwant: %s", string(canonAgent), wantAgent)
	}

	hubReq := SelfUpdateRequest{
		Channel:  "release",
		Version:  "v0.2.0",
		Commit:   "5026a8b91234567890abcdef1234567890abcdef",
		AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-hub-linux-amd64.tar.gz",
		SHA256:   "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210",
	}
	rawHubReq, err := json.Marshal(hubReq)
	if err != nil {
		t.Fatalf("marshal hub SelfUpdateRequest: %v", err)
	}
	hubEnv := SignedWriteEnvelope{
		ReqID:     "req-hub-1",
		MachineID: "hub",
		Action:    ActionHubSelfUpdate,
		IssuedAt:  1796220101,
		Nonce:     "nonce-hub-1",
		Payload:   rawHubReq,
		OwnerSig:  "sig-hub",
	}
	canonHub, err := CanonicalWriteBytes(hubEnv)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(hub_self_update): %v", err)
	}
	wantHub := `{"action":"hub_self_update","issued_at":1796220101,"machine_id":"hub","nonce":"nonce-hub-1","payload":{"asset_url":"https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-hub-linux-amd64.tar.gz","channel":"release","commit":"5026a8b91234567890abcdef1234567890abcdef","sha256":"fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210","version":"v0.2.0"},"req_id":"req-hub-1"}`
	if string(canonHub) != wantHub {
		t.Fatalf("canonical hub_self_update mismatch:\ngot:  %s\nwant: %s", string(canonHub), wantHub)
	}

	fleetReq := FleetUpdateRequest{
		Channel:              "release",
		Version:              "v0.2.0",
		Commit:               "5026a8b91234567890abcdef1234567890abcdef",
		ContinueOnAgentError: true,
		HubCommand:           &hubEnv,
		MachineCommands: []FleetMachineCommand{
			{MachineID: "m-01", Command: agentEnv},
		},
	}
	fleetBytes, err := json.Marshal(fleetReq)
	if err != nil {
		t.Fatalf("marshal FleetUpdateRequest: %v", err)
	}
	var fleetDecoded FleetUpdateRequest
	if err := json.Unmarshal(fleetBytes, &fleetDecoded); err != nil {
		t.Fatalf("unmarshal FleetUpdateRequest: %v", err)
	}
	if fleetDecoded.Channel != "release" || !fleetDecoded.ContinueOnAgentError || fleetDecoded.HubCommand == nil || len(fleetDecoded.MachineCommands) != 1 {
		t.Fatalf("unexpected FleetUpdateRequest round-trip: %+v", fleetDecoded)
	}

	manifest := UpdateManifest{
		SchemaVersion: 1,
		Channel:       "release",
		Version:       "v0.2.0",
		Tag:           "v0.2.0",
		Commit:        "5026a8b9",
		ShortCommit:   "5026a8b",
		BuiltAt:       "2026-12-14T12:00:00Z",
		ReleaseURL:    "https://github.com/66Ronghua99/Hydra/releases/tag/v0.2.0",
		BaseTag:       "v0.1.0",
		Notes:         "## What's New",
		Commits: []ReleaseCommit{
			{SHA: "5026a8b", Type: "feat", Subject: "feat: updates", Date: "2026-12-14T11:00:00Z"},
		},
		Artifacts: map[string]ReleaseArtifact{
			"hub-linux-amd64": {
				Filename: "hydra-hub-linux-amd64.tar.gz",
				URL:      hubReq.AssetURL,
				SHA256:   hubReq.SHA256,
				Size:     18234567,
			},
		},
	}
	sysResp := SystemUpdatesResponse{
		Channel:             "release",
		Available:           true,
		CheckedAt:           1796220105,
		Manifest:            &manifest,
		CommitsSinceCurrent: manifest.Commits,
		Hub: UpdateNodeStatus{
			Role:            "hub",
			Name:            "Hydra Hub",
			Online:          true,
			Version:         "v0.1.0",
			Channel:         "release",
			OS:              "linux",
			Arch:            "amd64",
			UpdateAvailable: true,
			Eligible:        true,
		},
		Machines: []UpdateNodeStatus{
			{
				Role:            "agent",
				MachineID:       "m-01",
				Name:            "dev-box",
				Online:          true,
				Mode:            "control",
				Version:         "v0.1.0",
				Channel:         "release",
				OS:              "linux",
				Arch:            "amd64",
				UpdateAvailable: true,
				Eligible:        true,
			},
		},
		ActiveRollout: &FleetUpdateSnapshot{
			RolloutID:            "roll-1",
			Channel:              "release",
			Version:              "v0.2.0",
			Status:               "running",
			ContinueOnAgentError: true,
			StartedAt:            1796220100,
			UpdatedAt:            1796220105,
			Hub: &FleetNodeProgress{
				Role:            "hub",
				Name:            "Hydra Hub",
				Status:          "pending",
				PreviousVersion: "v0.1.0",
				TargetVersion:   "v0.2.0",
				UpdatedAt:       1796220105,
			},
			Machines: []FleetNodeProgress{
				{
					Role:            "agent",
					MachineID:       "m-01",
					Name:            "dev-box",
					Status:          "updating",
					PreviousVersion: "v0.1.0",
					TargetVersion:   "v0.2.0",
					UpdatedAt:       1796220105,
				},
			},
		},
	}
	sysBytes, err := json.Marshal(sysResp)
	if err != nil {
		t.Fatalf("marshal SystemUpdatesResponse: %v", err)
	}
	var sysDecoded SystemUpdatesResponse
	if err := json.Unmarshal(sysBytes, &sysDecoded); err != nil {
		t.Fatalf("unmarshal SystemUpdatesResponse: %v", err)
	}
	if !sysDecoded.Available || sysDecoded.Manifest == nil || sysDecoded.ActiveRollout == nil || len(sysDecoded.Machines) != 1 {
		t.Fatalf("unexpected SystemUpdatesResponse round-trip: %+v", sysDecoded)
	}
}

func TestNetworkAccelProtocolClassificationAndCanonicalization(t *testing.T) {
	if !IsControlWriteAction(ActionSetMachineNetworkConfig) {
		t.Fatalf("expected %s to require signed write", ActionSetMachineNetworkConfig)
	}
	if IsControlWriteAction(ActionGetMachineNetworkConfig) {
		t.Fatalf("expected %s to be read-only", ActionGetMachineNetworkConfig)
	}
	if IsControlWriteAction(ActionSetHubNetworkConfig) {
		t.Fatalf("expected %s to be hub-verified rather than an agent machine RPC write", ActionSetHubNetworkConfig)
	}

	view := NetworkAccelConfigView{
		Mode:                "proxy",
		ProxyURL:            "http://proxy.example.com:8080",
		HasProxyCredentials: true,
		MirrorURL:           "https://mirror.example.com/github",
		NoProxy:             "localhost,127.0.0.1,.internal",
		ApplyToRuntimes:     true,
		EffectiveSource:     "config",
		UpdatedAt:           1796220200,
	}
	viewBytes, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal NetworkAccelConfigView: %v", err)
	}
	var viewDecoded NetworkAccelConfigView
	if err := json.Unmarshal(viewBytes, &viewDecoded); err != nil {
		t.Fatalf("unmarshal NetworkAccelConfigView: %v", err)
	}
	if viewDecoded != view {
		t.Fatalf("NetworkAccelConfigView round-trip mismatch: got %+v, want %+v", viewDecoded, view)
	}

	// Machine signed write payload (full fields).
	machinePayload := SetMachineNetworkConfigPayload{
		Mode:                     "proxy",
		ProxyURL:                 "http://proxy.example.com:8080",
		PreserveProxyCredentials: true,
		MirrorURL:                "https://mirror.example.com/github",
		NoProxy:                  "localhost,127.0.0.1,.internal",
		ApplyToRuntimes:          true,
	}
	rawMachine, err := json.Marshal(machinePayload)
	if err != nil {
		t.Fatalf("marshal SetMachineNetworkConfigPayload: %v", err)
	}
	var machineDecoded SetMachineNetworkConfigPayload
	if err := json.Unmarshal(rawMachine, &machineDecoded); err != nil {
		t.Fatalf("unmarshal SetMachineNetworkConfigPayload: %v", err)
	}
	if machineDecoded != machinePayload {
		t.Fatalf("SetMachineNetworkConfigPayload round-trip mismatch: got %+v, want %+v", machineDecoded, machinePayload)
	}

	machineEnv := SignedWriteEnvelope{
		ReqID:     "req-net-m1",
		MachineID: "m-01",
		Action:    ActionSetMachineNetworkConfig,
		IssuedAt:  1796220200,
		Nonce:     "nonce-net-m1",
		Payload:   rawMachine,
		OwnerSig:  "sig-machine-net",
	}
	canonMachine, err := CanonicalWriteBytes(machineEnv)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(set_machine_network_config): %v", err)
	}
	wantMachine := `{"action":"set_machine_network_config","issued_at":1796220200,"machine_id":"m-01","nonce":"nonce-net-m1","payload":{"apply_to_runtimes":true,"mirror_url":"https://mirror.example.com/github","mode":"proxy","no_proxy":"localhost,127.0.0.1,.internal","preserve_proxy_credentials":true,"proxy_url":"http://proxy.example.com:8080"},"req_id":"req-net-m1"}`
	if string(canonMachine) != wantMachine {
		t.Fatalf("canonical set_machine_network_config mismatch:\ngot:  %s\nwant: %s", string(canonMachine), wantMachine)
	}

	// Verify apply_to_runtimes=false is serialized explicitly (no omitempty).
	directPayload := SetMachineNetworkConfigPayload{
		Mode:            "direct",
		ApplyToRuntimes: false,
	}
	rawDirect, err := json.Marshal(directPayload)
	if err != nil {
		t.Fatalf("marshal direct SetMachineNetworkConfigPayload: %v", err)
	}
	canonDirect, err := CanonicalWriteBytes(SignedWriteEnvelope{
		ReqID:     "req-net-m2",
		MachineID: "m-01",
		Action:    ActionSetMachineNetworkConfig,
		IssuedAt:  1796220201,
		Nonce:     "nonce-net-m2",
		Payload:   rawDirect,
	})
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(direct set_machine_network_config): %v", err)
	}
	wantDirect := `{"action":"set_machine_network_config","issued_at":1796220201,"machine_id":"m-01","nonce":"nonce-net-m2","payload":{"apply_to_runtimes":false,"mode":"direct"},"req_id":"req-net-m2"}`
	if string(canonDirect) != wantDirect {
		t.Fatalf("canonical direct set_machine_network_config mismatch:\ngot:  %s\nwant: %s", string(canonDirect), wantDirect)
	}

	// Hub signed write payload.
	hubPayload := SetHubNetworkConfigPayload{
		Mode:                     "mirror",
		ProxyURL:                 "socks5://127.0.0.1:1080",
		PreserveProxyCredentials: true,
		MirrorURL:                "https://ghproxy.example.com/",
	}
	rawHub, err := json.Marshal(hubPayload)
	if err != nil {
		t.Fatalf("marshal SetHubNetworkConfigPayload: %v", err)
	}
	var hubDecoded SetHubNetworkConfigPayload
	if err := json.Unmarshal(rawHub, &hubDecoded); err != nil {
		t.Fatalf("unmarshal SetHubNetworkConfigPayload: %v", err)
	}
	if hubDecoded != hubPayload {
		t.Fatalf("SetHubNetworkConfigPayload round-trip mismatch: got %+v, want %+v", hubDecoded, hubPayload)
	}

	hubEnv := SignedWriteEnvelope{
		ReqID:     "req-net-hub-1",
		MachineID: "hub",
		Action:    ActionSetHubNetworkConfig,
		IssuedAt:  1796220202,
		Nonce:     "nonce-net-hub-1",
		Payload:   rawHub,
		OwnerSig:  "sig-hub-net",
	}
	canonHub, err := CanonicalWriteBytes(hubEnv)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(set_hub_network_config): %v", err)
	}
	wantHub := `{"action":"set_hub_network_config","issued_at":1796220202,"machine_id":"hub","nonce":"nonce-net-hub-1","payload":{"mirror_url":"https://ghproxy.example.com/","mode":"mirror","preserve_proxy_credentials":true,"proxy_url":"socks5://127.0.0.1:1080"},"req_id":"req-net-hub-1"}`
	if string(canonHub) != wantHub {
		t.Fatalf("canonical set_hub_network_config mismatch:\ngot:  %s\nwant: %s", string(canonHub), wantHub)
	}
}

func TestTaskGroupAndBotSchemaProtocolContracts(t *testing.T) {
	if EventTaskGroupUpdated != "task_group.updated" {
		t.Fatalf("EventTaskGroupUpdated = %q, want %q", EventTaskGroupUpdated, "task_group.updated")
	}

	// Verify canonical bytes for create_task_group and approve_task_group match TS parity vectors.
	createReq := CreateTaskGroupRequest{
		ProjectRoot: "/Users/dev/ACtrls",
		Title:       "Issue #5 Rollout",
		Description: "Task groups & branch worktree",
		Context: map[string]any{
			"issue":       5,
			"base_branch": "dev",
		},
		BotLimits: map[string]int{
			"dev-bot":    2,
			"review-bot": 1,
		},
		Draft: true,
	}
	rawCreate, err := json.Marshal(createReq)
	if err != nil {
		t.Fatalf("marshal CreateTaskGroupRequest: %v", err)
	}
	canonCreate, err := CanonicalWriteBytes(SignedWriteEnvelope{
		ReqID:     "req-tg-create",
		MachineID: "m-01",
		Action:    ActionCreateTaskGroup,
		IssuedAt:  1796220300,
		Nonce:     "nonce-tg-create",
		Payload:   rawCreate,
		OwnerSig:  "ignored-sig",
	})
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(create_task_group): %v", err)
	}
	wantCreate := `{"action":"create_task_group","issued_at":1796220300,"machine_id":"m-01","nonce":"nonce-tg-create","payload":{"bot_limits":{"dev-bot":2,"review-bot":1},"context":{"base_branch":"dev","issue":5},"description":"Task groups & branch worktree","draft":true,"project_root":"/Users/dev/ACtrls","title":"Issue #5 Rollout"},"req_id":"req-tg-create"}`
	if string(canonCreate) != wantCreate {
		t.Fatalf("canonical create_task_group mismatch:\ngot:  %s\nwant: %s", string(canonCreate), wantCreate)
	}

	approveReq := ApproveTaskGroupRequest{
		TaskGroupID: "tg-123",
		Decision:    "approve",
		BotLimits:   map[string]int{"dev-bot": 3},
		Note:        "go ahead",
	}
	rawApprove, err := json.Marshal(approveReq)
	if err != nil {
		t.Fatalf("marshal ApproveTaskGroupRequest: %v", err)
	}
	canonApprove, err := CanonicalWriteBytes(SignedWriteEnvelope{
		ReqID:     "req-tg-approve",
		MachineID: "m-01",
		Action:    ActionApproveTaskGroup,
		IssuedAt:  1796220301,
		Nonce:     "nonce-tg-approve",
		Payload:   rawApprove,
		OwnerSig:  "ignored-sig",
	})
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(approve_task_group): %v", err)
	}
	wantApprove := `{"action":"approve_task_group","issued_at":1796220301,"machine_id":"m-01","nonce":"nonce-tg-approve","payload":{"bot_limits":{"dev-bot":3},"decision":"approve","note":"go ahead","task_group_id":"tg-123"},"req_id":"req-tg-approve"}`
	if string(canonApprove) != wantApprove {
		t.Fatalf("canonical approve_task_group mismatch:\ngot:  %s\nwant: %s", string(canonApprove), wantApprove)
	}

	// Verify TaskGroupSummary, TaskGroupDetailResponse, and extended TaskSummary/BotSummary round-trips.
	group := TaskGroupSummary{
		ID:            "tg-123",
		ProjectRoot:   "/Users/dev/ACtrls",
		ProjectName:   "ACtrls",
		Title:         "Issue #5 Rollout",
		Description:   "Task groups & branch worktree",
		Status:        "active",
		DerivedStatus: "running",
		Context:       map[string]any{"base_branch": "dev"},
		BotLimits:     map[string]int{"dev-bot": 2},
		Counts: TaskGroupCounts{
			Total:     4,
			Ready:     1,
			Running:   2,
			Completed: 1,
		},
		CreatedBy: "owner",
		CreatedAt: 1796220300,
		UpdatedAt: 1796220310,
	}
	detail := TaskGroupDetailResponse{
		MachineID: "m-01",
		Group:     group,
		Tasks: []TaskSummary{
			{
				ID:            "tsk-1",
				RootID:        "tsk-1",
				Type:          "dev.code",
				Title:         "Step 1",
				ProjectRoot:   "/Users/dev/ACtrls",
				GroupID:       "grp-topo-1",
				TaskGroupID:   "tg-123",
				Status:        "ready",
				WaitingReason: "lock:branch:feat/issue-5",
				CreatedBy:     "owner",
				CreatedAt:     1796220305,
				UpdatedAt:     1796220305,
			},
		},
	}
	detailBytes, err := json.Marshal(detail)
	if err != nil {
		t.Fatalf("marshal TaskGroupDetailResponse: %v", err)
	}
	var decodedDetail TaskGroupDetailResponse
	if err := json.Unmarshal(detailBytes, &decodedDetail); err != nil {
		t.Fatalf("unmarshal TaskGroupDetailResponse: %v", err)
	}
	if decodedDetail.Group.ID != "tg-123" || decodedDetail.Group.Counts.Total != 4 || decodedDetail.Group.Counts.Running != 2 {
		t.Fatalf("unexpected decoded TaskGroupSummary: %+v", decodedDetail.Group)
	}
	if len(decodedDetail.Tasks) != 1 || decodedDetail.Tasks[0].GroupID != "grp-topo-1" || decodedDetail.Tasks[0].TaskGroupID != "tg-123" || decodedDetail.Tasks[0].WaitingReason != "lock:branch:feat/issue-5" {
		t.Fatalf("unexpected decoded TaskSummary: %+v", decodedDetail.Tasks)
	}

	// Verify BotSchemaResponse round-trip.
	schema := BotSchemaResponse{
		Version: "1",
		WorkspaceModes: []BotSchemaEntry{
			{Name: "branch_worktree", Description: "Shared branch worktree", RequiresGit: true, ImplicitLock: "branch:{{field:branch}}"},
		},
		CLIPermissions: []BotSchemaEntry{
			{Name: "full-access", Description: "Full access"},
		},
		LockPlaceholders: []BotSchemaEntry{
			{Name: "{{field:<name>}}", Description: "Task field value"},
		},
		DependsModes: []BotSchemaEntry{
			{Name: "chain", Description: "Wait for full downstream chain"},
		},
		StarterPacks: []BotSchemaEntry{
			{Name: "feature-branch-flow", Description: "Feature branch flow", RequiresGit: true},
		},
	}
	schemaBytes, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("marshal BotSchemaResponse: %v", err)
	}
	var decodedSchema BotSchemaResponse
	if err := json.Unmarshal(schemaBytes, &decodedSchema); err != nil {
		t.Fatalf("unmarshal BotSchemaResponse: %v", err)
	}
	if decodedSchema.Version != "1" || len(decodedSchema.WorkspaceModes) != 1 || !decodedSchema.WorkspaceModes[0].RequiresGit || decodedSchema.WorkspaceModes[0].ImplicitLock != "branch:{{field:branch}}" {
		t.Fatalf("unexpected decoded BotSchemaResponse: %+v", decodedSchema)
	}

	// Verify BotSummary with locks and branch_worktree workspace fields round-trips cleanly.
	bot := BotSummary{
		ID:      "dev-bot",
		Name:    "Dev Bot",
		Enabled: true,
		Workspace: BotWorkspaceSummary{
			Mode:            "branch_worktree",
			BranchField:     "branch",
			CreateFromField: "base_branch",
		},
		Locks: []ResourceLockSummary{
			{Key: "branch:{{field:branch}}", Limit: 1},
		},
	}
	botBytes, err := json.Marshal(bot)
	if err != nil {
		t.Fatalf("marshal BotSummary: %v", err)
	}
	var decodedBot BotSummary
	if err := json.Unmarshal(botBytes, &decodedBot); err != nil {
		t.Fatalf("unmarshal BotSummary: %v", err)
	}
	if decodedBot.Workspace.Mode != "branch_worktree" || decodedBot.Workspace.BranchField != "branch" || decodedBot.Workspace.CreateFromField != "base_branch" || len(decodedBot.Locks) != 1 || decodedBot.Locks[0].Key != "branch:{{field:branch}}" || decodedBot.Locks[0].Limit != 1 {
		t.Fatalf("unexpected decoded BotSummary: %+v", decodedBot)
	}
}

func TestPendingPromptQueueProtocolContracts(t *testing.T) {
	if ActionCancelQueuedPrompt != "cancel_queued_prompt" {
		t.Fatalf("ActionCancelQueuedPrompt = %q, want %q", ActionCancelQueuedPrompt, "cancel_queued_prompt")
	}
	if ActionInsertQueuedPrompt != "insert_queued_prompt" {
		t.Fatalf("ActionInsertQueuedPrompt = %q, want %q", ActionInsertQueuedPrompt, "insert_queued_prompt")
	}
	if EventSessionQueueUpdated != "session.queue_updated" {
		t.Fatalf("EventSessionQueueUpdated = %q, want %q", EventSessionQueueUpdated, "session.queue_updated")
	}
	if !IsControlWriteAction(ActionCancelQueuedPrompt) {
		t.Fatalf("expected %q to require signed write", ActionCancelQueuedPrompt)
	}
	if !IsControlWriteAction(ActionInsertQueuedPrompt) {
		t.Fatalf("expected %q to require signed write", ActionInsertQueuedPrompt)
	}

	// Verify canonical bytes for cancel_queued_prompt and insert_queued_prompt match TS parity vectors.
	cancelReq := QueuedPromptActionRequest{
		Agent:     "codex",
		SessionID: "sess-q-1",
		QueueID:   "q-001",
	}
	rawCancel, err := json.Marshal(cancelReq)
	if err != nil {
		t.Fatalf("marshal cancel QueuedPromptActionRequest: %v", err)
	}
	canonCancel, err := CanonicalWriteBytes(SignedWriteEnvelope{
		ReqID:     "req-q-cancel",
		MachineID: "m-01",
		Action:    ActionCancelQueuedPrompt,
		IssuedAt:  1796220400,
		Nonce:     "nonce-q-cancel",
		Payload:   rawCancel,
		OwnerSig:  "ignored-sig",
	})
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(cancel_queued_prompt): %v", err)
	}
	wantCancel := `{"action":"cancel_queued_prompt","issued_at":1796220400,"machine_id":"m-01","nonce":"nonce-q-cancel","payload":{"agent":"codex","queue_id":"q-001","session_id":"sess-q-1"},"req_id":"req-q-cancel"}`
	if string(canonCancel) != wantCancel {
		t.Fatalf("canonical cancel_queued_prompt mismatch:\ngot:  %s\nwant: %s", string(canonCancel), wantCancel)
	}

	insertReq := QueuedPromptActionRequest{
		Agent:     "agy",
		SessionID: "sess-q-2",
		QueueID:   "q-002",
	}
	rawInsert, err := json.Marshal(insertReq)
	if err != nil {
		t.Fatalf("marshal insert QueuedPromptActionRequest: %v", err)
	}
	canonInsert, err := CanonicalWriteBytes(SignedWriteEnvelope{
		ReqID:     "req-q-insert",
		MachineID: "m-01",
		Action:    ActionInsertQueuedPrompt,
		IssuedAt:  1796220401,
		Nonce:     "nonce-q-insert",
		Payload:   rawInsert,
		OwnerSig:  "ignored-sig",
	})
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(insert_queued_prompt): %v", err)
	}
	wantInsert := `{"action":"insert_queued_prompt","issued_at":1796220401,"machine_id":"m-01","nonce":"nonce-q-insert","payload":{"agent":"agy","queue_id":"q-002","session_id":"sess-q-2"},"req_id":"req-q-insert"}`
	if string(canonInsert) != wantInsert {
		t.Fatalf("canonical insert_queued_prompt mismatch:\ngot:  %s\nwant: %s", string(canonInsert), wantInsert)
	}

	// Verify QueuedPromptView, QueuedPromptActionResponse, SessionQueueUpdatedEvent,
	// SendPromptResponse, SessionLiveState, and SessionSummary wire fields & round-trips.
	view := QueuedPromptView{
		QueueID:         "q-001",
		Text:            "Refactor queue handler and add tests",
		Preview:         "Refactor queue handler and add tests",
		AttachmentCount: 2,
		ImageCount:      1,
		FilePaths:       []string{"internal/protocol/types.go"},
		CreatedAt:       1796220400,
		State:           "queued",
	}
	viewBytes, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal QueuedPromptView: %v", err)
	}
	if strings.Contains(string(viewBytes), "data_base64") {
		t.Fatalf("QueuedPromptView must never contain data_base64: %s", viewBytes)
	}
	var decodedView QueuedPromptView
	if err := json.Unmarshal(viewBytes, &decodedView); err != nil {
		t.Fatalf("unmarshal QueuedPromptView: %v", err)
	}
	if decodedView.QueueID != view.QueueID || decodedView.Text != view.Text || decodedView.Preview != view.Preview ||
		decodedView.AttachmentCount != 2 || decodedView.ImageCount != 1 || len(decodedView.FilePaths) != 1 ||
		decodedView.FilePaths[0] != "internal/protocol/types.go" || decodedView.CreatedAt != view.CreatedAt || decodedView.State != "queued" {
		t.Fatalf("QueuedPromptView round-trip mismatch: %+v", decodedView)
	}

	actionResp := QueuedPromptActionResponse{
		OK:            true,
		QueuedPrompts: []QueuedPromptView{view},
		QueuePaused:   true,
		PauseReason:   "pending_interaction",
	}
	actionRespBytes, err := json.Marshal(actionResp)
	if err != nil {
		t.Fatalf("marshal QueuedPromptActionResponse: %v", err)
	}
	var decodedActionResp QueuedPromptActionResponse
	if err := json.Unmarshal(actionRespBytes, &decodedActionResp); err != nil {
		t.Fatalf("unmarshal QueuedPromptActionResponse: %v", err)
	}
	if !decodedActionResp.OK || len(decodedActionResp.QueuedPrompts) != 1 || !decodedActionResp.QueuePaused || decodedActionResp.PauseReason != "pending_interaction" {
		t.Fatalf("QueuedPromptActionResponse round-trip mismatch: %+v", decodedActionResp)
	}

	ev := SessionQueueUpdatedEvent{
		MachineID:     "m-01",
		AgentType:     "codex",
		SessionID:     "sess-q-1",
		QueuedPrompts: []QueuedPromptView{view},
		QueuePaused:   true,
		PauseReason:   "turn_error",
	}
	evBytes, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal SessionQueueUpdatedEvent: %v", err)
	}
	if strings.Contains(string(evBytes), "data_base64") {
		t.Fatalf("SessionQueueUpdatedEvent must never contain data_base64: %s", evBytes)
	}
	var decodedEv SessionQueueUpdatedEvent
	if err := json.Unmarshal(evBytes, &decodedEv); err != nil {
		t.Fatalf("unmarshal SessionQueueUpdatedEvent: %v", err)
	}
	if decodedEv.MachineID != "m-01" || decodedEv.AgentType != "codex" || decodedEv.SessionID != "sess-q-1" ||
		len(decodedEv.QueuedPrompts) != 1 || !decodedEv.QueuePaused || decodedEv.PauseReason != "turn_error" {
		t.Fatalf("SessionQueueUpdatedEvent round-trip mismatch: %+v", decodedEv)
	}

	summary := SessionSummary{
		MachineID:         "m-01",
		AgentType:         "codex",
		SessionID:         "sess-q-1",
		Status:            "running",
		ControlMode:       "native",
		QueuedPromptCount: 2,
	}
	sendResp := SendPromptResponse{
		OK:            true,
		Summary:       &summary,
		Queued:        true,
		QueuedPrompt:  &view,
		QueuedPrompts: []QueuedPromptView{view},
		QueuePaused:   false,
	}
	sendRespBytes, err := json.Marshal(sendResp)
	if err != nil {
		t.Fatalf("marshal SendPromptResponse: %v", err)
	}
	var decodedSendResp SendPromptResponse
	if err := json.Unmarshal(sendRespBytes, &decodedSendResp); err != nil {
		t.Fatalf("unmarshal SendPromptResponse: %v", err)
	}
	if !decodedSendResp.OK || !decodedSendResp.Queued || decodedSendResp.QueuedPrompt == nil ||
		decodedSendResp.QueuedPrompt.QueueID != "q-001" || len(decodedSendResp.QueuedPrompts) != 1 ||
		decodedSendResp.Summary == nil || decodedSendResp.Summary.QueuedPromptCount != 2 {
		t.Fatalf("SendPromptResponse round-trip mismatch: %+v", decodedSendResp)
	}

	liveState := SessionLiveState{
		AgentType:           "codex",
		SessionID:           "sess-q-1",
		Status:              "running",
		PendingInteractions: []PendingInteraction{},
		QueuedPrompts:       []QueuedPromptView{view},
		QueuePaused:         true,
		QueuePauseReason:    "turn_aborted",
	}
	liveStateBytes, err := json.Marshal(liveState)
	if err != nil {
		t.Fatalf("marshal SessionLiveState: %v", err)
	}
	var liveStateMap map[string]any
	if err := json.Unmarshal(liveStateBytes, &liveStateMap); err != nil {
		t.Fatalf("unmarshal SessionLiveState map: %v", err)
	}
	if liveStateMap["queue_paused"] != true || liveStateMap["queue_pause_reason"] != "turn_aborted" {
		t.Fatalf("unexpected SessionLiveState queue JSON keys: %s", liveStateBytes)
	}
	var decodedLiveState SessionLiveState
	if err := json.Unmarshal(liveStateBytes, &decodedLiveState); err != nil {
		t.Fatalf("unmarshal SessionLiveState: %v", err)
	}
	if len(decodedLiveState.QueuedPrompts) != 1 || !decodedLiveState.QueuePaused || decodedLiveState.QueuePauseReason != "turn_aborted" {
		t.Fatalf("SessionLiveState round-trip mismatch: %+v", decodedLiveState)
	}
}

func TestCLIAccountActionsAndCanonicalization(t *testing.T) {
	writeActions := []string{
		ActionStartCLILogin,
		ActionSubmitCLILoginCode,
		ActionCancelCLILogin,
		ActionSwitchCLIAccount,
		ActionRefreshCLIAccount,
		ActionUpdateCLIAccount,
		ActionDeleteCLIAccount,
	}
	for _, act := range writeActions {
		if !IsControlWriteAction(act) {
			t.Fatalf("expected %q to be a control write action", act)
		}
	}

	nonWriteActions := []string{
		ActionListCLIAccounts,
		ActionGetCLILoginStatus,
		EventCLIAccountUpdated,
		EventCLILoginUpdated,
	}
	for _, act := range nonWriteActions {
		if IsControlWriteAction(act) {
			t.Fatalf("expected %q NOT to be a control write action", act)
		}
	}

	// Verify deterministic canonicalization across account write payloads.
	label := "work-account"
	keepAlive := false
	updateRaw, err := json.Marshal(UpdateCLIAccountRequest{
		CLI:              "codex",
		AccountID:        "acc-1",
		Label:            &label,
		KeepAliveEnabled: &keepAlive,
	})
	if err != nil {
		t.Fatalf("marshal UpdateCLIAccountRequest: %v", err)
	}
	canon, err := CanonicalWriteBytes(SignedWriteEnvelope{
		ReqID:     "req-acc-1",
		MachineID: "m-01",
		Action:    ActionUpdateCLIAccount,
		IssuedAt:  1796220100,
		Nonce:     "nonce-acc-1",
		Payload:   updateRaw,
	})
	if err != nil {
		t.Fatalf("CanonicalWriteBytes: %v", err)
	}
	wantCanon := `{"action":"update_cli_account","issued_at":1796220100,"machine_id":"m-01","nonce":"nonce-acc-1","payload":{"account_id":"acc-1","cli":"codex","keepalive_enabled":false,"label":"work-account"},"req_id":"req-acc-1"}`
	if string(canon) != wantCanon {
		t.Fatalf("canonical mismatch:\ngot:  %s\nwant: %s", string(canon), wantCanon)
	}

	// Verify JSON round-trip of account list response and ephemeral events.
	resp := ListCLIAccountsResponse{
		MachineID:            "m-01",
		Enabled:              true,
		AllowRemoteLogin:     true,
		KeepAliveIntervalSec: 14400,
		CLIs: []CLIAccountCLIStatus{
			{
				CLI:             "codex",
				Supported:       true,
				StorageBackend:  "linux_file",
				ActiveAccountID: "acc-1",
				Accounts: []CLIAccountSummary{
					{
						AccountID:        "acc-1",
						CLI:              "codex",
						Label:            "Personal",
						Email:            "owner@example.com",
						Tier:             "plus",
						StorageFormat:    "file",
						Active:           true,
						KeepAliveEnabled: true,
						Status:           "valid",
						Quota: &CLIAccountQuota{
							UpdatedAt: 1796220000,
							Groups: []CLIAccountQuotaGroup{
								{
									Name: "Codex",
									Buckets: []CLIAccountQuotaBucket{
										{
											ID:                "5h",
											Name:              "5-hour",
											Window:            "5h",
											RemainingFraction: 0.75,
											ResetTime:         "2026-12-18T12:00:00Z",
										},
									},
								},
							},
						},
					},
				},
				ActiveLoginFlow: &CLILoginFlowView{
					FlowID:         "flow-1",
					CLI:            "codex",
					Label:          "Work",
					Mode:           "device_auth",
					State:          "awaiting_user",
					AuthURL:        "https://auth.openai.com/codex/device",
					UserCode:       "ABCD-1234",
					NeedsCodeInput: false,
					CreatedAt:      1796220000,
					ExpiresAt:      1796220600,
					UpdatedAt:      1796220005,
				},
			},
		},
	}
	b, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal ListCLIAccountsResponse: %v", err)
	}
	var decoded ListCLIAccountsResponse
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatalf("unmarshal ListCLIAccountsResponse: %v", err)
	}
	if decoded.MachineID != "m-01" || !decoded.Enabled || decoded.KeepAliveIntervalSec != 14400 ||
		len(decoded.CLIs) != 1 || len(decoded.CLIs[0].Accounts) != 1 ||
		decoded.CLIs[0].Accounts[0].Quota == nil ||
		decoded.CLIs[0].Accounts[0].Quota.Groups[0].Buckets[0].RemainingFraction != 0.75 ||
		decoded.CLIs[0].ActiveLoginFlow == nil || decoded.CLIs[0].ActiveLoginFlow.UserCode != "ABCD-1234" {
		t.Fatalf("ListCLIAccountsResponse round-trip mismatch: %+v", decoded)
	}

	accEvBytes, err := json.Marshal(CLIAccountUpdatedEvent{
		MachineID:       "m-01",
		CLI:             "agy",
		ActiveAccountID: "acc-2",
		Accounts:        resp.CLIs[0].Accounts,
	})
	if err != nil {
		t.Fatalf("marshal CLIAccountUpdatedEvent: %v", err)
	}
	var decodedAccEv CLIAccountUpdatedEvent
	if err := json.Unmarshal(accEvBytes, &decodedAccEv); err != nil {
		t.Fatalf("unmarshal CLIAccountUpdatedEvent: %v", err)
	}
	if decodedAccEv.MachineID != "m-01" || decodedAccEv.CLI != "agy" || decodedAccEv.ActiveAccountID != "acc-2" {
		t.Fatalf("CLIAccountUpdatedEvent mismatch: %+v", decodedAccEv)
	}

	loginEvBytes, err := json.Marshal(CLILoginUpdatedEvent{
		MachineID: "m-01",
		Flow:      *resp.CLIs[0].ActiveLoginFlow,
	})
	if err != nil {
		t.Fatalf("marshal CLILoginUpdatedEvent: %v", err)
	}
	var decodedLoginEv CLILoginUpdatedEvent
	if err := json.Unmarshal(loginEvBytes, &decodedLoginEv); err != nil {
		t.Fatalf("unmarshal CLILoginUpdatedEvent: %v", err)
	}
	if decodedLoginEv.MachineID != "m-01" || decodedLoginEv.Flow.FlowID != "flow-1" {
		t.Fatalf("CLILoginUpdatedEvent mismatch: %+v", decodedLoginEv)
	}
}

func TestCoworkerProtocolActionsAndSerialization(t *testing.T) {
	writeActions := []string{
		ActionCreateCoworker,
		ActionUpdateCoworker,
		ActionDeleteCoworker,
		ActionTrustCoworker,
		ActionAIDraftCoworker,
		ActionCreateWorkroom,
		ActionUpdateWorkroom,
		ActionPostWorkroomMessage,
		ActionPauseWorkroom,
		ActionResumeWorkroom,
		ActionAcknowledgeWorkroom,
		ActionArchiveWorkroom,
		ActionUnarchiveWorkroom,
		ActionInviteWorkroomMember,
		ActionRemoveWorkroomMember,
		ActionSetWorkroomLead,
		ActionRefreshWorkroomMember,
		ActionAbortWorkroomMember,
	}
	if len(writeActions) != 18 {
		t.Fatalf("expected 18 coworker write actions, got %d", len(writeActions))
	}
	for _, a := range writeActions {
		if !IsControlWriteAction(a) {
			t.Fatalf("expected coworker write action %q to require signed write", a)
		}
	}

	readActions := []string{
		ActionListCoworkers,
		ActionGetCoworker,
		ActionListWorkrooms,
		ActionGetWorkroom,
	}
	if len(readActions) != 4 {
		t.Fatalf("expected 4 coworker read actions, got %d", len(readActions))
	}
	for _, a := range readActions {
		if IsControlWriteAction(a) {
			t.Fatalf("expected coworker read action %q to be read-only", a)
		}
	}

	events := []string{
		EventCoworkerRosterUpdated,
		EventWorkroomUpdated,
		EventWorkroomMessage,
		EventWorkroomMemberStatus,
	}
	for _, ev := range events {
		if ev == "" {
			t.Fatalf("event constant must not be empty")
		}
	}

	// Verify WorkroomSummary JSON round-trip and absence of room_token.
	summary := WorkroomSummary{
		ID:                        "rm-001",
		Title:                     "API Redesign",
		Goal:                      "Ship v2 endpoints",
		Status:                    "active",
		PauseReason:               "",
		LeadCoworkerID:            "tech-lead",
		MaxAutonomousTurns:        12,
		SoftEscalateTurns:         6,
		AutonomousTurnsSinceOwner: 2,
		NeedsOwnerAttention:       false,
		Workspaces: []WorkroomWorkspaceMount{
			{
				ID:        "ws-1",
				Path:      "/repo/api",
				Label:     "API",
				Access:    "rw",
				IsPrimary: true,
				GitWorktree: &WorkroomGitWorktree{
					Enabled:      true,
					Branch:       "coworker/rm-001/ws-1",
					BaseRef:      "HEAD",
					WorktreePath: "/tmp/wt/rm-001/ws-1",
				},
			},
		},
		Members: []WorkroomMember{
			{
				RoomID:           "rm-001",
				CoworkerID:       "tech-lead",
				ScopeRoot:        "",
				DisplayName:      "Tech Lead",
				Title:            "Principal Engineer",
				Avatar:           "TL",
				Color:            "#6366f1",
				WorkspaceAccess:  map[string]string{"ws-1": "rw"},
				SessionAgentType: "codex",
				SessionID:        "sess-1",
				Status:           "idle",
				LastReadMsgID:    5,
				JoinedAt:         1796220000,
				LastActiveAt:     1796220100,
				Sessions: []WorkroomMemberSession{
					{
						ID:               "ms-1",
						SessionAgentType: "codex",
						SessionID:        "sess-1",
						HandoffSummary:   "initial",
						StartedAt:        1796220000,
					},
				},
			},
		},
		MessageCount: 5,
		CreatedAt:    1796220000,
		UpdatedAt:    1796220100,
	}

	raw, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("marshal WorkroomSummary: %v", err)
	}
	if strings.Contains(string(raw), "room_token") {
		t.Fatalf("WorkroomSummary JSON must never contain room_token: %s", raw)
	}

	var decoded WorkroomSummary
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal WorkroomSummary: %v", err)
	}
	if decoded.ID != summary.ID || decoded.LeadCoworkerID != "tech-lead" || len(decoded.Workspaces) != 1 || len(decoded.Members) != 1 || decoded.Members[0].LastReadMsgID != 5 {
		t.Fatalf("WorkroomSummary round-trip mismatch: %+v", decoded)
	}

	// Verify AIDraftCoworkerRequest canonicalization.
	draftReqBytes, err := json.Marshal(AIDraftCoworkerRequest{
		Prompt: "Create a Rust systems reviewer",
		CLI:    "codex",
		Model:  "gpt-5",
	})
	if err != nil {
		t.Fatalf("marshal AIDraftCoworkerRequest: %v", err)
	}
	canon, err := CanonicalWriteBytes(SignedWriteEnvelope{
		ReqID:     "req-draft-1",
		MachineID: "m-01",
		Action:    ActionAIDraftCoworker,
		IssuedAt:  1796220500,
		Nonce:     "nonce-draft-1",
		Payload:   draftReqBytes,
	})
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(ai_draft_coworker): %v", err)
	}
	wantCanon := `{"action":"ai_draft_coworker","issued_at":1796220500,"machine_id":"m-01","nonce":"nonce-draft-1","payload":{"cli":"codex","model":"gpt-5","prompt":"Create a Rust systems reviewer"},"req_id":"req-draft-1"}`
	if string(canon) != wantCanon {
		t.Fatalf("canonical mismatch:\ngot:  %s\nwant: %s", string(canon), wantCanon)
	}
}

func TestPostWorkroomMessageAttachmentsCanonicalAndWireMetadata(t *testing.T) {
	mixedReq := PostWorkroomMessageRequest{
		RoomID:     "rm-001",
		Recipients: []string{"staff-eng"},
		BodyMD:     "Check this screenshot",
		Attachments: []PromptAttachment{
			{
				Type:       "image",
				MIMEType:   "image/png",
				DataBase64: "iVBORw0KGgo=",
				Name:       "shot.png",
			},
			{
				Type:      "project_file",
				Path:      "src/app.ts",
				StartLine: 10,
				EndLine:   25,
			},
		},
	}
	rawMixed, err := json.Marshal(mixedReq)
	if err != nil {
		t.Fatalf("marshal mixed PostWorkroomMessageRequest: %v", err)
	}
	canonMixed, err := CanonicalWriteBytes(SignedWriteEnvelope{
		ReqID:     "req-wrm-att-1",
		MachineID: "m-01",
		Action:    ActionPostWorkroomMessage,
		IssuedAt:  1796220600,
		Nonce:     "nonce-wrm-att-1",
		Payload:   rawMixed,
	})
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(mixed post_workroom_message): %v", err)
	}
	wantMixed := `{"action":"post_workroom_message","issued_at":1796220600,"machine_id":"m-01","nonce":"nonce-wrm-att-1","payload":{"attachments":[{"data_base64":"iVBORw0KGgo=","mime_type":"image/png","name":"shot.png","type":"image"},{"end_line":25,"path":"src/app.ts","start_line":10,"type":"project_file"}],"body_md":"Check this screenshot","recipients":["staff-eng"],"room_id":"rm-001"},"req_id":"req-wrm-att-1"}`
	if string(canonMixed) != wantMixed {
		t.Fatalf("canonical mixed post_workroom_message mismatch:\ngot:  %s\nwant: %s", string(canonMixed), wantMixed)
	}

	pureAttReq := PostWorkroomMessageRequest{
		RoomID:     "rm-001",
		Recipients: []string{"staff-eng"},
		BodyMD:     "",
		Attachments: []PromptAttachment{
			{
				Type:       "image",
				MIMEType:   "image/png",
				DataBase64: "iVBORw0KGgo=",
				Name:       "only.png",
			},
		},
	}
	rawPure, err := json.Marshal(pureAttReq)
	if err != nil {
		t.Fatalf("marshal pure-attachment PostWorkroomMessageRequest: %v", err)
	}
	canonPure, err := CanonicalWriteBytes(SignedWriteEnvelope{
		ReqID:     "req-wrm-att-2",
		MachineID: "m-01",
		Action:    ActionPostWorkroomMessage,
		IssuedAt:  1796220601,
		Nonce:     "nonce-wrm-att-2",
		Payload:   rawPure,
	})
	if err != nil {
		t.Fatalf("CanonicalWriteBytes(pure-attachment post_workroom_message): %v", err)
	}
	wantPure := `{"action":"post_workroom_message","issued_at":1796220601,"machine_id":"m-01","nonce":"nonce-wrm-att-2","payload":{"attachments":[{"data_base64":"iVBORw0KGgo=","mime_type":"image/png","name":"only.png","type":"image"}],"body_md":"","recipients":["staff-eng"],"room_id":"rm-001"},"req_id":"req-wrm-att-2"}`
	if string(canonPure) != wantPure {
		t.Fatalf("canonical pure-attachment post_workroom_message mismatch:\ngot:  %s\nwant: %s", string(canonPure), wantPure)
	}

	// Stored/broadcast WorkroomMessage must omit data_base64 and carry size_bytes.
	msg := WorkroomMessage{
		ID:         7,
		RoomID:     "rm-001",
		SenderType: "owner",
		SenderID:   "owner",
		Recipients: []string{"staff-eng"},
		Kind:       "message",
		BodyMD:     "",
		Attachments: []PromptAttachment{
			{
				Type:      "image",
				MIMEType:  "image/png",
				Name:      "only.png",
				SizeBytes: 68,
			},
			{
				Type: "project_file",
				Path: "src/app.ts",
			},
		},
		CreatedAt: 1796220601,
	}
	msgRaw, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal WorkroomMessage: %v", err)
	}
	if strings.Contains(string(msgRaw), "data_base64") {
		t.Fatalf("WorkroomMessage wire JSON must omit data_base64: %s", msgRaw)
	}
	var decoded WorkroomMessage
	if err := json.Unmarshal(msgRaw, &decoded); err != nil {
		t.Fatalf("unmarshal WorkroomMessage: %v", err)
	}
	if len(decoded.Attachments) != 2 || decoded.Attachments[0].SizeBytes != 68 || decoded.Attachments[0].DataBase64 != "" || decoded.Attachments[1].Path != "src/app.ts" {
		t.Fatalf("WorkroomMessage attachments round-trip mismatch: %+v", decoded.Attachments)
	}
}
