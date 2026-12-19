import { describe, expect, it } from "vitest";
import {
  ActionCancelQueuedPrompt,
  ActionInsertQueuedPrompt,
  type QueuedPromptActionResponse,
  type QueuedPromptView,
  type SendPromptResponse,
  type SessionLiveState,
  type SessionQueueUpdatedEvent,
  type SessionSummary,
} from "@hydra/protocol";
import {
  EMPTY_PROMPT_QUEUE_STATE,
  applyQueueActionResponse,
  applyQueueFromLiveState,
  applyQueueUpdatedEvent,
  applySendPromptQueueResponse,
  beginLiveStateQueueSync,
  beginMutationQueueSync,
  commitLiveStateQueueSync,
  commitMutationQueueSync,
  createPromptQueueSyncCursor,
  executeSignedQueuedPromptAction,
  formatQueuePauseReason,
  getComposerQueuePresentation,
  matchesQueueEventSession,
  patchSessionsQueueCount,
  recordQueueEventSync,
  resetPromptQueueSync,
  type PromptQueueState,
} from "./promptQueue.js";

function makeQueuedItem(overrides: Partial<QueuedPromptView> = {}): QueuedPromptView {
  return {
    queue_id: "q-1",
    text: "Run unit tests and check coverage",
    preview: "Run unit tests and check coverage",
    created_at: 1796220400,
    state: "queued",
    ...overrides,
  };
}

function makeSession(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    machine_id: "m-1",
    agent_type: "codex",
    project_id: "p-1",
    project_name: "ACtrls",
    project_path: "/tmp/ACtrls",
    is_git_repo: true,
    session_id: "sess-1",
    title: "Queue test",
    status: "running",
    control_mode: "native",
    last_content_seq: 5,
    last_read_seq: 5,
    has_unread: false,
    watched: false,
    ...overrides,
  };
}

