import type React from "react";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { WorkroomMessage } from "@hydra/protocol";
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
  isNearFeedBottom,
  resolveNextOwnerJumpId,
  scrollContainerTo,
  shouldShowFeedJumpBottom,
} from "./roomFeedNavigation.js";

const useIsomorphicLayoutEffect =
  typeof window !== "undefined" ? useLayoutEffect : useEffect;

export interface UseRoomFeedScrollNavigationOptions {
  roomId: string;
  messages: ReadonlyArray<WorkroomMessage>;
  loadingMore: boolean;
  onLoadMore?: () => void;
}

export interface RoomFeedScrollNavigation {
  timelineRef: React.MutableRefObject<HTMLDivElement | null>;
  msgNodeRefs: React.MutableRefObject<Map<number, HTMLElement>>;
  showJumpBottom: boolean;
  activeOwnerMsgId: number | null;
  activeOwnerIndex: number;
  highlightedOwnerMsgId: number | null;
  ownerMessageIds: number[];
  scrollToBottom: (behavior?: ScrollBehavior, userTriggered?: boolean) => void;
  markPendingOwnSendScroll: () => void;
  handleTimelineScroll: () => void;
  handleUserScrollInterrupt: (
    e?: React.WheelEvent<HTMLDivElement> | React.TouchEvent<HTMLDivElement>
  ) => void;
  handleLoadMoreClick: () => void;
  jumpToOwnerMessage: (direction: "prev" | "next") => void;
}

export function useRoomFeedScrollNavigation({
  roomId,
  messages,
  loadingMore,
  onLoadMore,
}: UseRoomFeedScrollNavigationOptions): RoomFeedScrollNavigation {
  const [showJumpBottom, setShowJumpBottom] = useState(false);
  const [activeOwnerMsgId, setActiveOwnerMsgId] = useState<number | null>(null);
  const [highlightedOwnerMsgId, setHighlightedOwnerMsgId] = useState<number | null>(null);

  const timelineRef = useRef<HTMLDivElement | null>(null);
  const msgNodeRefs = useRef<Map<number, HTMLElement>>(new Map());
  const activeRoomIdRef = useRef<string>(roomId);
  activeRoomIdRef.current = roomId;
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

  const markPendingOwnSendScroll = useCallback(() => {
    pendingOwnSendScrollRef.current = true;
    isNearBottomRef.current = true;
  }, []);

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
    if (!loadingMore && prependAnchorRef.current?.roomId === roomId) {
      // Clear stale anchor if load-more completed without prepending messages.
      if (messages[0]?.id === prependAnchorRef.current.prevFirstId) {
        prependAnchorRef.current = null;
      }
    }
  }, [loadingMore, messages, roomId]);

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
    const roomChanged = prev.roomId !== roomId;
    const messagesMatchRoom = doMessagesMatchWorkroom(messages, roomId);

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
            prependAnchorRef.current && prependAnchorRef.current.roomId === roomId
              ? prependAnchorRef.current
              : lastKnownMetricsRef.current &&
                  lastKnownMetricsRef.current.roomId === roomId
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
        roomId,
        scrollHeight: el.scrollHeight,
        scrollTop: el.scrollTop,
      };
    }

    prevScrollMetaRef.current = {
      roomId,
      count: messages.length,
      firstId,
      lastId,
    };
  }, [roomId, messages, clearHighlightTimer, scrollToBottom, syncViewportIndicators]);

  return {
    timelineRef,
    msgNodeRefs,
    showJumpBottom,
    activeOwnerMsgId,
    activeOwnerIndex,
    highlightedOwnerMsgId,
    ownerMessageIds,
    scrollToBottom,
    markPendingOwnSendScroll,
    handleTimelineScroll,
    handleUserScrollInterrupt,
    handleLoadMoreClick,
    jumpToOwnerMessage,
  };
}
