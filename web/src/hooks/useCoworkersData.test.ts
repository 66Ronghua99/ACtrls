import { describe, expect, it, vi } from "vitest";
import {
  EventCoworkerDraftJobUpdated,
  EventCoworkerRosterUpdated,
  EventWorkroomMemberStatus,
  EventWorkroomMessage,
  EventWorkroomUpdated,
  type CoworkerDraftJob,
  type CoworkerSummary,
  type WireFrame,
  type WorkroomMessage,
  type WorkroomSummary,
} from "@hydra/protocol";
import {
  dispatchCoworkersEventFrame,
  fetchCoworkersSnapshot,
  fetchOlderWorkroomMessages,
  fetchWorkroomDetail,
  mergeOlderWorkroomMessages,
  pickDefaultWorkroomId,
  type CoworkersLoadRefs,
} from "./useCoworkersData.js";

function makeRoom(overrides: Partial<WorkroomSummary> = {}): WorkroomSummary {
  return {
    id: "wr-1",
    title: "Test Room",
    status: "active",
    workspaces: [],
    max_autonomous_turns: 20,
    soft_escalate_turns: 10,
    autonomous_turns_since_owner: 0,
    needs_owner_attention: false,
    members: [
      {
        room_id: "wr-1",
        coworker_id: "staff-eng",
        scope_root: "",
        display_name: "Staff Engineer",
        workspace_access: { "ws-1": "rw" },
        session_agent_type: "agy",
        session_id: "sess-1",
        status: "idle",
        consecutive_failures: 0,
        last_read_msg_id: 0,
        joined_at: 1700000000,
        last_active_at: 1700000000,
      },
    ],
    message_count: 1,
    created_at: 1700000000,
    updated_at: 1700000100,
    ...overrides,
  };
}

function makeMessage(overrides: Partial<WorkroomMessage> = {}): WorkroomMessage {
  return {
    id: 10,
    room_id: "wr-1",
    sender_type: "coworker",
    sender_id: "staff-eng",
    recipients: ["owner"],
    kind: "message",
    body_md: "Hello",
    created_at: 1700000200,
    ...overrides,
  };
}

function makeRefs(overrides: Partial<CoworkersLoadRefs> = {}): CoworkersLoadRefs {
  return {
    unmountedRef: { current: false },
    loadAllSeqRef: { current: 0 },
    loadRoomSeqRef: { current: 0 },
    loadMoreSeqRef: { current: 0 },
    selectedWorkroomIdRef: { current: "wr-1" },
    workroomsInitializedForMachineRef: { current: null },
    ...overrides,
  };
}

describe("pickDefaultWorkroomId & mergeOlderWorkroomMessages", () => {
  it("preserves existing selection when still present and otherwise prioritizes needsBoss > active > pausedArchived", () => {
    const archived = makeRoom({ id: "wr-arch", status: "archived" });
    const active = makeRoom({ id: "wr-act", status: "active" });
    const needsBoss = makeRoom({
      id: "wr-boss",
      status: "paused",
      needs_owner_attention: true,
    });

    expect(pickDefaultWorkroomId("wr-act", [archived, active, needsBoss])).toBe("wr-act");
    expect(pickDefaultWorkroomId("wr-missing", [archived, active, needsBoss])).toBe("wr-boss");
    expect(pickDefaultWorkroomId(null, [archived, active])).toBe("wr-act");
    expect(pickDefaultWorkroomId(null, [archived])).toBe("wr-arch");
    expect(pickDefaultWorkroomId(null, [])).toBeNull();
  });

  it("deduplicates overlapping older messages and sorts ascending by id", () => {
    const prev = [makeMessage({ id: 20 }), makeMessage({ id: 30 })];
    const older = [makeMessage({ id: 10 }), makeMessage({ id: 20 }), makeMessage({ id: 5 })];
    const merged = mergeOlderWorkroomMessages(prev, older);
    expect(merged.map((m) => m.id)).toEqual([5, 10, 20, 30]);
  });
});

