package adapters

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	MaxJSONLLineBytes = 16 * 1024 * 1024

	defaultSIGINTGrace  = 3 * time.Second
	defaultSIGTERMGrace = 3 * time.Second
)

type SessionRecord struct {
	AgentType               string
	SessionID               string
	Title                   string
	ProjectPath             string
	FilePath                string
	Status                  string // "idle" | "running" | "waiting_input" | "error"
	AppDataDir              string // optional isolated CLI app-data dir (e.g. Orca agy-sessions/<hash>) for in-place runtime routing
	ExternalSource          string // e.g. "orca" for external isolated sessions
	IsAutomated             bool
	UpdatedAt               int64
	Messages                []protocol.ContentMessage
	LatestUserSeq           int64
	LatestAssistantSeq      int64
	LatestAssistantMarkdown string
	LastError               string
	LastErrorAt             int64
}

type PromptOptions struct {
	PermissionMode string
	Policy         config.CLIPolicy
}

type AgentAdapter interface {
	Name() string
	BinaryName() string
	WatchRoots() []string
	Discover(ctx context.Context, allowedRoots []string) ([]SessionRecord, error)
	ParseSessionFile(filePath string) (*SessionRecord, error)
	RunFollowUp(ctx context.Context, rec SessionRecord, prompt string, opts PromptOptions) (*exec.Cmd, error)
	RunNewSession(ctx context.Context, projectPath, prompt string, opts PromptOptions) (*exec.Cmd, error)
}

// WatchDirFilter is optionally implemented by adapters to prune irrelevant
// subdirectories (e.g., steps/scratch/cache) from fsnotify directory watching.
type WatchDirFilter interface {
	ShouldWatchDir(root, dir string) bool
}

// ExtraWatchFilesProvider is optionally implemented by adapters whose status or
// index files live outside their transcript WatchRoots (e.g., agy's
// conversation_summaries.db and its SQLite WAL file).
type ExtraWatchFilesProvider interface {
	ExtraWatchFiles() []string
}

type activeRun struct {
	cmd       *exec.Cmd
	pid       int
	startedAt time.Time
	done      chan struct{}
	abortOnce sync.Once
	abortDone chan struct{}
}

type RunManager struct {
	mu           sync.Mutex
	runs         map[string]*activeRun
	sigintGrace  time.Duration
	sigtermGrace time.Duration
}

func NewRunManager() *RunManager {
	return &RunManager{
		runs:         make(map[string]*activeRun),
		sigintGrace:  defaultSIGINTGrace,
		sigtermGrace: defaultSIGTERMGrace,
	}
}

func (rm *RunManager) Key(agentType, sessionID string) string {
	return agentType + ":" + sessionID
}

func (rm *RunManager) IsRunning(key string) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	_, ok := rm.runs[key]
	return ok
}

func (rm *RunManager) Start(key string, cmd *exec.Cmd, onExit func(error)) *protocol.RPCError {
	if strings.TrimSpace(key) == "" {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "run key is required"}
	}
	if cmd == nil {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "command is required"}
	}

	rm.mu.Lock()
	if rm.runs == nil {
		rm.runs = make(map[string]*activeRun)
	}
	if _, busy := rm.runs[key]; busy {
		rm.mu.Unlock()
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session already has a running task; abort first"}
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	} else {
		attr := *cmd.SysProcAttr
		attr.Setpgid = true
		cmd.SysProcAttr = &attr
	}
	sigtermGrace := rm.sigtermGrace
	if sigtermGrace <= 0 {
		sigtermGrace = defaultSIGTERMGrace
	}
	var ctxCanceled atomic.Bool
	if cmd.Cancel != nil {
		cmd.Cancel = func() error {
			ctxCanceled.Store(true)
			if cmd.Process == nil || cmd.Process.Pid <= 0 {
				return os.ErrProcessDone
			}
			err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		if cmd.WaitDelay == 0 {
			cmd.WaitDelay = sigtermGrace
		}
	}
	if err := cmd.Start(); err != nil {
		rm.mu.Unlock()
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "failed to start cli: " + err.Error()}
	}
	run := &activeRun{
		cmd:       cmd,
		pid:       cmd.Process.Pid,
		startedAt: time.Now(),
		done:      make(chan struct{}),
		abortDone: make(chan struct{}),
	}
	rm.runs[key] = run
	rm.mu.Unlock()

	go func() {
		err := cmd.Wait()
		if ctxCanceled.Load() && pgidAlive(run.pid) {
			_ = syscall.Kill(-run.pid, syscall.SIGTERM)
			waitForPGIDExitOrKill(run.pid, sigtermGrace)
		}
		rm.mu.Lock()
		if cur, ok := rm.runs[key]; ok && cur == run {
			delete(rm.runs, key)
		}
		rm.mu.Unlock()
		close(run.done)
		if onExit != nil {
			onExit(err)
		}
	}()
	return nil
}

