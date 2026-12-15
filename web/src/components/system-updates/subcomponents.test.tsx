import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type {
  ACtrlsClient,
  FleetUpdateSnapshot,
  MachineInfo,
  SystemUpdatesResponse,
  UpdateNodeStatus,
  VaultKeyManager,
} from "@actrls/protocol";
import { FleetRolloutProgressCard } from "./FleetRolloutProgressCard.js";
import { FleetTargetsChecklist } from "./FleetTargetsChecklist.js";
import { UpdateAccelerationPanel } from "./UpdateAccelerationPanel.js";
import { safeUrlTransform, UpdateChannelDetails } from "./UpdateChannelDetails.js";

const sampleRollout: FleetUpdateSnapshot = {
  rollout_id: "rollout_ui_1",
  channel: "release",
  version: "v0.3.0",
  status: "restarting_hub",
  continue_on_agent_error: true,
  started_at: 1796220000,
  updated_at: 1796220010,
  hub: {
    role: "hub",
    name: "Hub",
    status: "restarting",
    previous_version: "v0.2.0",
    target_version: "v0.3.0",
    updated_at: 1796220010,
  },
  machines: [
    {
      role: "agent",
      machine_id: "m-1",
      name: "Mac Studio",
      status: "completed",
      previous_version: "v0.2.0",
      target_version: "v0.3.0",
      updated_at: 1796220008,
    },
  ],
};

const hubNode: UpdateNodeStatus = {
  role: "hub",
  name: "Hub",
  online: true,
  version: "v0.2.0",
  channel: "release",
  commit: "1111111222222233333333",
  os: "linux",
  arch: "amd64",
  update_available: true,
  eligible: true,
  artifact: {
    filename: "actrls-hub-linux-amd64.tar.gz",
    url: "https://github.com/66Ronghua99/ACtrls/releases/download/v0.3.0/actrls-hub-linux-amd64.tar.gz",
    sha256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
    size: 18000000,
  },
};

describe("FleetRolloutProgressCard", () => {
  it("renders all 4 reconnect banner phases and toggles Dismiss visibility based on rolloutRunning", () => {
    const pollingBeforeHtml = renderToStaticMarkup(
      <FleetRolloutProgressCard
        rollout={sampleRollout}
        reconnectState={{ phase: "polling", attempts: 2, sawDisconnect: false }}
        rolloutRunning
        onDismiss={() => {}}
        onRetryReconnect={() => {}}
      />
    );
    expect(pollingBeforeHtml).toContain('data-testid="fleet-rollout-progress"');
    expect(pollingBeforeHtml).toContain("Waiting for Hub restart to complete (check 2)…");
    expect(pollingBeforeHtml).not.toContain("Dismiss");

    const pollingAfterHtml = renderToStaticMarkup(
      <FleetRolloutProgressCard
        rollout={sampleRollout}
        reconnectState={{ phase: "polling", attempts: 4, sawDisconnect: true }}
        rolloutRunning
        onDismiss={() => {}}
        onRetryReconnect={() => {}}
      />
    );
    expect(pollingAfterHtml).toContain(
      "Hub is restarting… waiting for /healthz reconnect (attempt 4)"
    );

    const verifiedHtml = renderToStaticMarkup(
      <FleetRolloutProgressCard
        rollout={{ ...sampleRollout, status: "completed" }}
        reconnectState={{
          phase: "verified",
          version: {
            version: "v0.3.0",
            short_commit: "abc1234",
            channel: "release",
            os: "linux",
            arch: "amd64",
            eligible: true,
          },
        }}
        rolloutRunning={false}
        onDismiss={() => {}}
        onRetryReconnect={() => {}}
      />
    );
    expect(verifiedHtml).toContain("Hub reconnected on");
    expect(verifiedHtml).toContain("v0.3.0");
    expect(verifiedHtml).toContain("(abc1234)");
    expect(verifiedHtml).toContain("Reload Web UI");
    expect(verifiedHtml).toContain("Dismiss");

    const rollbackHtml = renderToStaticMarkup(
      <FleetRolloutProgressCard
        rollout={{ ...sampleRollout, status: "failed" }}
        reconnectState={{
          phase: "rollback_suspected",
          version: {
            version: "v0.2.0",
            channel: "release",
            os: "linux",
            arch: "amd64",
            eligible: true,
          },
          expectedVersion: "v0.3.0",
        }}
        rolloutRunning={false}
        onDismiss={() => {}}
        onRetryReconnect={() => {}}
      />
    );
    expect(rollbackHtml).toContain("Automatic rollback may have occurred");
    expect(rollbackHtml).toContain("v0.2.0");
    expect(rollbackHtml).toContain("v0.3.0");

    const timeoutHtml = renderToStaticMarkup(
      <FleetRolloutProgressCard
        rollout={sampleRollout}
        reconnectState={{ phase: "timeout" }}
        rolloutRunning={false}
        onDismiss={() => {}}
        onRetryReconnect={() => {}}
      />
    );
    expect(timeoutHtml).toContain("Timed out waiting for Hub to reconnect after restart.");
    expect(timeoutHtml).toContain("Retry Connection");
    expect(timeoutHtml).toContain("Reload Web UI");
  });
});

