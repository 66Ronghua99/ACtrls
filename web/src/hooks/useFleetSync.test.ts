import { afterEach, describe, expect, it, vi } from "vitest";
import {
  EventTaskAskOpened,
  type MachineInfo,
  type SessionSummary,
  type WireFrame,
} from "@hydra/protocol";
import { executeSessionTeardown } from "../App.js";
import {
  applyPendingPinOverridesToList,
  createPinMutationController,
  isFullSessionSummary,
  mergeMachineCapabilities,
  reduceMachineStatus,
  reduceSessionRebound,
  reduceSessionUpdated,
  startFleetSyncSession,
} from "./useFleetSync.js";

function makeMachine(overrides: Partial<MachineInfo> = {}): MachineInfo {
  return {
    machine_id: "m-1",
    name: "mac-mini",
    os: "darwin",
    arch: "arm64",
    online: true,
    last_seen_at: 1700000000,
    ...overrides,
  };
}

function makeSession(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    machine_id: "m-1",
    agent_type: "agy",
    project_id: "proj-1",
    project_name: "ACtrls",
    project_path: "/repo/ACtrls",
    is_git_repo: true,
    session_id: "sess-1",
    title: "Refactor App",
    status: "idle",
    control_mode: "managed",
    is_automated: false,
    last_content_seq: 4,
    last_read_seq: 4,
    has_unread: false,
    watched: true,
    last_completed_at: 1700000000,
    ...overrides,
  };
}

describe("isFullSessionSummary", () => {
  it("accepts a valid SessionSummary object", () => {
    expect(isFullSessionSummary(makeSession())).toBe(true);
  });

  it("rejects null, primitives, partial patches, and missing required fields", () => {
    expect(isFullSessionSummary(null)).toBe(false);
    expect(isFullSessionSummary(undefined)).toBe(false);
    expect(isFullSessionSummary("sess-1")).toBe(false);
    expect(isFullSessionSummary({ agent_type: "agy", session_id: "sess-1", pinned: true })).toBe(
      false
    );
    expect(isFullSessionSummary({ ...makeSession(), session_id: "" })).toBe(false);
    expect(isFullSessionSummary({ ...makeSession(), agent_type: "" })).toBe(false);
    expect(isFullSessionSummary({ ...makeSession(), last_content_seq: "4" })).toBe(false);
  });
});

describe("mergeMachineCapabilities", () => {
  it("preserves prior mode and tmux_available for online machines when incoming omits them", () => {
    const prev = [makeMachine({ machine_id: "m-1", mode: "readonly", tmux_available: true })];
    const incoming = [makeMachine({ machine_id: "m-1", online: true })];

    const merged = mergeMachineCapabilities(incoming, prev);
    expect(merged).toEqual([
      makeMachine({ machine_id: "m-1", online: true, mode: "readonly", tmux_available: true }),
    ]);
  });

  it("prefers incoming capability values when explicitly present", () => {
    const prev = [makeMachine({ machine_id: "m-1", mode: "readonly", tmux_available: true })];
    const incoming = [
      makeMachine({ machine_id: "m-1", online: true, mode: "control", tmux_available: false }),
    ];

    const merged = mergeMachineCapabilities(incoming, prev);
    expect(merged[0]?.mode).toBe("control");
    expect(merged[0]?.tmux_available).toBe(false);
  });

  it("does not carry forward capabilities for offline or newly discovered machines", () => {
    const prev = [makeMachine({ machine_id: "m-1", mode: "control", tmux_available: true })];
    const incoming = [
      makeMachine({ machine_id: "m-1", online: false }),
      makeMachine({ machine_id: "m-2", online: true }),
    ];

    const merged = mergeMachineCapabilities(incoming, prev);
    expect(merged[0]?.mode).toBeUndefined();
    expect(merged[0]?.tmux_available).toBeUndefined();
    expect(merged[1]?.mode).toBeUndefined();
  });
});

