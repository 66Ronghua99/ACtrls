import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { MarkdownContent, classifyMarkdownHref } from "./MarkdownContent.js";

describe("MarkdownContent", () => {
  it("is memoized to prevent parent re-renders from remounting horizontal scroll containers", () => {
    const memoSymbol = Symbol.for("react.memo");
    expect((MarkdownContent as unknown as { $$typeof?: symbol }).$$typeof).toBe(memoSymbol);
  });

  it("renders horizontally scrollable code blocks and tables with overscroll-x-contain", () => {
    const md = [
      "```ts",
      "const veryLongLine = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';",
      "```",
      "",
      "| ColA | ColB |",
      "| --- | --- |",
      "| val1 | val2 |",
    ].join("\n");

    const html = renderToStaticMarkup(
      React.createElement(MarkdownContent, {
        markdown: md,
        projectPath: "/tmp/proj",
        onOpenFileLink: () => {},
      })
    );

    expect(html).toContain("overflow-x-auto overscroll-x-contain");
    expect(html).toContain("<pre");
    expect(html).toContain("<table");
  });

  it("classifies file links, external links, and rejects unsafe schemes", () => {
    expect(classifyMarkdownHref("https://example.com", "/tmp/proj")).toEqual({
      kind: "external",
      href: "https://example.com",
    });
    expect(classifyMarkdownHref("javascript:alert(1)", "/tmp/proj")).toEqual({
      kind: "inert",
    });
    const fileRes = classifyMarkdownHref("file:///tmp/proj/src/app.ts#L10-L20", "/tmp/proj");
    expect(fileRes.kind).toBe("file");
  });
});
