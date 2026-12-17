package broker

import (
	"bytes"
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultCriticalMaxBytes = 4 * 1024 * 1024
	defaultPendingMaxBytes  = 2 * 1024 * 1024
)

type jsonRPCHeader struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
}

type jsonRPCParamsPeek struct {
	Params json.RawMessage `json:"params"`
}

type pendingReqEntry struct {
	key   string
	seq   uint64
	bytes int
	req   PendingServerRequest
}

// tieredBuffer maintains a strictly bounded streaming ring buffer alongside
// dedicated retention queues for critical JSON-RPC responses/lifecycle events
// and unanswered server-initiated requests.
type tieredBuffer struct {
	mu sync.Mutex

	ringMaxBytes       int
	ringMaxFrames      int
	maxSingleRingBytes int
	criticalMaxFrames  int
	criticalMaxBytes   int
	pendingMaxReqs     int
	pendingMaxBytes    int

	nextSeq       uint64
	ring          []BufferedFrame
	ringBytes     int
	critical      []BufferedFrame
	criticalBytes int
	criticalSeqs  map[uint64]struct{}
	pendingOrder  []string
	pendingByKey  map[string]*pendingReqEntry
	pendingBytes  int
	pendingSeqs   map[uint64]struct{}
	droppedFrames uint64

	nextRPCIDFloor int64
}

func newTieredBuffer(ringMaxBytes, ringMaxFrames, maxSingleRingBytes, criticalMaxFrames, pendingMaxReqs int) *tieredBuffer {
	if ringMaxBytes <= 0 {
		ringMaxBytes = DefaultRingMaxBytes
	}
	if ringMaxFrames <= 0 {
		ringMaxFrames = DefaultRingMaxFrames
	}
	if maxSingleRingBytes <= 0 {
		maxSingleRingBytes = DefaultMaxSingleRingBytes
	}
	if criticalMaxFrames <= 0 {
		criticalMaxFrames = DefaultCriticalMaxFrames
	}
	if pendingMaxReqs <= 0 {
		pendingMaxReqs = DefaultPendingMaxReqs
	}
	return &tieredBuffer{
		ringMaxBytes:       ringMaxBytes,
		ringMaxFrames:      ringMaxFrames,
		maxSingleRingBytes: maxSingleRingBytes,
		criticalMaxFrames:  criticalMaxFrames,
		criticalMaxBytes:   defaultCriticalMaxBytes,
		pendingMaxReqs:     pendingMaxReqs,
		pendingMaxBytes:    defaultPendingMaxBytes,
		criticalSeqs:       make(map[uint64]struct{}),
		pendingByKey:       make(map[string]*pendingReqEntry),
		pendingSeqs:        make(map[uint64]struct{}),
	}
}

func hasNonNullID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func canonicalJSONID(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	// JSON string: unmarshal + marshal normalizes escape sequences.
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			if norm, err := json.Marshal(s); err == nil {
				return string(norm)
			}
		}
	}
	// JSON integer: normalize formatting.
	if n, ok := parseInt64JSON(trimmed); ok {
		return strconv.FormatInt(n, 10)
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, trimmed); err == nil {
		return compacted.String()
	}
	return string(trimmed)
}

