import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { ACtrlsClient, AgentSkillsTargetStatus, MachineInfo, VaultKeyManager } from "@actrls/protocol";
import { defaultSelectedAgents, MachineSettingsModal } from "./MachineSettingsModal.js";

const mockMachine: MachineInfo = {
  machine_id: "m-mac",
  name: "MacBook Pro",
  os: "darwin",
  mode: "control",
  online: true,
  last_seen_at: 1700000000,
};

function makeClient(): ACtrlsClient {
  return {
    rpc: vi.fn().mockResolvedValue({ payload: {} }),
  } as unknown as ACtrlsClient;
}

function makeVault(): VaultKeyManager {
  return {
    isUnlocked: () => true,
    signWriteEnvelope: vi.fn(),
  } as unknown as VaultKeyManager;
}

describe("MachineSettingsModal", () => {
  it("renders machine settings dialog safely via SSR", () => {
    const html = renderToStaticMarkup(
      <MachineSettingsModal
        client={makeClient()}
        vault={makeVault()}
        machine={mockMachine}
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );
    expect(html).toContain("Machine Settings — MacBook Pro");
    expect(html).toContain("Control Enabled");
    expect(html).toContain("Install / Update Skills");
  });

  it("renders offline state cleanly when machine is offline", () => {
    const html = renderToStaticMarkup(
      <MachineSettingsModal
        client={makeClient()}
        vault={makeVault()}
        machine={{ ...mockMachine, online: false }}
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );
    expect(html).toContain("Bring <strong>MacBook Pro</strong> online");
  });

  it("selects enabled or already-installed targets by default", () => {
    const targets: AgentSkillsTargetStatus[] = [
      {
        agent: "agy",
        label: "Antigravity (agy)",
        enabled: true,
        skills_dir: "/Users/me/.gemini/skills",
        dir_exists: true,
        is_symlink_dir: true,
        resolved_dir: "/Users/me/dotfiles/skills",
        shared_with: ["omp"],
        status: "not_installed",
        skills: [],
      },
      {
        agent: "codex",
        label: "Codex CLI",
        enabled: false,
        skills_dir: "/Users/me/.codex/skills",
        dir_exists: true,
        is_symlink_dir: false,
        resolved_dir: "/Users/me/.codex/skills",
        status: "outdated",
        skills: [],
      },
      {
        agent: "omp",
        label: "Oh My Pi (omp)",
        enabled: false,
        skills_dir: "/Users/me/.omp/agent/skills",
        dir_exists: false,
        is_symlink_dir: false,
        resolved_dir: "/Users/me/.omp/agent/skills",
        status: "not_installed",
        skills: [],
      },
    ];
    expect(defaultSelectedAgents(targets)).toEqual(["agy", "codex"]);
  });
});
