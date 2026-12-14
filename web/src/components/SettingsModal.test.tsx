import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import {
  ActionHubSelfUpdate,
  ActionSelfUpdate,
  EventFleetUpdateProgress,
  VaultKeyManager,
  type ACtrlsClient,
  type AgentSkillsTargetStatus,
  type FleetUpdateSnapshot,
  type MachineInfo,
  type SessionSummary,
  type SystemUpdatesResponse,
} from "@actrls/protocol";
import { defaultSelectedAgents } from "./MachineSkillsSection.js";
import { SettingsModal } from "./SettingsModal.js";
import {
  buildSignedFleetUpdateRequest,
  countActiveSessions,
  defaultFleetSelection,
  extractFleetUpdateSnapshot,
  groupReleaseCommits,
  hasFleetUpdateAvailable,
  versionMatchesTarget,
} from "../utils/systemUpdates.js";

const mockMachine: MachineInfo = {
  machine_id: "m-mac",
  name: "MacBook Pro",
  os: "darwin",
  arch: "arm64",
  mode: "control",
  version: "v0.1.0",
  channel: "release",
  online: true,
  last_seen_at: 1700000000,
};

const releaseResponse: SystemUpdatesResponse = {
  channel: "release",
  available: true,
  checked_at: 1796220000,
  manifest: {
    schema_version: 1,
    channel: "release",
    version: "v0.2.0",
    tag: "v0.2.0",
    commit: "5026a8b91234567890abcdef1234567890abcdef",
    short_commit: "5026a8b",
    built_at: "2026-12-14T12:00:00Z",
    release_url: "https://github.com/66Ronghua99/ACtrls/releases/tag/v0.2.0",
    notes:
      "## What's New\n- One-click fleet updates\n- [Safe Link](https://github.com/66Ronghua99/ACtrls)\n- [Unsafe Link](javascript:alert(1))",
    artifacts: {
      "hub-linux-amd64": {
        filename: "actrls-hub-linux-amd64.tar.gz",
        url: "https://github.com/66Ronghua99/ACtrls/releases/download/v0.2.0/actrls-hub-linux-amd64.tar.gz",
        sha256: "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210",
        size: 18000000,
      },
      "agent-darwin-arm64": {
        filename: "actrls-agent-darwin-arm64.tar.gz",
        url: "https://github.com/66Ronghua99/ACtrls/releases/download/v0.2.0/actrls-agent-darwin-arm64.tar.gz",
        sha256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        size: 21000000,
      },
    },
  },
  hub: {
    role: "hub",
    name: "Hub",
    online: true,
    version: "v0.1.0",
    channel: "release",
    commit: "1111111222222233333333444444445555555566",
    os: "linux",
    arch: "amd64",
    update_available: true,
    eligible: true,
    artifact: {
      filename: "actrls-hub-linux-amd64.tar.gz",
      url: "https://github.com/66Ronghua99/ACtrls/releases/download/v0.2.0/actrls-hub-linux-amd64.tar.gz",
      sha256: "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210",
      size: 18000000,
    },
  },
  machines: [
    {
      role: "agent",
      machine_id: "m-mac",
      name: "MacBook Pro",
      online: true,
      mode: "control",
      version: "v0.1.0",
      channel: "release",
      os: "darwin",
      arch: "arm64",
      update_available: true,
      eligible: true,
      artifact: {
        filename: "actrls-agent-darwin-arm64.tar.gz",
        url: "https://github.com/66Ronghua99/ACtrls/releases/download/v0.2.0/actrls-agent-darwin-arm64.tar.gz",
        sha256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        size: 21000000,
      },
    },
    {
      role: "agent",
      machine_id: "m-ro",
      name: "Prod Readonly",
      online: true,
      mode: "readonly",
      version: "v0.1.0",
      channel: "release",
      os: "linux",
      arch: "amd64",
      update_available: true,
      eligible: false,
      ineligible_reason: "machine is in read-only mode",
    },
    {
      role: "agent",
      machine_id: "m-off",
      name: "Offline Box",
      online: false,
      os: "linux",
      update_available: false,
      eligible: false,
      ineligible_reason: "machine is offline",
    },
  ],
};

