import { describe, expect, it } from "vitest";
import type {
  ContentMessage,
  InteractionRequestedEvent,
  InteractionResolvedEvent,
  LiveSegment,
  PendingInteraction,
  SessionConfigState,
  SessionLiveState,
  SessionLiveUpdateEvent,
} from "@hydra/protocol";
import {
  applyDismissError,
  applyInteractionRequestedEvent,
  applyInteractionResolvedEvent,
  applyLiveStateRPC,
  applyLiveUpdateEvent,
  applyOptimisticAbort,
  createInitialLiveProjectionState,
  isAbnormalOutcome,
  isLiveStateRPCFresh,
  isSegmentActivelyStreaming,
  reconcileSummaryStatus,
  selectDisplayTail,
} from "./conversationProjection.js";

const baseConfig: SessionConfigState = {
  permission_mode: "default",
  allow_full_access: true,
  available_models: [],
  runtime_active: true,
};

function makeInteraction(id = "int-1"): PendingInteraction {
  return {
    interaction_id: id,
    machine_id: "m-1",
    agent_type: "codex",
    session_id: "sess-1",
    kind: "approval",
    title: "Run git status",
    created_at: 1700000100,
  };
}

function makeLiveState(overrides: Partial<SessionLiveState> = {}): SessionLiveState {
  return {
    agent_type: "codex",
    session_id: "sess-1",
    status: "idle",
    config: baseConfig,
    pending_interactions: [],
    ...overrides,
  };
}

function makeLiveUpdate(overrides: Partial<SessionLiveUpdateEvent> = {}): SessionLiveUpdateEvent {
  return {
    machine_id: "m-1",
    agent_type: "codex",
    session_id: "sess-1",
    ...overrides,
  };
}

