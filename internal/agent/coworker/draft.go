package coworker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

type draftTurnResult struct {
	err error
}

const (
	draftJobTimeout        = 5 * time.Minute
	maxConcurrentDraftJobs = 4
	maxRetainedDraftJobs   = 20
)

type draftJobRecord struct {
	job    protocol.CoworkerDraftJob
	cancel context.CancelFunc
}

// AIDraftCoworker runs an ephemeral single-shot generation turn using the configured
// CLI/model to produce a validated CoworkerDetail draft without persisting to disk.
func (m *Manager) AIDraftCoworker(ctx context.Context, req protocol.AIDraftCoworkerRequest) (protocol.CoworkerDetail, error) {
	if m.rt == nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("runtime manager is not configured")
	}
	if m.isReadOnly() {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: machine is in read-only mode", ErrReadOnly)
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: prompt is required", ErrInvalidInput)
	}

	cli := strings.TrimSpace(req.CLI)
	if cli == "" {
		cli = "codex"
	}
	model := strings.TrimSpace(req.Model)

	draftDir := filepath.Join(m.globalDir, "workrooms", "_drafts")
	if err := os.MkdirAll(draftDir, 0o700); err != nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("create draft scratch dir: %w", err)
	}

	perm := "read-only"
	patch := runtime.ConfigPatch{
		PermissionMode: &perm,
		UseBotBroker:   true,
	}
	if model != "" {
		patch.Model = &model
	}

	draftPrompt := buildAIDraftPrompt(prompt)
	m.beginPendingCreate()
	creatingDraft := true
	defer func() {
		if creatingDraft {
			m.endPendingCreate()
		}
	}()
	sessionID, _, rpcErr := m.rt.CreateSession(ctx, cli, draftDir, runtime.PromptInput{Text: draftPrompt}, patch)
	if rpcErr != nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("start draft session: %s", rpcErr.Message)
	}

	key := runtime.SessionKey{AgentType: cli, SessionID: sessionID}
	doneCh := make(chan draftTurnResult, 1)

	m.mu.Lock()
	m.knownDraftSessions[key] = struct{}{}
	if earlyErr, ok := m.earlyTurnFinished[key]; ok {
		delete(m.earlyTurnFinished, key)
		doneCh <- draftTurnResult{err: earlyErr}
	} else {
		m.draftSessions[key] = doneCh
	}
	creatingDraft = false
	m.endPendingCreateLocked()
	m.mu.Unlock()
	if m.store != nil {
		_ = m.store.RecordDraftSession(cli, sessionID)
	}
	m.recordKnownSession(cli, sessionID)

	defer func() {
		m.mu.Lock()
		delete(m.draftSessions, key)
		m.mu.Unlock()
		m.rt.CloseSession(context.Background(), cli, sessionID)
	}()

	select {
	case res := <-doneCh:
		if res.err != nil {
			return protocol.CoworkerDetail{}, fmt.Errorf("draft turn failed: %w", res.err)
		}
	case <-ctx.Done():
		_ = m.rt.CancelTurn(context.Background(), cli, sessionID)
		return protocol.CoworkerDetail{}, ctx.Err()
	}

	rawText := strings.TrimSpace(m.rt.LastCompletedMarkdown(cli, sessionID))
	if rawText == "" {
		live, liveErr := m.rt.GetSessionLiveState(ctx, cli, sessionID, draftDir, false)
		if liveErr != nil {
			return protocol.CoworkerDetail{}, fmt.Errorf("read draft output: %s", liveErr.Message)
		}
		rawText = extractLiveStateText(live)
	}
	return parseAIDraftOutput(rawText, cli, model)
}

func newDraftJobID() (string, error) {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate draft job id: %w", err)
	}
	return "draft-" + hex.EncodeToString(raw[:]), nil
}

