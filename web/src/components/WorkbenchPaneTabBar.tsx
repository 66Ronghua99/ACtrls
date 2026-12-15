import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  ArrowLeftRight,
  Check,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Columns2,
  PanelRightClose,
  PanelRightOpen,
  X,
} from "lucide-react";
import type { SessionSummary } from "@actrls/protocol";
import type { PaneId, WorkbenchPaneState, WorkbenchTab } from "../workbench/types.js";

export const TAB_DRAG_MIME = "application/x-actrls-tab";
export const TAB_OVERFLOW_EPSILON = 1;

export interface TabOverflowState {
  hasOverflow: boolean;
  canScrollLeft: boolean;
  canScrollRight: boolean;
}

export type TabDropIndicatorState = {
  paneId: PaneId;
  index: number;
  edge?: "split-right";
};

export interface WheelScrollTarget {
  scrollLeft: number;
  readonly scrollWidth: number;
  readonly clientWidth: number;
}

export interface WheelLikeEvent {
  deltaX: number;
  deltaY: number;
  deltaMode?: number;
  ctrlKey?: boolean;
  preventDefault: () => void;
}

const EMPTY_OVERFLOW: TabOverflowState = {
  hasOverflow: false,
  canScrollLeft: false,
  canScrollRight: false,
};

export function computeTabOverflowState(metrics: {
  scrollLeft: number;
  scrollWidth: number;
  clientWidth: number;
}): TabOverflowState {
  if (metrics.clientWidth <= 0) {
    return EMPTY_OVERFLOW;
  }
  const maxScrollLeft = Math.max(0, metrics.scrollWidth - metrics.clientWidth);
  if (maxScrollLeft <= TAB_OVERFLOW_EPSILON) {
    return EMPTY_OVERFLOW;
  }
  return {
    hasOverflow: true,
    canScrollLeft: metrics.scrollLeft > TAB_OVERFLOW_EPSILON,
    canScrollRight: metrics.scrollLeft < maxScrollLeft - TAB_OVERFLOW_EPSILON,
  };
}

export function normalizeWheelDeltaY(
  event: Pick<WheelLikeEvent, "deltaY" | "deltaMode">,
  clientWidth: number
): number {
  const mode = event.deltaMode ?? 0;
  if (mode === 1) {
    return event.deltaY * 24;
  }
  if (mode === 2) {
    return event.deltaY * Math.max(clientWidth, 100);
  }
  return event.deltaY;
}

export function handleTabStripWheelEvent(
  el: WheelScrollTarget,
  event: WheelLikeEvent
): boolean {
  if (event.ctrlKey) return false;
  if (event.deltaY === 0 || event.deltaX !== 0) return false;
  if (el.clientWidth <= 0) return false;

  const maxScrollLeft = Math.max(0, el.scrollWidth - el.clientWidth);
  if (maxScrollLeft <= TAB_OVERFLOW_EPSILON) return false;

  const delta = normalizeWheelDeltaY(event, el.clientWidth);
  if (delta === 0) return false;

  const canScrollInDirection =
    delta > 0
      ? el.scrollLeft < maxScrollLeft - TAB_OVERFLOW_EPSILON
      : el.scrollLeft > TAB_OVERFLOW_EPSILON;

  if (!canScrollInDirection) return false;

  const nextScrollLeft = Math.max(0, Math.min(maxScrollLeft, el.scrollLeft + delta));
  el.scrollLeft = nextScrollLeft;
  event.preventDefault();
  return true;
}

export function computeTabScrollStep(clientWidth: number): number {
  return Math.max(120, Math.round(clientWidth * 0.7));
}

export function scrollTabStripByDirection(
  el: WheelScrollTarget & {
    scrollBy?: (options: ScrollToOptions) => void;
  },
  direction: "left" | "right"
): number {
  const maxScrollLeft = Math.max(0, el.scrollWidth - el.clientWidth);
  const step = computeTabScrollStep(el.clientWidth);
  const delta = direction === "left" ? -step : step;
  const target = Math.max(0, Math.min(maxScrollLeft, el.scrollLeft + delta));

  if (typeof el.scrollBy === "function") {
    try {
      el.scrollBy({ left: delta, behavior: "smooth" });
      return target;
    } catch {
      // Fallback for environments where scrollBy does not support options object
    }
  }
  el.scrollLeft = target;
  return target;
}

