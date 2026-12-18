import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type {
  ContentMessage,
  InteractionRequestedEvent,
  InteractionResolvedEvent,
  SessionConfigState,
  SessionLiveState,
  SessionLiveUpdateEvent,
} from "@hydra/protocol";
import {
  computeAutoMarkReadSeq,
  LiveStreamTail,
  projectSummaryStatus,
} from "./SessionChatView.js";
import { StatusIndicator } from "../components/AgentBadge.js";
import { SessionAlertBanners } from "../components/SessionAlertBanners.js";
import { InteractionCard } from "../components/InteractionCard.js";
import {
  applyInteractionRequestedEvent,
  applyInteractionResolvedEvent,
  applyLiveStateRPC,
  applyLiveUpdateEvent,
  applyOptimisticAbort,
  createInitialLiveProjectionState,
  isAbnormalOutcome,
  isLiveStateRPCFresh,
  selectDisplayTail,
} from "../lib/conversationProjection.js";

const mockConfig: SessionConfigState = {
  permission_mode: "default",
  allow_full_access: true,
  available_models: [],
  runtime_active: true,
};

function renderProjectedConversation(
  messages: ContentMessage[],
  projection: ReturnType<typeof createInitialLiveProjectionState>
): string {
  const displayTail = selectDisplayTail(messages, projection);
  const isActiveTurn =
    projection.status === "running" ||
    projection.status === "waiting_input" ||
    projection.status === "cancelling" ||
    projection.pendingInteractions.length > 0;
  const showTerminalError =
    !isActiveTurn &&
    (projection.status === "error" ||
      Boolean(projection.lastError?.message) ||
      isAbnormalOutcome(projection.lastOutcome));
  const errorMessage =
    projection.lastError?.message || projection.lastOutcome?.error || "";

  return renderToStaticMarkup(
    <div>
      {messages.map((m) => (
        <div key={m.seq} data-testid={`persisted-msg-${m.seq}`}>
          {m.markdown}
        </div>
      ))}
      <LiveStreamTail
        segments={displayTail}
        projection={projection}
        isActiveTurn={isActiveTurn}
        projectPath="/tmp/Hydra"
        onOpenFileLink={() => {}}
      />
      <SessionAlertBanners
        showTerminalError={showTerminalError}
        errorMessage={errorMessage}
        errorAt={projection.lastError?.at || projection.lastOutcome?.occurred_at}
        lastOutcome={projection.lastOutcome}
        status={projection.status}
        streamTruncated={projection.truncated}
        streamDegraded={projection.degraded}
        streamDegradedReason={projection.degradedReason}
        onContinue={() => {}}
        onDismissError={() => {}}
        hasPendingInteractions={projection.pendingInteractions.length > 0}
        liveActivity={projection.activity}
        stallState={{ level: "none", silentSec: 0 }}
        abortBusy={false}
        onAbort={() => {}}
      />
      {projection.pendingInteractions.length > 0 && (
        <InteractionCard
          interactions={projection.pendingInteractions}
          submittingId={null}
          onRespond={() => {}}
        />
      )}
    </div>
  );
}

