import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import {
  ArrowUp,
  AtSign,
  History,
  ImagePlus,
  Loader2,
  RotateCcw,
  Slash,
} from "lucide-react";
import {
  ActionCancelQueuedPrompt,
  ActionDismissError,
  ActionInsertQueuedPrompt,
  EventSessionQueueUpdated,
  type HydraClient,
  type ContentMessage,
  type FileTreeEntry,
  type ForkSessionResponse,
  type InteractionRequestedEvent,
  type InteractionResolvedEvent,
  type MachineInfo,
  type ParsedFileLink,
  type RewindSessionResponse,
  type SendPromptResponse,
  type SessionConfigState,
  type SessionLiveState,
  type SessionLiveUpdateEvent,
  type SessionQueueUpdatedEvent,
  type SessionSummary,
  type SlashCommand,
  type VaultKeyManager,
} from "@hydra/protocol";
import { FileViewerModal } from "../components/FileViewerModal.js";
import { GitDiffModal } from "../components/GitDiffModal.js";
import {
  RewindSessionModal,
  type RewindConfirmOptions,
} from "../components/RewindSessionModal.js";
import { extractTurnJumpItems } from "../components/TurnJumpRail.js";
import { SessionChatHeader } from "../components/chat/SessionChatHeader.js";
import { LocalTmuxDrawer } from "../components/chat/LocalTmuxDrawer.js";
import { SessionMessageList } from "../components/chat/SessionMessageList.js";
import {
  ComposerControlStrip,
  type ConfigUpdatePatch,
} from "../components/ComposerControlStrip.js";
import {
  InteractionCard,
  type InteractionAnswerPayload,
} from "../components/InteractionCard.js";
import { ComposerAttachmentBar } from "../components/ComposerAttachmentBar.js";
import {
  FileMentionPopover,
  type FileMentionPopoverHandle,
} from "../components/FileMentionPopover.js";
import {
  SlashCommandPopover,
  type SlashCommandPopoverHandle,
} from "../components/SlashCommandPopover.js";
import {
  detectActiveFileMention,
  removeMentionToken,
  type ActiveFileMention,
} from "../utils/fileMention.js";
import { useChatComposerKeyboard } from "../utils/composerKeyboard.js";
import {
  applySlashCommand,
  detectActiveSlashTrigger,
  type ActiveSlashTrigger,
} from "../utils/slashCommand.js";
import {
  ALLOWED_IMAGE_MIMES,
  MAX_PROMPT_FILES,
  MAX_PROMPT_IMAGES,
  MAX_TOTAL_IMAGE_BYTES,
  fileDraftKey,
  processImageFile,
  revokeImageDraft,
  revokeImageDrafts,
  toProtocolAttachments,
  type ComposerFileDraft,
  type ComposerImageDraft,
} from "../utils/imageAttachment.js";
import { sessionCompositeKey } from "./sorting.js";
import { computeStallState } from "../utils/stallDetection.js";
import {
  ABORT_SAFETY_TIMEOUT_MS,
  IDLE_ABORT_STATE,
  beginAbortState,
  isAbortingSession,
  reconcileAbortState,
  shouldSuppressLiveUpdateWhileAborting,
  type AbortState,
} from "../utils/abortControl.js";
import {
  appendOptimisticUserMessage,
  countUserMessages,
  formatOptimisticUserMarkdown,
  maxMessageSeq,
  reconcileOptimisticUserMessages,
  type OptimisticUserMessage,
} from "../utils/optimisticMessages.js";
import { SessionAlertBanners } from "../components/SessionAlertBanners.js";
import {
  applyDismissError,
  applyInteractionRequestedEvent,
  applyInteractionResolvedEvent,
  applyLiveStateRPC,
  applyLiveUpdateEvent,
  applyOptimisticAbort,
  applyOptimisticInteractionResolved,
  createInitialLiveProjectionState,
  isAbnormalOutcome,
  isLiveStateRPCFresh,
  isTerminalProjectionStatus,
  reconcileSummaryStatus,
  selectDisplayTail,
  type LiveProjectionState,
} from "../lib/conversationProjection.js";
import { QueuedPromptsDock } from "../components/QueuedPromptsDock.js";
import { useTranslation } from "../i18n/index.js";
import {
  EMPTY_PROMPT_QUEUE_STATE,
  applyQueueActionResponse,
  applyQueueFromLiveState,
  applyQueueUpdatedEvent,
  applySendPromptQueueResponse,
  beginLiveStateQueueSync,
  beginMutationQueueSync,
  commitLiveStateQueueSync,
  commitMutationQueueSync,
  createPromptQueueSyncCursor,
  executeSignedQueuedPromptAction,
  getComposerQueuePresentation,
  matchesQueueEventSession,
  recordQueueEventSync,
  resetPromptQueueSync,
  type PromptQueueState,
  type PromptQueueSyncCursor,
} from "../utils/promptQueue.js";

const BOTTOM_STICKY_PX = 100;
export const SMOOTH_SCROLL_LOCK_MS = 1000;

export function reconcileChatBottomScrollState(params: {
  scrollHeight: number;
  scrollTop: number;
  clientHeight: number;
  nowMs: number;
  programmaticBottomScrollUntil: number;
  stickyPx?: number;
}): {
  nearBottom: boolean;
  nextLockUntil: number;
  nextIsNearBottom: boolean | null;
  nextShowJumpLatest: boolean | null;
} {
  const stickyPx = params.stickyPx ?? BOTTOM_STICKY_PX;
  const distanceFromBottom = params.scrollHeight - params.scrollTop - params.clientHeight;
  const nearBottom = distanceFromBottom <= stickyPx;
  const bottomScrollLocked = params.nowMs < params.programmaticBottomScrollUntil;
  if (nearBottom) {
    return {
      nearBottom: true,
      nextLockUntil: 0,
      nextIsNearBottom: true,
      nextShowJumpLatest: false,
    };
  }
  if (bottomScrollLocked) {
    return {
      nearBottom: false,
      nextLockUntil: params.programmaticBottomScrollUntil,
      nextIsNearBottom: null,
      nextShowJumpLatest: null,
    };
  }
  return {
    nearBottom: false,
    nextLockUntil: 0,
    nextIsNearBottom: false,
    nextShowJumpLatest: params.scrollHeight > params.clientHeight + stickyPx,
  };
}

export {
  OptimisticUserMessageBubble,
  LiveStreamTail,
  type OptimisticUserMessageBubbleProps,
  type LiveStreamTailProps,
} from "../components/chat/SessionMessageList.js";

export interface ExternalFileAttachmentRequest {
  id: number;
  path: string;
  startLine?: number;
  endLine?: number;
}

interface Props {
  client: HydraClient;
  vault: VaultKeyManager;
  session: SessionSummary;
  machine?: MachineInfo | null;
  pinnedSessions: SessionSummary[];
  embeddedInTab?: boolean;
  hideAbortButton?: boolean;
  hidePinButton?: boolean;
  onBack: () => void;
  onSelectSession: (s: SessionSummary) => void;
  onTogglePin: (s: SessionSummary) => void;
  onDismissError?: (s: SessionSummary) => Promise<string | null> | void;
  onRequestUnlock: () => void;
  onSessionChanged: () => void;
  onSessionRebound?: (oldSessionKey: string, nextSummary: SessionSummary) => void;
  syncGeneration?: number;
  onOpenFileLinkTab?: (link: ParsedFileLink) => void;
  onOpenFilesPanel?: () => void;
  onOpenDiffTab?: () => void;
  pendingExternalFile?: ExternalFileAttachmentRequest | null;
  onConsumeExternalFile?: () => void;
  onCustomSendPrompt?: (
    text: string
  ) => Promise<{ ok: boolean; error?: string; locked?: boolean }>;
  composerDisabled?: boolean;
  composerPlaceholder?: string;
}

function initialConfigFromSummary(s: SessionSummary): SessionConfigState {
  return {
    permission_mode: s.permission_mode === "full-access" ? "full-access" : "default",
    allow_full_access: false, // fail-closed until get_session_live_state confirms local policy
    current_model: s.model,
    available_models: [],
    current_effort: s.effort,
    available_efforts: [],
    current_agent_mode: s.agent_mode,
    available_agent_modes: [],
    runtime_active: s.control_mode === "native",
  };
}

export function projectSummaryStatus(effectiveStatus: string): SessionSummary["status"] {
  if (
    effectiveStatus === "running" ||
    effectiveStatus === "waiting_input" ||
    effectiveStatus === "error" ||
    effectiveStatus === "idle"
  ) {
    return effectiveStatus;
  }
  if (effectiveStatus === "cancelling" || effectiveStatus === "background_running") {
    return "running";
  }
  return "idle";
}

export function computeAutoMarkReadSeq(params: {
  session: Pick<SessionSummary, "has_unread" | "status" | "last_content_seq" | "last_read_seq">;
  summaryStatus: SessionSummary["status"];
  messages: readonly ContentMessage[];
}): number | null {
  const { session, summaryStatus, messages } = params;
  if (
    !session.has_unread ||
    session.status === "running" ||
    session.status === "waiting_input" ||
    summaryStatus === "running" ||
    summaryStatus === "waiting_input"
  ) {
    return null;
  }
  let lastAssistant: ContentMessage | undefined;
  for (let i = messages.length - 1; i >= 0; i -= 1) {
    if (!messages[i].pending && messages[i].role === "assistant") {
      lastAssistant = messages[i];
      break;
    }
  }
  if (!lastAssistant) return null;
  const targetSeq = Math.min(lastAssistant.seq, session.last_content_seq);
  if (targetSeq <= 0 || targetSeq <= session.last_read_seq) {
    return null;
  }
  return targetSeq;
}

export const COMPOSER_TEXTAREA_MAX_HEIGHT = 112;

export function syncComposerTextareaSize(
  el: Pick<HTMLTextAreaElement, "style" | "scrollHeight">,
  maxHeight = COMPOSER_TEXTAREA_MAX_HEIGHT
): { height: number; overflowing: boolean } {
  el.style.height = "auto";
  el.style.overflowY = "hidden";
  const contentHeight = el.scrollHeight;
  if (contentHeight <= 0) {
    return { height: 0, overflowing: false };
  }
  const overflowing = contentHeight > maxHeight;
  const height = Math.min(contentHeight, maxHeight);
  el.style.height = `${height}px`;
  el.style.overflowY = overflowing ? "auto" : "hidden";
  return { height, overflowing };
}

