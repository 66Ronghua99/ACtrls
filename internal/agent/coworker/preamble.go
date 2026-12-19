package coworker

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	// MaxInlineMemoryBytes caps inline MEMORY.md injection in the bootstrap preamble at 8 KiB.
	MaxInlineMemoryBytes = 8 * 1024
)

// BootstrapPreambleInput supplies all context needed to construct a one-time
// Room Bootstrap Preamble for a Coworker's persistent native CLI session.
type BootstrapPreambleInput struct {
	Room             protocol.WorkroomSummary
	Member           protocol.WorkroomMember
	Blueprint        protocol.CoworkerDetail
	MemoryPath       string
	ScratchDir       string
	HandoffSummary   string
	CoworkerSockPath string
	TokenFilePath    string
	HydraBin         string
	EffectiveCLI     string
}

// BuildBootstrapPreamble builds the one-time Room Bootstrap Preamble sent when
// a Coworker starts a fresh persistent CLI session in a Workroom.
func BuildBootstrapPreamble(in BootstrapPreambleInput) string {
	var b strings.Builder

	isLead := in.Room.LeadCoworkerID != "" && in.Room.LeadCoworkerID == in.Member.CoworkerID
	isSolo := len(in.Room.Members) <= 1

	displayName := strings.TrimSpace(in.Member.DisplayName)
	if displayName == "" {
		displayName = strings.TrimSpace(in.Blueprint.Summary.Name)
	}
	if displayName == "" {
		displayName = in.Member.CoworkerID
	}

	b.WriteString("# Hydra Workroom Session Bootstrap\n\n")
	fmt.Fprintf(&b, "- **You are**: %s (`@%s`)", displayName, in.Member.CoworkerID)
	if title := strings.TrimSpace(in.Member.Title); title != "" {
		fmt.Fprintf(&b, " — %s", title)
	} else if title := strings.TrimSpace(in.Blueprint.Summary.Title); title != "" {
		fmt.Fprintf(&b, " — %s", title)
	}
	if isLead {
		b.WriteString(" [★ Lead]")
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "- **Workroom**: %s (`%s`)\n", in.Room.Title, in.Room.ID)
	if goal := strings.TrimSpace(in.Room.Goal); goal != "" {
		fmt.Fprintf(&b, "- **Workroom Goal**: %s\n", goal)
	}

	if soul := strings.TrimSpace(in.Blueprint.SoulMD); soul != "" {
		b.WriteString("\n## Role & Instructions (SOUL.md)\n\n")
		b.WriteString(soul)
		b.WriteString("\n")
	}

	b.WriteString("\n## Persistent Memory (MEMORY.md)\n\n")
	mem := in.Blueprint.MemoryMD
	if strings.TrimSpace(mem) == "" {
		b.WriteString("_No persistent memory recorded yet._\n")
		if strings.TrimSpace(in.MemoryPath) != "" {
			fmt.Fprintf(&b, "Memory file path: `%s`\n", in.MemoryPath)
		}
	} else if len(mem) > MaxInlineMemoryBytes {
		truncated := truncateUTF8Bytes(mem, MaxInlineMemoryBytes)
		b.WriteString(truncated)
		if !strings.HasSuffix(truncated, "\n") {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "\n[MEMORY.md truncated inline at %d bytes (8 KiB). Read full file at `%s` if needed.]\n", MaxInlineMemoryBytes, in.MemoryPath)
	} else {
		b.WriteString(mem)
		if !strings.HasSuffix(mem, "\n") {
			b.WriteString("\n")
		}
		if strings.TrimSpace(in.MemoryPath) != "" {
			fmt.Fprintf(&b, "\nMemory file path: `%s`\n", in.MemoryPath)
		}
	}

	b.WriteString("\n## Workroom Roster\n\n")
	for _, m := range in.Room.Members {
		marker := ""
		if m.CoworkerID == in.Room.LeadCoworkerID {
			marker = " ★ Lead"
		}
		selfTag := ""
		if m.CoworkerID == in.Member.CoworkerID {
			selfTag = " (you)"
		}
		accessSummary := formatMemberAccessSummary(in.Room.Workspaces, m)
		fmt.Fprintf(&b, "- `@%s` — %s", m.CoworkerID, m.DisplayName)
		if strings.TrimSpace(m.Title) != "" {
			fmt.Fprintf(&b, " (%s)", strings.TrimSpace(m.Title))
		}
		fmt.Fprintf(&b, "%s%s — access: %s\n", marker, selfTag, accessSummary)
	}

	b.WriteString("\n## Mounted Workspaces\n\n")
	if len(in.Room.Workspaces) == 0 {
		if strings.TrimSpace(in.ScratchDir) != "" {
			fmt.Fprintf(&b, "- Scratch workspace (no repository mounts): `%s` (rw)\n", in.ScratchDir)
		} else {
			b.WriteString("- No workspaces mounted.\n")
		}
	} else {
		for _, ws := range in.Room.Workspaces {
			effPath := effectiveMountPath(ws)
			effAccess := effectiveMemberMountAccess(ws, in.Member)
			primaryTag := ""
			if ws.IsPrimary {
				primaryTag = " [primary]"
			}
			label := strings.TrimSpace(ws.Label)
			if label == "" {
				label = ws.ID
			}
			fmt.Fprintf(&b, "- `%s` (%s)%s: `%s` (room: %s, your access: %s)\n", ws.ID, label, primaryTag, effPath, ws.Access, effAccess)
		}
		if len(in.Room.Workspaces) > 1 && isSingleCWDCLI(in.EffectiveCLI) {
			fmt.Fprintf(&b, "\n> Note (%s): this runtime operates with a single `cwd` set to the primary mount above. Reference any secondary mounted workspace directly by its absolute path listed above.\n", in.EffectiveCLI)
		}
	}

	if handoff := strings.TrimSpace(in.HandoffSummary); handoff != "" {
		b.WriteString("\n## [Context Refresh Handoff]\n\n")
		b.WriteString(handoff)
		b.WriteString("\n")
	}

	cliPrefix := coworkerCLIPrefix(in)
	b.WriteString("\n## Hydra Coworker Communication Protocol (Mandatory)\n\n")
	b.WriteString("You are participating in a persistent multi-agent Workroom. Normal assistant prose is **not** automatically delivered to teammates or the Owner unless you send a message via the `hydra coworker` CLI.\n\n")
	b.WriteString("**IMPORTANT (Shell Safety)**: Always send messages via `--body-file -` with a single-quoted heredoc (`<<'EOF'`) so Markdown backticks (`` `...` ``), `$vars`, quotes, and newlines are never interpreted or executed by the shell. **NEVER** pass Markdown containing backticks or `$` inside double-quoted `--body \"...\"`.\n\n")
	b.WriteString("- Send a message (preferred shell-safe heredoc):\n")
	fmt.Fprintf(&b, "  ```sh\n  %s send --to @<coworker_id>[,@<id2>|@lead|@all|@owner] [--kind message|handoff|escalation] --body-file - <<'EOF'\n  <your Markdown message>\n  EOF\n  ```\n", cliPrefix)
	fmt.Fprintf(&b, "- Check unread inbox mid-turn: `%s inbox` (or `%s inbox --peek`)\n", cliPrefix, cliPrefix)
	fmt.Fprintf(&b, "- Explicitly end your turn with no message: `%s idle`\n", cliPrefix)
	fmt.Fprintf(&b, "- Rotate context cleanly when long: `%s refresh --summary-file - <<'EOF' ... EOF` (or `--summary \"...\" [--continue \"...\"]`)\n", cliPrefix)
	fmt.Fprintf(&b, "- Read or append your persistent memory: `%s memory show` / `%s memory append \"...\"`\n", cliPrefix, cliPrefix)
	if isLead || isSolo {
		fmt.Fprintf(&b, "- Mark the Workroom goal complete (Lead / solo only): `%s complete --summary-file - <<'EOF' ... EOF` (or `--summary \"...\"`)\n", cliPrefix)
	}
	b.WriteString("\n### Non-Negotiable Escalation & Safety Rules\n")
	b.WriteString("1. **NEVER** invoke CLI built-in interactive question tools (`ask_question`, `ask_user_question`, `requestUserInput`, etc.) — they block silently inside background sessions and cannot be seen in the Workroom.\n")
	b.WriteString("2. Whenever Owner approval, clarification, or a decision is required, escalate explicitly via:\n")
	fmt.Fprintf(&b, "   ```sh\n   %s send --to @owner --kind escalation --body-file - <<'EOF'\n   <concise question and options>\n   EOF\n   ```\n", cliPrefix)
	if isLead {
		b.WriteString("3. As **★ Lead**, coordinate teammates, break down work, mediate stalled loops, and only escalate to `@owner` when a real decision or blocker requires the Owner.\n")
	}

	return b.String()
}

