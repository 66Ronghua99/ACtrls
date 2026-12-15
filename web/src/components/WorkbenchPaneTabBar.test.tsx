import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { SessionSummary } from "@actrls/protocol";
import type { WorkbenchPaneState, WorkbenchTab } from "../workbench/types.js";
import {
  WorkbenchAllTabsMenu,
  WorkbenchPaneTabBar,
  attachPopoverDismissListeners,
  attachTabStripObservers,
  computeTabOverflowState,
  handleTabStripWheelEvent,
  scrollActiveTabIntoView,
  scrollTabStripByDirection,
  type ResizeObserverLike,
} from "./WorkbenchPaneTabBar.js";

function makeTabs(count: number): WorkbenchTab[] {
  const tabs: WorkbenchTab[] = [{ id: "inbox", kind: "inbox", title: "Inbox" }];
  for (let i = 1; i < count; i++) {
    tabs.push({
      id: `file:m-1:/repo:src/file-${i}.ts`,
      kind: "file",
      machineId: "m-1",
      projectPath: "/repo",
      projectName: "repo",
      filePath: `src/file-${i}.ts`,
      title: `file-${i}.ts`,
    });
  }
  return tabs;
}

const SAMPLE_SESSION: SessionSummary = {
  machine_id: "m-1",
  agent_type: "agy",
  project_id: "p-1",
  project_name: "ACtrls",
  project_path: "/repo",
  is_git_repo: true,
  session_id: "s-1",
  title: "Live Session Title",
  status: "idle",
  control_mode: "native",
  last_content_seq: 2,
  last_read_seq: 2,
  has_unread: false,
  watched: false,
};

function createFakeEventTarget() {
  const listeners = new Map<
    string,
    Array<{ fn: EventListener; options?: boolean | AddEventListenerOptions }>
  >();

  return {
    listeners,
    addEventListener(
      type: string,
      fn: EventListener,
      options?: boolean | AddEventListenerOptions
    ) {
      const list = listeners.get(type) ?? [];
      list.push({ fn, options });
      listeners.set(type, list);
    },
    removeEventListener(type: string, fn: EventListener) {
      const list = listeners.get(type);
      if (!list) return;
      listeners.set(
        type,
        list.filter((entry) => entry.fn !== fn)
      );
    },
    dispatch(type: string, event: unknown) {
      const list = listeners.get(type) ?? [];
      for (const entry of list) {
        entry.fn(event as Event);
      }
    },
  };
}

function collectReactElements(
  node: React.ReactNode,
  predicate: (el: React.ReactElement<Record<string, unknown>>) => boolean,
  out: Array<React.ReactElement<Record<string, unknown>>> = []
): Array<React.ReactElement<Record<string, unknown>>> {
  if (!node) return out;
  if (Array.isArray(node)) {
    for (const child of node) {
      collectReactElements(child, predicate, out);
    }
    return out;
  }
  if (React.isValidElement(node)) {
    const el = node as React.ReactElement<Record<string, unknown>>;
    if (predicate(el)) {
      out.push(el);
    }
    const children = el.props.children as React.ReactNode | undefined;
    if (children !== undefined) {
      collectReactElements(children, predicate, out);
    }
  }
  return out;
}

