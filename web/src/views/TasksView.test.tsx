import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { ACtrlsClient, MachineInfo, VaultKeyManager } from "@actrls/protocol";
import { TasksView } from "./TasksView.js";
import { deriveBotSessionStatus } from "../components/TaskDetailDrawer.js";

function mockClient(): ACtrlsClient {
  return {
    rpc: vi.fn(async () => ({ type: "rpc_response", payload: {} })),
    subscribeEvent: vi.fn(() => () => {}),
  } as unknown as ACtrlsClient;
}

function mockVault(): VaultKeyManager {
  return {
    isUnlocked: vi.fn(() => true),
    signWriteEnvelope: vi.fn(async () => ({})),
  } as unknown as VaultKeyManager;
}

const onlineMachine: MachineInfo = {
  machine_id: "m-1",
  name: "mac-mini",
  os: "darwin",
  mode: "control",
  online: true,
  last_seen_at: 1796220000,
};

const secondOnlineMachine: MachineInfo = {
  machine_id: "m-2",
  name: "linux-box",
  os: "linux",
  mode: "control",
  online: true,
  last_seen_at: 1796220000,
};

describe("TasksView standalone tab SSR smoke", () => {
  it("renders empty-state cold-start onboarding with starter packs and Global scope rail without a local machine selector", () => {
    const html = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[onlineMachine, secondOnlineMachine]}
        selectedMachineId="m-1"
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(html).toContain("Task Hub &amp; Bots");
    expect(html).toContain("Global");
    expect(html).toContain("Initialize Bots");
    expect(html).toContain("dev-pr-flow");
    expect(html).toContain("pr-ci-hardened");
    expect(html).toContain("agy · gemini-4-neon · high");
    expect(html).not.toContain('aria-label="Select machine"');
  });

  it("renders empty machine prompt when no machines are enrolled", () => {
    const html = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[]}
        selectedMachineId={null}
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(html).toContain("No machines enrolled yet");
  });

  it("renders offline notice when active machine is offline", () => {
    const html = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[{ ...onlineMachine, online: false }]}
        selectedMachineId="m-1"
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(html).toContain("mac-mini");
    expect(html).toContain("currently offline");
  });
});

describe("deriveBotSessionStatus", () => {
  it("returns idle for completed or cancelled runs", () => {
    expect(deriveBotSessionStatus("completed", "completed")).toBe("idle");
    expect(deriveBotSessionStatus("cancelled", "cancelled")).toBe("idle");
    expect(deriveBotSessionStatus("running", "completed")).toBe("idle");
  });

  it("returns running only while both run and task are actively running", () => {
    expect(deriveBotSessionStatus("running", "running")).toBe("running");
    expect(deriveBotSessionStatus("running", "gate_checking")).toBe("running");
  });

  it("returns error for failed or interrupted runs", () => {
    expect(deriveBotSessionStatus("failed", "failed")).toBe("error");
    expect(deriveBotSessionStatus("interrupted", "ready")).toBe("error");
  });
});
