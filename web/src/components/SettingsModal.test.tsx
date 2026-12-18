import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import {
  ActionHubSelfUpdate,
  ActionSelfUpdate,
  ActionSetHubNetworkConfig,
  ActionSetMachineNetworkConfig,
  canonicalWriteBytes,
  EventFleetUpdateProgress,
  VaultKeyManager,
  type HydraClient,
  type AgentSkillsTargetStatus,
  type FleetUpdateSnapshot,
  type MachineInfo,
  type NetworkAccelConfigView,
  type SessionSummary,
  type SystemUpdatesResponse,
} from "@hydra/protocol";
import { defaultSelectedAgents } from "./MachineSkillsSection.js";
import { SettingsModal } from "./SettingsModal.js";
import {
  THEME_REGISTRY,
  THEME_STORAGE_KEY,
  ThemeProvider,
  type ThemeDefinition,
} from "../theme/index.js";
import {
  buildSignedFleetUpdateRequest,
  buildSignedSetHubNetworkConfig,
  buildSignedSetMachineNetworkConfig,
  countActiveSessions,
  defaultFleetSelection,
  extractFleetUpdateSnapshot,
  groupReleaseCommits,
  hasFleetUpdateAvailable,
  mergeRolloutSnapshot,
  reconcileRolloutMachines,
  validateNetworkAccelForm,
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
    release_url: "https://github.com/66Ronghua99/Hydra/releases/tag/v0.2.0",
    notes:
      "## What's New\n- One-click fleet updates\n- [Safe Link](https://github.com/66Ronghua99/Hydra)\n- [Unsafe Link](javascript:alert(1))",
    artifacts: {
      "hub-linux-amd64": {
        filename: "hydra-hub-linux-amd64.tar.gz",
        url: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-hub-linux-amd64.tar.gz",
        sha256: "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210",
        size: 18000000,
      },
      "agent-darwin-arm64": {
        filename: "hydra-agent-darwin-arm64.tar.gz",
        url: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-darwin-arm64.tar.gz",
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
      filename: "hydra-hub-linux-amd64.tar.gz",
      url: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-hub-linux-amd64.tar.gz",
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
        filename: "hydra-agent-darwin-arm64.tar.gz",
        url: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-darwin-arm64.tar.gz",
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
    release_url: "https://github.com/66Ronghua99/Hydra/releases/tag/dev-latest",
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
    getHubNetworkConfig: vi.fn().mockResolvedValue({ mode: "direct", effective_source: "default" }),
    setHubNetworkConfig: vi.fn().mockResolvedValue({ mode: "direct", effective_source: "store" }),
    getMachineNetworkConfig: vi.fn().mockResolvedValue({
      type: "rpc_response",
      payload: { mode: "direct", effective_source: "default" },
    }),
    setMachineNetworkConfig: vi.fn().mockResolvedValue({
      type: "rpc_response",
      payload: { mode: "direct", effective_source: "config" },
    }),
    checkHealthz: vi.fn().mockResolvedValue(true),
    subscribeEvent: vi.fn(() => () => {}),
  } as unknown as HydraClient & {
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
    expect(html).toContain("Accounts");
    expect(html).toContain("System Updates");
    expect(html).toContain("MacBook Pro");
    expect(html).toContain("Control Enabled");
    expect(html).toContain("Install / Update Skills");
  });

  it("renders Accounts section when initialSection is accounts", () => {
    const html = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault()}
        machines={[mockMachine]}
        activeMachine={mockMachine}
        sessions={[]}
        initialSection="accounts"
        initialAccountsData={{
          machine_id: "m-mac",
          enabled: true,
          allow_remote_login: true,
          keepalive_interval_sec: 1800,
          clis: [
            {
              cli: "codex",
              supported: true,
              storage_backend: "macos_keychain",
              active_account_id: "acc-1",
              accounts: [
                {
                  account_id: "acc-1",
                  cli: "codex",
                  label: "Work Codex",
                  email: "work@example.com",
                  tier: "plus",
                  storage_format: "keychain",
                  active: true,
                  keepalive_enabled: true,
                  status: "valid",
                },
              ],
            },
          ],
        }}
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );
    expect(html).toContain("CLI Accounts — MacBook Pro");
    expect(html).toContain("Work Codex");
    expect(html).toContain("Storage: macOS Keychain");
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
        project_name: "Hydra",
        project_path: "/tmp/hydra",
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
    expect(html).toContain('href="https://github.com/66Ronghua99/Hydra"');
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

  it("prevents HTTP 202 start responses from clobbering fresher live WebSocket rollout snapshots", () => {
    const http202Initial: FleetUpdateSnapshot = {
      rollout_id: "rollout_race1",
      channel: "release",
      version: "v0.2.0",
      status: "running",
      continue_on_agent_error: false,
      started_at: 1796220000,
      updated_at: 1796220000,
      hub: {
        role: "hub",
        name: "Hub",
        status: "pending",
        previous_version: "v0.1.0",
        target_version: "v0.2.0",
        updated_at: 1796220000,
      },
      machines: [
        {
          role: "agent",
          machine_id: "m-mac",
          name: "MacBook Pro",
          status: "pending",
          previous_version: "v0.1.0",
          target_version: "v0.2.0",
          updated_at: 1796220000,
        },
      ],
    };

    // Baseline: accepts initial HTTP 202 when there is no prior snapshot.
    expect(mergeRolloutSnapshot(null, http202Initial, "start")).toEqual(http202Initial);

    // Fast WS terminal failure arrives in the same second before HTTP 202 resolves.
    const wsFastFailure: FleetUpdateSnapshot = {
      ...http202Initial,
      status: "aborted",
      hub: {
        ...http202Initial.hub!,
        status: "skipped",
        error: "skipped because 1 agent update(s) failed",
      },
      machines: [
        {
          ...http202Initial.machines[0],
          status: "failed",
          error: "ERR_UPDATE_NOT_SUPPORTED: service not installed",
        },
      ],
    };
    expect(mergeRolloutSnapshot(wsFastFailure, http202Initial, "start")).toEqual(wsFastFailure);

    // Fast WS restarting_hub arrives before HTTP 202 resolves (must not cancel reconnect loop).
    const wsRestartingHub: FleetUpdateSnapshot = {
      ...http202Initial,
      status: "restarting_hub",
      hub: {
        ...http202Initial.hub!,
        status: "restarting",
      },
      machines: [
        {
          ...http202Initial.machines[0],
          status: "restarting",
        },
      ],
    };
    expect(mergeRolloutSnapshot(wsRestartingHub, http202Initial, "start")).toEqual(wsRestartingHub);

    // WS mid-flight downloading arrives before HTTP 202 resolves.
    const wsDownloading: FleetUpdateSnapshot = {
      ...http202Initial,
      machines: [
        {
          ...http202Initial.machines[0],
          status: "downloading",
        },
      ],
    };
    expect(mergeRolloutSnapshot(wsDownloading, http202Initial, "start")).toEqual(wsDownloading);
  });

  it("prevents same-second status/updates polls and stale WS frames from regressing rollout or node progress", () => {
    const baseTime = 1796220010;
    const makeSnap = (
      status: FleetUpdateSnapshot["status"],
      agentStatus: string,
      hubStatus: string,
      updatedAt = baseTime,
      error?: string
    ): FleetUpdateSnapshot => ({
      rollout_id: "rollout_same_sec",
      channel: "release",
      version: "v0.2.0",
      status,
      continue_on_agent_error: true,
      started_at: baseTime,
      updated_at: updatedAt,
      hub: {
        role: "hub",
        name: "Hub",
        status: hubStatus,
        previous_version: "v0.1.0",
        target_version: "v0.2.0",
        updated_at: updatedAt,
      },
      machines: [
        {
          role: "agent",
          machine_id: "m-mac",
          name: "MacBook Pro",
          status: agentStatus,
          previous_version: "v0.1.0",
          target_version: "v0.2.0",
          ...(error ? { error } : {}),
          updated_at: updatedAt,
        },
      ],
    });

    const pendingSnap = makeSnap("running", "pending", "pending");
    const downloadingSnap = makeSnap("running", "downloading", "pending");
    const verifyingSnap = makeSnap("running", "verifying", "pending");
    const restartingAgentSnap = makeSnap("running", "restarting", "pending");
    const restartingHubSnap = makeSnap("restarting_hub", "restarting", "restarting");
    const localVerifiedCompleted = makeSnap("completed", "restarting", "completed", baseTime + 5);
    const localRollbackFailed = makeSnap("failed", "restarting", "failed", baseTime + 5);

    // Same-second stale poll must not regress per-node status (downloading -> pending).
    expect(mergeRolloutSnapshot(downloadingSnap, pendingSnap, "poll")).toEqual(downloadingSnap);

    // Same-second stale WS must not regress per-node status (restarting -> pending).
    expect(mergeRolloutSnapshot(restartingAgentSnap, pendingSnap, "ws")).toEqual(restartingAgentSnap);

    // Same-second stale poll must not regress rollout status (restarting_hub -> running).
    expect(mergeRolloutSnapshot(restartingHubSnap, downloadingSnap, "poll")).toEqual(restartingHubSnap);

    // Post-reconnect terminal states must never regress back to restarting_hub even if poll/WS has later timestamp.
    const lateRestartingHub = makeSnap("restarting_hub", "restarting", "restarting", baseTime + 10);
    expect(mergeRolloutSnapshot(localVerifiedCompleted, lateRestartingHub, "poll")).toEqual(
      localVerifiedCompleted
    );
    expect(mergeRolloutSnapshot(localRollbackFailed, lateRestartingHub, "ws")).toEqual(
      localRollbackFailed
    );

    // Same-second poll that strictly advances node or rollout rank IS accepted.
    expect(mergeRolloutSnapshot(downloadingSnap, restartingAgentSnap, "poll")).toEqual(
      restartingAgentSnap
    );
    expect(mergeRolloutSnapshot(restartingAgentSnap, restartingHubSnap, "poll")).toEqual(
      restartingHubSnap
    );

    // Same-second WS with equal rank (downloading -> verifying) advances cleanly, while redundant poll keeps prev.
    expect(mergeRolloutSnapshot(downloadingSnap, verifyingSnap, "ws")).toEqual(verifyingSnap);
    expect(mergeRolloutSnapshot(verifyingSnap, downloadingSnap, "poll")).toEqual(verifyingSnap);
  });

  it("replaces snapshots for genuinely newer rollout_ids while blocking older background polls", () => {
    const rollout1Completed: FleetUpdateSnapshot = {
      rollout_id: "rollout_1",
      channel: "release",
      version: "v0.2.0",
      status: "completed",
      continue_on_agent_error: true,
      started_at: 1796220000,
      updated_at: 1796220010,
      machines: [
        {
          role: "agent",
          machine_id: "m-mac",
          name: "MacBook Pro",
          status: "completed",
          updated_at: 1796220010,
        },
      ],
    };

    const rollout2Running: FleetUpdateSnapshot = {
      rollout_id: "rollout_2",
      channel: "release",
      version: "v0.2.1",
      status: "running",
      continue_on_agent_error: true,
      started_at: 1796220020,
      updated_at: 1796220020,
      machines: [
        {
          role: "agent",
          machine_id: "m-mac",
          name: "MacBook Pro",
          status: "pending",
          updated_at: 1796220020,
        },
      ],
    };

    // Newer rollout_id accepted from start, ws, and poll.
    expect(mergeRolloutSnapshot(rollout1Completed, rollout2Running, "start")).toEqual(
      rollout2Running
    );
    expect(mergeRolloutSnapshot(rollout1Completed, rollout2Running, "ws")).toEqual(rollout2Running);
    expect(mergeRolloutSnapshot(rollout1Completed, rollout2Running, "poll")).toEqual(
      rollout2Running
    );

    // Delayed background poll or stale WS for older rollout_1 must NOT clobber active rollout_2.
    expect(mergeRolloutSnapshot(rollout2Running, rollout1Completed, "poll")).toEqual(
      rollout2Running
    );
    expect(mergeRolloutSnapshot(rollout2Running, rollout1Completed, "ws")).toEqual(rollout2Running);

    // Same-second back-to-back rollouts: start and ws accept rollout_2, but ambiguous same-second poll cannot clobber rollout_2 back to rollout_1.
    const sameSecRollout1: FleetUpdateSnapshot = {
      ...rollout1Completed,
      started_at: 1796220020,
      updated_at: 1796220020,
      status: "failed",
    };
    expect(mergeRolloutSnapshot(sameSecRollout1, rollout2Running, "start")).toEqual(rollout2Running);
    expect(mergeRolloutSnapshot(sameSecRollout1, rollout2Running, "ws")).toEqual(rollout2Running);
    expect(mergeRolloutSnapshot(rollout2Running, sameSecRollout1, "poll")).toEqual(rollout2Running);
  });
});

