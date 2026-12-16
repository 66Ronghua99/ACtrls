import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  MermaidBlock,
  applyMermaidRenderResult,
  buildMermaidConfig,
  clampMermaidZoom,
  isMermaidLanguage,
  renderMermaidToSvg,
  resolveVisibleMermaidView,
  shouldShowParseError,
} from "./MermaidBlock.js";

const mermaidMock = vi.hoisted(() => ({
  evaluated: false,
  initialize: vi.fn(),
  render: vi.fn(),
}));

vi.mock("mermaid", () => {
  mermaidMock.evaluated = true;
  return {
    default: {
      initialize: mermaidMock.initialize,
      render: mermaidMock.render,
    },
  };
});

describe("MermaidBlock", () => {
  beforeEach(() => {
    mermaidMock.initialize.mockClear();
    mermaidMock.render.mockReset();
  });

  it("detects mermaid language classes with optional trailing whitespace", () => {
    expect(isMermaidLanguage("language-mermaid")).toBe(true);
    expect(isMermaidLanguage("language-mermaid ")).toBe(true);
    expect(isMermaidLanguage("language-mermaid extra")).toBe(true);
    expect(isMermaidLanguage("language-ts")).toBe(false);
    expect(isMermaidLanguage("language-mermaidx")).toBe(false);
    expect(isMermaidLanguage(undefined)).toBe(false);
  });

  it("does not evaluate the mermaid module when rendering static markup", () => {
    const html = renderToStaticMarkup(
      React.createElement(MermaidBlock, {
        text: "graph TD\n  A --> B",
        isStreaming: true,
      })
    );

    expect(mermaidMock.evaluated).toBe(false);
    expect(html).toContain("Diagram");
    expect(html).toContain("Source");
    expect(html).toContain("Copy");
    expect(html).toContain("Expand");
    expect(html).toContain("overflow-x-auto overscroll-x-contain");
    expect(html).toContain("<pre");
    expect(html).toContain("graph TD");
    expect(html).not.toContain("mermaid-parse-error");
  });

  it("lazy-loads mermaid and initializes with strict security and dark theme", async () => {
    mermaidMock.render.mockResolvedValueOnce({ svg: "<svg id='hydra-mermaid-1'></svg>" });

    const svg = await renderMermaidToSvg("graph TD\n  A --> B", "dark");

    expect(mermaidMock.evaluated).toBe(true);
    expect(mermaidMock.initialize).toHaveBeenCalledTimes(1);
    expect(mermaidMock.initialize).toHaveBeenCalledWith(
      expect.objectContaining({
        startOnLoad: false,
        securityLevel: "strict",
        suppressErrorRendering: true,
        htmlLabels: false,
        logLevel: "fatal",
        theme: "dark",
      })
    );
    expect(mermaidMock.render).toHaveBeenCalledWith(
      expect.stringMatching(/^hydra-mermaid-\d+$/),
      "graph TD\n  A --> B"
    );
    expect(svg).toBe("<svg id='hydra-mermaid-1'></svg>");
  });

  it("re-initializes with the default mermaid theme when appearance switches to light", async () => {
    mermaidMock.render.mockResolvedValueOnce({ svg: "<svg>light</svg>" });

    await expect(renderMermaidToSvg("graph TD\n  A --> B", "light")).resolves.toBe("<svg>light</svg>");

    const config = buildMermaidConfig("light");
    expect(config.theme).toBe("default");
    expect(config.securityLevel).toBe("strict");
    expect(config.flowchart?.useMaxWidth).toBe(false);
    expect(config.sequence?.useMaxWidth).toBe(false);
    expect(mermaidMock.initialize).toHaveBeenCalledTimes(1);
    expect(mermaidMock.initialize).toHaveBeenLastCalledWith(
      expect.objectContaining({ theme: "default", securityLevel: "strict" })
    );
  });

  it("switches between Diagram and Source views and falls back when SVG is unavailable", () => {
    expect(resolveVisibleMermaidView("diagram", true)).toBe("diagram");
    expect(resolveVisibleMermaidView("diagram", false)).toBe("source");
    expect(resolveVisibleMermaidView("source", true)).toBe("source");
  });

  it("suppresses parse-error indicators during streaming and shows them only once settled", async () => {
    mermaidMock.render.mockRejectedValueOnce(new Error("Parse error on line 1"));

    await expect(renderMermaidToSvg("graph TD\n  A-->", "dark")).rejects.toThrow("Parse error");

    expect(shouldShowParseError("graph TD\n  A-->", true, true)).toBe(false);
    expect(shouldShowParseError("graph TD\n  A-->", false, true)).toBe(true);
    expect(shouldShowParseError("   ", false, true)).toBe(false);
    expect(shouldShowParseError("graph TD\n  A-->B", false, false)).toBe(false);
  });

  it("keeps the last good diagram while streaming and clears stale SVG on settled failure", () => {
    const rendered = applyMermaidRenderResult(
      { svg: "", renderFailed: false },
      { ok: true, svg: "<svg>ok</svg>" },
      true
    );
    expect(rendered).toEqual({ svg: "<svg>ok</svg>", renderFailed: false });

    const streamingFailure = applyMermaidRenderResult(rendered, { ok: false }, true);
    expect(streamingFailure).toEqual({ svg: "<svg>ok</svg>", renderFailed: true });

    const settledFailure = applyMermaidRenderResult(streamingFailure, { ok: false }, false);
    expect(settledFailure).toEqual({ svg: "", renderFailed: true });
  });

  it("clamps lightbox zoom between 25% and 300%", () => {
    expect(clampMermaidZoom(1.25)).toBe(1.25);
    expect(clampMermaidZoom(0.1)).toBe(0.25);
    expect(clampMermaidZoom(5)).toBe(3);
  });
});