// StartAIDraftCoworker launches an asynchronous background AI Coworker generation job
// that automatically creates the resulting Coworker in the target scope on completion.
func (m *Manager) StartAIDraftCoworker(req protocol.AIDraftCoworkerRequest) (protocol.CoworkerDraftJob, error) {
	if m.rt == nil {
		return protocol.CoworkerDraftJob{}, fmt.Errorf("runtime manager is not configured")
	}
	if m.isReadOnly() {
		return protocol.CoworkerDraftJob{}, fmt.Errorf("%w: machine is in read-only mode", ErrReadOnly)
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return protocol.CoworkerDraftJob{}, fmt.Errorf("%w: prompt is required", ErrInvalidInput)
	}
	normScope, err := NormalizeScopeRoot(req.ScopeRoot, m.fsPolicy())
	if err != nil {
		return protocol.CoworkerDraftJob{}, err
	}
	cli := strings.TrimSpace(req.CLI)
	if cli == "" {
		cli = "codex"
	}
	model := strings.TrimSpace(req.Model)
	jobID, err := newDraftJobID()
	if err != nil {
		return protocol.CoworkerDraftJob{}, err
	}

	now := time.Now().Unix()
	job := protocol.CoworkerDraftJob{
		JobID:     jobID,
		MachineID: m.machineID,
		Status:    "running",
		Prompt:    prompt,
		CLI:       cli,
		Model:     model,
		ScopeRoot: normScope,
		StartedAt: now,
		UpdatedAt: now,
	}

	jobCtx, jobCancel := context.WithTimeout(m.baseCtx(), draftJobTimeout)

	m.mu.Lock()
	runningCount := 0
	for _, rec := range m.draftJobs {
		if rec.job.Status == "running" {
			runningCount++
		}
	}
	if runningCount >= maxConcurrentDraftJobs {
		m.mu.Unlock()
		jobCancel()
		return protocol.CoworkerDraftJob{}, fmt.Errorf("%w: too many coworker drafts already running (max %d)", ErrConflict, maxConcurrentDraftJobs)
	}
	m.draftJobs[jobID] = &draftJobRecord{
		job:    job,
		cancel: jobCancel,
	}
	m.pruneDraftJobsLocked()
	m.mu.Unlock()

	m.emitDraftJobUpdated(job, false)

	reqCopy := protocol.AIDraftCoworkerRequest{
		Prompt:    prompt,
		CLI:       cli,
		Model:     model,
		ScopeRoot: normScope,
	}
	m.wg.Add(1)
	go m.runAIDraftJob(jobCtx, jobID, reqCopy)
	return job, nil
}

func (m *Manager) runAIDraftJob(ctx context.Context, jobID string, req protocol.AIDraftCoworkerRequest) {
	defer m.wg.Done()

	detail, err := m.AIDraftCoworker(ctx, req)
	if err != nil {
		// Check whether the job context was ALREADY cancelled (e.g. via CancelCoworkerDraft)
		// BEFORE invoking rec.cancel(), which itself cancels ctx!
		wasCancelled := errors.Is(ctx.Err(), context.Canceled)
		m.mu.Lock()
		rec, exists := m.draftJobs[jobID]
		if !exists || rec.job.Status == "cancelled" {
			m.mu.Unlock()
			return
		}
		if rec.cancel != nil {
			rec.cancel()
			rec.cancel = nil
		}
		if wasCancelled {
			cancelledJob := rec.job
			cancelledJob.Status = "cancelled"
			cancelledJob.UpdatedAt = time.Now().Unix()
			delete(m.draftJobs, jobID)
			m.mu.Unlock()
			m.emitDraftJobUpdated(cancelledJob, true)
			return
		}
		rec.job.Status = "failed"
		rec.job.Error = err.Error()
		rec.job.UpdatedAt = time.Now().Unix()
		failedJob := rec.job
		m.mu.Unlock()
		m.emitDraftJobUpdated(failedJob, false)
		return
	}

	created, createErr := m.createDraftedCoworkerWithDedup(req.ScopeRoot, detail)
	if createErr != nil {
		m.mu.Lock()
		rec, exists := m.draftJobs[jobID]
		if !exists || rec.job.Status == "cancelled" {
			m.mu.Unlock()
			return
		}
		if rec.cancel != nil {
			rec.cancel()
			rec.cancel = nil
		}
		rec.job.Status = "failed"
		rec.job.Error = createErr.Error()
		rec.job.UpdatedAt = time.Now().Unix()
		failedJob := rec.job
		m.mu.Unlock()
		m.emitDraftJobUpdated(failedJob, false)
		return
	}

	m.mu.Lock()
	rec, exists := m.draftJobs[jobID]
	if !exists || rec.job.Status == "cancelled" {
		m.mu.Unlock()
		m.emitRosterUpdated(created.Summary.ScopeRoot)
		return
	}
	if rec.cancel != nil {
		rec.cancel()
		rec.cancel = nil
	}
	summaryCopy := created.Summary
	completedJob := rec.job
	completedJob.Status = "completed"
	completedJob.Error = ""
	completedJob.Coworker = &summaryCopy
	completedJob.UpdatedAt = time.Now().Unix()
	delete(m.draftJobs, jobID)
	m.mu.Unlock()

	m.emitRosterUpdated(created.Summary.ScopeRoot)
	m.emitDraftJobUpdated(completedJob, false)
}