describe("WorkbenchPaneTabBar overflow & wheel scrolling", () => {
  it("computes overflow and scroll-edge flags accurately", () => {
    expect(computeTabOverflowState({ scrollLeft: 0, scrollWidth: 200, clientWidth: 0 })).toEqual({
      hasOverflow: false,
      canScrollLeft: false,
      canScrollRight: false,
    });
    expect(computeTabOverflowState({ scrollLeft: 0, scrollWidth: 200, clientWidth: 200 })).toEqual({
      hasOverflow: false,
      canScrollLeft: false,
      canScrollRight: false,
    });
    expect(computeTabOverflowState({ scrollLeft: 0, scrollWidth: 600, clientWidth: 200 })).toEqual({
      hasOverflow: true,
      canScrollLeft: false,
      canScrollRight: true,
    });
    expect(computeTabOverflowState({ scrollLeft: 150, scrollWidth: 600, clientWidth: 200 })).toEqual({
      hasOverflow: true,
      canScrollLeft: true,
      canScrollRight: true,
    });
    expect(computeTabOverflowState({ scrollLeft: 400, scrollWidth: 600, clientWidth: 200 })).toEqual({
      hasOverflow: true,
      canScrollLeft: true,
      canScrollRight: false,
    });
  });

  it("translates vertical wheel into horizontal scrollLeft and only preventsDefault when overflowing in-direction", () => {
    const el = { scrollLeft: 0, scrollWidth: 600, clientWidth: 200 };

    // At left edge, scrolling up (left) should NOT preventDefault
    const upAtLeft = { deltaX: 0, deltaY: -80, preventDefault: vi.fn() };
    expect(handleTabStripWheelEvent(el, upAtLeft)).toBe(false);
    expect(upAtLeft.preventDefault).not.toHaveBeenCalled();
    expect(el.scrollLeft).toBe(0);

    // Scrolling down (right) scrolls horizontally and prevents default
    const downRight = { deltaX: 0, deltaY: 120, preventDefault: vi.fn() };
    expect(handleTabStripWheelEvent(el, downRight)).toBe(true);
    expect(downRight.preventDefault).toHaveBeenCalledTimes(1);
    expect(el.scrollLeft).toBe(120);

    // Line-mode deltaY scales cleanly
    const lineDown = { deltaX: 0, deltaY: 5, deltaMode: 1, preventDefault: vi.fn() };
    expect(handleTabStripWheelEvent(el, lineDown)).toBe(true);
    expect(lineDown.preventDefault).toHaveBeenCalledTimes(1);
    expect(el.scrollLeft).toBe(240);

    // Clamps to maxScrollLeft (400)
    const bigDown = { deltaX: 0, deltaY: 500, preventDefault: vi.fn() };
    expect(handleTabStripWheelEvent(el, bigDown)).toBe(true);
    expect(bigDown.preventDefault).toHaveBeenCalledTimes(1);
    expect(el.scrollLeft).toBe(400);

    // At right edge, scrolling further right should NOT preventDefault
    const downAtRight = { deltaX: 0, deltaY: 60, preventDefault: vi.fn() };
    expect(handleTabStripWheelEvent(el, downAtRight)).toBe(false);
    expect(downAtRight.preventDefault).not.toHaveBeenCalled();

    // Horizontal trackpad events (deltaX !== 0) and pinch-zoom (ctrlKey) are not intercepted
    el.scrollLeft = 100;
    const trackpad = { deltaX: 25, deltaY: 40, preventDefault: vi.fn() };
    expect(handleTabStripWheelEvent(el, trackpad)).toBe(false);
    expect(trackpad.preventDefault).not.toHaveBeenCalled();

    const pinch = { deltaX: 0, deltaY: 40, ctrlKey: true, preventDefault: vi.fn() };
    expect(handleTabStripWheelEvent(el, pinch)).toBe(false);
    expect(pinch.preventDefault).not.toHaveBeenCalled();

    // Non-overflowing strip never calls preventDefault or mutates scrollLeft
    const nonOverflow = { scrollLeft: 0, scrollWidth: 200, clientWidth: 200 };
    const wheel = { deltaX: 0, deltaY: 100, preventDefault: vi.fn() };
    expect(handleTabStripWheelEvent(nonOverflow, wheel)).toBe(false);
    expect(wheel.preventDefault).not.toHaveBeenCalled();
    expect(nonOverflow.scrollLeft).toBe(0);
  });

  it("scrolls left/right via scrollBy when available and falls back to clamped scrollLeft", () => {
    const smoothSpy = vi.fn();
    const smoothEl = {
      scrollLeft: 0,
      scrollWidth: 800,
      clientWidth: 300,
      scrollBy: smoothSpy,
    };
    const nextRight = scrollTabStripByDirection(smoothEl, "right");
    expect(nextRight).toBe(210);
    expect(smoothSpy).toHaveBeenCalledWith({ left: 210, behavior: "smooth" });

    const fallbackEl = {
      scrollLeft: 50,
      scrollWidth: 800,
      clientWidth: 300,
    };
    expect(scrollTabStripByDirection(fallbackEl, "left")).toBe(0);
    expect(fallbackEl.scrollLeft).toBe(0);

    expect(scrollTabStripByDirection(fallbackEl, "right")).toBe(210);
    expect(fallbackEl.scrollLeft).toBe(210);
  });

  it("attaches non-passive wheel listener, passive scroll listener, and ResizeObserver with full cleanup", () => {
    const target = createFakeEventTarget();
    const fakeEl = Object.assign(target, {
      scrollLeft: 0,
      scrollWidth: 600,
      clientWidth: 200,
    });

    const roState: { cb: ResizeObserverCallback | null } = { cb: null };
    const observeSpy = vi.fn();
    const disconnectSpy = vi.fn();
    class FakeResizeObserver implements ResizeObserverLike {
      constructor(cb: ResizeObserverCallback) {
        roState.cb = cb;
      }
      observe(el: Element) {
        observeSpy(el);
      }
      disconnect() {
        disconnectSpy();
      }
    }

    const onOverflowChange = vi.fn();
    const cleanup = attachTabStripObservers(
      fakeEl as unknown as HTMLElement,
      { onOverflowChange },
      FakeResizeObserver
    );

    expect(observeSpy).toHaveBeenCalledWith(fakeEl);
    expect(target.listeners.get("wheel")).toHaveLength(1);
    expect(target.listeners.get("wheel")?.[0]?.options).toEqual({ passive: false });
    expect(target.listeners.get("scroll")).toHaveLength(1);
    expect(target.listeners.get("scroll")?.[0]?.options).toEqual({ passive: true });

    // ResizeObserver triggers overflow refresh
    roState.cb?.([], {} as ResizeObserver);
    expect(onOverflowChange).toHaveBeenCalledTimes(1);

    // Wheel event scrolls horizontally & refreshes overflow
    const wheelEvent = { deltaX: 0, deltaY: 90, preventDefault: vi.fn() };
    target.dispatch("wheel", wheelEvent);
    expect(fakeEl.scrollLeft).toBe(90);
    expect(wheelEvent.preventDefault).toHaveBeenCalledTimes(1);
    expect(onOverflowChange).toHaveBeenCalledTimes(2);

    // Scroll event refreshes overflow
    target.dispatch("scroll", {});
    expect(onOverflowChange).toHaveBeenCalledTimes(3);

    // Cleanup disconnects ResizeObserver and removes listeners
    cleanup();
    expect(disconnectSpy).toHaveBeenCalledTimes(1);
    expect(target.listeners.get("wheel")).toHaveLength(0);
    expect(target.listeners.get("scroll")).toHaveLength(0);
  });

  it("falls back to window resize listener and cleans it up when ResizeObserver is unavailable", () => {
    const target = createFakeEventTarget();
    const fakeWin = createFakeEventTarget();
    const fakeEl = Object.assign(target, {
      scrollLeft: 0,
      scrollWidth: 500,
      clientWidth: 200,
    });
    const onOverflowChange = vi.fn();

    const cleanup = attachTabStripObservers(
      fakeEl as unknown as HTMLElement,
      { onOverflowChange },
      undefined,
      fakeWin as unknown as Window
    );

    expect(fakeWin.listeners.get("resize")).toHaveLength(1);
    fakeWin.dispatch("resize", {});
    expect(onOverflowChange).toHaveBeenCalledTimes(1);

    cleanup();
    expect(fakeWin.listeners.get("resize")).toHaveLength(0);
  });
});