export function scrollActiveTabIntoView(
  tabElement: { scrollIntoView?: (options?: ScrollIntoViewOptions) => void } | null | undefined
): boolean {
  if (!tabElement || typeof tabElement.scrollIntoView !== "function") {
    return false;
  }
  tabElement.scrollIntoView({ block: "nearest", inline: "nearest" });
  return true;
}

export interface ResizeObserverLike {
  observe: (target: Element) => void;
  disconnect: () => void;
}

export type ResizeObserverCtorLike = new (
  callback: ResizeObserverCallback
) => ResizeObserverLike;

export function attachTabStripObservers(
  el: HTMLElement,
  callbacks: {
    onOverflowChange: () => void;
  },
  ResizeObserverCtor: ResizeObserverCtorLike | undefined =
    typeof ResizeObserver !== "undefined" ? ResizeObserver : undefined,
  win: Pick<Window, "addEventListener" | "removeEventListener"> | undefined =
    typeof window !== "undefined" ? window : undefined
): () => void {
  const onScroll = () => {
    callbacks.onOverflowChange();
  };

  const onWheel = (event: WheelEvent) => {
    if (handleTabStripWheelEvent(el, event)) {
      callbacks.onOverflowChange();
    }
  };

  el.addEventListener("scroll", onScroll, { passive: true });
  el.addEventListener("wheel", onWheel, { passive: false });

  let ro: ResizeObserverLike | null = null;
  let usingWindowResize = false;

  if (ResizeObserverCtor) {
    ro = new ResizeObserverCtor(() => {
      callbacks.onOverflowChange();
    });
    ro.observe(el);
  } else if (win) {
    usingWindowResize = true;
    win.addEventListener("resize", onScroll);
  }

  return () => {
    el.removeEventListener("scroll", onScroll);
    el.removeEventListener("wheel", onWheel);
    if (ro) {
      ro.disconnect();
    }
    if (usingWindowResize && win) {
      win.removeEventListener("resize", onScroll);
    }
  };
}

export type PopoverDismissReason = "outside" | "escape";

export function attachPopoverDismissListeners(
  container: Pick<HTMLElement, "contains"> | null,
  onDismiss: (reason: PopoverDismissReason) => void,
  onKeyDownExtra?: (event: KeyboardEvent) => void,
  doc: Pick<Document, "addEventListener" | "removeEventListener"> | undefined =
    typeof document !== "undefined" ? document : undefined
): () => void {
  if (!doc) {
    return () => {};
  }

  const onPointerDown = (event: Event) => {
    const target = (event as PointerEvent).target as Node | null;
    if (container && target && !container.contains(target)) {
      onDismiss("outside");
    }
  };

  const onKeyDown = (event: Event) => {
    const keyEvent = event as KeyboardEvent;
    if (keyEvent.key === "Escape") {
      keyEvent.preventDefault();
      onDismiss("escape");
      return;
    }
    onKeyDownExtra?.(keyEvent);
  };

  doc.addEventListener("pointerdown", onPointerDown);
  doc.addEventListener("keydown", onKeyDown);

  return () => {
    doc.removeEventListener("pointerdown", onPointerDown);
    doc.removeEventListener("keydown", onKeyDown);
  };
}

export function resolveTabDisplayTitle(
  tab: WorkbenchTab,
  sessions: SessionSummary[]
): string {
  if (tab.kind !== "session") {
    return tab.title;
  }
  return (
    sessions.find(
      (s) =>
        s.machine_id === tab.machineId &&
        s.agent_type === tab.agentType &&
        s.session_id === tab.sessionId
    )?.title || tab.title
  );
}

export interface WorkbenchAllTabsMenuProps {
  paneId: PaneId;
  tabs: WorkbenchTab[];
  activeTabId: string | null;
  sessions: SessionSummary[];
  renderTabIcon: (tab: WorkbenchTab) => React.ReactNode;
  onSelectTab: (tabId: string) => void;
  onCloseTab: (tabId: string) => void;
  menuRef?: React.RefObject<HTMLDivElement | null>;
}