describe("dispatchCoworkersEventFrame", () => {
  it("ignores non-event frames and events targeting a different machine", () => {
    let coworkers: CoworkerSummary[] = [];
    const handlers = {
      getSelectedWorkroomId: () => "wr-1",
      seenMessageIdsByRoom: new Map<string, Set<number>>(),
      markWorkroomsInitialized: vi.fn(),
      setCoworkers: (next: CoworkerSummary[]) => {
        coworkers = next;
      },
      setWorkrooms: vi.fn(),
      setSelectedWorkroomDetail: vi.fn(),
      setMessages: vi.fn(),
    };

    const nonEvent: WireFrame = {
      type: "rpc_response",
      machine_id: "m1",
      action: EventCoworkerRosterUpdated,
      payload: { coworkers: [] },
    };
    expect(dispatchCoworkersEventFrame(nonEvent, "m1", handlers)).toBe(false);

    const otherMachine: WireFrame = {
      type: "event",
      machine_id: "m2",
      action: EventCoworkerRosterUpdated,
      payload: { machine_id: "m2", coworkers: [{ id: "c1" }] },
    };
    expect(dispatchCoworkersEventFrame(otherMachine, "m1", handlers)).toBe(false);
    expect(coworkers).toHaveLength(0);
    expect(handlers.markWorkroomsInitialized).not.toHaveBeenCalled();
  });

  it("reconciles workroom updates, deduplicates WS message echoes, and applies member status", () => {
    let rooms: WorkroomSummary[] = [makeRoom({ id: "wr-1", message_count: 1, updated_at: 100 })];
    let detail: WorkroomSummary | null = rooms[0]!;
    let messages: WorkroomMessage[] = [makeMessage({ id: 1, room_id: "wr-1" })];
    const seenByRoom = new Map<string, Set<number>>([["wr-1", new Set([1])]]);
    const markInitialized = vi.fn();

    const handlers = {
      getSelectedWorkroomId: () => "wr-1",
      seenMessageIdsByRoom: seenByRoom,
      markWorkroomsInitialized: markInitialized,
      setCoworkers: vi.fn(),
      setWorkrooms: (updater: (prev: WorkroomSummary[]) => WorkroomSummary[]) => {
        rooms = updater(rooms);
      },
      setSelectedWorkroomDetail: (
        updater:
          | WorkroomSummary
          | null
          | ((prev: WorkroomSummary | null) => WorkroomSummary | null)
      ) => {
        detail = typeof updater === "function" ? updater(detail) : updater;
      },
      setMessages: (updater: (prev: WorkroomMessage[]) => WorkroomMessage[]) => {
        messages = updater(messages);
      },
    };

    // 1. New message increments message_count once and appends to selected room feed
    const msgFrame: WireFrame = {
      type: "event",
      machine_id: "m1",
      action: EventWorkroomMessage,
      payload: {
        machine_id: "m1",
        room_id: "wr-1",
        message: makeMessage({ id: 501, room_id: "wr-1", created_at: 500 }),
      },
    };
    expect(dispatchCoworkersEventFrame(msgFrame, "m1", handlers)).toBe(true);
    expect(messages.map((m) => m.id)).toEqual([1, 501]);
    expect(rooms[0]?.message_count).toBe(2);
    expect(rooms[0]?.updated_at).toBe(500);

    // 2. Duplicate WS echo for message 501 must not double-increment or duplicate feed entry
    expect(dispatchCoworkersEventFrame(msgFrame, "m1", handlers)).toBe(true);
    expect(messages.map((m) => m.id)).toEqual([1, 501]);
    expect(rooms[0]?.message_count).toBe(2);

    // 3. Member status event updates both list and selected detail
    const statusFrame: WireFrame = {
      type: "event",
      machine_id: "m1",
      action: EventWorkroomMemberStatus,
      payload: {
        machine_id: "m1",
        room_id: "wr-1",
        member: {
          ...rooms[0]!.members[0]!,
          status: "running",
          session_id: "sess-2",
        },
      },
    };
    expect(dispatchCoworkersEventFrame(statusFrame, "m1", handlers)).toBe(true);
    expect(rooms[0]?.members[0]?.status).toBe("running");
    expect(detail?.members[0]?.session_id).toBe("sess-2");

    // 4. WorkroomUpdated marks initialized and updates selected detail
    const updatedFrame: WireFrame = {
      type: "event",
      machine_id: "m1",
      action: EventWorkroomUpdated,
      payload: {
        machine_id: "m1",
        workroom: makeRoom({ id: "wr-1", title: "Renamed Room" }),
      },
    };
    expect(dispatchCoworkersEventFrame(updatedFrame, "m1", handlers)).toBe(true);
    expect(markInitialized).toHaveBeenCalledWith("m1");
    expect(detail?.title).toBe("Renamed Room");
  });
});

