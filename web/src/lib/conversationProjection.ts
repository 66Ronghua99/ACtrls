import type {
  ContentMessage,
  InteractionRequestedEvent,
  InteractionResolvedEvent,
  LiveActivity,
  LiveSegment,
  PendingInteraction,
  SessionLiveState,
  SessionLiveUpdateEvent,
  TurnOutcome,
} from "@hydra/protocol";

export type LiveProjectionStatus =
  | "idle"
  | "running"
  | "waiting_input"
  | "cancelling"
  | "background_running"
  | "error";

export interface LiveProjectionError {
  message: string;
  at?: number;
}

export interface LiveProjectionState {
  liveRevision: number;
  hasLiveStatus: boolean;
  status: LiveProjectionStatus | string;
  turnId: string;
  turnBaseSeq: number;
  segments: LiveSegment[];
  unpersistedPartialSegments: LiveSegment[];
  activity: LiveActivity | null;
  pendingInteractions: PendingInteraction[];
  truncated: boolean;
  degraded: boolean;
  degradedReason: string;
  lastOutcome: TurnOutcome | null;
  lastError: LiveProjectionError | null;
}

export function createInitialLiveProjectionState(
  initialStatus: LiveProjectionStatus | string = "idle"
): LiveProjectionState {
  return {
    liveRevision: 0,
    hasLiveStatus: false,
    status: initialStatus,
    turnId: "",
    turnBaseSeq: 0,
    segments: [],
    unpersistedPartialSegments: [],
    activity: null,
    pendingInteractions: [],
    truncated: false,
    degraded: false,
    degradedReason: "",
    lastOutcome: null,
    lastError: null,
  };
}

export function isAbnormalOutcome(outcome: TurnOutcome | null | undefined): boolean {
  if (!outcome) return false;
  return (
    outcome.state === "error" ||
    outcome.state === "interrupted" ||
    outcome.state === "truncated" ||
    outcome.stop_reason === "cancel_timeout"
  );
}

export function isTerminalProjectionStatus(status: string): boolean {
  return status === "idle" || status === "error" || status === "background_running";
}

function activityPhaseToStatus(phase?: LiveActivity["phase"]): LiveProjectionStatus | undefined {
  switch (phase) {
    case "idle":
      return "idle";
    case "error":
      return "error";
    case "waiting_input":
      return "waiting_input";
    case "thinking":
    case "tool":
    case "streaming":
    case "retrying":
      return "running";
    default:
      return undefined;
  }
}

function sealStreamingSegments(segments: LiveSegment[]): LiveSegment[] {
  let changed = false;
  const next = segments.map((seg) => {
    if (seg.status === "streaming") {
      changed = true;
      return { ...seg, status: "sealed" as const };
    }
    return seg;
  });
  return changed ? next : segments;
}

function normalizeSegmentList(segments: LiveSegment[], forceSealed: boolean): LiveSegment[] {
  return segments
    .filter((seg) => Boolean(seg && typeof seg.markdown === "string"))
    .map((seg, idx) => ({
      segment_id: seg.segment_id || `seg-${idx + 1}`,
      status: forceSealed || seg.status === "sealed" ? ("sealed" as const) : ("streaming" as const),
      markdown: seg.markdown,
      ...(seg.truncated ? { truncated: true } : {}),
      updated_at: typeof seg.updated_at === "number" ? seg.updated_at : 0,
    }));
}

function synthesizeLegacySegment(
  markdown: string,
  status: string,
  truncated: boolean,
  updatedAt: number
): LiveSegment[] {
  if (!markdown) return [];
  return [
    {
      segment_id: "legacy-stream",
      status: status === "running" ? "streaming" : "sealed",
      markdown,
      ...(truncated ? { truncated: true } : {}),
      updated_at: updatedAt,
    },
  ];
}

function hasRevision(rev: number | undefined): rev is number {
  return typeof rev === "number" && Number.isFinite(rev);
}