export function WorkbenchAllTabsMenu({
  paneId,
  tabs,
  activeTabId,
  sessions,
  renderTabIcon,
  onSelectTab,
  onCloseTab,
  menuRef,
}: WorkbenchAllTabsMenuProps) {
  return (
    <div
      ref={menuRef}
      role="menu"
      aria-label={`All open tabs in ${paneId} pane`}
      className="absolute right-0 top-full mt-1 z-50 w-64 max-w-[min(16rem,calc(100vw-2rem))] max-h-80 flex flex-col rounded-xl border border-white/[0.09] bg-[#111318] p-1.5 shadow-2xl"
    >
      <div className="px-2 py-1 flex items-center justify-between text-[10px] font-medium uppercase tracking-wider text-zinc-500 shrink-0">
        <span>Open Tabs</span>
        <span className="tabular-nums">{tabs.length}</span>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto space-y-0.5 py-0.5">
        {tabs.map((tab) => {
          const isActive = tab.id === activeTabId;
          const displayTitle = resolveTabDisplayTitle(tab, sessions);
          return (
            <div
              key={tab.id}
              className={`group flex items-center gap-1 rounded-lg pr-1 transition ${
                isActive
                  ? "bg-white/[0.08] text-zinc-100"
                  : "text-zinc-300 hover:bg-white/[0.04] hover:text-zinc-100"
              }`}
            >
              <button
                type="button"
                role="menuitem"
                aria-current={isActive ? "true" : undefined}
                onClick={() => onSelectTab(tab.id)}
                title={displayTitle}
                className="flex-1 min-w-0 flex items-center gap-2 rounded-lg px-2 py-1.5 text-left text-xs focus:outline-none focus:ring-1 focus:ring-indigo-400/60"
              >
                {renderTabIcon(tab)}
                <span className="truncate flex-1 font-medium">{displayTitle}</span>
                {isActive && (
                  <Check className="h-3.5 w-3.5 text-[#7C8AFF] shrink-0" aria-hidden="true" />
                )}
              </button>
              <button
                type="button"
                aria-label={`Close ${displayTitle}`}
                title={`Close ${displayTitle}`}
                onClick={(ev) => {
                  ev.stopPropagation();
                  onCloseTab(tab.id);
                }}
                className="h-5 w-5 inline-flex items-center justify-center rounded text-zinc-500 hover:bg-white/[0.1] hover:text-zinc-100 transition shrink-0"
              >
                <X className="h-3 w-3 pointer-events-none" />
              </button>
            </div>
          );
        })}
      </div>
    </div>
  );
}

export interface WorkbenchPaneTabBarProps {
  pane: WorkbenchPaneState;
  currentTab: WorkbenchTab | null;
  sessions: SessionSummary[];
  isSplit: boolean;
  isFocused: boolean;
  isRightmostPane: boolean;
  rightSidebarOpen: boolean;
  dragTab: { paneId: PaneId; tabId: string } | null;
  dropIndicator: TabDropIndicatorState | null;
  isTabDragEvent: (ev: React.DragEvent) => boolean;
  renderTabIcon: (tab: WorkbenchTab) => React.ReactNode;
  onStartTabDrag: (paneId: PaneId, tabId: string) => void;
  onUpdateDropIndicator: (next: TabDropIndicatorState | null) => void;
  onDropTab: (params: {
    fromPaneId: PaneId;
    tabId: string;
    toPaneId: PaneId;
    toIndex?: number;
  }) => void;
  onEndTabDrag: () => void;
  onSelectTab: (paneId: PaneId, tabId: string) => void;
  onCloseTab: (paneId: PaneId, tabId: string) => void;
  onSplitRight: (paneId: PaneId) => void;
  onMoveTabToOtherPane: (paneId: PaneId, tabId: string) => void;
  onToggleRightSidebar: () => void;
  initialOverflowState?: TabOverflowState;
  initialAllTabsOpen?: boolean;
}