describe("promptQueue state reconciliation helpers", () => {
  it("hydrates queue state from get_session_live_state including pause reason", () => {
    const q1 = makeQueuedItem({ queue_id: "q-1", state: "paused" });
    const q2 = makeQueuedItem({ queue_id: "q-2", text: "Then build web", preview: "Then build web", state: "paused" });
    const live: Pick<SessionLiveState, "queued_prompts" | "queue_paused" | "queue_pause_reason"> = {
      queued_prompts: [q1, q2],
      queue_paused: true,
      queue_pause_reason: "turn_error",
    };

    expect(applyQueueFromLiveState(live)).toEqual({
      items: [q1, q2],
      paused: true,
      pauseReason: "turn_error",
    });

    // Empty live state normalizes to non-paused even if stale pause fields were present.
    expect(
      applyQueueFromLiveState({
        queued_prompts: [],
        queue_paused: true,
        queue_pause_reason: "turn_aborted",
      })
    ).toEqual(EMPTY_PROMPT_QUEUE_STATE);

    expect(applyQueueFromLiveState({})).toEqual(EMPTY_PROMPT_QUEUE_STATE);
  });

  it("applies real-time session.queue_updated events across pause, unpause, and drain", () => {
    const q1 = makeQueuedItem({ queue_id: "q-1", state: "queued" });
    const activeEvent: SessionQueueUpdatedEvent = {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      queued_prompts: [q1],
      queue_paused: false,
    };
    expect(applyQueueUpdatedEvent(activeEvent)).toEqual({
      items: [q1],
      paused: false,
      pauseReason: "",
    });

    const pausedEvent: SessionQueueUpdatedEvent = {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      queued_prompts: [{ ...q1, state: "paused" }],
      queue_paused: true,
      pause_reason: "turn_aborted",
    };
    expect(applyQueueUpdatedEvent(pausedEvent)).toEqual({
      items: [{ ...q1, state: "paused" }],
      paused: true,
      pauseReason: "turn_aborted",
    });

    // Unpause when omitted queue_paused (Go omitempty false)
    const unpausedEvent: SessionQueueUpdatedEvent = {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      queued_prompts: [{ ...q1, state: "dispatching" }],
    };
    expect(applyQueueUpdatedEvent(unpausedEvent)).toEqual({
      items: [{ ...q1, state: "dispatching" }],
      paused: false,
      pauseReason: "",
    });

    const drainedEvent: SessionQueueUpdatedEvent = {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      queued_prompts: [],
    };
    expect(applyQueueUpdatedEvent(drainedEvent)).toEqual(EMPTY_PROMPT_QUEUE_STATE);
  });

  it("applies insert and cancel action responses", () => {
    const q2 = makeQueuedItem({ queue_id: "q-2", text: "Second item", preview: "Second item" });
    const cancelResp: QueuedPromptActionResponse = {
      ok: true,
      queued_prompts: [q2],
      queue_paused: false,
    };
    expect(applyQueueActionResponse(cancelResp)).toEqual({
      items: [q2],
      paused: false,
      pauseReason: "",
    });

    const insertResp: QueuedPromptActionResponse = {
      ok: true,
      queued_prompts: [{ ...q2, state: "dispatching" }],
      queue_paused: false,
    };
    expect(applyQueueActionResponse(insertResp)).toEqual({
      items: [{ ...q2, state: "dispatching" }],
      paused: false,
      pauseReason: "",
    });
  });

  it("reconciles send_prompt responses with full queue snapshots, single-item fallbacks, deduplication, and immediate sends", () => {
    const q1 = makeQueuedItem({ queue_id: "q-1" });
    const q2 = makeQueuedItem({ queue_id: "q-2", text: "Follow up 2", preview: "Follow up 2" });

    // Immediate send without queue snapshot preserves existing state.
    const immediateResp: SendPromptResponse = { ok: true };
    const existing = { items: [q1], paused: false, pauseReason: "" };
    expect(applySendPromptQueueResponse(existing, immediateResp)).toBe(existing);

    // Authoritative queued_prompts array replaces state cleanly.
    const queuedFullResp: SendPromptResponse = {
      ok: true,
      queued: true,
      queued_prompt: q2,
      queued_prompts: [q1, q2],
      queue_paused: false,
    };
    expect(applySendPromptQueueResponse(existing, queuedFullResp)).toEqual({
      items: [q1, q2],
      paused: false,
      pauseReason: "",
    });

    // Fallback when only queued_prompt is present appends in FIFO order.
    const queuedSingleResp: SendPromptResponse = {
      ok: true,
      queued: true,
      queued_prompt: q2,
    };
    const afterAppend = applySendPromptQueueResponse(existing, queuedSingleResp);
    expect(afterAppend.items).toEqual([q1, q2]);

    // Deduplicates if WS session.queue_updated already inserted the same queue_id.
    const updatedQ2 = { ...q2, state: "paused" as const };
    const afterDedup = applySendPromptQueueResponse(afterAppend, {
      ok: true,
      queued: true,
      queued_prompt: updatedQ2,
      queue_paused: true,
      pause_reason: "pending_interaction",
    });
    expect(afterDedup).toEqual({
      items: [q1, updatedQ2],
      paused: true,
      pauseReason: "pending_interaction",
    });
  });

  it("patches queued_prompt_count in sessionsByMachine without unnecessary mutations", () => {
    const s1 = makeSession({ session_id: "sess-1", queued_prompt_count: 0 });
    const s2 = makeSession({ session_id: "sess-2", queued_prompt_count: 1 });
    const initial = { "m-1": [s1, s2] };

    const updated = patchSessionsQueueCount(initial, "m-1", {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      queued_prompts: [makeQueuedItem({ queue_id: "q-1" }), makeQueuedItem({ queue_id: "q-2" })],
    });
    expect(updated).not.toBe(initial);
    expect(updated["m-1"][0].queued_prompt_count).toBe(2);
    expect(updated["m-1"][1]).toBe(s2);

    // No-op when count is already identical preserves reference equality.
    const sameCount = patchSessionsQueueCount(updated, "m-1", {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      queued_prompts: [makeQueuedItem({ queue_id: "q-1" }), makeQueuedItem({ queue_id: "q-2" })],
    });
    expect(sameCount).toBe(updated);

    // Uses frameMachineId fallback when payload omits machine_id.
    const drained = patchSessionsQueueCount(updated, "m-1", {
      agent_type: "codex",
      session_id: "sess-1",
      queued_prompts: [],
    });
    expect(drained["m-1"][0].queued_prompt_count).toBe(0);

    // Unknown machine/session leaves state unchanged.
    expect(
      patchSessionsQueueCount(initial, "m-unknown", {
        agent_type: "codex",
        session_id: "sess-1",
        queued_prompts: [makeQueuedItem()],
      })
    ).toBe(initial);
  });

  it("formats known and custom queue pause reasons", () => {
    expect(formatQueuePauseReason("turn_error")).toBe("Previous turn failed");
    expect(formatQueuePauseReason("turn_aborted")).toBe("Previous turn stopped");
    expect(formatQueuePauseReason("pending_interaction")).toBe("Waiting for confirmation");
    expect(formatQueuePauseReason("Custom reason")).toBe("Custom reason");
    expect(formatQueuePauseReason("   ")).toBe("");
    expect(formatQueuePauseReason(undefined)).toBe("");
  });

  it("computes composer queue presentation for busy native, paused, waiting_input, local_tmux, and idle states", () => {
    const busyNative = getComposerQueuePresentation({
      isActiveTurn: true,
      hasPendingInteractions: false,
      controlMode: "native",
      supportsFileContext: true,
    });
    expect(busyNative).toEqual({
      willQueue: true,
      placeholder:
        "Queue a follow-up message... (Enter to queue · Shift+Enter for newline)",
      submitLabel: "Queue",
      submitTitle: "Queue message (auto-sends after current turn)",
    });

    const busyPaused = getComposerQueuePresentation({
      isActiveTurn: true,
      hasPendingInteractions: false,
      controlMode: "native",
      queuePaused: true,
    });
    expect(busyPaused.willQueue).toBe(true);
    expect(busyPaused.placeholder).toContain("queue paused");
    expect(busyPaused.placeholder).toContain("Enter to queue · Shift+Enter for newline");
    expect(busyPaused.submitTitle).toContain("paused queue");

    // Pending interactions keep Send/blocked behavior, never queue mode.
    const waitingInput = getComposerQueuePresentation({
      isActiveTurn: true,
      hasPendingInteractions: true,
      controlMode: "native",
    });
    expect(waitingInput.willQueue).toBe(false);
    expect(waitingInput.submitLabel).toBe("Send");

    // local_tmux never switches to queue presentation.
    const localTmux = getComposerQueuePresentation({
      isActiveTurn: true,
      hasPendingInteractions: false,
      controlMode: "local_tmux",
    });
    expect(localTmux.willQueue).toBe(false);
    expect(localTmux.submitLabel).toBe("Send");

    // Idle native keeps normal Send presentation.
    const idleNative = getComposerQueuePresentation({
      isActiveTurn: false,
      hasPendingInteractions: false,
      controlMode: "native",
      supportsSlashCommands: true,
      allowDollarSkill: false,
      supportsFileContext: true,
    });
    expect(idleNative.willQueue).toBe(false);
    expect(idleNative.submitLabel).toBe("Send");
    expect(idleNative.submitTitle).toBe("Send (Enter)");
    expect(idleNative.placeholder).toContain("Send instruction...");
    expect(idleNative.placeholder).toContain("Enter to send · Shift+Enter for newline");

    const idleDollar = getComposerQueuePresentation({
      isActiveTurn: false,
      hasPendingInteractions: false,
      controlMode: "native",
      supportsSlashCommands: true,
      allowDollarSkill: true,
      supportsFileContext: true,
    });
    expect(idleDollar.placeholder).toContain("Enter to send · Shift+Enter for newline");
    expect(idleDollar.placeholder).toContain("$ skills");

    const idlePlain = getComposerQueuePresentation({
      isActiveTurn: false,
      hasPendingInteractions: false,
      controlMode: "native",
      supportsSlashCommands: false,
      supportsFileContext: false,
    });
    expect(idlePlain.placeholder).toContain("Enter to send · Shift+Enter for newline");
  });

  it("filters session.queue_updated events by machine, agent, and session with frameMachineId fallback", () => {
    const target = { machine_id: "m-1", agent_type: "codex", session_id: "sess-1" };
    expect(
      matchesQueueEventSession(
        "m-1",
        { machine_id: "m-1", agent_type: "codex", session_id: "sess-1", queued_prompts: [] },
        target
      )
    ).toBe(true);
    expect(
      matchesQueueEventSession(
        "m-1",
        { agent_type: "codex", session_id: "sess-1", queued_prompts: [] },
        target
      )
    ).toBe(true);
    expect(
      matchesQueueEventSession(
        "m-2",
        { agent_type: "codex", session_id: "sess-1", queued_prompts: [] },
        target
      )
    ).toBe(false);
    expect(
      matchesQueueEventSession(
        "m-1",
        { machine_id: "m-1", agent_type: "agy", session_id: "sess-1", queued_prompts: [] },
        target
      )
    ).toBe(false);
    expect(matchesQueueEventSession("m-1", undefined, target)).toBe(false);
  });

  it("signs insert_queued_prompt and cancel_queued_prompt write envelopes and dispatches RPC", async () => {
    const signedCalls: Array<{ machineId: string; action: string; payload: unknown }> = [];
    const rpcCalls: Array<{ machineId: string; action: string; payload: unknown }> = [];
    const fakeVault = {
      signWriteEnvelope: async <P,>(machineId: string, action: string, payload: P) => {
        signedCalls.push({ machineId, action, payload });
        return {
          req_id: "req-1",
          machine_id: machineId,
          action,
          issued_at: 1796220400,
          nonce: "n-1",
          payload,
          owner_sig: "sig-test",
        };
      },
    };
    const fakeClient = {
      rpc: async <T,>(machineId: string, action: string, payload: unknown) => {
        rpcCalls.push({ machineId, action, payload });
        return {
          type: "rpc_response" as const,
          payload: { ok: true, queued_prompts: [] } as T,
        };
      },
    };

    const insertResp = await executeSignedQueuedPromptAction({
      client: fakeClient,
      vault: fakeVault,
      machineId: "m-1",
      agent: "agy",
      sessionId: "sess-1",
      queueId: "q-insert",
      action: ActionInsertQueuedPrompt,
    });
    expect(insertResp.payload?.ok).toBe(true);

    const cancelResp = await executeSignedQueuedPromptAction({
      client: fakeClient,
      vault: fakeVault,
      machineId: "m-1",
      agent: "codex",
      sessionId: "sess-2",
      queueId: "q-cancel",
      action: ActionCancelQueuedPrompt,
    });
    expect(cancelResp.payload?.ok).toBe(true);

    expect(signedCalls).toEqual([
      {
        machineId: "m-1",
        action: "insert_queued_prompt",
        payload: { agent: "agy", session_id: "sess-1", queue_id: "q-insert" },
      },
      {
        machineId: "m-1",
        action: "cancel_queued_prompt",
        payload: { agent: "codex", session_id: "sess-2", queue_id: "q-cancel" },
      },
    ]);
    expect(rpcCalls).toHaveLength(2);
    expect(rpcCalls[0]).toMatchObject({
      machineId: "m-1",
      action: "insert_queued_prompt",
      payload: {
        action: "insert_queued_prompt",
        owner_sig: "sig-test",
        payload: { agent: "agy", session_id: "sess-1", queue_id: "q-insert" },
      },
    });
    expect(rpcCalls[1]).toMatchObject({
      machineId: "m-1",
      action: "cancel_queued_prompt",
      payload: {
        action: "cancel_queued_prompt",
        owner_sig: "sig-test",
        payload: { agent: "codex", session_id: "sess-2", queue_id: "q-cancel" },
      },
    });
  });
});

