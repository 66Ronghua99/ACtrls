import { describe, expect, it } from "vitest";
import {
  appendOptimisticUserMessage,
  countUserMessages,
  formatOptimisticUserMarkdown,
  maxMessageSeq,
  maxUserMessageSeq,
  reconcileOptimisticUserMessages,
  type OptimisticUserMessage,
} from "./optimisticMessages.js";

describe("formatOptimisticUserMarkdown", () => {
  it("matches backend formatting parity for text, images, and project files", () => {
    expect(formatOptimisticUserMarkdown("  hello world  ", 0, [])).toBe("hello world");
    expect(formatOptimisticUserMarkdown("look here", 1, [])).toBe("look here\n\n[Image]");
    expect(formatOptimisticUserMarkdown("compare", 3, [])).toBe("compare\n\n[3 images]");
    expect(formatOptimisticUserMarkdown("   ", 1, [])).toBe("[Image]");
    expect(formatOptimisticUserMarkdown("", 2, [])).toBe("[2 images]");
    expect(
      formatOptimisticUserMarkdown("", 0, [
        { path: "src/app.ts" },
        { path: "internal/watcher.go", startLine: 42 },
        { path: "web/chat.tsx", startLine: 10, endLine: 25 },
        { path: "same/line.go", startLine: 7, endLine: 7 },
      ])
    ).toBe("@src/app.ts @internal/watcher.go#L42 @web/chat.tsx#L10-L25 @same/line.go#L7");
    expect(formatOptimisticUserMarkdown("", 1, [{ path: "README.md" }])).toBe(
      "@README.md\n\n[Image]"
    );
    expect(formatOptimisticUserMarkdown("explain file", 0, [{ path: "README.md" }])).toBe(
      "explain file"
    );
    expect(formatOptimisticUserMarkdown("   ", 0, [])).toBe("");
  });
});

