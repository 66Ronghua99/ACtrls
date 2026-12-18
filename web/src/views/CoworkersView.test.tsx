import React from "react";
import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import {
  EventCoworkerRosterUpdated,
  EventWorkroomMemberStatus,
  EventWorkroomMessage,
  EventWorkroomUpdated,
  type CoworkerSummary,
  type HydraClient,
  type MachineInfo,
  type VaultKeyManager,
  type WireFrame,
  type WorkroomMessage,
  type WorkroomSummary,
} from "@hydra/protocol";
import {
  applyCoworkerWireFrameToAttentionState,
  applyWorkroomUpdatedAttentionMap,
  buildAttentionMapFromWorkrooms,
  countNeedsBossWorkrooms,
  isCoworkerAntiNoiseIgnoredEvent,
  pruneCoworkersNeedsBossByValidMachines,
} from "../hooks/useCoworkerNotifications.js";
import {
  CoworkersView,
  appendUniqueWorkroomMessage,
  applyMemberStatusToWorkroom,
  buildMemberSessionSummary,
  mergeWorkroomInList,
} from "./CoworkersView.js";

function createMockClient(): HydraClient {
  return {
    rpc: vi.fn().mockResolvedValue({ payload: {} }),
    listCoworkers: vi.fn().mockResolvedValue({ payload: { machine_id: "m1", coworkers: [] } }),
    listWorkrooms: vi.fn().mockResolvedValue({
      payload: { machine_id: "m1", workrooms: [], needs_owner_count: 0 },
    }),
    getWorkroom: vi.fn().mockResolvedValue({ payload: {} }),
    subscribeEvent: vi.fn().mockReturnValue(() => {}),
  } as unknown as HydraClient;
}

function createMockVault(unlocked = true): VaultKeyManager {
  return {
    isUnlocked: vi.fn().mockReturnValue(unlocked),
    signWriteEnvelope: vi.fn().mockResolvedValue({}),
  } as unknown as VaultKeyManager;
}

const mockOnlineMachine: MachineInfo = {
  machine_id: "m1",
  name: "Mac Studio",
  os: "darwin",
  online: true,
  mode: "control",
  last_seen_at: 1700000500,
};

const mockOfflineMachine: MachineInfo = {
  machine_id: "m2",
  name: "Linux Build Box",
  os: "linux",
  online: false,
  mode: "control",
  last_seen_at: 1700000000,
};

const mockReadonlyMachine: MachineInfo = {
  machine_id: "m3",
  name: "Prod Observer",
  os: "linux",
  online: true,
  mode: "readonly",
  last_seen_at: 1700000500,
};

const mockCoworkers: CoworkerSummary[] = [
  {
    id: "staff-eng",
    scope_root: "",
    name: "Staff Engineer",
    title: "Architecture & Full-Stack Builder",
    avatar: "🛠️",
    color: "info",
    description: "Builds modular systems",
    runtime: { cli: "agy", model: "gemini-4-neon", effort: "high" },
    permissions: { cli_permission: "workspace-write" },
    skills: ["go", "typescript"],
    trust_status: "trusted",
    config_hash: "sha256:aaa",
    updated_at: 1700000000,
  },
  {
    id: "sec-auditor",
    scope_root: "/Users/cory/codes/Hydra",
    name: "Security Reviewer",
    title: "AppSec Auditor",
    avatar: "🛡️",
    color: "danger",
    runtime: { cli: "codex", effort: "high" },
    permissions: { cli_permission: "default" },
    skills: ["security"],
    trust_status: "untrusted",
    config_hash: "sha256:bbb",
    updated_at: 1700000100,
  },
];