func coworkerCLIPrefix(in BootstrapPreambleInput) string {
	return formatCoworkerCLIPrefix(in.HydraBin, in.CoworkerSockPath, in.Room.ID, in.Member.CoworkerID, in.TokenFilePath)
}

func formatCoworkerCLIPrefix(hydraBin, sockPath, roomID, coworkerID, tokenFilePath string) string {
	bin := strings.TrimSpace(hydraBin)
	if bin == "" {
		bin = "hydra"
	}
	parts := []string{bin + " coworker"}
	sock := strings.TrimSpace(sockPath)
	tokenFile := strings.TrimSpace(tokenFilePath)
	if sock != "" {
		parts = append(parts, fmt.Sprintf("--sock %q", sock))
	}
	if sock != "" || tokenFile != "" {
		if r := strings.TrimSpace(roomID); r != "" {
			parts = append(parts, fmt.Sprintf("--room %q", r))
		}
		if c := strings.TrimSpace(coworkerID); c != "" {
			parts = append(parts, fmt.Sprintf("--coworker %q", c))
		}
	}
	if tokenFile != "" {
		parts = append(parts, fmt.Sprintf("--token-file %q", tokenFile))
	}
	return strings.Join(parts, " ")
}

// FormatInboxBatch formats one or more unread Workroom messages into a crisp
// incremental inbox prompt for an already-bootstrapped persistent session.
func FormatInboxBatch(messages []protocol.WorkroomMessage) string {
	return FormatInboxBatchWithOptions(messages, InboxFormatOptions{})
}

