import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  Archive,
  ArrowDown,
  ArrowRight,
  AtSign,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  ChevronUp,
  CornerUpRight,
  FileCode2,
  Image as ImageIcon,
  ImagePlus,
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
  type FileTreeEntry,
  type HydraClient,
  type ParsedFileLink,
  type PostWorkroomMessageRequest,
  type PostWorkroomMessageResponse,
  type VaultKeyManager,
  type WorkroomActionResponse,
  type WorkroomMessage,
  type WorkroomSummary,
} from "@hydra/protocol";
import { ComposerAttachmentBar } from "../ComposerAttachmentBar.js";
import { MarkdownContent } from "../MarkdownContent.js";
import { FeedFilePickerPopover } from "./FeedFilePickerPopover.js";
import { useChatComposerKeyboard } from "../../utils/composerKeyboard.js";
import {
  ALLOWED_IMAGE_MIMES,
  MAX_PROMPT_FILES,
  MAX_PROMPT_IMAGES,
  MAX_TOTAL_IMAGE_BYTES,
  fileDraftKey,
  formatAttachmentBytes,
  processImageFile,
  revokeImageDraft,
  revokeImageDrafts,
  toProtocolAttachments,
  type ComposerFileDraft,
  type ComposerImageDraft,
} from "../../utils/imageAttachment.js";
import {
  dispatchSignedCoworkerAction,
  formatRelativeTime,
  getCoworkerColorToken,
  getCoworkerInitials,
} from "./coworkerUtils.js";
import {
  FEED_BOTTOM_SMOOTH_LOCK_MS,
  FEED_BOTTOM_STICKY_PX,
  OWNER_JUMP_HIGHLIGHT_MS,
  OWNER_JUMP_PROGRAMMATIC_LOCK_MS,
  computeOwnerViewportState,
  computePrependScrollTop,
  computeScrollTopForTarget,
  doMessagesMatchWorkroom,
  getOwnerAddressedMessageIds,
  isMessageAddressedToOwner,
  isNearFeedBottom,
  isOwnerRecipientToken,
  resolveNextOwnerJumpId,
  scrollContainerTo,
  shouldShowFeedJumpBottom,
} from "./roomFeedNavigation.js";
import { translate, useTranslation, type Locale } from "../../i18n/index.js";