describe("WorkbenchPaneTabBar active tab auto-scroll", () => {
  it("calls scrollIntoView with nearest options when available", () => {
    const scrollIntoView = vi.fn();
    expect(scrollActiveTabIntoView({ scrollIntoView })).toBe(true);
    expect(scrollIntoView).toHaveBeenCalledWith({
      block: "nearest",
      inline: "nearest",
    });
  });

  it("guards gracefully when target is missing or scrollIntoView is undefined", () => {
    expect(scrollActiveTabIntoView(null)).toBe(false);
    expect(scrollActiveTabIntoView(undefined)).toBe(false);
    expect(scrollActiveTabIntoView({})).toBe(false);
  });
});

describe("WorkbenchPaneTabBar & All Tabs overflow dropdown rendering and dismissal", () => {
  const basePane: WorkbenchPaneState = {
    id: "primary",
    tabs: [
      ...makeTabs(3),
      {
        id: "session:m-1:agy:s-1",
        kind: "session",
        machineId: "m-1",
        agentType: "agy",
        sessionId: "s-1",
        projectId: "p-1",
        projectName: "ACtrls",
        projectPath: "/repo",
        title: "Stale Title",
      },
    ],
    activeTabId: "session:m-1:agy:s-1",
  };

  it("renders div[role=tablist] with min-w-0, slim scrollbar strip, and hides overflow controls when not overflowing", () => {
    const html = renderToStaticMarkup(
      React.createElement(WorkbenchPaneTabBar, {
        pane: basePane,
        currentTab: basePane.tabs[3],
        sessions: [SAMPLE_SESSION],
        isSplit: false,
        isFocused: true,
        isRightmostPane: true,
        rightSidebarOpen: false,
        dragTab: null,
        dropIndicator: null,
        isTabDragEvent: () => false,
        renderTabIcon: () => null,
        onStartTabDrag: () => {},
        onUpdateDropIndicator: () => {},
        onDropTab: () => {},
        onEndTabDrag: () => {},
        onSelectTab: () => {},
        onCloseTab: () => {},
        onSplitRight: () => {},
        onMoveTabToOtherPane: () => {},
        onToggleRightSidebar: () => {},
      })
    );

    expect(html).toContain('role="tablist"');
    expect(html).toContain("min-w-0");
    expect(html).toContain("tab-strip-scrollbar");
    expect(html).not.toContain("no-scrollbar");
    expect(html).toContain('draggable="true"');
    expect(html).toContain('aria-label="Split pane right"');
    expect(html).toContain('aria-label="Toggle File Tree sidebar"');
    expect(html).not.toContain('aria-label="Scroll tabs left"');
    expect(html).not.toContain('aria-label="Scroll tabs right"');
    expect(html).not.toContain('aria-label="All open tabs"');
  });

  it("renders accessible left/right scroll buttons, edge fades, and All Tabs menu when overflowing", () => {
    const html = renderToStaticMarkup(
      React.createElement(WorkbenchPaneTabBar, {
        pane: basePane,
        currentTab: basePane.tabs[3],
        sessions: [SAMPLE_SESSION],
        isSplit: true,
        isFocused: true,
        isRightmostPane: false,
        rightSidebarOpen: false,
        dragTab: null,
        dropIndicator: null,
        isTabDragEvent: () => false,
        renderTabIcon: () => null,
        onStartTabDrag: () => {},
        onUpdateDropIndicator: () => {},
        onDropTab: () => {},
        onEndTabDrag: () => {},
        onSelectTab: () => {},
        onCloseTab: () => {},
        onSplitRight: () => {},
        onMoveTabToOtherPane: () => {},
        onToggleRightSidebar: () => {},
        initialOverflowState: {
          hasOverflow: true,
          canScrollLeft: false,
          canScrollRight: true,
        },
        initialAllTabsOpen: true,
      })
    );

    expect(html).toContain('aria-label="Scroll tabs left"');
    expect(html).toContain('aria-label="Scroll tabs right"');
    expect(html).toContain('aria-label="All open tabs"');
    expect(html).toContain('aria-haspopup="menu"');
    expect(html).toContain('aria-expanded="true"');
    expect(html).not.toContain('data-testid="tab-overflow-fade-left"');
    expect(html).toContain('data-testid="tab-overflow-fade-right"');
    expect(html).toContain('role="menu"');
    expect(html).toContain("Open Tabs");
    expect(html).toContain("Live Session Title");
    expect(html).toContain('aria-current="true"');
    expect(html).toContain('aria-label="Move tab to other pane"');
  });

  it("wires select and close callbacks in WorkbenchAllTabsMenu without cross-triggering", () => {
    const onSelectTab = vi.fn();
    const onCloseTab = vi.fn();

    const tree = WorkbenchAllTabsMenu({
      paneId: "primary",
      tabs: basePane.tabs,
      activeTabId: basePane.activeTabId,
      sessions: [SAMPLE_SESSION],
      renderTabIcon: () => null,
      onSelectTab,
      onCloseTab,
    });

    const menuItems = collectReactElements(
      tree,
      (el) => el.type === "button" && el.props.role === "menuitem"
    );
    expect(menuItems).toHaveLength(4);

    // Click second tab item to select it
    (menuItems[1].props.onClick as () => void)();
    expect(onSelectTab).toHaveBeenCalledWith(basePane.tabs[1].id);
    expect(onCloseTab).not.toHaveBeenCalled();

    // Click close button for live session tab
    const closeButtons = collectReactElements(
      tree,
      (el) =>
        el.type === "button" &&
        typeof el.props["aria-label"] === "string" &&
        (el.props["aria-label"] as string) === "Close Live Session Title"
    );
    expect(closeButtons).toHaveLength(1);
    const stopPropagation = vi.fn();
    (closeButtons[0].props.onClick as (ev: { stopPropagation: () => void }) => void)({
      stopPropagation,
    });
    expect(stopPropagation).toHaveBeenCalledTimes(1);
    expect(onCloseTab).toHaveBeenCalledWith("session:m-1:agy:s-1");
    expect(onSelectTab).toHaveBeenCalledTimes(1);
  });

  it("dismisses All Tabs menu on outside pointerdown or Escape and cleans up document listeners", () => {
    const fakeDoc = createFakeEventTarget();
    const insideNode = {} as Node;
    const outsideNode = {} as Node;
    const container = {
      contains: (node: Node | null) => node === insideNode,
    };

    const onDismiss = vi.fn();
    const onKeyDownExtra = vi.fn();

    const cleanup = attachPopoverDismissListeners(
      container,
      onDismiss,
      onKeyDownExtra,
      fakeDoc as unknown as Document
    );

    expect(fakeDoc.listeners.get("pointerdown")).toHaveLength(1);
    expect(fakeDoc.listeners.get("keydown")).toHaveLength(1);

    // Click inside does NOT dismiss
    fakeDoc.dispatch("pointerdown", { target: insideNode });
    expect(onDismiss).not.toHaveBeenCalled();

    // Click outside dismisses with "outside"
    fakeDoc.dispatch("pointerdown", { target: outsideNode });
    expect(onDismiss).toHaveBeenCalledWith("outside");

    // Non-Escape key forwards to onKeyDownExtra
    const arrowEv = { key: "ArrowDown", preventDefault: vi.fn() };
    fakeDoc.dispatch("keydown", arrowEv);
    expect(onKeyDownExtra).toHaveBeenCalledWith(arrowEv);

    // Escape calls preventDefault and dismisses with "escape"
    const escEv = { key: "Escape", preventDefault: vi.fn() };
    fakeDoc.dispatch("keydown", escEv);
    expect(escEv.preventDefault).toHaveBeenCalledTimes(1);
    expect(onDismiss).toHaveBeenCalledWith("escape");

    // Cleanup removes listeners cleanly
    cleanup();
    expect(fakeDoc.listeners.get("pointerdown")).toHaveLength(0);
    expect(fakeDoc.listeners.get("keydown")).toHaveLength(0);
  });
});