describe("promptQueue sync guard ordering (WS vs HTTP RPC)", () => {
  function createHarness(initialQueue: PromptQueueState = EMPTY_PROMPT_QUEUE_STATE) {
    let cursor = createPromptQueueSyncCursor();
    let queue = initialQueue;

    return {
      getState: () => queue,
      getCursor: () => cursor,
      reset: () => {
        cursor = resetPromptQueueSync(cursor);
        queue = EMPTY_PROMPT_QUEUE_STATE;
      },
      onWsQueueUpdated: (
        ev: Pick<SessionQueueUpdatedEvent, "queued_prompts" | "queue_paused" | "pause_reason">
      ) => {
        cursor = recordQueueEventSync(cursor);
        queue = applyQueueUpdatedEvent(ev);
      },
      startLiveState: () => {
        const started = beginLiveStateQueueSync(cursor);
        cursor = started.cursor;
        return (
          live: Pick<SessionLiveState, "queued_prompts" | "queue_paused" | "queue_pause_reason">
        ) => {
          const commit = commitLiveStateQueueSync(cursor, started.token);
          cursor = commit.cursor;
          if (commit.applied) {
            queue = applyQueueFromLiveState(live);
          }
          return commit.applied;
        };
      },
      startSendPrompt: () => {
        const started = beginMutationQueueSync(cursor);
        cursor = started.cursor;
        return (resp: SendPromptResponse) => {
          const commit = commitMutationQueueSync(cursor, started.token);
          cursor = commit.cursor;
          if (commit.applied) {
            queue = applySendPromptQueueResponse(queue, resp);
          }
          return commit.applied;
        };
      },
      startQueuedAction: () => {
        const started = beginMutationQueueSync(cursor);
        cursor = started.cursor;
        return (
          resp: Pick<QueuedPromptActionResponse, "queued_prompts" | "queue_paused" | "pause_reason">
        ) => {
          const commit = commitMutationQueueSync(cursor, started.token);
          cursor = commit.cursor;
          if (commit.applied) {
            queue = applyQueueActionResponse(resp);
          }
          return commit.applied;
        };
      },
    };
  }

  it("ignores stale insert_queued_prompt HTTP response after WS events already drained the queue", () => {
    const q1 = makeQueuedItem({ queue_id: "q-1", state: "queued" });
    const q1Dispatching = { ...q1, state: "dispatching" as const };
    const harness = createHarness({ items: [q1], paused: false, pauseReason: "" });

    // User clicks Insert on q-1; HTTP RPC is in flight.
    const finishInsert = harness.startQueuedAction();

    // WS delivers dispatching, then empty drained queue before HTTP response parses.
    harness.onWsQueueUpdated({ queued_prompts: [q1Dispatching], queue_paused: false });
    expect(harness.getState().items).toEqual([q1Dispatching]);

    harness.onWsQueueUpdated({ queued_prompts: [], queue_paused: false });
    expect(harness.getState()).toEqual(EMPTY_PROMPT_QUEUE_STATE);

    // Delayed HTTP RPC response still carries [q-1(dispatching)] and must NOT overwrite [].
    const applied = finishInsert({ queued_prompts: [q1Dispatching], queue_paused: false });
    expect(applied).toBe(false);
    expect(harness.getState()).toEqual(EMPTY_PROMPT_QUEUE_STATE);
  });

  it("ignores stale queued and immediate send_prompt HTTP responses after newer WS updates", () => {
    const q1 = makeQueuedItem({ queue_id: "q-1", state: "queued" });
    const q1Paused = { ...q1, state: "paused" as const };

    // Case 1: queued send_prompt where WS drains q-1 before HTTP response arrives.
    const drainHarness = createHarness();
    const finishQueuedSend = drainHarness.startSendPrompt();
    drainHarness.onWsQueueUpdated({ queued_prompts: [q1], queue_paused: false });
    drainHarness.onWsQueueUpdated({ queued_prompts: [], queue_paused: false });

    expect(
      finishQueuedSend({
        ok: true,
        queued: true,
        queued_prompt: q1,
        queued_prompts: [q1],
        queue_paused: false,
      })
    ).toBe(false);
    expect(drainHarness.getState()).toEqual(EMPTY_PROMPT_QUEUE_STATE);

    // Case 2: queued send_prompt where WS pauses queue before HTTP response arrives.
    const pauseHarness = createHarness();
    const finishPausedSend = pauseHarness.startSendPrompt();
    pauseHarness.onWsQueueUpdated({
      queued_prompts: [q1Paused],
      queue_paused: true,
      pause_reason: "turn_error",
    });

    expect(
      finishPausedSend({
        ok: true,
        queued: true,
        queued_prompt: q1,
        queued_prompts: [q1],
        queue_paused: false,
      })
    ).toBe(false);
    expect(pauseHarness.getState()).toEqual({
      items: [q1Paused],
      paused: true,
      pauseReason: "turn_error",
    });

    // Case 3: immediate send_prompt carrying queued_prompts snapshot superseded by WS.
    const immediateHarness = createHarness({ items: [q1], paused: false, pauseReason: "" });
    const finishImmediateSend = immediateHarness.startSendPrompt();
    immediateHarness.onWsQueueUpdated({ queued_prompts: [], queue_paused: false });

    expect(
      finishImmediateSend({
        ok: true,
        queued: false,
        queued_prompts: [q1],
        queue_paused: false,
      })
    ).toBe(false);
    expect(immediateHarness.getState()).toEqual(EMPTY_PROMPT_QUEUE_STATE);
  });

  it("ignores stale cancel_queued_prompt HTTP response after WS delivers pause or drain", () => {
    const q1 = makeQueuedItem({ queue_id: "q-1", state: "queued" });
    const q2 = makeQueuedItem({ queue_id: "q-2", text: "Second", preview: "Second", state: "queued" });
    const q2Paused = { ...q2, state: "paused" as const };
    const harness = createHarness({ items: [q1, q2], paused: false, pauseReason: "" });

    const finishCancel = harness.startQueuedAction();

    // WS reflects cancel ([q2]), then previous turn fails and pauses queue ([q2(paused)]).
    harness.onWsQueueUpdated({ queued_prompts: [q2], queue_paused: false });
    harness.onWsQueueUpdated({
      queued_prompts: [q2Paused],
      queue_paused: true,
      pause_reason: "turn_error",
    });

    // Stale HTTP response from cancel must not clear paused state.
    expect(finishCancel({ queued_prompts: [q2], queue_paused: false })).toBe(false);
    expect(harness.getState()).toEqual({
      items: [q2Paused],
      paused: true,
      pauseReason: "turn_error",
    });
  });

  it("preserves immediate HTTP-before-WS UI updates for send_prompt, insert, and cancel", () => {
    const q1 = makeQueuedItem({ queue_id: "q-1", state: "queued" });
    const q2 = makeQueuedItem({ queue_id: "q-2", text: "Second", preview: "Second", state: "queued" });
    const q2Dispatching = { ...q2, state: "dispatching" as const };
    const harness = createHarness();

    // 1. send_prompt HTTP response arrives before WS.
    const finishSend1 = harness.startSendPrompt();
    expect(
      finishSend1({
        ok: true,
        queued: true,
        queued_prompt: q1,
        queued_prompts: [q1],
        queue_paused: false,
      })
    ).toBe(true);
    expect(harness.getState().items).toEqual([q1]);

    // Subsequent WS event still applies cleanly.
    harness.onWsQueueUpdated({ queued_prompts: [q1, q2], queue_paused: false });
    expect(harness.getState().items).toEqual([q1, q2]);

    // 2. cancel_queued_prompt HTTP response arrives before WS.
    const finishCancel = harness.startQueuedAction();
    expect(finishCancel({ queued_prompts: [q2], queue_paused: false })).toBe(true);
    expect(harness.getState().items).toEqual([q2]);

    // 3. insert_queued_prompt HTTP response arrives before WS, then WS drains queue.
    const finishInsert = harness.startQueuedAction();
    expect(finishInsert({ queued_prompts: [q2Dispatching], queue_paused: false })).toBe(true);
    expect(harness.getState().items).toEqual([q2Dispatching]);

    harness.onWsQueueUpdated({ queued_prompts: [], queue_paused: false });
    expect(harness.getState()).toEqual(EMPTY_PROMPT_QUEUE_STATE);
  });

  it("handles concurrent mutations in both completion orders without letting older responses win", () => {
    const q1 = makeQueuedItem({ queue_id: "q-1" });
    const q2 = makeQueuedItem({ queue_id: "q-2", text: "Second", preview: "Second" });
    const q3 = makeQueuedItem({ queue_id: "q-3", text: "Third", preview: "Third" });

    // Order A: M1 starts, M2 starts, M1 finishes first (ignored), M2 finishes second (applied).
    const h1 = createHarness({ items: [q1, q2], paused: false, pauseReason: "" });
    const finishM1 = h1.startQueuedAction(); // cancel q-1
    const finishM2 = h1.startSendPrompt(); // queue q-3

    expect(finishM1({ queued_prompts: [q2], queue_paused: false })).toBe(false);
    expect(h1.getState().items).toEqual([q1, q2]);

    expect(
      finishM2({
        ok: true,
        queued: true,
        queued_prompt: q3,
        queued_prompts: [q2, q3],
        queue_paused: false,
      })
    ).toBe(true);
    expect(h1.getState().items).toEqual([q2, q3]);

    // Order B: M1 starts, M2 starts, M2 finishes first (applied), M1 finishes second (ignored).
    const h2 = createHarness({ items: [q1, q2], paused: false, pauseReason: "" });
    const finishCancel1 = h2.startQueuedAction(); // cancel q-1
    const finishCancel2 = h2.startQueuedAction(); // cancel q-2

    expect(finishCancel2({ queued_prompts: [], queue_paused: false })).toBe(true);
    expect(h2.getState()).toEqual(EMPTY_PROMPT_QUEUE_STATE);

    expect(finishCancel1({ queued_prompts: [q2], queue_paused: false })).toBe(false);
    expect(h2.getState()).toEqual(EMPTY_PROMPT_QUEUE_STATE);
  });

  it("protects against stale get_session_live_state across WS, mutations, overlapping fetches, reconnect, and session switches", () => {
    const q1 = makeQueuedItem({ queue_id: "q-1" });
    const q1Dispatching = { ...q1, state: "dispatching" as const };
    const q2 = makeQueuedItem({ queue_id: "q-2", text: "Second", preview: "Second" });

    // 1. WS arrives while get_session_live_state is in flight -> live state skipped.
    const hWs = createHarness();
    const finishLiveWs = hWs.startLiveState();
    hWs.onWsQueueUpdated({ queued_prompts: [q1], queue_paused: false });
    expect(finishLiveWs({ queued_prompts: [], queue_paused: false })).toBe(false);
    expect(hWs.getState().items).toEqual([q1]);

    // 2. Mutation starts & commits while get_session_live_state is in flight -> live state skipped.
    const hMutFirst = createHarness();
    const finishLiveMut1 = hMutFirst.startLiveState();
    const finishSend1 = hMutFirst.startSendPrompt();
    expect(
      finishSend1({
        ok: true,
        queued: true,
        queued_prompt: q1,
        queued_prompts: [q1],
        queue_paused: false,
      })
    ).toBe(true);
    expect(finishLiveMut1({ queued_prompts: [], queue_paused: false })).toBe(false);
    expect(hMutFirst.getState().items).toEqual([q1]);

    // 3. Mutation starts while get_session_live_state is in flight and live state returns first ->
    // stale live state is skipped and does NOT block the newer mutation from applying.
    const hLiveFirst = createHarness({ items: [q1], paused: false, pauseReason: "" });
    const finishLiveMut2 = hLiveFirst.startLiveState();
    const finishCancel = hLiveFirst.startQueuedAction();
    expect(finishLiveMut2({ queued_prompts: [q1], queue_paused: false })).toBe(false);
    expect(finishCancel({ queued_prompts: [], queue_paused: false })).toBe(true);
    expect(hLiveFirst.getState()).toEqual(EMPTY_PROMPT_QUEUE_STATE);

    // 4. Overlapping get_session_live_state calls: older L1 returning first does not apply or block L2.
    const hOverlap = createHarness();
    const finishL1 = hOverlap.startLiveState();
    const finishL2 = hOverlap.startLiveState();
    expect(finishL1({ queued_prompts: [q1], queue_paused: false })).toBe(false);
    expect(finishL2({ queued_prompts: [q1, q2], queue_paused: false })).toBe(true);
    expect(hOverlap.getState().items).toEqual([q1, q2]);

    // 5. Reconnect get_session_live_state started after a delayed insert commits first ->
    // delayed insert response cannot resurrect dispatching item.
    const hReconnect = createHarness({ items: [q1], paused: false, pauseReason: "" });
    const finishDelayedInsert = hReconnect.startQueuedAction();
    const finishReconnectLive = hReconnect.startLiveState();
    expect(finishReconnectLive({ queued_prompts: [], queue_paused: false })).toBe(true);
    expect(hReconnect.getState()).toEqual(EMPTY_PROMPT_QUEUE_STATE);
    expect(finishDelayedInsert({ queued_prompts: [q1Dispatching], queue_paused: false })).toBe(false);
    expect(hReconnect.getState()).toEqual(EMPTY_PROMPT_QUEUE_STATE);

    // 6. Session switch reset invalidates both in-flight live state and in-flight mutation.
    const hReset = createHarness({ items: [q1], paused: false, pauseReason: "" });
    const finishOldLive = hReset.startLiveState();
    const finishOldAction = hReset.startQueuedAction();
    hReset.reset();
    expect(finishOldLive({ queued_prompts: [q1], queue_paused: false })).toBe(false);
    expect(finishOldAction({ queued_prompts: [q1], queue_paused: false })).toBe(false);
    expect(hReset.getState()).toEqual(EMPTY_PROMPT_QUEUE_STATE);
  });
});