// Cross-check vector matching Go internal/crypto/ed25519.go
// DeriveOwnerKeyFromPassphrase("my-strong-vault-pass", []byte("0123456789abcdef"))
const GO_VECTOR_PASSPHRASE = "my-strong-vault-pass";
const GO_VECTOR_SALT_B64 = btoa("0123456789abcdef");
const GO_VECTOR_PUBKEY_B64 = "m+x3JYxPkCxzjbEz9/W4fOzSN+Py1Us8LxkvwFiaNfM=";

function base64ToUint8Array(b64: string): Uint8Array<ArrayBuffer> {
  const bin = atob(b64);
  const out = new Uint8Array(new ArrayBuffer(bin.length));
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

describe("Network acceleration validation, Ed25519 signing, and SettingsModal SSR", () => {
  it("signs set_hub_network_config envelopes with machine_id='hub' verifiable via Web Crypto Ed25519", async () => {
    const lockedVault = new VaultKeyManager();
    await expect(
      buildSignedSetHubNetworkConfig(lockedVault, {
        mode: "mirror",
        mirror_url: "https://gh-proxy.example.com",
      })
    ).rejects.toThrow("Vault signing key is locked");

    const unlockedVault = new VaultKeyManager();
    await unlockedVault.unlockWithPassphrase(
      GO_VECTOR_PASSPHRASE,
      GO_VECTOR_SALT_B64,
      false,
      GO_VECTOR_PUBKEY_B64
    );

    const env = await buildSignedSetHubNetworkConfig(unlockedVault, {
      mode: "mirror",
      mirror_url: "  https://gh-proxy.example.com/prefix  ",
    });

    expect(env.machine_id).toBe("hub");
    expect(env.action).toBe(ActionSetHubNetworkConfig);
    expect(env.payload).toEqual({
      mode: "mirror",
      mirror_url: "https://gh-proxy.example.com/prefix",
    });
    expect(env.owner_sig.length).toBeGreaterThan(20);

    const pubKey = await crypto.subtle.importKey(
      "raw",
      base64ToUint8Array(GO_VECTOR_PUBKEY_B64),
      { name: "Ed25519" },
      false,
      ["verify"]
    );
    const { owner_sig, ...unsigned } = env;
    const verified = await crypto.subtle.verify(
      { name: "Ed25519" },
      pubKey,
      base64ToUint8Array(owner_sig),
      new Uint8Array(canonicalWriteBytes(unsigned))
    );
    expect(verified).toBe(true);
  });

  it("signs set_machine_network_config envelopes including apply_to_runtimes, no_proxy, and preserve_proxy_credentials", async () => {
    const unlockedVault = new VaultKeyManager();
    await unlockedVault.unlockWithPassphrase(
      GO_VECTOR_PASSPHRASE,
      GO_VECTOR_SALT_B64,
      false,
      GO_VECTOR_PUBKEY_B64
    );

    const env = await buildSignedSetMachineNetworkConfig(unlockedVault, "m-mac", {
      mode: "proxy",
      proxy_url: "http://alice:***@127.0.0.1:17890",
      preserve_proxy_credentials: true,
      no_proxy: "localhost,127.0.0.1,.corp.internal",
      apply_to_runtimes: true,
    });

    expect(env.machine_id).toBe("m-mac");
    expect(env.action).toBe(ActionSetMachineNetworkConfig);
    expect(env.payload).toEqual({
      mode: "proxy",
      proxy_url: "http://alice:***@127.0.0.1:17890",
      preserve_proxy_credentials: true,
      no_proxy: "localhost,127.0.0.1,.corp.internal",
      apply_to_runtimes: true,
    });

    const pubKey = await crypto.subtle.importKey(
      "raw",
      base64ToUint8Array(GO_VECTOR_PUBKEY_B64),
      { name: "Ed25519" },
      false,
      ["verify"]
    );
    const { owner_sig, ...unsigned } = env;
    const verified = await crypto.subtle.verify(
      { name: "Ed25519" },
      pubKey,
      base64ToUint8Array(owner_sig),
      new Uint8Array(canonicalWriteBytes(unsigned))
    );
    expect(verified).toBe(true);

    await expect(
      buildSignedSetMachineNetworkConfig(unlockedVault, "   ", {
        mode: "direct",
        apply_to_runtimes: false,
      })
    ).rejects.toThrow("Machine ID is required");
  });

  it("validates direct, proxy, and mirror network acceleration inputs accurately", () => {
    // Valid direct
    expect(
      validateNetworkAccelForm({ mode: "direct", proxyUrl: "", mirrorUrl: "" })
    ).toBeNull();

    // Valid proxy schemes
    for (const proxyUrl of [
      "http://127.0.0.1:17890",
      "https://proxy.example.com:8443",
      "socks5://127.0.0.1:1080",
      "socks5h://user:pass@127.0.0.1:1080",
      "socks5://[::1]:1080",
    ]) {
      expect(
        validateNetworkAccelForm({ mode: "proxy", proxyUrl, mirrorUrl: "" })
      ).toBeNull();
    }

    // Preserved credentials bypass proxy URL scheme/empty check
    expect(
      validateNetworkAccelForm({
        mode: "proxy",
        proxyUrl: "http://alice:***@127.0.0.1:17890",
        mirrorUrl: "",
        preserveProxyCredentials: true,
      })
    ).toBeNull();
    expect(
      validateNetworkAccelForm({
        mode: "proxy",
        proxyUrl: "",
        mirrorUrl: "",
        preserveProxyCredentials: true,
      })
    ).toBeNull();

    // Invalid proxy inputs
    expect(
      validateNetworkAccelForm({ mode: "proxy", proxyUrl: "", mirrorUrl: "" })
    ).toMatch(/required/i);
    expect(
      validateNetworkAccelForm({ mode: "proxy", proxyUrl: "ftp://127.0.0.1:21", mirrorUrl: "" })
    ).toMatch(/http:\/\/, https:\/\/, socks5:\/\/, or socks5h:\/\//i);
    expect(
      validateNetworkAccelForm({ mode: "proxy", proxyUrl: "http://127.0.0.1:7890?a=1", mirrorUrl: "" })
    ).toMatch(/query string or fragment/i);
    expect(
      validateNetworkAccelForm({ mode: "proxy", proxyUrl: "http://127.0.0.1:", mirrorUrl: "" })
    ).toMatch(/host and port/i);
    expect(
      validateNetworkAccelForm({ mode: "proxy", proxyUrl: "socks5://", mirrorUrl: "" })
    ).toMatch(/host/i);
    expect(
      validateNetworkAccelForm({
        mode: "proxy",
        proxyUrl: "http://127.0.0.1:7890\n",
        mirrorUrl: "",
        preserveProxyCredentials: true,
      })
    ).toMatch(/control characters/i);

    // Valid mirror URLs
    expect(
      validateNetworkAccelForm({
        mode: "mirror",
        proxyUrl: "",
        mirrorUrl: "https://gh-proxy.example.com",
      })
    ).toBeNull();
    expect(
      validateNetworkAccelForm({
        mode: "mirror",
        proxyUrl: "",
        mirrorUrl: "https://gh-proxy.example.com/github/",
      })
    ).toBeNull();

    // Invalid mirror URLs (non-HTTPS, userinfo, query, fragment, traversal)
    expect(
      validateNetworkAccelForm({
        mode: "mirror",
        proxyUrl: "",
        mirrorUrl: "http://gh-proxy.example.com",
      })
    ).toMatch(/https:\/\//i);
    expect(
      validateNetworkAccelForm({
        mode: "mirror",
        proxyUrl: "",
        mirrorUrl: "https://user:pass@gh-proxy.example.com",
      })
    ).toMatch(/userinfo|credentials/i);
    expect(
      validateNetworkAccelForm({
        mode: "mirror",
        proxyUrl: "",
        mirrorUrl: "https://@gh-proxy.example.com",
      })
    ).toMatch(/userinfo|credentials/i);
    expect(
      validateNetworkAccelForm({
        mode: "mirror",
        proxyUrl: "",
        mirrorUrl: "https://gh-proxy.example.com/?x=1",
      })
    ).toMatch(/query string or fragment/i);
    expect(
      validateNetworkAccelForm({
        mode: "mirror",
        proxyUrl: "",
        mirrorUrl: "https://gh-proxy.example.com/#section",
      })
    ).toMatch(/query string or fragment/i);
    expect(
      validateNetworkAccelForm({
        mode: "mirror",
        proxyUrl: "",
        mirrorUrl: "https://gh-proxy.example.com/a/../b",
      })
    ).toMatch(/path traversal/i);
  });

  it("renders machine Network Acceleration card in machine_skills with credential preservation, apply_to_runtimes, Hub-bypass note, and readonly/offline/locked guards", () => {
    const proxyConfig: NetworkAccelConfigView = {
      mode: "proxy",
      proxy_url: "http://alice:***@127.0.0.1:17890",
      has_proxy_credentials: true,
      no_proxy: "localhost,.corp.local",
      apply_to_runtimes: true,
      effective_source: "config",
    };

    const html = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault(true)}
        machines={[mockMachine]}
        activeMachine={mockMachine}
        sessions={[]}
        initialSection="machine_skills"
        initialMachineNetworkConfig={proxyConfig}
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );

    expect(html).toContain('data-testid="machine-network-accel-card"');
    expect(html).toContain("http://alice:***@127.0.0.1:17890");
    expect(html).toContain("Saved credentials preserved");
    expect(html).toContain("Apply proxy to spawned CLI runtimes");
    expect(html).toContain("localhost,.corp.local");
    expect(html).toContain(
      "Loopback (127.0.0.1, localhost, ::1) and Hub address are always bypassed"
    );
    expect(html).toContain("Save Network Config");
    expect(html).toContain('data-testid="machine-network-source-badge"');

    // Locked Vault prompt
    const lockedHtml = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault(false)}
        machines={[mockMachine]}
        activeMachine={mockMachine}
        sessions={[]}
        initialSection="machine_skills"
        initialMachineNetworkConfig={proxyConfig}
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );
    expect(lockedHtml).toContain("Unlock Vault to Save");

    // Read-only machine disables Save
    const readonlyMachine: MachineInfo = { ...mockMachine, mode: "readonly" };
    const readonlyHtml = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault(true)}
        machines={[readonlyMachine]}
        activeMachine={readonlyMachine}
        sessions={[]}
        initialSection="machine_skills"
        initialMachineNetworkConfig={proxyConfig}
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );
    expect(readonlyHtml).toContain("Machine is in read-only mode.");
    expect(readonlyHtml).toMatch(/<button[^>]*disabled=""[^>]*>[^<]*<svg[\s\S]*?Save Network Config/);

    // Offline machine disables Save and displays offline notice
    const offlineMachine: MachineInfo = { ...mockMachine, online: false };
    const offlineHtml = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault(true)}
        machines={[offlineMachine]}
        activeMachine={offlineMachine}
        sessions={[]}
        initialSection="machine_skills"
        initialMachineNetworkConfig={proxyConfig}
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );
    expect(offlineHtml).toContain("MacBook Pro is offline.");
    expect(offlineHtml).toMatch(/<button[^>]*disabled=""[^>]*>[^<]*<svg[\s\S]*?Save Network Config/);
  });

  it("renders Hub Update Acceleration card and machine selector in system_updates section", () => {
    const secondMachine: MachineInfo = {
      ...mockMachine,
      machine_id: "m-linux",
      name: "Linux Build Box",
      os: "linux",
      arch: "amd64",
      mode: "readonly",
      online: true,
    };
    const offlineMachine: MachineInfo = {
      ...mockMachine,
      machine_id: "m-off",
      name: "Offline Box",
      online: false,
    };

    const hubMirrorConfig: NetworkAccelConfigView = {
      mode: "mirror",
      mirror_url: "https://gh-proxy.example.com",
      effective_source: "store",
    };
    const macProxyConfig: NetworkAccelConfigView = {
      mode: "proxy",
      proxy_url: "socks5://127.0.0.1:1080",
      apply_to_runtimes: true,
      effective_source: "config",
    };

    const html = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault(true)}
        machines={[offlineMachine, mockMachine, secondMachine]}
        activeMachine={mockMachine}
        sessions={[]}
        initialSection="system_updates"
        initialReleaseData={releaseResponse}
        initialHubNetworkConfig={hubMirrorConfig}
        initialMachineNetworkConfigs={{ "m-mac": macProxyConfig }}
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );

    expect(html).toContain('data-testid="update-acceleration-section"');
    expect(html).toContain("Update Acceleration — Hub &amp; Machines");
    expect(html).toContain('data-testid="hub-network-accel-card"');
    expect(html).toContain("https://gh-proxy.example.com");
    expect(html).toContain("SHA-256 checksum verification");
    expect(html).toContain('data-testid="hub-network-source-badge"');
    expect(html).toContain("store");
    expect(html).toContain('aria-label="Select machine for network acceleration"');
    expect(html).toContain("MacBook Pro (online)");
    expect(html).toContain("Linux Build Box (read-only)");
    expect(html).toContain("Offline Box (offline)");
    // Online machine prioritized as default selection, hydrating its initial proxy config
    expect(html).toContain("Machine Acceleration — MacBook Pro");
    expect(html).toContain("socks5://127.0.0.1:1080");
  });

  it("reconciles restarting agent nodes to completed once live machine reports target version/commit", () => {
    const rolloutSnap: FleetUpdateSnapshot = {
      rollout_id: "rollout_dev_1",
      channel: "dev",
      version: "dev-20261215-03bf647",
      commit: "03bf6470857caf4aa7553e3cf25b77d69fb53c14",
      status: "completed",
      continue_on_agent_error: false,
      started_at: 1797321000,
      updated_at: 1797321020,
      machines: [
        {
          role: "agent",
          machine_id: "m-mac",
          name: "Corys-Mac.local",
          status: "restarting",
          previous_version: "dev-20261215-6cfb5e1",
          target_version: "dev-20261215-03bf647",
          updated_at: 1797321020,
        },
      ],
    };

    // Still on old commit -> remains restarting
    const oldMac: MachineInfo = {
      ...mockMachine,
      version: "dev-20261215-6cfb5e1",
      commit: "6cfb5e1000000000000000000000000000000000",
      online: true,
    };
    const stillRestarting = reconcileRolloutMachines(rolloutSnap, [oldMac]);
    expect(stillRestarting?.machines[0].status).toBe("restarting");

    // Offline even with matching commit -> remains restarting
    const offlineNewMac: MachineInfo = {
      ...mockMachine,
      version: "dev-20261215-03bf647",
      commit: "03bf6470857caf4aa7553e3cf25b77d69fb53c14",
      online: false,
    };
    expect(reconcileRolloutMachines(rolloutSnap, [offlineNewMac])?.machines[0].status).toBe(
      "restarting"
    );

    // Online with matching target commit -> promoted to completed
    const onlineNewMac: MachineInfo = { ...offlineNewMac, online: true };
    const reconciled = reconcileRolloutMachines(rolloutSnap, [onlineNewMac]);
    expect(reconciled?.machines[0].status).toBe("completed");

    // SSR rendering of SettingsModal reflects Completed instead of stuck Restarting
    const html = renderToStaticMarkup(
      <SettingsModal
        client={makeClient()}
        vault={makeVault(true)}
        machines={[onlineNewMac]}
        activeMachine={onlineNewMac}
        sessions={[]}
        initialSection="system_updates"
        initialUpdatesTab="dev"
        initialRollout={rolloutSnap}
        onToggleMode={() => {}}
        onRequestUnlock={() => {}}
        onClose={() => {}}
      />
    );
    expect(html).toContain('data-testid="fleet-rollout-progress"');
    expect(html).not.toContain(">Restarting<");
  });
});