describe("reduceSessionUpdated", () => {
  it("prepends a new full session summary and backfills machine_id from frame", () => {
    const existing = makeSession({ session_id: "sess-old" });
    const incoming = makeSession({ machine_id: "", session_id: "sess-new", status: "running" });

    const { next, handled } = reduceSessionUpdated({ "m-1": [existing] }, "m-1", incoming);
    expect(handled).toBe(true);
    expect(next["m-1"]).toHaveLength(2);
    expect(next["m-1"]?.[0]).toEqual({ ...incoming, machine_id: "m-1" });
    expect(next["m-1"]?.[1]).toBe(existing);
  });

  it("replaces an existing full session summary in place", () => {
    const s1 = makeSession({ session_id: "sess-1", status: "idle" });
    const s2 = makeSession({ session_id: "sess-2", status: "idle" });
    const updatedS2 = makeSession({ session_id: "sess-2", status: "running", last_content_seq: 9 });

    const { next, handled } = reduceSessionUpdated({ "m-1": [s1, s2] }, "m-1", updatedS2);
    expect(handled).toBe(true);
    expect(next["m-1"]).toEqual([s1, updatedS2]);
  });

  it("returns handled=false when a full summary has neither payload nor frame machine_id", () => {
    const prev = { "m-1": [makeSession()] };
    const incoming = makeSession({ machine_id: "" });
    const res = reduceSessionUpdated(prev, undefined, incoming);
    expect(res.handled).toBe(false);
    expect(res.next).toBe(prev);
  });

  it("applies partial pinned patch for an existing session", () => {
    const s1 = makeSession({ session_id: "sess-1", pinned: false });
    const { next, handled } = reduceSessionUpdated({ "m-1": [s1] }, "m-1", {
      agent_type: "agy",
      session_id: "sess-1",
      pinned: true,
    });
    expect(handled).toBe(true);
    expect(next["m-1"]?.[0]?.pinned).toBe(true);
  });

  it("returns handled=false for pin patch targeting an unknown session or invalid payload", () => {
    const prev = { "m-1": [makeSession({ session_id: "sess-1" })] };
    expect(
      reduceSessionUpdated(prev, "m-1", {
        agent_type: "agy",
        session_id: "sess-missing",
        pinned: true,
      })
    ).toEqual({ next: prev, handled: false });
    expect(reduceSessionUpdated(prev, undefined, { agent_type: "agy", session_id: "sess-1", pinned: true })).toEqual({
      next: prev,
      handled: false,
    });
    expect(reduceSessionUpdated(prev, "m-1", null)).toEqual({ next: prev, handled: false });
  });
});

describe("reduceMachineStatus", () => {
  it("marks machine online and reports cameOnline=true", () => {
    const prev = [makeMachine({ machine_id: "m-1", online: false })];
    const res = reduceMachineStatus(prev, "m-1", { online: true });
    expect(res.handled).toBe(true);
    expect(res.cameOnline).toBe(true);
    expect(res.next[0]?.online).toBe(true);
  });

  it("marks machine offline or updates mode without reporting cameOnline", () => {
    const prev = [makeMachine({ machine_id: "m-1", online: true, mode: "control" })];

    const offlineRes = reduceMachineStatus(prev, undefined, { machine_id: "m-1", online: false });
    expect(offlineRes.handled).toBe(true);
    expect(offlineRes.cameOnline).toBe(false);
    expect(offlineRes.next[0]?.online).toBe(false);

    const modeRes = reduceMachineStatus(prev, "m-1", { mode: "readonly" });
    expect(modeRes.handled).toBe(true);
    expect(modeRes.cameOnline).toBe(false);
    expect(modeRes.next[0]?.mode).toBe("readonly");
  });

  it("rejects invalid payloads or missing machine IDs without mutating state", () => {
    const prev = [makeMachine({ machine_id: "m-1" })];
    expect(reduceMachineStatus(prev, "m-1", null)).toEqual({
      next: prev,
      handled: false,
      cameOnline: false,
    });
    expect(reduceMachineStatus(prev, undefined, { online: true })).toEqual({
      next: prev,
      handled: false,
      cameOnline: false,
    });
    expect(reduceMachineStatus(prev, "m-1", { mode: "invalid" })).toEqual({
      next: prev,
      handled: false,
      cameOnline: false,
    });
  });
});

