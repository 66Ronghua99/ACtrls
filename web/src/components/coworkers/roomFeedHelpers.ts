import type { WorkroomMessage, WorkroomSummary } from "@hydra/protocol";
import { isOwnerRecipientToken } from "./roomFeedNavigation.js";
import { translate, type Locale } from "../../i18n/index.js";

export function shouldShowWorkroomActionBanner(room: WorkroomSummary): boolean {
  if (room.status === "archived") return false;
  return (
    room.needs_owner_attention ||
    room.status === "completed" ||
    room.status === "paused"
  );
}

export function getDefaultComposerRecipients(room: WorkroomSummary): string[] {
  if (
    room.lead_coworker_id &&
    room.members.some((m) => m.coworker_id === room.lead_coworker_id)
  ) {
    return [room.lead_coworker_id];
  }
  if (room.members.length === 1 && room.members[0]) {
    return [room.members[0].coworker_id];
  }
  return ["all"];
}

export function reconcileComposerRecipients(
  current: ReadonlyArray<string>,
  room: WorkroomSummary
): string[] {
  if (current.includes("all")) {
    return ["all"];
  }
  const validIds = new Set(room.members.map((m) => m.coworker_id));
  const filtered = current.filter((id) => validIds.has(id));
  return filtered.length > 0 ? filtered : getDefaultComposerRecipients(room);
}

const BODY_MENTION_RE = /(^|[^a-zA-Z0-9._%+-])@([a-zA-Z0-9][a-zA-Z0-9_-]{0,47})\b/g;

export function parseBodyMentions(
  body: string,
  room: Pick<WorkroomSummary, "members" | "lead_coworker_id">
): string[] {
  if (!body || !body.includes("@")) return [];
  const memberIds = new Map<string, string>();
  for (const m of room.members) {
    memberIds.set(m.coworker_id.toLowerCase(), m.coworker_id);
  }
  const seen = new Set<string>();
  const matched: string[] = [];
  let match: RegExpExecArray | null;
  BODY_MENTION_RE.lastIndex = 0;
  while ((match = BODY_MENTION_RE.exec(body)) !== null) {
    const rawToken = (match[2] ?? "").toLowerCase();
    if (!rawToken) continue;
    if (rawToken === "all") {
      return ["all"];
    }
    let resolved: string | undefined;
    if (rawToken === "lead" && room.lead_coworker_id) {
      resolved = memberIds.get(room.lead_coworker_id.toLowerCase());
    } else {
      resolved = memberIds.get(rawToken);
    }
    if (resolved && !seen.has(resolved)) {
      seen.add(resolved);
      matched.push(resolved);
    }
  }
  return matched;
}

export function resolveComposerRecipients(opts: {
  draftBody: string;
  selectedRecipients: ReadonlyArray<string>;
  manuallySet: boolean;
  room: WorkroomSummary;
}): { recipients: string[]; fromMention: boolean } {
  const { draftBody, selectedRecipients, manuallySet, room } = opts;
  if (!manuallySet) {
    const mentions = parseBodyMentions(draftBody, room);
    if (mentions.length > 0) {
      return { recipients: mentions, fromMention: true };
    }
  }
  return {
    recipients: reconcileComposerRecipients(selectedRecipients, room),
    fromMention: false,
  };
}

export function getBusyTargetedMembers(opts: {
  draftBody: string;
  effectiveRecipients: ReadonlyArray<string>;
  room: Pick<WorkroomSummary, "status" | "members">;
}): WorkroomSummary["members"] {
  const { draftBody, effectiveRecipients, room } = opts;
  if (room.status === "archived" || draftBody.trim().length === 0) {
    return [];
  }
  const targetSet = effectiveRecipients.includes("all")
    ? null
    : new Set(effectiveRecipients);
  return room.members.filter(
    (m) =>
      (targetSet === null || targetSet.has(m.coworker_id)) &&
      (m.status === "running" || m.status === "waiting_input")
  );
}

export function getAddressedMembersForMessage(
  msg: Pick<WorkroomMessage, "kind" | "sender_type" | "sender_id" | "recipients">,
  room: Pick<WorkroomSummary, "members" | "lead_coworker_id">
): WorkroomSummary["members"] {
  if (msg.kind === "context_refresh") return [];
  const raw = msg.recipients ?? [];
  return room.members.filter((m) => {
    if (msg.sender_type === "coworker" && msg.sender_id === m.coworker_id) {
      return false;
    }
    if (raw.length === 0) {
      if (msg.sender_type === "owner") {
        if (room.lead_coworker_id) return m.coworker_id === room.lead_coworker_id;
        return true;
      }
      return false;
    }
    return raw.some((r) => {
      const clean = r.trim().toLowerCase();
      if (clean === "@all" || clean === "all") return true;
      if (clean === "@lead" || clean === "lead") {
        return Boolean(room.lead_coworker_id && room.lead_coworker_id === m.coworker_id);
      }
      return clean.replace(/^@/, "") === m.coworker_id;
    });
  });
}