func (m *Manager) createDraftedCoworkerWithDedup(scopeRoot string, detail protocol.CoworkerDetail) (protocol.CoworkerDetail, error) {
	baseID := strings.TrimSpace(detail.Summary.ID)
	for attempt := 0; attempt < 20; attempt++ {
		candidateID := baseID
		if attempt > 0 {
			suffix := fmt.Sprintf("-%d", attempt+1)
			maxBase := 48 - len(suffix)
			if len(baseID) > maxBase {
				candidateID = strings.TrimRight(baseID[:maxBase], "-_") + suffix
			} else {
				candidateID = baseID + suffix
			}
		}
		created, err := m.roster.Create(protocol.CreateCoworkerRequest{
			ID:          candidateID,
			ScopeRoot:   scopeRoot,
			Name:        detail.Summary.Name,
			Title:       detail.Summary.Title,
			Avatar:      detail.Summary.Avatar,
			Color:       detail.Summary.Color,
			Description: detail.Summary.Description,
			Runtime:     detail.Summary.Runtime,
			Permissions: detail.Summary.Permissions,
			Skills:      detail.Summary.Skills,
			SoulMD:      detail.SoulMD,
		})
		if err == nil {
			return created, nil
		}
		if !errors.Is(err, ErrConflict) {
			return protocol.CoworkerDetail{}, err
		}
	}
	return protocol.CoworkerDetail{}, fmt.Errorf("%w: could not allocate unique coworker id for %q", ErrConflict, baseID)
}

// CancelCoworkerDraft cancels an in-flight background AI Coworker draft job.
func (m *Manager) CancelCoworkerDraft(jobID string) (*protocol.CoworkerDraftJob, error) {
	if m.isReadOnly() {
		return nil, fmt.Errorf("%w: machine is in read-only mode", ErrReadOnly)
	}
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil, fmt.Errorf("%w: job_id is required", ErrInvalidInput)
	}
	m.mu.Lock()
	rec, ok := m.draftJobs[jobID]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: draft job %q not found", ErrNotFound, jobID)
	}
	cancelFn := rec.cancel
	rec.cancel = nil
	rec.job.Status = "cancelled"
	rec.job.UpdatedAt = time.Now().Unix()
	cancelled := rec.job
	delete(m.draftJobs, jobID)
	m.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	m.emitDraftJobUpdated(cancelled, true)
	return &cancelled, nil
}

// DismissCoworkerDraft removes a non-running (e.g. failed) draft job card from the machine.
func (m *Manager) DismissCoworkerDraft(jobID string) error {
	if m.isReadOnly() {
		return fmt.Errorf("%w: machine is in read-only mode", ErrReadOnly)
	}
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return fmt.Errorf("%w: job_id is required", ErrInvalidInput)
	}
	m.mu.Lock()
	rec, ok := m.draftJobs[jobID]
	if !ok {
		m.mu.Unlock()
		return nil
	}
	if rec.job.Status == "running" {
		m.mu.Unlock()
		return fmt.Errorf("%w: draft job %q is still running; cancel it first", ErrConflict, jobID)
	}
	removed := rec.job
	delete(m.draftJobs, jobID)
	m.mu.Unlock()

	m.emitDraftJobUpdated(removed, true)
	return nil
}

// ListDraftJobs returns all active and retained (failed) AI draft jobs, newest first.
func (m *Manager) ListDraftJobs() []protocol.CoworkerDraftJob {
	m.mu.Lock()
	out := make([]protocol.CoworkerDraftJob, 0, len(m.draftJobs))
	for _, rec := range m.draftJobs {
		out = append(out, rec.job)
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt > out[j].StartedAt
		}
		return out[i].JobID > out[j].JobID
	})
	return out
}

func (m *Manager) pruneDraftJobsLocked() {
	if len(m.draftJobs) <= maxRetainedDraftJobs {
		return
	}
	var nonRunning []string
	for id, rec := range m.draftJobs {
		if rec.job.Status != "running" {
			nonRunning = append(nonRunning, id)
		}
	}
	sort.Slice(nonRunning, func(i, j int) bool {
		return m.draftJobs[nonRunning[i]].job.UpdatedAt < m.draftJobs[nonRunning[j]].job.UpdatedAt
	})
	for _, id := range nonRunning {
		if len(m.draftJobs) <= maxRetainedDraftJobs {
			break
		}
		delete(m.draftJobs, id)
	}
}

