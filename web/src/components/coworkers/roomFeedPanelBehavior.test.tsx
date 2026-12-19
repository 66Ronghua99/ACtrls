import React from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type {
  HydraClient,
  VaultKeyManager,
  WorkroomMember,
  WorkroomMessage,
  WorkroomSummary,
} from "@hydra/protocol";
import { RoomFeedPanel } from "./RoomFeedPanel.js";
import { OWNER_JUMP_HIGHLIGHT_MS } from "./roomFeedNavigation.js";

const hookState = vi.hoisted(() => ({
  slots: [] as unknown[],
  cursor: 0,
  effects: [] as Array<{
    deps?: unknown[];
    fn: () => void | (() => void);
    cleanup?: () => void;
  }>,
  effectCursor: 0,
  layoutEffects: [] as Array<{
    deps?: unknown[];
    fn: () => void | (() => void);
    cleanup?: () => void;
  }>,
  layoutCursor: 0,
}));

function depsChanged(prev?: unknown[], next?: unknown[]): boolean {
  if (!prev || !next) return true;
  if (prev.length !== next.length) return true;
  for (let i = 0; i < prev.length; i++) {
    if (!Object.is(prev[i], next[i])) return true;
  }
  return false;
}

vi.mock("react", async (importOriginal) => {
  const actual = await importOriginal<typeof import("react")>();
  const useState = ((init: unknown) => {
    const idx = hookState.cursor++;
    if (idx >= hookState.slots.length) {
      hookState.slots.push(typeof init === "function" ? (init as () => unknown)() : init);
    }
    const setState = (next: unknown) => {
      hookState.slots[idx] =
        typeof next === "function"
          ? (next as (prev: unknown) => unknown)(hookState.slots[idx])
          : next;
    };
    return [hookState.slots[idx], setState];
  }) as unknown as typeof actual.useState;
  const useRef = ((init: unknown) => {
    const idx = hookState.cursor++;
    if (idx >= hookState.slots.length) {
      hookState.slots.push({ current: init });
    }
    return hookState.slots[idx];
  }) as unknown as typeof actual.useRef;
  const useCallback = ((fn: unknown, deps?: unknown[]) => {
    const idx = hookState.cursor++;
    const prev = hookState.slots[idx] as { fn: unknown; deps?: unknown[] } | undefined;
    if (!prev || depsChanged(prev.deps, deps)) {
      hookState.slots[idx] = { fn, deps };
    }
    return (hookState.slots[idx] as { fn: unknown }).fn;
  }) as unknown as typeof actual.useCallback;
  const useMemo = ((fn: () => unknown) => fn()) as unknown as typeof actual.useMemo;
  const useEffect = ((fn: () => void | (() => void), deps?: unknown[]) => {
    const idx = hookState.effectCursor++;
    const prev = hookState.effects[idx];
    if (!prev || depsChanged(prev.deps, deps)) {
      hookState.effects[idx] = { deps, fn, cleanup: prev?.cleanup };
    }
  }) as unknown as typeof actual.useEffect;
  const useLayoutEffect = ((fn: () => void | (() => void), deps?: unknown[]) => {
    const idx = hookState.layoutCursor++;
    const prev = hookState.layoutEffects[idx];
    if (!prev || depsChanged(prev.deps, deps)) {
      hookState.layoutEffects[idx] = { deps, fn, cleanup: prev?.cleanup };
    }
  }) as unknown as typeof actual.useLayoutEffect;
  return {
    ...actual,
    default: {
      ...actual,
      useState,
      useRef,
      useCallback,
      useMemo,
      useEffect,
      useLayoutEffect,
    },
    useState,
    useRef,
    useCallback,
    useMemo,
    useEffect,
    useLayoutEffect,
  };
});

