import { describe, expect, it } from "vitest";
import type { FleetUpdateSnapshot } from "@actrls/protocol";
import { formatIsoTime, shortCommit } from "../../utils/systemUpdates.js";
import {
  applyRollbackRolloutSnapshot,
  applyVerifiedRolloutSnapshot,
  buildHubRestartKey,
} from "./useHubReconnectMonitor.js";

function makeSnapshot(overrides: Partial<FleetUpdateSnapshot> = {}): FleetUpdateSnapshot {
  return {
    rollout_id: "rollout_test_1",
    channel: "release",
    version: "v0.2.0",
    commit: "5026a8b91234567890abcdef",
    status: "restarting_hub",
    continue_on_agent_error: true,
    started_at: 1796220000,
    updated_at: 1796220010,
    hub: {
      role: "hub",
      name: "Hub",
      status: "restarting",
      previous_version: "v0.1.0",
      target_version: "v0.2.0",
      error: "transient warning",
      updated_at: 1796220010,
    },
    machines: [
      {
        role: "agent",
        machine_id: "m-1",
        name: "MacBook Pro",
        status: "completed",
        previous_version: "v0.1.0",
        target_version: "v0.2.0",
        updated_at: 1796220008,
      },
    ],
    ...overrides,
  };
}

describe("useHubReconnectMonitor helpers", () => {
  it("builds hub restart keys only when Hub is restarting and incorporates reconnectNonce", () => {
    expect(buildHubRestartKey(null, 0)).toBeNull();

    const running = makeSnapshot({
      status: "running",
      hub: { role: "hub", name: "Hub", status: "pending", updated_at: 1796220010 },
    });
    expect(buildHubRestartKey(running, 0)).toBeNull();

    const restartingRollout = makeSnapshot();
    expect(buildHubRestartKey(restartingRollout, 0)).toBe(
      "rollout_test_1:v0.2.0:5026a8b91234567890abcdef:release:0"
    );
    expect(buildHubRestartKey(restartingRollout, 2)).toBe(
      "rollout_test_1:v0.2.0:5026a8b91234567890abcdef:release:2"
    );

    const hubRestartingOnly = makeSnapshot({
      status: "running",
      commit: undefined,
      channel: "dev",
    });
    expect(buildHubRestartKey(hubRestartingOnly, 1)).toBe("rollout_test_1:v0.2.0::dev:1");
  });

  it("applyVerifiedRolloutSnapshot marks rollout completed when all agents succeeded and preserves failed status when any agent failed", () => {
    const allOk = makeSnapshot();
    const verifiedOk = applyVerifiedRolloutSnapshot(allOk, 1796220050);
    expect(verifiedOk.status).toBe("completed");
    expect(verifiedOk.updated_at).toBe(1796220050);
    expect(verifiedOk.hub?.status).toBe("completed");
    expect(verifiedOk.hub?.error).toBe("");
    expect(verifiedOk.hub?.updated_at).toBe(1796220050);

    const withFailedAgent = makeSnapshot({
      machines: [
        ...allOk.machines,
        {
          role: "agent",
          machine_id: "m-2",
          name: "Linux Box",
          status: "failed",
          error: "checksum mismatch",
          updated_at: 1796220009,
        },
      ],
    });
    const verifiedPartial = applyVerifiedRolloutSnapshot(withFailedAgent, 1796220005);
    expect(verifiedPartial.status).toBe("failed");
    // Monotonic updated_at guard: never moves backwards relative to prev.updated_at.
    expect(verifiedPartial.updated_at).toBe(1796220010);
    expect(verifiedPartial.hub?.status).toBe("completed");
    expect(verifiedPartial.hub?.error).toBe("");
    expect(verifiedPartial.hub?.updated_at).toBe(1796220010);

    const withoutHub = makeSnapshot({ hub: undefined });
    const verifiedNoHub = applyVerifiedRolloutSnapshot(withoutHub, 1796220020);
    expect(verifiedNoHub.status).toBe("completed");
    expect(verifiedNoHub.hub).toBeUndefined();
  });

  it("applyRollbackRolloutSnapshot marks rollout and hub failed with suspected rollback details and monotonic timestamp", () => {
    const snap = makeSnapshot();
    const rolledBack = applyRollbackRolloutSnapshot(snap, "v0.1.0", "v0.2.0", 1796220001);
    expect(rolledBack.status).toBe("failed");
    expect(rolledBack.updated_at).toBe(1796220010);
    expect(rolledBack.hub?.status).toBe("failed");
    expect(rolledBack.hub?.error).toBe(
      "Reconnected on v0.1.0 instead of v0.2.0 (automatic rollback suspected)"
    );
    expect(rolledBack.hub?.updated_at).toBe(1796220010);

    const withoutHub = makeSnapshot({ hub: undefined });
    const rolledBackNoHub = applyRollbackRolloutSnapshot(
      withoutHub,
      "v0.1.0",
      "v0.2.0",
      1796220099
    );
    expect(rolledBackNoHub.status).toBe("failed");
    expect(rolledBackNoHub.updated_at).toBe(1796220099);
    expect(rolledBackNoHub.hub).toBeUndefined();
  });
});

describe("systemUpdates formatting helpers", () => {
  it("shortCommit handles fallback, full SHAs, short SHAs, whitespace, and empty values", () => {
    expect(shortCommit("5026a8b91234567890", "  5026a8b  ")).toBe("5026a8b");
    expect(shortCommit("5026a8b91234567890", "   ")).toBe("5026a8b");
    expect(shortCommit("  abcdef123456  ")).toBe("abcdef1");
    expect(shortCommit("abc12")).toBe("abc12");
    expect(shortCommit("")).toBe("");
    expect(shortCommit(undefined)).toBe("");
  });

  it("formatIsoTime formats valid ISO timestamps in UTC and gracefully handles empty or invalid strings", () => {
    expect(formatIsoTime("2026-12-14T15:30:45Z")).toBe("2026-12-14 15:30 UTC");
    expect(formatIsoTime("2026-12-14T15:30:00+02:00")).toBe("2026-12-14 13:30 UTC");
    expect(formatIsoTime(undefined)).toBe("");
    expect(formatIsoTime("")).toBe("");
    expect(formatIsoTime("not-a-timestamp")).toBe("not-a-timestamp");
  });
});
