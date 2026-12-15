package runtime

import (
	"context"
	"encoding/json"
	"testing"
)

func TestToolApprovalModeWireDeserializationBlocked(t *testing.T) {
	var patch ConfigPatch
	if err := json.Unmarshal([]byte(`{"permission_mode":"default","tool_approval_mode":"all","ToolApprovalMode":"readonly","auto_approve_tools":true}`), &patch); err != nil {
		t.Fatalf("unmarshal ConfigPatch: %v", err)
	}
	if patch.ToolApprovalMode != "" || patch.AutoApproveTools || patch.EffectiveToolApprovalMode() != ToolApprovalNone {
		t.Fatalf("ToolApprovalMode/AutoApproveTools must never deserialize from wire JSON: %+v", patch)
	}
}

func TestIsReadOnlyAutoApprovedCommand(t *testing.T) {
	allowed := []string{
		`git status`,
		`git -C /tmp/wt diff dev...HEAD`,
		`git --no-pager log -n 20 --oneline`,
		`git rev-parse --abbrev-ref HEAD`,
		`git branch --show-current`,
		`git branch -a`,
		`git show HEAD:AGENTS.md`,
		`go vet ./...`,
		`go test -race ./internal/agent/taskhub/...`,
		`CGO_ENABLED=1 go test -race ./... 2>&1 | tail -n 50`,
		`pnpm --dir packages/protocol-ts test`,
		`pnpm --dir web build 2>/dev/null`,
		`rg -n "ResolveEffectivePolicy" internal/agent/taskhub`,
		`sed -n '1,80p' internal/agent/taskhub/policy.go`,
		`find internal/agent/taskhub -name "*.go"`,
		`hydra --sock "/tmp/run.sock" --token-file "/tmp/run.tok" task progress --message "reviewing diff"`,
		`HYDRA_SOCK=/tmp/run.sock HYDRA_RUN_TOKEN_FILE=/tmp/run.tok hydra task emit --type pr.merge --title "Merge PR" --field branch=hydra/dev/tsk-1`,
		`hydra --sock "/tmp/run.sock" --token-file "/tmp/run.tok" task complete --summary "LGTM"`,
		`actrl --sock "/tmp/run.sock" --token-file "/tmp/run.tok" task progress --message "reviewing diff"`,
		`actrl --sock "/tmp/run.sock" --token-file "/tmp/run.tok" task emit --type pr.merge --title "Merge PR" --field branch=actrl/dev/tsk-1`,
		"actrl --sock \"/tmp/run.sock\" --token-file \"/tmp/run.tok\" task emit --type pr.merge --title \"Merge PR\" --body \"Line 1\n\nLine 2\"",
		"actrl --sock '/tmp/run.sock' --token-file '/tmp/run.tok' task emit --type pr.merge --title 'Merge PR' --body 'Line 1\n\nLine 2'",
		"actrl task progress --message \"Step 1 complete\nRunning tests\"",
		`actrl --sock "/tmp/run.sock" --token-file "/tmp/run.tok" task complete --summary "LGTM"`,
		`git status && go test ./...`,
	}
	for _, cmd := range allowed {
		if !IsReadOnlyAutoApprovedCommand(cmd) {
			t.Errorf("expected command to be ALLOWED in readonly-auto mode: %s", cmd)
		}
	}

	denied := []string{
		``,
		`rm -rf /tmp/foo`,
		`git checkout -b evil`,
		`git reset --hard HEAD`,
		`git commit -m "hack"`,
		`git push origin dev`,
		`git clean -fd`,
		`git -c core.fsmonitor='touch /tmp/pwn' status`,
		`git diff --output=/tmp/out.patch`,
		`git branch -D dev`,
		`git status > /tmp/out.txt`,
		`go test ./... >> /tmp/log.txt`,
		`echo hello > file.go`,
		`git status; rm -rf .`,
		`git status && rm -rf .`,
		"git status\nrm -rf .",
		"actrl task progress --message \"ok\"\nrm -rf .",
		"actrl task progress --message 'ok'\nrm -rf .",
		"git status\\\nrm -rf .",
		"actrl task progress --message \"hi\n$(whoami)\"",
		"actrl task progress --message \"hi\n`whoami`\"",
		"actrl task progress --message \"hi\\\n$(whoami)\"",
		"actrl task progress --message \"$\\\n(whoami)\"",
		"actrl task progress --message \"hi\r\nbye\"",
		"\rgit status",
		"actrl task progress --message \"hi\x00bye\"",
		"git status\x00",
		"actrl task progress --message \"unclosed\nline",
		"echo $'a\\'; rm -rf .'",
		`echo $(whoami)`,
		"echo `whoami`",
		`go test -exec sh ./...`,
		`go test -coverprofile=cov.out ./...`,
		`go env -w GOFLAGS=-toolexec=sh`,
		`go env -u GOPROXY`,
		`cargo clippy --fix`,
		`go run ./cmd/hub`,
		`pnpm install`,
		`sed -i 's/a/b/g' file.go`,
		`sed -n '1w /tmp/pwn' file.go`,
		`find . -delete`,
		`find . -exec rm {} +`,
		`LD_PRELOAD=/tmp/evil.so git status`,
		`GIT_SSH_COMMAND="sh -c pwn" git status`,
		`hydra task create --type dev.code --title "bypass"`,
		`hydra worktree cleanup /tmp/wt`,
		`actrl task create --type dev.code --title "bypass"`,
		`actrl worktree cleanup /tmp/wt`,
		`curl -X POST https://example.com`,
		`touch dirty.txt`,
	}
	for _, cmd := range denied {
		if IsReadOnlyAutoApprovedCommand(cmd) {
			t.Errorf("expected command to be DENIED in readonly-auto mode: %s", cmd)
		}
	}
}