describe("reduceSessionRebound", () => {
  it("replaces old session key with rebound summary and deduplicates new key", () => {
    const oldSession = makeSession({ session_id: "temp-1" });
    const duplicateNew = makeSession({ session_id: "real-1", title: "Stale copy" });
    const other = makeSession({ session_id: "other-1" });
    const rebound = makeSession({ session_id: "real-1", title: "Fresh rebound" });

    const next = reduceSessionRebound(
      { "m-1": [oldSession, other, duplicateNew], "m-2": [makeSession({ machine_id: "m-2" })] },
      "m-1:agy:temp-1",
      rebound
    );

    expect(next["m-1"]).toEqual([rebound, other]);
    expect(next["m-2"]).toHaveLength(1);
  });

  it("creates machine entry when none existed previously", () => {
    const rebound = makeSession({ machine_id: "m-new", session_id: "real-2" });
    const next = reduceSessionRebound({}, "m-new:agy:temp-2", rebound);
    expect(next["m-new"]).toEqual([rebound]);
  });
});

describe("startFleetSyncSession teardown lifecycle", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("disconnects WS, clears timers, removes document/window listeners, and ignores late events idempotently", async () => {
    vi.useFakeTimers();

    const docListeners = new Map<string, Set<() => void>>();
    const winListeners = new Map<string, Set<() => void>>();

    vi.stubGlobal("document", {
      visibilityState: "visible",
      addEventListener: (event: string, fn: () => void) => {
        if (!docListeners.has(event)) docListeners.set(event, new Set());
        docListeners.get(event)!.add(fn);
      },
      removeEventListener: (event: string, fn: () => void) => {
        docListeners.get(event)?.delete(fn);
      },
    });
    vi.stubGlobal("window", {
      addEventListener: (event: string, fn: () => void) => {
        if (!winListeners.has(event)) winListeners.set(event, new Set());
        winListeners.get(event)!.add(fn);
      },
      removeEventListener: (event: string, fn: () => void) => {
        winListeners.get(event)?.delete(fn);
      },
    });

    let resolveSnapshot:
      | ((val: {
          updated_at: number;
          machines: MachineInfo[];
          sessions_by_machine: Record<string, SessionSummary[]>;
        } | null) => void)
      | null = null;
    const loadCachedSnapshot = vi.fn(
      () =>
        new Promise<{
          updated_at: number;
          machines: MachineInfo[];
          sessions_by_machine: Record<string, SessionSummary[]>;
        } | null>((resolve) => {
          resolveSnapshot = resolve;
        })
    );

    let wsOnEvent: ((frame: WireFrame) => void) | null = null;
    let wsOnReconnect: (() => void) | null = null;
    const disconnect = vi.fn();
    const connectWS = vi.fn(
      (onEvent: (frame: WireFrame) => void, onReconnect?: () => void) => {
        wsOnEvent = onEvent;
        wsOnReconnect = onReconnect ?? null;
        return disconnect;
      }
    );

    const applyCachedSnapshot = vi.fn();
    const refreshAll = vi.fn(async () => {});
    const scheduleRefresh = vi.fn();
    const incrementSyncGeneration = vi.fn();
    const applySessionUpdatedEvent = vi.fn(() => true);
    const applyMachineStatusEvent = vi.fn(() => false);
    const applySessionQueueUpdatedEvent = vi.fn();
    const handleSessionRebound = vi.fn();
    const onTaskNeedsYouEvent = vi.fn();
    const onStopCleanup = vi.fn();

    const stop = startFleetSyncSession({
      client: { loadCachedSnapshot, connectWS },
      getSessions: () => ({}),
      applyCachedSnapshot,
      refreshAll,
      scheduleRefresh,
      incrementSyncGeneration,
      applySessionUpdatedEvent,
      applyMachineStatusEvent,
      applySessionQueueUpdatedEvent,
      handleSessionRebound,
      onTaskNeedsYouEvent,
      onStopCleanup,
    });

    expect(connectWS).toHaveBeenCalledTimes(1);
    expect(docListeners.get("visibilitychange")?.size).toBe(1);
    expect(winListeners.get("online")?.size).toBe(1);

    // Active frames are dispatched before stop().
    wsOnEvent!({
      type: "event",
      action: EventTaskAskOpened,
      machine_id: "m-1",
      payload: { task_id: "tsk-1" },
    });
    expect(onTaskNeedsYouEvent).toHaveBeenCalledTimes(1);

    // First stop() (e.g. inside reset() before await client.logout()).
    stop();
    expect(disconnect).toHaveBeenCalledTimes(1);
    expect(onStopCleanup).toHaveBeenCalledTimes(1);
    expect(docListeners.get("visibilitychange")?.size).toBe(0);
    expect(winListeners.get("online")?.size).toBe(0);

    // Second stop() (e.g. React useEffect cleanup after setAuthMeta(null)) is idempotent.
    stop();
    expect(disconnect).toHaveBeenCalledTimes(1);
    expect(onStopCleanup).toHaveBeenCalledTimes(1);

    // Late cached snapshot resolution must not repopulate state or trigger refreshAll.
    resolveSnapshot!({
      updated_at: Date.now(),
      machines: [makeMachine()],
      sessions_by_machine: { "m-1": [makeSession()] },
    });
    await Promise.resolve();
    await Promise.resolve();
    expect(applyCachedSnapshot).not.toHaveBeenCalled();
    expect(refreshAll).not.toHaveBeenCalled();

    // Late WS frames and reconnect callback must be ignored after stop().
    wsOnEvent!({
      type: "event",
      action: "session.updated",
      machine_id: "m-1",
      payload: makeSession(),
    });
    wsOnEvent!({
      type: "event",
      action: "machine.status",
      machine_id: "m-1",
      payload: { online: true },
    });
    wsOnEvent!({
      type: "event",
      action: "session.rebound",
      machine_id: "m-1",
      payload: {
        machine_id: "m-1",
        agent_type: "agy",
        old_session_id: "old",
        summary: makeSession({ session_id: "new" }),
      },
    });
    wsOnEvent!({
      type: "event",
      action: EventTaskAskOpened,
      machine_id: "m-1",
      payload: { task_id: "tsk-2" },
    });
    wsOnReconnect!();

    expect(applySessionUpdatedEvent).not.toHaveBeenCalled();
    expect(applyMachineStatusEvent).not.toHaveBeenCalled();
    expect(handleSessionRebound).not.toHaveBeenCalled();
    expect(onTaskNeedsYouEvent).toHaveBeenCalledTimes(1);
    expect(scheduleRefresh).not.toHaveBeenCalled();
    expect(incrementSyncGeneration).not.toHaveBeenCalled();

    // Reconcile interval must no longer fire after stop().
    await vi.advanceTimersByTimeAsync(90_000);
    expect(refreshAll).not.toHaveBeenCalled();
  });
});

