import React, { useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  Archive,
  ArrowRight,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  CornerUpRight,
  Loader2,
  PauseCircle,
  Play,
  RefreshCw,
  RotateCcw,
  Send,
  Star,
  X,
} from "lucide-react";
import {
  ActionAcknowledgeWorkroom,
  ActionArchiveWorkroom,
  ActionPostWorkroomMessage,
  ActionResumeWorkroom,
  ActionUnarchiveWorkroom,
  type HydraClient,
  type ParsedFileLink,
  type PostWorkroomMessageRequest,
  type PostWorkroomMessageResponse,
  type VaultKeyManager,
  type WorkroomActionResponse,
  type WorkroomMessage,
  type WorkroomSummary,
} from "@hydra/protocol";
import { MarkdownContent } from "../MarkdownContent.js";
import {
  dispatchSignedCoworkerAction,
  formatRelativeTime,
  getCoworkerColorToken,
  getCoworkerInitials,
} from "./coworkerUtils.js";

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
  room: WorkroomSummary
): MessageDeliveryStatus | null {
  const targets = getAddressedMembersForMessage(msg, room);
  if (targets.length === 0) return null;

  const pending = targets.filter((m) => m.last_read_msg_id < msg.id);
  if (pending.length === 0) {
    return { state: "delivered", label: "Delivered" };
  }

  const busy = pending.filter(
    (m) => m.status === "running" || m.status === "waiting_input"
  );
  if (busy.length > 0) {
    if (busy.length === 1 && busy[0]) {
      const verb = busy[0].status === "waiting_input" ? "waiting for input" : "running";
      return {
        state: "queued",
        label: `Queued · @${busy[0].coworker_id} ${verb}`,
      };
    }
    return {
      state: "queued",
      label: `Queued · ${busy.length} busy`,
    };
  }

  if (pending.length === 1 && pending[0]) {
    const suffix =
      room.status === "paused"
        ? "paused"
        : pending[0].status === "error"
          ? "error"
          : "unread";
    return {
      state: "unread",
      label: `Unread · @${pending[0].coworker_id} (${suffix})`,
    };
  }
  return {
    state: "unread",
    label: `Unread · ${pending.length} members`,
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
  room: WorkroomSummary
): { label: string; isLead: boolean; color?: string; avatar?: string } {
  if (msg.sender_type === "owner") {
    return { label: "Owner", isLead: false, color: "accent" };
  }
  if (msg.sender_type === "system") {
    return { label: "System", isLead: false, color: "neutral" };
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
  if (recipient === "all" || recipient === "@all") {
    return { label: "@all", isLead: false };
  }
  if (recipient === "owner" || recipient === "@owner") {
    return { label: "@owner", isLead: false };
  }
  const cleanId = recipient.replace(/^@/, "");
  const isLead = Boolean(room.lead_coworker_id && room.lead_coworker_id === cleanId);
  return {
    label: `@${cleanId}`,
    isLead,
  };
}

function getPrimaryWorkspacePath(room: WorkroomSummary): string {
  const primary = room.workspaces.find((w) => w.is_primary) ?? room.workspaces[0];
  return primary?.git_worktree?.worktree_path || primary?.path || "";
}

function kindBadgeLabel(kind: WorkroomMessage["kind"]): {
  label: string;
  className: string;
} | null {
  switch (kind) {
    case "handoff":
      return {
        label: "Handoff",
        className: "border-info-line bg-info-subtle text-info",
      };
    case "escalation":
      return {
        label: "Escalation",
        className: "border-warning-line bg-warning-subtle text-warning",
      };
    case "completion":
      return {
        label: "Completed",
        className: "border-success-line bg-success-subtle text-success",
      };
    case "fallback_reply":
      return {
        label: "Fallback Reply",
        className: "border-line bg-elevated text-fg-muted",
      };
    case "system_notice":
      return {
        label: "System",
        className: "border-line bg-elevated text-fg-muted",
      };
    default:
      return null;
  }
}

export interface RoomFeedPanelProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machineId: string;
  workroom: WorkroomSummary;
  messages: ReadonlyArray<WorkroomMessage>;
  hasMore?: boolean;
  loadingMore?: boolean;
  writesDisabled?: boolean;
  onLoadMore?: () => void;
  onMessagePosted?: (resp: PostWorkroomMessageResponse) => void;
  onWorkroomUpdated?: (room: WorkroomSummary) => void;
  onOpenFileLink?: (link: ParsedFileLink) => void;
  onRequestUnlock: () => void;
}

export function RoomFeedPanel({
  client,
  vault,
  machineId,
  workroom,
  messages,
  hasMore = false,
  loadingMore = false,
  writesDisabled = false,
  onLoadMore,
  onMessagePosted,
  onWorkroomUpdated,
  onOpenFileLink,
  onRequestUnlock,
}: RoomFeedPanelProps) {
  const [expandedRefreshes, setExpandedRefreshes] = useState<Record<number, boolean>>({});
  const [recipients, setRecipients] = useState<string[]>(() =>
    getDefaultComposerRecipients(workroom)
  );
  const [recipientsManuallySet, setRecipientsManuallySet] = useState(false);
  const [quotedMsg, setQuotedMsg] = useState<WorkroomMessage | null>(null);
  const [draftBody, setDraftBody] = useState("");
  const [sending, setSending] = useState(false);
  const [bannerBusy, setBannerBusy] = useState<
    "acknowledge" | "resume" | "archive" | "unarchive" | null
  >(null);
  const [bannerError, setBannerError] = useState("");
  const [error, setError] = useState("");

  const activeRoomIdRef = useRef<string>(workroom.id);
  activeRoomIdRef.current = workroom.id;
  const unmountedRef = useRef<boolean>(false);

  useEffect(() => {
    unmountedRef.current = false;
    return () => {
      unmountedRef.current = true;
    };
  }, []);

  useEffect(() => {
    setRecipients(getDefaultComposerRecipients(workroom));
    setRecipientsManuallySet(false);
    setQuotedMsg(null);
    setDraftBody("");
    setSending(false);
    setBannerBusy(null);
    setBannerError("");
    setError("");
    setExpandedRefreshes({});
  }, [workroom.id]);

  useEffect(() => {
    setRecipients((prev) => {
      const next = reconcileComposerRecipients(prev, workroom);
      if (
        next.length === prev.length &&
        next.every((id, idx) => id === prev[idx])
      ) {
        return prev;
      }
      return next;
    });
  }, [workroom.members, workroom.lead_coworker_id]);

  const messagesById = useMemo(() => {
    const map = new Map<number, WorkroomMessage>();
    for (const m of messages) map.set(m.id, m);
    return map;
  }, [messages]);

  const primaryPath = useMemo(() => getPrimaryWorkspacePath(workroom), [workroom]);
  const showActionBanner = shouldShowWorkroomActionBanner(workroom);
  const isArchived = workroom.status === "archived";

  const { recipients: effectiveRecipients, fromMention: recipientsFromMention } = useMemo(
    () =>
      resolveComposerRecipients({
        draftBody,
        selectedRecipients: recipients,
        manuallySet: recipientsManuallySet,
        room: workroom,
      }),
    [draftBody, recipients, recipientsManuallySet, workroom]
  );

  const busyTargetedMembers = useMemo(() => {
    if (isArchived) return [];
    const targetSet = effectiveRecipients.includes("all")
      ? null
      : new Set(effectiveRecipients);
    return workroom.members.filter(
      (m) =>
        (targetSet === null || targetSet.has(m.coworker_id)) &&
        (m.status === "running" || m.status === "waiting_input")
    );
  }, [isArchived, effectiveRecipients, workroom.members]);

  const toggleRefreshMarker = (msgId: number) => {
    setExpandedRefreshes((prev) => ({ ...prev, [msgId]: !prev[msgId] }));
  };

  const handleQuoteForward = (msg: WorkroomMessage) => {
    setQuotedMsg(msg);
    setRecipients(getQuoteForwardRecipients(msg, workroom));
    setRecipientsManuallySet(true);
  };

  const toggleRecipient = (id: string) => {
    setRecipientsManuallySet(true);
    if (id === "all") {
      setRecipients(["all"]);
      return;
    }
    const base = effectiveRecipients.filter((r) => r !== "all");
    if (base.includes(id)) {
      const next = base.filter((r) => r !== id);
      setRecipients(next.length > 0 ? next : getDefaultComposerRecipients(workroom));
    } else {
      setRecipients([...base, id]);
    }
  };

  const handleSend = async () => {
    const body = draftBody.trim();
    if (!body || isArchived || writesDisabled) return;
    const targetRoomId = workroom.id;
    setSending(true);
    setError("");
    const payload: PostWorkroomMessageRequest = {
      room_id: targetRoomId,
      recipients: effectiveRecipients,
      body_md: body,
      ref_msg_id: quotedMsg?.id,
    };
    const res = await dispatchSignedCoworkerAction<PostWorkroomMessageResponse>({
      client,
      vault,
      machineId,
      action: ActionPostWorkroomMessage,
      payload,
      onRequestUnlock,
    });
    if (unmountedRef.current || activeRoomIdRef.current !== targetRoomId) {
      return;
    }
    setSending(false);
    if (res.locked) return;
    if (!res.ok) {
      setError(res.error ?? "Failed to send message");
      return;
    }
    setDraftBody("");
    setQuotedMsg(null);
    setRecipientsManuallySet(false);
    setRecipients(getDefaultComposerRecipients(workroom));
    if (res.payload) {
      if (onMessagePosted) {
        onMessagePosted(res.payload);
      } else if (res.payload.workroom) {
        onWorkroomUpdated?.(res.payload.workroom);
      }
    }
  };

  const handleBannerAction = async (
    kind: "acknowledge" | "resume" | "archive" | "unarchive"
  ) => {
    if (writesDisabled) return;
    const targetRoomId = workroom.id;
    setBannerBusy(kind);
    setBannerError("");
    const action =
      kind === "acknowledge"
        ? ActionAcknowledgeWorkroom
        : kind === "resume"
          ? ActionResumeWorkroom
          : kind === "unarchive"
            ? ActionUnarchiveWorkroom
            : ActionArchiveWorkroom;
    const res = await dispatchSignedCoworkerAction<WorkroomActionResponse>({
      client,
      vault,
      machineId,
      action,
      payload: { room_id: targetRoomId },
      onRequestUnlock,
    });
    if (unmountedRef.current || activeRoomIdRef.current !== targetRoomId) {
      return;
    }
    setBannerBusy(null);
    if (res.locked) return;
    if (!res.ok) {
      setBannerError(res.error ?? `Failed to ${kind} workroom`);
      return;
    }
    if (res.payload?.workroom) {
      onWorkroomUpdated?.(res.payload.workroom);
    }
  };

  const showContinueAction =
    workroom.status === "paused" || workroom.status === "completed";

  return (
    <div className="flex flex-col h-full min-h-0 bg-canvas rounded-2xl border border-line overflow-hidden">
      {/* Needs-Boss / Completion / Paused Action Banner */}
      {showActionBanner && (
        <div
          data-testid="workroom-action-banner"
          className={`px-4 py-3 border-b flex flex-col gap-2 ${
            workroom.status === "completed"
              ? "border-success-line bg-success-subtle"
              : "border-warning-line bg-warning-subtle"
          }`}
        >
          <div className="flex flex-wrap items-start justify-between gap-2">
            <div className="flex items-start gap-2 min-w-0 flex-1">
              {workroom.status === "completed" ? (
                <CheckCircle2 className="h-4 w-4 text-success shrink-0 mt-0.5" />
              ) : workroom.pause_reason === "owner_paused" ? (
                <PauseCircle className="h-4 w-4 text-warning shrink-0 mt-0.5" />
              ) : (
                <AlertTriangle className="h-4 w-4 text-warning shrink-0 mt-0.5" />
              )}
              <div className="min-w-0">
                <div
                  className={`text-xs font-semibold ${
                    workroom.status === "completed" ? "text-success" : "text-warning"
                  }`}
                >
                  {workroom.status === "completed"
                    ? "Workroom Completed — Ready for Review"
                    : workroom.pause_reason === "hard_fuse"
                      ? `Autonomous Turn Fuse Reached (${workroom.autonomous_turns_since_owner}/${workroom.max_autonomous_turns})`
                      : workroom.pause_reason === "owner_paused"
                        ? "Workroom Paused"
                        : workroom.pause_reason === "readonly_mode"
                          ? "Paused — Machine is in Read-Only Mode"
                          : "Needs Boss Attention"}
                </div>
                {workroom.completion_summary ? (
                  <p className="text-[11px] text-fg-secondary mt-0.5 leading-relaxed">
                    {workroom.completion_summary}
                  </p>
                ) : workroom.pause_reason === "hard_fuse" ? (
                  <p className="text-[11px] text-fg-secondary mt-0.5">
                    Autonomous collaboration paused automatically at the configured turn fuse. Review the latest handoffs and click Continue or send a follow-up message.
                  </p>
                ) : (
                  <p className="text-[11px] text-fg-secondary mt-0.5">
                    The team is waiting for your decision or next instruction.
                  </p>
                )}
              </div>
            </div>

            <div className="flex items-center gap-1.5 shrink-0">
              {workroom.needs_owner_attention && (
                <button
                  type="button"
                  data-testid="workroom-acknowledge-btn"
                  disabled={bannerBusy !== null || writesDisabled}
                  onClick={() => void handleBannerAction("acknowledge")}
                  title="Mark attention as received without resetting turn fuse or waking members"
                  className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1.5 text-xs font-medium text-fg disabled:opacity-50 transition"
                >
                  {bannerBusy === "acknowledge" ? (
                    <Loader2 className="h-3 w-3 animate-spin" />
                  ) : (
                    <Check className="h-3 w-3" />
                  )}
                  <span>Acknowledge</span>
                </button>
              )}
              {showContinueAction && (
                <button
                  type="button"
                  data-testid="workroom-continue-btn"
                  disabled={bannerBusy !== null || writesDisabled}
                  onClick={() => void handleBannerAction("resume")}
                  className="inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover px-2.5 py-1.5 text-xs font-medium text-accent-fg disabled:opacity-50 transition"
                >
                  {bannerBusy === "resume" ? (
                    <Loader2 className="h-3 w-3 animate-spin" />
                  ) : (
                    <Play className="h-3 w-3" />
                  )}
                  <span>Continue</span>
                </button>
              )}
              <button
                type="button"
                data-testid="workroom-archive-btn"
                disabled={bannerBusy !== null || writesDisabled}
                onClick={() => void handleBannerAction("archive")}
                className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1.5 text-xs font-medium text-fg-secondary disabled:opacity-50 transition"
              >
                {bannerBusy === "archive" ? (
                  <Loader2 className="h-3 w-3 animate-spin" />
                ) : (
                  <Archive className="h-3 w-3" />
                )}
                <span>Archive</span>
              </button>
            </div>
          </div>
        </div>
      )}

      {/* Archived Banner with Unarchive Action */}
      {isArchived && (
        <div
          data-testid="workroom-archived-banner"
          className="px-4 py-3 border-b border-line bg-surface-subtle flex flex-wrap items-center justify-between gap-2"
        >
          <div className="flex items-start gap-2 min-w-0 flex-1">
            <Archive className="h-4 w-4 text-fg-muted shrink-0 mt-0.5" />
            <div className="min-w-0">
              <div className="text-xs font-semibold text-fg">Workroom Archived</div>
              <p className="text-[11px] text-fg-muted mt-0.5">
                This workroom is read-only. Unarchive restores it in paused state without waking members.
              </p>
            </div>
          </div>
          <button
            type="button"
            data-testid="workroom-unarchive-btn"
            disabled={bannerBusy !== null || writesDisabled}
            onClick={() => void handleBannerAction("unarchive")}
            title="Restore workroom in paused state"
            className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1.5 text-xs font-medium text-fg disabled:opacity-50 transition shrink-0"
          >
            {bannerBusy === "unarchive" ? (
              <Loader2 className="h-3 w-3 animate-spin" />
            ) : (
              <RotateCcw className="h-3 w-3" />
            )}
            <span>Unarchive</span>
          </button>
        </div>
      )}

      {/* In-place Top Banner Action Error */}
      {bannerError && (
        <div
          role="alert"
          data-testid="workroom-banner-error"
          className="px-4 py-2 border-b border-danger-line bg-danger-subtle flex items-center justify-between gap-2 text-xs text-danger"
        >
          <span className="min-w-0 break-words">{bannerError}</span>
          <button
            type="button"
            onClick={() => setBannerError("")}
            aria-label="Dismiss banner error"
            className="h-5 w-5 inline-flex items-center justify-center rounded hover:bg-hover shrink-0"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {/* Message Timeline */}
      <div className="flex-1 overflow-y-auto p-4 flex flex-col gap-3 min-h-0">
        {hasMore && onLoadMore && (
          <div className="flex justify-center">
            <button
              type="button"
              disabled={loadingMore}
              onClick={onLoadMore}
              className="inline-flex items-center gap-1.5 rounded-full border border-line bg-surface hover:bg-hover px-3 py-1 text-[11px] text-fg-secondary disabled:opacity-50 transition"
            >
              {loadingMore && <Loader2 className="h-3 w-3 animate-spin" />}
              <span>Load older messages</span>
            </button>
          </div>
        )}

        {messages.length === 0 ? (
          <div className="flex-1 flex flex-col items-center justify-center py-12 text-center gap-1.5">
            <p className="text-xs font-medium text-fg-secondary">No messages yet</p>
            <p className="text-[11px] text-fg-muted max-w-sm">
              Send a message below to kick off collaboration with{" "}
              {workroom.lead_coworker_id ? `@${workroom.lead_coworker_id}` : "the team"}.
            </p>
          </div>
        ) : (
          messages.map((msg) => {
            if (msg.kind === "context_refresh") {
              const expanded = Boolean(expandedRefreshes[msg.id]);
              const sender = resolveSenderLabel(msg, workroom);
              return (
                <div
                  key={msg.id}
                  data-testid={`context-refresh-marker-${msg.id}`}
                  className="rounded-xl border border-line-subtle bg-surface-subtle px-3 py-2 flex flex-col gap-1.5"
                >
                  <button
                    type="button"
                    onClick={() => toggleRefreshMarker(msg.id)}
                    aria-expanded={expanded}
                    className="flex items-center justify-between gap-2 text-left w-full"
                  >
                    <div className="flex items-center gap-1.5 min-w-0 text-[11px] font-medium text-fg-secondary">
                      <RefreshCw className="h-3 w-3 text-info shrink-0" />
                      <span>Context Refreshed</span>
                      <span className="text-fg-muted font-normal truncate">
                        · {sender.label}
                      </span>
                    </div>
                    <div className="flex items-center gap-1.5 text-[10.5px] text-fg-muted shrink-0">
                      <span>{formatRelativeTime(msg.created_at)}</span>
                      {expanded ? (
                        <ChevronDown className="h-3.5 w-3.5" />
                      ) : (
                        <ChevronRight className="h-3.5 w-3.5" />
                      )}
                    </div>
                  </button>
                  {expanded && (
                    <div className="pt-1.5 border-t border-line-subtle text-xs text-fg-secondary">
                      <MarkdownContent
                        markdown={msg.body_md || "_No handoff summary recorded._"}
                        projectPath={primaryPath}
                        onOpenFileLink={onOpenFileLink ?? (() => {})}
                      />
                    </div>
                  )}
                </div>
              );
            }

            const sender = resolveSenderLabel(msg, workroom);
            const senderToken = getCoworkerColorToken(sender.color, msg.sender_id);
            const kindBadge = kindBadgeLabel(msg.kind);
            const deliveryStatus = getMessageDeliveryStatus(msg, workroom);
            const referencedMsg = msg.ref_msg_id
              ? messagesById.get(msg.ref_msg_id)
              : undefined;
            const isOwner = msg.sender_type === "owner";

            return (
              <article
                key={msg.id}
                data-testid={`workroom-message-${msg.id}`}
                className={`rounded-xl border p-3.5 flex flex-col gap-2 ${
                  isOwner
                    ? "border-accent-line bg-accent-subtle/30"
                    : msg.kind === "escalation"
                      ? "border-warning-line bg-surface"
                      : "border-line bg-surface"
                }`}
              >
                {/* From -> To Header */}
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-1.5 min-w-0">
                    <span
                      className={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[11px] font-semibold ${senderToken.badge}`}
                    >
                      {sender.isLead && <Star className="h-2.5 w-2.5 fill-current" />}
                      <span>{sender.avatar || getCoworkerInitials(sender.label, msg.sender_id)}</span>
                      <span>{sender.label}</span>
                    </span>

                    <ArrowRight className="h-3 w-3 text-fg-faint shrink-0" />

                    <div className="flex flex-wrap items-center gap-1">
                      {((msg.recipients && msg.recipients.length > 0)
                        ? msg.recipients
                        : ["all"]
                      ).map((r, idx) => {
                        const formatted = formatRecipientBadge(r, workroom);
                        return (
                          <span
                            key={`${r}-${idx}`}
                            className="inline-flex items-center gap-0.5 rounded-md border border-line-subtle bg-surface-subtle px-1.5 py-0.5 font-mono text-[10.5px] text-fg-secondary"
                          >
                            {formatted.isLead && (
                              <Star className="h-2.5 w-2.5 text-accent-text fill-current" />
                            )}
                            <span>{formatted.label}</span>
                          </span>
                        );
                      })}
                    </div>

                    {kindBadge && (
                      <span
                        className={`rounded-md border px-1.5 py-0.5 text-[10px] font-medium ${kindBadge.className}`}
                      >
                        {kindBadge.label}
                      </span>
                    )}

                    {deliveryStatus && (
                      <span
                        data-testid={`msg-delivery-status-${msg.id}`}
                        className={`rounded-md border px-1.5 py-0.5 text-[10px] font-medium ${
                          deliveryStatus.state === "delivered"
                            ? "border-success-line/60 bg-success-subtle/60 text-success"
                            : deliveryStatus.state === "queued"
                              ? "border-warning-line bg-warning-subtle text-warning"
                              : "border-line bg-elevated text-fg-muted"
                        }`}
                      >
                        {deliveryStatus.label}
                      </span>
                    )}
                  </div>

                  <div className="flex items-center gap-2 shrink-0">
                    <span className="font-mono text-[10px] text-fg-faint">#{msg.id}</span>
                    <span className="text-[10.5px] text-fg-muted">
                      {formatRelativeTime(msg.created_at)}
                    </span>
                    {!isArchived && (
                      <button
                        type="button"
                        onClick={() => handleQuoteForward(msg)}
                        title="Quote or forward this message"
                        className="inline-flex items-center gap-1 rounded-md border border-line-subtle bg-canvas hover:bg-hover px-1.5 py-0.5 text-[10.5px] text-fg-muted hover:text-fg transition"
                      >
                        <CornerUpRight className="h-3 w-3" />
                        <span>Quote / Forward</span>
                      </button>
                    )}
                  </div>
                </div>

                {/* Quoted ref_msg_id block */}
                {msg.ref_msg_id !== undefined && msg.ref_msg_id > 0 && (
                  <div
                    data-testid={`quoted-ref-${msg.id}`}
                    className="rounded-lg border-l-2 border-accent-line bg-surface-subtle px-2.5 py-1.5 text-[11px] text-fg-muted"
                  >
                    <div className="font-mono text-[10px] text-fg-secondary">
                      Re: #{msg.ref_msg_id}
                      {referencedMsg
                        ? ` · ${resolveSenderLabel(referencedMsg, workroom).label}`
                        : ""}
                    </div>
                    {referencedMsg && (
                      <p className="line-clamp-2 text-fg-muted mt-0.5">
                        {referencedMsg.body_md}
                      </p>
                    )}
                  </div>
                )}

                {/* Markdown Body */}
                <div className="text-xs text-fg leading-relaxed">
                  <MarkdownContent
                    markdown={msg.body_md}
                    projectPath={primaryPath}
                    onOpenFileLink={onOpenFileLink ?? (() => {})}
                  />
                </div>
              </article>
            );
          })
        )}
      </div>

      {/* Bottom Composer */}
      <div className="border-t border-line-subtle bg-surface p-3 flex flex-col gap-2">
        {error && (
          <div
            role="alert"
            className="rounded-lg border border-danger-line bg-danger-subtle px-2.5 py-1.5 text-[11px] text-danger"
          >
            {error}
          </div>
        )}

        {quotedMsg && (
          <div className="flex items-center justify-between gap-2 rounded-lg border border-accent-line bg-accent-subtle/40 px-2.5 py-1.5 text-[11px]">
            <div className="min-w-0 truncate text-fg-secondary">
              <span className="font-mono font-medium text-accent-text">
                Quoting #{quotedMsg.id}
              </span>{" "}
              · {quotedMsg.body_md.slice(0, 100)}
            </div>
            <button
              type="button"
              onClick={() => setQuotedMsg(null)}
              aria-label="Clear quoted message"
              className="h-5 w-5 inline-flex items-center justify-center rounded text-fg-muted hover:text-fg shrink-0"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </div>
        )}

        {/* Recipient Selector */}
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-[11px] font-medium text-fg-muted">To:</span>
          {workroom.members.map((m) => {
            const isLead = workroom.lead_coworker_id === m.coworker_id;
            const selected = effectiveRecipients.includes(m.coworker_id);
            return (
              <button
                key={m.coworker_id}
                type="button"
                disabled={isArchived}
                onClick={() => toggleRecipient(m.coworker_id)}
                className={`inline-flex items-center gap-1 rounded-full border px-2 py-0.5 font-mono text-[11px] transition disabled:opacity-50 ${
                  selected
                    ? "border-accent-line bg-accent-subtle text-accent-text font-medium"
                    : "border-line-subtle bg-surface-subtle text-fg-muted hover:text-fg"
                }`}
              >
                {isLead && <Star className="h-2.5 w-2.5 fill-current" />}
                <span>@{m.coworker_id}</span>
              </button>
            );
          })}
          <button
            type="button"
            disabled={isArchived}
            onClick={() => toggleRecipient("all")}
            className={`rounded-full border px-2 py-0.5 font-mono text-[11px] transition disabled:opacity-50 ${
              effectiveRecipients.includes("all")
                ? "border-accent-line bg-accent-subtle text-accent-text font-medium"
                : "border-line-subtle bg-surface-subtle text-fg-muted hover:text-fg"
            }`}
          >
            @all
          </button>
          {recipientsFromMention && (
            <span
              data-testid="composer-mention-sync-hint"
              className="text-[10.5px] text-accent-text"
            >
              routed from @mention
            </span>
          )}
        </div>

        {busyTargetedMembers.length > 0 && (
          <div
            data-testid="composer-busy-queue-hint"
            className="rounded-lg border border-warning-line bg-warning-subtle/70 px-2.5 py-1.5 text-[11px] text-warning"
          >
            Queued delivery:{" "}
            {busyTargetedMembers.map((m) => `@${m.coworker_id}`).join(", ")}{" "}
            {busyTargetedMembers.length === 1
              ? `is currently ${busyTargetedMembers[0]?.status === "waiting_input" ? "waiting for input" : "running"}`
              : "are currently busy"}{" "}
            — your message will be queued and delivered automatically when the current turn finishes.
          </div>
        )}

        {/* Input & Send */}
        <div className="flex items-end gap-2">
          <textarea
            aria-label="Workroom message input"
            disabled={isArchived || writesDisabled || sending}
            value={draftBody}
            onChange={(e) => setDraftBody(e.target.value)}
            onKeyDown={(e) => {
              if ((e.metaKey || e.ctrlKey) && e.key === "Enter") {
                e.preventDefault();
                void handleSend();
              }
            }}
            rows={2}
            placeholder={
              isArchived
                ? "This workroom is archived."
                : "Write an instruction or reply (Cmd/Ctrl+Enter to send)..."
            }
            className="flex-1 rounded-xl border border-line bg-input px-3 py-2 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line resize-none disabled:opacity-60"
          />
          <button
            type="button"
            disabled={isArchived || writesDisabled || sending || !draftBody.trim()}
            onClick={() => void handleSend()}
            className="inline-flex items-center gap-1.5 rounded-xl bg-accent hover:bg-accent-hover px-3.5 py-2 text-xs font-medium text-accent-fg disabled:opacity-50 transition shrink-0"
          >
            {sending ? (
              <Loader2 className="h-3.5 w-3.5 animate-spin" />
            ) : (
              <Send className="h-3.5 w-3.5" />
            )}
            <span>Send</span>
          </button>
        </div>
      </div>
    </div>
  );
}