describe("sequence-guarded async loaders", () => {
  it("drops stale fetchCoworkersSnapshot responses when superseded by a newer load", async () => {
    let resolveFirst!: (v: unknown) => void;
    let resolveSecond!: (v: unknown) => void;
    let call = 0;

    const client = {
      listWorkrooms: vi.fn(() => {
        call += 1;
        return new Promise((resolve) => {
          if (call === 1) resolveFirst = resolve;
          else resolveSecond = resolve;
        });
      }),
      listCoworkers: vi.fn().mockResolvedValue({ payload: { coworkers: [], templates: [] } }),
    };

    const refs = makeRefs();
    let rooms: WorkroomSummary[] = [];
    let loading = false;

    const firstPromise = fetchCoworkersSnapshot({
      client: client as never,
      activeMachineId: "m1",
      isOnline: true,
      refs,
      setLoading: (v) => {
        loading = v;
      },
      setError: vi.fn(),
      setWorkrooms: (next) => {
        rooms = next;
      },
      setSelectedWorkroomId: vi.fn(),
      setCoworkers: vi.fn(),
      setTemplates: vi.fn(),
    });

    const secondPromise = fetchCoworkersSnapshot({
      client: client as never,
      activeMachineId: "m1",
      isOnline: true,
      refs,
      setLoading: (v) => {
        loading = v;
      },
      setError: vi.fn(),
      setWorkrooms: (next) => {
        rooms = next;
      },
      setSelectedWorkroomId: vi.fn(),
      setCoworkers: vi.fn(),
      setTemplates: vi.fn(),
    });

    // Second finishes first with fresh data
    resolveSecond({ payload: { workrooms: [makeRoom({ id: "wr-fresh" })] } });
    await secondPromise;
    expect(rooms.map((r) => r.id)).toEqual(["wr-fresh"]);
    expect(loading).toBe(false);

    // First resolves late with stale data — must be ignored
    resolveFirst({ payload: { workrooms: [makeRoom({ id: "wr-stale" })] } });
    await firstPromise;
    expect(rooms.map((r) => r.id)).toEqual(["wr-fresh"]);
    expect(refs.workroomsInitializedForMachineRef.current).toBe("m1");
  });

  it("drops fetchWorkroomDetail response if selected room changed mid-flight", async () => {
    let resolveRoom!: (v: unknown) => void;
    const client = {
      getWorkroom: vi.fn(
        () =>
          new Promise((resolve) => {
            resolveRoom = resolve;
          })
      ),
    };

    const refs = makeRefs({ selectedWorkroomIdRef: { current: "wr-1" } });
    const setSelectedWorkroomDetail = vi.fn();
    const setMessages = vi.fn();
    const recordSeenMessages = vi.fn();

    const p = fetchWorkroomDetail({
      client: client as never,
      activeMachineId: "m1",
      isOnline: true,
      roomId: "wr-1",
      refs,
      recordSeenMessages,
      setLoadingRoom: vi.fn(),
      setLoadingMoreMessages: vi.fn(),
      setRoomActionErr: vi.fn(),
      setSelectedWorkroomDetail,
      setMessages,
      setHasMoreMessages: vi.fn(),
      setWorkrooms: vi.fn(),
    });

    // User switches to wr-2 before wr-1 response arrives
    refs.selectedWorkroomIdRef.current = "wr-2";
    resolveRoom({
      payload: {
        workroom: makeRoom({ id: "wr-1" }),
        messages: [makeMessage({ id: 99, room_id: "wr-1" })],
        has_more: false,
      },
    });
    await p;

    expect(setSelectedWorkroomDetail).not.toHaveBeenCalled();
    expect(setMessages).not.toHaveBeenCalled();
    expect(recordSeenMessages).not.toHaveBeenCalled();
  });

  it("drops stale fetchOlderWorkroomMessages response when loadMoreSeqRef is bumped", async () => {
    let resolveOlder!: (v: unknown) => void;
    const client = {
      getWorkroom: vi.fn(
        () =>
          new Promise((resolve) => {
            resolveOlder = resolve;
          })
      ),
    };

    const refs = makeRefs({ selectedWorkroomIdRef: { current: "wr-1" } });
    const setMessages = vi.fn();
    const setHasMoreMessages = vi.fn();

    const p = fetchOlderWorkroomMessages({
      client: client as never,
      activeMachineId: "m1",
      roomId: "wr-1",
      loadingMoreMessages: false,
      messages: [makeMessage({ id: 20, room_id: "wr-1" })],
      refs,
      recordSeenMessages: vi.fn(),
      setLoadingMoreMessages: vi.fn(),
      setMessages,
      setHasMoreMessages,
    });

    // Simulate room reload bumping loadMoreSeqRef
    refs.loadMoreSeqRef.current += 1;
    resolveOlder({
      payload: {
        workroom: makeRoom({ id: "wr-1" }),
        messages: [makeMessage({ id: 5, room_id: "wr-1" })],
        has_more: true,
      },
    });
    await p;

    expect(setMessages).not.toHaveBeenCalled();
    expect(setHasMoreMessages).not.toHaveBeenCalled();
  });

  it("retains failed and concurrent running draft jobs across events and removes completed jobs", () => {
    let jobs: CoworkerDraftJob[] = [];
    const onDraftJobCompleted = vi.fn();
    const handlers = {
      getSelectedWorkroomId: () => null,
      seenMessageIdsByRoom: new Map<string, Set<number>>(),
      markWorkroomsInitialized: vi.fn(),
      setCoworkers: vi.fn(),
      setDraftJobs: (updater: (prev: CoworkerDraftJob[]) => CoworkerDraftJob[]) => {
        jobs = updater(jobs);
      },
      onDraftJobCompleted,
      setWorkrooms: vi.fn(),
      setSelectedWorkroomDetail: vi.fn(),
      setMessages: vi.fn(),
    };

    const prof: CoworkerDraftJob = {
      job_id: "draft-prof",
      machine_id: "m1",
      status: "running",
      prompt: "Create Professor",
      cli: "agy",
      started_at: 100,
      updated_at: 100,
    };
    const danny: CoworkerDraftJob = {
      job_id: "draft-danny",
      machine_id: "m1",
      status: "running",
      prompt: "Create Danny",
      cli: "agy",
      started_at: 200,
      updated_at: 200,
    };

    dispatchCoworkersEventFrame(
      { type: "event", action: EventCoworkerDraftJobUpdated, machine_id: "m1", payload: { machine_id: "m1", job: prof } },
      "m1",
      handlers
    );
    dispatchCoworkersEventFrame(
      { type: "event", action: EventCoworkerDraftJobUpdated, machine_id: "m1", payload: { machine_id: "m1", job: danny } },
      "m1",
      handlers
    );
    expect(jobs.map((j) => j.job_id)).toEqual(["draft-danny", "draft-prof"]);

    // Professor fails -> must stay in draftJobs alongside running Danny
    dispatchCoworkersEventFrame(
      {
        type: "event",
        action: EventCoworkerDraftJobUpdated,
        machine_id: "m1",
        payload: { machine_id: "m1", job: { ...prof, status: "failed", error: "boom", updated_at: 210 } },
      },
      "m1",
      handlers
    );
    expect(jobs).toHaveLength(2);
    expect(jobs.find((j) => j.job_id === "draft-prof")?.status).toBe("failed");

    // Danny completes -> removed from draftJobs and triggers onDraftJobCompleted
    const createdDanny: CoworkerSummary = {
      id: "danny",
      scope_root: "",
      name: "Danny",
      title: "Writer",
      runtime: { cli: "agy" },
      permissions: { cli_permission: "workspace-write" },
      trust_status: "trusted",
      config_hash: "hash-danny",
      updated_at: 220,
    };
    dispatchCoworkersEventFrame(
      {
        type: "event",
        action: EventCoworkerDraftJobUpdated,
        machine_id: "m1",
        payload: { machine_id: "m1", job: { ...danny, status: "completed", coworker: createdDanny, updated_at: 220 } },
      },
      "m1",
      handlers
    );
    expect(jobs.map((j) => j.job_id)).toEqual(["draft-prof"]);
    expect(onDraftJobCompleted).toHaveBeenCalledWith(createdDanny);
  });
});