describe("executeSessionTeardown", () => {
  it("stops sync before async server logout and resets again before clearing local auth state", async () => {
    const order: string[] = [];
    let resolveLogout!: () => void;

    const promise = executeSessionTeardown(
      {
        resetFleetSync: () => order.push("resetFleetSync"),
        resetTaskNotifications: () => order.push("resetTaskNotifications"),
        clearLocalSessionState: () => order.push("clearLocalSessionState"),
        logout: () =>
          new Promise<void>((resolve) => {
            order.push("logout:start");
            resolveLogout = () => {
              order.push("logout:end");
              resolve();
            };
          }),
        clearCachedSnapshot: async () => {
          order.push("clearCachedSnapshot");
        },
        lockVault: async (clearPersisted) => {
          order.push(`lockVault:${clearPersisted}`);
        },
      },
      { callServerLogout: true, clearPersistedVault: true }
    );

    // Before logout() settles, fleet sync and task notifications are already reset.
    expect(order).toEqual(["resetFleetSync", "resetTaskNotifications", "logout:start"]);

    resolveLogout();
    await promise;

    expect(order).toEqual([
      "resetFleetSync",
      "resetTaskNotifications",
      "logout:start",
      "logout:end",
      "clearCachedSnapshot",
      "lockVault:true",
      "resetFleetSync",
      "resetTaskNotifications",
      "clearLocalSessionState",
    ]);
  });

  it("still completes local lock and state cleanup when server logout rejects", async () => {
    const order: string[] = [];

    await executeSessionTeardown(
      {
        resetFleetSync: () => order.push("resetFleetSync"),
        resetTaskNotifications: () => order.push("resetTaskNotifications"),
        clearLocalSessionState: () => order.push("clearLocalSessionState"),
        logout: async () => {
          order.push("logout:reject");
          throw new Error("network down");
        },
        clearCachedSnapshot: async () => {
          order.push("clearCachedSnapshot");
        },
        lockVault: async (clearPersisted) => {
          order.push(`lockVault:${clearPersisted}`);
        },
      },
      { callServerLogout: true, clearPersistedVault: true }
    );

    expect(order).toEqual([
      "resetFleetSync",
      "resetTaskNotifications",
      "logout:reject",
      "clearCachedSnapshot",
      "lockVault:true",
      "resetFleetSync",
      "resetTaskNotifications",
      "clearLocalSessionState",
    ]);
  });

  it("skips server logout and preserves persisted vault on unauthorized teardown", async () => {
    const order: string[] = [];
    const logout = vi.fn(async () => {});

    await executeSessionTeardown(
      {
        resetFleetSync: () => order.push("resetFleetSync"),
        resetTaskNotifications: () => order.push("resetTaskNotifications"),
        clearLocalSessionState: () => order.push("clearLocalSessionState"),
        logout,
        clearCachedSnapshot: async () => {
          order.push("clearCachedSnapshot");
        },
        lockVault: async (clearPersisted) => {
          order.push(`lockVault:${clearPersisted}`);
        },
      },
      { callServerLogout: false, clearPersistedVault: false }
    );

    expect(logout).not.toHaveBeenCalled();
    expect(order).toEqual([
      "resetFleetSync",
      "resetTaskNotifications",
      "clearCachedSnapshot",
      "lockVault:false",
      "clearLocalSessionState",
    ]);
  });
});

