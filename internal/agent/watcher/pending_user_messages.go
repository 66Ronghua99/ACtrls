package watcher

import (
	"fmt"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/google/uuid"
)

const pendingNonNativeTTL = 60 * time.Second

// formatPendingUserMarkdown builds display-only user markdown from raw prompt text
// and resolved attachments without exposing base64 payloads or rebind context envelopes.
func formatPendingUserMarkdown(text string, imageCount int, files []runtime.ResolvedFile) string {
	body := strings.TrimSpace(text)
	if body == "" && len(files) > 0 {
		mentions := make([]string, 0, len(files))
		for _, f := range files {
			rel := strings.TrimSpace(f.RelPath)
			if rel == "" {
				continue
			}
			switch {
			case f.StartLine > 0 && f.EndLine > f.StartLine:
				mentions = append(mentions, fmt.Sprintf("@%s#L%d-L%d", rel, f.StartLine, f.EndLine))
			case f.StartLine > 0:
				mentions = append(mentions, fmt.Sprintf("@%s#L%d", rel, f.StartLine))
			default:
				mentions = append(mentions, "@"+rel)
			}
		}
		body = strings.Join(mentions, " ")
	}
	return adapters.AppendImageMarker(body, imageCount)
}

func countUserMessages(msgs []protocol.ContentMessage) int {
	n := 0
	for _, msg := range msgs {
		if msg.Role == "user" {
			n++
		}
	}
	return n
}

func (m *Manager) hasPendingUserMessages(key string) bool {
	m.mu.RLock()
	has := len(m.pendingUserMsgs[key]) > 0
	m.mu.RUnlock()
	return has
}

func (m *Manager) enqueuePendingUserMessage(key, markdown string, curUserCount int, curLastSeq int64, nonNative bool) string {
	if strings.TrimSpace(markdown) == "" {
		return ""
	}
	now := m.now()
	id := "pum-" + uuid.NewString()

	m.mu.Lock()
	defer m.mu.Unlock()

	queue := m.pendingUserMsgs[key]
	kept := make([]pendingUserMessage, 0, len(queue)+1)
	for _, entry := range queue {
		if entry.nonNative && now.Sub(entry.createdAt) >= pendingNonNativeTTL {
			continue
		}
		if curUserCount > entry.baseUserCount {
			continue
		}
		kept = append(kept, entry)
	}

	baseUserCount := curUserCount
	expectedSeq := curLastSeq + 1
	if expectedSeq < 1 {
		expectedSeq = 1
	}
	if len(kept) > 0 {
		prev := kept[len(kept)-1]
		if prev.baseUserCount+1 > baseUserCount {
			baseUserCount = prev.baseUserCount + 1
		}
		if prev.expectedSeq+1 > expectedSeq {
			expectedSeq = prev.expectedSeq + 1
		}
	}

	kept = append(kept, pendingUserMessage{
		id:            id,
		markdown:      markdown,
		timestamp:     now.Unix(),
		createdAt:     now,
		baseUserCount: baseUserCount,
		expectedSeq:   expectedSeq,
		nonNative:     nonNative,
	})
	m.pendingUserMsgs[key] = kept
	return id
}

func (m *Manager) removePendingUserMessage(key, id string) {
	if id == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	queue := m.pendingUserMsgs[key]
	if len(queue) == 0 {
		return
	}
	kept := make([]pendingUserMessage, 0, len(queue))
	for _, entry := range queue {
		if entry.id != id {
			kept = append(kept, entry)
		}
	}
	if len(kept) == 0 {
		delete(m.pendingUserMsgs, key)
	} else {
		m.pendingUserMsgs[key] = kept
	}
}

// ClearPendingUserMessages discards any unreconciled transient pending user prompts
// for (agentType, sessionID). Returns true if at least one entry was removed.
func (m *Manager) ClearPendingUserMessages(agentType, sessionID string) bool {
	key := m.runs.Key(agentType, sessionID)
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.pendingUserMsgs[key]) == 0 {
		return false
	}
	delete(m.pendingUserMsgs, key)
	return true
}

func (m *Manager) effectivePendingUserSeq(key string) int64 {
	now := m.now()
	m.mu.RLock()
	defer m.mu.RUnlock()

	var maxSeq int64
	for _, entry := range m.pendingUserMsgs[key] {
		if entry.nonNative && now.Sub(entry.createdAt) >= pendingNonNativeTTL {
			continue
		}
		if entry.expectedSeq > maxSeq {
			maxSeq = entry.expectedSeq
		}
	}
	return maxSeq
}

func (m *Manager) reconcilePendingUserMessagesLocked(
	key string,
	diskUserCount int,
	hasDiskMessages bool,
	mergedLatestUserSeq int64,
	now time.Time,
) bool {
	queue := m.pendingUserMsgs[key]
	if len(queue) == 0 {
		return false
	}
	kept := make([]pendingUserMessage, 0, len(queue))
	evicted := false
	for _, entry := range queue {
		if entry.nonNative && now.Sub(entry.createdAt) >= pendingNonNativeTTL {
			evicted = true
			continue
		}
		if hasDiskMessages {
			if diskUserCount > entry.baseUserCount {
				evicted = true
				continue
			}
		} else if mergedLatestUserSeq > 0 && mergedLatestUserSeq >= entry.expectedSeq {
			evicted = true
			continue
		}
		kept = append(kept, entry)
	}
	if !evicted {
		return false
	}
	if len(kept) == 0 {
		delete(m.pendingUserMsgs, key)
	} else {
		m.pendingUserMsgs[key] = kept
	}
	return true
}

func (m *Manager) overlayPendingUserMessages(key string, msgs []protocol.ContentMessage) []protocol.ContentMessage {
	diskUserCount := countUserMessages(msgs)
	now := m.now()

	m.mu.Lock()
	queue := m.pendingUserMsgs[key]
	if len(queue) == 0 {
		m.mu.Unlock()
		return msgs
	}
	kept := make([]pendingUserMessage, 0, len(queue))
	for _, entry := range queue {
		if entry.nonNative && now.Sub(entry.createdAt) >= pendingNonNativeTTL {
			continue
		}
		if diskUserCount > entry.baseUserCount {
			continue
		}
		kept = append(kept, entry)
	}
	if len(kept) == 0 {
		delete(m.pendingUserMsgs, key)
		m.mu.Unlock()
		return msgs
	}
	m.pendingUserMsgs[key] = kept
	pendingCopy := append([]pendingUserMessage(nil), kept...)
	m.mu.Unlock()

	var lastSeq int64
	if len(msgs) > 0 {
		lastSeq = msgs[len(msgs)-1].Seq
	}
	out := make([]protocol.ContentMessage, 0, len(msgs)+len(pendingCopy))
	out = append(out, msgs...)
	for i, entry := range pendingCopy {
		out = append(out, protocol.ContentMessage{
			Seq:           lastSeq + int64(i) + 1,
			Role:          "user",
			Markdown:      entry.markdown,
			Timestamp:     entry.timestamp,
			Origin:        "remote",
			HasCheckpoint: false,
			TurnID:        "",
			Pending:       true,
		})
	}
	return out
}
