import { describe, expect, it } from "vitest";
import { detectActiveFileMention, removeMentionToken } from "./fileMention.js";

describe("fileMention", () => {
  it("detects @ mention at start of string or after whitespace", () => {
    expect(detectActiveFileMention("@", 1)).toEqual({ start: 0, end: 1, query: "" });
    expect(detectActiveFileMention("@src/app", 8)).toEqual({
      start: 0,
      end: 8,
      query: "src/app",
    });
    expect(detectActiveFileMention("please check @README.md now", 23)).toEqual({
      start: 13,
      end: 23,
      query: "README.md",
    });
    expect(detectActiveFileMention("line1\n@main.go", 14)).toEqual({
      start: 6,
      end: 14,
      query: "main.go",
    });
  });

  it("ignores email addresses and mentions separated by whitespace", () => {
    expect(detectActiveFileMention("contact user@example.com", 24)).toBeNull();
    expect(detectActiveFileMention("@src/app.ts next", 16)).toBeNull();
    expect(detectActiveFileMention("hello", 5)).toBeNull();
  });

  it("removes mention token cleanly without leaving double spaces", () => {
    const m = detectActiveFileMention("check @app.ts please", 13)!;
    expect(removeMentionToken("check @app.ts please", m)).toEqual({
      text: "check please",
      caret: 6,
    });
    const m2 = detectActiveFileMention("@app.ts", 7)!;
    expect(removeMentionToken("@app.ts", m2)).toEqual({
      text: "",
      caret: 0,
    });
  });
});
