import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ArrowDown, ChevronDown, ChevronUp, Loader2 } from "lucide-react";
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
import { useChatComposerKeyboard } from "../../utils/composerKeyboard.js";
import { dispatchSignedCoworkerAction } from "./coworkerUtils.js";
import {
  getDefaultComposerRecipients,
  getPrimaryWorkspacePath,
  getQuoteForwardRecipients,
  reconcileComposerRecipients,
  resolveComposerRecipients,
  shouldShowWorkroomActionBanner,
} from "./roomFeedHelpers.js";
import { useRoomFeedScrollNavigation } from "./useRoomFeedScrollNavigation.js";
import { RoomFeedBanners, type WorkroomBannerActionKind } from "./RoomFeedBanners.js";
import { RoomFeedMessageCard } from "./RoomFeedMessageCard.js";
import { RoomFeedComposer } from "./RoomFeedComposer.js";
import { useTranslation } from "../../i18n/index.js";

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
  const [sending, setSending] = useState(false);
  const sendingRef = useRef(false);
  const [bannerBusy, setBannerBusy] = useState<WorkroomBannerActionKind | null>(null);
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

  const {
    timelineRef,
    msgNodeRefs,
    showJumpBottom,
    activeOwnerIndex,
    highlightedOwnerMsgId,
    ownerMessageIds,
    scrollToBottom,
    markPendingOwnSendScroll,
    handleTimelineScroll,
    handleUserScrollInterrupt,
    handleLoadMoreClick,
    jumpToOwnerMessage,
  } = useRoomFeedScrollNavigation({
    roomId: workroom.id,
    messages,
    loadingMore,
    onLoadMore,
  });

  useEffect(() => {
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

  const registerMessageNode = useCallback((msgId: number, node: HTMLElement | null) => {
    if (node) {
      msgNodeRefs.current.set(msgId, node);
    } else {
      msgNodeRefs.current.delete(msgId);
    }
  }, [msgNodeRefs]);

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
    if (!body || isArchived || writesDisabled || sendingRef.current) return;
    const targetRoomId = workroom.id;
    sendingRef.current = true;
    setSending(true);
    setError("");
    try {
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
      if (res.locked) return;
      if (!res.ok) {
        setError(res.error ?? t("feed.errSendMessage"));
        return;
      }
      markPendingOwnSendScroll();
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
    } finally {
      if (!unmountedRef.current && activeRoomIdRef.current === targetRoomId) {
        sendingRef.current = false;
        setSending(false);
      }
    }
  };

  const composerKeyboard = useChatComposerKeyboard({
    canSubmit: !isArchived && !writesDisabled && !sending && draftBody.trim().length > 0,
    onSubmit: () => void handleSend(),
  });

  const handleBannerAction = async (kind: WorkroomBannerActionKind) => {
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

  return (
    <div className="flex flex-col h-full min-h-0 bg-canvas rounded-2xl border border-line overflow-hidden">
      <RoomFeedBanners
        workroom={workroom}
        showActionBanner={showActionBanner}
        isArchived={isArchived}
        writesDisabled={writesDisabled}
        bannerBusy={bannerBusy}
        bannerError={bannerError}
        t={t}
        onBannerAction={(kind) => void handleBannerAction(kind)}
        onDismissBannerError={() => setBannerError("")}
      />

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
            messages.map((msg) => (
              <RoomFeedMessageCard
                key={msg.id}
                msg={msg}
                workroom={workroom}
                primaryPath={primaryPath}
                isArchived={isArchived}
                expanded={Boolean(expandedRefreshes[msg.id])}
                referencedMsg={msg.ref_msg_id ? messagesById.get(msg.ref_msg_id) : undefined}
                isJumpHighlighted={highlightedOwnerMsgId === msg.id}
                locale={locale}
                t={t}
                onToggleRefreshMarker={toggleRefreshMarker}
                onQuoteForward={handleQuoteForward}
                onOpenFileLink={onOpenFileLink}
                registerMessageNode={registerMessageNode}
              />
            ))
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

      <RoomFeedComposer
        workroom={workroom}
        isArchived={isArchived}
        writesDisabled={writesDisabled}
        sending={sending}
        error={error}
        quotedMsg={quotedMsg}
        draftBody={draftBody}
        effectiveRecipients={effectiveRecipients}
        recipientsFromMention={recipientsFromMention}
        busyTargetedMembers={busyTargetedMembers}
        composerKeyboard={composerKeyboard}
        t={t}
        onDraftBodyChange={setDraftBody}
        onClearQuote={() => setQuotedMsg(null)}
        onToggleRecipient={toggleRecipient}
        onSend={() => void handleSend()}
      />
    </div>
  );
}
