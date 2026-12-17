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
    expect(aborted.pendingInteractions).toHaveLength(0);
    expect(aborted.segments).toHaveLength(0);
  });
});
