import React from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { HydraClient, VaultKeyManager } from "@hydra/protocol";
import {
  LocalTmuxDrawer,
  TMUX_QUICK_KEYS,
  type LocalTmuxDrawerProps,
} from "./LocalTmuxDrawer.js";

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

function renderDrawer(props: LocalTmuxDrawerProps): React.ReactElement {
  hookHarness.cursor = 0;
  hookHarness.effects = [];
  const tree = LocalTmuxDrawer(props) as React.ReactElement;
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

async function flushMicrotasks() {
  await Promise.resolve();
  await Promise.resolve();
}

afterEach(() => {
  unmountHarness();
  vi.useRealTimers();
});

describe("LocalTmuxDrawer", () => {
  it("fetches tmux_tail on mount and displays pane output without refetching on output change", async () => {
    const rpc = vi.fn().mockResolvedValue({
      type: "rpc_response",
      payload: { output: "$ go test ./...\nPASS" },
    });
    const props: LocalTmuxDrawerProps = {
      client: { rpc } as unknown as HydraClient,
      vault: {
        isUnlocked: () => true,
        signWriteEnvelope: vi.fn(),
      } as unknown as VaultKeyManager,
      machineId: "m-1",
      paneId: "%3",
      onRequestUnlock: vi.fn(),
      onSessionChanged: vi.fn(),
      onError: vi.fn(),
    };

    renderDrawer(props);
    expect(rpc).toHaveBeenCalledTimes(1);
    expect(rpc).toHaveBeenCalledWith("m-1", "tmux_tail", { pane_id: "%3", lines: 20 });

    await flushMicrotasks();

    const tree = renderDrawer(props);
    const pre = findElements(tree, (el) => el.type === "pre")[0];
    expect(pre.props.children).toBe("$ go test ./...\nPASS");
    // Re-rendering with updated tmuxTail must not trigger another tmux_tail RPC
    expect(rpc).toHaveBeenCalledTimes(1);
    expect(props.onError).not.toHaveBeenCalled();
  });

  it("enforces vault unlock guard before sending quick keys", async () => {
    const rpc = vi.fn().mockResolvedValue({ type: "rpc_response", payload: { output: "" } });
    const signWriteEnvelope = vi.fn();
    const onRequestUnlock = vi.fn();
    const props: LocalTmuxDrawerProps = {
      client: { rpc } as unknown as HydraClient,
      vault: {
        isUnlocked: () => false,
        signWriteEnvelope,
      } as unknown as VaultKeyManager,
      machineId: "m-1",
      paneId: "%9",
      onRequestUnlock,
      onSessionChanged: vi.fn(),
      onError: vi.fn(),
    };

    const tree = renderDrawer(props);
    await flushMicrotasks();

    const keyBtn = findElements(
      tree,
      (el) => el.type === "button" && el.props.children === TMUX_QUICK_KEYS[0]
    )[0];
    await (keyBtn.props.onClick as () => Promise<void>)();

    expect(onRequestUnlock).toHaveBeenCalledTimes(1);
    expect(signWriteEnvelope).not.toHaveBeenCalled();
    expect(rpc).toHaveBeenCalledTimes(1); // Only initial tmux_tail
  });

  it("signs tmux_send_keys with Ed25519 envelope, triggers 250ms refresh, and cancels timer on unmount", async () => {
    vi.useFakeTimers();
    const rpc = vi
      .fn()
      .mockResolvedValueOnce({ type: "rpc_response", payload: { output: "initial" } })
      .mockResolvedValueOnce({ type: "rpc_response", payload: { ok: true } })
      .mockResolvedValueOnce({ type: "rpc_response", payload: { output: "after-key" } });
    const signedEnvelope = {
      action: "tmux_send_keys",
      payload: { pane_id: "%5", key: "Enter" },
      signature: "ed25519-sig",
    };
    const signWriteEnvelope = vi.fn().mockResolvedValue(signedEnvelope);
    const onSessionChanged = vi.fn();
    const onError = vi.fn();
    const props: LocalTmuxDrawerProps = {
      client: { rpc } as unknown as HydraClient,
      vault: {
        isUnlocked: () => true,
        signWriteEnvelope,
      } as unknown as VaultKeyManager,
      machineId: "m-2",
      paneId: "%5",
      onRequestUnlock: vi.fn(),
      onSessionChanged,
      onError,
    };

    const tree = renderDrawer(props);
    await flushMicrotasks();

    const enterBtn = findElements(
      tree,
      (el) => el.type === "button" && el.props.children === "Enter"
    )[0];
    (enterBtn.props.onClick as () => void)();
    await flushMicrotasks();

    expect(onError).toHaveBeenCalledWith("");
    expect(signWriteEnvelope).toHaveBeenCalledWith("m-2", "tmux_send_keys", {
      pane_id: "%5",
      key: "Enter",
    });
    expect(rpc).toHaveBeenNthCalledWith(2, "m-2", "tmux_send_keys", signedEnvelope);
    expect(onSessionChanged).toHaveBeenCalledTimes(1);

    // Advance 250ms -> refreshes tmux_tail
    vi.advanceTimersByTime(250);
    await flushMicrotasks();
    expect(rpc).toHaveBeenCalledTimes(3);
    expect(rpc).toHaveBeenNthCalledWith(3, "m-2", "tmux_tail", { pane_id: "%5", lines: 20 });

    // Send another key and unmount before 250ms -> timer must be cleared
    rpc.mockResolvedValueOnce({ type: "rpc_response", payload: { ok: true } });
    const ctrlCBtn = findElements(
      tree,
      (el) => el.type === "button" && el.props.children === "C-c"
    )[0];
    (ctrlCBtn.props.onClick as () => void)();
    await flushMicrotasks();
    expect(rpc).toHaveBeenCalledTimes(4);

    unmountHarness();
    vi.advanceTimersByTime(500);
    await flushMicrotasks();
    expect(rpc).toHaveBeenCalledTimes(4);
  });

  it("surfaces tmux_tail RPC errors via onError", async () => {
    const rpc = vi.fn().mockResolvedValue({
      type: "rpc_response",
      error: { code: "ERR_TMUX", message: "pane not found" },
    });
    const onError = vi.fn();
    renderDrawer({
      client: { rpc } as unknown as HydraClient,
      vault: {
        isUnlocked: () => true,
        signWriteEnvelope: vi.fn(),
      } as unknown as VaultKeyManager,
      machineId: "m-1",
      paneId: "%404",
      onRequestUnlock: vi.fn(),
      onSessionChanged: vi.fn(),
      onError,
    });
    await flushMicrotasks();
    expect(onError).toHaveBeenCalledWith("ERR_TMUX: pane not found");
  });
});