func parseInt64JSON(raw json.RawMessage) (int64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] == '"' {
		return 0, false
	}
	n, err := strconv.ParseInt(string(trimmed), 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func isTurnLifecycleMethod(method string) bool {
	switch method {
	case "turn/started", "turn/completed", "turn/failed", "thread/status/changed":
		return true
	default:
		return false
	}
}

// AppendStdout classifies and stores a single JSON-RPC stdout line from a child CLI.
func (b *tieredBuffer) AppendStdout(line []byte) BufferedFrame {
	trimmed := bytes.TrimSpace(line)
	lineCopy := make(json.RawMessage, len(trimmed))
	copy(lineCopy, trimmed)

	var hdr jsonRPCHeader
	_ = json.Unmarshal(lineCopy, &hdr)

	hasID := hasNonNullID(hdr.ID)
	method := strings.TrimSpace(hdr.Method)

	isResponse := hasID && method == ""
	isTurnLifecycle := !hasID && isTurnLifecycleMethod(method)
	isServerReq := hasID && method != ""
	isCritical := isResponse || isTurnLifecycle

	var paramsCopy json.RawMessage
	if isServerReq {
		var p jsonRPCParamsPeek
		if err := json.Unmarshal(lineCopy, &p); err == nil && len(p.Params) > 0 {
			paramsCopy = cloneRaw(p.Params)
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.nextSeq++
	seq := b.nextSeq
	frame := BufferedFrame{
		Seq:      seq,
		Line:     lineCopy,
		Critical: isCritical,
	}

	inRing := false
	if len(lineCopy) <= b.maxSingleRingBytes {
		b.ring = append(b.ring, frame)
		b.ringBytes += len(lineCopy)
		inRing = true
	}

	inCritical := false
	if isCritical && len(lineCopy) <= b.criticalMaxBytes {
		b.critical = append(b.critical, frame)
		b.criticalBytes += len(lineCopy)
		b.criticalSeqs[seq] = struct{}{}
		inCritical = true
		for len(b.critical) > 0 && (len(b.critical) > b.criticalMaxFrames || b.criticalBytes > b.criticalMaxBytes) {
			evicted := b.critical[0]
			b.critical[0] = BufferedFrame{}
			b.critical = b.critical[1:]
			b.criticalBytes -= len(evicted.Line)
			if b.criticalBytes < 0 {
				b.criticalBytes = 0
			}
			delete(b.criticalSeqs, evicted.Seq)
			if !b.hasSeqInRingLocked(evicted.Seq) {
				b.droppedFrames++
			}
		}
	}

	inPending := false
	if isServerReq {
		key := canonicalJSONID(hdr.ID)
		entryBytes := len(lineCopy) + len(paramsCopy)
		if key != "" && entryBytes <= b.pendingMaxBytes {
			inPending = true
			if existing, exists := b.pendingByKey[key]; exists {
				delete(b.pendingSeqs, existing.seq)
				b.pendingBytes -= existing.bytes
				existing.seq = seq
				existing.bytes = entryBytes
				existing.req = PendingServerRequest{
					RawID:      cloneRaw(bytes.TrimSpace(hdr.ID)),
					Method:     method,
					Params:     paramsCopy,
					RawLine:    cloneRaw(lineCopy),
					ReceivedAt: time.Now().Unix(),
				}
				b.pendingBytes += entryBytes
				b.pendingSeqs[seq] = struct{}{}
			} else {
				entry := &pendingReqEntry{
					key:   key,
					seq:   seq,
					bytes: entryBytes,
					req: PendingServerRequest{
						RawID:      cloneRaw(bytes.TrimSpace(hdr.ID)),
						Method:     method,
						Params:     paramsCopy,
						RawLine:    cloneRaw(lineCopy),
						ReceivedAt: time.Now().Unix(),
					},
				}
				b.pendingOrder = append(b.pendingOrder, key)
				b.pendingByKey[key] = entry
				b.pendingBytes += entryBytes
				b.pendingSeqs[seq] = struct{}{}
			}
			for len(b.pendingOrder) > 0 && (len(b.pendingOrder) > b.pendingMaxReqs || b.pendingBytes > b.pendingMaxBytes) {
				oldKey := b.pendingOrder[0]
				b.pendingOrder[0] = ""
				b.pendingOrder = b.pendingOrder[1:]
				if old, ok := b.pendingByKey[oldKey]; ok {
					delete(b.pendingByKey, oldKey)
					delete(b.pendingSeqs, old.seq)
					b.pendingBytes -= old.bytes
					if b.pendingBytes < 0 {
						b.pendingBytes = 0
					}
					if !b.hasSeqInRingLocked(old.seq) {
						b.droppedFrames++
					}
				}
			}
		}
	}

	if !inRing && !inCritical && !inPending {
		b.droppedFrames++
	}

	// Enforce ring caps after critical/pending registration so preserved frames
	// evicted from the streaming ring are not miscounted as dropped.
	b.evictRingLocked()

	return BufferedFrame{
		Seq:      frame.Seq,
		Line:     cloneRaw(frame.Line),
		Critical: frame.Critical,
	}
}

func (b *tieredBuffer) hasSeqInRingLocked(seq uint64) bool {
	if len(b.ring) == 0 || seq < b.ring[0].Seq || seq > b.ring[len(b.ring)-1].Seq {
		return false
	}
	idx := sort.Search(len(b.ring), func(i int) bool {
		return b.ring[i].Seq >= seq
	})
	return idx < len(b.ring) && b.ring[idx].Seq == seq
}

func (b *tieredBuffer) evictRingLocked() {
	for len(b.ring) > 0 && (b.ringBytes > b.ringMaxBytes || len(b.ring) > b.ringMaxFrames) {
		evicted := b.ring[0]
		b.ring[0] = BufferedFrame{}
		b.ring = b.ring[1:]
		b.ringBytes -= len(evicted.Line)
		if b.ringBytes < 0 {
			b.ringBytes = 0
		}
		_, inCritical := b.criticalSeqs[evicted.Seq]
		_, inPending := b.pendingSeqs[evicted.Seq]
		if !inCritical && !inPending {
			b.droppedFrames++
		}
	}
	if len(b.ring) == 0 {
		b.ring = nil
		b.ringBytes = 0
	}
}

// NoteClientStdin inspects a client-written JSON-RPC line to track the monotonic
// numeric RPC ID floor and clear answered server-initiated requests.
func (b *tieredBuffer) NoteClientStdin(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return
	}
	var hdr jsonRPCHeader
	if err := json.Unmarshal(trimmed, &hdr); err != nil {
		return
	}
	if !hasNonNullID(hdr.ID) {
		return
	}
	method := strings.TrimSpace(hdr.Method)

	b.mu.Lock()
	defer b.mu.Unlock()

	if method != "" {
		// Client-initiated request: bump nextRPCIDFloor above any numeric ID.
		if n, ok := parseInt64JSON(hdr.ID); ok && n >= 0 {
			nextFloor := int64(math.MaxInt64)
			if n < math.MaxInt64 {
				nextFloor = n + 1
			}
			if nextFloor > b.nextRPCIDFloor {
				b.nextRPCIDFloor = nextFloor
			}
		}
		return
	}

	// Client response to a server-initiated request: remove matching pending entry.
	key := canonicalJSONID(hdr.ID)
	if key == "" {
		return
	}
	entry, ok := b.pendingByKey[key]
	if !ok {
		return
	}
	delete(b.pendingByKey, key)
	delete(b.pendingSeqs, entry.seq)
	b.pendingBytes -= entry.bytes
	if b.pendingBytes < 0 {
		b.pendingBytes = 0
	}
	for i, k := range b.pendingOrder {
		if k == key {
			copy(b.pendingOrder[i:], b.pendingOrder[i+1:])
			b.pendingOrder[len(b.pendingOrder)-1] = ""
			b.pendingOrder = b.pendingOrder[:len(b.pendingOrder)-1]
			break
		}
	}
}

// Ack evicts acknowledged frames (Seq <= seq) from both the streaming ring
// and the critical queue without removing unanswered server requests.
func (b *tieredBuffer) Ack(seq uint64) {
	if seq == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	if len(b.ring) > 0 {
		keepIdx := 0
		for keepIdx < len(b.ring) && b.ring[keepIdx].Seq <= seq {
			b.ringBytes -= len(b.ring[keepIdx].Line)
			b.ring[keepIdx] = BufferedFrame{}
			keepIdx++
		}
		if keepIdx > 0 {
			b.ring = b.ring[keepIdx:]
			if len(b.ring) == 0 {
				b.ring = nil
				b.ringBytes = 0
			} else if b.ringBytes < 0 {
				b.ringBytes = 0
			}
		}
	}

	if len(b.critical) > 0 {
		keepIdx := 0
		for keepIdx < len(b.critical) && b.critical[keepIdx].Seq <= seq {
			b.criticalBytes -= len(b.critical[keepIdx].Line)
			delete(b.criticalSeqs, b.critical[keepIdx].Seq)
			b.critical[keepIdx] = BufferedFrame{}
			keepIdx++
		}
		if keepIdx > 0 {
			b.critical = b.critical[keepIdx:]
			if len(b.critical) == 0 {
				b.critical = nil
				b.criticalBytes = 0
			} else if b.criticalBytes < 0 {
				b.criticalBytes = 0
			}
		}
	}
}

// ReplaySince returns the merge-deduplicated sequence of buffered ring and critical
// frames with Seq > afterSeq sorted ascending, along with all unanswered server
// requests and the cumulative dropped-frame counter.
func (b *tieredBuffer) ReplaySince(afterSeq uint64) ReplayResult {
	b.mu.Lock()
	defer b.mu.Unlock()

	bySeq := make(map[uint64]BufferedFrame, len(b.ring)+len(b.critical))
	for _, f := range b.ring {
		if f.Seq > afterSeq {
			bySeq[f.Seq] = BufferedFrame{
				Seq:      f.Seq,
				Line:     cloneRaw(f.Line),
				Critical: f.Critical,
			}
		}
	}
	for _, f := range b.critical {
		if f.Seq > afterSeq {
			bySeq[f.Seq] = BufferedFrame{
				Seq:      f.Seq,
				Line:     cloneRaw(f.Line),
				Critical: true,
			}
		}
	}

	frames := make([]BufferedFrame, 0, len(bySeq))
	for _, f := range bySeq {
		frames = append(frames, f)
	}
	sort.Slice(frames, func(i, j int) bool {
		return frames[i].Seq < frames[j].Seq
	})

	var startSeq uint64
	if len(b.ring) > 0 {
		startSeq = b.ring[0].Seq
	}
	if len(b.critical) > 0 && (startSeq == 0 || b.critical[0].Seq < startSeq) {
		startSeq = b.critical[0].Seq
	}

	return ReplayResult{
		Frames:                frames,
		PendingServerRequests: b.copyPendingLocked(),
		DroppedFrames:         b.droppedFrames,
		BufferStartSeq:        startSeq,
		BufferEndSeq:          b.nextSeq,
	}
}

type bufferStats struct {
	startSeq       uint64
	endSeq         uint64
	droppedFrames  uint64
	bufferedBytes  int
	bufferedFrames int
	nextRPCIDFloor int64
	pending        []PendingServerRequest
}

func (b *tieredBuffer) stats() bufferStats {
	b.mu.Lock()
	defer b.mu.Unlock()

	var startSeq uint64
	if len(b.ring) > 0 {
		startSeq = b.ring[0].Seq
	}
	if len(b.critical) > 0 && (startSeq == 0 || b.critical[0].Seq < startSeq) {
		startSeq = b.critical[0].Seq
	}

	bufferedFrames := len(b.critical)
	for _, f := range b.ring {
		if _, dup := b.criticalSeqs[f.Seq]; !dup {
			bufferedFrames++
		}
	}

	return bufferStats{
		startSeq:       startSeq,
		endSeq:         b.nextSeq,
		droppedFrames:  b.droppedFrames,
		bufferedBytes:  b.ringBytes,
		bufferedFrames: bufferedFrames,
		nextRPCIDFloor: b.nextRPCIDFloor,
		pending:        b.copyPendingLocked(),
	}
}

func (b *tieredBuffer) copyPendingLocked() []PendingServerRequest {
	if len(b.pendingOrder) == 0 {
		return nil
	}
	out := make([]PendingServerRequest, 0, len(b.pendingOrder))
	for _, k := range b.pendingOrder {
		entry, ok := b.pendingByKey[k]
		if !ok {
			continue
		}
		out = append(out, PendingServerRequest{
			RawID:      cloneRaw(entry.req.RawID),
			Method:     entry.req.Method,
			Params:     cloneRaw(entry.req.Params),
			RawLine:    cloneRaw(entry.req.RawLine),
			ReceivedAt: entry.req.ReceivedAt,
		})
	}
	return out
}
