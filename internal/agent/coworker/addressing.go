package coworker

import (
	"fmt"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func (m *Manager) unreadAddressedMessages(room protocol.WorkroomSummary, coworkerID string, limit int) ([]protocol.WorkroomMessage, error) {
	if limit <= 0 {
		limit = MaxMessagePageLimit
	}
	member, err := m.store.GetWorkroomMember(room.ID, coworkerID)
	if err != nil {
		return nil, err
	}
	cursor := member.LastReadMsgID
	out := make([]protocol.WorkroomMessage, 0, minInt(limit, MaxMessagePageLimit))
	for {
		batch, err := m.store.MessagesAfterID(room.ID, cursor, MaxMessagePageLimit)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		for _, msg := range batch {
			cursor = msg.ID
			if isMessageAddressedTo(room, msg, coworkerID) {
				out = append(out, msg)
				if len(out) >= limit {
					return out, nil
				}
			}
		}
		if len(batch) < MaxMessagePageLimit {
			break
		}
	}
	return out, nil
}

// isCoworkerTriggeredBatch returns true only when at least one message in the batch
// came from a coworker and none came from the Owner (Owner and system messages must
// not charge the autonomous turn fuse).
func isCoworkerTriggeredBatch(msgs []protocol.WorkroomMessage) bool {
	hasCoworker := false
	for _, msg := range msgs {
		switch msg.SenderType {
		case SenderTypeOwner:
			return false
		case SenderTypeCoworker:
			hasCoworker = true
		}
	}
	return hasCoworker
}

// --- Addressing & Recipient Helpers ---

func normalizeAndValidateRecipients(room protocol.WorkroomSummary, senderType, senderID string, raw []string) ([]string, error) {
	memberSet := make(map[string]struct{}, len(room.Members))
	for _, m := range room.Members {
		memberSet[m.CoworkerID] = struct{}{}
	}

	if len(raw) == 0 {
		if senderType == SenderTypeOwner {
			// Room Lead proxy routing for unaddressed Owner messages.
			if room.LeadCoworkerID != "" {
				return []string{room.LeadCoworkerID}, nil
			}
			if len(room.Members) == 1 {
				return []string{room.Members[0].CoworkerID}, nil
			}
			return []string{"@all"}, nil
		}
		return []string{}, nil
	}

	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		var norm string
		switch lower {
		case "@all", "all":
			norm = "@all"
		case "@owner", "owner":
			norm = "@owner"
		case "@lead", "lead":
			if room.LeadCoworkerID == "" {
				return nil, fmt.Errorf("%w: workroom %q has no Room Lead assigned", ErrInvalidInput, room.ID)
			}
			norm = room.LeadCoworkerID
		default:
			id := strings.TrimPrefix(trimmed, "@")
			if err := ValidateCoworkerID(id); err != nil {
				return nil, fmt.Errorf("%w: invalid recipient %q", ErrInvalidInput, r)
			}
			if _, ok := memberSet[id]; !ok {
				return nil, fmt.Errorf("%w: recipient %q is not a member of workroom %q", ErrInvalidInput, id, room.ID)
			}
			norm = id
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	if len(out) == 0 && senderType == SenderTypeCoworker {
		return nil, fmt.Errorf("%w: at least one valid recipient is required", ErrInvalidInput)
	}
	return out, nil
}

func containsOwnerRecipient(recipients []string) bool {
	for _, r := range recipients {
		if r == "@owner" || r == "owner" {
			return true
		}
	}
	return false
}

func isMessageAddressedTo(room protocol.WorkroomSummary, msg protocol.WorkroomMessage, coworkerID string) bool {
	if msg.Kind == MessageKindContextRefresh {
		return false
	}
	if msg.SenderType == SenderTypeCoworker && msg.SenderID == coworkerID {
		return false
	}
	if len(msg.Recipients) == 0 {
		if msg.SenderType == SenderTypeOwner {
			if room.LeadCoworkerID != "" {
				return coworkerID == room.LeadCoworkerID
			}
			return true
		}
		return false
	}
	for _, r := range msg.Recipients {
		if r == "@all" || r == "all" {
			return true
		}
		if strings.TrimPrefix(r, "@") == coworkerID {
			return true
		}
	}
	return false
}

func resolveDeliveryTargets(room protocol.WorkroomSummary, msg protocol.WorkroomMessage) []string {
	targets := make([]string, 0, len(room.Members))
	for _, mem := range room.Members {
		if isMessageAddressedTo(room, msg, mem.CoworkerID) {
			targets = append(targets, mem.CoworkerID)
		}
	}
	return targets
}