func (rm *RunManager) Abort(key string) *protocol.RPCError {
	rm.mu.Lock()
	run, ok := rm.runs[key]
	rm.mu.Unlock()
	if !ok || run.pid <= 0 {
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "no active managed run for session"}
	}
	rm.abortRun(run)
	return nil
}

// AbortAll signals all active managed runs to terminate and waits for them to exit.
func (rm *RunManager) AbortAll() {
	rm.mu.Lock()
	runs := make([]*activeRun, 0, len(rm.runs))
	for _, run := range rm.runs {
		runs = append(runs, run)
	}
	rm.mu.Unlock()

	for _, run := range runs {
		rm.abortRun(run)
	}
	for _, run := range runs {
		<-run.done
		<-run.abortDone
	}
}

func (rm *RunManager) abortRun(run *activeRun) {
	if run == nil || run.pid <= 0 {
		return
	}
	sigintGrace := rm.sigintGrace
	if sigintGrace <= 0 {
		sigintGrace = defaultSIGINTGrace
	}
	sigtermGrace := rm.sigtermGrace
	if sigtermGrace <= 0 {
		sigtermGrace = defaultSIGTERMGrace
	}

	run.abortOnce.Do(func() {
		select {
		case <-run.done:
			if !pgidAlive(run.pid) {
				close(run.abortDone)
				return
			}
			go func() {
				defer close(run.abortDone)
				_ = syscall.Kill(-run.pid, syscall.SIGTERM)
				waitForPGIDExitOrKill(run.pid, sigtermGrace)
			}()
			return
		default:
		}
		_ = syscall.Kill(-run.pid, syscall.SIGINT)

		go func() {
			defer close(run.abortDone)

			sigintTimer := time.NewTimer(sigintGrace)
			select {
			case <-run.done:
				sigintTimer.Stop()
				if pgidAlive(run.pid) {
					_ = syscall.Kill(-run.pid, syscall.SIGTERM)
					waitForPGIDExitOrKill(run.pid, sigtermGrace)
				}
				return
			case <-sigintTimer.C:
			}

			if pgidAlive(run.pid) {
				_ = syscall.Kill(-run.pid, syscall.SIGTERM)
			}
			sigtermDeadline := time.Now().Add(sigtermGrace)

			sigtermTimer := time.NewTimer(sigtermGrace)
			select {
			case <-run.done:
				sigtermTimer.Stop()
				waitForPGIDExitOrKill(run.pid, time.Until(sigtermDeadline))
				return
			case <-sigtermTimer.C:
			}

			if pgidAlive(run.pid) {
				_ = syscall.Kill(-run.pid, syscall.SIGKILL)
			}
		}()
	})
}

func pgidAlive(pid int) bool {
	return pid > 0 && syscall.Kill(-pid, 0) == nil
}

func waitForPGIDExitOrKill(pid int, grace time.Duration) {
	if !pgidAlive(pid) {
		return
	}
	if grace > 0 {
		deadline := time.Now().Add(grace)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for time.Now().Before(deadline) {
			if !pgidAlive(pid) {
				return
			}
			<-ticker.C
		}
	}
	if pgidAlive(pid) {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}

func ProjectID(projectPath string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(projectPath)))
	return hex.EncodeToString(sum[:8])
}

func TruncatePreview(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

type managedWorktreeDirsKey struct{}

// WithManagedWorktreeDir attaches a single canonical managed worktree base
// directory to ctx so adapter discovery can recognize Bot/Workroom worktree sessions
// without relaxing global sensitive-directory protections on ~/.hydra or ~/.actrl.
func WithManagedWorktreeDir(ctx context.Context, dir string) context.Context {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		if ctx == nil {
			return context.Background()
		}
		return ctx
	}
	return WithManagedWorktreeDirs(ctx, []string{trimmed})
}

// WithManagedWorktreeDirs attaches one or more canonical managed worktree/scratch
// base directories to ctx for adapter discovery.
func WithManagedWorktreeDirs(ctx context.Context, dirs []string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	cleaned := make([]string, 0, len(dirs))
	seen := make(map[string]struct{}, len(dirs))
	for _, d := range dirs {
		t := strings.TrimSpace(d)
		if t == "" {
			continue
		}
		c := filepath.Clean(t)
		if _, dup := seen[c]; dup {
			continue
		}
		seen[c] = struct{}{}
		cleaned = append(cleaned, c)
	}
	if len(cleaned) == 0 {
		return ctx
	}
	return context.WithValue(ctx, managedWorktreeDirsKey{}, cleaned)
}