/**
 * Returns true when a `get_session_live_state` RPC response is fresh enough to apply
 * to `state` (and update `lastSignalAtSec` in `SessionChatView`).
 *
 * Freshness rules:
 * - When `payload.live_revision` is present:
 *   - Accept if `payload.live_revision >= state.liveRevision`.
 *   - Also accept a lower revision when `rpcEpoch === currentEpoch` and a non-empty
 *     payload `turn_id` (`payload.turn_id || payload.last_outcome?.turn_id`) differs
 *     from a non-empty `state.turnId` (post-restart/reap new turn).
 * - When `payload.live_revision` is omitted (0 with Go `omitempty` or legacy daemon):
 *   - Accept whenever `rpcEpoch === currentEpoch` (resets `liveRevision` to 0 for
 *     both `runtime_active=false` and `runtime_active=true` post-restart snapshots;
 *     in-flight RPCs racing with WS events fail `rpcEpoch === currentEpoch`).
 */
export function isLiveStateRPCFresh(
  state: Pick<LiveProjectionState, "liveRevision" | "turnId">,
  payload: Pick<SessionLiveState, "live_revision" | "turn_id" | "last_outcome">,
  rpcEpoch: number,
  currentEpoch: number
): boolean {
  if (hasRevision(payload.live_revision)) {
    if (payload.live_revision >= state.liveRevision) {
      return true;
    }
    const payloadTurnId = payload.turn_id || payload.last_outcome?.turn_id || "";
    return (
      rpcEpoch === currentEpoch &&
      Boolean(payloadTurnId) &&
      Boolean(state.turnId) &&
      payloadTurnId !== state.turnId
    );
  }
  return rpcEpoch === currentEpoch;
}

/**
 * Applies a `get_session_live_state` RPC response to the live projection state.
 * Uses `isLiveStateRPCFresh` so freshness rules stay in sync with `SessionChatView`.
 */
export function applyLiveStateRPC(
  state: LiveProjectionState,
  payload: SessionLiveState,
  rpcEpoch: number,
  currentEpoch: number
): LiveProjectionState {
  if (!isLiveStateRPCFresh(state, payload, rpcEpoch, currentEpoch)) {
    return state;
  }

  const nextRevision = hasRevision(payload.live_revision) ? payload.live_revision : 0;

  const nextStatus: string =
    payload.status || activityPhaseToStatus(payload.activity?.phase) || state.status;

  const forceSealed = nextStatus !== "running";
  let nextSegments: LiveSegment[];
  if (Array.isArray(payload.live_segments)) {
    nextSegments =
      nextStatus === "idle" || nextStatus === "error" || nextStatus === "cancelling"
        ? []
        : normalizeSegmentList(payload.live_segments, forceSealed);
  } else if (
    typeof payload.streaming_markdown === "string" &&
    payload.streaming_markdown.length > 0 &&
    nextStatus !== "idle" &&
    nextStatus !== "error" &&
    nextStatus !== "cancelling"
  ) {
    nextSegments = synthesizeLegacySegment(
      payload.streaming_markdown,
      nextStatus,
      Boolean(payload.stream_truncated),
      payload.activity?.updated_at ?? 0
    );
  } else {
    nextSegments = [];
  }

  const nextUnpersisted = Array.isArray(payload.unpersisted_partial_segments)
    ? normalizeSegmentList(payload.unpersisted_partial_segments, true)
    : [];

  const act = payload.activity ?? null;
  const nextActivity =
    act && act.phase !== "idle" && act.phase !== "error" ? act : null;

  const rawOutcome = payload.last_outcome ?? null;
  const isDismissedErrorSnapshot =
    payload.status === "idle" &&
    !payload.last_error &&
    act?.phase !== "error" &&
    (rawOutcome?.state === "error" || rawOutcome?.state === "interrupted");
  const nextOutcome = isDismissedErrorSnapshot ? null : rawOutcome;
  let nextError: LiveProjectionError | null = null;
  if (act?.phase === "error") {
    nextError = {
      message: payload.last_error || nextOutcome?.error || act.label || "Agent turn failed",
      at: payload.last_error_at || nextOutcome?.occurred_at || act.updated_at,
    };
  } else if (payload.last_error) {
    nextError = {
      message: payload.last_error,
      at: payload.last_error_at || nextOutcome?.occurred_at,
    };
  } else if (nextOutcome && isAbnormalOutcome(nextOutcome) && nextOutcome.error) {
    nextError = {
      message: nextOutcome.error,
      at: nextOutcome.occurred_at,
    };
  }

  const nextTruncated =
    Boolean(payload.stream_truncated) ||
    nextSegments.some((s) => Boolean(s.truncated)) ||
    nextUnpersisted.some((s) => Boolean(s.truncated));
  const nextDegraded = Boolean(payload.stream_degraded);
  const nextDegradedReason = nextDegraded ? (payload.stream_degraded_reason ?? "") : "";
  const nextTurnId = payload.turn_id ?? nextOutcome?.turn_id ?? "";
  const nextTurnBaseSeq =
    typeof payload.turn_base_seq === "number" && payload.turn_base_seq > 0
      ? payload.turn_base_seq
      : !nextTurnId || nextTurnId === state.turnId
        ? state.turnBaseSeq
        : 0;

  return {
    liveRevision: nextRevision,
    hasLiveStatus: Boolean(payload.status || payload.activity?.phase),
    status: nextStatus,
    turnId: nextTurnId,
    turnBaseSeq: nextTurnBaseSeq,
    segments: nextSegments,
    unpersistedPartialSegments: nextUnpersisted,
    activity: nextActivity,
    pendingInteractions: Array.isArray(payload.pending_interactions)
      ? payload.pending_interactions
      : [],
    truncated: nextTruncated,
    degraded: nextDegraded,
    degradedReason: nextDegradedReason,
    lastOutcome: nextOutcome,
    lastError: nextError,
  };
}