function flushEffects() {
  for (const entry of hookState.layoutEffects) {
    if (entry.fn) {
      entry.cleanup?.();
      const cleanup = entry.fn();
      entry.cleanup = typeof cleanup === "function" ? cleanup : undefined;
      entry.fn = undefined as unknown as () => void;
    }
  }
  for (const entry of hookState.effects) {
    if (entry.fn) {
      entry.cleanup?.();
      const cleanup = entry.fn();
      entry.cleanup = typeof cleanup === "function" ? cleanup : undefined;
      entry.fn = undefined as unknown as () => void;
    }
  }
}

function unmountHooks() {
  for (const entry of [...hookState.layoutEffects, ...hookState.effects]) {
    entry.cleanup?.();
  }
  hookState.slots = [];
  hookState.cursor = 0;
  hookState.effects = [];
  hookState.effectCursor = 0;
  hookState.layoutEffects = [];
  hookState.layoutCursor = 0;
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
    if (React.isValidElement(n)) {
      const el = n as React.ReactElement<Record<string, unknown>>;
      if (predicate(el)) out.push(el);
      if (typeof el.type === "function" && el.type.name.startsWith("RoomFeed")) {
        walk((el.type as (props: Record<string, unknown>) => React.ReactNode)(el.props));
      } else {
        walk(el.props.children as React.ReactNode);
      }
    }
  };
  walk(node);
  return out;
}

function makeMember(id: string): WorkroomMember {
  return {
    room_id: "rm-1",
    coworker_id: id,
    scope_root: "",
    display_name: id,
    avatar: "🛠️",
    color: "info",
    workspace_access: { "ws-1": "rw" },
    session_agent_type: "agy",
    session_id: "s-1",
    status: "idle",
    consecutive_failures: 0,
    last_read_msg_id: 0,
    joined_at: 1700000000,
    last_active_at: 1700000500,
    sessions: [],
  };
}

function makeRoom(id: string): WorkroomSummary {
  return {
    id,
    title: `Room ${id}`,
    goal: "Ship cleanly",
    status: "active",
    lead_coworker_id: "lead",
    workspaces: [{ id: "ws-1", path: "/repo", label: "Repo", access: "rw", is_primary: true }],
    max_autonomous_turns: 12,
    soft_escalate_turns: 6,
    autonomous_turns_since_owner: 0,
    needs_owner_attention: false,
    members: [makeMember("lead"), makeMember("dev")],
    message_count: 10,
    created_at: 1700000000,
    updated_at: 1700000500,
  };
}

function makeMsg(id: number, overrides: Partial<WorkroomMessage> = {}): WorkroomMessage {
  return {
    id,
    room_id: "rm-1",
    sender_type: "coworker",
    sender_id: "dev",
    recipients: ["lead"],
    kind: "message",
    body_md: `Body #${id}`,
    created_at: 1700000000 + id,
    ...overrides,
  };
}

function makeStubClient(rpc = vi.fn().mockResolvedValue({ payload: {} })): HydraClient {
  return {
    rpc,
    subscribeEvent: vi.fn().mockReturnValue(() => {}),
  } as unknown as HydraClient;
}

function makeStubVault(): VaultKeyManager {
  return {
    isUnlocked: vi.fn().mockReturnValue(true),
    signWriteEnvelope: vi.fn().mockResolvedValue({ sig: "ok" }),
  } as unknown as VaultKeyManager;
}

afterEach(() => {
  unmountHooks();
  vi.useRealTimers();
});

