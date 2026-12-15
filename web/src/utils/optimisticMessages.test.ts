import { describe, expect, it } from "vitest";
import {
  appendOptimisticUserMessage,
  countUserMessages,
  formatOptimisticUserMarkdown,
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
});