export function SessionChatView({
  client,
  vault,
  session,
  machine = null,
  pinnedSessions,
  embeddedInTab = false,
  hideAbortButton = false,
  hidePinButton = false,
  onBack,
  onSelectSession,
  onTogglePin,
  onDismissError,
  onRequestUnlock,
  onSessionChanged,
  onSessionRebound,
  syncGeneration = 0,
  onOpenFileLinkTab,
  onOpenFilesPanel,
  onOpenDiffTab,
  pendingExternalFile,
  onConsumeExternalFile,
  onCustomSendPrompt,
  composerDisabled = false,
  composerPlaceholder,
}: Props) {
  const { t, locale } = useTranslation();
  const sessionKey = sessionCompositeKey(session);
  const [messageState, setMessageState] = useState<{ key: string; list: ContentMessage[] }>({
    key: sessionKey,
    list: [],
  });
  const messages = messageState.key === sessionKey ? messageState.list : [];
  const messagesRef = useRef<ContentMessage[]>(messages);
  messagesRef.current = messages;
  const [optimisticUserMsgs, setOptimisticUserMsgs] = useState<OptimisticUserMessage[]>([]);
  const optimisticSeqRef = useRef(0);
  const visibleOptimisticUserMsgs = useMemo(
    () => reconcileOptimisticUserMessages(optimisticUserMsgs, sessionKey, messages),
    [optimisticUserMsgs, sessionKey, messages]
  );
  const [loadingMessages, setLoadingMessages] = useState(true);
  const [input, setInput] = useState("");
  const [sending, setSending] = useState(false);
  const sendingRef = useRef(false);
  const [configBusy, setConfigBusy] = useState(false);
  const [takeoverBusy, setTakeoverBusy] = useState(false);
  const [watchBusy, setWatchBusy] = useState(false);
  const [abortState, setAbortState] = useState<AbortState>(IDLE_ABORT_STATE);
  const abortStateRef = useRef<AbortState>(IDLE_ABORT_STATE);
  abortStateRef.current = abortState;
  const abortTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const abortReqSeqRef = useRef(0);
  const abortBusy = isAbortingSession(abortState, sessionKey);
  const [submittingInteractionId, setSubmittingInteractionId] = useState<string | null>(null);
  const [err, setErr] = useState("");
  const [fileModal, setFileModal] = useState<ParsedFileLink | { path?: string } | null>(null);
  const [showDiff, setShowDiff] = useState(false);
  const [rewindTarget, setRewindTarget] = useState<ContentMessage | null>(null);
  const [rewindBusy, setRewindBusy] = useState(false);
  const [rewindErr, setRewindErr] = useState("");
  const [forkBusySeq, setForkBusySeq] = useState<number | null>(null);
  const [pendingRewind, setPendingRewind] = useState<{ beforeSeq: number; prompt: string } | null>(
    null
  );
  const [undoRestoreCheckpointId, setUndoRestoreCheckpointId] = useState<string | null>(null);
  const [activeTurnSeq, setActiveTurnSeq] = useState<number | null>(null);
  const [highlightedTurnSeq, setHighlightedTurnSeq] = useState<number | null>(null);
  const highlightTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const userMsgRefs = useRef<Map<number, HTMLDivElement>>(new Map());

  // Multimodal image & project file attachments + @ mention state.
  const [attachedImages, setAttachedImages] = useState<ComposerImageDraft[]>([]);
  const [attachedFiles, setAttachedFiles] = useState<ComposerFileDraft[]>([]);
  const [processingImages, setProcessingImages] = useState(false);
  const [dragActive, setDragActive] = useState(false);
  const [activeMention, setActiveMention] = useState<ActiveFileMention | null>(null);
  const attachedImagesRef = useRef<ComposerImageDraft[]>([]);
  attachedImagesRef.current = attachedImages;
  const attachedFilesRef = useRef<ComposerFileDraft[]>([]);
  attachedFilesRef.current = attachedFiles;
  const activeSessionKeyRef = useRef<string>(sessionKey);
  activeSessionKeyRef.current = sessionKey;
  const attachmentGenRef = useRef<number>(0);
  const processingImagesCountRef = useRef<number>(0);
  const imageInputRef = useRef<HTMLInputElement | null>(null);
  const mentionPopoverRef = useRef<FileMentionPopoverHandle | null>(null);
  const lastConsumedExtFileIdRef = useRef<number>(0);

  // Live native interactive state (warm re-attach + real-time WSS events, revision-gated).
  const [liveConfig, setLiveConfig] = useState<SessionConfigState>(() =>
    initialConfigFromSummary(session)
  );
  const [projectionState, setProjectionState] = useState<{
    key: string;
    data: LiveProjectionState;
  }>(() => ({
    key: sessionKey,
    data: createInitialLiveProjectionState(session.status),
  }));
  const projection =
    projectionState.key === sessionKey
      ? projectionState.data
      : createInitialLiveProjectionState(session.status);
  const projectionRef = useRef<LiveProjectionState>(projection);
  projectionRef.current = projection;
  const liveWsEpochRef = useRef<number>(0);
  const sessionStatusRef = useRef<SessionSummary["status"]>(session.status);
  sessionStatusRef.current = session.status;

  const updateProjection = useCallback(
    (updater: (prev: LiveProjectionState) => LiveProjectionState) => {
      setProjectionState((curr) => {
        const base =
          curr.key === sessionKey
            ? curr.data
            : createInitialLiveProjectionState(sessionStatusRef.current);
        const next = updater(base);
        if (curr.key === sessionKey && next === base) {
          return curr;
        }
        return { key: sessionKey, data: next };
      });
    },
    [sessionKey]
  );

  const prevPropStatusRef = useRef<{ key: string; status: SessionSummary["status"] }>({
    key: sessionKey,
    status: session.status,
  });
  const effectiveStatus: string = projection.hasLiveStatus ? projection.status : session.status;
  const summaryStatus = projectSummaryStatus(effectiveStatus);
  const prevEffectiveStatusRef = useRef<{ key: string; status: string }>({
    key: sessionKey,
    status: effectiveStatus,
  });
  const effectiveSession = useMemo(
    () => (summaryStatus === session.status ? session : { ...session, status: summaryStatus }),
    [session, summaryStatus]
  );
  const pendingInteractions = projection.pendingInteractions;
  const [promptQueue, setPromptQueue] = useState<PromptQueueState>(EMPTY_PROMPT_QUEUE_STATE);
  const [queueBusyIds, setQueueBusyIds] = useState<Set<string>>(() => new Set());
  const queueBusyIdsRef = useRef<Set<string>>(new Set());
  const queueSyncRef = useRef<PromptQueueSyncCursor>(createPromptQueueSyncCursor());
  const liveActivity = projection.activity;
  const liveError = projection.lastError;
  const [dismissedErrorKey, setDismissedErrorKey] = useState("");
  const [dismissBusy, setDismissBusy] = useState(false);
  const [lastSignalAtSec, setLastSignalAtSec] = useState<number>(() =>
    session.status === "running"
      ? session.last_activity_at || session.running_since || Math.floor(Date.now() / 1000)
      : 0
  );
  const [nowSec, setNowSec] = useState<number>(() => Math.floor(Date.now() / 1000));
  const displayTail = useMemo(
    () => selectDisplayTail(messages, projection),
    [messages, projection]
  );
  const [availableCommands, setAvailableCommands] = useState<SlashCommand[]>([]);
  const [activeSlash, setActiveSlash] = useState<ActiveSlashTrigger | null>(null);
  const slashPopoverRef = useRef<SlashCommandPopoverHandle | null>(null);

  // Local terminal tmux compatibility (user's own personal tmux panes only).
  const hasLocalTmux = session.control_mode === "local_tmux" && Boolean(session.pane_id);
  const [showTmux, setShowTmux] = useState(false);

  // Smart scroll tracking: instant jump on initial load, smooth follow only when near bottom.
  const scrollContainerRef = useRef<HTMLDivElement | null>(null);
  const initialScrolledKeyRef = useRef<string>("");
  const isNearBottomRef = useRef<boolean>(true);
  const programmaticBottomScrollUntilRef = useRef<number>(0);
  const pendingOwnSendScrollRef = useRef<boolean>(false);
  const [showJumpLatest, setShowJumpLatest] = useState(false);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);

  const lastMarkedRef = useRef<string>("");
  const markInFlightRef = useRef<string>("");
  const reqSeqRef = useRef(0);
  const liveReqSeqRef = useRef(0);
  const retryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const unmountedRef = useRef(false);
  const onSessionChangedRef = useRef(onSessionChanged);
  onSessionChangedRef.current = onSessionChanged;
  const onOpenFileLinkTabRef = useRef(onOpenFileLinkTab);
  onOpenFileLinkTabRef.current = onOpenFileLinkTab;

  const handleOpenFileLink = useCallback((link: ParsedFileLink) => {
    if (onOpenFileLinkTabRef.current) {
      onOpenFileLinkTabRef.current(link);
    } else {
      setFileModal(link);
    }
  }, []);

  const scrollToBottom = useCallback(
    (behavior: ScrollBehavior = "instant", userTriggered = false) => {
      const el = scrollContainerRef.current;
      if (!el) return;
      if (behavior === "instant") {
        programmaticBottomScrollUntilRef.current = 0;
        el.scrollTop = el.scrollHeight;
        isNearBottomRef.current = true;
        setShowJumpLatest(false);
        return;
      }
      programmaticBottomScrollUntilRef.current = Date.now() + SMOOTH_SCROLL_LOCK_MS;
      if (userTriggered || isNearBottomRef.current) {
        isNearBottomRef.current = true;
        setShowJumpLatest(false);
      }
      el.scrollTo({ top: el.scrollHeight, behavior });
    },
    []
  );

  const handleUserScrollInterrupt = useCallback(
    (e?: React.WheelEvent<HTMLDivElement> | React.TouchEvent<HTMLDivElement>) => {
      if (e && "deltaX" in e && Math.abs(e.deltaX) > Math.abs(e.deltaY)) {
        return;
      }
      programmaticBottomScrollUntilRef.current = 0;
      pendingOwnSendScrollRef.current = false;
      const el = scrollContainerRef.current;
      if (!el) return;
      const distanceFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight;
      if (distanceFromBottom > BOTTOM_STICKY_PX) {
        isNearBottomRef.current = false;
        setShowJumpLatest(true);
      }
    },
    []
  );

  const turnJumpItems = useMemo(
    () => extractTurnJumpItems(messages, locale),
    [messages, locale]
  );

  const updateActiveTurnFromScroll = useCallback(() => {
    const container = scrollContainerRef.current;
    if (!container || turnJumpItems.length === 0) {
      setActiveTurnSeq(null);
      return;
    }
    const distanceFromBottom =
      container.scrollHeight - container.scrollTop - container.clientHeight;
    if (distanceFromBottom <= 24) {
      const lastSeq = turnJumpItems[turnJumpItems.length - 1].seq;
      setActiveTurnSeq((prev) => (prev === lastSeq ? prev : lastSeq));
      return;
    }
    const containerRect = container.getBoundingClientRect();
    const thresholdY = containerRect.top + 80;
    let activeSeq = turnJumpItems[0].seq;
    for (const turn of turnJumpItems) {
      const el = userMsgRefs.current.get(turn.seq);
      if (!el) continue;
      const rect = el.getBoundingClientRect();
      if (rect.top <= thresholdY) {
        activeSeq = turn.seq;
      } else {
        break;
      }
    }
    setActiveTurnSeq((prev) => (prev === activeSeq ? prev : activeSeq));
  }, [turnJumpItems]);

  const handleScroll = useCallback(() => {
    const el = scrollContainerRef.current;
    if (!el) return;
    const next = reconcileChatBottomScrollState({
      scrollHeight: el.scrollHeight,
      scrollTop: el.scrollTop,
      clientHeight: el.clientHeight,
      nowMs: Date.now(),
      programmaticBottomScrollUntil: programmaticBottomScrollUntilRef.current,
    });
    programmaticBottomScrollUntilRef.current = next.nextLockUntil;
    if (next.nextIsNearBottom !== null) {
      isNearBottomRef.current = next.nextIsNearBottom;
    }
    if (next.nextShowJumpLatest !== null) {
      setShowJumpLatest(next.nextShowJumpLatest);
    }
    updateActiveTurnFromScroll();
  }, [updateActiveTurnFromScroll]);

  useEffect(() => {
    updateActiveTurnFromScroll();
  }, [updateActiveTurnFromScroll]);

  const jumpToTurn = useCallback((seq: number) => {
    const container = scrollContainerRef.current;
    const el = userMsgRefs.current.get(seq);
    if (!container || !el) return;
    const containerRect = container.getBoundingClientRect();
    const elRect = el.getBoundingClientRect();
    const targetTop = Math.max(0, container.scrollTop + (elRect.top - containerRect.top) - 16);
    programmaticBottomScrollUntilRef.current = 0;
    pendingOwnSendScrollRef.current = false;
    isNearBottomRef.current = false;
    container.scrollTo({ top: targetTop, behavior: "smooth" });
    setActiveTurnSeq(seq);
    setHighlightedTurnSeq(seq);
    if (highlightTimerRef.current !== null) {
      clearTimeout(highlightTimerRef.current);
    }
    highlightTimerRef.current = setTimeout(() => {
      highlightTimerRef.current = null;
      setHighlightedTurnSeq((prev) => (prev === seq ? null : prev));
    }, 1200);
  }, []);

  const jumpToTop = useCallback(() => {
    const container = scrollContainerRef.current;
    if (!container) return;
    programmaticBottomScrollUntilRef.current = 0;
    pendingOwnSendScrollRef.current = false;
    isNearBottomRef.current = false;
    container.scrollTo({ top: 0, behavior: "smooth" });
  }, []);

  const clearRetryTimer = useCallback(() => {
    if (retryTimerRef.current !== null) {
      clearTimeout(retryTimerRef.current);
      retryTimerRef.current = null;
    }
  }, []);

  const clearAbortTimer = useCallback(() => {
    if (abortTimerRef.current !== null) {
      clearTimeout(abortTimerRef.current);
      abortTimerRef.current = null;
    }
  }, []);

  const clearAbortState = useCallback(() => {
    abortReqSeqRef.current += 1;
    clearAbortTimer();
    abortStateRef.current = IDLE_ABORT_STATE;
    setAbortState(IDLE_ABORT_STATE);
  }, [clearAbortTimer]);

  useEffect(() => {
    unmountedRef.current = false;
    return () => {
      unmountedRef.current = true;
      attachmentGenRef.current += 1;
      clearRetryTimer();
      clearAbortTimer();
      if (highlightTimerRef.current !== null) {
        clearTimeout(highlightTimerRef.current);
        highlightTimerRef.current = null;
      }
      revokeImageDrafts(attachedImagesRef.current);
    };
  }, [clearAbortTimer, clearRetryTimer]);

  const loadMessages = useCallback(
    async (isRetry = false) => {
      clearRetryTimer();
      const reqId = ++reqSeqRef.current;
      try {
        const resp = await client.rpc<{ messages: ContentMessage[] }>(
          session.machine_id,
          "read_messages",
          {
            agent: session.agent_type,
            session_id: session.session_id,
            before_seq: 0,
            limit: 80,
          }
        );
        if (unmountedRef.current || reqId !== reqSeqRef.current) return;
        if (resp.error) {
          setErr(`${resp.error.code}: ${resp.error.message}`);
          if (
            !isRetry &&
            resp.error.code !== "ERR_UNAUTHORIZED" &&
            resp.error.code !== "ERR_PATH_FORBIDDEN"
          ) {
            retryTimerRef.current = setTimeout(() => {
              retryTimerRef.current = null;
              if (!unmountedRef.current && reqId === reqSeqRef.current) {
                void loadMessages(true);
              }
            }, 1500);
          }
          return;
        }
        const nextList = resp.payload?.messages ?? [];
        setErr("");
        if (activeSessionKeyRef.current === sessionKey) {
          messagesRef.current = nextList;
        }
        setMessageState({ key: sessionKey, list: nextList });
        setOptimisticUserMsgs((prev) =>
          reconcileOptimisticUserMessages(prev, sessionKey, nextList, reqId)
        );
      } catch (e) {
        if (unmountedRef.current || reqId !== reqSeqRef.current) return;
        setErr(e instanceof Error ? e.message : t("chat.view.errLoadMessages"));
        if (!isRetry) {
          retryTimerRef.current = setTimeout(() => {
            retryTimerRef.current = null;
            if (!unmountedRef.current && reqId === reqSeqRef.current) {
              void loadMessages(true);
            }
          }, 1500);
        }
      } finally {
        if (!unmountedRef.current && reqId === reqSeqRef.current) {
          setLoadingMessages(false);
        }
      }
    },
    [clearRetryTimer, client, session.agent_type, session.machine_id, session.session_id, sessionKey, t]
  );

  const loadLiveState = useCallback(async () => {
    const reqId = ++liveReqSeqRef.current;
    const rpcEpoch = liveWsEpochRef.current;
    const liveQueueSync = beginLiveStateQueueSync(queueSyncRef.current);
    queueSyncRef.current = liveQueueSync.cursor;
    try {
      const resp = await client.rpc<SessionLiveState>(
        session.machine_id,
        "get_session_live_state",
        {
          agent: session.agent_type,
          session_id: session.session_id,
        }
      );
      if (unmountedRef.current || reqId !== liveReqSeqRef.current) return;
      if (!resp.error && resp.payload) {
        const payload = resp.payload;
        const aborting = isAbortingSession(abortStateRef.current, sessionKey);
        const payloadStatus: string = payload.status;
        const isTerminalPayload = isTerminalProjectionStatus(payloadStatus);
        setLiveConfig(payload.config);
        const queueCommit = commitLiveStateQueueSync(queueSyncRef.current, liveQueueSync.token);
        queueSyncRef.current = queueCommit.cursor;
        if (queueCommit.applied) {
          setPromptQueue(applyQueueFromLiveState(payload));
        }
        if (!aborting || isTerminalPayload) {
          const isFresh = isLiveStateRPCFresh(
            projectionRef.current,
            payload,
            rpcEpoch,
            liveWsEpochRef.current
          );
          updateProjection((prev) =>
            applyLiveStateRPC(prev, payload, rpcEpoch, liveWsEpochRef.current)
          );
          if (isFresh && payload.activity?.updated_at && payload.activity.updated_at > 0) {
            setLastSignalAtSec((prev) => Math.max(prev, payload.activity!.updated_at));
          }
        }
        if (Array.isArray(payload.available_commands)) {
          setAvailableCommands(payload.available_commands);
        }
        if (payload.pending_rewind_before_seq && payload.pending_rewind_before_seq > 0) {
          const savedPrompt = payload.pending_rewind_prompt ?? "";
          setPendingRewind({
            beforeSeq: payload.pending_rewind_before_seq,
            prompt: savedPrompt,
          });
          if (savedPrompt) {
            setInput((prev) => (prev.trim() === "" ? savedPrompt : prev));
          }
        } else {
          setPendingRewind(null);
        }
      }
    } catch {
      // keep existing fallback config on transient fetch failure
    }
  }, [
    client,
    session.agent_type,
    session.machine_id,
    session.session_id,
    sessionKey,
    updateProjection,
  ]);

  // Reset per-session state when switching sessions.
  useEffect(() => {
    clearRetryTimer();
    clearAbortState();
    setMessageState({ key: sessionKey, list: [] });
    setOptimisticUserMsgs([]);
    setLoadingMessages(true);
    setErr("");
    setShowJumpLatest(false);
    setRewindTarget(null);
    setRewindBusy(false);
    setRewindErr("");
    setForkBusySeq(null);
    sendingRef.current = false;
    setSending(false);
    setPendingRewind(null);
    setUndoRestoreCheckpointId(null);
    setActiveTurnSeq(null);
    setHighlightedTurnSeq(null);
    if (highlightTimerRef.current !== null) {
      clearTimeout(highlightTimerRef.current);
      highlightTimerRef.current = null;
    }
    userMsgRefs.current.clear();
    setShowTmux(false);
    setLiveConfig(initialConfigFromSummary(session));
    liveWsEpochRef.current += 1;
    setProjectionState({
      key: sessionKey,
      data: createInitialLiveProjectionState(session.status),
    });
    prevPropStatusRef.current = { key: sessionKey, status: session.status };
    prevEffectiveStatusRef.current = { key: sessionKey, status: session.status };
    queueSyncRef.current = resetPromptQueueSync(queueSyncRef.current);
    setPromptQueue(EMPTY_PROMPT_QUEUE_STATE);
    queueBusyIdsRef.current = new Set();
    setQueueBusyIds(new Set());
    setDismissedErrorKey("");
    setDismissBusy(false);
    setLastSignalAtSec(
      session.status === "running"
        ? session.last_activity_at || session.running_since || Math.floor(Date.now() / 1000)
        : 0
    );
    setNowSec(Math.floor(Date.now() / 1000));
    setAvailableCommands([]);
    setActiveSlash(null);
    attachmentGenRef.current += 1;
    processingImagesCountRef.current = 0;
    setProcessingImages(false);
    revokeImageDrafts(attachedImagesRef.current);
    attachedImagesRef.current = [];
    attachedFilesRef.current = [];
    setAttachedImages([]);
    setAttachedFiles([]);
    setActiveMention(null);
    setDragActive(false);
    initialScrolledKeyRef.current = "";
    isNearBottomRef.current = true;
    programmaticBottomScrollUntilRef.current = 0;
    pendingOwnSendScrollRef.current = false;
    setShowJumpLatest(false);
    lastMarkedRef.current = "";
    markInFlightRef.current = "";
    return () => {
      clearRetryTimer();
    };
  }, [clearAbortState, clearRetryTimer, sessionKey]);

  // Warm re-attach on open, reconnect (syncGeneration), or control_mode transition.
  // Deliberately exclude pending_interaction_count so in-flight RPCs never race/overwrite newer WS events.
  useEffect(() => {
    void loadLiveState();
  }, [loadLiveState, syncGeneration, session.control_mode]);

  // Reconcile summary status when no monotonic live_revision stream governs this session.
  useEffect(() => {
    const prev = prevPropStatusRef.current;
    if (prev.key !== sessionKey || prev.status !== session.status) {
      prevPropStatusRef.current = { key: sessionKey, status: session.status };
      updateProjection((curr) => reconcileSummaryStatus(curr, session.status));
    }
  }, [sessionKey, session.status, updateProjection]);

  // Clear stale optimistic user bubbles when an active turn transitions to idle/error/background_running
  // (e.g., commands like /compact that complete without persisting a user message on disk).
  useEffect(() => {
    const prev = prevEffectiveStatusRef.current;
    const wasActive =
      prev.key === sessionKey &&
      (prev.status === "running" ||
        prev.status === "waiting_input" ||
        prev.status === "cancelling");
    const isTerminal =
      effectiveStatus === "idle" ||
      effectiveStatus === "error" ||
      effectiveStatus === "background_running";
    if (wasActive && isTerminal) {
      setOptimisticUserMsgs([]);
    }
    prevEffectiveStatusRef.current = { key: sessionKey, status: effectiveStatus };
  }, [effectiveStatus, sessionKey]);

  // Keep liveConfig synchronized with cross-device session.updated broadcasts and silence clock.
  useEffect(() => {
    setLiveConfig((prev) => ({
      ...prev,
      ...(session.permission_mode ? { permission_mode: session.permission_mode } : {}),
      ...(session.model ? { current_model: session.model } : {}),
      ...(session.effort ? { current_effort: session.effort } : {}),
      ...(session.agent_mode ? { current_agent_mode: session.agent_mode } : {}),
    }));
    if (
      effectiveStatus === "idle" ||
      effectiveStatus === "error" ||
      effectiveStatus === "background_running"
    ) {
      setLastSignalAtSec(0);
    } else if (effectiveStatus === "running") {
      setDismissedErrorKey("");
      const candidate = session.last_activity_at || session.running_since || 0;
      setLastSignalAtSec((prev) => {
        if (candidate > 0) return Math.max(prev, candidate);
        return prev > 0 ? prev : Math.floor(Date.now() / 1000);
      });
    }
  }, [
    session.permission_mode,
    session.model,
    session.effort,
    session.agent_mode,
    effectiveStatus,
    session.last_activity_at,
    session.running_since,
  ]);

  // Subscribe to real-time interaction & streaming events for this session.
  useEffect(() => {
    return client.subscribeEvent((frame) => {
      if (frame.type !== "event") return;
      if (frame.action === "session.interaction_requested") {
        const ev = frame.payload as InteractionRequestedEvent | undefined;
        const mid = ev?.machine_id || frame.machine_id;
        if (
          mid !== session.machine_id ||
          ev?.agent_type !== session.agent_type ||
          ev?.session_id !== session.session_id
        ) {
          return;
        }
        liveWsEpochRef.current += 1;
        if (isAbortingSession(abortStateRef.current, sessionKey)) {
          return;
        }
        updateProjection((prev) => applyInteractionRequestedEvent(prev, ev));
      } else if (frame.action === "session.interaction_resolved") {
        const ev = frame.payload as InteractionResolvedEvent | undefined;
        const mid = ev?.machine_id || frame.machine_id;
        if (
          mid !== session.machine_id ||
          ev?.agent_type !== session.agent_type ||
          ev?.session_id !== session.session_id
        ) {
          return;
        }
        liveWsEpochRef.current += 1;
        updateProjection((prev) => applyInteractionResolvedEvent(prev, ev));
      } else if (frame.action === "session.live_update") {
        const ev = frame.payload as SessionLiveUpdateEvent | undefined;
        const mid = ev?.machine_id || frame.machine_id;
        if (
          mid !== session.machine_id ||
          ev?.agent_type !== session.agent_type ||
          ev?.session_id !== session.session_id
        ) {
          return;
        }
        liveWsEpochRef.current += 1;
        const isTerminalOrCancelEv =
          ev.status === "idle" ||
          ev.status === "error" ||
          ev.status === "background_running" ||
          ev.status === "cancelling" ||
          Boolean(ev.reset_stream) ||
          Boolean(ev.outcome);
        if (
          !isTerminalOrCancelEv &&
          (shouldSuppressLiveUpdateWhileAborting(abortStateRef.current, sessionKey, ev) ||
            (isAbortingSession(abortStateRef.current, sessionKey) &&
              Array.isArray(ev.live_segments) &&
              ev.live_segments.length > 0))
        ) {
          if (Array.isArray(ev.available_commands)) {
            setAvailableCommands(ev.available_commands);
          }
          return;
        }
        updateProjection((prev) => applyLiveUpdateEvent(prev, ev));
        if (
          ev.activity?.phase === "error" ||
          (Boolean(ev.reset_stream) && isAbnormalOutcome(ev.outcome))
        ) {
          setDismissedErrorKey("");
        }
        if (
          ev.status === "running" ||
          ev.status === "waiting_input" ||
          (ev.activity && ev.activity.phase !== "idle" && ev.activity.phase !== "error") ||
          (Array.isArray(ev.live_segments) && ev.live_segments.length > 0) ||
          (typeof ev.streaming_markdown === "string" && ev.streaming_markdown.length > 0)
        ) {
          setLastSignalAtSec(Math.floor(Date.now() / 1000));
        }
        if (Array.isArray(ev.available_commands)) {
          setAvailableCommands(ev.available_commands);
        }
      } else if (frame.action === EventSessionQueueUpdated) {
        const ev = frame.payload as Partial<SessionQueueUpdatedEvent> | undefined;
        if (!matchesQueueEventSession(frame.machine_id, ev, session)) {
          return;
        }
        queueSyncRef.current = recordQueueEventSync(queueSyncRef.current);
        setPromptQueue(applyQueueUpdatedEvent(ev));
      }
    });
  }, [
    client,
    session.agent_type,
    session.machine_id,
    session.session_id,
    sessionKey,
    updateProjection,
  ]);

  useEffect(() => {
    void loadMessages();
  }, [
    loadMessages,
    session.last_content_seq,
    session.last_user_seq,
    session.content_hash,
    session.status,
    effectiveStatus,
    session.last_completed_at,
    session.preview,
    syncGeneration,
  ]);

  // Reset silence clock when new messages arrive for the active running session.
  const prevMsgSigRef = useRef<string>("");
  useEffect(() => {
    const lastSeq = messages.length > 0 ? messages[messages.length - 1].seq : 0;
    const sig = `${sessionKey}:${messages.length}:${lastSeq}:${session.content_hash ?? ""}`;
    if (prevMsgSigRef.current && prevMsgSigRef.current.startsWith(`${sessionKey}:`) && prevMsgSigRef.current !== sig) {
      if (effectiveStatus === "running") {
        setLastSignalAtSec(Math.floor(Date.now() / 1000));
      }
    }
    prevMsgSigRef.current = sig;
  }, [messages, session.content_hash, effectiveStatus, sessionKey]);

  // Lightweight 1s silence timer while running and not awaiting user input.
  useEffect(() => {
    if (effectiveStatus !== "running" || pendingInteractions.length > 0) {
      return;
    }
    setNowSec(Math.floor(Date.now() / 1000));
    const timer = setInterval(() => {
      setNowSec(Math.floor(Date.now() / 1000));
    }, 1000);
    return () => clearInterval(timer);
  }, [effectiveStatus, pendingInteractions.length]);

  // Auto-scroll to bottom on initial load (instant) and on new messages / streaming updates (if near bottom).
  useLayoutEffect(() => {
    if (messageState.key !== sessionKey) return;
    if (
      messageState.list.length === 0 &&
      visibleOptimisticUserMsgs.length === 0 &&
      displayTail.length === 0
    ) {
      return;
    }
    if (initialScrolledKeyRef.current !== sessionKey) {
      initialScrolledKeyRef.current = sessionKey;
      pendingOwnSendScrollRef.current = false;
      scrollToBottom("instant");
      return;
    }
    if (pendingOwnSendScrollRef.current) {
      pendingOwnSendScrollRef.current = false;
      scrollToBottom("smooth", true);
      return;
    }
    if (isNearBottomRef.current) {
      scrollToBottom("smooth");
    } else {
      setShowJumpLatest(true);
    }
  }, [messageState, visibleOptimisticUserMsgs, displayTail, sessionKey, scrollToBottom]);

  // Auto-grow textarea up to 4 lines and only enable vertical scroll when overflowing.
  useEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    syncComposerTextareaSize(el);
  }, [input]);

  useEffect(() => {
    const el = textareaRef.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    let lastWidth = el.offsetWidth;
    const observer = new ResizeObserver(() => {
      const nextWidth = el.offsetWidth;
      if (nextWidth === 0) {
        lastWidth = 0;
        return;
      }
      if (nextWidth === lastWidth) return;
      lastWidth = nextWidth;
      syncComposerTextareaSize(el);
    });
    observer.observe(el);
    return () => observer.disconnect();
  }, []);

  useEffect(() => {
    if (messageState.key !== sessionKey) return;
    const targetSeq = computeAutoMarkReadSeq({
      session,
      summaryStatus,
      messages: messageState.list,
    });
    if (targetSeq === null) return;

    const markKey = `${sessionKey}:${targetSeq}:${session.content_hash ?? ""}`;
    if (lastMarkedRef.current === markKey || markInFlightRef.current === markKey) {
      return;
    }

    let cancelled = false;
    markInFlightRef.current = markKey;

    void (async () => {
      try {
        const markResp = await client.rpc(session.machine_id, "mark_read", {
          agent: session.agent_type,
          session_id: session.session_id,
          seq: targetSeq,
        });
        if (cancelled) return;
        if (!markResp.error) {
          lastMarkedRef.current = markKey;
          onSessionChangedRef.current();
        }
      } catch {
        // retry cleanly on next render
      } finally {
        if (markInFlightRef.current === markKey) {
          markInFlightRef.current = "";
        }
      }
    })();

    return () => {
      cancelled = true;
      if (markInFlightRef.current === markKey) {
        markInFlightRef.current = "";
      }
    };
  }, [
    client,
    messageState,
    session.agent_type,
    session.content_hash,
    session.has_unread,
    session.last_content_seq,
    session.last_read_seq,
    session.machine_id,
    session.session_id,
    session.status,
    sessionKey,
    summaryStatus,
  ]);

  useEffect(() => {
    if (!hasLocalTmux && showTmux) {
      setShowTmux(false);
    }
  }, [hasLocalTmux, showTmux]);

  const toggleWatch = async () => {
    setWatchBusy(true);
    setErr("");
    try {
      const resp = await client.rpc(session.machine_id, "set_watch", {
        agent: session.agent_type,
        session_id: session.session_id,
        watched: !session.watched,
      });
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        onSessionChanged();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : t("chat.view.errToggleWatch"));
    } finally {
      setWatchBusy(false);
    }
  };

  const updateSessionConfig = async (patch: ConfigUpdatePatch) => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setConfigBusy(true);
    setErr("");
    try {
      const payload: Record<string, unknown> = {
        agent: session.agent_type,
        session_id: session.session_id,
        project_path: session.project_path,
      };
      if (patch.permission_mode) payload.permission_mode = patch.permission_mode;
      if (patch.model) payload.model = patch.model;
      if (patch.effort) payload.effort = patch.effort;
      if (patch.agent_mode) payload.agent_mode = patch.agent_mode;

      const signed = await vault.signWriteEnvelope(
        session.machine_id,
        "set_session_config",
        payload
      );
      const resp = await client.rpc<SessionConfigState>(
        session.machine_id,
        "set_session_config",
        signed
      );
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else if (resp.payload) {
        setLiveConfig(resp.payload);
        onSessionChanged();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : t("chat.view.errUpdateConfig"));
    } finally {
      setConfigBusy(false);
    }
  };

  const takeoverNative = async () => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setTakeoverBusy(true);
    setErr("");
    try {
      const signed = await vault.signWriteEnvelope(session.machine_id, "takeover_native", {
        agent: session.agent_type,
        session_id: session.session_id,
        project_path: session.project_path,
      });
      const resp = await client.rpc<SessionSummary>(
        session.machine_id,
        "takeover_native",
        signed
      );
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        setShowTmux(false);
        onSessionChanged();
        void loadLiveState();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : t("chat.view.errTakeover"));
    } finally {
      setTakeoverBusy(false);
    }
  };

  const respondToInteraction = async (answer: InteractionAnswerPayload) => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setSubmittingInteractionId(answer.interaction_id);
    setErr("");
    try {
      const payload: Record<string, unknown> = {
        agent: session.agent_type,
        session_id: session.session_id,
        interaction_id: answer.interaction_id,
      };
      if (answer.decision) payload.decision = answer.decision;
      if (answer.answers) payload.answers = answer.answers;
      if (answer.custom_texts) payload.custom_texts = answer.custom_texts;

      const signed = await vault.signWriteEnvelope(
        session.machine_id,
        "respond_interaction",
        payload
      );
      const resp = await client.rpc(session.machine_id, "respond_interaction", signed);
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        updateProjection((prev) => applyOptimisticInteractionResolved(prev, answer.interaction_id));
        onSessionChanged();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : t("chat.view.errRespond"));
    } finally {
      setSubmittingInteractionId(null);
    }
  };

  const isNativeControl = session.control_mode === "native";
  const externalSourceLabel =
    session.external_source === "orca" ? "Orca" : session.external_source || "";
  const supportsImages =
    isNativeControl &&
    (liveConfig.prompt_capabilities ? liveConfig.prompt_capabilities.image : true);
  const supportsFileContext = isNativeControl;
  const supportsSlashCommands = isNativeControl && availableCommands.length > 0;
  const allowDollarSkill = session.agent_type === "codex";

  const attachedFilePathSet = useMemo(
    () => new Set(attachedFiles.filter((f) => !f.startLine).map((f) => f.path)),
    [attachedFiles]
  );

  const addImageFiles = useCallback(
    async (rawFiles: FileList | File[]) => {
      const list = Array.from(rawFiles);
      if (list.length === 0) return;
      if (!supportsImages) {
        setErr(
          isNativeControl
            ? t("chat.view.errNoImageSupport")
            : t("chat.view.errImageNeedsNative")
        );
        return;
      }
      const gen = attachmentGenRef.current;
      processingImagesCountRef.current += 1;
      setProcessingImages(true);
      setErr("");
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

        // Enforce count & total byte limits atomically against latest live attachments
        // right before committing state, revoking any overflow drafts immediately.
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
          setErr(limitErr);
        }
        if (accepted.length > 0) {
          const next = [...current, ...accepted];
          attachedImagesRef.current = next;
          setAttachedImages(next);
        }
      } catch (e) {
        revokeImageDrafts(processed);
        if (!unmountedRef.current && gen === attachmentGenRef.current) {
          setErr(e instanceof Error ? e.message : t("chat.view.errAttachImage"));
        }
      } finally {
        if (!unmountedRef.current && gen === attachmentGenRef.current) {
          processingImagesCountRef.current = Math.max(0, processingImagesCountRef.current - 1);
          setProcessingImages(processingImagesCountRef.current > 0);
        }
      }
    },
    [isNativeControl, supportsImages, t]
  );

  const addProjectFile = useCallback(
    (path: string, startLine?: number, endLine?: number) => {
      if (!supportsFileContext) {
        setErr(t("chat.view.errFileNeedsNative"));
        return;
      }
      const cleanPath = path.trim();
      if (!cleanPath) return;
      const key = fileDraftKey(cleanPath, startLine, endLine);
      const current = attachedFilesRef.current;
      if (current.some((item) => item.id === key)) return;
      if (current.length >= MAX_PROMPT_FILES) {
        setErr(t("chat.view.errMaxFiles", { max: MAX_PROMPT_FILES }));
        return;
      }
      const next = [...current, { id: key, path: cleanPath, startLine, endLine }];
      attachedFilesRef.current = next;
      setAttachedFiles(next);
    },
    [supportsFileContext, t]
  );

  useEffect(() => {
    if (!pendingExternalFile || pendingExternalFile.id === lastConsumedExtFileIdRef.current) {
      return;
    }
    lastConsumedExtFileIdRef.current = pendingExternalFile.id;
    addProjectFile(
      pendingExternalFile.path,
      pendingExternalFile.startLine,
      pendingExternalFile.endLine
    );
    onConsumeExternalFile?.();
    textareaRef.current?.focus();
  }, [pendingExternalFile, addProjectFile, onConsumeExternalFile]);

  const removeAttachedImage = useCallback((id: string) => {
    const current = attachedImagesRef.current;
    const target = current.find((img) => img.id === id);
    if (target) revokeImageDraft(target);
    const next = current.filter((img) => img.id !== id);
    attachedImagesRef.current = next;
    setAttachedImages(next);
  }, []);

  const removeAttachedFile = useCallback((id: string) => {
    const next = attachedFilesRef.current.filter((f) => f.id !== id);
    attachedFilesRef.current = next;
    setAttachedFiles(next);
  }, []);

  const handleSelectMention = useCallback(
    (entry: FileTreeEntry) => {
      addProjectFile(entry.path);
      if (activeMention) {
        const next = removeMentionToken(input, activeMention);
        setInput(next.text);
        setActiveMention(null);
        requestAnimationFrame(() => {
          const el = textareaRef.current;
          if (el) {
            el.focus();
            el.setSelectionRange(next.caret, next.caret);
          }
        });
      } else {
        setActiveMention(null);
      }
    },
    [activeMention, addProjectFile, input]
  );

  const handleSelectSlash = useCallback(
    (cmd: SlashCommand) => {
      if (!activeSlash) return;
      const next = applySlashCommand(input, activeSlash, cmd);
      setInput(next.text);
      setActiveSlash(null);
      setActiveMention(null);
      requestAnimationFrame(() => {
        const el = textareaRef.current;
        if (el) {
          el.focus();
          el.setSelectionRange(next.caret, next.caret);
        }
      });
    },
    [activeSlash, input]
  );

  const syncComposerTriggers = useCallback(
    (value: string, caret: number | null) => {
      if (caret === null) {
        setActiveSlash(null);
        setActiveMention(null);
        return;
      }
      if (supportsSlashCommands) {
        const slash = detectActiveSlashTrigger(value, caret, allowDollarSkill);
        if (slash) {
          setActiveSlash(slash);
          setActiveMention(null);
          return;
        }
      }
      setActiveSlash(null);
      if (!supportsFileContext) {
        setActiveMention(null);
        return;
      }
      setActiveMention(detectActiveFileMention(value, caret));
    },
    [allowDollarSkill, supportsFileContext, supportsSlashCommands]
  );

  const triggerSlashMenu = useCallback(() => {
    if (!supportsSlashCommands) return;
    const el = textareaRef.current;
    const trimmedStart = input.replace(/^\s+/, "");
    let nextVal = input;
    let nextCaret = 1;
    if (trimmedStart.startsWith("/")) {
      const leadLen = input.length - trimmedStart.length;
      const spaceIdx = trimmedStart.search(/\s/);
      nextCaret = leadLen + (spaceIdx < 0 ? trimmedStart.length : spaceIdx);
    } else {
      nextVal = `/${input}`;
      nextCaret = 1;
    }
    setInput(nextVal);
    setActiveMention(null);
    setActiveSlash(detectActiveSlashTrigger(nextVal, nextCaret, allowDollarSkill));
    requestAnimationFrame(() => {
      if (el) {
        el.focus();
        el.setSelectionRange(nextCaret, nextCaret);
      }
    });
  }, [allowDollarSkill, input, supportsSlashCommands]);

  const triggerAtMention = useCallback(() => {
    if (!supportsFileContext) return;
    const el = textareaRef.current;
    const caret = el?.selectionStart ?? input.length;
    const before = input.slice(0, caret);
    const after = input.slice(caret);
    const needsSpace = before.length > 0 && !/\s$/.test(before);
    const insert = needsSpace ? " @" : "@";
    const nextVal = before + insert + after;
    const nextCaret = before.length + insert.length;
    setInput(nextVal);
    setActiveSlash(null);
    setActiveMention(detectActiveFileMention(nextVal, nextCaret));
    requestAnimationFrame(() => {
      if (el) {
        el.focus();
        el.setSelectionRange(nextCaret, nextCaret);
      }
    });
  }, [input, supportsFileContext]);

  const machineReadOnly = machine?.mode === "readonly";
  const machineOffline = Boolean(machine && !machine.online);
  const queueActionsDisabled = machineReadOnly || machineOffline;
  const queueDisabledReason = machineOffline
    ? t("chat.view.machineOffline")
    : machineReadOnly
      ? t("chat.view.machineReadOnly")
      : undefined;

  const attachmentsDisabled = Boolean(composerDisabled) || Boolean(onCustomSendPrompt);
  const hasSendableContent = onCustomSendPrompt
    ? input.trim().length > 0
    : input.trim().length > 0 || attachedImages.length > 0 || attachedFiles.length > 0;

  const sendPrompt = async (textToSend: string) => {
    if (composerDisabled || sendingRef.current) return;
    const trimmed = textToSend.trim();
    if (onCustomSendPrompt) {
      if (!trimmed) return;
      sendingRef.current = true;
      setSending(true);
      setErr("");
      try {
        const res = await onCustomSendPrompt(trimmed);
        if (unmountedRef.current) return;
        if (res.locked) {
          return;
        }
        if (!res.ok) {
          setErr(res.error ?? t("chat.view.errSendMessage"));
          return;
        }
        setInput((prev) => (prev === textToSend ? "" : prev));
        setActiveMention(null);
        setActiveSlash(null);
        pendingOwnSendScrollRef.current = true;
        isNearBottomRef.current = true;
        scrollToBottom("smooth", true);
        onSessionChanged();
      } catch (e: unknown) {
        if (!unmountedRef.current) {
          setErr(e instanceof Error ? e.message : t("chat.view.errSendMessage"));
        }
      } finally {
        sendingRef.current = false;
        if (!unmountedRef.current) setSending(false);
      }
      return;
    }
    const sentImages = attachedImagesRef.current;
    const sentFiles = attachedFilesRef.current;
    const attachments = toProtocolAttachments(sentImages, sentFiles);
    if (!trimmed && attachments.length === 0) return;
    if (queueActionsDisabled) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    const sentSessionKey = sessionKey;
    const mutationSync = beginMutationQueueSync(queueSyncRef.current);
    queueSyncRef.current = mutationSync.cursor;
    const baseUserCount = countUserMessages(messagesRef.current);
    const baseLastSeq = maxMessageSeq(messagesRef.current);
    const optimisticMarkdown = formatOptimisticUserMarkdown(trimmed, sentImages.length, sentFiles);
    const sentImageIds = new Set(sentImages.map((img) => img.id));
    const sentFileIds = new Set(sentFiles.map((f) => f.id));

    sendingRef.current = true;
    setSending(true);
    setErr("");
    try {
      const payload: Record<string, unknown> = {
        agent: session.agent_type,
        session_id: session.session_id,
        project_path: session.project_path,
        text: trimmed,
      };
      if (attachments.length > 0) {
        payload.attachments = attachments;
      }
      // Only attach permission_mode for legacy headless fallback sessions; native sessions
      // persist authoritative config via set_session_config.
      if (session.control_mode === "managed" && liveConfig.permission_mode) {
        payload.permission_mode = liveConfig.permission_mode;
      }
      const signed = await vault.signWriteEnvelope(session.machine_id, "send_prompt", payload);
      const resp = await client.rpc<SendPromptResponse>(session.machine_id, "send_prompt", signed);
      if (unmountedRef.current || activeSessionKeyRef.current !== sentSessionKey) {
        if (!resp.payload?.queued) {
          onSessionChanged();
        }
        return;
      }
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        setInput((prev) => (prev === textToSend ? "" : prev));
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

        const remainingFiles = attachedFilesRef.current.filter((f) => !sentFileIds.has(f.id));
        attachedFilesRef.current = remainingFiles;
        setAttachedFiles(remainingFiles);

        setActiveMention(null);
        setActiveSlash(null);

        if (resp.payload?.queued === true) {
          const queueCommit = commitMutationQueueSync(queueSyncRef.current, mutationSync.token);
          queueSyncRef.current = queueCommit.cursor;
          if (queueCommit.applied) {
            const queuedPayload = resp.payload;
            setPromptQueue((prev) => applySendPromptQueueResponse(prev, queuedPayload));
          }
          return;
        }

        if (isAbortingSession(abortStateRef.current, sentSessionKey)) {
          clearAbortState();
        }
        if (resp.payload && Array.isArray(resp.payload.queued_prompts)) {
          const queueCommit = commitMutationQueueSync(queueSyncRef.current, mutationSync.token);
          queueSyncRef.current = queueCommit.cursor;
          if (queueCommit.applied) {
            const immediatePayload = resp.payload;
            setPromptQueue((prev) => applySendPromptQueueResponse(prev, immediatePayload));
          }
        }
        setPendingRewind(null);
        setUndoRestoreCheckpointId(null);
        updateProjection((prev) => ({
          ...prev,
          lastError: null,
          lastOutcome: null,
          unpersistedPartialSegments: [],
        }));
        setDismissedErrorKey("");
        setLastSignalAtSec(Math.floor(Date.now() / 1000));
        pendingOwnSendScrollRef.current = true;
        isNearBottomRef.current = true;
        if (resp.payload?.rebound_session_id && resp.payload.summary) {
          setOptimisticUserMsgs([]);
          onSessionRebound?.(sentSessionKey, resp.payload.summary);
        } else {
          if (optimisticMarkdown) {
            const optId = `opt-${++optimisticSeqRef.current}`;
            const nowUnix = Math.floor(Date.now() / 1000);
            const afterReqSeq = reqSeqRef.current;
            setOptimisticUserMsgs((prev) =>
              reconcileOptimisticUserMessages(
                appendOptimisticUserMessage(prev, {
                  id: optId,
                  sessionKey: sentSessionKey,
                  markdown: optimisticMarkdown,
                  timestamp: nowUnix,
                  baseUserCount,
                  baseLastSeq,
                  afterReqSeq,
                }),
                sentSessionKey,
                messagesRef.current
              )
            );
          }
          onSessionChanged();
          void loadMessages();
        }
      }
    } catch (e) {
      if (!unmountedRef.current && activeSessionKeyRef.current === sentSessionKey) {
        setErr(e instanceof Error ? e.message : t("chat.view.errSendPrompt"));
      }
    } finally {
      if (!unmountedRef.current && activeSessionKeyRef.current === sentSessionKey) {
        sendingRef.current = false;
        setSending(false);
      }
    }
  };

  const runQueuedPromptAction = async (
    action: typeof ActionInsertQueuedPrompt | typeof ActionCancelQueuedPrompt,
    queueId: string,
    fallbackError: string
  ) => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    if (queueActionsDisabled || queueBusyIdsRef.current.has(queueId)) {
      return;
    }
    const startedSessionKey = sessionKey;
    const mutationSync = beginMutationQueueSync(queueSyncRef.current);
    queueSyncRef.current = mutationSync.cursor;
    const nextBusy = new Set(queueBusyIdsRef.current);
    nextBusy.add(queueId);
    queueBusyIdsRef.current = nextBusy;
    setQueueBusyIds(nextBusy);
    setErr("");
    try {
      const resp = await executeSignedQueuedPromptAction({
        client,
        vault,
        machineId: session.machine_id,
        agent: session.agent_type,
        sessionId: session.session_id,
        queueId,
        action,
      });
      if (unmountedRef.current || activeSessionKeyRef.current !== startedSessionKey) {
        return;
      }
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else if (resp.payload) {
        const queueCommit = commitMutationQueueSync(queueSyncRef.current, mutationSync.token);
        queueSyncRef.current = queueCommit.cursor;
        if (queueCommit.applied) {
          setPromptQueue(applyQueueActionResponse(resp.payload));
        }
        if (action === ActionInsertQueuedPrompt) {
          if (isAbortingSession(abortStateRef.current, startedSessionKey)) {
            clearAbortState();
          }
          updateProjection((prev) => ({
            ...prev,
            lastError: null,
            lastOutcome: null,
            unpersistedPartialSegments: [],
          }));
          setDismissedErrorKey("");
        }
      }
    } catch (e) {
      if (!unmountedRef.current && activeSessionKeyRef.current === startedSessionKey) {
        setErr(e instanceof Error ? e.message : fallbackError);
      }
    } finally {
      if (!unmountedRef.current && activeSessionKeyRef.current === startedSessionKey) {
        const cleared = new Set(queueBusyIdsRef.current);
        cleared.delete(queueId);
        queueBusyIdsRef.current = cleared;
        setQueueBusyIds(cleared);
      }
    }
  };

  const insertQueuedPrompt = (queueId: string) =>
    runQueuedPromptAction(
      ActionInsertQueuedPrompt,
      queueId,
      t("chat.view.errInsertQueue")
    );

  const cancelQueuedPrompt = (queueId: string) =>
    runQueuedPromptAction(
      ActionCancelQueuedPrompt,
      queueId,
      t("chat.view.errCancelQueue")
    );

  const confirmRewind = async (opts: RewindConfirmOptions) => {
    if (!rewindTarget) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    const target = rewindTarget;
    setRewindBusy(true);
    setRewindErr("");
    setErr("");
    try {
      const signed = await vault.signWriteEnvelope(session.machine_id, "rewind_session", {
        agent: session.agent_type,
        session_id: session.session_id,
        target_seq: target.seq,
        rewind_conversation: opts.rewindConversation,
        restore_workspace: opts.restoreWorkspace,
      });
      const resp = await client.rpc<RewindSessionResponse>(
        session.machine_id,
        "rewind_session",
        signed
      );
      if (resp.error) {
        setRewindErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      const data = resp.payload;
      setRewindErr("");
      setRewindTarget(null);
      setOptimisticUserMsgs([]);
      if (data?.workspace_restored && data.pre_restore_checkpoint_id) {
        setUndoRestoreCheckpointId(data.pre_restore_checkpoint_id);
      }
      if (data?.conversation_rewound) {
        const promptText = data.restored_prompt_text ?? target.markdown;
        setInput(promptText);
        if (data.pending_rebind) {
          setPendingRewind({ beforeSeq: target.seq, prompt: promptText });
        } else {
          setPendingRewind(null);
        }
        requestAnimationFrame(() => {
          const el = textareaRef.current;
          if (el) {
            el.focus();
            el.setSelectionRange(promptText.length, promptText.length);
          }
        });
      }
      onSessionChanged();
      void loadMessages();
    } catch (e) {
      setRewindErr(e instanceof Error ? e.message : t("chat.view.errRewind"));
    } finally {
      setRewindBusy(false);
    }
  };

  const cancelPendingRewind = async () => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setRewindBusy(true);
    setErr("");
    try {
      const signed = await vault.signWriteEnvelope(session.machine_id, "rewind_session", {
        agent: session.agent_type,
        session_id: session.session_id,
        cancel_pending_rewind: true,
      });
      const resp = await client.rpc<RewindSessionResponse>(
        session.machine_id,
        "rewind_session",
        signed
      );
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      if (pendingRewind && input === pendingRewind.prompt) {
        setInput("");
      }
      setPendingRewind(null);
      onSessionChanged();
      void loadMessages();
    } catch (e) {
      setErr(e instanceof Error ? e.message : t("chat.view.errCancelRewind"));
    } finally {
      setRewindBusy(false);
    }
  };

  const undoWorkspaceRestore = async () => {
    if (!undoRestoreCheckpointId) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setRewindBusy(true);
    setErr("");
    try {
      const signed = await vault.signWriteEnvelope(session.machine_id, "rewind_session", {
        agent: session.agent_type,
        session_id: session.session_id,
        restore_checkpoint_id: undoRestoreCheckpointId,
      });
      const resp = await client.rpc<RewindSessionResponse>(
        session.machine_id,
        "rewind_session",
        signed
      );
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      setUndoRestoreCheckpointId(null);
    } catch (e) {
      setErr(e instanceof Error ? e.message : t("chat.view.errUndoRestore"));
    } finally {
      setRewindBusy(false);
    }
  };

  const forkFrom = async (atSeq?: number) => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    const startedSessionKey = sessionKey;
    setForkBusySeq(atSeq ?? -1);
    setErr("");
    try {
      const payload: Record<string, unknown> = {
        agent: session.agent_type,
        session_id: session.session_id,
      };
      if (typeof atSeq === "number" && atSeq > 0) {
        payload.at_seq = atSeq;
      }
      const signed = await vault.signWriteEnvelope(session.machine_id, "fork_session", payload);
      const resp = await client.rpc<ForkSessionResponse>(
        session.machine_id,
        "fork_session",
        signed
      );
      if (unmountedRef.current || activeSessionKeyRef.current !== startedSessionKey) {
        return;
      }
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      onSessionChanged();
      if (resp.payload?.summary?.session_id) {
        onSelectSession(resp.payload.summary);
      }
    } catch (e) {
      if (!unmountedRef.current && activeSessionKeyRef.current === startedSessionKey) {
        setErr(e instanceof Error ? e.message : t("chat.view.errFork"));
      }
    } finally {
      if (!unmountedRef.current && activeSessionKeyRef.current === startedSessionKey) {
        setForkBusySeq(null);
      }
    }
  };

  const abortRun = async () => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    if (isAbortingSession(abortStateRef.current, sessionKey)) {
      return;
    }
    const startedSessionKey = sessionKey;
    const abortReqId = ++abortReqSeqRef.current;
    const nextAbortState = beginAbortState(startedSessionKey, session.last_user_seq);
    clearAbortTimer();
    abortStateRef.current = nextAbortState;
    setAbortState(nextAbortState);
    abortTimerRef.current = setTimeout(() => {
      abortTimerRef.current = null;
      if (
        !unmountedRef.current &&
        abortReqSeqRef.current === abortReqId &&
        isAbortingSession(abortStateRef.current, startedSessionKey)
      ) {
        abortStateRef.current = IDLE_ABORT_STATE;
        setAbortState(IDLE_ABORT_STATE);
        onSessionChangedRef.current();
      }
    }, ABORT_SAFETY_TIMEOUT_MS);
    setErr("");
    try {
      const signed = await vault.signWriteEnvelope(session.machine_id, "abort_session", {
        agent: session.agent_type,
        session_id: session.session_id,
      });
      const resp = await client.rpc(session.machine_id, "abort_session", signed);
      if (
        unmountedRef.current ||
        activeSessionKeyRef.current !== startedSessionKey ||
        abortReqSeqRef.current !== abortReqId
      ) {
        return;
      }
      if (resp.error) {
        clearAbortState();
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        updateProjection(applyOptimisticAbort);
        setOptimisticUserMsgs([]);
      }
    } catch (e) {
      if (
        !unmountedRef.current &&
        activeSessionKeyRef.current === startedSessionKey &&
        abortReqSeqRef.current === abortReqId
      ) {
        clearAbortState();
        setErr(e instanceof Error ? e.message : t("chat.view.errAbort"));
      }
    }
  };

  const isActiveTurn =
    effectiveStatus === "running" ||
    effectiveStatus === "waiting_input" ||
    effectiveStatus === "cancelling" ||
    pendingInteractions.length > 0;

  const composerCanSubmit =
    hasSendableContent &&
    !sending &&
    !processingImages &&
    !queueActionsDisabled &&
    !composerDisabled &&
    pendingInteractions.length === 0;

  const composerKeyboard = useChatComposerKeyboard({
    canSubmit: composerCanSubmit,
    onBeforeEnter: (e) => {
      if (activeSlash && slashPopoverRef.current?.handleKeyDown(e)) {
        return true;
      }
      if (activeMention && mentionPopoverRef.current?.handleKeyDown(e)) {
        return true;
      }
      return false;
    },
    onSubmit: () => void sendPrompt(input),
  });

  const composerQueue = getComposerQueuePresentation({
    isActiveTurn,
    hasPendingInteractions: pendingInteractions.length > 0,
    controlMode: session.control_mode,
    supportsSlashCommands,
    allowDollarSkill,
    supportsFileContext,
    queuePaused: promptQueue.paused,
    locale,
  });

  useEffect(() => {
    const next = reconcileAbortState(abortState, {
      sessionKey,
      isActiveTurn,
      sessionStatus: session.status,
      lastUserSeq: session.last_user_seq,
    });
    if (next !== abortState) {
      abortReqSeqRef.current += 1;
      clearAbortTimer();
      abortStateRef.current = next;
      setAbortState(next);
    }
  }, [abortState, clearAbortTimer, isActiveTurn, session.last_user_seq, session.status, sessionKey]);

  const hasAbnormalOutcome = isAbnormalOutcome(projection.lastOutcome);
  const effectiveErrorMsg =
    effectiveStatus === "error"
      ? liveError?.message ||
        projection.lastOutcome?.error ||
        session.last_error ||
        t("chat.alert.unexpectedDefault")
      : liveError?.message || projection.lastOutcome?.error || "";
  const effectiveErrorAt =
    effectiveStatus === "error"
      ? liveError?.at || projection.lastOutcome?.occurred_at || session.last_error_at
      : liveError?.at || projection.lastOutcome?.occurred_at;
  const errorInstanceKey = `${sessionKey}:${effectiveErrorAt ?? 0}:${projection.lastOutcome?.state ?? ""}:${projection.lastOutcome?.stop_reason ?? ""}:${effectiveErrorMsg}`;
  const showTerminalError =
    !isActiveTurn &&
    (effectiveStatus === "error" || Boolean(liveError?.message) || hasAbnormalOutcome) &&
    dismissedErrorKey !== errorInstanceKey;

  const stallState = useMemo(
    () =>
      computeStallState({
        status: summaryStatus,
        hasPendingInteractions: pendingInteractions.length > 0,
        lastSignalAtSec,
        nowSec,
      }),
    [summaryStatus, pendingInteractions.length, lastSignalAtSec, nowSec]
  );

  const handleRecoverContinue = useCallback(() => {
    const nextVal = input.trim() === "" ? "Continue" : input;
    if (nextVal !== input) {
      setInput(nextVal);
    }
    requestAnimationFrame(() => {
      const el = textareaRef.current;
      if (el) {
        el.focus();
        el.setSelectionRange(nextVal.length, nextVal.length);
      }
    });
  }, [input]);

  const handleDismissError = useCallback(async () => {
    if (dismissBusy) return;
    const capturedKey = sessionKey;
    const prevDismissed = dismissedErrorKey;
    const prevProjection = projectionRef.current;

    liveReqSeqRef.current += 1;
    setDismissBusy(true);
    setErr("");
    setDismissedErrorKey(errorInstanceKey);
    updateProjection(applyDismissError);

    const restoreOnFailure = (msg: string) => {
      if (unmountedRef.current || activeSessionKeyRef.current !== capturedKey) return;
      setDismissedErrorKey(prevDismissed);
      updateProjection(() => prevProjection);
      setErr(msg);
    };

    try {
      if (onDismissError) {
        const errMsg = await onDismissError(session);
        if (typeof errMsg === "string" && errMsg) {
          restoreOnFailure(errMsg);
          return;
        }
      } else {
        const resp =
          typeof client.dismissError === "function"
            ? await client.dismissError(session.machine_id, session.agent_type, session.session_id)
            : await client.rpc<{ ok: boolean }>(session.machine_id, ActionDismissError, {
                agent: session.agent_type,
                session_id: session.session_id,
              });
        if (resp.error) {
          restoreOnFailure(`${resp.error.code}: ${resp.error.message}`);
          return;
        }
        onSessionChangedRef.current();
      }
    } catch (e) {
      restoreOnFailure(e instanceof Error ? e.message : t("chat.view.errDismissError"));
    } finally {
      if (!unmountedRef.current && activeSessionKeyRef.current === capturedKey) {
        setDismissBusy(false);
      }
    }
  }, [
    client,
    dismissBusy,
    dismissedErrorKey,
    errorInstanceKey,
    onDismissError,
    session,
    sessionKey,
    t,
    updateProjection,
  ]);

  return (
    <div className="flex flex-col h-full min-h-0 bg-canvas">
      <SessionChatHeader
        session={session}
        effectiveSession={effectiveSession}
        sessionKey={sessionKey}
        pinnedSessions={pinnedSessions}
        embeddedInTab={embeddedInTab}
        hideAbortButton={hideAbortButton}
        hidePinButton={hidePinButton}
        externalSourceLabel={externalSourceLabel}
        isActiveTurn={isActiveTurn}
        isNativeControl={isNativeControl}
        hasLocalTmux={hasLocalTmux}
        showTmux={showTmux}
        watchBusy={watchBusy}
        forkBusySeq={forkBusySeq}
        abortBusy={abortBusy}
        onBack={onBack}
        onSelectSession={onSelectSession}
        onTogglePin={onTogglePin}
        onToggleWatch={() => void toggleWatch()}
        onOpenFilesDesktop={() => (onOpenFilesPanel ? onOpenFilesPanel() : setFileModal({}))}
        onOpenFilesMobile={() => setFileModal({})}
        onOpenDiffDesktop={() => (onOpenDiffTab ? onOpenDiffTab() : setShowDiff(true))}
        onOpenDiffMobile={() => setShowDiff(true)}
        onForkSession={() => void forkFrom()}
        onToggleTmux={() => setShowTmux((v) => !v)}
        onAbort={() => void abortRun()}
      />

      {hasLocalTmux && showTmux && session.pane_id && (
        <LocalTmuxDrawer
          key={`${sessionKey}:${session.pane_id}`}
          client={client}
          vault={vault}
          machineId={session.machine_id}
          paneId={session.pane_id}
          onRequestUnlock={onRequestUnlock}
          onSessionChanged={onSessionChanged}
          onError={setErr}
        />
      )}

      <SessionMessageList
        sessionKey={sessionKey}
        projectPath={session.project_path}
        messages={messages}
        visibleOptimisticUserMsgs={visibleOptimisticUserMsgs}
        displayTail={displayTail}
        projection={projection}
        loadingMessages={loadingMessages}
        isActiveTurn={isActiveTurn}
        isNativeControl={isNativeControl}
        rewindBusy={rewindBusy}
        forkBusySeq={forkBusySeq}
        scrollContainerRef={scrollContainerRef}
        userMsgRefs={userMsgRefs}
        turnJumpItems={turnJumpItems}
        activeTurnSeq={activeTurnSeq}
        highlightedTurnSeq={highlightedTurnSeq}
        showJumpLatest={showJumpLatest}
        onScroll={handleScroll}
        onUserScrollInterrupt={handleUserScrollInterrupt}
        onOpenFileLink={handleOpenFileLink}
        onSelectRewindTarget={(m) => {
          setRewindErr("");
          setRewindTarget(m);
        }}
        onForkFrom={(seq) => void forkFrom(seq)}
        onJumpToTurn={jumpToTurn}
        onJumpTop={jumpToTop}
        onJumpBottom={() => scrollToBottom("smooth", true)}
      />

      {/* Interactive Confirmation Dock + Direct Runtime Controls + Composer */}
      <div
        className={`shrink-0 border-t border-line-subtle bg-surface-subtle/95 backdrop-blur px-3 pt-2 safe-pb transition ${
          dragActive ? "ring-2 ring-inset ring-accent bg-accent-subtle" : ""
        }`}
        onDragOver={(e) => {
          if (sending || !supportsImages || !Array.from(e.dataTransfer.types).includes("Files")) return;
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
          if (sending || !supportsImages || !Array.from(e.dataTransfer.types).includes("Files")) return;
          e.preventDefault();
          setDragActive(false);
          const dropped = Array.from(e.dataTransfer.files).filter((f) =>
            f.type.startsWith("image/")
          );
          if (dropped.length > 0) {
            void addImageFiles(dropped);
          } else {
            setErr(t("chat.view.errOnlyImagesDrop"));
          }
        }}
      >
        <div className="max-w-3xl mx-auto space-y-2">
          {err && (
            <div
              role="alert"
              className="rounded-lg border border-danger-line bg-danger-subtle px-3 py-1.5 text-xs text-danger flex items-center justify-between gap-2"
            >
              <span className="font-mono break-all">{err}</span>
              <button
                type="button"
                onClick={() => setErr("")}
                className="text-[11px] text-danger/80 hover:text-danger shrink-0 transition"
              >
                {t("common.dismiss")}
              </button>
            </div>
          )}

          {pendingRewind && (
            <div className="rounded-lg border border-info-line bg-info-subtle px-3 py-1.5 text-[11.5px] text-info flex items-center justify-between gap-2">
              <span className="inline-flex items-center gap-1.5 truncate">
                <RotateCcw className="h-3.5 w-3.5 text-info shrink-0" />
                <span className="truncate">{t("chat.view.rewoundBanner")}</span>
              </span>
              <button
                type="button"
                disabled={rewindBusy || sending}
                onClick={() => void cancelPendingRewind()}
                className="shrink-0 rounded-md border border-info-line bg-surface hover:bg-hover disabled:opacity-40 px-2 py-0.5 text-[11px] font-medium text-info transition"
              >
                {t("common.cancel")}
              </button>
            </div>
          )}

          {undoRestoreCheckpointId && (
            <div className="rounded-lg border border-warning-line bg-warning-subtle px-3 py-1.5 text-[11.5px] text-warning flex items-center justify-between gap-2">
              <span className="inline-flex items-center gap-1.5 truncate">
                <History className="h-3.5 w-3.5 text-warning shrink-0" />
                <span className="truncate">{t("chat.view.workspaceRestoredBanner")}</span>
              </span>
              <div className="flex items-center gap-2 shrink-0">
                <button
                  type="button"
                  disabled={rewindBusy}
                  onClick={() => void undoWorkspaceRestore()}
                  className="rounded-md border border-warning-line bg-surface hover:bg-hover disabled:opacity-40 px-2 py-0.5 text-[11px] font-medium text-warning transition"
                >
                  {t("chat.view.undoRestore")}
                </button>
                <button
                  type="button"
                  onClick={() => setUndoRestoreCheckpointId(null)}
                  className="text-[11px] text-warning/80 hover:text-warning transition"
                >
                  {t("common.dismiss")}
                </button>
              </div>
            </div>
          )}

          <SessionAlertBanners
            showTerminalError={showTerminalError}
            errorMessage={effectiveErrorMsg}
            errorAt={effectiveErrorAt}
            lastOutcome={projection.lastOutcome}
            status={effectiveStatus}
            streamTruncated={projection.truncated}
            streamDegraded={projection.degraded}
            streamDegradedReason={projection.degradedReason}
            onContinue={handleRecoverContinue}
            onDismissError={() => void handleDismissError()}
            dismissBusy={dismissBusy}
            hasPendingInteractions={pendingInteractions.length > 0}
            liveActivity={liveActivity}
            stallState={stallState}
            abortBusy={abortBusy}
            onAbort={() => void abortRun()}
          />

          {/* Structured approval / ask_user_question card (always visible without scrolling) */}
          {pendingInteractions.length > 0 && (
            <InteractionCard
              interactions={pendingInteractions}
              submittingId={submittingInteractionId}
              onRespond={(ans) => void respondToInteraction(ans)}
            />
          )}

          <QueuedPromptsDock
            items={promptQueue.items}
            paused={promptQueue.paused}
            pauseReason={promptQueue.pauseReason}
            isActiveTurn={isActiveTurn}
            busyIds={queueBusyIds}
            disabled={queueActionsDisabled}
            disabledReason={queueDisabledReason}
            onInsert={(queueId) => void insertQueuedPrompt(queueId)}
            onCancel={(queueId) => void cancelQueuedPrompt(queueId)}
          />

          {/* Direct Permission / Model / Effort / Mode strip (Desktop & Mobile unified) */}
          <ComposerControlStrip
            controlMode={session.control_mode}
            paneId={session.pane_id}
            config={liveConfig}
            busy={configBusy || sending}
            takeoverBusy={takeoverBusy}
            onUpdateConfig={(patch) => void updateSessionConfig(patch)}
            onTakeoverNative={() => void takeoverNative()}
          />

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

          <div className="relative flex items-end gap-1.5">
            {activeSlash && supportsSlashCommands && (
              <SlashCommandPopover
                ref={slashPopoverRef}
                commands={availableCommands}
                trigger={activeSlash.trigger}
                query={activeSlash.query}
                onSelect={handleSelectSlash}
                onClose={() => setActiveSlash(null)}
              />
            )}
            {!activeSlash && activeMention && supportsFileContext && !attachmentsDisabled && (
              <FileMentionPopover
                ref={mentionPopoverRef}
                client={client}
                machineId={session.machine_id}
                projectPath={session.project_path}
                query={activeMention.query}
                attachedPaths={attachedFilePathSet}
                onSelect={handleSelectMention}
                onClose={() => setActiveMention(null)}
              />
            )}
            <button
              type="button"
              disabled={
                !supportsSlashCommands ||
                Boolean(composerDisabled) ||
                sending ||
                pendingInteractions.length > 0
              }
              onClick={triggerSlashMenu}
              title={
                !isNativeControl
                  ? t("chat.view.slashRequiresNative")
                  : availableCommands.length === 0
                    ? t("chat.view.noSlashReported")
                    : allowDollarSkill
                      ? t("chat.view.slashAndDollarTitle")
                      : t("chat.view.slashTitle")
              }
              aria-label={t("chat.view.slashAria")}
              className="h-11 w-8 sm:w-9 shrink-0 inline-flex items-center justify-center rounded-xl border border-line bg-surface hover:bg-hover text-fg-muted hover:text-fg disabled:opacity-40 transition"
            >
              <Slash className="h-4 w-4" />
            </button>
            <button
              type="button"
              disabled={
                !supportsImages ||
                attachmentsDisabled ||
                sending ||
                processingImages ||
                pendingInteractions.length > 0 ||
                attachedImages.length >= MAX_PROMPT_IMAGES
              }
              onClick={() => imageInputRef.current?.click()}
              title={
                !isNativeControl
                  ? t("chat.view.imageRequiresNative")
                  : !supportsImages
                    ? t("chat.view.imageUnsupported")
                    : t("chat.view.attachImageCount", {
                        count: attachedImages.length,
                        max: MAX_PROMPT_IMAGES,
                      })
              }
              aria-label={t("chat.view.attachImageAria")}
              className="h-11 w-8 sm:w-9 shrink-0 inline-flex items-center justify-center rounded-xl border border-line bg-surface hover:bg-hover text-fg-muted hover:text-fg disabled:opacity-40 transition"
            >
              {processingImages ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <ImagePlus className="h-4 w-4" />
              )}
            </button>
            <button
              type="button"
              disabled={
                !supportsFileContext ||
                attachmentsDisabled ||
                sending ||
                pendingInteractions.length > 0 ||
                attachedFiles.length >= MAX_PROMPT_FILES
              }
              onClick={triggerAtMention}
              title={
                !supportsFileContext
                  ? t("chat.view.fileRequiresNative")
                  : t("chat.view.mentionFileCount", {
                      count: attachedFiles.length,
                      max: MAX_PROMPT_FILES,
                    })
              }
              aria-label={t("chat.view.attachFileAria")}
              className="h-11 w-8 sm:w-9 shrink-0 inline-flex items-center justify-center rounded-xl border border-line bg-surface hover:bg-hover text-fg-muted hover:text-fg disabled:opacity-40 transition"
            >
              <AtSign className="h-4 w-4" />
            </button>
            <div
              className={`flex-1 min-w-0 flex rounded-xl border border-line bg-input overflow-hidden focus-within:border-line-strong ${
                pendingInteractions.length > 0 || composerDisabled ? "opacity-50" : ""
              }`}
            >
              <textarea
                ref={textareaRef}
                rows={1}
                value={input}
                disabled={pendingInteractions.length > 0 || composerDisabled}
                onChange={(e) => {
                  setInput(e.target.value);
                  syncComposerTriggers(e.target.value, e.target.selectionStart);
                }}
                onClick={(e) =>
                  syncComposerTriggers(e.currentTarget.value, e.currentTarget.selectionStart)
                }
                onKeyUp={(e) => {
                  if (
                    e.key === "ArrowLeft" ||
                    e.key === "ArrowRight" ||
                    e.key === "Home" ||
                    e.key === "End"
                  ) {
                    syncComposerTriggers(e.currentTarget.value, e.currentTarget.selectionStart);
                  }
                }}
                onPaste={(e) => {
                  if (sending || attachmentsDisabled) return;
                  const items = Array.from(e.clipboardData?.files ?? []).filter((f) =>
                    f.type.startsWith("image/")
                  );
                  if (items.length > 0) {
                    e.preventDefault();
                    void addImageFiles(items);
                  }
                }}
                onCompositionStart={composerKeyboard.onCompositionStart}
                onCompositionEnd={composerKeyboard.onCompositionEnd}
                onBlur={composerKeyboard.onBlur}
                onKeyDown={composerKeyboard.onKeyDown}
                placeholder={composerPlaceholder ?? composerQueue.placeholder}
                className="w-full min-w-0 resize-none border-0 bg-transparent px-3.5 py-2.5 text-sm text-fg placeholder:text-fg-faint focus:outline-none leading-snug overflow-y-hidden composer-textarea-scrollbar"
              />
            </div>
            <button
              type="button"
              data-testid="composer-submit-button"
              disabled={
                sending ||
                processingImages ||
                !hasSendableContent ||
                queueActionsDisabled ||
                composerDisabled ||
                pendingInteractions.length > 0
              }
              onClick={() => void sendPrompt(input)}
              aria-label={composerQueue.submitLabel}
              title={queueDisabledReason ?? composerQueue.submitTitle}
              className={`h-11 shrink-0 inline-flex items-center justify-center gap-1 rounded-xl font-medium transition ${
                composerQueue.willQueue
                  ? "w-11 sm:w-auto sm:px-3 bg-info-solid hover:opacity-90 disabled:bg-hover disabled:text-fg-faint text-accent-fg text-xs"
                  : "w-11 bg-accent hover:bg-accent-hover disabled:bg-hover disabled:text-fg-faint text-accent-fg"
              }`}
            >
              <ArrowUp className="h-4 w-4 stroke-[2.25] shrink-0" />
              {composerQueue.willQueue && (
                <span className="hidden sm:inline">{t("chat.composer.queueLabel")}</span>
              )}
            </button>
          </div>
        </div>
      </div>

      {fileModal && (
        <FileViewerModal
          client={client}
          machineId={session.machine_id}
          projectPath={session.project_path}
          initialPath={fileModal.path}
          highlightStart={"startLine" in fileModal ? fileModal.startLine : undefined}
          highlightEnd={"endLine" in fileModal ? fileModal.endLine : undefined}
          onClose={() => setFileModal(null)}
        />
      )}
      {showDiff && (
        <GitDiffModal
          client={client}
          machineId={session.machine_id}
          projectPath={session.project_path}
          onClose={() => setShowDiff(false)}
        />
      )}
      {rewindTarget && (
        <RewindSessionModal
          client={client}
          session={session}
          targetMessage={rewindTarget}
          subsequentCount={Math.max(
            0,
            messages.length - 1 - messages.findIndex((m) => m.seq === rewindTarget.seq)
          )}
          submitting={rewindBusy}
          errorMsg={rewindErr}
          onClose={() => {
            setRewindErr("");
            setRewindTarget(null);
          }}
          onConfirm={(opts) => void confirmRewind(opts)}
        />
      )}
    </div>
  );
}