describe("UpdateChannelDetails", () => {
  it("sanitizes unsafe Markdown URLs and blocks non-HTTPS release_url links", () => {
    expect(safeUrlTransform("https://github.com/66Ronghua99/ACtrls")).toBe(
      "https://github.com/66Ronghua99/ACtrls"
    );
    expect(safeUrlTransform("javascript:alert(1)")).toBe("");
    expect(safeUrlTransform("http://example.com")).toBe("");
    expect(safeUrlTransform("data:text/html,<script>alert(1)</script>")).toBe("");

    const releaseData: SystemUpdatesResponse = {
      channel: "release",
      available: true,
      checked_at: 1796220000,
      manifest: {
        schema_version: 1,
        channel: "release",
        version: "v0.3.0",
        tag: "v0.3.0",
        commit: "abcdef1234567890",
        built_at: "2026-12-14T12:00:00Z",
        release_url: "javascript:alert(2)",
        notes: "[Good](https://example.com/docs) and [Bad](javascript:alert(1))",
        artifacts: {},
      },
      hub: hubNode,
      machines: [],
    };

    const html = renderToStaticMarkup(
      <UpdateChannelDetails
        activeTab="release"
        releaseData={releaseData}
        releaseLoading={false}
        releaseUpdateAvailable
        devData={null}
        devLoading={false}
        devUpdateAvailable={false}
        onCheckDevUpdates={() => {}}
      />
    );
    expect(html).toContain('data-testid="release-notes"');
    expect(html).toContain('href="https://example.com/docs"');
    expect(html).not.toContain("javascript:alert");
    expect(html).not.toContain("Release Page");
  });

  it("renders Dev tab empty-commits notice differentiating Hub-matched vs fully up-to-date states", () => {
    const devBase: SystemUpdatesResponse = {
      channel: "dev",
      available: true,
      checked_at: 1796220000,
      manifest: {
        schema_version: 1,
        channel: "dev",
        version: "dev-20261214-aaaa111",
        tag: "dev-latest",
        commit: "aaaa111122223333",
        short_commit: "aaaa111",
        built_at: "2026-12-14T15:30:00Z",
        base_tag: "v0.2.0",
        artifacts: {},
      },
      commits_since_current: [],
      hub: { ...hubNode, update_available: false },
      machines: [],
    };

    const upToDateHtml = renderToStaticMarkup(
      <UpdateChannelDetails
        activeTab="dev"
        releaseData={null}
        releaseLoading={false}
        releaseUpdateAvailable={false}
        devData={devBase}
        devLoading={false}
        devUpdateAvailable={false}
        onCheckDevUpdates={() => {}}
      />
    );
    expect(upToDateHtml).toContain("Up to date — no new commits since your currently running build.");
    expect(upToDateHtml).not.toContain('data-testid="dev-commits"');

    const machinesPendingHtml = renderToStaticMarkup(
      <UpdateChannelDetails
        activeTab="dev"
        releaseData={null}
        releaseLoading={false}
        releaseUpdateAvailable={false}
        devData={devBase}
        devLoading={false}
        devUpdateAvailable
        onCheckDevUpdates={() => {}}
      />
    );
    expect(machinesPendingHtml).toContain(
      "Hub already matches this dev commit; one or more connected machines can still be updated below."
    );
  });
});

describe("FleetTargetsChecklist", () => {
  it("renders active-sessions warning, consolidated eligibility badges, and accessible labels", () => {
    const machines: UpdateNodeStatus[] = [
      {
        role: "agent",
        machine_id: "m-up",
        name: "Up To Date Box",
        online: true,
        mode: "control",
        version: "v0.3.0",
        channel: "release",
        os: "linux",
        arch: "amd64",
        update_available: false,
        eligible: true,
        artifact: {
          filename: "actrls-agent-linux-amd64.tar.gz",
          url: "https://github.com/66Ronghua99/ACtrls/releases/download/v0.3.0/actrls-agent-linux-amd64.tar.gz",
          sha256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
          size: 20000000,
        },
      },
      {
        role: "agent",
        machine_id: "m-noart",
        name: "ARMv6 Box",
        online: true,
        mode: "control",
        version: "v0.2.0",
        os: "linux",
        arch: "arm",
        update_available: true,
        eligible: false,
      },
    ];

    const html = renderToStaticMarkup(
      <FleetTargetsChecklist
        manifestVersion="v0.3.0"
        hub={hubNode}
        machines={machines}
        selection={{ selectHub: true, selectedMachineIds: [] }}
        activeSessionCount={2}
        rolloutRunning={false}
        continueOnAgentError
        onToggleHub={() => {}}
        onToggleMachine={() => {}}
        onContinueOnAgentErrorChange={() => {}}
      />
    );

    expect(html).toContain('data-testid="active-sessions-warning"');
    expect(html).toContain("2 active sessions currently running or waiting for input");
    expect(html).toContain('aria-label="Select Hub for update"');
    expect(html).toContain('aria-label="Select Up To Date Box for update"');
    expect(html).toContain('aria-label="Select ARMv6 Box for update"');
    expect(html).toContain("Update available");
    expect(html).toContain("Up to date");
    expect(html).toContain("No matching agent artifact");
  });
});

describe("UpdateAccelerationPanel", () => {
  it("renders empty-machines notice when no machines are enrolled", () => {
    const client = {
      getHubNetworkConfig: vi.fn().mockResolvedValue({ mode: "direct", effective_source: "default" }),
    } as unknown as ACtrlsClient;
    const vault = { isUnlocked: () => true } as unknown as VaultKeyManager;

    const html = renderToStaticMarkup(
      <UpdateAccelerationPanel
        client={client}
        vault={vault}
        machines={[] as MachineInfo[]}
        onRequestUnlock={() => {}}
        initialHubNetworkConfig={{ mode: "direct", effective_source: "default" }}
      />
    );
    expect(html).toContain('data-testid="update-acceleration-section"');
    expect(html).toContain('aria-expanded="true"');
    expect(html).toContain("Hub + 0 online machines");
    expect(html).toContain("No machines enrolled yet.");
  });
});
