import { describe, expect, it } from "vitest";
import type { MachineInfo, SessionSummary } from "@hydra/protocol";
import {
  isFullSessionSummary,
  mergeMachineCapabilities,
  reduceMachineStatus,
  reduceSessionRebound,
  reduceSessionUpdated,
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
