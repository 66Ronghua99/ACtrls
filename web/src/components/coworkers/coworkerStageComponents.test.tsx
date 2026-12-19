import React from "react";
import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import type {
  HydraClient,
  MachineInfo,
  VaultKeyManager,
  WorkroomMember,
  WorkroomSummary,
} from "@hydra/protocol";
import { groupWorkroomsByAttention } from "./coworkerUtils.js";
import { WorkroomsListRail } from "./WorkroomsListRail.js";
import { WorkroomStageHeader } from "./WorkroomStageHeader.js";
import { WorkroomMemberView } from "./WorkroomMemberView.js";

function createMockClient(): HydraClient {
  return {
    rpc: vi.fn().mockResolvedValue({ payload: {} }),
    subscribeEvent: vi.fn().mockReturnValue(() => {}),
  } as unknown as HydraClient;
}

function createMockVault(): VaultKeyManager {
  return {
    isUnlocked: vi.fn().mockReturnValue(true),
    signWriteEnvelope: vi.fn().mockResolvedValue({}),
  } as unknown as VaultKeyManager;
}

const mockMachine: MachineInfo = {
  machine_id: "m1",
  name: "Mac Studio",
  os: "darwin",
  online: true,
  mode: "control",
  last_seen_at: 1700000500,
};

function makeMember(overrides: Partial<WorkroomMember> = {}): WorkroomMember {
  return {
    room_id: "wr-1",
    coworker_id: "staff-eng",
    scope_root: "",
    display_name: "Staff Engineer",
    avatar: "🛠️",
    color: "info",
    workspace_access: { "ws-1": "rw" },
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
        handoff_summary: "Completed API migration",
        started_at: 1699999000,
        ended_at: 1700000000,
      },
      {
        id: 2,
        session_agent_type: "agy",
        session_id: "sess-live-1",
        started_at: 1700000000,
        ended_at: 0,
      },
    ],
    ...overrides,
  };
}

function makeRoom(overrides: Partial<WorkroomSummary> = {}): WorkroomSummary {
  return {
    id: "wr-1",
    title: "Release Triage",
    goal: "Ship v1.2 cleanly",
    status: "active",
    lead_coworker_id: "staff-eng",
    workspaces: [
      {
        id: "hydra",
        path: "/repo/hydra",
        label: "Hydra",
        access: "rw",
        is_primary: true,
      },
    ],
    max_autonomous_turns: 20,
    soft_escalate_turns: 10,
    autonomous_turns_since_owner: 3,
    needs_owner_attention: false,
    members: [makeMember()],
    message_count: 5,
    created_at: 1700000000,
    updated_at: 1700000500,
    ...overrides,
  };
}

describe("WorkroomsListRail", () => {
  it("renders empty state and disables creation buttons when writesDisabled is true", () => {
    const html = renderToStaticMarkup(
      <WorkroomsListRail
        workrooms={[]}
        groupedWorkrooms={groupWorkroomsByAttention([])}
        selectedWorkroomId={null}
        writesDisabled={true}
        onSelectWorkroom={vi.fn()}
        onNewWorkroom={vi.fn()}
      />
    );

    expect(html).toContain("No workrooms yet");
    expect(html).toContain("Workrooms (0)");
    const disabledButtons = html.match(/<button\b[^>]*disabled=""[^>]*>/g) ?? [];
    expect(disabledButtons.length).toBe(2);
  });

  it("renders grouped workrooms, lead badge, and member overflow indicator", () => {
    const sixMembers = Array.from({ length: 6 }, (_, i) =>
      makeMember({ coworker_id: `dev-${i + 1}`, display_name: `Dev ${i + 1}` })
    );
    const rooms = [
      makeRoom({
        id: "wr-boss",
        title: "Blocker",
        status: "paused",
        needs_owner_attention: true,
        lead_coworker_id: "dev-1",
        members: sixMembers,
      }),
      makeRoom({ id: "wr-act", title: "Feature Work", status: "active" }),
      makeRoom({ id: "wr-arch", title: "Old Sprint", status: "archived" }),
    ];

    const html = renderToStaticMarkup(
      <WorkroomsListRail
        workrooms={rooms}
        groupedWorkrooms={groupWorkroomsByAttention(rooms)}
        selectedWorkroomId="wr-boss"
        writesDisabled={false}
        onSelectWorkroom={vi.fn()}
        onNewWorkroom={vi.fn()}
      />
    );

    expect(html).toContain('data-testid="workroom-group-needs-boss"');
    expect(html).toContain('data-testid="workroom-group-active"');
    expect(html).toContain('data-testid="workroom-group-archived"');
    expect(html).toContain('data-testid="workroom-item-wr-boss"');
    expect(html).toContain("Lead: Dev 1");
    expect(html).toContain("+1");
  });
});

