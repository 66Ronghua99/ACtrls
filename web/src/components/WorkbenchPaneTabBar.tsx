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
import type { SessionSummary } from "@hydra/protocol";
import type { PaneId, WorkbenchPaneState, WorkbenchTab } from "../workbench/types.js";
import { translate, useTranslation, type Locale, type MessageKey } from "../i18n/index.js";

const PANE_LABEL_KEYS: Record<PaneId, MessageKey> = {
  primary: "workbench.pane.primary",
  secondary: "workbench.pane.secondary",
};

function resolvePaneLabel(paneId: PaneId, locale: Locale = "en"): string {
  if (Object.hasOwn(PANE_LABEL_KEYS, paneId)) {
    return translate(locale, PANE_LABEL_KEYS[paneId]);
  }
  return paneId;
}

export const TAB_DRAG_MIME = "application/x-hydra-tab";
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
  sessions: SessionSummary[],
  locale: Locale = "en"
): string {
  if (tab.kind === "inbox") {
    return translate(locale, "nav.inbox");
  }
  if (tab.kind === "tasks") {
    return translate(locale, "nav.workflow");
  }
  if (tab.kind === "coworkers") {
    return translate(locale, "nav.coworkers");
  }
  if (tab.kind === "diff") {
    return translate(locale, "workbench.tabDiffPrefix", { name: tab.projectName });
  }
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
  const { t, locale } = useTranslation();
  return (
    <div
      ref={menuRef}
      role="menu"
      aria-label={t("workbench.allOpenTabsInPaneAria", { pane: resolvePaneLabel(paneId, locale) })}
      className="absolute right-0 top-full mt-1 z-50 w-64 max-w-[min(16rem,calc(100vw-2rem))] max-h-80 flex flex-col rounded-xl border border-line bg-surface p-1.5 shadow-2xl"
    >
      <div className="px-2 py-1 flex items-center justify-between text-[10px] font-medium uppercase tracking-wider text-fg-muted shrink-0">
        <span>{t("workbench.openTabsHeading")}</span>
        <span className="tabular-nums">{tabs.length}</span>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto space-y-0.5 py-0.5">
        {tabs.map((tab) => {
          const isActive = tab.id === activeTabId;
          const displayTitle = resolveTabDisplayTitle(tab, sessions, locale);
          return (
            <div
              key={tab.id}
              className={`group flex items-center gap-1 rounded-lg pr-1 transition ${
                isActive
                  ? "bg-active text-fg"
                  : "text-fg-secondary hover:bg-hover hover:text-fg"
              }`}
            >
              <button
                type="button"
                role="menuitem"
                aria-current={isActive ? "true" : undefined}
                onClick={() => onSelectTab(tab.id)}
                title={displayTitle}
                className="flex-1 min-w-0 flex items-center gap-2 rounded-lg px-2 py-1.5 text-left text-xs focus:outline-none focus:ring-1 focus:ring-accent-line"
              >
                {renderTabIcon(tab)}
                <span className="truncate flex-1 font-medium">{displayTitle}</span>
                {isActive && (
                  <Check className="h-3.5 w-3.5 text-accent-text shrink-0" aria-hidden="true" />
                )}
              </button>
              <button
                type="button"
                aria-label={t("workbench.closeTab", { title: displayTitle })}
                title={t("workbench.closeTab", { title: displayTitle })}
                onClick={(ev) => {
                  ev.stopPropagation();
                  onCloseTab(tab.id);
                }}
                className="h-5 w-5 inline-flex items-center justify-center rounded text-fg-muted hover:bg-active hover:text-fg transition shrink-0"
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
  const { t, locale } = useTranslation();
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
        .map((t) => `${t.id}:${resolveTabDisplayTitle(t, sessions, locale)}`)
        .join("|"),
    [pane.tabs, sessions, locale]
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
      aria-label={t("workbench.paneTabsAria", { pane: resolvePaneLabel(pane.id, locale) })}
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
      className={`h-9 min-w-0 shrink-0 flex items-center justify-between border-b border-line-subtle bg-surface-subtle select-none transition ${
        isSplit && isFocused ? "shadow-[inset_0_1px_0_var(--accent-border)]" : ""
      }`}
    >
      {overflow.hasOverflow && (
        <button
          type="button"
          onClick={() => handleScrollBy("left")}
          disabled={!overflow.canScrollLeft}
          title={t("workbench.scrollTabsLeft")}
          aria-label={t("workbench.scrollTabsLeft")}
          className={`h-full w-6 shrink-0 inline-flex items-center justify-center border-r border-line-subtle transition ${
            overflow.canScrollLeft
              ? "text-fg-muted hover:bg-hover hover:text-fg"
              : "text-fg-faint opacity-40 cursor-default"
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

            const displayTitle = resolveTabDisplayTitle(tab, sessions, locale);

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
                title={t("workbench.dragTabTitle", { title: displayTitle })}
                className={`group relative h-full min-w-[88px] max-w-[200px] shrink-0 flex items-center gap-1.5 px-2.5 border-r border-line-subtle cursor-grab active:cursor-grabbing transition text-[11.5px] ${
                  isBeingDragged ? "opacity-45" : ""
                } ${
                  isActiveTab
                    ? `bg-elevated ${
                        isFocused
                          ? "text-fg border-t-2 border-t-accent"
                          : "text-fg-secondary border-t-2 border-t-line-strong"
                      }`
                    : `${
                        isFocused
                          ? "text-fg-muted hover:text-fg-secondary"
                          : "text-fg-faint hover:text-fg-muted"
                      } hover:bg-hover border-t-2 border-t-transparent`
                }`}
              >
                {showDropBefore && (
                  <span
                    aria-hidden="true"
                    className="pointer-events-none absolute left-0 top-0.5 bottom-0.5 w-0.5 rounded-full bg-accent shadow-[0_0_6px_var(--accent-border)]"
                  />
                )}
                {showDropAfter && (
                  <span
                    aria-hidden="true"
                    className="pointer-events-none absolute right-0 top-0.5 bottom-0.5 w-0.5 rounded-full bg-accent shadow-[0_0_6px_var(--accent-border)]"
                  />
                )}
                {renderTabIcon(tab)}
                <span className="truncate font-medium flex-1">{displayTitle}</span>
                <button
                  type="button"
                  draggable={false}
                  aria-label={t("workbench.closeTab", { title: displayTitle })}
                  onMouseDown={(ev) => ev.preventDefault()}
                  onDragStart={(ev) => ev.preventDefault()}
                  onClick={(ev) => {
                    ev.stopPropagation();
                    onCloseTab(pane.id, tab.id);
                  }}
                  className={`h-4 w-4 inline-flex items-center justify-center rounded hover:bg-active text-fg-muted hover:text-fg transition shrink-0 ${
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
            className="pointer-events-none absolute left-0 top-0 bottom-0 w-4 bg-gradient-to-r from-surface-subtle to-transparent z-[1]"
          />
        )}
        {overflow.canScrollRight && (
          <span
            aria-hidden="true"
            data-testid="tab-overflow-fade-right"
            className="pointer-events-none absolute right-0 top-0 bottom-0 w-4 bg-gradient-to-l from-surface-subtle to-transparent z-[1]"
          />
        )}
      </div>

      {overflow.hasOverflow && (
        <div className="h-full flex items-center shrink-0 border-l border-line-subtle">
          <button
            type="button"
            onClick={() => handleScrollBy("right")}
            disabled={!overflow.canScrollRight}
            title={t("workbench.scrollTabsRight")}
            aria-label={t("workbench.scrollTabsRight")}
            className={`h-full w-6 shrink-0 inline-flex items-center justify-center border-r border-line-subtle transition ${
              overflow.canScrollRight
                ? "text-fg-muted hover:bg-hover hover:text-fg"
                : "text-fg-faint opacity-40 cursor-default"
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
              aria-label={t("workbench.allOpenTabs")}
              title={t("workbench.allOpenTabsCount", { count: pane.tabs.length })}
              className={`h-6 px-1.5 inline-flex items-center gap-0.5 rounded text-[11px] transition ${
                allTabsOpen
                  ? "bg-active text-fg"
                  : "text-fg-muted hover:bg-hover hover:text-fg"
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
      <div className="flex items-center gap-0.5 px-1.5 shrink-0 border-l border-line-subtle">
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
            title={t("workbench.splitPaneRightTitle")}
            aria-label={t("workbench.splitPaneRight")}
            className={`h-6 w-6 inline-flex items-center justify-center rounded transition ${
              dropIndicator?.edge === "split-right"
                ? "bg-accent-subtle text-accent-text"
                : "text-fg-muted hover:bg-hover hover:text-fg"
            }`}
          >
            <Columns2 className="h-3.5 w-3.5" />
          </button>
        )}
        {isSplit && currentTab && (
          <button
            type="button"
            onClick={() => onMoveTabToOtherPane(pane.id, currentTab.id)}
            title={t("workbench.moveTabOtherPane")}
            aria-label={t("workbench.moveTabOtherPane")}
            className="h-6 w-6 inline-flex items-center justify-center rounded text-fg-muted hover:bg-hover hover:text-fg transition"
          >
            <ArrowLeftRight className="h-3.5 w-3.5" />
          </button>
        )}
        {isRightmostPane && (
          <button
            type="button"
            onClick={onToggleRightSidebar}
            title={t("workbench.toggleFileTreeTitle")}
            aria-label={t("workbench.toggleFileTree")}
            aria-pressed={rightSidebarOpen}
            className={`h-6 px-1.5 inline-flex items-center gap-1 rounded text-[11px] transition ${
              rightSidebarOpen
                ? "bg-active text-fg"
                : "text-fg-muted hover:bg-hover hover:text-fg"
            }`}
          >
            {rightSidebarOpen ? (
              <PanelRightClose className="h-3.5 w-3.5" />
            ) : (
              <PanelRightOpen className="h-3.5 w-3.5" />
            )}
            <span className="hidden lg:inline">{t("nav.files")}</span>
          </button>
        )}
      </div>
    </div>
  );
}