/**
 * Applies a real-time `session.live_update` WebSocket event to the live projection state.
 * Drops out-of-order events with `ev.live_revision < state.liveRevision`.
 */
export function applyLiveUpdateEvent(
  state: LiveProjectionState,
  ev: SessionLiveUpdateEvent
): LiveProjectionState {
  const isRestartedNewTurn =
    isTerminalProjectionStatus(state.status) &&
    ev.status === "running" &&
    (Boolean(ev.reset_stream) || (Boolean(ev.turn_id) && ev.turn_id !== state.turnId));

  if (
    hasRevision(ev.live_revision) &&
    ev.live_revision < state.liveRevision &&
    !isRestartedNewTurn
  ) {
    return state;
  }

  const nextRevision = hasRevision(ev.live_revision)
    ? isRestartedNewTurn
      ? ev.live_revision
      : Math.max(state.liveRevision, ev.live_revision)
    : state.liveRevision;

  const isDismissBroadcast =
    ev.status === "idle" && ev.activity?.phase === "idle" && !ev.reset_stream;

  const inferredStatus = ev.status || activityPhaseToStatus(ev.activity?.phase);
  const nextStatus: string = inferredStatus || state.status;
  const isNewTurn =
    isRestartedNewTurn ||
    Boolean(ev.turn_id && state.turnId && ev.turn_id !== state.turnId) ||
    (Boolean(ev.reset_stream) && nextStatus === "running");

  const nextTurnId =
    ev.turn_id !== undefined ? ev.turn_id : (ev.outcome?.turn_id ?? state.turnId);
  const nextTurnBaseSeq =
    typeof ev.turn_base_seq === "number" && ev.turn_base_seq > 0
      ? ev.turn_base_seq
      : isNewTurn
        ? 0
        : state.turnBaseSeq;

  const forceSealed = nextStatus !== "running";
  let nextSegments: LiveSegment[];
  if (ev.reset_stream) {
    nextSegments = [];
  } else if (Array.isArray(ev.live_segments)) {
    nextSegments =
      nextStatus === "idle" || nextStatus === "error" || nextStatus === "cancelling"
        ? []
        : normalizeSegmentList(ev.live_segments, forceSealed);
  } else if (typeof ev.streaming_markdown === "string") {
    nextSegments =
      nextStatus === "idle" || nextStatus === "error" || nextStatus === "cancelling"
        ? []
        : synthesizeLegacySegment(
            ev.streaming_markdown,
            nextStatus,
            Boolean(ev.stream_truncated ?? state.truncated),
            ev.activity?.updated_at ?? 0
          );
  } else if (
    nextStatus === "idle" ||
    nextStatus === "error" ||
    nextStatus === "cancelling" ||
    nextStatus === "background_running"
  ) {
    nextSegments = [];
  } else if (nextStatus === "waiting_input") {
    nextSegments = sealStreamingSegments(state.segments);
  } else {
    nextSegments = state.segments;
  }

  let nextUnpersisted: LiveSegment[];
  if (isDismissBroadcast) {
    nextUnpersisted = [];
  } else if (Array.isArray(ev.unpersisted_partial_segments)) {
    nextUnpersisted = normalizeSegmentList(ev.unpersisted_partial_segments, true);
  } else if (
    nextStatus === "running" ||
    nextStatus === "waiting_input" ||
    isNewTurn ||
    (ev.outcome && !isAbnormalOutcome(ev.outcome))
  ) {
    nextUnpersisted = [];
  } else {
    nextUnpersisted = state.unpersistedPartialSegments;
  }

  let nextActivity: LiveActivity | null;
  if (ev.activity) {
    nextActivity =
      ev.activity.phase === "idle" || ev.activity.phase === "error" ? null : ev.activity;
  } else if (
    nextStatus === "idle" ||
    nextStatus === "error" ||
    nextStatus === "cancelling" ||
    nextStatus === "background_running"
  ) {
    nextActivity = null;
  } else {
    nextActivity = state.activity;
  }

  const nextPendingInteractions =
    nextStatus === "idle" || nextStatus === "error" || nextStatus === "cancelling"
      ? []
      : state.pendingInteractions;

  const nextOutcome = isDismissBroadcast
    ? null
    : ev.outcome !== undefined
      ? ev.outcome
      : nextStatus === "running" || nextStatus === "waiting_input" || isNewTurn
        ? null
        : state.lastOutcome;

  let nextError: LiveProjectionError | null;
  if (isDismissBroadcast) {
    nextError = null;
  } else if (ev.activity?.phase === "error") {
    nextError = {
      message: ev.outcome?.error || ev.activity.label || "Agent turn failed",
      at: ev.outcome?.occurred_at || ev.activity.updated_at || Math.floor(Date.now() / 1000),
    };
  } else if (ev.outcome && isAbnormalOutcome(ev.outcome) && ev.outcome.error) {
    nextError = {
      message: ev.outcome.error,
      at: ev.outcome.occurred_at,
    };
  } else if (
    nextStatus === "running" ||
    nextStatus === "waiting_input" ||
    (nextStatus === "idle" && !isAbnormalOutcome(nextOutcome))
  ) {
    nextError = null;
  } else {
    nextError = state.lastError;
  }

  let nextTruncated: boolean;
  if (isDismissBroadcast) {
    nextTruncated = false;
  } else if (ev.stream_truncated !== undefined) {
    nextTruncated = Boolean(ev.stream_truncated);
  } else if (isNewTurn) {
    nextTruncated = nextSegments.some((s) => Boolean(s.truncated));
  } else if (ev.reset_stream || nextStatus === "idle" || nextStatus === "error") {
    nextTruncated = nextUnpersisted.some((s) => Boolean(s.truncated));
  } else {
    nextTruncated = state.truncated || nextSegments.some((s) => Boolean(s.truncated));
  }

  let nextDegraded: boolean;
  if (ev.stream_degraded !== undefined) {
    nextDegraded = Boolean(ev.stream_degraded);
  } else if (ev.reset_stream || isNewTurn || nextStatus === "idle" || nextStatus === "error") {
    nextDegraded = false;
  } else {
    nextDegraded = state.degraded;
  }

  const nextDegradedReason =
    ev.stream_degraded_reason !== undefined
      ? nextDegraded
        ? ev.stream_degraded_reason
        : ""
      : nextDegraded
        ? state.degradedReason
        : "";

  return {
    liveRevision: nextRevision,
    hasLiveStatus: state.hasLiveStatus || Boolean(inferredStatus),
    status: nextStatus,
    turnId: nextTurnId,
    turnBaseSeq: nextTurnBaseSeq,
    segments: nextSegments,
    unpersistedPartialSegments: nextUnpersisted,
    activity: nextActivity,
    pendingInteractions: nextPendingInteractions,
    truncated: nextTruncated,
    degraded: nextDegraded,
    degradedReason: nextDegradedReason,
    lastOutcome: nextOutcome,
    lastError: nextError,
  };
}