describe("WorkroomStageHeader", () => {
  it("renders perspective tabs, lifecycle controls, error banner, and inline settings form", () => {
    const room = makeRoom({ status: "active" });
    const html = renderToStaticMarkup(
      <WorkroomStageHeader
        client={createMockClient()}
        vault={createMockVault()}
        machineId="m1"
        workroom={room}
        perspective="feed"
        inspectedMember={room.members[0]!}
        writesDisabled={false}
        roomActionBusy={null}
        roomActionErr="Failed to pause room"
        onSelectFeed={vi.fn()}
        onSelectMemberView={vi.fn()}
        onOpenMobileRightRail={vi.fn()}
        onRunLifecycleAction={vi.fn().mockResolvedValue(true)}
        onWorkroomUpdated={vi.fn()}
        onRoomActionErr={vi.fn()}
        onRequestUnlock={vi.fn()}
        initialSettingsOpen={true}
      />
    );

    expect(html).toContain('data-testid="perspective-tab-feed"');
    expect(html).toContain('data-testid="perspective-tab-member"');
    expect(html).toContain('title="Pause autonomous turns"');
    expect(html).toContain('title="Archive workroom"');
    expect(html).toContain("Failed to pause room");
    expect(html).toContain("Workroom Settings");
    expect(html).toContain('value="Release Triage"');
    expect(html).toContain('value="Ship v1.2 cleanly"');
    expect(html).toContain("Save Settings");
  });

  it("hides Archive for archived rooms and disables Save Settings when writesDisabled", () => {
    const room = makeRoom({ status: "archived", members: [] });
    const html = renderToStaticMarkup(
      <WorkroomStageHeader
        client={createMockClient()}
        vault={createMockVault()}
        machineId="m1"
        workroom={room}
        perspective="feed"
        inspectedMember={null}
        writesDisabled={true}
        roomActionBusy={null}
        roomActionErr=""
        onSelectFeed={vi.fn()}
        onSelectMemberView={vi.fn()}
        onOpenMobileRightRail={vi.fn()}
        onRunLifecycleAction={vi.fn().mockResolvedValue(true)}
        onWorkroomUpdated={vi.fn()}
        onRoomActionErr={vi.fn()}
        onRequestUnlock={vi.fn()}
        initialSettingsOpen={true}
      />
    );

    expect(html).not.toContain('title="Archive workroom"');
    expect(html).not.toContain('title="Pause autonomous turns"');
    expect(html).toContain('data-testid="header-unarchive-btn"');
    expect(html).toContain('title="Unarchive workroom"');
    expect(html).toMatch(/<button\b[^>]*data-testid="header-unarchive-btn"[^>]*disabled=""/);
    expect(html).toMatch(/<button\b[^>]*data-testid="perspective-tab-member"[^>]*disabled=""/);
    expect(html).toMatch(/<button\b[^>]*type="submit"[^>]*disabled=""/);
  });

  it("enables header-unarchive-btn for archived rooms when writes are allowed", () => {
    const room = makeRoom({ status: "archived" });
    const html = renderToStaticMarkup(
      <WorkroomStageHeader
        client={createMockClient()}
        vault={createMockVault()}
        machineId="m1"
        workroom={room}
        perspective="feed"
        inspectedMember={null}
        writesDisabled={false}
        roomActionBusy={null}
        roomActionErr=""
        onSelectFeed={vi.fn()}
        onSelectMemberView={vi.fn()}
        onOpenMobileRightRail={vi.fn()}
        onRunLifecycleAction={vi.fn().mockResolvedValue(true)}
        onWorkroomUpdated={vi.fn()}
        onRoomActionErr={vi.fn()}
        onRequestUnlock={vi.fn()}
      />
    );

    expect(html).toContain('data-testid="header-unarchive-btn"');
    expect(html).not.toMatch(/<button\b[^>]*data-testid="header-unarchive-btn"[^>]*disabled=""/);
  });

  it("hides only the stage header bar on mobile when hideBarOnMobile is true while keeping roomActionErr visible", () => {
    const room = makeRoom({ status: "active" });
    const html = renderToStaticMarkup(
      <WorkroomStageHeader
        client={createMockClient()}
        vault={createMockVault()}
        machineId="m1"
        workroom={room}
        perspective="member"
        inspectedMember={room.members[0]!}
        writesDisabled={false}
        roomActionBusy={null}
        roomActionErr="Abort failed: daemon offline"
        hideBarOnMobile={true}
        onSelectFeed={vi.fn()}
        onSelectMemberView={vi.fn()}
        onOpenMobileRightRail={vi.fn()}
        onRunLifecycleAction={vi.fn().mockResolvedValue(true)}
        onWorkroomUpdated={vi.fn()}
        onRoomActionErr={vi.fn()}
        onRequestUnlock={vi.fn()}
      />
    );

    expect(html).toMatch(/<div[^>]*data-testid="workroom-stage-header"[^>]*hidden lg:flex/);
    expect(html).toContain('role="alert"');
    expect(html).toContain("Abort failed: daemon offline");
  });
});

