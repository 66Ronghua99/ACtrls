package coworker

import (
	"fmt"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/promptinput"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	defaultEphemeralImageTTL   = 15 * time.Minute
	maxEphemeralImagePoolBytes = 32 << 20 // 32 MiB global in-memory cap across all active workrooms
)

type ephemeralImageEntry struct {
	roomID         string
	msgID          int64
	images         []runtime.ResolvedImage
	totalBytes     int
	pendingTargets map[string]struct{}
	createdAt      time.Time
}

// InboxFormatOptions provides delivery-time attachment availability context to FormatInboxBatch.
type InboxFormatOptions struct {
	UnavailableImageMsgIDs map[int64]bool
	UnavailableFiles       map[string]string // key: "<msgID>:<path>" -> reason
}

func (m *Manager) ephemeralTTL() time.Duration {
	if m.ephemeralImageTTL > 0 {
		return m.ephemeralImageTTL
	}
	return defaultEphemeralImageTTL
}

func (m *Manager) ephemeralMaxBytes() int {
	if m.ephemeralImageMaxBytes > 0 {
		return m.ephemeralImageMaxBytes
	}
	return maxEphemeralImagePoolBytes
}

func (m *Manager) nowTime() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *Manager) pruneExpiredImagesLocked(now time.Time) {
	ttl := m.ephemeralTTL()
	for msgID, entry := range m.ephemeralImages {
		if now.Sub(entry.createdAt) >= ttl {
			m.ephemeralImageTotalBytes -= entry.totalBytes
			if m.ephemeralImageTotalBytes < 0 {
				m.ephemeralImageTotalBytes = 0
			}
			delete(m.ephemeralImages, msgID)
		}
	}
}

// ephemeralImageReservation holds atomically reserved byte capacity in the
// ephemeral image pool between pre-persist validation and post-persist commit.
// Both release() and commit() are idempotent and safe under concurrent access.
type ephemeralImageReservation struct {
	m       *Manager
	bytes   int
	settled bool
}