/**
 * Applies a `session.interaction_requested` event.
 * Seals any in-flight `streaming` segment locally so the UI stops spinning while waiting for input.
 */
export function applyInteractionRequestedEvent(
  state: LiveProjectionState,
  ev: InteractionRequestedEvent
): LiveProjectionState {
  if (hasRevision(ev.live_revision) && ev.live_revision < state.liveRevision) {
    return state;
  }

  const nextRevision = hasRevision(ev.live_revision)
    ? Math.max(state.liveRevision, ev.live_revision)
    : state.liveRevision;

  const existingIdx = state.pendingInteractions.findIndex(
    (x) => x.interaction_id === ev.interaction_id
  );
  const nextInteractions =
    existingIdx >= 0
      ? state.pendingInteractions.map((x, idx) => (idx === existingIdx ? ev : x))
      : [...state.pendingInteractions, ev];

  return {
    ...state,
    liveRevision: nextRevision,
    hasLiveStatus: true,
    status: ev.status || "waiting_input",
    segments: sealStreamingSegments(state.segments),
    pendingInteractions: nextInteractions,
    activity: {
      phase: "waiting_input",
      label: "Waiting for your response",
      updated_at: ev.created_at || Math.floor(Date.now() / 1000),
    },
    lastError: null,
  };
}

