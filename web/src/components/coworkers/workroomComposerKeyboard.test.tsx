import React from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type {
  HydraClient,
  MachineInfo,
  VaultKeyManager,
  WorkroomMember,
  WorkroomSummary,
} from "@hydra/protocol";
import { RoomFeedPanel } from "./RoomFeedPanel.js";
import { WorkroomMemberView } from "./WorkroomMemberView.js";

const hookState = vi.hoisted(() => ({
  slots: [] as unknown[],
  cursor: 0,
}));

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
  const useCallback = ((fn: unknown) => fn) as unknown as typeof actual.useCallback;
  const useMemo = ((fn: () => unknown) => fn()) as unknown as typeof actual.useMemo;
  const useEffect = (() => {}) as unknown as typeof actual.useEffect;
  return {
    ...actual,
    default: { ...actual, useState, useRef, useCallback, useMemo, useEffect },
    useState,
    useRef,
    useCallback,
    useMemo,
    useEffect,
  };
});

function resetHooks() {
  hookState.slots = [];
  hookState.cursor = 0;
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

function makeMember(overrides: Partial<WorkroomMember> = {}): WorkroomMember {
  return {
    room_id: "rm-1",
    coworker_id: "staff-eng",
    scope_root: "",
    display_name: "Staff Engineer",
    avatar: "🛠️",
    color: "info",
    workspace_access: { "ws-1": "rw" },
    session_agent_type: "agy",
    session_id: "",
    status: "idle",
    consecutive_failures: 0,
    last_read_msg_id: 0,
    joined_at: 1700000000,
    last_active_at: 1700000500,
    sessions: [],
    ...overrides,
  };
}

function makeRoom(overrides: Partial<WorkroomSummary> = {}): WorkroomSummary {
  return {
    id: "rm-1",
    title: "Issue Triage",
    goal: "Fix bugs",
    status: "active",
    lead_coworker_id: "staff-eng",
    workspaces: [
      { id: "ws-1", path: "/repo/hydra", label: "Hydra", access: "rw", is_primary: true },
    ],
    max_autonomous_turns: 12,
    soft_escalate_turns: 6,
    autonomous_turns_since_owner: 0,
    needs_owner_attention: false,
    members: [makeMember()],
    message_count: 0,
    created_at: 1700000000,
    updated_at: 1700000500,
    ...overrides,
  };
}

const mockMachine: MachineInfo = {
  machine_id: "m1",
  name: "Mac Studio",
  os: "darwin",
  online: true,
  mode: "control",
  last_seen_at: 1700000500,
};

function makeKeyEvent(overrides: Record<string, unknown> = {}) {
  return {
    key: "Enter",
    shiftKey: false,
    ctrlKey: false,
    metaKey: false,
    altKey: false,
    repeat: false,
    nativeEvent: { isComposing: false, keyCode: 13 },
    preventDefault: vi.fn(),
    ...overrides,
  };
}

afterEach(() => {
  resetHooks();
  vi.useRealTimers();
});

describe("RoomFeedPanel composer keyboard & re-entrancy lock", () => {
  it("sends on plain Enter, keeps Shift+Enter newline, blocks IME/Safari lagged Enter, and deduplicates rapid double-Enter via sendingRef", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date(1_700_000_000_000));

    let resolveRpc!: (val: unknown) => void;
    const rpc = vi.fn().mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveRpc = resolve;
        })
    );
    const client = {
      rpc,
      subscribeEvent: vi.fn().mockReturnValue(() => {}),
    } as unknown as HydraClient;
    const vault = {
      isUnlocked: vi.fn().mockReturnValue(true),
      signWriteEnvelope: vi.fn().mockResolvedValue({ sig: "ok" }),
    } as unknown as VaultKeyManager;

    const props = {
      client,
      vault,
      machineId: "m1",
      workroom: makeRoom(),
      messages: [],
      onRequestUnlock: vi.fn(),
    };

    const renderPanel = () => {
      hookState.cursor = 0;
      const tree = RoomFeedPanel(props);
      const textarea = findElements(
        tree,
        (el) => el.type === "textarea" && el.props["aria-label"] === "Workroom message input"
      )[0];
      expect(textarea).toBeDefined();
      return textarea!;
    };

    // 1. Empty draft: plain Enter prevents default blank line and does not send
    let textarea = renderPanel();
    const emptyEnter = makeKeyEvent();
    (textarea.props.onKeyDown as (e: unknown) => void)(emptyEnter);
    expect(emptyEnter.preventDefault).toHaveBeenCalledTimes(1);
    expect(rpc).not.toHaveBeenCalled();

    // 2. Type draft text
    (textarea.props.onChange as (e: { target: { value: string } }) => void)({
      target: { value: "Hello team" },
    });
    textarea = renderPanel();

    // 3. Shift+Enter inserts newline (no preventDefault, no send)
    const shiftEnter = makeKeyEvent({ shiftKey: true });
    (textarea.props.onKeyDown as (e: unknown) => void)(shiftEnter);
    expect(shiftEnter.preventDefault).not.toHaveBeenCalled();
    expect(rpc).not.toHaveBeenCalled();

    // 4. IME compositionstart -> Enter does not send; Safari lagged Enter at +10ms does not send
    (textarea.props.onCompositionStart as () => void)();
    const composingEnter = makeKeyEvent();
    (textarea.props.onKeyDown as (e: unknown) => void)(composingEnter);
    expect(composingEnter.preventDefault).not.toHaveBeenCalled();
    expect(rpc).not.toHaveBeenCalled();

    (textarea.props.onCompositionEnd as () => void)();
    vi.advanceTimersByTime(10);
    const safariLaggedEnter = makeKeyEvent();
    (textarea.props.onKeyDown as (e: unknown) => void)(safariLaggedEnter);
    expect(safariLaggedEnter.preventDefault).not.toHaveBeenCalled();
    expect(rpc).not.toHaveBeenCalled();

    // 5. Immediate second Enter at +20ms triggers send; rapid duplicate Enter before re-render is blocked by sendingRef!
    vi.advanceTimersByTime(10);
    const firstSendEnter = makeKeyEvent();
    const secondRapidEnter = makeKeyEvent();
    (textarea.props.onKeyDown as (e: unknown) => void)(firstSendEnter);
    (textarea.props.onKeyDown as (e: unknown) => void)(secondRapidEnter);

    expect(firstSendEnter.preventDefault).toHaveBeenCalledTimes(1);
    expect(secondRapidEnter.preventDefault).toHaveBeenCalledTimes(1);

    // Flush microtasks so signWriteEnvelope resolves and invokes client.rpc
    await Promise.resolve();
    await Promise.resolve();
    expect(rpc).toHaveBeenCalledTimes(1);

    // Resolve first send -> finally releases sendingRef, allowing subsequent sends
    resolveRpc({ payload: { message: { id: 1 }, workroom: props.workroom } });
    await Promise.resolve();
    await Promise.resolve();

    textarea = renderPanel();
    (textarea.props.onChange as (e: { target: { value: string } }) => void)({
      target: { value: "Second message" },
    });
    textarea = renderPanel();
    const thirdSendEnter = makeKeyEvent();
    (textarea.props.onKeyDown as (e: unknown) => void)(thirdSendEnter);
    await Promise.resolve();
    await Promise.resolve();
    expect(rpc).toHaveBeenCalledTimes(2);
  });
});