func (m *Manager) reserveEphemeralImageCapacity(addBytes int) (*ephemeralImageReservation, *protocol.RPCError) {
	if addBytes <= 0 {
		return &ephemeralImageReservation{m: m, bytes: 0, settled: true}, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneExpiredImagesLocked(m.nowTime())
	if m.ephemeralImageTotalBytes+m.ephemeralImageReservedBytes+addBytes > m.ephemeralMaxBytes() {
		return nil, &protocol.RPCError{
			Code:    protocol.ErrBadRequest,
			Message: "in-memory image delivery pool is full; wait for pending deliveries to complete and retry",
		}
	}
	m.ephemeralImageReservedBytes += addBytes
	return &ephemeralImageReservation{
		m:     m,
		bytes: addBytes,
	}, nil
}

func (r *ephemeralImageReservation) release() {
	if r == nil || r.m == nil {
		return
	}
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	if r.settled {
		return
	}
	r.settled = true
	r.m.ephemeralImageReservedBytes -= r.bytes
	if r.m.ephemeralImageReservedBytes < 0 {
		r.m.ephemeralImageReservedBytes = 0
	}
}

func (r *ephemeralImageReservation) commit(roomID string, msgID int64, images []runtime.ResolvedImage, targets []string) {
	if r == nil || r.m == nil {
		return
	}
	var cloned []runtime.ResolvedImage
	var pending map[string]struct{}
	totalBytes := 0
	if len(images) > 0 && len(targets) > 0 {
		cloned = make([]runtime.ResolvedImage, len(images))
		for i, img := range images {
			cloned[i] = img
			totalBytes += img.SizeBytes
		}
		pending = make(map[string]struct{}, len(targets))
		for _, t := range targets {
			pending[t] = struct{}{}
		}
	}

	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	if r.settled {
		return
	}
	r.settled = true
	r.m.ephemeralImageReservedBytes -= r.bytes
	if r.m.ephemeralImageReservedBytes < 0 {
		r.m.ephemeralImageReservedBytes = 0
	}
	if len(cloned) == 0 || len(pending) == 0 {
		return
	}
	now := r.m.nowTime()
	r.m.pruneExpiredImagesLocked(now)
	if old, exists := r.m.ephemeralImages[msgID]; exists {
		r.m.ephemeralImageTotalBytes -= old.totalBytes
		if r.m.ephemeralImageTotalBytes < 0 {
			r.m.ephemeralImageTotalBytes = 0
		}
	}
	r.m.ephemeralImages[msgID] = &ephemeralImageEntry{
		roomID:         roomID,
		msgID:          msgID,
		images:         cloned,
		totalBytes:     totalBytes,
		pendingTargets: pending,
		createdAt:      now,
	}
	r.m.ephemeralImageTotalBytes += totalBytes
}

func (m *Manager) releaseEphemeralImagesForTarget(msgs []protocol.WorkroomMessage, coworkerID string) {
	if len(msgs) == 0 || strings.TrimSpace(coworkerID) == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, msg := range msgs {
		entry, ok := m.ephemeralImages[msg.ID]
		if !ok {
			continue
		}
		delete(entry.pendingTargets, coworkerID)
		if len(entry.pendingTargets) == 0 {
			m.ephemeralImageTotalBytes -= entry.totalBytes
			if m.ephemeralImageTotalBytes < 0 {
				m.ephemeralImageTotalBytes = 0
			}
			delete(m.ephemeralImages, msg.ID)
		}
	}
}

func (m *Manager) releaseEphemeralImagesForMember(roomID, coworkerID string) {
	if strings.TrimSpace(roomID) == "" || strings.TrimSpace(coworkerID) == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for msgID, entry := range m.ephemeralImages {
		if entry.roomID != roomID {
			continue
		}
		delete(entry.pendingTargets, coworkerID)
		if len(entry.pendingTargets) == 0 {
			m.ephemeralImageTotalBytes -= entry.totalBytes
			if m.ephemeralImageTotalBytes < 0 {
				m.ephemeralImageTotalBytes = 0
			}
			delete(m.ephemeralImages, msgID)
		}
	}
}

func (m *Manager) clearEphemeralImagesForRoom(roomID string) {
	if strings.TrimSpace(roomID) == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for msgID, entry := range m.ephemeralImages {
		if entry.roomID != roomID {
			continue
		}
		m.ephemeralImageTotalBytes -= entry.totalBytes
		if m.ephemeralImageTotalBytes < 0 {
			m.ephemeralImageTotalBytes = 0
		}
		delete(m.ephemeralImages, msgID)
	}
}

func (m *Manager) clearAllEphemeralImages() {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.ephemeralImages)
	m.ephemeralImageTotalBytes = 0
}