describe("appendOptimisticUserMessage & reconcileOptimisticUserMessages", () => {
  it("preserves optimistic bubbles across stale pre-send read_messages responses", () => {
    const serverBefore = [
      { role: "user" as const },
      { role: "assistant" as const },
    ];
    expect(countUserMessages(serverBefore)).toBe(1);

    const queued = appendOptimisticUserMessage([], {
      id: "opt-1",
      sessionKey: "m1:codex:s1",
      markdown: "new prompt",
      timestamp: 1700000001,
      baseUserCount: 1,
    });

    // Stale pre-send read_messages still has only 1 user message -> must NOT drop opt-1.
    const afterStale = reconcileOptimisticUserMessages(queued, "m1:codex:s1", serverBefore);
    expect(afterStale).toBe(queued);
    expect(afterStale).toHaveLength(1);

    // Server catches up with 2 user messages -> opt-1 reconciles and disappears cleanly.
    const serverAfter = [
      { role: "user" as const },
      { role: "assistant" as const },
      { role: "user" as const },
    ];
    const afterSync = reconcileOptimisticUserMessages(queued, "m1:codex:s1", serverAfter);
    expect(afterSync).toEqual([]);
  });

  it("reconciles consecutive identical prompts one-by-one without duplicates or premature drop", () => {
    let queue: OptimisticUserMessage[] = [];
    queue = appendOptimisticUserMessage(queue, {
      id: "opt-1",
      sessionKey: "m1:codex:s1",
      markdown: "continue",
      timestamp: 1700000001,
      baseUserCount: 1,
    });
    queue = appendOptimisticUserMessage(queue, {
      id: "opt-2",
      sessionKey: "m1:codex:s1",
      markdown: "continue",
      timestamp: 1700000002,
      baseUserCount: 1,
    });

    expect(queue.map((m) => m.baseUserCount)).toEqual([1, 2]);

    // First "continue" arrives on server (2 user msgs total) -> opt-1 evicted, opt-2 stays.
    const afterFirst = reconcileOptimisticUserMessages(queue, "m1:codex:s1", [
      { role: "user" },
      { role: "assistant" },
      { role: "user" },
    ]);
    expect(afterFirst.map((m) => m.id)).toEqual(["opt-2"]);

    // Second "continue" arrives on server (3 user msgs total) -> opt-2 evicted.
    const afterSecond = reconcileOptimisticUserMessages(afterFirst, "m1:codex:s1", [
      { role: "user" },
      { role: "assistant" },
      { role: "user" },
      { role: "user" },
    ]);
    expect(afterSecond).toEqual([]);
  });

  it("scopes optimistic bubbles strictly to the active sessionKey without cross-session leakage", () => {
    const queue = appendOptimisticUserMessage([], {
      id: "opt-1",
      sessionKey: "m1:agy:s1",
      markdown: "session 1 prompt",
      timestamp: 1700000001,
      baseUserCount: 0,
    });

    // Switching to s2 must filter out s1's optimistic entries immediately.
    expect(reconcileOptimisticUserMessages(queue, "m1:agy:s2", [])).toEqual([]);

    // Appending for s2 drops any stale entries from s1.
    const next = appendOptimisticUserMessage(queue, {
      id: "opt-2",
      sessionKey: "m1:agy:s2",
      markdown: "session 2 prompt",
      timestamp: 1700000002,
      baseUserCount: 0,
    });
    expect(next.map((m) => m.id)).toEqual(["opt-2"]);
  });

  it("evicts fast non-persisting commands on post-send authoritative read_messages while preserving across stale pre-send responses", () => {
    const serverBefore = [
      { role: "user" as const },
      { role: "assistant" as const },
    ];
    const queued = appendOptimisticUserMessage([], {
      id: "opt-compact",
      sessionKey: "m1:codex:s1",
      markdown: "/compact",
      timestamp: 1700000001,
      baseUserCount: 1,
      afterReqSeq: 5,
    });

    // Stale pre-send read_messages (reqSeq <= 5) must preserve opt-compact.
    expect(reconcileOptimisticUserMessages(queued, "m1:codex:s1", serverBefore, 5)).toBe(queued);

    // Post-send authoritative read_messages (reqSeq > 5) with no new user message clears opt-compact.
    expect(reconcileOptimisticUserMessages(queued, "m1:codex:s1", serverBefore, 6)).toEqual([]);
  });

  it("ignores blank markdown entries", () => {
    const next = appendOptimisticUserMessage([], {
      id: "opt-empty",
      sessionKey: "m1:agy:s1",
      markdown: "   ",
      timestamp: 1700000001,
      baseUserCount: 0,
    });
    expect(next).toEqual([]);
  });

  it("evicts optimistic bubble across an 80-message sliding window when WS-triggered read_messages resolves before send_prompt returns", () => {
    // 80-message alternating window: seqs 21..100 (40 user at odd seqs, 40 assistant at even seqs).
    const makeWindow = (startSeq: number, count: number) =>
      Array.from({ length: count }, (_, idx) => {
        const seq = startSeq + idx;
        return {
          seq,
          role: (seq % 2 === 1 ? "user" : "assistant") as "user" | "assistant",
        };
      });

    const beforeSend = makeWindow(21, 80); // seqs 21..100
    expect(countUserMessages(beforeSend)).toBe(40);
    expect(maxMessageSeq(beforeSend)).toBe(100);
    expect(maxUserMessageSeq(beforeSend)).toBe(99);

    const queued = appendOptimisticUserMessage([], {
      id: "opt-80",
      sessionKey: "m1:codex:s-long",
      markdown: "turn 51 prompt",
      timestamp: 1700000101,
      baseUserCount: countUserMessages(beforeSend),
      baseLastSeq: maxMessageSeq(beforeSend),
      afterReqSeq: 12,
    });

    // Stale window (still seqs 21..100) must preserve the optimistic bubble.
    expect(reconcileOptimisticUserMessages(queued, "m1:codex:s-long", beforeSend)).toBe(queued);

    // WS-triggered read_messages shifts the 80-message window to seqs 22..101:
    // oldest user msg (seq 21) drops off, new backend pending user msg (seq 101) arrives.
    // countUserMessages stays 40, and sendPrompt reconciles without readReqSeq.
    const afterWsWindow = makeWindow(22, 80); // seqs 22..101
    expect(countUserMessages(afterWsWindow)).toBe(40);
    expect(maxUserMessageSeq(afterWsWindow)).toBe(101);

    expect(reconcileOptimisticUserMessages(queued, "m1:codex:s-long", afterWsWindow)).toEqual([]);
  });

  it("does not prematurely evict on an assistant-only reply and reconciles consecutive queued prompts across an 80-message sliding window", () => {
    // Window ends on user seq 99 (40 user msgs, 40 assistant msgs: seqs 20..99).
    const beforeSend = Array.from({ length: 80 }, (_, idx) => {
      const seq = 20 + idx;
      return {
        seq,
        role: (seq % 2 === 1 ? "user" : "assistant") as "user" | "assistant",
      };
    });
    expect(countUserMessages(beforeSend)).toBe(40);
    expect(maxMessageSeq(beforeSend)).toBe(99);

    const singleQueued = appendOptimisticUserMessage([], {
      id: "opt-wait",
      sessionKey: "m1:codex:s-long",
      markdown: "follow-up while assistant finishing",
      timestamp: 1700000200,
      baseUserCount: countUserMessages(beforeSend),
      baseLastSeq: maxMessageSeq(beforeSend),
    });

    // Previous turn's assistant reply arrives at seq 100 (window shifts to 21..100).
    // maxUserMessageSeq is still 99 <= baseLastSeq (99) and countUserMessages is still 40 -> keep opt-wait.
    const afterAssistantOnly = Array.from({ length: 80 }, (_, idx) => {
      const seq = 21 + idx;
      return {
        seq,
        role: (seq % 2 === 1 ? "user" : "assistant") as "user" | "assistant",
      };
    });
    expect(maxUserMessageSeq(afterAssistantOnly)).toBe(99);
    expect(reconcileOptimisticUserMessages(singleQueued, "m1:codex:s-long", afterAssistantOnly)).toBe(
      singleQueued
    );

    // Now test two consecutive queued prompts in a full 80-message window (seqs 21..100).
    let queue: OptimisticUserMessage[] = [];
    queue = appendOptimisticUserMessage(queue, {
      id: "opt-1",
      sessionKey: "m1:codex:s-long",
      markdown: "first",
      timestamp: 1700000301,
      baseUserCount: 40,
      baseLastSeq: 100,
    });
    queue = appendOptimisticUserMessage(queue, {
      id: "opt-2",
      sessionKey: "m1:codex:s-long",
      markdown: "second",
      timestamp: 1700000302,
      baseUserCount: 40,
      baseLastSeq: 100,
    });
    expect(queue.map((m) => m.baseLastSeq)).toEqual([100, 101]);

    // First user prompt lands at seq 101 (window 22..101, still 40 user msgs) -> evict opt-1, keep opt-2.
    const windowAfterFirst = [
      ...afterAssistantOnly.slice(1),
      { seq: 101, role: "user" as const },
    ];
    expect(countUserMessages(windowAfterFirst)).toBe(40);
    const afterFirst = reconcileOptimisticUserMessages(queue, "m1:codex:s-long", windowAfterFirst);
    expect(afterFirst.map((m) => m.id)).toEqual(["opt-2"]);

    // Second user prompt lands at seq 102 (window 23..102, 41 user msgs & maxUserSeq 102) -> evict opt-2.
    const windowAfterSecond = [
      ...windowAfterFirst.slice(1),
      { seq: 102, role: "user" as const },
    ];
    expect(reconcileOptimisticUserMessages(afterFirst, "m1:codex:s-long", windowAfterSecond)).toEqual(
      []
    );
  });

  it("handles empty session baseLastSeq=0 without false eviction", () => {
    const queued = appendOptimisticUserMessage([], {
      id: "opt-first",
      sessionKey: "m1:agy:new",
      markdown: "hello",
      timestamp: 1700000400,
      baseUserCount: 0,
      baseLastSeq: 0,
    });
    expect(reconcileOptimisticUserMessages(queued, "m1:agy:new", [])).toBe(queued);
    expect(
      reconcileOptimisticUserMessages(queued, "m1:agy:new", [{ seq: 1, role: "user" }])
    ).toEqual([]);
  });
});