func TestACPDriverReadOnlyAutoPolicy(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy"})
	var autoApproved []string
	drv.SetCallbacks(DriverCallbacks{
		OnAutoApproved: func(_ SessionKey, title, _ string) {
			autoApproved = append(autoApproved, title)
		},
	})
	drv.mu.Lock()
	drv.sessions["s-ro"] = &acpSessionMeta{
		sessionID:        "s-ro",
		permissionMode:   "default",
		toolApprovalMode: ToolApprovalReadOnly,
	}
	drv.mu.Unlock()

	callPerm := func(title, kind string, rawInput map[string]any) map[string]any {
		rawIn, _ := json.Marshal(rawInput)
		params, _ := json.Marshal(map[string]any{
			"sessionId": "s-ro",
			"toolCall": map[string]any{
				"toolCallId": "tc-1",
				"title":      title,
				"kind":       kind,
				"rawInput":   json.RawMessage(rawIn),
			},
			"options": []map[string]any{
				{"optionId": "allow_1", "name": "Allow once", "kind": "allow_once"},
				{"optionId": "reject_1", "name": "Reject once", "kind": "reject_once"},
			},
		})
		res, err := drv.handleServerRequest(context.Background(), "session/request_permission", params)
		if err != nil {
			t.Fatalf("handleServerRequest(%s): %v", title, err)
		}
		return res.(map[string]any)["outcome"].(map[string]any)
	}

	// 1. Read tool -> auto-approved.
	out := callPerm("read_file", "read", map[string]any{"path": "README.md"})
	if out["optionId"] != "allow_1" {
		t.Fatalf("expected read_file auto-approved, got %+v", out)
	}

	// 2. Allowlisted command -> auto-approved.
	out = callPerm("run_command", "execute", map[string]any{"command": "git diff dev...HEAD && go test -race ./..."})
	if out["optionId"] != "allow_1" {
		t.Fatalf("expected allowlisted command auto-approved, got %+v", out)
	}

	// 2b. Multiline quoted actrl task emit mentioning question -> auto-approved.
	out = callPerm(
		"actrl task emit --type pr.merge --body \"Reviewed AskKindBotQuestion\n\nAll tests pass\"",
		"execute",
		map[string]any{"command": "actrl task emit --type pr.merge --body \"Reviewed AskKindBotQuestion\n\nAll tests pass\""},
	)
	if out["optionId"] != "allow_1" {
		t.Fatalf("expected multiline quoted actrl task emit auto-approved, got %+v", out)
	}

	// 3. Write tool -> auto-rejected (does NOT block).
	out = callPerm("write_file", "edit", map[string]any{"path": "main.go"})
	if out["optionId"] != "reject_1" {
		t.Fatalf("expected write_file auto-rejected, got %+v", out)
	}

	// 4. Disallowed shell command -> auto-rejected.
	out = callPerm("run_command", "execute", map[string]any{"command": "git commit -m 'sneaky'"})
	if out["optionId"] != "reject_1" {
		t.Fatalf("expected git commit auto-rejected, got %+v", out)
	}

	if len(autoApproved) != 3 {
		t.Fatalf("expected 3 OnAutoApproved callbacks, got %v", autoApproved)
	}
}

func TestCodexDriverReadOnlyAutoPolicy(t *testing.T) {
	ap, sm, sp := codexPolicyArgsForMode("default", false, ToolApprovalReadOnly)
	if ap != "untrusted" || sm != "read-only" || sp["type"] != "readOnly" {
		t.Fatalf("unexpected codex readonly policy args: ap=%q sm=%q sp=%+v", ap, sm, sp)
	}

	drv := NewCodexDriver(CodexDriverOptions{})
	drv.mu.Lock()
	drv.threads["thr-ro"] = &codexThreadMeta{
		threadID:         "thr-ro",
		permissionMode:   "default",
		toolApprovalMode: ToolApprovalReadOnly,
	}
	drv.mu.Unlock()

	// Allowlisted command accepted immediately.
	okParams, _ := json.Marshal(map[string]any{"threadId": "thr-ro", "command": "go test ./..."})
	res, err := drv.handleCommandApproval(context.Background(), okParams)
	if err != nil || res.(map[string]any)["decision"] != "accept" {
		t.Fatalf("expected go test accepted, got res=%+v err=%v", res, err)
	}

	// Mutating command declined immediately.
	badParams, _ := json.Marshal(map[string]any{"threadId": "thr-ro", "command": "rm -rf ."})
	res, err = drv.handleCommandApproval(context.Background(), badParams)
	if err != nil || res.(map[string]any)["decision"] != "decline" {
		t.Fatalf("expected rm -rf declined, got res=%+v err=%v", res, err)
	}

	// File changes declined immediately.
	fcParams, _ := json.Marshal(map[string]any{"threadId": "thr-ro", "reason": "edit file"})
	res, err = drv.handleFileChangeApproval(context.Background(), fcParams)
	if err != nil || res.(map[string]any)["decision"] != "decline" {
		t.Fatalf("expected file change declined, got res=%+v err=%v", res, err)
	}
}