describe("WorkroomMemberView wake form IME & re-entrancy protection", () => {
  it("blocks IME composing and Safari 50ms lagged Enter on wake input while allowing normal Enter and deduplicating rapid submits", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date(1_700_000_000_000));

    let resolveRpc!: (val: unknown) => void;
    const rpc = vi.fn().mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveRpc = resolve;
        })
    );
    const client = {
      rpc,
      subscribeEvent: vi.fn().mockReturnValue(() => {}),
    } as unknown as HydraClient;
    const vault = {
      isUnlocked: vi.fn().mockReturnValue(true),
      signWriteEnvelope: vi.fn().mockResolvedValue({ sig: "ok" }),
    } as unknown as VaultKeyManager;

    const member = makeMember({ session_id: "", status: "idle", sessions: [] });
    const room = makeRoom({ members: [member] });

    const props = {
      client,
      vault,
      activeMachine: mockMachine,
      activeMachineId: "m1",
      isOnline: true,
      isReadOnly: false,
      writesDisabled: false,
      workroom: room,
      inspectedMember: member,
      roomActionBusy: null,
      syncGeneration: 0,
      onBackToFeed: vi.fn(),
      onSelectMemberId: vi.fn(),
      onRunLifecycleAction: vi.fn().mockResolvedValue(true),
      onMessagePosted: vi.fn(),
      onReloadWorkroom: vi.fn(),
      onRoomActionErr: vi.fn(),
      onOpenFileLink: vi.fn(),
      onBrowseWorkspaceMount: vi.fn(),
      onOpenWorkspaceMountDiff: vi.fn(),
      onRequestUnlock: vi.fn(),
    };

    const renderWake = () => {
      hookState.cursor = 0;
      const tree = WorkroomMemberView(props);
      const input = findElements(tree, (el) => el.type === "input")[0];
      const form = findElements(tree, (el) => el.type === "form")[0];
      expect(input).toBeDefined();
      expect(form).toBeDefined();
      return { input: input!, form: form! };
    };

    let { input, form } = renderWake();

    // 1. IME active composition -> Enter prevents form submission
    (input.props.onCompositionStart as () => void)();
    const composingEnter = makeKeyEvent();
    (input.props.onKeyDown as (e: unknown) => void)(composingEnter);
    expect(composingEnter.preventDefault).toHaveBeenCalledTimes(1);

    // 2. Safari compositionend -> lagged Enter at +15ms prevents submit, second Enter at +25ms allows submit
    (input.props.onCompositionEnd as () => void)();
    vi.advanceTimersByTime(15);
    const laggedEnter = makeKeyEvent();
    (input.props.onKeyDown as (e: unknown) => void)(laggedEnter);
    expect(laggedEnter.preventDefault).toHaveBeenCalledTimes(1);

    vi.advanceTimersByTime(10);
    const realEnter = makeKeyEvent();
    (input.props.onKeyDown as (e: unknown) => void)(realEnter);
    expect(realEnter.preventDefault).not.toHaveBeenCalled();

    // 3. Blur resets composition state
    (input.props.onCompositionStart as () => void)();
    (input.props.onBlur as () => void)();
    const postBlurEnter = makeKeyEvent();
    (input.props.onKeyDown as (e: unknown) => void)(postBlurEnter);
    expect(postBlurEnter.preventDefault).not.toHaveBeenCalled();

    // 4. Rapid double submit on form is deduplicated by memberWakeSendingRef
    (input.props.onChange as (e: { target: { value: string } }) => void)({
      target: { value: "Wake up and triage #77" },
    });
    ({ input, form } = renderWake());
    const submitEv1 = { preventDefault: vi.fn() };
    const submitEv2 = { preventDefault: vi.fn() };
    (form.props.onSubmit as (e: unknown) => void)(submitEv1);
    (form.props.onSubmit as (e: unknown) => void)(submitEv2);

    await Promise.resolve();
    await Promise.resolve();
    expect(rpc).toHaveBeenCalledTimes(1);

    resolveRpc({ payload: { message: { id: 1 }, workroom: room } });
    await Promise.resolve();
    await Promise.resolve();
  });
});
