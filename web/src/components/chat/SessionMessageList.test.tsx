import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ContentMessage } from "@hydra/protocol";
import { SessionMessageList, type SessionMessageListProps } from "./SessionMessageList.js";

const hookHarness = vi.hoisted(() => ({
  slots: [] as unknown[],
  cursor: 0,
  effects: [] as Array<{ deps: unknown[] | undefined; fn: () => void | (() => void) }>,
  prevDeps: [] as Array<unknown[] | undefined>,
  cleanups: [] as Array<(() => void) | undefined>,
}));

vi.mock("react", async (importOriginal) => {
  const actual = await importOriginal<typeof import("react")>();
  const useState = ((init: unknown) => {
    const idx = hookHarness.cursor++;
    if (idx >= hookHarness.slots.length) {
      hookHarness.slots.push(typeof init === "function" ? (init as () => unknown)() : init);
    }
    const setState = (next: unknown) => {
      hookHarness.slots[idx] =
        typeof next === "function"
          ? (next as (prev: unknown) => unknown)(hookHarness.slots[idx])
          : next;
    };
    return [hookHarness.slots[idx], setState];
  }) as unknown as typeof actual.useState;
  const useRef = ((init: unknown) => {
    const idx = hookHarness.cursor++;
    if (idx >= hookHarness.slots.length) {
      hookHarness.slots.push({ current: init });
    }
    return hookHarness.slots[idx];
  }) as unknown as typeof actual.useRef;
  const useCallback = ((fn: unknown, deps?: unknown[]) => {
    const idx = hookHarness.cursor++;
    const prev = hookHarness.slots[idx] as { fn: unknown; deps?: unknown[] } | undefined;
    if (!prev || depsChanged(prev.deps, deps)) {
      hookHarness.slots[idx] = { fn, deps };
    }
    return (hookHarness.slots[idx] as { fn: unknown }).fn;
  }) as unknown as typeof actual.useCallback;
  const useEffect = ((fn: () => void | (() => void), deps?: unknown[]) => {
    hookHarness.effects.push({ deps, fn });
  }) as unknown as typeof actual.useEffect;
  return {
    ...actual,
    default: { ...actual, useState, useRef, useCallback, useEffect },
    useState,
    useRef,
    useCallback,
    useEffect,
  };
});

function unmountHarness() {
  for (const cleanup of hookHarness.cleanups) {
    cleanup?.();
  }
  hookHarness.slots = [];
  hookHarness.cursor = 0;
  hookHarness.effects = [];
  hookHarness.prevDeps = [];
  hookHarness.cleanups = [];
}

function depsChanged(prev: unknown[] | undefined, next: unknown[] | undefined): boolean {
  if (!prev || !next || prev.length !== next.length) return true;
  return next.some((v, i) => !Object.is(v, prev[i]));
}

function renderList(props: SessionMessageListProps): React.ReactElement {
  hookHarness.cursor = 0;
  hookHarness.effects = [];
  const tree = SessionMessageList(props) as React.ReactElement;
  hookHarness.effects.forEach((eff, idx) => {
    if (depsChanged(hookHarness.prevDeps[idx], eff.deps)) {
      hookHarness.cleanups[idx]?.();
      const cleanup = eff.fn();
      hookHarness.cleanups[idx] = typeof cleanup === "function" ? cleanup : undefined;
      hookHarness.prevDeps[idx] = eff.deps;
    }
  });
  return tree;
}

function findElements(
  node: React.ReactNode,
  predicate: (el: React.ReactElement<Record<string, unknown>>) => boolean
): Array<React.ReactElement<Record<string, unknown>>> {
  const out: Array<React.ReactElement<Record<string, unknown>>> = [];
  const walk = (n: React.ReactNode) => {
    if (n === null || n === undefined || typeof n === "boolean") return;
    if (Array.isArray(n)) {
      for (const child of n) walk(child);
      return;
    }
    if (React.isValidElement<Record<string, unknown>>(n)) {
      if (predicate(n)) out.push(n);
      walk(n.props.children as React.ReactNode);
    }
  };
  walk(node);
  return out;
}

function makeProps(overrides: Partial<SessionMessageListProps> = {}): SessionMessageListProps {
  return {
    sessionKey: "m-1:agy:sess-1",
    projectPath: "/tmp/Hydra",
    messages: [],
    visibleOptimisticUserMsgs: [],
    displayTail: [],
    projection: { status: "idle" },
    loadingMessages: false,
    isActiveTurn: false,
    isNativeControl: true,
    rewindBusy: false,
    forkBusySeq: null,
    scrollContainerRef: { current: null },
    userMsgRefs: { current: new Map() },
    turnJumpItems: [],
    activeTurnSeq: null,
    highlightedTurnSeq: null,
    showJumpLatest: false,
    onScroll: vi.fn(),
    onUserScrollInterrupt: vi.fn(),
    onOpenFileLink: vi.fn(),
    onSelectRewindTarget: vi.fn(),
    onForkFrom: vi.fn(),
    onJumpToTurn: vi.fn(),
    onJumpTop: vi.fn(),
    onJumpBottom: vi.fn(),
    ...overrides,
  };
}