const devResponse: SystemUpdatesResponse = {
  channel: "dev",
  available: true,
  checked_at: 1796220100,
  manifest: {
    schema_version: 1,
    channel: "dev",
    version: "dev-20261214-aaaa111",
    tag: "dev-latest",
    commit: "aaaa111122223333444455556666777788889999",
    short_commit: "aaaa111",
    built_at: "2026-12-14T15:30:00Z",
    base_tag: "v0.1.0",
    release_url: "https://github.com/66Ronghua99/ACtrls/releases/tag/dev-latest",
    artifacts: {},
  },
  commits_since_current: [
    {
      sha: "aaaa111122223333",
      type: "feat",
      subject: "feat(web): add dual-track fleet updates UI",
      date: "2026-12-14T15:00:00Z",
    },
    {
      sha: "bbbb222233334444",
      type: "fix",
      subject: "fix(hub): guard replay nonce window during restart",
      date: "2026-12-14T14:00:00Z",
    },
    {
      sha: "cccc333344445555",
      type: "chore",
      subject: "chore(ci): tune release matrix",
      date: "2026-12-14T13:00:00Z",
    },
  ],
  hub: { ...releaseResponse.hub, update_available: true },
  machines: releaseResponse.machines,
};

function makeClient() {
  return {
    rpc: vi.fn().mockResolvedValue({ payload: {} }),
    getSystemUpdates: vi.fn().mockResolvedValue(releaseResponse),
    getSystemVersion: vi.fn().mockResolvedValue({ version: "v0.2.0", channel: "release", os: "linux", arch: "amd64", eligible: true }),
    startFleetUpdate: vi.fn(),
    getFleetUpdateStatus: vi.fn().mockResolvedValue(null),
    checkHealthz: vi.fn().mockResolvedValue(true),
    subscribeEvent: vi.fn(() => () => {}),
  } as unknown as ACtrlsClient & {
    getSystemUpdates: ReturnType<typeof vi.fn>;
  };
}

function makeVault(unlocked = true): VaultKeyManager {
  return {
    isUnlocked: () => unlocked,
    signWriteEnvelope: vi.fn(),
  } as unknown as VaultKeyManager;
}