// ManagedWorktreeDirsFromContext returns all managed worktree base directories
// attached to ctx.
func ManagedWorktreeDirsFromContext(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(managedWorktreeDirsKey{}).([]string)
	return v
}

// ManagedWorktreeDirFromContext returns the primary managed worktree base directory
// attached to ctx, or "" if none was set.
func ManagedWorktreeDirFromContext(ctx context.Context) string {
	dirs := ManagedWorktreeDirsFromContext(ctx)
	if len(dirs) == 0 {
		return ""
	}
	return dirs[0]
}

// IsProjectPathAllowed reports whether path is an absolute path inside at least
// one allowed root and does not traverse any built-in sensitive system or
// credential directory.
func IsProjectPathAllowed(path string, roots []string) bool {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return false
	}
	if !IsUnderAnyRoot(trimmed, roots) {
		return false
	}
	return !config.IsSensitivePath(trimmed)
}

// IsProjectPathAllowedInContext reports whether path is allowed under roots
// (with full sensitive-path checks) or is a valid managed Bot/Workroom worktree path
// beneath one of the daemon-supplied managed base directories attached to ctx.
func IsProjectPathAllowedInContext(ctx context.Context, path string, roots []string) bool {
	if IsProjectPathAllowed(path, roots) {
		return true
	}
	for _, wtDir := range ManagedWorktreeDirsFromContext(ctx) {
		if wtDir != "" && IsManagedWorktreePath(path, wtDir) {
			return true
		}
	}
	return false
}

// IsManagedWorktreePath reports whether path is a valid managed Bot worktree
// directory (<worktreeDir>/<repoKey>/<taskSlug>[/...]) without symlink escape,
// dangling symlinks, or sensitive subdirectories inside the worktree. It delegates
// directly to fspolicy.IsWorktreePathAllowed.
func IsManagedWorktreePath(path, worktreeDir string) bool {
	return fspolicy.IsWorktreePathAllowed(path, worktreeDir)
}

func IsUnderAnyRoot(path string, roots []string) bool {
	if len(roots) == 0 || strings.TrimSpace(path) == "" {
		return false
	}
	resolvedPath, ok := resolvePathWithSymlinks(path)
	if !ok {
		return false
	}
	for _, r := range roots {
		resolvedRoot, ok := resolvePathWithSymlinks(r)
		if !ok {
			continue
		}
		if isSameOrUnder(resolvedPath, resolvedRoot) {
			return true
		}
	}
	return false
}

// ReadLineCapped reads a single newline-delimited line from r without allowing
// arbitrarily large lines to exhaust memory. Lines exceeding maxBytes are drained
// to the next '\n' (or EOF) in constant memory and reported with oversized=true.
// If EOF is reached after reading partial data without a trailing newline, both
// the data (or oversized=true) and io.EOF are returned.
func ReadLineCapped(r *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	if maxBytes <= 0 {
		maxBytes = MaxJSONLLineBytes
	}
	var buf []byte
	oversized := false
	for {
		chunk, err := r.ReadSlice('\n')
		if !oversized {
			if len(buf)+len(chunk) > maxBytes {
				oversized = true
				buf = nil
			} else if len(chunk) > 0 {
				buf = append(buf, chunk...)
			}
		}
		if err == nil {
			return buf, oversized, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return buf, oversized, io.EOF
		}
		return nil, oversized, err
	}
}

func resolvePathWithSymlinks(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", false
	}
	abs = filepath.Clean(abs)
	if realP, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(realP), true
	}
	// Resolve deepest existing ancestor so symlinked prefixes (e.g. /var -> /private/var)
	// and symlink escapes under non-existent leaf paths normalize consistently.
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, true
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if eval, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, eval)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...)), true
		}
	}
}

func isSameOrUnder(path, root string) bool {
	if path == root {
		return true
	}
	if root == string(filepath.Separator) {
		return strings.HasPrefix(path, root)
	}
	return strings.HasPrefix(path, root+string(filepath.Separator))
}

// AppendImageMarker appends a lightweight placeholder marker ("[Image]" or "[N images]")
// to user message text when structured image blocks were attached, without exposing base64 payloads.
func AppendImageMarker(text string, imageCount int) string {
	trimmed := strings.TrimSpace(text)
	if imageCount <= 0 {
		return trimmed
	}
	marker := "[Image]"
	if imageCount > 1 {
		marker = fmt.Sprintf("[%d images]", imageCount)
	}
	if trimmed == "" {
		return marker
	}
	return trimmed + "\n\n" + marker
}
