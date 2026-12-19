import type { WorkroomMessage } from "@hydra/protocol";

export const FEED_BOTTOM_STICKY_PX = 100;
export const FEED_BOTTOM_SMOOTH_LOCK_MS = 600;
export const OWNER_JUMP_HIGHLIGHT_MS = 1500;
export const OWNER_JUMP_PROGRAMMATIC_LOCK_MS = 450;

export function doMessagesMatchWorkroom(
  messages: ReadonlyArray<Pick<WorkroomMessage, "room_id">>,
  workroomId: string
): boolean {
  return (
    messages.length === 0 ||
    messages.every((m) => !m.room_id || m.room_id === workroomId)
  );
}

export function isOwnerRecipientToken(recipient: string): boolean {
  const clean = recipient.trim().toLowerCase();
  return clean === "owner" || clean === "@owner";
}

/**
 * Returns true when a Workroom message is directed to the Owner:
 * - Never matches Owner's own outgoing messages (`sender_type === "owner"`)
 * - Never matches `context_refresh` markers
 * - Never matches broadcast `@all` / `all` alone
 * - Matches `escalation` or `completion` kinds, OR any recipient equal to
 *   `owner` / `@owner` (case-insensitive, trimmed).
 */
export function isMessageAddressedToOwner(
  msg: Pick<WorkroomMessage, "kind" | "sender_type" | "recipients">
): boolean {
  if (msg.sender_type === "owner") return false;
  if (msg.kind === "context_refresh") return false;
  if (msg.kind === "escalation" || msg.kind === "completion") return true;
  const recipients = msg.recipients ?? [];
  return recipients.some(isOwnerRecipientToken);
}

export function getOwnerAddressedMessageIds(
  messages: ReadonlyArray<Pick<WorkroomMessage, "id" | "kind" | "sender_type" | "recipients">>
): number[] {
  const ids: number[] = [];
  for (const msg of messages) {
    if (isMessageAddressedToOwner(msg)) {
      ids.push(msg.id);
    }
  }
  return ids;
}

export interface OwnerJumpViewportState {
  aboveIds: ReadonlyArray<number>;
  visibleIds: ReadonlyArray<number>;
  belowIds: ReadonlyArray<number>;
}

export interface ResolveNextOwnerJumpParams {
  ownerMessageIds: ReadonlyArray<number>;
  direction: "prev" | "next";
  activeId: number | null;
  viewport?: OwnerJumpViewportState | null;
  /**
   * When true (e.g. rapid consecutive clicks while smooth scroll is still in
   * flight), trust `activeId` even if the viewport has not reached it yet.
   */
  activeLocked?: boolean;
}

export interface OwnerJumpResult {
  targetId: number;
  targetIndex: number;
}

/**
 * Resolves the next `@owner` message target for `↑` (`prev`) / `↓` (`next`):
 * - If no `@owner` messages exist, returns `null`.
 * - If only 1 exists, always targets index 0.
 * - If `activeId` is explicitly locked (rapid jump clicks) or currently visible,
 *   steps cyclically from `activeId`.
 * - Otherwise uses viewport geometry so that pressing `↑` from the bottom does
 *   NOT skip the latest `@owner` message that scrolled just above the viewport,
 *   and pressing `↓` from the top does NOT skip the earliest `@owner` below it.
 */