describe("SettingsModal — Machine & Skills section", () => {
  it("renders modular SettingsModal with Machine & Skills controls and update indicators", () => {
    const html = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault()}
        machines={[mockMachine]}
        activeMachine={mockMachine}
        sessions={[]}
        initialSection="machine_skills"
        skillsNeedsUpdate
        releaseUpdateAvailable
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );
    expect(html).toContain("Settings");
    expect(html).toContain("Machine &amp; Skills");
    expect(html).toContain("System Updates");
    expect(html).toContain("MacBook Pro");
    expect(html).toContain("Control Enabled");
    expect(html).toContain("Install / Update Skills");
  });

  it("renders offline machine state and empty-machine state cleanly", () => {
    const offlineHtml = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault()}
        machines={[{ ...mockMachine, online: false }]}
        activeMachine={{ ...mockMachine, online: false }}
        sessions={[]}
        initialSection="machine_skills"
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );
    expect(offlineHtml).toContain("Bring <strong>MacBook Pro</strong> online");

    const emptyHtml = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault()}
        machines={[]}
        activeMachine={null}
        sessions={[]}
        initialSection="machine_skills"
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );
    expect(emptyHtml).toContain("No Machine Selected");
    expect(emptyHtml).toContain("System Updates");
  });

  it("selects enabled or already-installed skill targets by default", () => {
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

describe("SettingsModal — System Updates section", () => {
  it("renders Release notes safely, disables offline/readonly machines, warns on active sessions, and pre-selects eligible nodes", () => {
    const activeSessions: SessionSummary[] = [
      {
        machine_id: "m-mac",
        agent_type: "agy",
        project_id: "p1",
        project_name: "ACtrls",
        project_path: "/tmp/actrls",
        is_git_repo: true,
        session_id: "s1",
        title: "Running turn",
        status: "running",
        control_mode: "native",
        last_content_seq: 1,
        last_read_seq: 1,
        has_unread: false,
        watched: false,
      },
    ];

    const html = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault()}
        machines={[mockMachine]}
        activeMachine={mockMachine}
        sessions={activeSessions}
        initialSection="system_updates"
        initialUpdatesTab="release"
        initialReleaseData={releaseResponse}
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );

    expect(html).toContain("v0.2.0");
    expect(html).toContain("One-click fleet updates");
    expect(html).toContain('href="https://github.com/66Ronghua99/ACtrls"');
    expect(html).not.toContain("javascript:alert(1)");
    expect(html).toContain("machine is in read-only mode");
    expect(html).toContain("machine is offline");
    expect(html).toContain("1 active session currently running or waiting for input");
    expect(html).toContain("Continue updating remaining nodes &amp; Hub if an agent fails");
    expect(html).toContain("Update Selected (1 Agent + Hub)");
  });

  it("never auto-fetches Dev updates on render and displays explicit Check Latest Dev Updates CTA", () => {
    const client = makeClient();
    const html = renderToStaticMarkup(
      <SettingsModal
        client={client}
        vault={makeVault()}
        machines={[mockMachine]}
        activeMachine={mockMachine}
        sessions={[]}
        initialSection="system_updates"
        initialUpdatesTab="dev"
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );

    expect(client.getSystemUpdates).not.toHaveBeenCalled();
    expect(html).toContain("Check Latest Dev Updates");
    expect(html).toContain("never polled in the background");
  });

  it("renders grouped feat, fix, and other commits when Dev updates are loaded", () => {
    const html = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault()}
        machines={[mockMachine]}
        activeMachine={mockMachine}
        sessions={[]}
        initialSection="system_updates"
        initialUpdatesTab="dev"
        initialDevData={devResponse}
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );

    expect(html).toContain("dev-20261214-aaaa111");
    expect(html).toContain("Features (feat)");
    expect(html).toContain("feat(web): add dual-track fleet updates UI");
    expect(html).toContain("Fixes (fix)");
    expect(html).toContain("fix(hub): guard replay nonce window during restart");
    expect(html).toContain("Other");
    expect(html).toContain("chore(ci): tune release matrix");
  });

  it("renders live fleet rollout progress rows from FleetUpdateSnapshot", () => {
    const activeRollout: FleetUpdateSnapshot = {
      rollout_id: "rollout_abc123def456",
      channel: "release",
      version: "v0.2.0",
      status: "running",
      continue_on_agent_error: true,
      started_at: 1796220000,
      updated_at: 1796220005,
      hub: {
        role: "hub",
        name: "Hub",
        status: "pending",
        previous_version: "v0.1.0",
        target_version: "v0.2.0",
        updated_at: 1796220005,
      },
      machines: [
        {
          role: "agent",
          machine_id: "m-mac",
          name: "MacBook Pro",
          status: "downloading",
          previous_version: "v0.1.0",
          target_version: "v0.2.0",
          updated_at: 1796220005,
        },
        {
          role: "agent",
          machine_id: "m-err",
          name: "Build Box",
          status: "failed",
          previous_version: "v0.1.0",
          target_version: "v0.2.0",
          error: "ERR_UPDATE_NOT_SUPPORTED: service not installed",
          updated_at: 1796220005,
        },
      ],
    };

    const html = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault()}
        machines={[mockMachine]}
        activeMachine={mockMachine}
        sessions={[]}
        initialSection="system_updates"
        initialReleaseData={releaseResponse}
        initialRollout={activeRollout}
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );

    expect(html).toContain('data-testid="fleet-rollout-progress"');
    expect(html).toContain("Downloading");
    expect(html).toContain("Failed");
    expect(html).toContain("ERR_UPDATE_NOT_SUPPORTED: service not installed");
    expect(html).toContain("Pending");
  });
});