export function WorkbenchPaneTabBar({
  pane,
  currentTab,
  sessions,
  isSplit,
  isFocused,
  isRightmostPane,
  rightSidebarOpen,
  dragTab,
  dropIndicator,
  isTabDragEvent,
  renderTabIcon,
  onStartTabDrag,
  onUpdateDropIndicator,
  onDropTab,
  onEndTabDrag,
  onSelectTab,
  onCloseTab,
  onSplitRight,
  onMoveTabToOtherPane,
  onToggleRightSidebar,
  initialOverflowState,
  initialAllTabsOpen = false,
}: WorkbenchPaneTabBarProps) {
  const tabStripRef = useRef<HTMLDivElement | null>(null);
  const tabElementsRef = useRef<Map<string, HTMLDivElement>>(new Map());
  const menuContainerRef = useRef<HTMLDivElement | null>(null);
  const menuTriggerRef = useRef<HTMLButtonElement | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);

  const [overflow, setOverflow] = useState<TabOverflowState>(
    initialOverflowState ?? EMPTY_OVERFLOW
  );
  const [allTabsOpen, setAllTabsOpen] = useState(initialAllTabsOpen);

  const syncOverflow = useCallback(() => {
    const el = tabStripRef.current;
    if (!el) return;
    const next = computeTabOverflowState(el);
    setOverflow((prev) =>
      prev.hasOverflow === next.hasOverflow &&
      prev.canScrollLeft === next.canScrollLeft &&
      prev.canScrollRight === next.canScrollRight
        ? prev
        : next
    );
  }, []);

  const tabLayoutSignature = useMemo(
    () =>
      pane.tabs
        .map((t) => `${t.id}:${resolveTabDisplayTitle(t, sessions)}`)
        .join("|"),
    [pane.tabs, sessions]
  );

  useEffect(() => {
    const el = tabStripRef.current;
    if (!el) return;
    syncOverflow();
    return attachTabStripObservers(el, { onOverflowChange: syncOverflow });
  }, [syncOverflow]);

  useEffect(() => {
    syncOverflow();
  }, [tabLayoutSignature, syncOverflow]);

  useEffect(() => {
    if (!overflow.hasOverflow && allTabsOpen) {
      setAllTabsOpen(false);
    }
  }, [overflow.hasOverflow, allTabsOpen]);

  useEffect(() => {
    if (!pane.activeTabId) return;
    const activeEl =
      tabElementsRef.current.get(pane.activeTabId) ??
      tabStripRef.current?.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]') ??
      null;
    if (scrollActiveTabIntoView(activeEl)) {
      syncOverflow();
    }
  }, [pane.activeTabId, overflow.hasOverflow, syncOverflow]);

  useEffect(() => {
    if (!allTabsOpen) return;

    const getMenuItems = (): HTMLButtonElement[] =>
      menuRef.current
        ? Array.from(menuRef.current.querySelectorAll<HTMLButtonElement>('button[role="menuitem"]'))
        : [];

    const items = getMenuItems();
    const activeItem =
      items.find((el) => el.getAttribute("aria-current") === "true") ?? items[0];
    activeItem?.focus();

    return attachPopoverDismissListeners(
      menuContainerRef.current,
      (reason) => {
        setAllTabsOpen(false);
        if (reason === "escape") {
          menuTriggerRef.current?.focus();
        }
      },
      (e) => {
        if (
          e.key === "ArrowDown" ||
          e.key === "ArrowUp" ||
          e.key === "Home" ||
          e.key === "End"
        ) {
          const currentItems = getMenuItems();
          if (currentItems.length === 0) return;
          e.preventDefault();
          const activeIdx = currentItems.indexOf(document.activeElement as HTMLButtonElement);
          let nextIdx = 0;
          if (e.key === "ArrowDown") {
            nextIdx = activeIdx >= 0 ? (activeIdx + 1) % currentItems.length : 0;
          } else if (e.key === "ArrowUp") {
            nextIdx =
              activeIdx >= 0
                ? (activeIdx - 1 + currentItems.length) % currentItems.length
                : currentItems.length - 1;
          } else if (e.key === "End") {
            nextIdx = currentItems.length - 1;
          }
          currentItems[nextIdx]?.focus();
        }
      }
    );
  }, [allTabsOpen]);

  const handleScrollBy = (direction: "left" | "right") => {
    const el = tabStripRef.current;
    if (!el) return;
    scrollTabStripByDirection(el, direction);
    syncOverflow();
  };

  const handleSelectFromMenu = (tabId: string) => {
    onSelectTab(pane.id, tabId);
    setAllTabsOpen(false);
    const targetEl = tabElementsRef.current.get(tabId);
    if (scrollActiveTabIntoView(targetEl)) {
      syncOverflow();
    }
  };

  return (
    <div
      role="tablist"
      aria-label={`${pane.id} workbench tabs`}
      onDragOver={(e) => {
        if (!isTabDragEvent(e)) return;
        e.preventDefault();
        e.dataTransfer.dropEffect = "move";
        onUpdateDropIndicator({ paneId: pane.id, index: pane.tabs.length });
      }}
      onDragLeave={(e) => {
        if (!dragTab) return;
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
          onUpdateDropIndicator(null);
        }
      }}
      onDrop={(e) => {
        if (!isTabDragEvent(e) || !dragTab) return;
        e.preventDefault();
        const targetIndex =
          dropIndicator && dropIndicator.paneId === pane.id && !dropIndicator.edge
            ? dropIndicator.index
            : pane.tabs.length;
        onDropTab({
          fromPaneId: dragTab.paneId,
          tabId: dragTab.tabId,
          toPaneId: pane.id,
          toIndex: targetIndex,
        });
        onEndTabDrag();
      }}
      className={`h-9 min-w-0 shrink-0 flex items-center justify-between border-b border-white/[0.06] bg-[#0D0F14] select-none transition ${
        isSplit && isFocused ? "shadow-[inset_0_1px_0_rgba(124,138,255,0.35)]" : ""
      }`}
    >
      {overflow.hasOverflow && (
        <button
          type="button"
          onClick={() => handleScrollBy("left")}
          disabled={!overflow.canScrollLeft}
          title="Scroll tabs left"
          aria-label="Scroll tabs left"
          className={`h-full w-6 shrink-0 inline-flex items-center justify-center border-r border-white/[0.05] transition ${
            overflow.canScrollLeft
              ? "text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100"
              : "text-zinc-600 opacity-40 cursor-default"
          }`}
        >
          <ChevronLeft className="h-3.5 w-3.5" />
        </button>
      )}

      <div className="relative flex-1 min-w-0 h-full overflow-hidden">
        <div
          ref={tabStripRef}
          className="w-full h-full flex items-stretch overflow-x-auto tab-strip-scrollbar"
        >
          {pane.tabs.map((tab, tabIdx) => {
            const isActiveTab = tab.id === pane.activeTabId;
            const isBeingDragged =
              dragTab?.paneId === pane.id && dragTab?.tabId === tab.id;
            const showDropBefore =
              Boolean(dragTab) &&
              dropIndicator?.paneId === pane.id &&
              !dropIndicator.edge &&
              dropIndicator.index === tabIdx;
            const showDropAfter =
              Boolean(dragTab) &&
              dropIndicator?.paneId === pane.id &&
              !dropIndicator.edge &&
              tabIdx === pane.tabs.length - 1 &&
              dropIndicator.index === pane.tabs.length;

            const displayTitle = resolveTabDisplayTitle(tab, sessions);

            return (
              <div
                key={tab.id}
                ref={(node) => {
                  if (node) {
                    tabElementsRef.current.set(tab.id, node);
                  } else {
                    tabElementsRef.current.delete(tab.id);
                  }
                }}
                role="tab"
                aria-selected={isActiveTab}
                data-tab-id={tab.id}
                draggable
                onDragStart={(ev) => {
                  setAllTabsOpen(false);
                  ev.dataTransfer.effectAllowed = "move";
                  ev.dataTransfer.setData(
                    TAB_DRAG_MIME,
                    JSON.stringify({ paneId: pane.id, tabId: tab.id })
                  );
                  onStartTabDrag(pane.id, tab.id);
                }}
                onDragOver={(ev) => {
                  if (!isTabDragEvent(ev)) return;
                  ev.preventDefault();
                  ev.stopPropagation();
                  ev.dataTransfer.dropEffect = "move";
                  const rect = ev.currentTarget.getBoundingClientRect();
                  const insertIdx =
                    ev.clientX < rect.left + rect.width / 2 ? tabIdx : tabIdx + 1;
                  onUpdateDropIndicator({ paneId: pane.id, index: insertIdx });
                }}
                onDrop={(ev) => {
                  if (!isTabDragEvent(ev) || !dragTab) return;
                  ev.preventDefault();
                  ev.stopPropagation();
                  const rect = ev.currentTarget.getBoundingClientRect();
                  const insertIdx =
                    ev.clientX < rect.left + rect.width / 2 ? tabIdx : tabIdx + 1;
                  onDropTab({
                    fromPaneId: dragTab.paneId,
                    tabId: dragTab.tabId,
                    toPaneId: pane.id,
                    toIndex: insertIdx,
                  });
                  onEndTabDrag();
                }}
                onDragEnd={() => {
                  onEndTabDrag();
                }}
                onClick={() => onSelectTab(pane.id, tab.id)}
                title={`${displayTitle} (drag to reorder or move between panes)`}
                className={`group relative h-full min-w-[88px] max-w-[200px] shrink-0 flex items-center gap-1.5 px-2.5 border-r border-white/[0.05] cursor-grab active:cursor-grabbing transition text-[11.5px] ${
                  isBeingDragged ? "opacity-45" : ""
                } ${
                  isActiveTab
                    ? `bg-[#171A21] ${
                        isFocused
                          ? "text-zinc-100 border-t-2 border-t-[#7C8AFF]"
                          : "text-zinc-300 border-t-2 border-t-white/25"
                      }`
                    : `${
                        isFocused
                          ? "text-zinc-400 hover:text-zinc-200"
                          : "text-zinc-500 hover:text-zinc-300"
                      } hover:bg-white/[0.03] border-t-2 border-t-transparent`
                }`}
              >
                {showDropBefore && (
                  <span
                    aria-hidden="true"
                    className="pointer-events-none absolute left-0 top-0.5 bottom-0.5 w-0.5 rounded-full bg-[#7C8AFF] shadow-[0_0_6px_rgba(124,138,255,0.85)]"
                  />
                )}
                {showDropAfter && (
                  <span
                    aria-hidden="true"
                    className="pointer-events-none absolute right-0 top-0.5 bottom-0.5 w-0.5 rounded-full bg-[#7C8AFF] shadow-[0_0_6px_rgba(124,138,255,0.85)]"
                  />
                )}
                {renderTabIcon(tab)}
                <span className="truncate font-medium flex-1">{displayTitle}</span>
                <button
                  type="button"
                  draggable={false}
                  aria-label={`Close ${displayTitle}`}
                  onMouseDown={(ev) => ev.preventDefault()}
                  onDragStart={(ev) => ev.preventDefault()}
                  onClick={(ev) => {
                    ev.stopPropagation();
                    onCloseTab(pane.id, tab.id);
                  }}
                  className={`h-4 w-4 inline-flex items-center justify-center rounded hover:bg-white/[0.12] text-zinc-400 hover:text-zinc-100 transition shrink-0 ${
                    isActiveTab ? "opacity-80" : "opacity-0 group-hover:opacity-100"
                  }`}
                >
                  <X className="h-3 w-3 pointer-events-none" />
                </button>
              </div>
            );
          })}
        </div>

        {overflow.canScrollLeft && (
          <span
            aria-hidden="true"
            data-testid="tab-overflow-fade-left"
            className="pointer-events-none absolute left-0 top-0 bottom-0 w-4 bg-gradient-to-r from-[#0D0F14] to-transparent z-[1]"
          />
        )}
        {overflow.canScrollRight && (
          <span
            aria-hidden="true"
            data-testid="tab-overflow-fade-right"
            className="pointer-events-none absolute right-0 top-0 bottom-0 w-4 bg-gradient-to-l from-[#0D0F14] to-transparent z-[1]"
          />
        )}
      </div>

      {overflow.hasOverflow && (
        <div className="h-full flex items-center shrink-0 border-l border-white/[0.05]">
          <button
            type="button"
            onClick={() => handleScrollBy("right")}
            disabled={!overflow.canScrollRight}
            title="Scroll tabs right"
            aria-label="Scroll tabs right"
            className={`h-full w-6 shrink-0 inline-flex items-center justify-center border-r border-white/[0.05] transition ${
              overflow.canScrollRight
                ? "text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100"
                : "text-zinc-600 opacity-40 cursor-default"
            }`}
          >
            <ChevronRight className="h-3.5 w-3.5" />
          </button>

          <div ref={menuContainerRef} className="relative h-full flex items-center px-1">
            <button
              ref={menuTriggerRef}
              type="button"
              onClick={() => setAllTabsOpen((v) => !v)}
              aria-haspopup="menu"
              aria-expanded={allTabsOpen}
              aria-label="All open tabs"
              title={`All open tabs (${pane.tabs.length})`}
              className={`h-6 px-1.5 inline-flex items-center gap-0.5 rounded text-[11px] transition ${
                allTabsOpen
                  ? "bg-white/[0.09] text-zinc-100"
                  : "text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100"
              }`}
            >
              <span className="tabular-nums font-medium">{pane.tabs.length}</span>
              <ChevronDown className="h-3 w-3" />
            </button>

            {allTabsOpen && (
              <WorkbenchAllTabsMenu
                paneId={pane.id}
                tabs={pane.tabs}
                activeTabId={pane.activeTabId}
                sessions={sessions}
                renderTabIcon={renderTabIcon}
                onSelectTab={handleSelectFromMenu}
                onCloseTab={(tabId) => onCloseTab(pane.id, tabId)}
                menuRef={menuRef}
              />
            )}
          </div>
        </div>
      )}

      {/* Pane actions: Split Right (also accepts tab drop to split!), Move Tab, Right File Tree Toggle */}
      <div className="flex items-center gap-0.5 px-1.5 shrink-0 border-l border-white/[0.05]">
        {currentTab && (
          <button
            type="button"
            onClick={() => onSplitRight(pane.id)}
            onDragOver={(ev) => {
              if (!isTabDragEvent(ev) || isSplit || pane.tabs.length <= 1) return;
              ev.preventDefault();
              ev.stopPropagation();
              ev.dataTransfer.dropEffect = "move";
              onUpdateDropIndicator({ paneId: "secondary", index: 0, edge: "split-right" });
            }}
            onDragLeave={(ev) => {
              if (!dragTab) return;
              if (!ev.currentTarget.contains(ev.relatedTarget as Node | null)) {
                onUpdateDropIndicator(null);
              }
            }}
            onDrop={(ev) => {
              if (!isTabDragEvent(ev) || !dragTab || isSplit || pane.tabs.length <= 1) return;
              ev.preventDefault();
              ev.stopPropagation();
              onDropTab({
                fromPaneId: dragTab.paneId,
                tabId: dragTab.tabId,
                toPaneId: "secondary",
              });
              onEndTabDrag();
            }}
            title="Split pane right (Cmd/Ctrl+\) · or drop a tab here to split"
            aria-label="Split pane right"
            className={`h-6 w-6 inline-flex items-center justify-center rounded transition ${
              dropIndicator?.edge === "split-right"
                ? "bg-[#7C8AFF]/25 text-[#9AA6FF]"
                : "text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100"
            }`}
          >
            <Columns2 className="h-3.5 w-3.5" />
          </button>
        )}
        {isSplit && currentTab && (
          <button
            type="button"
            onClick={() => onMoveTabToOtherPane(pane.id, currentTab.id)}
            title="Move tab to other pane"
            aria-label="Move tab to other pane"
            className="h-6 w-6 inline-flex items-center justify-center rounded text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition"
          >
            <ArrowLeftRight className="h-3.5 w-3.5" />
          </button>
        )}
        {isRightmostPane && (
          <button
            type="button"
            onClick={onToggleRightSidebar}
            title="Toggle File Tree sidebar (Cmd/Ctrl+Shift+E)"
            aria-label="Toggle File Tree sidebar"
            aria-pressed={rightSidebarOpen}
            className={`h-6 px-1.5 inline-flex items-center gap-1 rounded text-[11px] transition ${
              rightSidebarOpen
                ? "bg-white/[0.09] text-zinc-100"
                : "text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100"
            }`}
          >
            {rightSidebarOpen ? (
              <PanelRightClose className="h-3.5 w-3.5" />
            ) : (
              <PanelRightOpen className="h-3.5 w-3.5" />
            )}
            <span className="hidden lg:inline">Files</span>
          </button>
        )}
      </div>
    </div>
  );
}