describe("pending pin override shielding & createPinMutationController", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("shields full and partial session.updated frames and streamSessions lists with pending pin overrides", () => {
    const s1 = makeSession({ session_id: "sess-1", pinned: false });
    const overrides = new Map<string, boolean>([["m-1:agy:sess-1", false]]);

    // Stale full summary (e.g. from mark_read emitted before set_pin) must not flip pinned back to true.
    const fullRes = reduceSessionUpdated(
      { "m-1": [s1] },
      "m-1",
      makeSession({ session_id: "sess-1", pinned: true, has_unread: false }),
      overrides
    );
    expect(fullRes.handled).toBe(true);
    expect(fullRes.next["m-1"]?.[0]?.pinned).toBe(false);

    // Stale partial patch must also respect the pending override.
    const patchRes = reduceSessionUpdated(
      { "m-1": [s1] },
      "m-1",
      { agent_type: "agy", session_id: "sess-1", pinned: true },
      overrides
    );
    expect(patchRes.handled).toBe(true);
    expect(patchRes.next["m-1"]?.[0]?.pinned).toBe(false);

    // Stale streamSessions snapshot must preserve pending override without mutating unaffected items.
    const s2 = makeSession({ session_id: "sess-2", pinned: true });
    const list = [makeSession({ session_id: "sess-1", pinned: true }), s2];
    const masked = applyPendingPinOverridesToList(list, overrides);
    expect(masked[0]?.pinned).toBe(false);
    expect(masked[1]).toBe(s2);
  });

  it("keeps unpin shielded across in-flight refreshAll even after grace timer expires, then prunes on refresh completion", async () => {
    vi.useFakeTimers();

    let currentRefreshSeq = 1;
    let activeRefreshSeq: number | null = 1;
    let resolveRpc!: (val: { error?: { code: string; message: string } }) => void;

    const optimistic: boolean[] = [];
    const controller = createPinMutationController({
      getCurrentRefreshSeq: () => currentRefreshSeq,
      getActiveRefreshSeq: () => activeRefreshSeq,
      sendSetPin: () =>
        new Promise((resolve) => {
          resolveRpc = resolve;
        }),
      applyOptimistic: (_s, pinned) => optimistic.push(pinned),
      onError: vi.fn(),
      onRevert: vi.fn(),
      graceMs: 1500,
    });

    const session = makeSession({ session_id: "sess-1", pinned: true });
    const p = controller.toggle(session);
    expect(optimistic).toEqual([false]);
    expect(controller.getOverridesForEvent().get("m-1:agy:sess-1")).toBe(false);
    expect(controller.getOverridesForRefresh(1).get("m-1:agy:sess-1")).toBe(false);

    resolveRpc({});
    await p;

    // Still shielded for WS events during grace window.
    expect(controller.getOverridesForEvent().get("m-1:agy:sess-1")).toBe(false);
    // Still shielded for refresh #1 (started before settlement), not for a future refresh #2.
    expect(controller.getOverridesForRefresh(1).get("m-1:agy:sess-1")).toBe(false);
    expect(controller.getOverridesForRefresh(2).has("m-1:agy:sess-1")).toBe(false);

    // Even if refresh #1 takes longer than graceMs, the override stays alive until refresh #1 completes.
    vi.advanceTimersByTime(2000);
    expect(controller.getOverridesForRefresh(1).get("m-1:agy:sess-1")).toBe(false);

    activeRefreshSeq = null;
    controller.onRefreshComplete(1);
    expect(controller.getOverridesForEvent().size).toBe(0);
    expect(controller.getOverridesForRefresh(1).size).toBe(0);
  });

  it("serializes rapid toggles for the same session and computes next state from latest desired value", async () => {
    const sent: boolean[] = [];
    const resolvers: Array<() => void> = [];
    const optimistic: boolean[] = [];

    const controller = createPinMutationController({
      getCurrentRefreshSeq: () => 0,
      getActiveRefreshSeq: () => null,
      sendSetPin: (_s, pinned) => {
        sent.push(pinned);
        return new Promise((resolve) => {
          resolvers.push(() => resolve({}));
        });
      },
      applyOptimistic: (_s, pinned) => optimistic.push(pinned),
      onError: vi.fn(),
      onRevert: vi.fn(),
      graceMs: 1500,
    });

    // Even if callers pass a stale session prop with pinned=true, rapid clicks toggle from latest desired state.
    const stalePinnedSession = makeSession({ session_id: "sess-1", pinned: true });
    const p1 = controller.toggle(stalePinnedSession);
    const p2 = controller.toggle(stalePinnedSession);
    const p3 = controller.toggle(stalePinnedSession);

    expect(optimistic).toEqual([false, true, false]);
    // Only the first RPC is sent while in flight; intermediate toggles coalesce.
    expect(sent).toEqual([false]);

    resolvers.shift()!();
    await Promise.resolve();
    await Promise.resolve();
    expect(sent).toEqual([false, false]);

    resolvers.shift()!();
    await Promise.all([p1, p2, p3]);
    expect(controller.getOverridesForEvent().get("m-1:agy:sess-1")).toBe(false);
  });

  it("reverts optimistic pin state, reports error, and triggers onRevert when set_pin fails", async () => {
    const optimistic: boolean[] = [];
    const onError = vi.fn();
    const onRevert = vi.fn();

    const controller = createPinMutationController({
      getCurrentRefreshSeq: () => 0,
      getActiveRefreshSeq: () => null,
      sendSetPin: async () => ({ error: { code: "ERR_MACHINE_OFFLINE", message: "machine is offline" } }),
      applyOptimistic: (_s, pinned) => optimistic.push(pinned),
      onError,
      onRevert,
    });

    await controller.toggle(makeSession({ session_id: "sess-1", pinned: true }));

    expect(optimistic).toEqual([false, true]);
    expect(onError).toHaveBeenCalledWith("ERR_MACHINE_OFFLINE: machine is offline");
    expect(onRevert).toHaveBeenCalledTimes(1);
    expect(controller.getOverridesForEvent().size).toBe(0);
  });

  it("clears timers and ignores late RPC resolution after reset()", async () => {
    vi.useFakeTimers();
    let resolveRpc!: (val: { error?: { code: string; message: string } }) => void;
    const onError = vi.fn();
    const onRevert = vi.fn();

    const controller = createPinMutationController({
      getCurrentRefreshSeq: () => 0,
      getActiveRefreshSeq: () => null,
      sendSetPin: () =>
        new Promise((resolve) => {
          resolveRpc = resolve;
        }),
      applyOptimistic: vi.fn(),
      onError,
      onRevert,
    });

    const p = controller.toggle(makeSession({ session_id: "sess-1", pinned: true }));
    controller.reset();

    resolveRpc({ error: { code: "ERR_INTERNAL", message: "stale" } });
    await p;

    expect(onError).not.toHaveBeenCalled();
    expect(onRevert).not.toHaveBeenCalled();
    expect(controller.getOverridesForEvent().size).toBe(0);
  });
});