describe("System updates orchestration & Ed25519 signing helpers", () => {
  it("computes update availability, default selection, commit grouping, and active sessions accurately", () => {
    expect(hasFleetUpdateAvailable(releaseResponse)).toBe(true);
    expect(
      hasFleetUpdateAvailable({
        ...releaseResponse,
        hub: { ...releaseResponse.hub, update_available: false },
        machines: releaseResponse.machines.map((m) => ({ ...m, update_available: false })),
      })
    ).toBe(false);
    expect(hasFleetUpdateAvailable({ ...releaseResponse, available: false, manifest: undefined })).toBe(
      false
    );

    expect(defaultFleetSelection(releaseResponse)).toEqual({
      selectHub: true,
      selectedMachineIds: ["m-mac"],
    });

    const grouped = groupReleaseCommits([
      { sha: "1111111", type: "", subject: "feat(ui): new modal", date: "" },
      { sha: "2222222", type: "fix", subject: "fix: race", date: "" },
      { sha: "3333333", type: "refactor", subject: "refactor: clean up", date: "" },
    ]);
    expect(grouped.feat).toHaveLength(1);
    expect(grouped.fix).toHaveLength(1);
    expect(grouped.other).toHaveLength(1);

    expect(
      countActiveSessions([
        { status: "idle" } as SessionSummary,
        { status: "running" } as SessionSummary,
        { status: "waiting_input" } as SessionSummary,
      ])
    ).toBe(2);
  });

  it("refuses unsigned fleet updates when Vault is locked and signs Hub + per-machine Ed25519 envelopes when unlocked", async () => {
    const lockedVault = new VaultKeyManager();
    await expect(
      buildSignedFleetUpdateRequest({
        vault: lockedVault,
        channel: "release",
        manifest: releaseResponse.manifest!,
        hub: releaseResponse.hub,
        machines: releaseResponse.machines,
        selectHub: true,
        selectedMachineIds: ["m-mac"],
        continueOnAgentError: true,
      })
    ).rejects.toThrow("Vault signing key is locked");

    const unlockedVault = new VaultKeyManager();
    await unlockedVault.unlockWithPassphrase(
      "my-strong-vault-pass",
      btoa("0123456789abcdef"),
      false
    );

    const fleetReq = await buildSignedFleetUpdateRequest({
      vault: unlockedVault,
      channel: "release",
      manifest: releaseResponse.manifest!,
      hub: releaseResponse.hub,
      machines: releaseResponse.machines,
      selectHub: true,
      selectedMachineIds: ["m-mac"],
      continueOnAgentError: false,
    });

    expect(fleetReq.channel).toBe("release");
    expect(fleetReq.version).toBe("v0.2.0");
    expect(fleetReq.continue_on_agent_error).toBe(false);
    expect(fleetReq.hub_command?.machine_id).toBe("hub");
    expect(fleetReq.hub_command?.action).toBe(ActionHubSelfUpdate);
    expect(fleetReq.hub_command?.owner_sig.length).toBeGreaterThan(20);
    expect(fleetReq.hub_command?.payload.asset_url).toBe(releaseResponse.hub.artifact?.url);

    expect(fleetReq.machine_commands).toHaveLength(1);
    expect(fleetReq.machine_commands?.[0].machine_id).toBe("m-mac");
    expect(fleetReq.machine_commands?.[0].command.machine_id).toBe("m-mac");
    expect(fleetReq.machine_commands?.[0].command.action).toBe(ActionSelfUpdate);
    expect(fleetReq.machine_commands?.[0].command.owner_sig.length).toBeGreaterThan(20);
    expect(fleetReq.machine_commands?.[0].command.payload.sha256).toBe(
      releaseResponse.machines[0].artifact?.sha256
    );

    // Ineligible readonly machine must be rejected
    await expect(
      buildSignedFleetUpdateRequest({
        vault: unlockedVault,
        channel: "release",
        manifest: releaseResponse.manifest!,
        hub: releaseResponse.hub,
        machines: releaseResponse.machines,
        selectHub: false,
        selectedMachineIds: ["m-ro"],
        continueOnAgentError: true,
      })
    ).rejects.toThrow("machine is in read-only mode");
  });

  it("extracts system.fleet_update WS frames and matches reconnected Hub versions", () => {
    const snap: FleetUpdateSnapshot = {
      rollout_id: "rollout_1",
      channel: "release",
      version: "v0.2.0",
      status: "restarting_hub",
      continue_on_agent_error: true,
      started_at: 1796220000,
      updated_at: 1796220010,
      machines: [],
    };
    expect(
      extractFleetUpdateSnapshot({
        type: "event",
        action: EventFleetUpdateProgress,
        payload: snap,
      })
    ).toEqual(snap);
    expect(
      extractFleetUpdateSnapshot({
        type: "event",
        action: "session.updated",
        payload: snap,
      })
    ).toBeNull();

    expect(
      versionMatchesTarget(
        { version: "v0.2.0", channel: "release", commit: "5026a8b91234", os: "linux", arch: "amd64", eligible: true },
        "v0.2.0",
        "5026a8b912345678",
        "release"
      )
    ).toBe(true);
    expect(
      versionMatchesTarget(
        { version: "v0.1.0", channel: "release", commit: "111111122222", os: "linux", arch: "amd64", eligible: true },
        "v0.2.0",
        "5026a8b912345678",
        "release"
      )
    ).toBe(false);
    expect(
      versionMatchesTarget(
        { version: "dev-20261214-aaaa111", channel: "dev", commit: "aaaa111122223333", os: "linux", arch: "amd64", eligible: true },
        "dev-20261214-aaaa111",
        "aaaa111",
        "dev"
      )
    ).toBe(true);
  });
});