const mockWorkrooms: WorkroomSummary[] = [
  {
    id: "wr-needs-boss",
    title: "Release Blocker Triage",
    goal: "Decide rollout strategy",
    status: "paused",
    pause_reason: "needs_owner",
    lead_coworker_id: "staff-eng",
    workspaces: [
      {
        id: "hydra",
        path: "/Users/cory/codes/Hydra",
        label: "Hydra",
        access: "rw",
        is_primary: true,
      },
    ],
    max_autonomous_turns: 20,
    soft_escalate_turns: 10,
    autonomous_turns_since_owner: 11,
    needs_owner_attention: true,
    members: [
      {
        room_id: "wr-needs-boss",
        coworker_id: "staff-eng",
        scope_root: "",
        display_name: "Staff Engineer",
        avatar: "🛠️",
        color: "info",
        workspace_access: "rw",
        session_agent_type: "agy",
        session_id: "sess-live-1",
        status: "running",
        consecutive_failures: 0,
        last_read_msg_id: 2,
        joined_at: 1700000000,
        last_active_at: 1700000500,
        sessions: [
          {
            id: 1,
            session_agent_type: "agy",
            session_id: "sess-old-0",
            handoff_summary: "Finished initial audit",
            started_at: 1699999000,
            ended_at: 1700000000,
          },
        ],
      },
    ],
    message_count: 4,
    created_at: 1700000000,
    updated_at: 1700000500,
  },
  {
    id: "wr-active",
    title: "UI Polish Sprint",
    goal: "Refine dashboard layout",
    status: "active",
    lead_coworker_id: "staff-eng",
    workspaces: [],
    max_autonomous_turns: 20,
    soft_escalate_turns: 10,
    autonomous_turns_since_owner: 2,
    needs_owner_attention: false,
    members: [],
    message_count: 2,
    created_at: 1700000000,
    updated_at: 1700000300,
  },
  {
    id: "wr-archived",
    title: "Q3 Retrospective",
    status: "archived",
    workspaces: [],
    max_autonomous_turns: 20,
    soft_escalate_turns: 10,
    autonomous_turns_since_owner: 0,
    needs_owner_attention: true, // archived rooms MUST NOT count toward Needs Boss
    members: [],
    message_count: 9,
    created_at: 1699000000,
    updated_at: 1699500000,
    archived_at: 1699500000,
  },
];

const mockMessages: WorkroomMessage[] = [
  {
    id: 1,
    room_id: "wr-needs-boss",
    sender_type: "owner",
    sender_id: "owner",
    recipients: ["staff-eng"],
    kind: "message",
    body_md: "Please triage the release blocker.",
    created_at: 1700000100,
  },
  {
    id: 2,
    room_id: "wr-needs-boss",
    sender_type: "coworker",
    sender_id: "staff-eng",
    recipients: ["owner"],
    kind: "escalation",
    body_md: "Need your sign-off before rolling out v0.9.",
    created_at: 1700000500,
  },
];