describe("SettingsModal — Appearance section", () => {
  const customNordTheme: ThemeDefinition = {
    id: "nord",
    name: "Nord Polar",
    description: "Arctic slate surfaces with frost accents",
    appearance: "dark",
    preview: {
      canvas: "#2e3440",
      surface: "#3b4252",
      elevated: "#434c5e",
      accent: "#88c0d0",
      text: "#eceff4",
    },
  };

  const customPaperTheme: ThemeDefinition = {
    id: "paper",
    name: "Warm Paper",
    description: "Soft ivory paper surfaces with ink typography",
    appearance: "light",
    preview: {
      canvas: "#faf7f2",
      surface: "#fffdf9",
      elevated: "#f2ece1",
      accent: "#b45309",
      text: "#1c1917",
    },
  };

  it("defaults initialSection to machine_skills while exposing the Appearance nav item", () => {
    const html = renderToStaticMarkup(
      <ThemeProvider>
        <SettingsModal
          client={makeClient()}
          vault={makeVault()}
          machines={[mockMachine]}
          activeMachine={mockMachine}
          sessions={[]}
          onToggleMode={() => {}}
          onRequestUnlock={() => {}}
          onClose={() => {}}
        />
      </ThemeProvider>
    );

    expect(html).toContain("Appearance");
    expect(html).toContain("Machine &amp; Skills");
    expect(html).toContain("System Updates");
    expect(html).toContain("Control Enabled");
    expect(html).not.toContain('data-testid="appearance-section"');
  });

  it("renders Follow System / Fixed Theme toggle, swatch previews, and Daytime/Nighttime pairing from THEME_REGISTRY", () => {
    const html = renderToStaticMarkup(
      <ThemeProvider>
        <SettingsModal
          client={makeClient()}
          vault={makeVault()}
          machines={[mockMachine]}
          activeMachine={mockMachine}
          sessions={[]}
          initialSection="appearance"
          onToggleMode={() => {}}
          onRequestUnlock={() => {}}
          onClose={() => {}}
        />
      </ThemeProvider>
    );

    expect(html).toContain('data-testid="appearance-section"');
    expect(html).toContain("Theme &amp; Display Preferences");
    expect(html).toContain("Follow System");
    expect(html).toContain("Fixed Theme");
    expect(html).toContain("Daytime (Light)");
    expect(html).toContain("Nighttime (Dark)");
    expect(html).toContain("saved locally in this browser");

    for (const theme of THEME_REGISTRY) {
      expect(html).toContain(`data-theme-card="${theme.id}"`);
      expect(html).toContain(theme.name);
      expect(html).toContain(theme.description);
    }

    expect(html).toContain('data-swatch="canvas"');
    expect(html).toContain('data-swatch="surface"');
    expect(html).toContain('data-swatch="elevated"');
    expect(html).toContain('data-swatch="accent"');
    expect(html).toContain('data-swatch="text"');
  });

  it("renders extended custom registries dynamically without hardcoding theme count", () => {
    const extendedRegistry: readonly ThemeDefinition[] = [
      ...THEME_REGISTRY,
      customNordTheme,
      customPaperTheme,
    ];

    const html = renderToStaticMarkup(
      <ThemeProvider registry={extendedRegistry}>
        <SettingsModal
          client={makeClient()}
          vault={makeVault()}
          machines={[mockMachine]}
          activeMachine={mockMachine}
          sessions={[]}
          initialSection="appearance"
          onToggleMode={() => {}}
          onRequestUnlock={() => {}}
          onClose={() => {}}
        />
      </ThemeProvider>
    );

    expect(html).toContain('data-theme-card="dark"');
    expect(html).toContain('data-theme-card="light"');
    expect(html).toContain('data-theme-card="nord"');
    expect(html).toContain('data-theme-card="paper"');
    expect(html).toContain("Nord Polar");
    expect(html).toContain("Warm Paper");
  });

  it("renders flat Fixed Theme presets grid when preference mode is fixed", () => {
    const extendedRegistry: readonly ThemeDefinition[] = [
      ...THEME_REGISTRY,
      customNordTheme,
      customPaperTheme,
    ];
    const storageMap = new Map<string, string>([
      [
        THEME_STORAGE_KEY,
        JSON.stringify({
          mode: "fixed",
          themeId: "paper",
          lightThemeId: "light",
          darkThemeId: "dark",
        }),
      ],
    ]);
    const prevWindow = globalThis.window;
    Object.defineProperty(globalThis, "window", {
      configurable: true,
      writable: true,
      value: {
        localStorage: {
          getItem: (k: string) => storageMap.get(k) ?? null,
          setItem: (k: string, v: string) => {
            storageMap.set(k, v);
          },
        },
        matchMedia: () => ({ matches: false }),
      },
    });

    try {
      const html = renderToStaticMarkup(
        <ThemeProvider registry={extendedRegistry}>
          <SettingsModal
            client={makeClient()}
            vault={makeVault()}
            machines={[mockMachine]}
            activeMachine={mockMachine}
            sessions={[]}
            initialSection="appearance"
            onToggleMode={() => {}}
            onRequestUnlock={() => {}}
            onClose={() => {}}
          />
        </ThemeProvider>
      );

      expect(html).toContain('aria-label="Fixed theme presets"');
      expect(html).toContain("4 themes");
      expect(html).toContain("Fixed Theme · Active: Warm Paper");
      expect(html).toContain('data-theme-card="paper"');
      expect(html).not.toContain('aria-label="Daytime light theme"');
    } finally {
      Object.defineProperty(globalThis, "window", {
        configurable: true,
        writable: true,
        value: prevWindow,
      });
    }
  });
});
