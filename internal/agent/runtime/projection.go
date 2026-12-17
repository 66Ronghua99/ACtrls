package runtime

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// activeTurnState tracks the single-source-of-truth streaming projection for an in-flight turn.
type activeTurnState struct {
	turnID         string
	turnBaseSeq    int64
	segments       []protocol.LiveSegment
	segSeq         int
	totalBytes     int
	truncated      bool
	degraded       bool
	degradedReason string
}

// snapshot returns a deep copy of the active turn projection.
func (at *activeTurnState) snapshot() *ActiveTurnSnapshot {
	if at == nil {
		return nil
	}
	return &ActiveTurnSnapshot{
		TurnID:         at.turnID,
		TurnBaseSeq:    at.turnBaseSeq,
		Segments:       cloneLiveSegments(at.segments),
		Truncated:      at.truncated,
		Degraded:       at.degraded,
		DegradedReason: at.degradedReason,
	}
}

// appendDelta appends deltaMarkdown to the current streaming segment (or starts a new segment
// when none is streaming or segmentID changed). Once the 512 KiB budget is exceeded, it latches
// truncated=true after appending up to the last valid UTF-8 rune boundary within budget and
// drops all subsequent deltas for the rest of the turn.
func (at *activeTurnState) appendDelta(segmentID, deltaMarkdown string, nowUnix int64) bool {
	if at == nil || deltaMarkdown == "" || at.truncated {
		return false
	}

	var cur *protocol.LiveSegment
	if n := len(at.segments); n > 0 && at.segments[n-1].Status == "streaming" {
		if segmentID == "" || at.segments[n-1].SegmentID == segmentID {
			cur = &at.segments[n-1]
		} else {
			at.segments[n-1].Status = "sealed"
			at.segments[n-1].UpdatedAt = nowUnix
		}
	}
	if cur == nil {
		id := segmentID
		if id == "" {
			at.segSeq++
			id = fmt.Sprintf("seg-%d", at.segSeq)
		}
		at.segments = append(at.segments, protocol.LiveSegment{
			SegmentID: id,
			Status:    "streaming",
			UpdatedAt: nowUnix,
		})
		cur = &at.segments[len(at.segments)-1]
	}

	remaining := maxStreamingBytes - at.totalBytes
	if len(deltaMarkdown) <= remaining {
		cur.Markdown += deltaMarkdown
		at.totalBytes += len(deltaMarkdown)
		cur.UpdatedAt = nowUnix
		return true
	}

	// Exceeded maxStreamingBytes: append up to the last valid UTF-8 rune boundary within budget,
	// latch truncated=true, and drop all subsequent deltas for this turn.
	at.truncated = true
	cur.Truncated = true
	if remaining > 0 {
		prefix := truncateUTF8Prefix(deltaMarkdown, remaining)
		if prefix != "" {
			cur.Markdown += prefix
			at.totalBytes += len(prefix)
		}
	}
	cur.UpdatedAt = nowUnix
	return true
}

// sealActiveSegment transitions the active streaming segment (or matching segmentID) to "sealed".
func (at *activeTurnState) sealActiveSegment(segmentID string, nowUnix int64) bool {
	if at == nil || len(at.segments) == 0 {
		return false
	}
	if segmentID != "" {
		for i := len(at.segments) - 1; i >= 0; i-- {
			if at.segments[i].SegmentID == segmentID {
				if at.segments[i].Status == "streaming" {
					at.segments[i].Status = "sealed"
					at.segments[i].UpdatedAt = nowUnix
					return true
				}
				return false
			}
		}
	}
	last := &at.segments[len(at.segments)-1]
	if last.Status == "streaming" {
		last.Status = "sealed"
		last.UpdatedAt = nowUnix
		return true
	}
	return false
}

// sealAllSegments transitions every streaming segment in the active turn to "sealed".
func (at *activeTurnState) sealAllSegments(nowUnix int64) bool {
	if at == nil {
		return false
	}
	changed := false
	for i := range at.segments {
		if at.segments[i].Status == "streaming" {
			at.segments[i].Status = "sealed"
			at.segments[i].UpdatedAt = nowUnix
			changed = true
		}
	}
	return changed
}

// truncateUTF8Prefix returns the longest prefix of s whose byte length is <= maxBytes
// without splitting a multi-byte UTF-8 rune.
func truncateUTF8Prefix(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	n := 0
	for n < len(s) {
		_, size := utf8.DecodeRuneInString(s[n:])
		if n+size > maxBytes {
			break
		}
		n += size
	}
	return s[:n]
}

func cloneLiveSegments(segs []protocol.LiveSegment) []protocol.LiveSegment {
	if len(segs) == 0 {
		return nil
	}
	out := make([]protocol.LiveSegment, len(segs))
	copy(out, segs)
	return out
}

func joinLiveSegmentsMarkdown(segs []protocol.LiveSegment) string {
	if len(segs) == 0 {
		return ""
	}
	if len(segs) == 1 {
		return segs[0].Markdown
	}
	parts := make([]string, 0, len(segs))
	for _, seg := range segs {
		if seg.Markdown != "" {
			parts = append(parts, seg.Markdown)
		}
	}
	return strings.Join(parts, "\n\n")
}

func isAbnormalOutcomeState(state string) bool {
	switch state {
	case "error", "interrupted", "truncated":
		return true
	default:
		return false
	}
}