describe("CoworkersView 3-pane assembly & states", () => {
  it("renders Workrooms 3-pane layout with Needs Boss / Active / Archived grouping and Room Feed", () => {
    const html = renderToStaticMarkup(
      <CoworkersView
        client={createMockClient()}
        vault={createMockVault()}
        machines={[mockOnlineMachine]}
        selectedMachineId="m1"
        onRequestUnlock={vi.fn()}
        initialWorkrooms={mockWorkrooms}
        initialCoworkers={mockCoworkers}
        initialSelectedWorkroomId="wr-needs-boss"
        initialMessages={mockMessages}
      />
    );

    expect(html).toContain('data-testid="coworkers-view"');
    expect(html).toContain('data-testid="workrooms-left-rail"');
    expect(html).toContain('data-testid="workrooms-right-rail"');
    expect(html).toContain('data-testid="workroom-group-needs-boss"');
    expect(html).toContain('data-testid="workroom-group-active"');
    expect(html).toContain('data-testid="workroom-group-archived"');
    expect(html).toContain("Release Blocker Triage");
    expect(html).toContain("UI Polish Sprint");
    expect(html).toContain("Q3 Retrospective");
    expect(html).toContain("Need your sign-off before rolling out v0.9.");
    // Mobile responsive drawer buttons exist
    expect(html).toContain('data-testid="mobile-workrooms-drawer-btn"');
    expect(html).toContain('data-testid="mobile-right-rail-btn"');
  });

  it("renders Team Roster sub-view with coworkers and untrusted badge", () => {
    const html = renderToStaticMarkup(
      <CoworkersView
        client={createMockClient()}
        vault={createMockVault()}
        machines={[mockOnlineMachine]}
        selectedMachineId="m1"
        onRequestUnlock={vi.fn()}
        initialSubView="roster"
        initialWorkrooms={mockWorkrooms}
        initialCoworkers={mockCoworkers}
      />
    );

    expect(html).toContain("Team Roster");
    expect(html).toContain("Staff Engineer");
    expect(html).toContain("Security Reviewer");
    expect(html).toContain('data-testid="btn-recruit-coworker"');
  });

  it("renders live Member View reusing SessionChatView with session history selector, Abort, and Refresh Context", () => {
    const html = renderToStaticMarkup(
      <CoworkersView
        client={createMockClient()}
        vault={createMockVault()}
        machines={[mockOnlineMachine]}
        selectedMachineId="m1"
        onRequestUnlock={vi.fn()}
        initialWorkrooms={mockWorkrooms}
        initialCoworkers={mockCoworkers}
        initialSelectedWorkroomId="wr-needs-boss"
        initialMessages={mockMessages}
        initialPerspective="member"
        initialInspectedMemberId="staff-eng"
      />
    );

    expect(html).toContain('data-testid="coworkers-member-view"');
    expect(html).toContain('data-testid="member-session-history-select"');
    expect(html).toContain("Current live session");
    expect(html).toContain('data-testid="member-view-abort-btn"');
    expect(html).toContain('data-testid="member-view-refresh-btn"');
    // SessionChatView composer is rendered with member-specific placeholder
    expect(html).toContain("Message @staff-eng in this workroom");
  });

  it("renders empty, offline, readonly, and mobile padded states gracefully", () => {
    const noMachinesHtml = renderToStaticMarkup(
      <CoworkersView
        client={createMockClient()}
        vault={createMockVault()}
        machines={[]}
        selectedMachineId={null}
        onRequestUnlock={vi.fn()}
      />
    );
    expect(noMachinesHtml).toContain('data-testid="coworkers-no-machines"');
    expect(noMachinesHtml).toContain("No machines are enrolled yet");

    const offlineHtml = renderToStaticMarkup(
      <CoworkersView
        client={createMockClient()}
        vault={createMockVault()}
        machines={[mockOfflineMachine]}
        selectedMachineId="m2"
        onRequestUnlock={vi.fn()}
        initialWorkrooms={[]}
        initialCoworkers={[]}
        mobileBottomPad={true}
      />
    );
    expect(offlineHtml).toContain('data-testid="coworkers-offline-banner"');
    expect(offlineHtml).toContain("Linux Build Box");
    expect(offlineHtml).toContain("pb-14");

    const readonlyHtml = renderToStaticMarkup(
      <CoworkersView
        client={createMockClient()}
        vault={createMockVault()}
        machines={[mockReadonlyMachine]}
        selectedMachineId="m3"
        onRequestUnlock={vi.fn()}
        initialWorkrooms={[]}
        initialCoworkers={[]}
      />
    );
    expect(readonlyHtml).toContain('data-testid="coworkers-readonly-banner"');
    expect(readonlyHtml).toContain("Read-Only");
  });
});