/**
 * Applies a `session.interaction_resolved` event.
 * Filters out the resolved interaction and smoothly transitions out of `waiting_input` when the last one resolves.
 */
export function applyInteractionResolvedEvent(
  state: LiveProjectionState,
  ev: InteractionResolvedEvent
): LiveProjectionState {
  if (hasRevision(ev.live_revision) && ev.live_revision < state.liveRevision) {
    return state;
  }

  const nextRevision = hasRevision(ev.live_revision)
    ? Math.max(state.liveRevision, ev.live_revision)
    : state.liveRevision;

  const remaining = state.pendingInteractions.filter(
    (x) => x.interaction_id !== ev.interaction_id
  );

  const nextStatus =
    ev.status ||
    (remaining.length > 0
      ? "waiting_input"
      : state.status === "waiting_input"
        ? "running"
        : state.status);

  let nextActivity = state.activity;
  if (remaining.length === 0) {
    if (nextStatus === "idle" || nextStatus === "error" || nextStatus === "cancelling") {
      nextActivity = null;
    } else if (state.activity?.phase === "waiting_input") {
      nextActivity = {
        phase: "thinking",
        label: "Working...",
        updated_at: Math.floor(Date.now() / 1000),
      };
    }
  }

  return {
    ...state,
    liveRevision: nextRevision,
    hasLiveStatus: true,
    status: nextStatus,
    pendingInteractions: remaining,
    activity: nextActivity,
  };
}

/**
 * Optimistically removes a responded interaction locally right after `respond_interaction` succeeds.
 */
export function applyOptimisticInteractionResolved(
  state: LiveProjectionState,
  interactionId: string
): LiveProjectionState {
  return applyInteractionResolvedEvent(state, {
    machine_id: "",
    agent_type: "",
    session_id: "",
    interaction_id: interactionId,
  });
}

/**
 * Optimistically clears active live stream/interactions right after `abort_session` succeeds.
 * Never regresses an already-terminal projection status (`idle`, `error`, `background_running`)
 * back to `cancelling` if a fast-cancel WS completion arrived before the RPC resolved.
 */
export function applyOptimisticAbort(state: LiveProjectionState): LiveProjectionState {
  if (isTerminalProjectionStatus(state.status)) {
    return state;
  }
  return {
    ...state,
    hasLiveStatus: true,
    status: "cancelling",
    segments: [],
    activity: null,
    pendingInteractions: [],
  };
}

/**
 * Optimistically clears terminal error / outcome / unpersisted partial segments on Dismiss.
 */
export function applyDismissError(state: LiveProjectionState): LiveProjectionState {
  return {
    ...state,
    hasLiveStatus: state.status === "error" ? true : state.hasLiveStatus,
    status: state.status === "error" ? "idle" : state.status,
    lastError: null,
    lastOutcome: null,
    unpersistedPartialSegments: [],
    truncated: false,
    degraded: false,
    degradedReason: "",
  };
}