const sampleMessages: ContentMessage[] = [
  {
    seq: 1,
    role: "user",
    markdown: "Please check tests",
    timestamp: 1700000000,
    origin: "remote",
    has_checkpoint: true,
  },
  {
    seq: 2,
    role: "assistant",
    markdown: "All tests are green.",
    timestamp: 1700000010,
    origin: "local",
  },
];

afterEach(() => {
  unmountHarness();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("SessionMessageList", () => {
  it("renders loading and empty states and floating Latest button", () => {
    const loadingHtml = renderToStaticMarkup(
      <SessionMessageList {...makeProps({ loadingMessages: true })} />
    );
    expect(loadingHtml).toContain("Loading conversation...");
    expect(loadingHtml).not.toContain("No conversation messages recorded yet.");

    unmountHarness();
    const emptyHtml = renderToStaticMarkup(
      <SessionMessageList {...makeProps({ loadingMessages: false, showJumpLatest: true })} />
    );
    expect(emptyHtml).toContain("No conversation messages recorded yet.");
    expect(emptyHtml).toContain("Latest");
  });

  it("enforces Back/Fork disabled rules for active turn and pending messages, and hides Fork when non-native", () => {
    const pendingMessages: ContentMessage[] = [
      { ...sampleMessages[0], pending: true },
      sampleMessages[1],
    ];

    const activeTree = renderList(
      makeProps({
        messages: pendingMessages,
        isActiveTurn: true,
        isNativeControl: true,
      })
    );
    const activeButtons = findElements(activeTree, (el) => el.type === "button");
    const backBtn = activeButtons.find((el) =>
      JSON.stringify(el.props.children).includes("Back")
    );
    const forkButtons = activeButtons.filter((el) =>
      JSON.stringify(el.props.children).includes("Fork")
    );
    expect(backBtn?.props.disabled).toBe(true);
    expect(forkButtons).toHaveLength(2);
    expect(forkButtons.every((b) => b.props.disabled === true)).toBe(true);

    unmountHarness();
    const nonNativeTree = renderList(
      makeProps({
        messages: sampleMessages,
        isActiveTurn: false,
        isNativeControl: false,
      })
    );
    const nonNativeButtons = findElements(nonNativeTree, (el) => el.type === "button");
    expect(
      nonNativeButtons.filter((el) => JSON.stringify(el.props.children).includes("Fork"))
    ).toHaveLength(0);
    const enabledBackBtn = nonNativeButtons.find((el) =>
      JSON.stringify(el.props.children).includes("Back")
    );
    expect(enabledBackBtn?.props.disabled).toBe(false);
    (enabledBackBtn?.props.onClick as () => void)();
  });

  it("manages clipboard copy state with 1500ms reset and clears on sessionKey change", async () => {
    vi.useFakeTimers();
    const writeText = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal("navigator", { clipboard: { writeText } });

    const props = makeProps({ messages: sampleMessages });
    let tree = renderList(props);

    const copyBtn = findElements(tree, (el) => el.props["aria-label"] === "Copy message")[0];
    await (copyBtn.props.onClick as () => Promise<void>)();

    expect(writeText).toHaveBeenCalledWith("Please check tests");
    tree = renderList(props);
    expect(findElements(tree, (el) => el.props["aria-label"] === "Copied message")).toHaveLength(1);

    // After 1500ms, resets back to "Copy message"
    vi.advanceTimersByTime(1500);
    tree = renderList(props);
    expect(findElements(tree, (el) => el.props["aria-label"] === "Copy message")).toHaveLength(1);

    // Copy again, then switch sessionKey -> resets immediately
    const copyReplyBtn = findElements(tree, (el) => el.props["aria-label"] === "Copy reply")[0];
    await (copyReplyBtn.props.onClick as () => Promise<void>)();
    tree = renderList(props);
    expect(findElements(tree, (el) => el.props["aria-label"] === "Copied reply")).toHaveLength(1);

    renderList({ ...props, sessionKey: "m-1:agy:sess-2" });
    tree = renderList({ ...props, sessionKey: "m-1:agy:sess-2" });
    expect(findElements(tree, (el) => el.props["aria-label"] === "Copy reply")).toHaveLength(1);
  });
});