describe("conversationProjection", () => {
  it("drops stale get_session_live_state RPC with older live_revision so newer WS idle/resolved state is never overwritten", () => {
    let state = createInitialLiveProjectionState("running");

    // WS delivers interaction_requested at rev 4, interaction_resolved at rev 5, idle completion at rev 6.
    state = applyInteractionRequestedEvent(state, {
      ...makeInteraction("int-42"),
      live_revision: 4,
      status: "waiting_input",
    } as InteractionRequestedEvent);
    expect(state.liveRevision).toBe(4);
    expect(state.status).toBe("waiting_input");
    expect(state.pendingInteractions).toHaveLength(1);

    state = applyInteractionResolvedEvent(state, {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      interaction_id: "int-42",
      live_revision: 5,
      status: "running",
    } as InteractionResolvedEvent);
    expect(state.liveRevision).toBe(5);
    expect(state.status).toBe("running");
    expect(state.pendingInteractions).toHaveLength(0);

    state = applyLiveUpdateEvent(
      state,
      makeLiveUpdate({
        live_revision: 6,
        status: "idle",
        reset_stream: true,
        activity: { phase: "idle", label: "", updated_at: 1700000200 },
        outcome: { turn_id: "turn-1", state: "completed", occurred_at: 1700000200 },
      })
    );
    expect(state.liveRevision).toBe(6);
    expect(state.status).toBe("idle");
    expect(state.pendingInteractions).toHaveLength(0);

    // Now a stale in-flight get_session_live_state(live_revision: 5) arrives with running + old interaction.
    const afterStaleRPC = applyLiveStateRPC(
      state,
      makeLiveState({
        live_revision: 5,
        status: "waiting_input",
        pending_interactions: [makeInteraction("int-42")],
        live_segments: [
          {
            segment_id: "seg-stale",
            status: "streaming",
            markdown: "Stale output",
            updated_at: 1700000150,
          },
        ],
      }),
      1,
      1
    );

    expect(afterStaleRPC).toBe(state);
    expect(afterStaleRPC.status).toBe("idle");
    expect(afterStaleRPC.pendingInteractions).toHaveLength(0);
    expect(afterStaleRPC.segments).toHaveLength(0);
  });

  it("drops stale legacy get_session_live_state RPC (no live_revision) when wsEpoch advanced", () => {
    let state = createInitialLiveProjectionState("running");
    const rpcEpoch = 0;

    // Legacy WS event arrives (no live_revision), bumping currentEpoch to 1.
    state = applyLiveUpdateEvent(
      state,
      makeLiveUpdate({
        activity: { phase: "idle", label: "", updated_at: 1700000200 },
        reset_stream: true,
      })
    );
    const currentEpoch = 1;
    expect(state.status).toBe("idle");

    // Stale legacy RPC started at rpcEpoch=0 arrives after WS bumped epoch to 1 -> must be dropped.
    const afterStaleLegacyRPC = applyLiveStateRPC(
      state,
      makeLiveState({
        status: "running",
        streaming_markdown: "Old partial prose",
        pending_interactions: [makeInteraction("int-legacy")],
      }),
      rpcEpoch,
      currentEpoch
    );
    expect(afterStaleLegacyRPC).toBe(state);
    expect(afterStaleLegacyRPC.status).toBe("idle");
    expect(afterStaleLegacyRPC.pendingInteractions).toHaveLength(0);
    expect(afterStaleLegacyRPC.segments).toHaveLength(0);

    // Fresh legacy RPC with matching epoch synthesizes a single LiveSegment from streaming_markdown.
    const freshLegacy = applyLiveStateRPC(
      createInitialLiveProjectionState("idle"),
      makeLiveState({
        status: "running",
        streaming_markdown: "Legacy streaming chunk",
        activity: { phase: "streaming", label: "Responding...", updated_at: 1700000300 },
      }),
      currentEpoch,
      currentEpoch
    );
    expect(freshLegacy.status).toBe("running");
    expect(freshLegacy.segments).toHaveLength(1);
    expect(freshLegacy.segments[0].markdown).toBe("Legacy streaming chunk");
    expect(isSegmentActivelyStreaming(freshLegacy, freshLegacy.segments[0])).toBe(true);
  });

  it("seals Segment A on waiting_input, never spins during waiting_input, and spins only for Segment B while running", () => {
    let state = createInitialLiveProjectionState("idle");

    // Turn starts streaming Segment A.
    state = applyLiveUpdateEvent(
      state,
      makeLiveUpdate({
        live_revision: 1,
        status: "running",
        turn_id: "turn-1",
        turn_base_seq: 4,
        live_segments: [
          {
            segment_id: "seg-a",
            status: "streaming",
            markdown: "Let me inspect the repository first.",
            updated_at: 1700000001,
          },
        ],
      })
    );
    expect(state.segments).toHaveLength(1);
    expect(isSegmentActivelyStreaming(state, state.segments[0])).toBe(true);

    // Interaction requested -> locally seals Segment A even before live_update confirms.
    state = applyInteractionRequestedEvent(state, {
      ...makeInteraction("int-1"),
      live_revision: 2,
      status: "waiting_input",
    } as InteractionRequestedEvent);
    expect(state.status).toBe("waiting_input");
    expect(state.segments[0].status).toBe("sealed");
    expect(isSegmentActivelyStreaming(state, state.segments[0])).toBe(false);

    // Even if a segment had status="streaming" while status="waiting_input", isSegmentActivelyStreaming is strictly false.
    const hypotheticalStreamingSeg: LiveSegment = {
      segment_id: "seg-x",
      status: "streaming",
      markdown: "text",
      updated_at: 1700000002,
    };
    expect(isSegmentActivelyStreaming(state, hypotheticalStreamingSeg)).toBe(false);
    expect(isSegmentActivelyStreaming({ status: "cancelling" }, hypotheticalStreamingSeg)).toBe(false);
    expect(isSegmentActivelyStreaming({ status: "idle" }, hypotheticalStreamingSeg)).toBe(false);
    expect(isSegmentActivelyStreaming({ status: "error" }, hypotheticalStreamingSeg)).toBe(false);
    expect(
      isSegmentActivelyStreaming({ status: "background_running" }, hypotheticalStreamingSeg)
    ).toBe(false);

    // Interaction resolves -> transitions smoothly back to running.
    state = applyInteractionResolvedEvent(state, {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      interaction_id: "int-1",
      live_revision: 3,
      status: "running",
    });
    expect(state.status).toBe("running");
    expect(state.pendingInteractions).toHaveLength(0);
    expect(state.activity?.phase).toBe("thinking");

    // Backend streams Segment B while keeping Segment A sealed.
    state = applyLiveUpdateEvent(
      state,
      makeLiveUpdate({
        live_revision: 4,
        status: "running",
        live_segments: [
          {
            segment_id: "seg-a",
            status: "sealed",
            markdown: "Let me inspect the repository first.",
            updated_at: 1700000001,
          },
          {
            segment_id: "seg-b",
            status: "streaming",
            markdown: "Here is the fix.",
            updated_at: 1700000010,
          },
        ],
      })
    );
    expect(state.segments).toHaveLength(2);
    expect(isSegmentActivelyStreaming(state, state.segments[0])).toBe(false);
    expect(isSegmentActivelyStreaming(state, state.segments[1])).toBe(true);
  });

  it("preserves unpersistedPartialSegments on abnormal TurnOutcome until persisted assistant seq > turnBaseSeq lands", () => {
    const priorMessages: ContentMessage[] = [
      { seq: 1, role: "user", markdown: "Hello", timestamp: 100, origin: "remote" },
      { seq: 2, role: "assistant", markdown: "Hi!", timestamp: 101, origin: "local" },
      { seq: 3, role: "user", markdown: "Write a long report", timestamp: 102, origin: "remote" },
    ];

    let state = createInitialLiveProjectionState("idle");
    state = applyLiveUpdateEvent(
      state,
      makeLiveUpdate({
        live_revision: 10,
        status: "idle",
        turn_id: "turn-2",
        turn_base_seq: 3,
        reset_stream: true,
        outcome: {
          turn_id: "turn-2",
          state: "truncated",
          stop_reason: "max_tokens",
          occurred_at: 1700000500,
        },
        unpersisted_partial_segments: [
          {
            segment_id: "seg-partial",
            status: "streaming",
            markdown: "Section 1: Overview...",
            updated_at: 1700000499,
          },
        ],
      })
    );

    // Before transcript catches up (no assistant message with seq > 3): partial output is shown as sealed.
    const tailBeforeTranscript = selectDisplayTail(priorMessages, state);
    expect(tailBeforeTranscript).toHaveLength(1);
    expect(tailBeforeTranscript[0].markdown).toBe("Section 1: Overview...");
    expect(tailBeforeTranscript[0].status).toBe("sealed");
    expect(isSegmentActivelyStreaming(state, tailBeforeTranscript[0])).toBe(false);

    // Once read_messages returns persisted assistant seq=4 (> turnBaseSeq=3), display tail clears to avoid duplicates.
    const updatedMessages: ContentMessage[] = [
      ...priorMessages,
      {
        seq: 4,
        role: "assistant",
        markdown: "Section 1: Overview...",
        timestamp: 1700000500,
        origin: "local",
      },
    ];
    expect(selectDisplayTail(updatedMessages, state)).toHaveLength(0);

    // Refusal and error outcomes also preserve unpersisted partial output until transcript catches up.
    const refusalState = applyLiveUpdateEvent(
      createInitialLiveProjectionState("running"),
      makeLiveUpdate({
        live_revision: 12,
        status: "error",
        turn_base_seq: 3,
        outcome: {
          turn_id: "turn-3",
          state: "interrupted",
          stop_reason: "refusal",
          error: "Model refused request",
          occurred_at: 1700000600,
        },
        unpersisted_partial_segments: [
          {
            segment_id: "seg-refusal",
            status: "sealed",
            markdown: "I started checking...",
            updated_at: 1700000599,
          },
        ],
      })
    );
    expect(selectDisplayTail(priorMessages, refusalState)).toHaveLength(1);
    expect(selectDisplayTail(updatedMessages, refusalState)).toHaveLength(0);

    // Dismissing error clears outcome, error, and unpersisted partials.
    const dismissed = applyDismissError(refusalState);
    expect(dismissed.status).toBe("idle");
    expect(dismissed.lastOutcome).toBeNull();
    expect(dismissed.lastError).toBeNull();
    expect(dismissed.unpersistedPartialSegments).toHaveLength(0);
  });

  it("propagates stream_truncated and stream_degraded flags cleanly and resets them on new turns", () => {
    let state = createInitialLiveProjectionState("idle");

    state = applyLiveUpdateEvent(
      state,
      makeLiveUpdate({
        live_revision: 1,
        status: "running",
        turn_id: "turn-1",
        stream_truncated: true,
        stream_degraded: true,
        stream_degraded_reason: "broker_ring_overflow",
        live_segments: [
          {
            segment_id: "seg-1",
            status: "streaming",
            markdown: "Long output...",
            truncated: true,
            updated_at: 1700000100,
          },
        ],
      })
    );
    expect(state.truncated).toBe(true);
    expect(state.degraded).toBe(true);
    expect(state.degradedReason).toBe("broker_ring_overflow");

    // Activity-only update without explicit flags preserves truncated/degraded during the same turn.
    state = applyLiveUpdateEvent(
      state,
      makeLiveUpdate({
        live_revision: 2,
        status: "running",
        activity: { phase: "tool", label: "Running tests", updated_at: 1700000105 },
      })
    );
    expect(state.truncated).toBe(true);
    expect(state.degraded).toBe(true);
    expect(state.degradedReason).toBe("broker_ring_overflow");

    // New turn with reset_stream clears truncated/degraded.
    state = applyLiveUpdateEvent(
      state,
      makeLiveUpdate({
        live_revision: 3,
        status: "running",
        turn_id: "turn-2",
        reset_stream: true,
      })
    );
    expect(state.truncated).toBe(false);
    expect(state.degraded).toBe(false);
    expect(state.degradedReason).toBe("");
  });

  it("ignores summary status reconciliation once governed by live_revision and handles optimistic abort", () => {
    let state = applyLiveUpdateEvent(
      createInitialLiveProjectionState("running"),
      makeLiveUpdate({ live_revision: 5, status: "idle", reset_stream: true })
    );
    // Stale session.updated summary still saying running must not revert rev 5 idle state.
    expect(reconcileSummaryStatus(state, "running")).toBe(state);

    // Without live_revision, reconcileSummaryStatus updates legacy/tmux sessions cleanly.
    const legacy = reconcileSummaryStatus(createInitialLiveProjectionState("running"), "idle");
    expect(legacy.status).toBe("idle");

    // Optimistic abort clears segments and interactions and enters cancelling.
    const aborted = applyOptimisticAbort(
      applyInteractionRequestedEvent(createInitialLiveProjectionState("running"), {
        ...makeInteraction("int-9"),
        live_revision: 2,
        status: "waiting_input",
      })
    );
    expect(aborted.status).toBe("cancelling");
    expect(aborted.hasLiveStatus).toBe(true);
    expect(aborted.pendingInteractions).toHaveLength(0);
    expect(aborted.segments).toHaveLength(0);
  });

  it("clears error, outcome, truncated, and unpersistedPartialSegments on ClearSessionError dismiss broadcast and post-dismiss RPC", () => {
    // Sibling tab has an error outcome with unpersisted partial segments.
    let state = applyLiveUpdateEvent(
      createInitialLiveProjectionState("running"),
      makeLiveUpdate({
        live_revision: 10,
        status: "error",
        turn_id: "turn-err",
        reset_stream: true,
        activity: { phase: "error", label: "Upstream 502", updated_at: 1700001000 },
        outcome: {
          turn_id: "turn-err",
          state: "error",
          error: "Upstream 502",
          occurred_at: 1700001000,
        },
        unpersisted_partial_segments: [
          {
            segment_id: "seg-p1",
            status: "sealed",
            markdown: "Partial before crash",
            truncated: true,
            updated_at: 1700000999,
          },
        ],
      })
    );
    expect(state.status).toBe("error");
    expect(state.lastError?.message).toBe("Upstream 502");
    expect(state.unpersistedPartialSegments).toHaveLength(1);
    expect(state.truncated).toBe(true);

    // Go ClearSessionError broadcasts status=idle, activity.phase=idle, reset_stream omitted (false),
    // unpersisted_partial_segments omitted, and retained ms.lastOutcome.
    state = applyLiveUpdateEvent(
      state,
      makeLiveUpdate({
        live_revision: 11,
        status: "idle",
        activity: { phase: "idle", label: "", updated_at: 1700001010 },
        outcome: {
          turn_id: "turn-err",
          state: "error",
          error: "Upstream 502",
          occurred_at: 1700001000,
        },
      })
    );
    expect(state.status).toBe("idle");
    expect(state.lastError).toBeNull();
    expect(state.lastOutcome).toBeNull();
    expect(state.unpersistedPartialSegments).toHaveLength(0);
    expect(state.truncated).toBe(false);

    // Subsequent get_session_live_state after ClearSessionError returns status=idle, empty last_error,
    // and retained error/interrupted last_outcome -> must stay cleared and not resurrect banner.
    const postDismissErrorRPC = applyLiveStateRPC(
      state,
      makeLiveState({
        live_revision: 11,
        status: "idle",
        last_error: "",
        last_outcome: {
          turn_id: "turn-err",
          state: "error",
          error: "Upstream 502",
          occurred_at: 1700001000,
        },
      }),
      1,
      1
    );
    expect(postDismissErrorRPC.status).toBe("idle");
    expect(postDismissErrorRPC.lastError).toBeNull();
    expect(postDismissErrorRPC.lastOutcome).toBeNull();

    const postDismissInterruptedRPC = applyLiveStateRPC(
      state,
      makeLiveState({
        live_revision: 12,
        status: "idle",
        last_error: "",
        last_outcome: {
          turn_id: "turn-refusal",
          state: "interrupted",
          stop_reason: "refusal",
          error: "Model refused",
          occurred_at: 1700001020,
        },
      }),
      1,
      1
    );
    expect(postDismissInterruptedRPC.lastError).toBeNull();
    expect(postDismissInterruptedRPC.lastOutcome).toBeNull();
  });

  it("keeps unpersistedPartialSegments visible on multi-turn sessions when turn_base_seq is omitted until the current turn persists", () => {
    const multiTurnBeforeReply: ContentMessage[] = [
      { seq: 1, role: "user", markdown: "Turn 1 prompt", timestamp: 100, origin: "remote" },
      { seq: 2, role: "assistant", markdown: "Turn 1 reply", timestamp: 101, origin: "local" },
      { seq: 3, role: "user", markdown: "Turn 2 prompt", timestamp: 102, origin: "remote" },
    ];

    // Cold load post-turn RPC where Go omitted turn_base_seq (activeTurn == nil).
    const coldPostTurn = applyLiveStateRPC(
      createInitialLiveProjectionState("idle"),
      makeLiveState({
        live_revision: 8,
        status: "idle",
        last_outcome: {
          turn_id: "turn-2",
          state: "truncated",
          stop_reason: "max_tokens",
          occurred_at: 1700000500,
        },
        unpersisted_partial_segments: [
          {
            segment_id: "seg-partial-2",
            status: "sealed",
            markdown: "Turn 2 partial output...",
            updated_at: 1700000499,
          },
        ],
      }),
      0,
      0
    );
    expect(coldPostTurn.turnBaseSeq).toBe(0);
    // Prior turn's seq 2 assistant MUST NOT hide Turn 2's unpersisted partial segment.
    const tail = selectDisplayTail(multiTurnBeforeReply, coldPostTurn);
    expect(tail).toHaveLength(1);
    expect(tail[0].markdown).toBe("Turn 2 partial output...");

    // Once a persisted assistant message lands strictly after the latest non-pending user (seq 3),
    // the unpersisted partial clears cleanly.
    const multiTurnAfterReply: ContentMessage[] = [
      ...multiTurnBeforeReply,
      { seq: 4, role: "assistant", markdown: "Turn 2 partial output...", timestamp: 103, origin: "local" },
    ];
    expect(selectDisplayTail(multiTurnAfterReply, coldPostTurn)).toHaveLength(0);

    // Matching turn_id also clears even without user message ordering.
    const matchingTurnIdMessages: ContentMessage[] = [
      {
        seq: 4,
        role: "assistant",
        markdown: "Turn 2 partial output...",
        timestamp: 103,
        origin: "local",
        turn_id: "turn-2",
      },
    ];
    expect(selectDisplayTail(matchingTurnIdMessages, coldPostTurn)).toHaveLength(0);

    // applyLiveStateRPC preserves existing turnBaseSeq when payload omits turn_base_seq for the same turn.
    let activeState = applyLiveUpdateEvent(
      createInitialLiveProjectionState("idle"),
      makeLiveUpdate({
        live_revision: 5,
        status: "running",
        turn_id: "turn-2",
        turn_base_seq: 3,
      })
    );
    expect(activeState.turnBaseSeq).toBe(3);

    activeState = applyLiveStateRPC(
      activeState,
      makeLiveState({
        live_revision: 6,
        status: "idle",
        last_outcome: {
          turn_id: "turn-2",
          state: "truncated",
          stop_reason: "max_tokens",
          occurred_at: 1700000500,
        },
        unpersisted_partial_segments: [
          {
            segment_id: "seg-partial-2",
            status: "sealed",
            markdown: "Turn 2 partial output...",
            updated_at: 1700000499,
          },
        ],
      }),
      0,
      0
    );
    expect(activeState.turnBaseSeq).toBe(3);
  });

  it("recovers when live_revision restarts at 1 after process exit/reap and resets on fresh runtime_active=false RPC", () => {
    // Turn 1 ended in error at rev 20.
    let state = applyLiveUpdateEvent(
      createInitialLiveProjectionState("running"),
      makeLiveUpdate({
        live_revision: 20,
        status: "error",
        turn_id: "turn-1",
        reset_stream: true,
        activity: { phase: "error", label: "Process exited", updated_at: 1700000200 },
        outcome: {
          turn_id: "turn-1",
          state: "error",
          error: "Process exited",
          occurred_at: 1700000200,
        },
      })
    );
    expect(state.liveRevision).toBe(20);

    // Out-of-order stale rev 19 event for the same turn-1 is still dropped.
    const afterStale = applyLiveUpdateEvent(
      state,
      makeLiveUpdate({
        live_revision: 19,
        status: "running",
        turn_id: "turn-1",
      })
    );
    expect(afterStale).toBe(state);

    // After handleProcessExited / ReapIdle, a new managedSession starts Turn 2 at live_revision=1.
    state = applyLiveUpdateEvent(
      state,
      makeLiveUpdate({
        live_revision: 1,
        status: "running",
        turn_id: "turn-2",
        reset_stream: true,
      })
    );
    expect(state.liveRevision).toBe(1);
    expect(state.status).toBe("running");
    expect(state.turnId).toBe("turn-2");
    expect(state.lastError).toBeNull();

    // Subsequent streaming segment (rev 2) and interaction_requested (rev 3) are accepted!
    state = applyLiveUpdateEvent(
      state,
      makeLiveUpdate({
        live_revision: 2,
        status: "running",
        turn_id: "turn-2",
        live_segments: [
          {
            segment_id: "seg-rec",
            status: "streaming",
            markdown: "Recovered stream",
            updated_at: 1700000300,
          },
        ],
      })
    );
    expect(state.liveRevision).toBe(2);
    expect(state.segments).toHaveLength(1);

    state = applyInteractionRequestedEvent(state, {
      ...makeInteraction("int-rec"),
      live_revision: 3,
      status: "waiting_input",
    } as InteractionRequestedEvent);
    expect(state.liveRevision).toBe(3);
    expect(state.status).toBe("waiting_input");
    expect(state.pendingInteractions).toHaveLength(1);

    // Mid-turn agent-server restart: fresh get_session_live_state with runtime_active=false and omitted
    // live_revision resets liveRevision to 0 and clears running/waiting_input state.
    const staleRestartRPC = applyLiveStateRPC(
      state,
      makeLiveState({
        status: "idle",
        config: { ...baseConfig, runtime_active: false },
      }),
      1,
      2
    );
    expect(staleRestartRPC).toBe(state); // stale rpcEpoch !== currentEpoch still dropped

    const freshRestartRPC = applyLiveStateRPC(
      state,
      makeLiveState({
        status: "idle",
        config: { ...baseConfig, runtime_active: false },
      }),
      2,
      2
    );
    expect(freshRestartRPC.liveRevision).toBe(0);
    expect(freshRestartRPC.status).toBe("idle");
    expect(freshRestartRPC.pendingInteractions).toHaveLength(0);
    expect(freshRestartRPC.segments).toHaveLength(0);
  });

  it("treats cancel_timeout as abnormal outcome while normal cancelled is not, and does not conflate max_tokens with stream_truncated", () => {
    expect(
      isAbnormalOutcome({
        turn_id: "t-1",
        state: "cancelled",
        stop_reason: "cancel_timeout",
        occurred_at: 1700000500,
      })
    ).toBe(true);
    expect(
      isAbnormalOutcome({
        turn_id: "t-2",
        state: "cancelled",
        stop_reason: "cancelled",
        occurred_at: 1700000500,
      })
    ).toBe(false);
    expect(
      isAbnormalOutcome({
        turn_id: "t-3",
        state: "cancelled",
        occurred_at: 1700000500,
      })
    ).toBe(false);

    // max_tokens outcome without stream_truncated or truncated segment must NOT set state.truncated = true.
    const maxTokensNoCap = applyLiveUpdateEvent(
      createInitialLiveProjectionState("running"),
      makeLiveUpdate({
        live_revision: 5,
        status: "idle",
        reset_stream: true,
        outcome: {
          turn_id: "t-4",
          state: "truncated",
          stop_reason: "max_tokens",
          occurred_at: 1700000600,
        },
        unpersisted_partial_segments: [
          {
            segment_id: "seg-1",
            status: "sealed",
            markdown: "Short output cut off by max_tokens",
            updated_at: 1700000599,
          },
        ],
      })
    );
    expect(maxTokensNoCap.lastOutcome?.state).toBe("truncated");
    expect(maxTokensNoCap.truncated).toBe(false);
  });

  it("resets liveRevision=0 on fresh zero-revision RPC even when runtime_active=true (idle and disk-preserved error)", () => {
    // Mid-turn waiting_input state at liveRevision=8 with active segment and pending interaction.
    let state = applyLiveUpdateEvent(
      createInitialLiveProjectionState("idle"),
      makeLiveUpdate({
        live_revision: 7,
        status: "running",
        turn_id: "turn-1",
        live_segments: [
          {
            segment_id: "seg-1",
            status: "streaming",
            markdown: "In-flight prose before restart",
            updated_at: 1700000100,
          },
        ],
      })
    );
    state = applyInteractionRequestedEvent(state, {
      ...makeInteraction("int-mid-turn"),
      live_revision: 8,
      status: "waiting_input",
    } as InteractionRequestedEvent);
    expect(state.liveRevision).toBe(8);
    expect(state.status).toBe("waiting_input");
    expect(state.pendingInteractions).toHaveLength(1);
    expect(state.segments).toHaveLength(1);

    // Stale RPC (rpcEpoch !== currentEpoch) with omitted live_revision and runtime_active=true is still dropped.
    const idleRestartPayload = makeLiveState({
      status: "idle",
      config: { ...baseConfig, runtime_active: true },
      pending_interactions: [],
    });
    expect(isLiveStateRPCFresh(state, idleRestartPayload, 1, 2)).toBe(false);
    expect(applyLiveStateRPC(state, idleRestartPayload, 1, 2)).toBe(state);

    // Fresh RPC (rpcEpoch === currentEpoch) with omitted live_revision and runtime_active=true resets liveRevision=0.
    expect(isLiveStateRPCFresh(state, idleRestartPayload, 2, 2)).toBe(true);
    const recoveredIdle = applyLiveStateRPC(state, idleRestartPayload, 2, 2);
    expect(recoveredIdle.liveRevision).toBe(0);
    expect(recoveredIdle.status).toBe("idle");
    expect(recoveredIdle.segments).toHaveLength(0);
    expect(recoveredIdle.pendingInteractions).toHaveLength(0);
    expect(recoveredIdle.activity).toBeNull();

    // Fresh zero-revision RPC with runtime_active=true and disk-preserved error also resets liveRevision=0.
    const errorRestartPayload = makeLiveState({
      status: "error",
      config: { ...baseConfig, runtime_active: true },
      pending_interactions: [],
      last_error: "Process terminated unexpectedly",
      last_error_at: 1700000250,
    });
    expect(isLiveStateRPCFresh(state, errorRestartPayload, 2, 2)).toBe(true);
    const recoveredErr = applyLiveStateRPC(state, errorRestartPayload, 2, 2);
    expect(recoveredErr.liveRevision).toBe(0);
    expect(recoveredErr.status).toBe("error");
    expect(recoveredErr.segments).toHaveLength(0);
    expect(recoveredErr.pendingInteractions).toHaveLength(0);
    expect(recoveredErr.lastError?.message).toBe("Process terminated unexpectedly");
    expect(recoveredErr.lastError?.at).toBe(1700000250);
  });

  it("accepts fresh lower-revision get_session_live_state RPC when turn_id or last_outcome.turn_id changed after restart", () => {
    const midTurn = applyLiveUpdateEvent(
      createInitialLiveProjectionState("idle"),
      makeLiveUpdate({
        live_revision: 20,
        status: "running",
        turn_id: "turn-1",
        turn_base_seq: 4,
        live_segments: [
          {
            segment_id: "seg-old",
            status: "streaming",
            markdown: "Old turn stream",
            updated_at: 1700000100,
          },
        ],
      })
    );
    expect(midTurn.liveRevision).toBe(20);
    expect(midTurn.turnId).toBe("turn-1");

    // Lower revision for the SAME turn_id is still dropped even when rpcEpoch === currentEpoch.
    const sameTurnStale = makeLiveState({
      live_revision: 2,
      status: "running",
      turn_id: "turn-1",
    });
    expect(isLiveStateRPCFresh(midTurn, sameTurnStale, 3, 3)).toBe(false);
    expect(applyLiveStateRPC(midTurn, sameTurnStale, 3, 3)).toBe(midTurn);

    // Lower revision for a NEW turn_id is dropped if rpcEpoch !== currentEpoch (raced with newer WS event).
    const newTurnPayload = makeLiveState({
      live_revision: 2,
      status: "running",
      turn_id: "turn-2",
      live_segments: [
        {
          segment_id: "seg-new",
          status: "streaming",
          markdown: "New turn after restart",
          updated_at: 1700000500,
        },
      ],
      activity: { phase: "streaming", label: "Responding...", updated_at: 1700000500 },
    });
    expect(isLiveStateRPCFresh(midTurn, newTurnPayload, 2, 3)).toBe(false);
    expect(applyLiveStateRPC(midTurn, newTurnPayload, 2, 3)).toBe(midTurn);

    // Fresh (rpcEpoch === currentEpoch) lower-revision snapshot with new payload.turn_id recovers and resets liveRevision.
    expect(isLiveStateRPCFresh(midTurn, newTurnPayload, 3, 3)).toBe(true);
    const recoveredNewTurn = applyLiveStateRPC(midTurn, newTurnPayload, 3, 3);
    expect(recoveredNewTurn.liveRevision).toBe(2);
    expect(recoveredNewTurn.status).toBe("running");
    expect(recoveredNewTurn.turnId).toBe("turn-2");
    expect(recoveredNewTurn.turnBaseSeq).toBe(0);
    expect(recoveredNewTurn.segments).toHaveLength(1);
    expect(recoveredNewTurn.segments[0].markdown).toBe("New turn after restart");

    // Also recovers when turn_id is carried only in last_outcome.turn_id (e.g. post-restart completed turn).
    const newOutcomeTurnPayload = makeLiveState({
      live_revision: 3,
      status: "idle",
      last_outcome: {
        turn_id: "turn-3",
        state: "completed",
        occurred_at: 1700000600,
      },
    });
    expect(isLiveStateRPCFresh(midTurn, newOutcomeTurnPayload, 3, 3)).toBe(true);
    const recoveredOutcome = applyLiveStateRPC(midTurn, newOutcomeTurnPayload, 3, 3);
    expect(recoveredOutcome.liveRevision).toBe(3);
    expect(recoveredOutcome.status).toBe("idle");
    expect(recoveredOutcome.turnId).toBe("turn-3");
  });

  it("applyOptimisticAbort enters cancelling from running/waiting_input but never regresses terminal states", () => {
    const running = applyLiveUpdateEvent(
      createInitialLiveProjectionState("idle"),
      makeLiveUpdate({
        live_revision: 5,
        status: "running",
        turn_id: "turn-1",
        live_segments: [
          {
            segment_id: "seg-1",
            status: "streaming",
            markdown: "Working...",
            updated_at: 1700000100,
          },
        ],
      })
    );
    const cancellingFromRunning = applyOptimisticAbort(running);
    expect(cancellingFromRunning.status).toBe("cancelling");
    expect(cancellingFromRunning.hasLiveStatus).toBe(true);
    expect(cancellingFromRunning.segments).toHaveLength(0);
    expect(cancellingFromRunning.activity).toBeNull();

    const waiting = applyInteractionRequestedEvent(running, {
      ...makeInteraction("int-wait"),
      live_revision: 6,
      status: "waiting_input",
    } as InteractionRequestedEvent);
    const cancellingFromWaiting = applyOptimisticAbort(waiting);
    expect(cancellingFromWaiting.status).toBe("cancelling");
    expect(cancellingFromWaiting.hasLiveStatus).toBe(true);
    expect(cancellingFromWaiting.pendingInteractions).toHaveLength(0);

    // Fast-cancel race: WS idle completion arrived (live_revision=7) before abort_session RPC resolved.
    const completedIdle = applyLiveUpdateEvent(
      running,
      makeLiveUpdate({
        live_revision: 7,
        status: "idle",
        reset_stream: true,
        outcome: { turn_id: "turn-1", state: "cancelled", occurred_at: 1700000120 },
      })
    );
    expect(completedIdle.status).toBe("idle");
    expect(applyOptimisticAbort(completedIdle)).toBe(completedIdle);

    // Terminal error and background_running states must also never regress to cancelling.
    const terminalError = applyLiveUpdateEvent(
      running,
      makeLiveUpdate({
        live_revision: 8,
        status: "error",
        reset_stream: true,
        activity: { phase: "error", label: "Failed", updated_at: 1700000130 },
        outcome: { turn_id: "turn-1", state: "error", error: "Failed", occurred_at: 1700000130 },
      })
    );
    expect(applyOptimisticAbort(terminalError)).toBe(terminalError);

    const terminalBg = applyLiveUpdateEvent(
      running,
      makeLiveUpdate({
        live_revision: 9,
        status: "background_running",
        reset_stream: true,
      })
    );
    expect(applyOptimisticAbort(terminalBg)).toBe(terminalBg);
  });
});