const useIsomorphicLayoutEffect =
  typeof window !== "undefined" ? useLayoutEffect : useEffect;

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
  hasAttachments?: boolean;
  effectiveRecipients: ReadonlyArray<string>;
  room: Pick<WorkroomSummary, "status" | "members">;
}): WorkroomSummary["members"] {
  const { draftBody, hasAttachments = false, effectiveRecipients, room } = opts;
  if (room.status === "archived" || (draftBody.trim().length === 0 && !hasAttachments)) {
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

function getPrimaryWorkspacePath(room: WorkroomSummary): string {
  const primary = room.workspaces.find((w) => w.is_primary) ?? room.workspaces[0];
  return primary?.git_worktree?.worktree_path || primary?.path || "";
}

function kindBadgeLabel(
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
  const { t, locale } = useTranslation();
  const [expandedRefreshes, setExpandedRefreshes] = useState<Record<number, boolean>>({});
  const [recipients, setRecipients] = useState<string[]>(() =>
    getDefaultComposerRecipients(workroom)
  );
  const [recipientsManuallySet, setRecipientsManuallySet] = useState(false);
  const [quotedMsg, setQuotedMsg] = useState<WorkroomMessage | null>(null);
  const [draftBody, setDraftBody] = useState("");
  const [attachedImages, setAttachedImages] = useState<ComposerImageDraft[]>([]);
  const attachedImagesRef = useRef<ComposerImageDraft[]>([]);
  const [attachedFiles, setAttachedFiles] = useState<ComposerFileDraft[]>([]);
  const attachedFilesRef = useRef<ComposerFileDraft[]>([]);
  const [processingImages, setProcessingImages] = useState(false);
  const processingImagesCountRef = useRef(0);
  const attachmentGenRef = useRef(0);
  const [dragActive, setDragActive] = useState(false);
  const [filePickerOpen, setFilePickerOpen] = useState(false);
  const imageInputRef = useRef<HTMLInputElement | null>(null);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const [sending, setSending] = useState(false);
  const sendingRef = useRef(false);
  const [bannerBusy, setBannerBusy] = useState<
    "acknowledge" | "resume" | "archive" | "unarchive" | null
  >(null);
  const [bannerError, setBannerError] = useState("");
  const [error, setError] = useState("");
  const [showJumpBottom, setShowJumpBottom] = useState(false);
  const [activeOwnerMsgId, setActiveOwnerMsgId] = useState<number | null>(null);
  const [highlightedOwnerMsgId, setHighlightedOwnerMsgId] = useState<number | null>(null);

  const timelineRef = useRef<HTMLDivElement | null>(null);
  const msgNodeRefs = useRef<Map<number, HTMLElement>>(new Map());
  const activeRoomIdRef = useRef<string>(workroom.id);
  activeRoomIdRef.current = workroom.id;
  const unmountedRef = useRef<boolean>(false);
  const isNearBottomRef = useRef<boolean>(true);
  const needsInitialScrollRef = useRef<boolean>(true);
  const pendingOwnSendScrollRef = useRef<boolean>(false);
  const programmaticJumpUntilRef = useRef<number>(0);
  const programmaticBottomScrollUntilRef = useRef<number>(0);
  const highlightTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const prependAnchorRef = useRef<{
    roomId: string;
    prevScrollHeight: number;
    prevScrollTop: number;
    prevFirstId: number | null;
  } | null>(null);
  const lastKnownMetricsRef = useRef<{
    roomId: string;
    scrollHeight: number;
    scrollTop: number;
  } | null>(null);
  const prevScrollMetaRef = useRef<{
    roomId: string;
    count: number;
    firstId: number | null;
    lastId: number | null;
  }>({
    roomId: "",
    count: 0,
    firstId: null,
    lastId: null,
  });

  const clearHighlightTimer = useCallback(() => {
    if (highlightTimerRef.current !== null) {
      clearTimeout(highlightTimerRef.current);
      highlightTimerRef.current = null;
    }
  }, []);

  useEffect(() => {
    unmountedRef.current = false;
    return () => {
      unmountedRef.current = true;
      attachmentGenRef.current += 1;
      revokeImageDrafts(attachedImagesRef.current);
      attachedImagesRef.current = [];
      attachedFilesRef.current = [];
      programmaticJumpUntilRef.current = 0;
      programmaticBottomScrollUntilRef.current = 0;
      clearHighlightTimer();
    };
  }, [clearHighlightTimer]);

  const ownerMessageIds = useMemo(
    () => getOwnerAddressedMessageIds(messages),
    [messages]
  );

  const activeOwnerIndex = useMemo(
    () => (activeOwnerMsgId !== null ? ownerMessageIds.indexOf(activeOwnerMsgId) : -1),
    [activeOwnerMsgId, ownerMessageIds]
  );

  const syncViewportIndicators = useCallback(
    (allowActiveUpdate: boolean) => {
      const el = timelineRef.current;
      if (!el) return;
      const nearBottom = isNearFeedBottom(el, FEED_BOTTOM_STICKY_PX);
      const bottomScrollLocked = Date.now() < programmaticBottomScrollUntilRef.current;
      if (nearBottom) {
        programmaticBottomScrollUntilRef.current = 0;
        isNearBottomRef.current = true;
        setShowJumpBottom(false);
      } else if (!bottomScrollLocked) {
        isNearBottomRef.current = false;
        setShowJumpBottom(shouldShowFeedJumpBottom(el, FEED_BOTTOM_STICKY_PX));
      }
      lastKnownMetricsRef.current = {
        roomId: activeRoomIdRef.current,
        scrollHeight: el.scrollHeight,
        scrollTop: el.scrollTop,
      };

      if (!allowActiveUpdate) return;
      if (ownerMessageIds.length === 0) {
        setActiveOwnerMsgId(null);
        return;
      }
      const viewport = computeOwnerViewportState(
        el.getBoundingClientRect(),
        ownerMessageIds,
        (id) => msgNodeRefs.current.get(id)?.getBoundingClientRect()
      );
      if (!viewport) return;
      if (viewport.visibleIds.length === 0) {
        setActiveOwnerMsgId((prev) => (prev === null ? prev : null));
        return;
      }
      setActiveOwnerMsgId((prev) => {
        if (prev !== null && viewport.visibleIds.includes(prev)) {
          return prev;
        }
        return viewport.visibleIds[viewport.visibleIds.length - 1] ?? null;
      });
    },
    [ownerMessageIds]
  );

  const scrollToBottom = useCallback(
    (behavior: ScrollBehavior = "instant", userTriggered = false) => {
      const el = timelineRef.current;
      if (!el) return;
      if (userTriggered) {
        programmaticJumpUntilRef.current = 0;
        setActiveOwnerMsgId(null);
      }
      programmaticBottomScrollUntilRef.current =
        behavior === "smooth" ? Date.now() + FEED_BOTTOM_SMOOTH_LOCK_MS : 0;
      isNearBottomRef.current = true;
      setShowJumpBottom(false);
      scrollContainerTo(el, el.scrollHeight, behavior);
      lastKnownMetricsRef.current = {
        roomId: activeRoomIdRef.current,
        scrollHeight: el.scrollHeight,
        scrollTop: el.scrollTop,
      };
    },
    []
  );

  const handleTimelineScroll = useCallback(() => {
    const allowActiveUpdate = Date.now() >= programmaticJumpUntilRef.current;
    syncViewportIndicators(allowActiveUpdate);
  }, [syncViewportIndicators]);

  const handleUserScrollInterrupt = useCallback(
    (e?: React.WheelEvent<HTMLDivElement> | React.TouchEvent<HTMLDivElement>) => {
      if (e && "deltaX" in e && Math.abs(e.deltaX) > Math.abs(e.deltaY)) {
        return;
      }
      programmaticJumpUntilRef.current = 0;
      programmaticBottomScrollUntilRef.current = 0;
      const el = timelineRef.current;
      if (!el) return;
      if (!isNearFeedBottom(el, FEED_BOTTOM_STICKY_PX)) {
        isNearBottomRef.current = false;
        setShowJumpBottom(shouldShowFeedJumpBottom(el, FEED_BOTTOM_STICKY_PX));
      }
    },
    []
  );

  const handleLoadMoreClick = useCallback(() => {
    if (!onLoadMore || loadingMore) return;
    const el = timelineRef.current;
    if (el) {
      prependAnchorRef.current = {
        roomId: activeRoomIdRef.current,
        prevScrollHeight: el.scrollHeight,
        prevScrollTop: el.scrollTop,
        prevFirstId: messages[0]?.id ?? null,
      };
    }
    onLoadMore();
  }, [onLoadMore, loadingMore, messages]);

  const jumpToOwnerMessage = useCallback(
    (direction: "prev" | "next") => {
      if (ownerMessageIds.length === 0) return;
      const container = timelineRef.current;
      const viewport = container
        ? computeOwnerViewportState(
            container.getBoundingClientRect(),
            ownerMessageIds,
            (id) => msgNodeRefs.current.get(id)?.getBoundingClientRect()
          )
        : null;
      const activeLocked = Date.now() < programmaticJumpUntilRef.current;
      const resolved = resolveNextOwnerJumpId({
        ownerMessageIds,
        direction,
        activeId: activeOwnerMsgId,
        viewport,
        activeLocked,
      });
      if (!resolved) return;

      const targetId = resolved.targetId;
      const targetRoomId = activeRoomIdRef.current;
      programmaticBottomScrollUntilRef.current = 0;
      programmaticJumpUntilRef.current = Date.now() + OWNER_JUMP_PROGRAMMATIC_LOCK_MS;
      setActiveOwnerMsgId(targetId);

      clearHighlightTimer();
      setHighlightedOwnerMsgId(targetId);
      highlightTimerRef.current = setTimeout(() => {
        highlightTimerRef.current = null;
        if (unmountedRef.current || activeRoomIdRef.current !== targetRoomId) return;
        setHighlightedOwnerMsgId((prev) => (prev === targetId ? null : prev));
      }, OWNER_JUMP_HIGHLIGHT_MS);

      const targetEl = msgNodeRefs.current.get(targetId);
      if (container && targetEl) {
        const containerRect = container.getBoundingClientRect();
        const targetRect = targetEl.getBoundingClientRect();
        const targetTop = computeScrollTopForTarget(
          container.scrollTop,
          containerRect.top,
          targetRect.top
        );
        scrollContainerTo(container, targetTop, "smooth");
        isNearBottomRef.current = isNearFeedBottom(
          {
            scrollHeight: container.scrollHeight,
            scrollTop: targetTop,
            clientHeight: container.clientHeight,
          },
          FEED_BOTTOM_STICKY_PX
        );
        setShowJumpBottom(
          shouldShowFeedJumpBottom(
            {
              scrollHeight: container.scrollHeight,
              scrollTop: targetTop,
              clientHeight: container.clientHeight,
            },
            FEED_BOTTOM_STICKY_PX
          )
        );
      }
    },
    [ownerMessageIds, activeOwnerMsgId, clearHighlightTimer]
  );

  useEffect(() => {
    attachmentGenRef.current += 1;
    processingImagesCountRef.current = 0;
    setProcessingImages(false);
    revokeImageDrafts(attachedImagesRef.current);
    attachedImagesRef.current = [];
    attachedFilesRef.current = [];
    setAttachedImages([]);
    setAttachedFiles([]);
    setFilePickerOpen(false);
    setDragActive(false);
    setRecipients(getDefaultComposerRecipients(workroom));
    setRecipientsManuallySet(false);
    setQuotedMsg(null);
    setDraftBody("");
    sendingRef.current = false;
    setSending(false);
    setBannerBusy(null);
    setBannerError("");
    setError("");
    setExpandedRefreshes({});
  }, [workroom.id]);

  useEffect(() => {
    if (!loadingMore && prependAnchorRef.current?.roomId === workroom.id) {
      // Clear stale anchor if load-more completed without prepending messages.
      if (messages[0]?.id === prependAnchorRef.current.prevFirstId) {
        prependAnchorRef.current = null;
      }
    }
  }, [loadingMore, messages, workroom.id]);

  useEffect(() => {
    if (activeOwnerMsgId !== null && !ownerMessageIds.includes(activeOwnerMsgId)) {
      setActiveOwnerMsgId(null);
    }
  }, [activeOwnerMsgId, ownerMessageIds]);

  useIsomorphicLayoutEffect(() => {
    const prev = prevScrollMetaRef.current;
    const firstId = messages[0]?.id ?? null;
    const lastId = messages[messages.length - 1]?.id ?? null;
    const el = timelineRef.current;
    const roomChanged = prev.roomId !== workroom.id;
    const messagesMatchRoom = doMessagesMatchWorkroom(messages, workroom.id);

    if (roomChanged) {
      clearHighlightTimer();
      setHighlightedOwnerMsgId(null);
      setActiveOwnerMsgId(null);
      setShowJumpBottom(false);
      needsInitialScrollRef.current = true;
      isNearBottomRef.current = true;
      pendingOwnSendScrollRef.current = false;
      programmaticJumpUntilRef.current = 0;
      programmaticBottomScrollUntilRef.current = 0;
      prependAnchorRef.current = null;
      lastKnownMetricsRef.current = null;
    }

    if (!messagesMatchRoom) {
      // Transition frame while switching workrooms: messages still belong to the
      // previous room. Preserve needsInitialScrollRef and do not pollute prevScrollMetaRef.
      return;
    }

    if (el) {
      if (messages.length === 0) {
        setShowJumpBottom(false);
      } else if (needsInitialScrollRef.current) {
        scrollToBottom("instant");
        needsInitialScrollRef.current = false;
        syncViewportIndicators(true);
      } else {
        const isPrepend =
          !roomChanged &&
          prev.firstId !== null &&
          firstId !== null &&
          firstId !== prev.firstId &&
          lastId === prev.lastId &&
          messages.length > prev.count;
        const isAppend = !roomChanged && lastId !== null && lastId !== prev.lastId;

        if (isPrepend) {
          const anchor =
            prependAnchorRef.current && prependAnchorRef.current.roomId === workroom.id
              ? prependAnchorRef.current
              : lastKnownMetricsRef.current &&
                  lastKnownMetricsRef.current.roomId === workroom.id
                ? {
                    prevScrollHeight: lastKnownMetricsRef.current.scrollHeight,
                    prevScrollTop: lastKnownMetricsRef.current.scrollTop,
                  }
                : null;
          if (anchor) {
            const nextTop = computePrependScrollTop(
              anchor.prevScrollTop,
              anchor.prevScrollHeight,
              el.scrollHeight
            );
            scrollContainerTo(el, nextTop, "instant");
          }
          prependAnchorRef.current = null;
          syncViewportIndicators(false);
        } else if (isAppend) {
          const lastMsg = messages[messages.length - 1];
          const shouldScroll =
            pendingOwnSendScrollRef.current ||
            lastMsg?.sender_type === "owner" ||
            isNearBottomRef.current;
          pendingOwnSendScrollRef.current = false;
          if (shouldScroll) {
            scrollToBottom("smooth");
          } else {
            setShowJumpBottom(
              shouldShowFeedJumpBottom(el, FEED_BOTTOM_STICKY_PX) ||
                el.scrollHeight > el.clientHeight + FEED_BOTTOM_STICKY_PX
            );
          }
        }
      }

      lastKnownMetricsRef.current = {
        roomId: workroom.id,
        scrollHeight: el.scrollHeight,
        scrollTop: el.scrollTop,
      };
    }

    prevScrollMetaRef.current = {
      roomId: workroom.id,
      count: messages.length,
      firstId,
      lastId,
    };
  }, [workroom.id, messages, clearHighlightTimer, scrollToBottom, syncViewportIndicators]);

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

  const attachedFilePathSet = useMemo(
    () => new Set(attachedFiles.filter((f) => !f.startLine).map((f) => f.path)),
    [attachedFiles]
  );

  const hasAttachments = attachedImages.length > 0 || attachedFiles.length > 0;
  const hasSendableContent = draftBody.trim().length > 0 || hasAttachments;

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

  const busyTargetedMembers = useMemo(
    () =>
      getBusyTargetedMembers({
        draftBody,
        hasAttachments,
        effectiveRecipients,
        room: workroom,
      }),
    [draftBody, hasAttachments, effectiveRecipients, workroom]
  );

  const addImageFiles = useCallback(
    async (rawFiles: FileList | File[]) => {
      const list = Array.from(rawFiles);
      if (list.length === 0) return;
      const gen = attachmentGenRef.current;
      processingImagesCountRef.current += 1;
      setProcessingImages(true);
      setError("");
      const processed: ComposerImageDraft[] = [];
      try {
        for (const file of list) {
          if (gen !== attachmentGenRef.current || unmountedRef.current) {
            revokeImageDrafts(processed);
            return;
          }
          const draft = await processImageFile(file);
          if (gen !== attachmentGenRef.current || unmountedRef.current) {
            revokeImageDraft(draft);
            revokeImageDrafts(processed);
            return;
          }
          processed.push(draft);
        }

        const current = attachedImagesRef.current;
        let currentCount = current.length;
        let currentBytes = current.reduce((sum, img) => sum + img.sizeBytes, 0);
        const accepted: ComposerImageDraft[] = [];
        let limitErr = "";

        for (const draft of processed) {
          if (currentCount >= MAX_PROMPT_IMAGES) {
            revokeImageDraft(draft);
            if (!limitErr) {
              limitErr = t("chat.view.errMaxImages", { max: MAX_PROMPT_IMAGES });
            }
            continue;
          }
          if (currentBytes + draft.sizeBytes > MAX_TOTAL_IMAGE_BYTES) {
            revokeImageDraft(draft);
            if (!limitErr) {
              limitErr = t("chat.view.errImageBytesLimit");
            }
            continue;
          }
          accepted.push(draft);
          currentCount += 1;
          currentBytes += draft.sizeBytes;
        }
        if (limitErr) {
          setError(limitErr);
        }
        if (accepted.length > 0) {
          const next = [...current, ...accepted];
          attachedImagesRef.current = next;
          setAttachedImages(next);
        }
      } catch (e) {
        revokeImageDrafts(processed);
        if (!unmountedRef.current && gen === attachmentGenRef.current) {
          setError(e instanceof Error ? e.message : t("chat.view.errAttachImage"));
        }
      } finally {
        if (!unmountedRef.current && gen === attachmentGenRef.current) {
          processingImagesCountRef.current = Math.max(0, processingImagesCountRef.current - 1);
          setProcessingImages(processingImagesCountRef.current > 0);
        }
      }
    },
    [t]
  );

  const removeAttachedImage = useCallback((id: string) => {
    const next = attachedImagesRef.current.filter((img) => {
      if (img.id === id) {
        revokeImageDraft(img);
        return false;
      }
      return true;
    });
    attachedImagesRef.current = next;
    setAttachedImages(next);
  }, []);

  const addProjectFile = useCallback(
    (entry: FileTreeEntry) => {
      const cleanPath = entry.path.trim();
      if (!cleanPath) return;
      const key = fileDraftKey(cleanPath);
      const current = attachedFilesRef.current;
      if (current.some((f) => fileDraftKey(f.path, f.startLine, f.endLine) === key)) {
        setFilePickerOpen(false);
        return;
      }
      if (current.length >= MAX_PROMPT_FILES) {
        setError(t("chat.view.errMaxFiles", { max: MAX_PROMPT_FILES }));
        setFilePickerOpen(false);
        return;
      }
      const next: ComposerFileDraft[] = [
        ...current,
        {
          id: `file-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`,
          path: cleanPath,
        },
      ];
      attachedFilesRef.current = next;
      setAttachedFiles(next);
      setFilePickerOpen(false);
      requestAnimationFrame(() => textareaRef.current?.focus());
    },
    [t]
  );

  const removeAttachedFile = useCallback((id: string) => {
    const next = attachedFilesRef.current.filter((f) => f.id !== id);
    attachedFilesRef.current = next;
    setAttachedFiles(next);
  }, []);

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
    const rawDraft = draftBody;
    const body = rawDraft.trim();
    const sentImages = attachedImagesRef.current;
    const sentFiles = attachedFilesRef.current;
    const attachments = toProtocolAttachments(sentImages, sentFiles);
    if ((!body && attachments.length === 0) || isArchived || writesDisabled || sendingRef.current || processingImages) {
      return;
    }
    const targetRoomId = workroom.id;
    const sentImageIds = new Set(sentImages.map((img) => img.id));
    const sentFileIds = new Set(sentFiles.map((f) => f.id));
    sendingRef.current = true;
    setSending(true);
    setError("");
    try {
      const payload: PostWorkroomMessageRequest = {
        room_id: targetRoomId,
        recipients: effectiveRecipients,
        body_md: body,
        ref_msg_id: quotedMsg?.id,
        ...(attachments.length > 0 ? { attachments } : {}),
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
      if (res.locked) return;
      if (!res.ok) {
        setError(res.error ?? t("feed.errSendMessage"));
        return;
      }
      pendingOwnSendScrollRef.current = true;
      isNearBottomRef.current = true;
      setDraftBody((prev) => (prev === rawDraft ? "" : prev));
      if (sentImageIds.size > 0) {
        const remainingImages: ComposerImageDraft[] = [];
        for (const img of attachedImagesRef.current) {
          if (sentImageIds.has(img.id)) {
            revokeImageDraft(img);
          } else {
            remainingImages.push(img);
          }
        }
        attachedImagesRef.current = remainingImages;
        setAttachedImages(remainingImages);
      }
      if (sentFileIds.size > 0) {
        const remainingFiles = attachedFilesRef.current.filter((f) => !sentFileIds.has(f.id));
        attachedFilesRef.current = remainingFiles;
        setAttachedFiles(remainingFiles);
      }
      setFilePickerOpen(false);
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
    } finally {
      if (!unmountedRef.current && activeRoomIdRef.current === targetRoomId) {
        sendingRef.current = false;
        setSending(false);
      }
    }
  };

  const composerKeyboard = useChatComposerKeyboard({
    canSubmit: !isArchived && !writesDisabled && !sending && !processingImages && hasSendableContent,
    onSubmit: () => void handleSend(),
  });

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
      setBannerError(res.error ?? t("feed.banner.errAction", { kind }));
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
                    ? t("feed.banner.completedTitle")
                    : workroom.pause_reason === "hard_fuse"
                      ? t("feed.banner.hardFuseTitle", {
                          current: workroom.autonomous_turns_since_owner,
                          max: workroom.max_autonomous_turns,
                        })
                      : workroom.pause_reason === "owner_paused"
                        ? t("feed.banner.pausedTitle")
                        : workroom.pause_reason === "readonly_mode"
                          ? t("feed.banner.readOnlyTitle")
                          : t("feed.banner.needsBossTitle")}
                </div>
                {workroom.completion_summary ? (
                  <p className="text-[11px] text-fg-secondary mt-0.5 leading-relaxed">
                    {workroom.completion_summary}
                  </p>
                ) : workroom.pause_reason === "hard_fuse" ? (
                  <p className="text-[11px] text-fg-secondary mt-0.5">
                    {t("feed.banner.hardFuseDesc")}
                  </p>
                ) : (
                  <p className="text-[11px] text-fg-secondary mt-0.5">
                    {t("feed.banner.defaultDesc")}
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
                  title={t("feed.banner.acknowledgeTitle")}
                  className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1.5 text-xs font-medium text-fg disabled:opacity-50 transition"
                >
                  {bannerBusy === "acknowledge" ? (
                    <Loader2 className="h-3 w-3 animate-spin" />
                  ) : (
                    <Check className="h-3 w-3" />
                  )}
                  <span>{t("feed.banner.acknowledge")}</span>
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
                  <span>{t("feed.banner.continue")}</span>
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
                <span>{t("workroom.action.archive")}</span>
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
              <div className="text-xs font-semibold text-fg">{t("feed.banner.archivedTitle")}</div>
              <p className="text-[11px] text-fg-muted mt-0.5">{t("feed.banner.archivedDesc")}</p>
            </div>
          </div>
          <button
            type="button"
            data-testid="workroom-unarchive-btn"
            disabled={bannerBusy !== null || writesDisabled}
            onClick={() => void handleBannerAction("unarchive")}
            title={t("feed.banner.unarchiveTitle")}
            className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1.5 text-xs font-medium text-fg disabled:opacity-50 transition shrink-0"
          >
            {bannerBusy === "unarchive" ? (
              <Loader2 className="h-3 w-3 animate-spin" />
            ) : (
              <RotateCcw className="h-3 w-3" />
            )}
            <span>{t("workroom.action.unarchive")}</span>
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
            aria-label={t("feed.banner.dismissErrorAria")}
            className="h-5 w-5 inline-flex items-center justify-center rounded hover:bg-hover shrink-0"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {/* Message Timeline + Floating Jump Controls */}
      <div className="relative flex-1 min-h-0 flex flex-col">
        <div
          ref={timelineRef}
          data-testid="room-feed-timeline"
          onScroll={handleTimelineScroll}
          onWheel={handleUserScrollInterrupt}
          onTouchStart={handleUserScrollInterrupt}
          onTouchMove={handleUserScrollInterrupt}
          className="flex-1 overflow-y-auto p-4 pb-14 flex flex-col gap-3 min-h-0"
        >
          {hasMore && onLoadMore && (
            <div className="flex justify-center">
              <button
                type="button"
                disabled={loadingMore}
                onClick={handleLoadMoreClick}
                className="inline-flex items-center gap-1.5 rounded-full border border-line bg-surface hover:bg-hover px-3 py-1 text-[11px] text-fg-secondary disabled:opacity-50 transition"
              >
                {loadingMore && <Loader2 className="h-3 w-3 animate-spin" />}
                <span>{t("feed.loadOlder")}</span>
              </button>
            </div>
          )}

          {messages.length === 0 ? (
            <div className="flex-1 flex flex-col items-center justify-center py-12 text-center gap-1.5">
              <p className="text-xs font-medium text-fg-secondary">{t("feed.emptyTitle")}</p>
              <p className="text-[11px] text-fg-muted max-w-sm">
                {t("feed.emptyDesc", {
                  target: workroom.lead_coworker_id
                    ? `@${workroom.lead_coworker_id}`
                    : t("feed.emptyTargetTeam"),
                })}
              </p>
            </div>
          ) : (
            messages.map((msg) => {
              if (msg.kind === "context_refresh") {
                const expanded = Boolean(expandedRefreshes[msg.id]);
                const sender = resolveSenderLabel(msg, workroom, locale);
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
                        <span>{t("feed.contextRefreshed")}</span>
                        <span className="text-fg-muted font-normal truncate">
                          · {sender.label}
                        </span>
                      </div>
                      <div className="flex items-center gap-1.5 text-[10.5px] text-fg-muted shrink-0">
                        <span>{formatRelativeTime(msg.created_at, Date.now(), locale)}</span>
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
                          markdown={msg.body_md || t("feed.noHandoffSummary")}
                          projectPath={primaryPath}
                          onOpenFileLink={onOpenFileLink ?? (() => {})}
                        />
                      </div>
                    )}
                  </div>
                );
              }

              const sender = resolveSenderLabel(msg, workroom, locale);
              const senderToken = getCoworkerColorToken(sender.color, msg.sender_id);
              const kindBadge = kindBadgeLabel(msg.kind, locale);
              const deliveryStatus = getMessageDeliveryStatus(msg, workroom, locale);
              const referencedMsg = msg.ref_msg_id
                ? messagesById.get(msg.ref_msg_id)
                : undefined;
              const isOwner = msg.sender_type === "owner";
              const isToOwner = isMessageAddressedToOwner(msg);
              const isJumpHighlighted = highlightedOwnerMsgId === msg.id;

              const cardToneClass = isOwner
                ? "border-accent-line bg-accent-subtle/30"
                : isToOwner
                  ? msg.kind === "escalation"
                    ? "border-warning-line border-l-[3px] border-l-warning-solid bg-warning-subtle/35"
                    : msg.kind === "completion"
                      ? "border-success-line border-l-[3px] border-l-success-solid bg-success-subtle/35"
                      : "border-info-line border-l-[3px] border-l-info-solid bg-info-subtle/30"
                  : "border-line bg-surface";

              const jumpHighlightClass = isJumpHighlighted
                ? msg.kind === "escalation"
                  ? "ring-2 ring-warning-solid/80 ring-offset-1 ring-offset-canvas"
                  : msg.kind === "completion"
                    ? "ring-2 ring-success-solid/80 ring-offset-1 ring-offset-canvas"
                    : "ring-2 ring-info-solid/80 ring-offset-1 ring-offset-canvas"
                : "";

              const leadToYouToneClass =
                msg.kind === "escalation"
                  ? "border-warning-line bg-warning-subtle text-warning"
                  : msg.kind === "completion"
                    ? "border-success-line bg-success-subtle text-success"
                    : "border-info-line bg-info-subtle text-info";

              return (
                <article
                  key={msg.id}
                  ref={(node) => {
                    if (node) {
                      msgNodeRefs.current.set(msg.id, node);
                    } else {
                      msgNodeRefs.current.delete(msg.id);
                    }
                  }}
                  data-testid={`workroom-message-${msg.id}`}
                  data-workroom-msg-id={msg.id}
                  data-addressed-to-owner={isToOwner ? "true" : undefined}
                  className={`rounded-xl border p-3.5 flex flex-col gap-2 transition-shadow ${cardToneClass} ${jumpHighlightClass}`}
                >
                  {/* From -> To Header */}
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-1.5 min-w-0">
                      <span
                        className={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[11px] font-semibold ${senderToken.badge}`}
                      >
                        {sender.isLead && <Star className="h-2.5 w-2.5 fill-current" />}
                        <span>
                          {sender.avatar || getCoworkerInitials(sender.label, msg.sender_id)}
                        </span>
                        <span>{sender.label}</span>
                      </span>

                      <ArrowRight className="h-3 w-3 text-fg-faint shrink-0" />

                      <div className="flex flex-wrap items-center gap-1">
                        {((msg.recipients && msg.recipients.length > 0)
                          ? msg.recipients
                          : ["all"]
                        ).map((r, idx) => {
                          const formatted = formatRecipientBadge(r, workroom);
                          const isOwnerRecipient = isOwnerRecipientToken(r);
                          const ownerPillClass =
                            msg.kind === "escalation"
                              ? "border-warning-line bg-warning-subtle text-warning font-semibold"
                              : msg.kind === "completion"
                                ? "border-success-line bg-success-subtle text-success font-semibold"
                                : "border-info-line bg-info-subtle text-info font-semibold";
                          return (
                            <span
                              key={`${r}-${idx}`}
                              data-recipient={isOwnerRecipient ? "owner" : undefined}
                              className={`inline-flex items-center gap-0.5 rounded-md border px-1.5 py-0.5 font-mono text-[10.5px] ${
                                isOwnerRecipient
                                  ? ownerPillClass
                                  : "border-line-subtle bg-surface-subtle text-fg-secondary"
                              }`}
                            >
                              {formatted.isLead && (
                                <Star className="h-2.5 w-2.5 text-accent-text fill-current" />
                              )}
                              <span>{formatted.label}</span>
                            </span>
                          );
                        })}
                      </div>

                      {isToOwner && sender.isLead && (
                        <span
                          data-testid={`lead-to-owner-badge-${msg.id}`}
                          className={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[10px] font-semibold ${leadToYouToneClass}`}
                        >
                          <Star className="h-2.5 w-2.5 fill-current" />
                          <span>{t("feed.leadToYou")}</span>
                        </span>
                      )}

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
                        {formatRelativeTime(msg.created_at, Date.now(), locale)}
                      </span>
                      {!isArchived && (
                        <button
                          type="button"
                          onClick={() => handleQuoteForward(msg)}
                          title={t("feed.quoteForwardTitle")}
                          className="inline-flex items-center gap-1 rounded-md border border-line-subtle bg-canvas hover:bg-hover px-1.5 py-0.5 text-[10.5px] text-fg-muted hover:text-fg transition"
                        >
                          <CornerUpRight className="h-3 w-3" />
                          <span>{t("feed.quoteForward")}</span>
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
                          ? ` · ${resolveSenderLabel(referencedMsg, workroom, locale).label}`
                          : ""}
                      </div>
                      {referencedMsg && (
                        <p className="line-clamp-2 text-fg-muted mt-0.5">
                          {referencedMsg.body_md}
                        </p>
                      )}
                    </div>
                  )}

                  {/* Markdown Body (omitted for pure-attachment messages) */}
                  {msg.body_md.trim().length > 0 && (
                    <div className="text-xs text-fg leading-relaxed">
                      <MarkdownContent
                        markdown={msg.body_md}
                        projectPath={primaryPath}
                        onOpenFileLink={onOpenFileLink ?? (() => {})}
                      />
                    </div>
                  )}

                  {/* Lightweight Message Attachments (never depends on data_base64) */}
                  {msg.attachments && msg.attachments.length > 0 && (
                    <div
                      data-testid={`workroom-msg-attachments-${msg.id}`}
                      aria-label={t("feed.attachmentsAria")}
                      className="flex flex-wrap items-center gap-1.5"
                    >
                      {msg.attachments.map((att, attIdx) => {
                        if (att.type === "image") {
                          const label = att.name?.trim() || t("feed.attachmentImageFallback");
                          const sizeText =
                            typeof att.size_bytes === "number" && att.size_bytes > 0
                              ? formatAttachmentBytes(att.size_bytes)
                              : "";
                          return (
                            <span
                              key={`img-${attIdx}-${label}`}
                              data-testid={`workroom-msg-image-${msg.id}-${attIdx}`}
                              className="inline-flex items-center gap-1.5 rounded-lg border border-line bg-elevated px-2 py-1 text-[11px] text-fg-secondary max-w-[240px]"
                              title={sizeText ? `${label} (${sizeText})` : label}
                            >
                              <ImageIcon className="h-3.5 w-3.5 text-fg-muted shrink-0" />
                              <span className="truncate font-medium text-fg">{label}</span>
                              {sizeText && (
                                <span className="text-[10px] text-fg-muted tabular-nums shrink-0">
                                  {sizeText}
                                </span>
                              )}
                            </span>
                          );
                        }
                        if (att.type === "project_file") {
                          const lineLabel =
                            att.start_line && att.start_line > 0
                              ? att.end_line && att.end_line > att.start_line
                                ? `:L${att.start_line}-L${att.end_line}`
                                : `:L${att.start_line}`
                              : "";
                          return (
                            <button
                              key={`file-${attIdx}-${att.path}`}
                              type="button"
                              data-testid={`workroom-msg-file-${msg.id}-${attIdx}`}
                              onClick={() =>
                                onOpenFileLink?.({
                                  path: att.path,
                                  startLine: att.start_line,
                                  endLine: att.end_line,
                                })
                              }
                              title={t("feed.openAttachedFileTitle", {
                                path: `${att.path}${lineLabel}`,
                              })}
                              className="inline-flex items-center gap-1 rounded-lg border border-accent-line bg-accent-subtle hover:opacity-90 px-2 py-1 font-mono text-[11px] text-accent-text max-w-[260px] transition"
                            >
                              <FileCode2 className="h-3.5 w-3.5 shrink-0" />
                              <span className="truncate">
                                @{att.path}
                                {lineLabel && <span className="opacity-80">{lineLabel}</span>}
                              </span>
                            </button>
                          );
                        }
                        return null;
                      })}
                    </div>
                  )}
                </article>
              );
            })
          )}
        </div>

        {/* Floating @owner Jump Navigation & Jump-to-Latest Pill Bar */}
        {(ownerMessageIds.length > 0 || showJumpBottom) && (
          <div className="pointer-events-none absolute inset-x-3 bottom-3 z-10 flex items-center justify-end gap-2">
            {ownerMessageIds.length > 0 && (
              <div
                data-testid="owner-jump-nav"
                role="group"
                aria-label={t("feed.ownerJumpAria")}
                className="pointer-events-auto inline-flex items-center gap-0.5 rounded-full border border-info-line bg-elevated/95 backdrop-blur px-2 py-1 text-[11px] font-medium text-fg shadow-lg"
              >
                <span className="font-mono text-[10.5px] text-info pl-1 pr-1">@owner</span>
                <span
                  data-testid="owner-jump-counter"
                  className="tabular-nums text-[11px] text-fg-secondary px-1 min-w-[2.5rem] text-center"
                >
                  {activeOwnerIndex >= 0
                    ? `${activeOwnerIndex + 1} / ${ownerMessageIds.length}`
                    : `– / ${ownerMessageIds.length}`}
                </span>
                <button
                  type="button"
                  data-testid="owner-jump-prev"
                  onClick={() => jumpToOwnerMessage("prev")}
                  aria-label={t("feed.ownerJumpPrev")}
                  title={t("feed.ownerJumpPrev")}
                  className="h-6 w-6 inline-flex items-center justify-center rounded-full hover:bg-hover text-fg-secondary hover:text-fg transition"
                >
                  <ChevronUp className="h-3.5 w-3.5" />
                </button>
                <button
                  type="button"
                  data-testid="owner-jump-next"
                  onClick={() => jumpToOwnerMessage("next")}
                  aria-label={t("feed.ownerJumpNext")}
                  title={t("feed.ownerJumpNext")}
                  className="h-6 w-6 inline-flex items-center justify-center rounded-full hover:bg-hover text-fg-secondary hover:text-fg transition"
                >
                  <ChevronDown className="h-3.5 w-3.5" />
                </button>
              </div>
            )}

            {showJumpBottom && (
              <button
                type="button"
                data-testid="feed-jump-bottom-btn"
                onClick={() => scrollToBottom("smooth", true)}
                aria-label={t("feed.jumpLatestAria")}
                title={t("feed.jumpLatestAria")}
                className="pointer-events-auto inline-flex items-center gap-1 rounded-full border border-line bg-elevated/95 backdrop-blur px-3 py-1.5 text-[11px] font-medium text-fg shadow-lg hover:bg-active transition"
              >
                <ArrowDown className="h-3.5 w-3.5" />
                <span>{t("feed.jumpLatest")}</span>
              </button>
            )}
          </div>
        )}
      </div>

      {/* Bottom Composer */}
      <div
        className={`border-t border-line-subtle bg-surface p-3 flex flex-col gap-2 transition ${
          dragActive ? "ring-2 ring-inset ring-accent bg-accent-subtle" : ""
        }`}
        onDragOver={(e) => {
          if (
            isArchived ||
            writesDisabled ||
            sending ||
            !Array.from(e.dataTransfer.types).includes("Files")
          ) {
            return;
          }
          e.preventDefault();
          e.dataTransfer.dropEffect = "copy";
          if (!dragActive) setDragActive(true);
        }}
        onDragLeave={(e) => {
          if (!dragActive) return;
          if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
            setDragActive(false);
          }
        }}
        onDrop={(e) => {
          if (
            isArchived ||
            writesDisabled ||
            sending ||
            !Array.from(e.dataTransfer.types).includes("Files")
          ) {
            return;
          }
          e.preventDefault();
          setDragActive(false);
          const dropped = Array.from(e.dataTransfer.files).filter((f) =>
            f.type.startsWith("image/")
          );
          if (dropped.length > 0) {
            void addImageFiles(dropped);
          } else {
            setError(t("chat.view.errOnlyImagesDrop"));
          }
        }}
      >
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
                {t("feed.quoting", { id: quotedMsg.id })}
              </span>{" "}
              · {quotedMsg.body_md.slice(0, 100)}
            </div>
            <button
              type="button"
              onClick={() => setQuotedMsg(null)}
              aria-label={t("feed.clearQuoteAria")}
              className="h-5 w-5 inline-flex items-center justify-center rounded text-fg-muted hover:text-fg shrink-0"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </div>
        )}

        {/* Recipient Selector */}
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-[11px] font-medium text-fg-muted">{t("feed.toLabel")}</span>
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
              {t("feed.routedFromMention")}
            </span>
          )}
        </div>

        {busyTargetedMembers.length > 0 && (
          <div
            data-testid="composer-busy-queue-hint"
            className="rounded-lg border border-warning-line bg-warning-subtle/70 px-2.5 py-1.5 text-[11px] text-warning"
          >
            {busyTargetedMembers.length === 1
              ? t("feed.queuedDeliverySingle", {
                  members: busyTargetedMembers.map((m) => `@${m.coworker_id}`).join(", "),
                  status:
                    busyTargetedMembers[0]?.status === "waiting_input"
                      ? t("feed.memberStatusWaiting")
                      : t("feed.memberStatusRunning"),
                })
              : t("feed.queuedDeliveryMulti", {
                  members: busyTargetedMembers.map((m) => `@${m.coworker_id}`).join(", "),
                })}
          </div>
        )}

        {dragActive && (
          <div className="rounded-lg border border-dashed border-accent-line bg-accent-subtle/60 px-2.5 py-1 text-[11px] font-medium text-accent-text">
            {t("feed.dropImagesHint")}
          </div>
        )}

        <ComposerAttachmentBar
          images={attachedImages}
          files={attachedFiles}
          disabled={sending}
          onRemoveImage={removeAttachedImage}
          onRemoveFile={removeAttachedFile}
        />

        <input
          ref={imageInputRef}
          type="file"
          data-testid="feed-image-input"
          accept={ALLOWED_IMAGE_MIMES.join(",")}
          multiple
          className="hidden"
          onChange={(e) => {
            if (e.target.files && e.target.files.length > 0) {
              void addImageFiles(e.target.files);
            }
            e.target.value = "";
          }}
        />

        {/* Input & Send */}
        <div className="relative flex items-end gap-1.5 sm:gap-2">
          {filePickerOpen && primaryPath && !isArchived && !writesDisabled && (
            <FeedFilePickerPopover
              client={client}
              machineId={machineId}
              projectPath={primaryPath}
              attachedPaths={attachedFilePathSet}
              onSelect={addProjectFile}
              onClose={() => {
                setFilePickerOpen(false);
                requestAnimationFrame(() => textareaRef.current?.focus());
              }}
            />
          )}

          <button
            type="button"
            data-testid="feed-attach-image-btn"
            disabled={
              isArchived ||
              writesDisabled ||
              sending ||
              processingImages ||
              attachedImages.length >= MAX_PROMPT_IMAGES
            }
            onClick={() => imageInputRef.current?.click()}
            title={t("chat.view.attachImageCount", {
              count: attachedImages.length,
              max: MAX_PROMPT_IMAGES,
            })}
            aria-label={t("chat.view.attachImageAria")}
            className="h-9 w-8 sm:w-9 shrink-0 inline-flex items-center justify-center rounded-xl border border-line bg-surface-subtle hover:bg-hover text-fg-muted hover:text-fg disabled:opacity-40 transition"
          >
            {processingImages ? (
              <Loader2 className="h-4 w-4 animate-spin" />
            ) : (
              <ImagePlus className="h-4 w-4" />
            )}
          </button>

          <button
            type="button"
            data-testid="feed-attach-file-btn"
            disabled={
              !primaryPath ||
              isArchived ||
              writesDisabled ||
              sending ||
              attachedFiles.length >= MAX_PROMPT_FILES
            }
            onClick={() => setFilePickerOpen((v) => !v)}
            title={
              !primaryPath
                ? t("feed.attachFileNoWorkspace")
                : t("chat.view.mentionFileCount", {
                    count: attachedFiles.length,
                    max: MAX_PROMPT_FILES,
                  })
            }
            aria-label={t("chat.view.attachFileAria")}
            className={`h-9 w-8 sm:w-9 shrink-0 inline-flex items-center justify-center rounded-xl border text-fg-muted hover:text-fg disabled:opacity-40 transition ${
              filePickerOpen
                ? "border-accent-line bg-accent-subtle text-accent-text"
                : "border-line bg-surface-subtle hover:bg-hover"
            }`}
          >
            <AtSign className="h-4 w-4" />
          </button>

          <textarea
            ref={textareaRef}
            aria-label={t("feed.inputAria")}
            disabled={isArchived || writesDisabled || sending}
            value={draftBody}
            onChange={(e) => setDraftBody(e.target.value)}
            onPaste={(e) => {
              if (isArchived || writesDisabled || sending) return;
              const pasted = Array.from(e.clipboardData?.files ?? []).filter((f) =>
                f.type.startsWith("image/")
              );
              if (pasted.length > 0) {
                e.preventDefault();
                void addImageFiles(pasted);
              }
            }}
            onCompositionStart={composerKeyboard.onCompositionStart}
            onCompositionEnd={composerKeyboard.onCompositionEnd}
            onBlur={composerKeyboard.onBlur}
            onKeyDown={composerKeyboard.onKeyDown}
            rows={2}
            placeholder={
              isArchived ? t("feed.placeholderArchived") : t("feed.placeholderActive")
            }
            className="flex-1 min-w-0 rounded-xl border border-line bg-input px-3 py-2 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line resize-none disabled:opacity-60"
          />
          <button
            type="button"
            disabled={isArchived || writesDisabled || sending || processingImages || !hasSendableContent}
            onClick={() => void handleSend()}
            title={t("feed.sendTitle")}
            className="inline-flex items-center gap-1.5 rounded-xl bg-accent hover:bg-accent-hover px-3.5 py-2 text-xs font-medium text-accent-fg disabled:opacity-50 transition shrink-0"
          >
            {sending ? (
              <Loader2 className="h-3.5 w-3.5 animate-spin" />
            ) : (
              <Send className="h-3.5 w-3.5" />
            )}
            <span>{t("common.send")}</span>
          </button>
        </div>
      </div>
    </div>
  );
}
