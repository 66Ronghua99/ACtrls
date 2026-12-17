import { describe, expect, it } from "vitest";
import type { TaskApprovalToastItem } from "../components/TaskApprovalToast.js";
import {
  normalizeStreamNeedsYouCount,
  partitionToastsByValidMachines,
  pruneNeedsYouByValidMachines,
} from "./useTaskNotifications.js";

function makeToast(overrides: Partial<TaskApprovalToastItem> = {}): TaskApprovalToastItem {
  return {
    id: "ask:1",
    machineId: "m-1",
    kind: "ask",
    label: "Needs You",
    title: "Approve plan",
    detail: "Ready to execute?",
    subtitle: "mac-mini · ACtrls",
    ...overrides,
  };
}

describe("normalizeStreamNeedsYouCount", () => {
  it("normalizes finite non-negative integers and floors floats", () => {
    expect(normalizeStreamNeedsYouCount(0)).toBe(0);
    expect(normalizeStreamNeedsYouCount(3)).toBe(3);
    expect(normalizeStreamNeedsYouCount(2.9)).toBe(2);
  });

  it("clamps negative numbers to zero", () => {
    expect(normalizeStreamNeedsYouCount(-1)).toBe(0);
    expect(normalizeStreamNeedsYouCount(-42.5)).toBe(0);
  });

  it("returns null for non-numeric or non-finite values", () => {
    expect(normalizeStreamNeedsYouCount(undefined)).toBeNull();
    expect(normalizeStreamNeedsYouCount(null)).toBeNull();
    expect(normalizeStreamNeedsYouCount("2")).toBeNull();
    expect(normalizeStreamNeedsYouCount(Number.NaN)).toBeNull();
    expect(normalizeStreamNeedsYouCount(Number.POSITIVE_INFINITY)).toBeNull();
    expect(normalizeStreamNeedsYouCount(Number.NEGATIVE_INFINITY)).toBeNull();
  });
});

describe("pruneNeedsYouByValidMachines", () => {
  it("returns the exact same reference when all machine IDs remain valid", () => {
    const prev = { "m-1": 2, "m-2": 0 };
    const next = pruneNeedsYouByValidMachines(prev, new Set(["m-1", "m-2", "m-3"]));
    expect(next).toBe(prev);
  });

  it("prunes removed machine IDs while keeping valid counts intact", () => {
    const prev = { "m-1": 2, "m-2": 5, "m-3": 1 };
    const next = pruneNeedsYouByValidMachines(prev, new Set(["m-1", "m-3"]));
    expect(next).toEqual({ "m-1": 2, "m-3": 1 });
    expect(next).not.toBe(prev);
  });

  it("returns empty object when all machines are removed and preserves empty map", () => {
    const empty: Record<string, number> = {};
    expect(pruneNeedsYouByValidMachines(empty, new Set(["m-1"]))).toBe(empty);
    expect(pruneNeedsYouByValidMachines({ "m-1": 1 }, new Set())).toEqual({});
  });
});

describe("partitionToastsByValidMachines", () => {
  it("keeps toasts for valid machines in order and returns removed IDs", () => {
    const t1 = makeToast({ id: "ask:1", machineId: "m-1" });
    const t2 = makeToast({ id: "tg:2", machineId: "m-removed", kind: "task_group" });
    const t3 = makeToast({ id: "ask:3", machineId: "m-2" });
    const t4 = makeToast({ id: "ask:4", machineId: "m-removed-2" });

    const { kept, removedIds } = partitionToastsByValidMachines(
      [t1, t2, t3, t4],
      new Set(["m-1", "m-2"])
    );

    expect(kept).toEqual([t1, t3]);
    expect(removedIds).toEqual(["tg:2", "ask:4"]);
  });

  it("handles all-valid, all-removed, and empty lists cleanly", () => {
    const t1 = makeToast({ id: "ask:1", machineId: "m-1" });
    expect(partitionToastsByValidMachines([t1], new Set(["m-1"]))).toEqual({
      kept: [t1],
      removedIds: [],
    });
    expect(partitionToastsByValidMachines([t1], new Set(["m-2"]))).toEqual({
      kept: [],
      removedIds: ["ask:1"],
    });
    expect(partitionToastsByValidMachines([], new Set(["m-1"]))).toEqual({
      kept: [],
      removedIds: [],
    });
  });
});