// collectBatchAttachments selects the largest message-boundary prefix of unread that fits
// within promptinput.MaxPromptImages / MaxTotalImageBytes / MaxPromptFiles (always at least 1 message),
// fetches in-memory images without deleting pendingTargets yet, and resolves project_file contents fresh from disk.
func (m *Manager) collectBatchAttachments(
	room protocol.WorkroomSummary,
	unread []protocol.WorkroomMessage,
	coworkerID string,
) (
	batchUnread []protocol.WorkroomMessage,
	batchImages []runtime.ResolvedImage,
	batchFiles []runtime.ResolvedFile,
	formatOpts InboxFormatOptions,
) {
	if len(unread) == 0 {
		return nil, nil, nil, InboxFormatOptions{}
	}
	formatOpts.UnavailableImageMsgIDs = make(map[int64]bool)
	formatOpts.UnavailableFiles = make(map[string]string)

	m.mu.Lock()
	m.pruneExpiredImagesLocked(m.nowTime())

	totalImgBytes := 0
	totalFileCount := 0
	cutIdx := len(unread)

	for i, msg := range unread {
		msgFileCount := 0
		msgHasImageMeta := false
		for _, att := range msg.Attachments {
			switch strings.ToLower(strings.TrimSpace(att.Type)) {
			case "image":
				msgHasImageMeta = true
			case "project_file":
				msgFileCount++
			}
		}

		var entryImgs []runtime.ResolvedImage
		entryBytes := 0
		if msgHasImageMeta {
			if entry, ok := m.ephemeralImages[msg.ID]; ok {
				if _, stillPending := entry.pendingTargets[coworkerID]; stillPending {
					entryImgs = entry.images
					entryBytes = entry.totalBytes
				} else {
					formatOpts.UnavailableImageMsgIDs[msg.ID] = true
				}
			} else {
				formatOpts.UnavailableImageMsgIDs[msg.ID] = true
			}
		}

		// Enforce per-turn image/file caps at message boundaries (always include at least unread[0]).
		if i > 0 {
			if len(batchImages)+len(entryImgs) > promptinput.MaxPromptImages ||
				totalImgBytes+entryBytes > promptinput.MaxTotalImageBytes ||
				totalFileCount+msgFileCount > promptinput.MaxPromptFiles {
				cutIdx = i
				break
			}
		}

		if len(entryImgs) > 0 {
			batchImages = append(batchImages, entryImgs...)
			totalImgBytes += entryBytes
		}
		totalFileCount += msgFileCount
	}
	m.mu.Unlock()

	batchUnread = unread[:cutIdx]

	// Resolve project_file attachments fresh from disk right before delivery so members
	// always see up-to-date contents and files are never cached in memory.
	primaryDir := primaryWorkspaceDir(room)
	remainingEmbed := promptinput.MaxTotalFileEmbedBytes
	for _, msg := range batchUnread {
		for _, att := range msg.Attachments {
			if strings.ToLower(strings.TrimSpace(att.Type)) != "project_file" {
				continue
			}
			key := unavailableFileKey(msg.ID, att.Path)
			if primaryDir == "" {
				formatOpts.UnavailableFiles[key] = "no mounted workspace"
				continue
			}
			if m.files == nil {
				formatOpts.UnavailableFiles[key] = "file resolver unavailable"
				continue
			}
			budget := promptinput.MaxSingleFileEmbedBytes
			if remainingEmbed < budget {
				budget = remainingEmbed
			}
			cf, rpcErr := m.files.ResolveContextFile(primaryDir, att.Path, att.StartLine, att.EndLine, budget)
			if rpcErr != nil {
				formatOpts.UnavailableFiles[key] = rpcErr.Message
				continue
			}
			if cf.Mode == "embedded" {
				remainingEmbed -= len(cf.Content)
				if remainingEmbed < 0 {
					remainingEmbed = 0
				}
			}
			batchFiles = append(batchFiles, runtime.ResolvedFile{
				RelPath:   cf.RelPath,
				AbsPath:   cf.AbsPath,
				URI:       cf.URI,
				MIMEType:  cf.MIMEType,
				StartLine: cf.StartLine,
				EndLine:   cf.EndLine,
				Mode:      cf.Mode,
				Content:   cf.Content,
				SizeBytes: cf.SizeBytes,
			})
		}
	}

	return batchUnread, batchImages, batchFiles, formatOpts
}

func unavailableFileKey(msgID int64, relPath string) string {
	return fmt.Sprintf("%d:%s", msgID, strings.TrimSpace(relPath))
}

func (m *Manager) effectiveMemberCLI(room protocol.WorkroomSummary, coworkerID string) string {
	for _, member := range room.Members {
		if member.CoworkerID != coworkerID {
			continue
		}
		if member.SessionID != "" && strings.TrimSpace(member.SessionAgentType) != "" {
			return strings.TrimSpace(member.SessionAgentType)
		}
		if m.roster != nil {
			if detail, err := m.roster.Get(member.ScopeRoot, member.CoworkerID); err == nil {
				if cli := strings.TrimSpace(detail.Summary.Runtime.CLI); cli != "" {
					return cli
				}
			}
		}
		break
	}
	return "codex"
}

