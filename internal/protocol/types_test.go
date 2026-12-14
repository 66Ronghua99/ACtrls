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
	}
	for _, a := range reads {
		if IsControlWriteAction(a) {
			t.Fatalf("expected %s to be read-only", a)
		}
	}
}
