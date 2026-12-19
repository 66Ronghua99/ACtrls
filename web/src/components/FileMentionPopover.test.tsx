import { describe, expect, it } from "vitest";
import type { FileTreeEntry } from "@hydra/protocol";
import { resolveFileMentionPopoverKeyAction } from "./FileMentionPopover.js";

const ENTRIES: FileTreeEntry[] = [
  { name: "README.md", path: "README.md", is_dir: false, size: 1200 },
  { name: "AGENTS.md", path: "AGENTS.md", is_dir: false, size: 2400 },
  { name: "go.mod", path: "go.mod", is_dir: false, size: 320 },
];

describe("FileMentionPopover keyboard resolution", () => {
  it("navigates entries, selects on unmodified Enter/Tab, and closes on Escape", () => {
    expect(resolveFileMentionPopoverKeyAction("ArrowDown", ENTRIES, 0)).toEqual({
      type: "move",
      nextIdx: 1,
    });
    expect(resolveFileMentionPopoverKeyAction("ArrowUp", ENTRIES, 0)).toEqual({
      type: "move",
      nextIdx: 2,
    });
    expect(resolveFileMentionPopoverKeyAction("Enter", ENTRIES, 1)).toEqual({
      type: "select",
      entry: ENTRIES[1],
    });
    expect(resolveFileMentionPopoverKeyAction("Tab", ENTRIES, 2)).toEqual({
      type: "select",
      entry: ENTRIES[2],
    });
    expect(resolveFileMentionPopoverKeyAction("Escape", ENTRIES, 0)).toEqual({
      type: "close",
    });
    expect(resolveFileMentionPopoverKeyAction("Enter", [], 0)).toEqual({
      type: "passthrough",
    });
  });

  it("passes modified Enter/Tab through so Shift+Enter inserts newline and Cmd/Ctrl+Enter submits", () => {
    expect(resolveFileMentionPopoverKeyAction("Enter", ENTRIES, 0, true)).toEqual({
      type: "passthrough",
    });
    expect(resolveFileMentionPopoverKeyAction("Tab", ENTRIES, 0, true)).toEqual({
      type: "passthrough",
    });
    // Unmodified Enter still selects
    expect(resolveFileMentionPopoverKeyAction("Enter", ENTRIES, 0, false)).toEqual({
      type: "select",
      entry: ENTRIES[0],
    });
  });
});