export interface MessageDeliveryStatus {
  state: "delivered" | "queued" | "unread";
  label: string;
}

export function getMessageDeliveryStatus(
  msg: Pick<WorkroomMessage, "id" | "kind" | "sender_type" | "sender_id" | "recipients">,
  room: WorkroomSummary,
  locale: Locale = "en"
): MessageDeliveryStatus | null {
  const targets = getAddressedMembersForMessage(msg, room);
  if (targets.length === 0) return null;

  const pending = targets.filter((m) => m.last_read_msg_id < msg.id);
  if (pending.length === 0) {
    return { state: "delivered", label: translate(locale, "feed.delivery.delivered") };
  }

  const busy = pending.filter(
    (m) => m.status === "running" || m.status === "waiting_input"
  );
  if (busy.length > 0) {
    if (busy.length === 1 && busy[0]) {
      const verb =
        busy[0].status === "waiting_input"
          ? translate(locale, "feed.memberStatusWaiting")
          : translate(locale, "feed.memberStatusRunning");
      return {
        state: "queued",
        label: translate(locale, "feed.delivery.queuedSingle", {
          id: busy[0].coworker_id,
          verb,
        }),
      };
    }
    return {
      state: "queued",
      label: translate(locale, "feed.delivery.queuedMulti", { count: busy.length }),
    };
  }

  if (pending.length === 1 && pending[0]) {
    const suffix =
      room.status === "paused"
        ? translate(locale, "feed.delivery.suffixPaused")
        : pending[0].status === "error"
          ? translate(locale, "feed.delivery.suffixError")
          : translate(locale, "feed.delivery.suffixUnread");
    return {
      state: "unread",
      label: translate(locale, "feed.delivery.unreadSingle", {
        id: pending[0].coworker_id,
        suffix,
      }),
    };
  }
  return {
    state: "unread",
    label: translate(locale, "feed.delivery.unreadMulti", { count: pending.length }),
  };
}

export function getQuoteForwardRecipients(
  msg: Pick<WorkroomMessage, "sender_type" | "sender_id">,
  room: WorkroomSummary
): string[] {
  if (
    msg.sender_type === "coworker" &&
    msg.sender_id &&
    room.members.some((m) => m.coworker_id === msg.sender_id)
  ) {
    return [msg.sender_id];
  }
  return getDefaultComposerRecipients(room);
}

export function resolveSenderLabel(
  msg: Pick<WorkroomMessage, "sender_type" | "sender_id">,
  room: WorkroomSummary,
  locale: Locale = "en"
): { label: string; isLead: boolean; color?: string; avatar?: string } {
  if (msg.sender_type === "owner") {
    return { label: translate(locale, "feed.senderOwner"), isLead: false, color: "accent" };
  }
  if (msg.sender_type === "system") {
    return { label: translate(locale, "feed.senderSystem"), isLead: false, color: "neutral" };
  }
  const member = room.members.find((m) => m.coworker_id === msg.sender_id);
  return {
    label: member?.display_name || `@${msg.sender_id}`,
    isLead: Boolean(room.lead_coworker_id && room.lead_coworker_id === msg.sender_id),
    color: member?.color,
    avatar: member?.avatar,
  };
}

export function formatRecipientBadge(
  recipient: string,
  room: WorkroomSummary
): { label: string; isLead: boolean } {
  const cleanLower = recipient.trim().toLowerCase();
  if (cleanLower === "all" || cleanLower === "@all") {
    return { label: "@all", isLead: false };
  }
  if (isOwnerRecipientToken(recipient)) {
    return { label: "@owner", isLead: false };
  }
  const cleanId = recipient.trim().replace(/^@/, "");
  const isLead = Boolean(room.lead_coworker_id && room.lead_coworker_id === cleanId);
  return {
    label: `@${cleanId}`,
    isLead,
  };
}

export function getPrimaryWorkspacePath(room: WorkroomSummary): string {
  const primary = room.workspaces.find((w) => w.is_primary) ?? room.workspaces[0];
  return primary?.git_worktree?.worktree_path || primary?.path || "";
}

export function kindBadgeLabel(
  kind: WorkroomMessage["kind"],
  locale: Locale = "en"
): {
  label: string;
  className: string;
} | null {
  switch (kind) {
    case "handoff":
      return {
        label: translate(locale, "feed.kind.handoff"),
        className: "border-info-line bg-info-subtle text-info",
      };
    case "escalation":
      return {
        label: translate(locale, "feed.kind.escalation"),
        className: "border-warning-line bg-warning-subtle text-warning",
      };
    case "completion":
      return {
        label: translate(locale, "feed.kind.completion"),
        className: "border-success-line bg-success-subtle text-success",
      };
    case "fallback_reply":
      return {
        label: translate(locale, "feed.kind.fallback"),
        className: "border-line bg-elevated text-fg-muted",
      };
    case "system_notice":
      return {
        label: translate(locale, "feed.kind.system"),
        className: "border-line bg-elevated text-fg-muted",
      };
    default:
      return null;
  }
}
