import React from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  ActionAcknowledgeWorkroom,
  ActionUnarchiveWorkroom,
  type HydraClient,
  type VaultKeyManager,
  type WorkroomMember,
  type WorkroomSummary,
} from "@hydra/protocol";
import { RoomFeedPanel } from "./RoomFeedPanel.js";

const hookState = vi.hoisted(() => ({
  slots: [] as unknown[],
  cursor: 0,
  effects: [] as Array<{ deps?: unknown[]; fn: () => void | (() => void); cleanup?: () => void }>,
  effectCursor: 0,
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
  const useCallback = ((fn: unknown) => fn) as unknown as typeof actual.useCallback;
  const useMemo = ((fn: () => unknown) => fn()) as unknown as typeof actual.useMemo;
  const useEffect = ((fn: () => void | (() => void), deps?: unknown[]) => {
    const idx = hookState.effectCursor++;
    const prev = hookState.effects[idx];
    if (!prev || depsChanged(prev.deps, deps)) {
      hookState.effects[idx] = { deps, fn, cleanup: prev?.cleanup };
    }
  }) as unknown as typeof actual.useEffect;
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

function flushEffects() {
  for (const entry of hookState.effects) {
    if (entry.fn) {
      entry.cleanup?.();
      const cleanup = entry.fn();
      entry.cleanup = typeof cleanup === "function" ? cleanup : undefined;
      entry.fn = undefined as unknown as () => void;
    }
  }
}

function resetHooks() {
  for (const entry of hookState.effects) entry.cleanup?.();
  hookState.slots = [];
  hookState.cursor = 0;
  hookState.effects = [];
  hookState.effectCursor = 0;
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

function makeRoom(id: string, overrides: Partial<WorkroomSummary> = {}): WorkroomSummary {
  return {
    id,
    title: `Room ${id}`,
    goal: "Triage issues",
    status: "active",
    lead_coworker_id: "lead",
    workspaces: [],
    max_autonomous_turns: 12,
    soft_escalate_turns: 6,
    autonomous_turns_since_owner: 4,
    needs_owner_attention: true,
    members: [makeMember("lead")],
    message_count: 1,
    created_at: 1700000000,
    updated_at: 1700000500,
    ...overrides,
  };
}

afterEach(() => {
  resetHooks();
});

describe("RoomFeedPanel Acknowledge & Unarchive interactive flows", () => {
  it("dispatches signed acknowledge_workroom RPC and notifies onWorkroomUpdated", async () => {
    const ackedRoom = makeRoom("rm-1", {
      status: "active",
      needs_owner_attention: false,
      autonomous_turns_since_owner: 4,
    });
    const rpc = vi.fn().mockResolvedValue({ payload: { ok: true, workroom: ackedRoom } });
    const client = { rpc, subscribeEvent: vi.fn().mockReturnValue(() => {}) } as unknown as HydraClient;
    const vault = {
      isUnlocked: vi.fn().mockReturnValue(true),
      signWriteEnvelope: vi.fn().mockResolvedValue({ sig: "ok" }),
    } as unknown as VaultKeyManager;
    const onWorkroomUpdated = vi.fn();

    const room = makeRoom("rm-1", { status: "active", needs_owner_attention: true });
    hookState.cursor = 0;
    hookState.effectCursor = 0;
    const tree = RoomFeedPanel({
      client,
      vault,
      machineId: "m1",
      workroom: room,
      messages: [],
      onWorkroomUpdated,
      onRequestUnlock: vi.fn(),
    });
    flushEffects();

    const ackBtn = findElements(
      tree,
      (el) => el.props["data-testid"] === "workroom-acknowledge-btn"
    )[0]!;
    expect(ackBtn).toBeDefined();
    expect(
      findElements(tree, (el) => el.props["data-testid"] === "workroom-continue-btn")
    ).toHaveLength(0);

    await (ackBtn.props.onClick as () => Promise<void>)();
    await Promise.resolve();
    await Promise.resolve();

    expect(rpc).toHaveBeenCalledWith("m1", ActionAcknowledgeWorkroom, { sig: "ok" });
    expect(onWorkroomUpdated).toHaveBeenCalledWith(ackedRoom);
  });

  it("dispatches unarchive_workroom, shows in-place top banner alert on error, and isolates stale errors across room switches", async () => {
    let resolveRpc!: (val: unknown) => void;
    const rpc = vi.fn().mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveRpc = resolve;
        })
    );
    const client = { rpc, subscribeEvent: vi.fn().mockReturnValue(() => {}) } as unknown as HydraClient;
    const vault = {
      isUnlocked: vi.fn().mockReturnValue(true),
      signWriteEnvelope: vi.fn().mockResolvedValue({ sig: "ok" }),
    } as unknown as VaultKeyManager;

    const archived1 = makeRoom("rm-arch-1", { status: "archived", needs_owner_attention: false });
    const archived2 = makeRoom("rm-arch-2", { status: "archived", needs_owner_attention: false });

    const render = (room: WorkroomSummary) => {
      hookState.cursor = 0;
      hookState.effectCursor = 0;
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

    // 1. Trigger Unarchive error on rm-arch-1 -> renders in-place top banner alert
    let tree = render(archived1);
    const unarchiveBtn = findElements(
      tree,
      (el) => el.props["data-testid"] === "workroom-unarchive-btn"
    )[0]!;
    expect(unarchiveBtn).toBeDefined();
    (unarchiveBtn.props.onClick as () => void)();
    await Promise.resolve();
    await Promise.resolve();
    expect(rpc).toHaveBeenCalledWith("m1", ActionUnarchiveWorkroom, { sig: "ok" });

    resolveRpc({
      error: {
        code: "ERR_SESSION_BUSY",
        message: "managed worktree for workspace \"repo\" was removed; cannot unarchive",
      },
    });
    await Promise.resolve();
    await Promise.resolve();

    tree = render(archived1);
    const bannerErr = findElements(
      tree,
      (el) => el.props["data-testid"] === "workroom-banner-error" && el.props.role === "alert"
    )[0];
    expect(bannerErr).toBeDefined();
    expect(JSON.stringify(bannerErr!.props.children)).toContain("managed worktree");

    // 2. Trigger another Unarchive on rm-arch-1, switch to rm-arch-2 before it resolves -> rm-arch-2 must NOT receive stale error!
    const unarchiveBtn2 = findElements(
      tree,
      (el) => el.props["data-testid"] === "workroom-unarchive-btn"
    )[0]!;
    (unarchiveBtn2.props.onClick as () => void)();
    await Promise.resolve();
    await Promise.resolve();

    render(archived2);
    resolveRpc({ error: { code: "ERR_INTERNAL", message: "stale rm-arch-1 failure" } });
    await Promise.resolve();
    await Promise.resolve();

    tree = render(archived2);
    expect(
      findElements(tree, (el) => el.props["data-testid"] === "workroom-banner-error")
    ).toHaveLength(0);
  });
});
