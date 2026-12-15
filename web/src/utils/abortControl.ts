import type { SessionLiveUpdateEvent, SessionSummary } from "@actrls/protocol";

export const ABORT_SAFETY_TIMEOUT_MS = 15_000;

export interface AbortState {
  /** Session composite key currently waiting for an abort to finish, or null. */
  sessionKey: string | null;
  /** Value of session.last_user_seq when abort was initiated, to detect a genuinely new user turn. */
  startedLastUserSeq: number | null;
}

export const IDLE_ABORT_STATE: AbortState = {
  sessionKey: null,
  startedLastUserSeq: null,
};

export function isAbortingSession(state: AbortState, sessionKey: string): boolean {
  return state.sessionKey === sessionKey;
}

export function beginAbortState(sessionKey: string, lastUserSeq?: number): AbortState {
  return {
    sessionKey,
    startedLastUserSeq: typeof lastUserSeq === "number" && lastUserSeq > 0 ? lastUserSeq : null,
  };
}

/**
 * Reconciles in-flight abort state against the current session state:
 * - Clears when switching to a different session.
 * - Clears once the active turn finishes (`!isActiveTurn`).
 * - Clears if a genuinely new user turn starts on the same session (`lastUserSeq > startedLastUserSeq`).
 *   Note: `running_since` reflects transcript file mtime and advances on trailing writes during the
 *   same turn, so it must NOT be used to infer a new turn.
 */
export function reconcileAbortState(
  state: AbortState,
  params: {
    sessionKey: string;
    isActiveTurn: boolean;
    sessionStatus: SessionSummary["status"];
    lastUserSeq?: number;
  }
): AbortState {
  if (!state.sessionKey) return state;
  if (state.sessionKey !== params.sessionKey) return IDLE_ABORT_STATE;
  if (!params.isActiveTurn) return IDLE_ABORT_STATE;
  if (
    params.sessionStatus === "running" &&
    state.startedLastUserSeq !== null &&
    typeof params.lastUserSeq === "number" &&
    params.lastUserSeq > state.startedLastUserSeq
  ) {
    return IDLE_ABORT_STATE;
  }
  return state;
}

/**
 * Returns true when an incoming session.live_update is a trailing non-terminal
 * activity or streaming delta that should be ignored while waiting for abort completion.
 */
export function shouldSuppressLiveUpdateWhileAborting(
  state: AbortState,
  sessionKey: string,
  ev: Pick<SessionLiveUpdateEvent, "activity" | "streaming_markdown" | "reset_stream">
): boolean {
  if (state.sessionKey !== sessionKey) return false;
  const phase = ev.activity?.phase;
  if (phase === "idle" || phase === "error") {
    return false;
  }
  return (
    Boolean(ev.activity) ||
    (typeof ev.streaming_markdown === "string" && ev.streaming_markdown.length > 0)
  );
}