describe("WorkroomMemberView", () => {
  it("renders archived pre-refresh handoff banner and read-only composer placeholder when viewing history", () => {
    const room = makeRoom();
    const html = renderToStaticMarkup(
      <WorkroomMemberView
        client={createMockClient()}
        vault={createMockVault()}
        activeMachine={mockMachine}
        activeMachineId="m1"
        isOnline={true}
        isReadOnly={false}
        writesDisabled={false}
        workroom={room}
        inspectedMember={room.members[0]!}
        roomActionBusy={null}
        syncGeneration={0}
        onBackToFeed={vi.fn()}
        onSelectMemberId={vi.fn()}
        onRunLifecycleAction={vi.fn().mockResolvedValue(true)}
        onMessagePosted={vi.fn()}
        onReloadWorkroom={vi.fn()}
        onRoomActionErr={vi.fn()}
        onOpenFileLink={vi.fn()}
        onBrowseWorkspaceMount={vi.fn()}
        onOpenWorkspaceMountDiff={vi.fn()}
        onRequestUnlock={vi.fn()}
        initialHistorySessionId="sess-old-0"
      />
    );

    expect(html).toContain('data-testid="coworkers-member-view"');
    expect(html).toContain("Viewing archived pre-refresh session");
    expect(html).toContain("Handoff: Completed API migration");
    expect(html).toContain("Viewing archived pre-refresh session (read-only)");
  });

  it("renders wake-member form when member has no active session and disables it when archived", () => {
    const member = makeMember({ session_id: "", status: "idle", sessions: [] });
    const room = makeRoom({ status: "archived", members: [member] });
    const html = renderToStaticMarkup(
      <WorkroomMemberView
        client={createMockClient()}
        vault={createMockVault()}
        activeMachine={mockMachine}
        activeMachineId="m1"
        isOnline={true}
        isReadOnly={false}
        writesDisabled={false}
        workroom={room}
        inspectedMember={member}
        roomActionBusy={null}
        syncGeneration={0}
        onBackToFeed={vi.fn()}
        onSelectMemberId={vi.fn()}
        onRunLifecycleAction={vi.fn().mockResolvedValue(true)}
        onMessagePosted={vi.fn()}
        onReloadWorkroom={vi.fn()}
        onRoomActionErr={vi.fn()}
        onOpenFileLink={vi.fn()}
        onBrowseWorkspaceMount={vi.fn()}
        onOpenWorkspaceMountDiff={vi.fn()}
        onRequestUnlock={vi.fn()}
      />
    );

    expect(html).toContain("@staff-eng has not started a session yet");
    expect(html).not.toContain('data-testid="member-view-refresh-btn"');
    expect(html).toMatch(/<input\b[^>]*disabled=""[^>]*placeholder="Send instructions to @staff-eng…"/);
  });

  it("renders Enter-to-send composer placeholder on active member session view", () => {
    const room = makeRoom();
    const html = renderToStaticMarkup(
      <WorkroomMemberView
        client={createMockClient()}
        vault={createMockVault()}
        activeMachine={mockMachine}
        activeMachineId="m1"
        isOnline={true}
        isReadOnly={false}
        writesDisabled={false}
        workroom={room}
        inspectedMember={room.members[0]!}
        roomActionBusy={null}
        syncGeneration={0}
        onBackToFeed={vi.fn()}
        onSelectMemberId={vi.fn()}
        onRunLifecycleAction={vi.fn().mockResolvedValue(true)}
        onMessagePosted={vi.fn()}
        onReloadWorkroom={vi.fn()}
        onRoomActionErr={vi.fn()}
        onOpenFileLink={vi.fn()}
        onBrowseWorkspaceMount={vi.fn()}
        onOpenWorkspaceMountDiff={vi.fn()}
        onRequestUnlock={vi.fn()}
      />
    );

    expect(html).toContain(
      "Message @staff-eng in this workroom… (Enter to send · Shift+Enter for newline)"
    );
    expect(html).not.toContain("⌘↵ / Ctrl↵");
  });
});
