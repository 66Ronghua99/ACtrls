import { describe, expect, it } from "vitest";
import {
  IDLE_ABORT_STATE,
  beginAbortState,
  isAbortingSession,
  reconcileAbortState,
  shouldSuppressLiveUpdateWhileAborting,
} from "./abortControl.js";

describe("abortControl state lifecycle", () => {
  it("stays stably aborting for the active session across async abort ack and trailing disk writes until turn becomes idle", () => {
    const key = "m-1:agy:sess-1";
    const aborting = beginAbortState(key, 3);
    expect(isAbortingSession(aborting, key)).toBe(true);
    expect(isAbortingSession(aborting, "m-1:agy:sess-2")).toBe(false);

    // While backend turn is still terminating (isActiveTurn=true, same last_user_seq even if
    // transcript mtime / running_since advances on trailing writes), stay stably aborting.
    const stillStopping = reconcileAbortState(aborting, {
      sessionKey: key,
      isActiveTurn: true,
      sessionStatus: "running",
      lastUserSeq: 3,
    });
    expect(stillStopping).toBe(aborting);
    expect(isAbortingSession(stillStopping, key)).toBe(true);

    // Once turn finishes (isActiveTurn=false), clear aborting state cleanly.
    const done = reconcileAbortState(stillStopping, {
      sessionKey: key,
      isActiveTurn: false,
      sessionStatus: "idle",
      lastUserSeq: 3,
    });
    expect(done).toEqual(IDLE_ABORT_STATE);
    expect(isAbortingSession(done, key)).toBe(false);
  });

  it("clears abort state when switching sessions", () => {
    const aborting = beginAbortState("m-1:agy:sess-1", 3);
    const switched = reconcileAbortState(aborting, {
      sessionKey: "m-1:agy:sess-2",
      isActiveTurn: true,
      sessionStatus: "running",
      lastUserSeq: 3,
    });
    expect(switched).toEqual(IDLE_ABORT_STATE);
  });

  it("clears abort state when a newer user turn starts, without false trigger when initial last_user_seq was absent", () => {
    const key = "m-1:agy:sess-1";
    const withKnownSeq = beginAbortState(key, 3);
    const newTurn = reconcileAbortState(withKnownSeq, {
      sessionKey: key,
      isActiveTurn: true,
      sessionStatus: "running",
      lastUserSeq: 5,
    });
    expect(newTurn).toEqual(IDLE_ABORT_STATE);

    // If last_user_seq was initially absent, a late session.updated populating last_user_seq
    // for the same in-flight turn must not prematurely clear aborting state.
    const withoutInitialSeq = beginAbortState(key, undefined);
    const sameTurnPopulated = reconcileAbortState(withoutInitialSeq, {
      sessionKey: key,
      isActiveTurn: true,
      sessionStatus: "running",
      lastUserSeq: 3,
    });
    expect(sameTurnPopulated).toBe(withoutInitialSeq);
  });

  it("suppresses trailing non-terminal live updates while aborting, but allows idle/error completion", () => {
    const key = "m-1:agy:sess-1";
    const aborting = beginAbortState(key, 3);

    // Trailing streaming delta or tool/thinking/retrying updates must be suppressed.
    expect(
      shouldSuppressLiveUpdateWhileAborting(aborting, key, {
        activity: { phase: "streaming", label: "Responding...", updated_at: 1700000105 },
        streaming_markdown: "stale partial text",
      })
    ).toBe(true);
    expect(
      shouldSuppressLiveUpdateWhileAborting(aborting, key, {
        activity: { phase: "tool", label: "Running git status", updated_at: 1700000105 },
      })
    ).toBe(true);
    expect(
      shouldSuppressLiveUpdateWhileAborting(aborting, key, {
        streaming_markdown: "trailing delta only",
      })
    ).toBe(true);

    // Terminal idle and error live updates MUST pass through so the turn finishes cleanly.
    expect(
      shouldSuppressLiveUpdateWhileAborting(aborting, key, {
        activity: { phase: "idle", label: "", updated_at: 1700000106 },
        reset_stream: true,
      })
    ).toBe(false);
    expect(
      shouldSuppressLiveUpdateWhileAborting(aborting, key, {
        activity: { phase: "error", label: "Agent error", updated_at: 1700000106 },
        reset_stream: true,
      })
    ).toBe(false);

    // Pure stream reset without activity or text passes through.
    expect(
      shouldSuppressLiveUpdateWhileAborting(aborting, key, {
        reset_stream: true,
      })
    ).toBe(false);

    // Other sessions or idle abort state are never suppressed.
    expect(
      shouldSuppressLiveUpdateWhileAborting(aborting, "m-1:agy:sess-2", {
        activity: { phase: "streaming", label: "Responding...", updated_at: 1700000105 },
        streaming_markdown: "other session text",
      })
    ).toBe(false);
    expect(
      shouldSuppressLiveUpdateWhileAborting(IDLE_ABORT_STATE, key, {
        activity: { phase: "streaming", label: "Responding...", updated_at: 1700000105 },
        streaming_markdown: "normal text",
      })
    ).toBe(false);
  });
});