export function resolveNextOwnerJumpId(
  params: ResolveNextOwnerJumpParams
): OwnerJumpResult | null {
  const { ownerMessageIds, direction, activeId, viewport, activeLocked = false } = params;
  const len = ownerMessageIds.length;
  if (len === 0) return null;
  if (len === 1) {
    return { targetId: ownerMessageIds[0]!, targetIndex: 0 };
  }

  const activeIdx = activeId !== null ? ownerMessageIds.indexOf(activeId) : -1;
  const hasViewport = Boolean(viewport);
  const activeIsVisible =
    activeId !== null && Boolean(viewport?.visibleIds.includes(activeId));

  if (activeIdx !== -1 && (activeLocked || !hasViewport || activeIsVisible)) {
    const nextIdx = direction === "prev" ? (activeIdx - 1 + len) % len : (activeIdx + 1) % len;
    return { targetId: ownerMessageIds[nextIdx]!, targetIndex: nextIdx };
  }

  if (viewport) {
    if (viewport.visibleIds.length > 0) {
      const anchorId =
        direction === "prev"
          ? viewport.visibleIds[0]!
          : viewport.visibleIds[viewport.visibleIds.length - 1]!;
      const anchorIdx = ownerMessageIds.indexOf(anchorId);
      if (anchorIdx !== -1) {
        const nextIdx =
          direction === "prev" ? (anchorIdx - 1 + len) % len : (anchorIdx + 1) % len;
        return { targetId: ownerMessageIds[nextIdx]!, targetIndex: nextIdx };
      }
    }

    if (direction === "prev") {
      if (viewport.aboveIds.length > 0) {
        const targetId = viewport.aboveIds[viewport.aboveIds.length - 1]!;
        const targetIndex = ownerMessageIds.indexOf(targetId);
        if (targetIndex !== -1) {
          return { targetId, targetIndex };
        }
      }
      return { targetId: ownerMessageIds[len - 1]!, targetIndex: len - 1 };
    }

    if (viewport.belowIds.length > 0) {
      const targetId = viewport.belowIds[0]!;
      const targetIndex = ownerMessageIds.indexOf(targetId);
      if (targetIndex !== -1) {
        return { targetId, targetIndex };
      }
    }
    return { targetId: ownerMessageIds[0]!, targetIndex: 0 };
  }

  // Fallback when no viewport geometry and no activeId yet:
  // `prev` jumps to the newest @owner message; `next` jumps to the oldest.
  const fallbackIdx = direction === "prev" ? len - 1 : 0;
  return { targetId: ownerMessageIds[fallbackIdx]!, targetIndex: fallbackIdx };
}

export interface RectLike {
  top: number;
  bottom: number;
  height?: number;
}

/**
 * Classifies `@owner` message elements relative to the scroll container's
 * visible bounding box. Returns `null` if the container has no layout height.
 */
export function computeOwnerViewportState(
  containerRect: RectLike,
  ownerMessageIds: ReadonlyArray<number>,
  getItemRect: (id: number) => RectLike | null | undefined
): OwnerJumpViewportState | null {
  const containerHeight = containerRect.height ?? containerRect.bottom - containerRect.top;
  if (containerHeight <= 0) return null;

  const aboveIds: number[] = [];
  const visibleIds: number[] = [];
  const belowIds: number[] = [];

  for (const id of ownerMessageIds) {
    const rect = getItemRect(id);
    if (!rect) continue;
    if (rect.bottom <= containerRect.top + 1) {
      aboveIds.push(id);
    } else if (rect.top >= containerRect.bottom - 1) {
      belowIds.push(id);
    } else {
      visibleIds.push(id);
    }
  }

  return { aboveIds, visibleIds, belowIds };
}

export function isNearFeedBottom(
  metrics: Pick<HTMLElement, "scrollHeight" | "scrollTop" | "clientHeight">,
  stickyPx: number = FEED_BOTTOM_STICKY_PX
): boolean {
  const distanceFromBottom = metrics.scrollHeight - metrics.scrollTop - metrics.clientHeight;
  return distanceFromBottom <= stickyPx;
}

export function shouldShowFeedJumpBottom(
  metrics: Pick<HTMLElement, "scrollHeight" | "scrollTop" | "clientHeight">,
  stickyPx: number = FEED_BOTTOM_STICKY_PX
): boolean {
  const nearBottom = isNearFeedBottom(metrics, stickyPx);
  const hasOverflow = metrics.scrollHeight > metrics.clientHeight + stickyPx;
  return !nearBottom && hasOverflow;
}

export function computeScrollTopForTarget(
  containerScrollTop: number,
  containerTop: number,
  targetTop: number,
  paddingPx: number = 16
): number {
  return Math.max(0, containerScrollTop + (targetTop - containerTop) - paddingPx);
}

export function computePrependScrollTop(
  prevScrollTop: number,
  prevScrollHeight: number,
  nextScrollHeight: number
): number {
  const delta = Math.max(0, nextScrollHeight - prevScrollHeight);
  return prevScrollTop + delta;
}

export function scrollContainerTo(
  el: Pick<HTMLElement, "scrollTop"> & {
    scrollTo?: (options: ScrollToOptions) => void;
  },
  top: number,
  behavior: ScrollBehavior
): void {
  const clampedTop = Math.max(0, top);
  if (behavior === "instant" || typeof el.scrollTo !== "function") {
    el.scrollTop = clampedTop;
    return;
  }
  el.scrollTo({ top: clampedTop, behavior });
}