describe("SessionChatView live_revision & segmented streaming projection", () => {
  it("renders sealed Segment A without Streaming... spinner in waiting_input, then spins only Segment B when running, and ignores stale RPCs", () => {
    const persistedBeforeTurn: ContentMessage[] = [
      { seq: 1, role: "user", markdown: "Refactor auth", timestamp: 100, origin: "remote" },
    ];
    let wsEpoch = 0;
    let state = createInitialLiveProjectionState("running");

    // Concurrent get_session_live_state starts at epoch 0 (will resolve late with rev 2).
    const staleRpcEpoch = wsEpoch;
    const staleRpcPayload: SessionLiveState = {
      agent_type: "agy",
      session_id: "sess-1",
      status: "waiting_input",
      config: mockConfig,
      live_revision: 2,
      turn_id: "turn-1",
      turn_base_seq: 1,
      live_segments: [
        {
          segment_id: "seg-a",
          status: "sealed",
          markdown: "Checking repository files first.",
          updated_at: 101,
        },
      ],
      pending_interactions: [
        {
          interaction_id: "int-1",
          machine_id: "m-1",
          agent_type: "agy",
          session_id: "sess-1",
          kind: "approval",
          title: "Run go test",
          options: [{ id: "allow", label: "Allow", scope: "once", style: "primary" }],
          created_at: 102,
        },
      ],
    };

    // Step 1: WS streams Segment A (rev 1) -> spinner shown.
    wsEpoch += 1;
    state = applyLiveUpdateEvent(state, {
      machine_id: "m-1",
      agent_type: "agy",
      session_id: "sess-1",
      live_revision: 1,
      status: "running",
      turn_id: "turn-1",
      turn_base_seq: 1,
      live_segments: [
        {
          segment_id: "seg-a",
          status: "streaming",
          markdown: "Checking repository files first.",
          updated_at: 101,
        },
      ],
    } as SessionLiveUpdateEvent);

    const step1Html = renderProjectedConversation(persistedBeforeTurn, state);
    expect(step1Html).toContain("Checking repository files first.");
    expect(step1Html).toContain('data-testid="live-segment-streaming-indicator"');
    expect(step1Html).toContain("Streaming...");

    // Step 2: WS interaction_requested (rev 2) -> enters waiting_input; Segment A is sealed with ZERO spinner!
    wsEpoch += 1;
    state = applyInteractionRequestedEvent(state, {
      interaction_id: "int-1",
      machine_id: "m-1",
      agent_type: "agy",
      session_id: "sess-1",
      kind: "approval",
      title: "Run go test",
      options: [{ id: "allow", label: "Allow", scope: "once", style: "primary" }],
      created_at: 102,
      live_revision: 2,
      status: "waiting_input",
    } as InteractionRequestedEvent);

    const waitingHtml = renderProjectedConversation(persistedBeforeTurn, state);
    expect(waitingHtml).toContain("Checking repository files first.");
    expect(waitingHtml).toContain('data-segment-status="sealed"');
    expect(waitingHtml).not.toContain('data-testid="live-segment-streaming-indicator"');
    expect(waitingHtml).not.toContain("Streaming...");
    expect(waitingHtml).toContain("Run go test");

    // Step 3: WS interaction_resolved (rev 3) + Segment B streaming (rev 4).
    wsEpoch += 1;
    state = applyInteractionResolvedEvent(state, {
      machine_id: "m-1",
      agent_type: "agy",
      session_id: "sess-1",
      interaction_id: "int-1",
      live_revision: 3,
      status: "running",
    } as InteractionResolvedEvent);
    wsEpoch += 1;
    state = applyLiveUpdateEvent(state, {
      machine_id: "m-1",
      agent_type: "agy",
      session_id: "sess-1",
      live_revision: 4,
      status: "running",
      live_segments: [
        {
          segment_id: "seg-a",
          status: "sealed",
          markdown: "Checking repository files first.",
          updated_at: 101,
        },
        {
          segment_id: "seg-b",
          status: "streaming",
          markdown: "Tests passed, finalizing summary.",
          updated_at: 110,
        },
      ],
    });

    const step3Html = renderProjectedConversation(persistedBeforeTurn, state);
    expect(step3Html).toContain('data-segment-id="seg-a" data-segment-status="sealed"');
    expect(step3Html).toContain('data-segment-id="seg-b" data-segment-status="streaming"');
    // Only Segment B renders Streaming... (count === 1).
    expect((step3Html.match(/Streaming\.\.\./g) ?? []).length).toBe(1);

    // Step 4: Turn completes (rev 5, idle) and read_messages returns persisted assistant message (seq 2).
    wsEpoch += 1;
    state = applyLiveUpdateEvent(state, {
      machine_id: "m-1",
      agent_type: "agy",
      session_id: "sess-1",
      live_revision: 5,
      status: "idle",
      reset_stream: true,
      outcome: { turn_id: "turn-1", state: "completed", occurred_at: 120 },
    });

    // Stale RPC from rev 2 arrives now -> MUST be dropped (does not resurrect waiting_input or duplicate bubble).
    state = applyLiveStateRPC(state, staleRpcPayload, staleRpcEpoch, wsEpoch);

    const persistedAfterTurn: ContentMessage[] = [
      ...persistedBeforeTurn,
      {
        seq: 2,
        role: "assistant",
        markdown: "Checking repository files first.\n\nTests passed, finalizing summary.",
        timestamp: 120,
        origin: "local",
      },
    ];
    const completedHtml = renderProjectedConversation(persistedAfterTurn, state);
    expect(completedHtml).toContain('data-testid="persisted-msg-2"');
    expect(completedHtml).not.toContain('data-testid="live-segment"');
    expect(completedHtml).not.toContain("Run go test");
    expect(completedHtml).not.toContain("Streaming...");
  });

  it("renders TurnOutcome banners for max_tokens and refusal, unpersisted partial output without duplicates, and truncated/degraded/background indicators", () => {
    const baseMessages: ContentMessage[] = [
      { seq: 1, role: "user", markdown: "Generate full spec", timestamp: 100, origin: "remote" },
    ];

    // max_tokens truncated outcome with unpersisted partial output.
    const maxTokensState = applyLiveUpdateEvent(createInitialLiveProjectionState("running"), {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      live_revision: 8,
      status: "idle",
      turn_id: "turn-2",
      turn_base_seq: 1,
      reset_stream: true,
      stream_truncated: true,
      stream_degraded: true,
      stream_degraded_reason: "reconnect_gap",
      outcome: {
        turn_id: "turn-2",
        state: "truncated",
        stop_reason: "max_tokens",
        occurred_at: 1700001000,
      },
      unpersisted_partial_segments: [
        {
          segment_id: "seg-partial",
          status: "sealed",
          markdown: "Partial architecture draft...",
          updated_at: 1700000999,
        },
      ],
    });

    const maxTokensHtml = renderProjectedConversation(baseMessages, maxTokensState);
    expect(maxTokensHtml).toContain("Partial architecture draft...");
    expect(maxTokensHtml).toContain('data-testid="unpersisted-partial-badge"');
    expect(maxTokensHtml).not.toContain("Streaming...");
    expect(maxTokensHtml).toContain('data-testid="session-error-banner"');
    expect(maxTokensHtml).toContain("Response truncated");
    expect(maxTokensHtml).toContain('data-testid="session-outcome-badge"');
    expect(maxTokensHtml).toContain("max_tokens");
    expect(maxTokensHtml).toContain("Continue");
    expect(maxTokensHtml).toContain("Dismiss");
    expect(maxTokensHtml).toContain('data-testid="session-stream-truncated-notice"');
    expect(maxTokensHtml).toContain(
      "Live preview reached 512 KiB cap; full response will load on completion"
    );
    expect(maxTokensHtml).toContain('data-testid="session-stream-degraded-notice"');
    expect(maxTokensHtml).toContain("Live stream re-synced from transcript after reconnect");

    // Once read_messages returns seq 2 (> turn_base_seq 1), unpersisted partial disappears (zero duplicate).
    const withPersistedReply: ContentMessage[] = [
      ...baseMessages,
      {
        seq: 2,
        role: "assistant",
        markdown: "Partial architecture draft...",
        timestamp: 1700001000,
        origin: "local",
      },
    ];
    const dedupedHtml = renderProjectedConversation(withPersistedReply, maxTokensState);
    expect(dedupedHtml).toContain('data-testid="persisted-msg-2"');
    expect(dedupedHtml).not.toContain('data-testid="live-segment"');

    // Refusal TurnOutcome banner.
    const refusalState = applyLiveUpdateEvent(createInitialLiveProjectionState("running"), {
      machine_id: "m-1",
      agent_type: "agy",
      session_id: "sess-1",
      live_revision: 9,
      status: "idle",
      reset_stream: true,
      outcome: {
        turn_id: "turn-3",
        state: "interrupted",
        stop_reason: "refusal",
        error: "Safety policy refusal",
        occurred_at: 1700001100,
      },
    });
    const refusalHtml = renderProjectedConversation(baseMessages, refusalState);
    expect(refusalHtml).toContain('data-testid="session-error-banner"');
    expect(refusalHtml).toContain("Response refused");
    expect(refusalHtml).toContain("refusal");
    expect(refusalHtml).toContain("Safety policy refusal");

    // background_running non-blocking pill.
    const bgState = applyLiveUpdateEvent(createInitialLiveProjectionState("running"), {
      machine_id: "m-1",
      agent_type: "agy",
      session_id: "sess-1",
      live_revision: 10,
      status: "background_running",
      reset_stream: true,
    });
    const bgHtml = renderProjectedConversation(baseMessages, bgState);
    expect(bgHtml).toContain('data-testid="session-background-running-pill"');
    expect(bgHtml).toContain("Background task running...");
    expect(bgHtml).not.toContain('data-testid="session-error-banner"');
  });

  it("renders cancel_timeout badge, hides normal cancelled banner, handles Dismiss broadcast without resurrection, preserves multi-turn partials, recovers after revision restart, and suppresses waiting_input bottom spinner", () => {
    const multiTurnMessages: ContentMessage[] = [
      { seq: 1, role: "user", markdown: "First turn", timestamp: 100, origin: "remote" },
      { seq: 2, role: "assistant", markdown: "First reply", timestamp: 101, origin: "local" },
      { seq: 3, role: "user", markdown: "Second turn", timestamp: 102, origin: "remote" },
    ];

    // 1. cancel_timeout renders SessionAlertBanners with cancel_timeout badge; normal cancelled does not.
    const cancelTimeoutState = applyLiveUpdateEvent(createInitialLiveProjectionState("running"), {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      live_revision: 5,
      status: "idle",
      reset_stream: true,
      outcome: {
        turn_id: "turn-ct",
        state: "cancelled",
        stop_reason: "cancel_timeout",
        occurred_at: 1700002000,
      },
    });
    const cancelTimeoutHtml = renderProjectedConversation(multiTurnMessages, cancelTimeoutState);
    expect(cancelTimeoutHtml).toContain('data-testid="session-error-banner"');
    expect(cancelTimeoutHtml).toContain('data-testid="session-outcome-badge"');
    expect(cancelTimeoutHtml).toContain("cancel_timeout");

    const normalCancelledState = applyLiveUpdateEvent(createInitialLiveProjectionState("running"), {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      live_revision: 6,
      status: "idle",
      reset_stream: true,
      outcome: {
        turn_id: "turn-ok-cancel",
        state: "cancelled",
        stop_reason: "cancelled",
        occurred_at: 1700002005,
      },
    });
    const normalCancelledHtml = renderProjectedConversation(multiTurnMessages, normalCancelledState);
    expect(normalCancelledHtml).not.toContain('data-testid="session-error-banner"');

    // 2. Multi-turn unpersisted partial remains visible when turn_base_seq is omitted, and Dismiss broadcast clears both banner and partial.
    let errWithPartial = applyLiveUpdateEvent(createInitialLiveProjectionState("running"), {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      live_revision: 20,
      status: "error",
      reset_stream: true,
      activity: { phase: "error", label: "Connection reset", updated_at: 1700002100 },
      outcome: {
        turn_id: "turn-2",
        state: "error",
        error: "Connection reset",
        occurred_at: 1700002100,
      },
      unpersisted_partial_segments: [
        {
          segment_id: "seg-p2",
          status: "sealed",
          markdown: "Multi-turn partial output",
          updated_at: 1700002099,
        },
      ],
    });
    const beforeDismissHtml = renderProjectedConversation(multiTurnMessages, errWithPartial);
    expect(beforeDismissHtml).toContain("Multi-turn partial output");
    expect(beforeDismissHtml).toContain('data-testid="session-error-banner"');

    // ClearSessionError broadcast arrives (status=idle, activity.phase=idle, reset_stream omitted, outcome retained).
    const afterDismissBroadcast = applyLiveUpdateEvent(errWithPartial, {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      live_revision: 21,
      status: "idle",
      activity: { phase: "idle", label: "", updated_at: 1700002110 },
      outcome: {
        turn_id: "turn-2",
        state: "error",
        error: "Connection reset",
        occurred_at: 1700002100,
      },
    });
    const afterDismissHtml = renderProjectedConversation(multiTurnMessages, afterDismissBroadcast);
    expect(afterDismissHtml).not.toContain('data-testid="session-error-banner"');
    expect(afterDismissHtml).not.toContain("Multi-turn partial output");

    // 3. Recovery turn restarting at live_revision=1 after rev 21 renders streaming segment and InteractionCard.
    let recovered = applyLiveUpdateEvent(afterDismissBroadcast, {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      live_revision: 1,
      status: "running",
      turn_id: "turn-3",
      reset_stream: true,
    });
    recovered = applyLiveUpdateEvent(recovered, {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      live_revision: 2,
      status: "running",
      turn_id: "turn-3",
      live_segments: [
        {
          segment_id: "seg-rec",
          status: "streaming",
          markdown: "Back online after restart",
          updated_at: 1700002200,
        },
      ],
    });
    recovered = applyInteractionRequestedEvent(recovered, {
      interaction_id: "int-rec",
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      kind: "approval",
      title: "Approve recovered command",
      options: [{ id: "allow", label: "Allow", scope: "once", style: "primary" }],
      created_at: 1700002201,
      live_revision: 3,
      status: "waiting_input",
    } as InteractionRequestedEvent);
    const recoveredHtml = renderProjectedConversation(multiTurnMessages, recovered);
    expect(recoveredHtml).toContain("Back online after restart");
    expect(recoveredHtml).toContain("Approve recovered command");
    expect(recoveredHtml).not.toContain("Streaming...");

    // 4. SessionAlertBanners must not render bottom spinning indicator for waiting_input even before InteractionCard arrives.
    const waitingNoCardHtml = renderToStaticMarkup(
      <SessionAlertBanners
        showTerminalError={false}
        errorMessage=""
        onContinue={() => {}}
        onDismissError={() => {}}
        hasPendingInteractions={false}
        liveActivity={{ phase: "waiting_input", label: "Waiting for your response", updated_at: 100 }}
        stallState={{ level: "none", silentSec: 0 }}
        abortBusy={false}
        onAbort={() => {}}
      />
    );
    expect(waitingNoCardHtml).not.toContain("animate-spin");
    expect(waitingNoCardHtml).not.toContain("Waiting for your response");
  });

  it("recovers UI from mid-turn restart with runtime_active=true, lower-revision new turn_id, and fast-cancel optimistic abort race", () => {
    const baseMessages: ContentMessage[] = [
      { seq: 1, role: "user", markdown: "Run diagnostics", timestamp: 100, origin: "remote" },
    ];

    // 1. Mid-turn waiting_input state with stale bubble + InteractionCard at liveRevision=12.
    let midTurn = applyLiveUpdateEvent(createInitialLiveProjectionState("idle"), {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      live_revision: 11,
      status: "running",
      turn_id: "turn-1",
      live_segments: [
        {
          segment_id: "seg-mid",
          status: "streaming",
          markdown: "Stale pre-restart prose",
          updated_at: 1700003000,
        },
      ],
    });
    midTurn = applyInteractionRequestedEvent(midTurn, {
      interaction_id: "int-mid",
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      kind: "approval",
      title: "Stale pre-restart approval",
      options: [{ id: "allow", label: "Allow", scope: "once", style: "primary" }],
      created_at: 1700003001,
      live_revision: 12,
      status: "waiting_input",
    } as InteractionRequestedEvent);

    const beforeRestartHtml = renderProjectedConversation(baseMessages, midTurn);
    expect(beforeRestartHtml).toContain("Stale pre-restart prose");
    expect(beforeRestartHtml).toContain("Stale pre-restart approval");

    // Reconnect RPC returns fresh zero-revision snapshot with runtime_active=true (ensureOpenSession).
    const idleAfterRestart: SessionLiveState = {
      agent_type: "codex",
      session_id: "sess-1",
      status: "idle",
      config: { ...mockConfig, runtime_active: true },
      pending_interactions: [],
    };
    expect(isLiveStateRPCFresh(midTurn, idleAfterRestart, 5, 5)).toBe(true);
    const recoveredIdle = applyLiveStateRPC(midTurn, idleAfterRestart, 5, 5);
    expect(recoveredIdle.liveRevision).toBe(0);
    const recoveredIdleHtml = renderProjectedConversation(baseMessages, recoveredIdle);
    expect(recoveredIdleHtml).not.toContain("Stale pre-restart prose");
    expect(recoveredIdleHtml).not.toContain("Stale pre-restart approval");

    // Reconnect RPC with disk-preserved error (runtime_active=true, omitted live_revision) renders error banner.
    const errorAfterRestart: SessionLiveState = {
      agent_type: "codex",
      session_id: "sess-1",
      status: "error",
      config: { ...mockConfig, runtime_active: true },
      pending_interactions: [],
      last_error: "Agent crashed on restart",
      last_error_at: 1700003050,
    };
    const recoveredErr = applyLiveStateRPC(midTurn, errorAfterRestart, 5, 5);
    expect(recoveredErr.liveRevision).toBe(0);
    const recoveredErrHtml = renderProjectedConversation(baseMessages, recoveredErr);
    expect(recoveredErrHtml).toContain('data-testid="session-error-banner"');
    expect(recoveredErrHtml).toContain("Agent crashed on restart");
    expect(recoveredErrHtml).not.toContain("Stale pre-restart approval");

    // 2. Reconnect RPC with lower live_revision (2 < 12) and new turn_id="turn-2" renders new turn live bubble.
    const restartedNewTurnRPC: SessionLiveState = {
      agent_type: "codex",
      session_id: "sess-1",
      live_revision: 2,
      status: "running",
      turn_id: "turn-2",
      config: { ...mockConfig, runtime_active: true },
      pending_interactions: [],
      live_segments: [
        {
          segment_id: "seg-t2",
          status: "streaming",
          markdown: "Fresh turn-2 output after restart",
          updated_at: 1700003100,
        },
      ],
      activity: { phase: "streaming", label: "Responding...", updated_at: 1700003100 },
    };
    expect(isLiveStateRPCFresh(midTurn, restartedNewTurnRPC, 5, 5)).toBe(true);
    const recoveredTurn2 = applyLiveStateRPC(midTurn, restartedNewTurnRPC, 5, 5);
    expect(recoveredTurn2.liveRevision).toBe(2);
    const recoveredTurn2Html = renderProjectedConversation(baseMessages, recoveredTurn2);
    expect(recoveredTurn2Html).toContain("Fresh turn-2 output after restart");
    expect(recoveredTurn2Html).not.toContain("Stale pre-restart prose");

    // 3. Fast-cancel optimistic abort race: WS idle completion arrives before abort_session RPC resolves.
    const fastCancelled = applyLiveUpdateEvent(recoveredTurn2, {
      machine_id: "m-1",
      agent_type: "codex",
      session_id: "sess-1",
      live_revision: 4,
      status: "idle",
      reset_stream: true,
      outcome: {
        turn_id: "turn-2",
        state: "cancelled",
        stop_reason: "cancelled",
        occurred_at: 1700003120,
      },
    });
    const afterLateAbortRPC = applyOptimisticAbort(fastCancelled);
    expect(afterLateAbortRPC).toBe(fastCancelled);
    expect(afterLateAbortRPC.status).toBe("idle");
    const afterLateAbortHtml = renderProjectedConversation(baseMessages, afterLateAbortRPC);
    expect(afterLateAbortHtml).not.toContain("Fresh turn-2 output after restart");
    expect(afterLateAbortHtml).not.toContain('data-testid="session-error-banner"');
  });

  it("maps background_running to running status indicator (no Unread flash) and skips auto mark_read while active or stale", () => {
    expect(projectSummaryStatus("background_running")).toBe("running");
    expect(projectSummaryStatus("cancelling")).toBe("running");
    expect(projectSummaryStatus("running")).toBe("running");
    expect(projectSummaryStatus("waiting_input")).toBe("waiting_input");
    expect(projectSummaryStatus("error")).toBe("error");
    expect(projectSummaryStatus("idle")).toBe("idle");

    // Even if summary carries has_unread=true, background_running projects to Running, not Unread.
    const indicatorHtml = renderToStaticMarkup(
      <StatusIndicator
        session={{
          status: projectSummaryStatus("background_running"),
          has_unread: true,
        }}
      />
    );
    expect(indicatorHtml).toContain("Running");
    expect(indicatorHtml).not.toContain("Unread");

    const priorMessages: ContentMessage[] = [
      { seq: 1, role: "user", markdown: "Prompt", timestamp: 100, origin: "remote" },
      { seq: 2, role: "assistant", markdown: "Prior reply", timestamp: 101, origin: "local" },
      { seq: 3, role: "user", markdown: "Follow-up", timestamp: 102, origin: "remote" },
    ];
    const finalMessages: ContentMessage[] = [
      ...priorMessages,
      { seq: 4, role: "assistant", markdown: "Final reply", timestamp: 103, origin: "local" },
    ];

    // Active running / waiting_input / background_running must skip auto mark_read.
    expect(
      computeAutoMarkReadSeq({
        session: { status: "running", has_unread: true, last_content_seq: 4, last_read_seq: 2 },
        summaryStatus: "running",
        messages: finalMessages,
      })
    ).toBeNull();
    expect(
      computeAutoMarkReadSeq({
        session: { status: "idle", has_unread: true, last_content_seq: 4, last_read_seq: 2 },
        summaryStatus: projectSummaryStatus("background_running"),
        messages: finalMessages,
      })
    ).toBeNull();
    expect(
      computeAutoMarkReadSeq({
        session: { status: "waiting_input", has_unread: true, last_content_seq: 4, last_read_seq: 2 },
        summaryStatus: "waiting_input",
        messages: finalMessages,
      })
    ).toBeNull();

    // Even once idle with last_read_seq=2, if loaded messages only have up to user seq=3
    // (assistant seq=4 has not loaded yet), skip premature mark_read(seq=3).
    expect(
      computeAutoMarkReadSeq({
        session: { status: "idle", has_unread: true, last_content_seq: 4, last_read_seq: 2 },
        summaryStatus: "idle",
        messages: priorMessages,
      })
    ).toBeNull();

    // Once idle and final assistant message is loaded, auto mark_read advances cleanly to seq=4.
    expect(
      computeAutoMarkReadSeq({
        session: { status: "idle", has_unread: true, last_content_seq: 4, last_read_seq: 2 },
        summaryStatus: "idle",
        messages: finalMessages,
      })
    ).toBe(4);
  });
});