describe("useCoworkerNotifications anti-noise badge filtering", () => {
  it("counts strictly non-archived workrooms with needs_owner_attention === true", () => {
    expect(countNeedsBossWorkrooms(mockWorkrooms)).toBe(1);
    const map = buildAttentionMapFromWorkrooms(mockWorkrooms);
    expect(map).toEqual({ "wr-needs-boss": true });
  });

  it("ignores routine internal coworker messages, member status, and roster updates", () => {
    expect(isCoworkerAntiNoiseIgnoredEvent(EventWorkroomMessage)).toBe(true);
    expect(isCoworkerAntiNoiseIgnoredEvent(EventWorkroomMemberStatus)).toBe(true);
    expect(isCoworkerAntiNoiseIgnoredEvent(EventCoworkerRosterUpdated)).toBe(true);
    expect(isCoworkerAntiNoiseIgnoredEvent(EventWorkroomUpdated)).toBe(false);

    const initial = { m1: { "wr-1": true } };

    const msgFrame: WireFrame = {
      type: "event",
      machine_id: "m1",
      action: EventWorkroomMessage,
      payload: {
        machine_id: "m1",
        room_id: "wr-2",
        message: {
          id: 10,
          room_id: "wr-2",
          sender_type: "coworker",
          sender_id: "staff-eng",
          recipients: ["sec-auditor"],
          kind: "message",
          body_md: "Internal coworker discussion",
          created_at: 1700000900,
        },
      },
    };
    const afterMsg = applyCoworkerWireFrameToAttentionState(initial, msgFrame);
    expect(afterMsg.changed).toBe(false);
    expect(afterMsg.nextByMachine).toEqual(initial);

    const statusFrame: WireFrame = {
      type: "event",
      machine_id: "m1",
      action: EventWorkroomMemberStatus,
      payload: {
        machine_id: "m1",
        room_id: "wr-2",
        coworker_id: "staff-eng",
        status: "running",
      },
    };
    const afterStatus = applyCoworkerWireFrameToAttentionState(initial, statusFrame);
    expect(afterStatus.changed).toBe(false);

    // workroom.updated with needs_owner_attention: true increments count
    const escalateFrame: WireFrame = {
      type: "event",
      machine_id: "m1",
      action: EventWorkroomUpdated,
      payload: {
        machine_id: "m1",
        workroom: { ...mockWorkrooms[1]!, id: "wr-2", needs_owner_attention: true },
      },
    };
    const afterEscalate = applyCoworkerWireFrameToAttentionState(initial, escalateFrame);
    expect(afterEscalate.changed).toBe(true);
    expect(afterEscalate.machineId).toBe("m1");
    expect(afterEscalate.nextCount).toBe(2);

    // workroom.updated resolving attention decrements count
    const clearFrame: WireFrame = {
      type: "event",
      machine_id: "m1",
      action: EventWorkroomUpdated,
      payload: {
        machine_id: "m1",
        workroom: { ...mockWorkrooms[1]!, id: "wr-2", needs_owner_attention: false },
      },
    };
    const afterClear = applyCoworkerWireFrameToAttentionState(
      afterEscalate.nextByMachine,
      clearFrame
    );
    expect(afterClear.changed).toBe(true);
    expect(afterClear.nextCount).toBe(1);
  });

  it("prunes removed machines and handles archived transitions cleanly", () => {
    const map = applyWorkroomUpdatedAttentionMap(
      { "wr-1": true },
      { id: "wr-1", status: "archived", needs_owner_attention: true }
    );
    expect(map).toEqual({});

    const pruned = pruneCoworkersNeedsBossByValidMachines(
      { m1: 2, m2: 1 },
      new Set(["m1"])
    );
    expect(pruned).toEqual({ m1: 2 });
  });
});

describe("CoworkersView state helpers", () => {
  it("builds member SessionSummary for live and historical sessions and applies WS updates", () => {
    const room = mockWorkrooms[0]!;
    const member = room.members[0]!;

    const liveSummary = buildMemberSessionSummary({
      machineId: "m1",
      workroom: room,
      member,
    });
    expect(liveSummary?.session_id).toBe("sess-live-1");
    expect(liveSummary?.status).toBe("running");

    const histSummary = buildMemberSessionSummary({
      machineId: "m1",
      workroom: room,
      member,
      historicalSession: member.sessions?.[0],
    });
    expect(histSummary?.session_id).toBe("sess-old-0");
    expect(histSummary?.status).toBe("idle");

    const updatedRoom = applyMemberStatusToWorkroom(room, {
      machine_id: "m1",
      room_id: room.id,
      coworker_id: "staff-eng",
      status: "idle",
      session_id: "sess-live-2",
    });
    expect(updatedRoom.members[0]?.status).toBe("idle");
    expect(updatedRoom.members[0]?.session_id).toBe("sess-live-2");

    const mergedList = mergeWorkroomInList(mockWorkrooms, updatedRoom);
    expect(mergedList).toHaveLength(mockWorkrooms.length);
    expect(mergedList[0]?.members[0]?.session_id).toBe("sess-live-2");

    const deduped = appendUniqueWorkroomMessage(mockMessages, mockMessages[0]!);
    expect(deduped).toHaveLength(2);
  });
});