// validateAndPrepareMessageAttachments performs synchronous pre-persist validation for
// Workroom messages carrying attachments:
//   - Rejects unknown attachment types
//   - Layer 1 fast-rejects image attachments if any target member's effective CLI has cached Image==false
//   - Validates images via promptinput.ResolveImages (count/size/MIME/base64/magic bytes)
//   - Checks global in-memory ephemeral image pool capacity
//   - Validates project_file references against the primary workspace via promptinput.ResolveProjectFiles
//   - Returns stripped metadata attachments (zero data_base64, populated size_bytes) and in-memory resolved images.
func (m *Manager) validateAndPrepareMessageAttachments(
	room protocol.WorkroomSummary,
	targets []string,
	raw []protocol.PromptAttachment,
) (stored []protocol.PromptAttachment, resolvedImgs []runtime.ResolvedImage, reservation *ephemeralImageReservation, err error) {
	if len(raw) == 0 {
		return nil, nil, nil, nil
	}

	var imageAtts []protocol.PromptAttachment
	var fileAtts []protocol.PromptAttachment
	for _, att := range raw {
		switch strings.ToLower(strings.TrimSpace(att.Type)) {
		case "image":
			imageAtts = append(imageAtts, att)
		case "project_file":
			fileAtts = append(fileAtts, att)
		default:
			return nil, nil, nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("unsupported attachment type %q", att.Type),
			}
		}
	}

	var imageTotalBytes int
	if len(imageAtts) > 0 {
		// Layer 1 fast-reject: if any target's CLI has cached capability Image==false, fail before persistence.
		if m.rt != nil {
			for _, targetID := range targets {
				cli := m.effectiveMemberCLI(room, targetID)
				if supported, known := m.rt.CachedImageSupport(cli); known && !supported {
					return nil, nil, nil, &protocol.RPCError{
						Code:    protocol.ErrBadRequest,
						Message: fmt.Sprintf("coworker @%s (%s) does not support image attachments", targetID, cli),
					}
				}
			}
		}

		imgs, rpcErr := promptinput.ResolveImages(imageAtts)
		if rpcErr != nil {
			return nil, nil, nil, rpcErr
		}
		for _, img := range imgs {
			imageTotalBytes += img.SizeBytes
		}
		resolvedImgs = imgs
	}

	var resolvedFiles []runtime.ResolvedFile
	if len(fileAtts) > 0 {
		primaryDir := primaryWorkspaceDir(room)
		rFiles, rpcErr := promptinput.ResolveProjectFiles(m.files, primaryDir, fileAtts)
		if rpcErr != nil {
			return nil, nil, nil, rpcErr
		}
		resolvedFiles = rFiles
	}

	// Atomically reserve pool capacity only after all image and project_file validations pass
	// so failed validations never touch the pool and concurrent writers cannot bypass the cap.
	if len(resolvedImgs) > 0 && len(targets) > 0 {
		res, capErr := m.reserveEphemeralImageCapacity(imageTotalBytes)
		if capErr != nil {
			return nil, nil, nil, capErr
		}
		reservation = res
	}

	// Preserve original order while stripping data_base64 and recording validated metadata.
	stored = make([]protocol.PromptAttachment, 0, len(raw))
	imgIdx := 0
	fileIdx := 0
	for _, att := range raw {
		switch strings.ToLower(strings.TrimSpace(att.Type)) {
		case "image":
			img := resolvedImgs[imgIdx]
			imgIdx++
			stored = append(stored, protocol.PromptAttachment{
				Type:      "image",
				MIMEType:  img.MIMEType,
				Name:      img.Name,
				SizeBytes: img.SizeBytes,
			})
		case "project_file":
			rf := resolvedFiles[fileIdx]
			fileIdx++
			stored = append(stored, protocol.PromptAttachment{
				Type:      "project_file",
				Path:      rf.RelPath,
				StartLine: rf.StartLine,
				EndLine:   rf.EndLine,
			})
		}
	}
	return stored, resolvedImgs, reservation, nil
}

func isUnsupportedImageError(rpcErr *protocol.RPCError) bool {
	if rpcErr == nil {
		return false
	}
	msg := strings.ToLower(rpcErr.Message)
	return strings.Contains(msg, "does not support image") ||
		strings.Contains(msg, "image attachments are not supported")
}