/**
 * Synchronizes summary-level status from `session.updated` when no monotonic `live_revision`
 * stream is governing this session (e.g. legacy backend, tmux/managed session, or before first live event).
 */
export function reconcileSummaryStatus(
  state: LiveProjectionState,
  summaryStatus: string
): LiveProjectionState {
  if (state.liveRevision > 0) {
    return state;
  }
  if (state.status === summaryStatus && !state.hasLiveStatus) {
    return state;
  }
  const clearing = summaryStatus === "idle" || summaryStatus === "error";
  return {
    ...state,
    hasLiveStatus: false,
    status: summaryStatus,
    ...(clearing
      ? {
          segments: [],
          activity: null,
          ...(summaryStatus === "idle" ? { lastError: null } : {}),
        }
      : summaryStatus === "running"
        ? { lastError: null }
        : {}),
  };
}

/**
 * Returns true ONLY when the segment is actively streaming AND the session is in `running` state.
 * Never returns true in `waiting_input`, `cancelling`, `background_running`, `idle`, or `error`.
 */
export function isSegmentActivelyStreaming(
  state: Pick<LiveProjectionState, "status">,
  seg: Pick<LiveSegment, "status">
): boolean {
  return seg.status === "streaming" && state.status === "running";
}

/**
 * Returns true if persisted `messages` already contains a non-pending assistant message
 * for the current turn, meaning the transcript has taken over from live/unpersisted output.
 *
 * When `turnBaseSeq > 0`, matches any non-pending assistant message with `seq > turnBaseSeq`.
 * When `turnBaseSeq <= 0` (omitted by server on post-turn snapshots), matches only if a
 * non-pending assistant message matches `turnId` (when both are non-empty) OR appears
 * strictly after the last non-pending user message in `messages`.
 */
export function hasPersistedTurnAssistantMessage(
  messages: readonly ContentMessage[],
  turnBaseSeq: number,
  turnId?: string
): boolean {
  if (turnBaseSeq > 0) {
    for (let i = messages.length - 1; i >= 0; i -= 1) {
      const m = messages[i];
      if (m.role === "assistant" && !m.pending && m.seq > turnBaseSeq) {
        return true;
      }
    }
    return false;
  }

  let lastUserIdx = -1;
  for (let i = messages.length - 1; i >= 0; i -= 1) {
    const m = messages[i];
    if (m.role === "user" && !m.pending) {
      lastUserIdx = i;
      break;
    }
  }

  for (let i = messages.length - 1; i >= 0; i -= 1) {
    const m = messages[i];
    if (m.role !== "assistant" || m.pending) continue;
    if (turnId && m.turn_id) {
      if (m.turn_id === turnId) {
        return true;
      }
      continue;
    }
    if (i > lastUserIdx) {
      return true;
    }
  }
  return false;
}

/**
 * Selects the clean list of live segments to render after persisted `messages`:
 * - During active turns (`running` | `waiting_input`): returns non-empty `state.segments`.
 * - On terminal abnormal turns (`max_tokens`, `refusal`, `error`, `interrupted`, etc.):
 *   returns `state.unpersistedPartialSegments` (always sealed) ONLY if `messages` has no
 *   persisted assistant message for that turn (preventing duplication once transcript catches up).
 */
export function selectDisplayTail(
  messages: readonly ContentMessage[],
  state: LiveProjectionState
): LiveSegment[] {
  if (state.status === "running" || state.status === "waiting_input") {
    return state.segments.filter((seg) => seg.markdown.length > 0);
  }
  if (
    state.unpersistedPartialSegments.length > 0 &&
    (isAbnormalOutcome(state.lastOutcome) || state.status === "error") &&
    !hasPersistedTurnAssistantMessage(messages, state.turnBaseSeq, state.turnId)
  ) {
    return state.unpersistedPartialSegments
      .filter((seg) => seg.markdown.length > 0)
      .map((seg) => (seg.status === "sealed" ? seg : { ...seg, status: "sealed" as const }));
  }
  return [];
}