// FormatInboxBatchWithOptions formats unread Workroom messages along with
// structured attachment metadata and availability notices (expired images,
// unavailable files, or pure-attachment messages with empty body_md).
func FormatInboxBatchWithOptions(messages []protocol.WorkroomMessage, opts InboxFormatOptions) string {
	if len(messages) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Workroom Inbox — %d new messages]\n", len(messages))
	for _, msg := range messages {
		ts := ""
		if msg.CreatedAt > 0 {
			ts = time.Unix(msg.CreatedAt, 0).UTC().Format(time.RFC3339)
		}
		recips := strings.Join(msg.Recipients, ", ")
		if recips == "" {
			recips = "(room)"
		}
		fmt.Fprintf(&b, "\n--- #%d [%s] from %s:%s -> [%s]", msg.ID, msg.Kind, msg.SenderType, msg.SenderID, recips)
		if ts != "" {
			fmt.Fprintf(&b, " (%s)", ts)
		}
		b.WriteString(" ---\n")
		body := strings.TrimSpace(msg.BodyMD)
		if body != "" {
			b.WriteString(body)
			b.WriteString("\n")
		}
		if len(msg.Attachments) > 0 {
			if body == "" {
				b.WriteString("(attachment-only message)\n")
			}
			unavailableImg := opts.UnavailableImageMsgIDs != nil && opts.UnavailableImageMsgIDs[msg.ID]
			for _, att := range msg.Attachments {
				switch strings.ToLower(strings.TrimSpace(att.Type)) {
				case "image":
					name := strings.TrimSpace(att.Name)
					if name == "" {
						name = "image"
					}
					mime := strings.TrimSpace(att.MIMEType)
					if mime == "" {
						mime = "image/*"
					}
					sizeStr := formatHumanBytes(att.SizeBytes)
					if unavailableImg {
						fmt.Fprintf(&b, "[Image attachment unavailable (expired/restarted): %s (%s, %s)]\n", name, mime, sizeStr)
					} else {
						fmt.Fprintf(&b, "[Attached image: %s (%s, %s)]\n", name, mime, sizeStr)
					}
				case "project_file":
					ref := strings.TrimSpace(att.Path)
					if att.StartLine > 0 {
						if att.EndLine > att.StartLine {
							ref = fmt.Sprintf("%s#L%d-L%d", ref, att.StartLine, att.EndLine)
						} else {
							ref = fmt.Sprintf("%s#L%d", ref, att.StartLine)
						}
					}
					if opts.UnavailableFiles != nil {
						if reason, missing := opts.UnavailableFiles[unavailableFileKey(msg.ID, att.Path)]; missing {
							fmt.Fprintf(&b, "[Attached file unavailable: @%s (%s)]\n", ref, reason)
							continue
						}
					}
					fmt.Fprintf(&b, "[Attached file: @%s]\n", ref)
				default:
					fmt.Fprintf(&b, "[Attachment: %s]\n", att.Type)
				}
			}
		}
	}
	return b.String()
}

func formatHumanBytes(n int) string {
	if n <= 0 {
		return "0 B"
	}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%d KB", (n+512)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
}

