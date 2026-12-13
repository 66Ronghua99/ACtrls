import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { ContentMessage } from "@actrls/protocol";
import {
  TurnJumpRail,
  extractTurnJumpItems,
  sampleCollapsedTicks,
} from "./TurnJumpRail.js";

function makeMessages(turns: number): ContentMessage[] {
  const out: ContentMessage[] = [];
  let seq = 1;
  for (let i = 1; i <= turns; i++) {
    out.push({
      seq: seq++,
      role: "user",
      markdown: `User prompt number ${i}\nwith second line`,
      timestamp: 1700000000 + i * 60,
      origin: "remote",
      has_checkpoint: i % 2 === 0,
    });
    out.push({
      seq: seq++,
      role: "assistant",
      markdown: `Assistant reply ${i}`,
      timestamp: 1700000010 + i * 60,
      origin: "local",
    });
  }
  return out;
}

describe("TurnJumpRail", () => {
  it("extracts one item per user turn with normalized single-line previews", () => {
    const items = extractTurnJumpItems(makeMessages(3));
    expect(items).toHaveLength(3);
    expect(items[0]).toMatchObject({
      index: 1,
      seq: 1,
      preview: "User prompt number 1 with second line",
      hasCheckpoint: false,
    });
    expect(items[1]).toMatchObject({
      index: 2,
      seq: 3,
      hasCheckpoint: true,
    });
  });

  it("renders nothing when fewer than 2 turns exist and renders tick rail when >= 2 turns", () => {
    const emptyHtml = renderToStaticMarkup(
      React.createElement(TurnJumpRail, {
        turns: extractTurnJumpItems(makeMessages(1)),
        activeTurnSeq: 1,
        onJumpToTurn: () => {},
        onJumpTop: () => {},
        onJumpBottom: () => {},
      })
    );
    expect(emptyHtml).toBe("");

    const railHtml = renderToStaticMarkup(
      React.createElement(TurnJumpRail, {
        turns: extractTurnJumpItems(makeMessages(4)),
        activeTurnSeq: 5,
        onJumpToTurn: () => {},
        onJumpTop: () => {},
        onJumpBottom: () => {},
      })
    );
    expect(railHtml).toContain('aria-label="Turn navigation (4 turns)"');
    expect(railHtml).toContain("bg-sky-400");
  });

  it("samples collapsed ticks cleanly while always retaining first, last, and active turn", () => {
    const turns = extractTurnJumpItems(makeMessages(40));
    const sampled = sampleCollapsedTicks(turns, turns[17].seq);
    expect(sampled.length).toBeLessThanOrEqual(25);
    expect(sampled[0].seq).toBe(turns[0].seq);
    expect(sampled[sampled.length - 1].seq).toBe(turns[turns.length - 1].seq);
    expect(sampled.some((t) => t.seq === turns[17].seq)).toBe(true);
  });
});