describe("RoomFeedPanel scroll, prepend anchor, @owner jump, timer cleanup, and cross-room safety", () => {
  it("auto-scrolls to bottom on mount, preserves anchor on prepend, jumps to latest @owner above viewport without skipping, and cleans up highlight timers", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date(1_700_000_000_000));

    const scrollToSpy = vi.fn();
    const fakeTimeline = {
      scrollHeight: 2000,
      clientHeight: 400,
      scrollTop: 0,
      scrollTo: ({ top }: ScrollToOptions) => {
        scrollToSpy(top);
        fakeTimeline.scrollTop = top ?? 0;
      },
      getBoundingClientRect: () => ({ top: 0, bottom: 400, height: 400 }),
    };

    const msgPositions = new Map<number, number>([
      [10, 200],
      [15, 700],
      [20, 1200],
      [25, 1750],
    ]);

    const attachRefs = (tree: React.ReactElement) => {
      const timeline = findElements(
        tree,
        (el) => el.props["data-testid"] === "room-feed-timeline"
      )[0];
      expect(timeline).toBeDefined();
      const timelineRefObj = timeline?.props.ref as { current: unknown } | undefined;
      if (timelineRefObj && "current" in timelineRefObj) {
        timelineRefObj.current = fakeTimeline;
      }

      const articles = findElements(tree, (el) => el.type === "article");
      for (const art of articles) {
        const id = Number(art.props["data-workroom-msg-id"]);
        const refFn = art.props.ref as ((node: unknown) => void) | undefined;
        if (typeof refFn === "function") {
          refFn({
            getBoundingClientRect: () => {
              const absTop = msgPositions.get(id) ?? 0;
              const top = absTop - fakeTimeline.scrollTop;
              return { top, bottom: top + 120, height: 120 };
            },
          });
        }
      }
      return timeline!;
    };

    const room1 = makeRoom("rm-1");
    const onLoadMore = vi.fn();
    let messages: WorkroomMessage[] = [
      makeMsg(10, { sender_id: "lead", recipients: ["@owner"] }),
      makeMsg(15, { sender_id: "lead", recipients: ["@owner"] }),
      makeMsg(20, { sender_id: "dev", recipients: ["lead"] }),
      makeMsg(25, { sender_id: "dev", recipients: ["lead"] }),
    ];

    const render = (room = room1, msgs = messages) => {
      hookState.cursor = 0;
      hookState.effectCursor = 0;
      hookState.layoutCursor = 0;
      const tree = RoomFeedPanel({
        client: makeStubClient(),
        vault: makeStubVault(),
        machineId: "m1",
        workroom: room,
        messages: msgs,
        hasMore: true,
        loadingMore: false,
        onLoadMore,
        onRequestUnlock: vi.fn(),
      });
      const timeline = attachRefs(tree);
      flushEffects();
      return { tree, timeline };
    };

    // 1. Initial mount scrolls immediately to bottom (scrollTop = 2000)
    render();
    expect(fakeTimeline.scrollTop).toBe(2000);

    // Re-render to inspect state after layout effect
    let { tree, timeline } = render();
    expect(
      findElements(tree, (el) => el.props["data-testid"] === "feed-jump-bottom-btn")
    ).toHaveLength(0);

    // 2. First Up click from bottom: @owner msgs [10, 15] are both above viewport -> jumps to #15 (NOT #10!)
    const prevBtn = findElements(
      tree,
      (el) => el.props["data-testid"] === "owner-jump-prev"
    )[0]!;
    (prevBtn.props.onClick as () => void)();
    ({ tree } = render());

    const counterAfterFirstUp = findElements(
      tree,
      (el) => el.props["data-testid"] === "owner-jump-counter"
    )[0]!;
    expect(counterAfterFirstUp.props.children).toBe("2 / 2");
    // Msg #15 has focus ring applied
    const art15 = findElements(tree, (el) => el.props["data-workroom-msg-id"] === 15)[0]!;
    expect(String(art15.props.className)).toContain("ring-2");

    // 3. Load older messages prepends #5 (@owner) -> preserves scrollTop + delta without yanking to bottom or drifting activeOwnerMsgId (#15)
    const loadMoreBtn = findElements(
      tree,
      (el) =>
        el.type === "button" &&
        JSON.stringify(el.props.children).includes("Load older messages")
    )[0]!;
    const topBeforePrepend = fakeTimeline.scrollTop;
    (loadMoreBtn.props.onClick as () => void)();
    expect(onLoadMore).toHaveBeenCalledTimes(1);

    // Simulate 500px older content prepended
    fakeTimeline.scrollHeight = 2500;
    msgPositions.set(5, 100);
    messages = [
      makeMsg(5, { sender_id: "lead", recipients: ["@owner"] }),
      ...messages,
    ];
    render(room1, messages);
    expect(fakeTimeline.scrollTop).toBe(topBeforePrepend + 500);

    ({ tree } = render(room1, messages));
    // Active msg #15 is now index 3 of 3 ([5, 10, 15]) — no drift!
    const counterAfterPrepend = findElements(
      tree,
      (el) => el.props["data-testid"] === "owner-jump-counter"
    )[0]!;
    expect(counterAfterPrepend.props.children).toBe("3 / 3");

    // 4. Live incoming coworker message while scrolled up does NOT yank scrollTop, shows Latest button
    fakeTimeline.scrollTop = 300;
    (timeline.props.onScroll as () => void)();
    const scrollBeforeLive = fakeTimeline.scrollTop;
    messages = [...messages, makeMsg(30, { sender_id: "dev", recipients: ["lead"] })];
    fakeTimeline.scrollHeight = 2700;
    render(room1, messages);
    expect(fakeTimeline.scrollTop).toBe(scrollBeforeLive);
    ({ tree } = render(room1, messages));
    const latestBtn = findElements(
      tree,
      (el) => el.props["data-testid"] === "feed-jump-bottom-btn"
    )[0];
    expect(latestBtn).toBeDefined();

    // 5. Clicking Latest scrolls smoothly to bottom and hides Latest button
    (latestBtn!.props.onClick as () => void)();
    expect(fakeTimeline.scrollTop).toBe(2700);
    ({ tree } = render(room1, messages));
    expect(
      findElements(tree, (el) => el.props["data-testid"] === "feed-jump-bottom-btn")
    ).toHaveLength(0);

    // 6. Highlight timer expires after 1500ms and clears cleanly on unmount / room switch
    vi.advanceTimersByTime(OWNER_JUMP_HIGHLIGHT_MS);
    ({ tree } = render(room1, messages));
    const art15AfterTimer = findElements(
      tree,
      (el) => el.props["data-workroom-msg-id"] === 15
    )[0]!;
    expect(String(art15AfterTimer.props.className)).not.toContain("ring-2");

    // Trigger a new highlight then switch room -> timer must be cleared immediately
    const prevBtn2 = findElements(
      tree,
      (el) => el.props["data-testid"] === "owner-jump-prev"
    )[0]!;
    (prevBtn2.props.onClick as () => void)();
    expect(vi.getTimerCount()).toBe(1);

    const room2 = makeRoom("rm-2");
    render(room2, [makeMsg(100, { room_id: "rm-2", recipients: ["@owner"] })]);
    expect(vi.getTimerCount()).toBe(0);
  });

  it("ignores stale async send errors from a previous workroom after switching rooms (activeRoomIdRef)", async () => {
    let resolveRpc!: (val: unknown) => void;
    const rpc = vi.fn().mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveRpc = resolve;
        })
    );
    const client = makeStubClient(rpc);
    const vault = makeStubVault();

    const room1 = makeRoom("rm-1");
    const room2 = makeRoom("rm-2");

    const renderRoom = (room: WorkroomSummary) => {
      hookState.cursor = 0;
      hookState.effectCursor = 0;
      hookState.layoutCursor = 0;
      const tree = RoomFeedPanel({
        client,
        vault,
        machineId: "m1",
        workroom: room,
        messages: [],
        onRequestUnlock: vi.fn(),
      });
      flushEffects();
      return tree;
    };

    // Type draft and trigger send in rm-1
    let tree = renderRoom(room1);
    const textarea = findElements(tree, (el) => el.type === "textarea")[0]!;
    (textarea.props.onChange as (e: { target: { value: string } }) => void)({
      target: { value: "In-flight room 1 message" },
    });
    tree = renderRoom(room1);
    const sendBtn = findElements(
      tree,
      (el) => el.type === "button" && JSON.stringify(el.props.children).includes("Send")
    )[0]!;
    (sendBtn.props.onClick as () => void)();
    // Wait for vault.signWriteEnvelope to resolve and dispatch in-flight client.rpc
    await Promise.resolve();
    await Promise.resolve();
    expect(rpc).toHaveBeenCalledTimes(1);

    // Switch to rm-2 while rm-1 send is still in flight
    renderRoom(room2);

    // Now rm-1 RPC fails -> must NOT inject error alert into rm-2
    resolveRpc({ error: { code: "failed", message: "Stale room 1 error" } });
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();

    tree = renderRoom(room2);
    const alerts = findElements(tree, (el) => el.props.role === "alert");
    expect(alerts).toHaveLength(0);
  });

  it("keeps sticky-bottom during intermediate smooth-scroll frames without flashing Latest, and immediately releases lock on user wheel", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date(1_700_000_000_000));

    // Simulate real browser smooth scroll: scrollTo records target but does NOT jump scrollTop instantly
    const smoothCalls: ScrollToOptions[] = [];
    const fakeTimeline = {
      scrollHeight: 2000,
      clientHeight: 400,
      scrollTop: 0,
      scrollTo: (opts: ScrollToOptions) => {
        smoothCalls.push(opts);
      },
      getBoundingClientRect: () => ({ top: 0, bottom: 400, height: 400 }),
    };

    const room = makeRoom("rm-smooth");
    let messages: WorkroomMessage[] = [
      makeMsg(1, { room_id: "rm-smooth", sender_id: "dev", recipients: ["lead"] }),
      makeMsg(2, { room_id: "rm-smooth", sender_id: "lead", recipients: ["@owner"] }),
    ];

    const render = (msgs = messages) => {
      hookState.cursor = 0;
      hookState.effectCursor = 0;
      hookState.layoutCursor = 0;
      const tree = RoomFeedPanel({
        client: makeStubClient(),
        vault: makeStubVault(),
        machineId: "m1",
        workroom: room,
        messages: msgs,
        onRequestUnlock: vi.fn(),
      });
      const timeline = findElements(
        tree,
        (el) => el.props["data-testid"] === "room-feed-timeline"
      )[0]!;
      const timelineRefObj = timeline.props.ref as { current: unknown } | undefined;
      if (timelineRefObj && "current" in timelineRefObj) {
        timelineRefObj.current = fakeTimeline;
      }
      flushEffects();
      return { tree, timeline };
    };

    // Initial mount lands at bottom instantly
    render();
    expect(fakeTimeline.scrollTop).toBe(2000);

    // User scrolls far up -> Latest button appears
    let { tree, timeline } = render();
    fakeTimeline.scrollTop = 200;
    (timeline.props.onScroll as () => void)();
    ({ tree, timeline } = render());
    const latestBtn = findElements(
      tree,
      (el) => el.props["data-testid"] === "feed-jump-bottom-btn"
    )[0];
    expect(latestBtn).toBeDefined();

    // User clicks Latest -> smooth scroll starts & Latest hides
    (latestBtn!.props.onClick as () => void)();
    expect(smoothCalls).toEqual([{ top: 2000, behavior: "smooth" }]);
    ({ tree, timeline } = render());
    expect(
      findElements(tree, (el) => el.props["data-testid"] === "feed-jump-bottom-btn")
    ).toHaveLength(0);

    // Mid-animation at +100ms: browser fires intermediate scroll event while still >100px from bottom
    vi.advanceTimersByTime(100);
    fakeTimeline.scrollTop = 600;
    (timeline.props.onScroll as () => void)();
    ({ tree, timeline } = render());
    // Must NOT flash Latest back
    expect(
      findElements(tree, (el) => el.props["data-testid"] === "feed-jump-bottom-btn")
    ).toHaveLength(0);

    // A second live message arrives mid-animation -> must STILL stay sticky and smooth-scroll to new bottom!
    fakeTimeline.scrollHeight = 2200;
    messages = [
      ...messages,
      makeMsg(3, { room_id: "rm-smooth", sender_id: "dev", recipients: ["lead"] }),
    ];
    ({ tree, timeline } = render(messages));
    expect(smoothCalls).toEqual([
      { top: 2000, behavior: "smooth" },
      { top: 2200, behavior: "smooth" },
    ]);

    // User actively wheels up -> smooth-scroll lock clears immediately, Latest appears, and next live msg does NOT yank
    (timeline.props.onWheel as (e: { deltaX: number; deltaY: number }) => void)({
      deltaX: 0,
      deltaY: -120,
    });
    ({ tree } = render(messages));
    expect(
      findElements(tree, (el) => el.props["data-testid"] === "feed-jump-bottom-btn")
    ).toHaveLength(1);

    const smoothCallsBeforeThird = smoothCalls.length;
    fakeTimeline.scrollHeight = 2400;
    messages = [
      ...messages,
      makeMsg(4, { room_id: "rm-smooth", sender_id: "dev", recipients: ["lead"] }),
    ];
    render(messages);
    expect(smoothCalls.length).toBe(smoothCallsBeforeThird);
    expect(fakeTimeline.scrollTop).toBe(600);
  });

  it("does not consume initial bottom-scroll on stale previous-room transition frame and scrolls instantly once target room messages arrive", () => {
    const smoothCalls: ScrollToOptions[] = [];
    const fakeTimeline = {
      scrollHeight: 1800,
      clientHeight: 400,
      scrollTop: 0,
      scrollTo: (opts: ScrollToOptions) => {
        smoothCalls.push(opts);
      },
      getBoundingClientRect: () => ({ top: 0, bottom: 400, height: 400 }),
    };

    const roomA = makeRoom("rm-A");
    const roomB = makeRoom("rm-B");
    const roomAMsgs = [
      makeMsg(1, { room_id: "rm-A", sender_id: "dev", recipients: ["lead"] }),
      makeMsg(2, { room_id: "rm-A", sender_id: "lead", recipients: ["@owner"] }),
    ];
    const roomBMsgs = [
      makeMsg(101, { room_id: "rm-B", sender_id: "dev", recipients: ["lead"] }),
      makeMsg(102, { room_id: "rm-B", sender_id: "lead", recipients: ["@owner"] }),
    ];

    const render = (room: WorkroomSummary, msgs: WorkroomMessage[]) => {
      hookState.cursor = 0;
      hookState.effectCursor = 0;
      hookState.layoutCursor = 0;
      const tree = RoomFeedPanel({
        client: makeStubClient(),
        vault: makeStubVault(),
        machineId: "m1",
        workroom: room,
        messages: msgs,
        onRequestUnlock: vi.fn(),
      });
      const timeline = findElements(
        tree,
        (el) => el.props["data-testid"] === "room-feed-timeline"
      )[0]!;
      const timelineRefObj = timeline.props.ref as { current: unknown } | undefined;
      if (timelineRefObj && "current" in timelineRefObj) {
        timelineRefObj.current = fakeTimeline;
      }
      flushEffects();
      return tree;
    };

    // 1. Mount in Room A -> instant scroll to 1800
    render(roomA, roomAMsgs);
    expect(fakeTimeline.scrollTop).toBe(1800);

    // 2. Switch to Room B while first transition frame still carries Room A's stale messages
    fakeTimeline.scrollTop = 0;
    fakeTimeline.scrollHeight = 2400;
    render(roomB, roomAMsgs);
    // Must NOT scroll on stale Room A messages or consume initial scroll flag
    expect(fakeTimeline.scrollTop).toBe(0);
    expect(smoothCalls).toHaveLength(0);

    // 3. Next frame delivers Room B's real messages -> executes instant scroll to 2400
    render(roomB, roomBMsgs);
    expect(fakeTimeline.scrollTop).toBe(2400);
    expect(smoothCalls).toHaveLength(0);
  });
});