// FormatSilentTurnNudge returns the 1-shot reminder sent when a coworker finishes
// a turn in a multi-member room without calling `hydra coworker send` or `hydra coworker idle`.
func FormatSilentTurnNudge(room protocol.WorkroomSummary, member protocol.WorkroomMember, cliPrefix ...string) string {
	leadHint := "@owner"
	if room.LeadCoworkerID != "" && room.LeadCoworkerID != member.CoworkerID {
		leadHint = "@" + room.LeadCoworkerID
	}
	prefix := "hydra coworker"
	if len(cliPrefix) > 0 && strings.TrimSpace(cliPrefix[0]) != "" {
		prefix = strings.TrimSpace(cliPrefix[0])
	}
	return fmt.Sprintf(
		"[System Nudge] Your previous turn finished without calling `hydra coworker send` or `hydra coworker idle`. "+
			"Teammates cannot see plain assistant text. Please either send your update via:\n"+
			"```sh\n%s send --to %s --body-file - <<'EOF'\n<your update>\nEOF\n```\n"+
			"(or address another teammate), or run `%s idle` if no message is needed.",
		prefix, leadHint, prefix,
	)
}

// FormatWatchdogDigest returns a compact room digest sent once to the Room Lead
// when all members are idle with empty inboxes in an active Workroom.
func FormatWatchdogDigest(room protocol.WorkroomSummary, recent []protocol.WorkroomMessage, cliPrefix ...string) string {
	prefix := "hydra coworker"
	if len(cliPrefix) > 0 && strings.TrimSpace(cliPrefix[0]) != "" {
		prefix = strings.TrimSpace(cliPrefix[0])
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Idle Room Watchdog — %s (`%s`)]\n", room.Title, room.ID)
	b.WriteString("All Workroom members are currently idle with empty inboxes, and the Workroom is still active.\n")
	if strings.TrimSpace(room.Goal) != "" {
		fmt.Fprintf(&b, "Goal: %s\n", strings.TrimSpace(room.Goal))
	}
	if len(recent) > 0 {
		b.WriteString("\nRecent timeline summary:\n")
		for _, m := range recent {
			preview := singleLinePreview(m.BodyMD, 140)
			fmt.Fprintf(&b, "- #%d [%s] %s:%s -> [%s]: %s\n", m.ID, m.Kind, m.SenderType, m.SenderID, strings.Join(m.Recipients, ","), preview)
		}
	}
	fmt.Fprintf(&b, "\nAs ★ Lead, please decide the next step: assign follow-up work via `%s send --to @<member> --body-file - <<'EOF' ... EOF`, escalate a blocker to `@owner`, or finish the room via `%s complete --summary-file - <<'EOF' ... EOF`.\n", prefix, prefix)
	return b.String()
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func effectiveMountPath(ws protocol.WorkroomWorkspaceMount) string {
	if ws.GitWorktree != nil && ws.GitWorktree.Enabled && strings.TrimSpace(ws.GitWorktree.WorktreePath) != "" {
		return strings.TrimSpace(ws.GitWorktree.WorktreePath)
	}
	return strings.TrimSpace(ws.Path)
}

func effectiveMemberMountAccess(ws protocol.WorkroomWorkspaceMount, member protocol.WorkroomMember) string {
	if member.WorkspaceAccess != nil {
		if a, ok := member.WorkspaceAccess[ws.ID]; ok && (a == WorkspaceAccessRW || a == WorkspaceAccessRO) {
			if ws.Access == WorkspaceAccessRO {
				return WorkspaceAccessRO
			}
			return a
		}
	}
	if ws.Access == WorkspaceAccessRO {
		return WorkspaceAccessRO
	}
	return WorkspaceAccessRW
}

func formatMemberAccessSummary(workspaces []protocol.WorkroomWorkspaceMount, member protocol.WorkroomMember) string {
	if len(workspaces) == 0 {
		return WorkspaceAccessRW
	}
	parts := make([]string, 0, len(workspaces))
	for _, ws := range workspaces {
		parts = append(parts, fmt.Sprintf("%s=%s", ws.ID, effectiveMemberMountAccess(ws, member)))
	}
	return strings.Join(parts, ", ")
}

func isSingleCWDCLI(cli string) bool {
	switch strings.ToLower(strings.TrimSpace(cli)) {
	case "kimi-code", "kimi", "omp":
		return true
	default:
		return false
	}
}

func singleLinePreview(s string, maxRunes int) string {
	flat := strings.Join(strings.Fields(s), " ")
	runes := []rune(flat)
	if len(runes) <= maxRunes {
		return flat
	}
	return string(runes[:maxRunes]) + "..."
}