func (m *Manager) emitDraftJobUpdated(job protocol.CoworkerDraftJob, removed bool) {
	if m.onEvent == nil {
		return
	}
	m.onEvent(protocol.EventCoworkerDraftJobUpdated, protocol.CoworkerDraftJobEvent{
		MachineID: m.machineID,
		Job:       job,
		Removed:   removed,
	})
}

// --- AI Draft Parsing Helpers ---

func buildAIDraftPrompt(userPrompt string) string {
	return fmt.Sprintf(`You are drafting a Hydra AI Coworker blueprint from the Owner's description.
Return ONLY a single valid JSON object (no surrounding commentary) with these fields:
{
  "id": "lowercase-slug",
  "name": "Display Name",
  "title": "Short Role Title",
  "avatar": "2-letter initials",
  "color": "#6366f1",
  "description": "One-sentence summary of this coworker's expertise",
  "cli_permission": "default" | "workspace-write" | "full-access",
  "skills": ["skill-1", "skill-2"],
  "soul_md": "# Role Name\n\nFull markdown SOUL.md instructions..."
}

Owner request:
%s`, userPrompt)
}

var (
	jsonFenceRe = regexp.MustCompile("(?s)```(?:json)?\\s*(\\{.*?\\})\\s*```")
	slugCleanRe = regexp.MustCompile(`[^a-z0-9_-]+`)
)

func parseAIDraftOutput(raw, cli, model string) (protocol.CoworkerDetail, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: AI draft returned empty output", ErrInvalidInput)
	}
	jsonPayload := trimmed
	if m := jsonFenceRe.FindStringSubmatch(trimmed); len(m) == 2 {
		jsonPayload = m[1]
	} else if start := strings.Index(trimmed, "{"); start >= 0 {
		if end := strings.LastIndex(trimmed, "}"); end > start {
			jsonPayload = trimmed[start : end+1]
		}
	}

	var parsed struct {
		ID            string   `json:"id"`
		Name          string   `json:"name"`
		Title         string   `json:"title"`
		Avatar        string   `json:"avatar"`
		Color         string   `json:"color"`
		Description   string   `json:"description"`
		CLIPermission string   `json:"cli_permission"`
		Skills        []string `json:"skills"`
		SoulMD        string   `json:"soul_md"`
	}
	if err := json.Unmarshal([]byte(jsonPayload), &parsed); err != nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: parse AI draft JSON: %v", ErrInvalidInput, err)
	}

	name := strings.TrimSpace(parsed.Name)
	if name == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: AI draft missing name", ErrInvalidInput)
	}

	id := strings.ToLower(strings.TrimSpace(parsed.ID))
	if id == "" {
		id = strings.ToLower(strings.ReplaceAll(name, " ", "-"))
	}
	id = slugCleanRe.ReplaceAllString(id, "-")
	id = strings.Trim(id, "-_")
	if len(id) > 48 {
		id = id[:48]
	}
	if err := ValidateCoworkerID(id); err != nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: AI draft produced invalid id %q", ErrInvalidInput, parsed.ID)
	}

	perm, err := NormalizeCLIPermission(parsed.CLIPermission)
	if err != nil {
		perm = PermissionDefault
	}
	soul := strings.TrimSpace(parsed.SoulMD)
	if soul == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: AI draft missing soul_md", ErrInvalidInput)
	}

	return protocol.CoworkerDetail{
		Summary: protocol.CoworkerSummary{
			ID:          id,
			Name:        name,
			Title:       strings.TrimSpace(parsed.Title),
			Avatar:      strings.TrimSpace(parsed.Avatar),
			Color:       strings.TrimSpace(parsed.Color),
			Description: strings.TrimSpace(parsed.Description),
			Runtime: protocol.CoworkerRuntimeSpec{
				CLI:   cli,
				Model: model,
			},
			Permissions: protocol.CoworkerPermissionsSpec{
				CLIPermission: perm,
			},
			Skills:      sanitizeSkills(parsed.Skills),
			TrustStatus: TrustStatusTrusted,
			SoulPreview: SoulPreview(soul),
		},
		SoulMD: soul,
	}, nil
}
