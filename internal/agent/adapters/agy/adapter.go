package agy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/protocol"
)

const readBufSize = 64 * 1024

var _ adapters.AgentAdapter = (*Adapter)(nil)

type Adapter struct {
	brainRoot string
	binary    string
}

func New(brainRoot, binary string) *Adapter {
	if brainRoot == "" {
		home, _ := os.UserHomeDir()
		brainRoot = filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	}
	brainRoot = filepath.Clean(brainRoot)
	if binary == "" {
		binary = "agy"
	}
	return &Adapter{brainRoot: brainRoot, binary: binary}
}

func (a *Adapter) Name() string         { return "agy" }
func (a *Adapter) BinaryName() string   { return filepath.Base(a.binary) }
func (a *Adapter) WatchRoots() []string { return []string{a.brainRoot} }

func (a *Adapter) Discover(ctx context.Context, allowedRoots []string) ([]adapters.SessionRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(a.brainRoot)
	if err != nil {
		return nil, nil
	}
	var out []adapters.SessionRecord
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !e.IsDir() {
			continue
		}
		tp := filepath.Join(a.brainRoot, e.Name(), ".system_generated", "logs", "transcript.jsonl")
		if !adapters.IsUnderAnyRoot(tp, []string{a.brainRoot}) {
			continue
		}
		if _, err := os.Stat(tp); err != nil {
			continue
		}
		rec, err := a.ParseSessionFile(tp)
		if err != nil || rec == nil {
			continue
		}
		rec.SessionID = e.Name()
		if strings.TrimSpace(rec.ProjectPath) == "" || !adapters.IsUnderAnyRoot(rec.ProjectPath, allowedRoots) {
			continue
		}
		out = append(out, *rec)
	}
	return out, nil
}

func (a *Adapter) ParseSessionFile(filePath string) (*adapters.SessionRecord, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, _ := f.Stat()
	// Derive conversation ID from .../<conv-id>/.system_generated/logs/transcript.jsonl
	convID := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Clean(filePath)))))
	if convID == "." || convID == "/" || convID == string(filepath.Separator) {
		convID = ""
	}
	rec := &adapters.SessionRecord{
		AgentType: "agy",
		SessionID: convID,
		FilePath:  filePath,
		Status:    "idle",
	}
	if info != nil {
		rec.UpdatedAt = info.ModTime().Unix()
	}

	reader := bufio.NewReaderSize(f, readBufSize)
	var seq int64
	for {
		rawLine, oversized, readErr := adapters.ReadLineCapped(reader, adapters.MaxJSONLLineBytes)
		if !oversized && len(rawLine) > 0 {
			line := bytes.TrimSpace(rawLine)
			if len(line) > 0 {
				var row struct {
					Type        string `json:"type"`
					Content     string `json:"content"`
					CreatedAt   string `json:"created_at"`
					Status      string `json:"status"`
					ProjectPath string `json:"project_path"`
					CWD         string `json:"cwd"`
					Workspace   string `json:"workspace"`
				}
				if json.Unmarshal(line, &row) == nil {
					if rec.ProjectPath == "" {
						switch {
						case strings.TrimSpace(row.ProjectPath) != "":
							rec.ProjectPath = strings.TrimSpace(row.ProjectPath)
						case strings.TrimSpace(row.CWD) != "":
							rec.ProjectPath = strings.TrimSpace(row.CWD)
						case strings.TrimSpace(row.Workspace) != "":
							rec.ProjectPath = strings.TrimSpace(row.Workspace)
						}
					}

					ts := rec.UpdatedAt
					if t, parseErr := time.Parse(time.RFC3339Nano, row.CreatedAt); parseErr == nil {
						ts = t.Unix()
					}
					switch row.Type {
					case "USER_INPUT":
						c := strings.TrimSpace(row.Content)
						if c != "" {
							seq++
							rec.Messages = append(rec.Messages, protocol.ContentMessage{
								Seq:       seq,
								Role:      "user",
								Markdown:  c,
								Timestamp: ts,
								Origin:    "local",
							})
							rec.LatestUserSeq = seq
							if rec.Title == "" {
								rec.Title = adapters.TruncatePreview(c, 60)
							}
						}
					case "PLANNER_RESPONSE":
						// Strictly read Content only; thinking and tool_calls are intentionally excluded.
						c := strings.TrimSpace(row.Content)
						if c != "" {
							seq++
							rec.Messages = append(rec.Messages, protocol.ContentMessage{
								Seq:       seq,
								Role:      "assistant",
								Markdown:  c,
								Timestamp: ts,
								Origin:    "local",
							})
							rec.LatestAssistantSeq = seq
							rec.LatestAssistantMarkdown = c
						}
					}
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, readErr
		}
	}
	return rec, nil
}

func (a *Adapter) buildPermissionArgs(opts adapters.PromptOptions) []string {
	perm := opts.PermissionMode
	if perm == "" {
		perm = opts.Policy.DefaultPermission
	}
	if perm == "full-access" && opts.Policy.AllowFullAccess {
		return []string{"--dangerously-skip-permissions"}
	}
	return nil
}

func (a *Adapter) RunFollowUp(ctx context.Context, rec adapters.SessionRecord, prompt string, opts adapters.PromptOptions) (*exec.Cmd, error) {
	if err := validateSessionID(rec.SessionID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rec.ProjectPath) == "" {
		return nil, fmt.Errorf("project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return nil, fmt.Errorf("prompt must not contain NUL byte")
	}
	bin := a.binary
	if p := strings.TrimSpace(opts.Policy.BinaryPath); p != "" {
		bin = p
	}
	args := append(a.buildPermissionArgs(opts), "--resume", rec.SessionID, "-p="+prompt)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = rec.ProjectPath
	return cmd, nil
}

func (a *Adapter) RunNewSession(ctx context.Context, projectPath, prompt string, opts adapters.PromptOptions) (*exec.Cmd, error) {
	if strings.TrimSpace(projectPath) == "" {
		return nil, fmt.Errorf("project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return nil, fmt.Errorf("prompt must not contain NUL byte")
	}
	bin := a.binary
	if p := strings.TrimSpace(opts.Policy.BinaryPath); p != "" {
		bin = p
	}
	args := append(a.buildPermissionArgs(opts), "-p="+prompt)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = projectPath
	return cmd, nil
}

func validateSessionID(id string) error {
	if id == "" || strings.TrimSpace(id) != id {
		return fmt.Errorf("invalid session id %q", id)
	}
	if strings.HasPrefix(id, "-") {
		return fmt.Errorf("invalid session id %q: must not start with '-'", id)
	}
	if id == "." || id == ".." {
		return fmt.Errorf("invalid session id %q", id)
	}
	for _, r := range id {
		if r == 0 || r == '\n' || r == '\r' || r == '/' || r == '\\' || r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid session id %q: contains forbidden character", id)
		}
	}
	return nil
}
