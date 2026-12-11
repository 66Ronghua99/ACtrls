import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { SessionSummary } from "@actrls/protocol";
import { classifyMarkdownHref, MarkdownContent } from "../components/MarkdownContent.js";
import { filterActionableInbox, sortSessionsByPriority } from "./sorting.js";

const base = (over: Partial<SessionSummary>): SessionSummary => ({
  machine_id: "m1",
  agent_type: "codex",
  project_id: "p1",
  project_name: "ACtrls",
  project_path: "/tmp/ACtrls",
  is_git_repo: true,
  session_id: "s",
  title: "T",
  status: "idle",
  control_mode: "managed",
  last_content_seq: 1,
  last_read_seq: 1,
  has_unread: false,
  watched: false,
  last_completed_at: 100,
  ...over,
});

describe("Inbox & priority sorting", () => {
  it("excludes unchanged idle sessions from Actionable Inbox", () => {
    const sessions = [
      base({ session_id: "unchanged", has_unread: false, status: "idle" }),
      base({ session_id: "done", has_unread: true, status: "idle" }),
      base({ session_id: "running", has_unread: false, status: "running" }),
      base({ session_id: "waiting", has_unread: true, status: "waiting_input" }),
    ];
    const inbox = filterActionableInbox(sessions);
    expect(inbox.map((s) => s.session_id)).toEqual(["waiting", "done", "running"]);
  });

  it("places unchanged sessions last in Machine Tree", () => {
    const sorted = sortSessionsByPriority([
      base({ session_id: "idle-new", has_unread: false, last_completed_at: 999 }),
      base({ session_id: "unread-old", has_unread: true, last_completed_at: 10 }),
    ]);
    expect(sorted[0].session_id).toBe("unread-old");
  });

  it("orders waiting_input > unread idle > running > unread error > unchanged idle", () => {
    const sorted = sortSessionsByPriority([
      base({ session_id: "idle-read", has_unread: false, status: "idle", last_completed_at: 500 }),
      base({ session_id: "err-unread", has_unread: true, status: "error", last_completed_at: 400 }),
      base({ session_id: "running", has_unread: false, status: "running", running_since: 300 }),
      base({ session_id: "idle-unread", has_unread: true, status: "idle", last_completed_at: 200 }),
      base({ session_id: "waiting", has_unread: false, status: "waiting_input", last_completed_at: 100 }),
    ]);
    expect(sorted.map((s) => s.session_id)).toEqual([
      "waiting",
      "idle-unread",
      "running",
      "err-unread",
      "idle-read",
    ]);
  });
});

describe("Markdown link classification (XSS safety)", () => {
  it("classifies file:// and relative project links as file links with line numbers", () => {
    expect(classifyMarkdownHref("file:///tmp/ACtrls/src/main.ts#L10-L20", "/tmp/ACtrls")).toEqual({
      kind: "file",
      link: { path: "src/main.ts", startLine: 10, endLine: 20 },
    });
    expect(classifyMarkdownHref("README.md:42", "/tmp/ACtrls")).toEqual({
      kind: "file",
      link: { path: "README.md", startLine: 42, endLine: 42 },
    });
  });

  it("allows only http, https, and mailto as external links", () => {
    expect(classifyMarkdownHref("https://example.com/docs", "/tmp/ACtrls")).toEqual({
      kind: "external",
      href: "https://example.com/docs",
    });
    expect(classifyMarkdownHref("http://example.com", "/tmp/ACtrls")).toEqual({
      kind: "external",
      href: "http://example.com",
    });
    expect(classifyMarkdownHref("mailto:owner@example.com", "/tmp/ACtrls")).toEqual({
      kind: "external",
      href: "mailto:owner@example.com",
    });
  });

  it("treats javascript:, data:, vbscript:, and unknown schemes as inert text", () => {
    expect(classifyMarkdownHref("javascript:alert(1)", "/tmp/ACtrls")).toEqual({ kind: "inert" });
    expect(classifyMarkdownHref("JAVASCRIPT:alert(1)", "/tmp/ACtrls")).toEqual({ kind: "inert" });
    expect(classifyMarkdownHref("data:text/html,<script>alert(1)</script>", "/tmp/ACtrls")).toEqual({
      kind: "inert",
    });
    expect(classifyMarkdownHref("vbscript:msgbox(1)", "/tmp/ACtrls")).toEqual({ kind: "inert" });
    expect(classifyMarkdownHref("ftp://example.com/file", "/tmp/ACtrls")).toEqual({ kind: "inert" });
  });

  it("renders file:// links as buttons, https/mailto as safe anchors, and javascript:/data: as inert spans", () => {
    const md = [
      "[code](file:///tmp/ACtrls/src/app.ts#L10-L20)",
      "[docs](https://example.com/docs)",
      "[mail](mailto:owner@example.com)",
      "[bad1](javascript:alert(1))",
      "[bad2](data:text/html,<script>alert(1)</script>)",
    ].join("\n\n");

    const html = renderToStaticMarkup(
      React.createElement(MarkdownContent, {
        markdown: md,
        projectPath: "/tmp/ACtrls",
        onOpenFileLink: () => {},
      })
    );

    expect(html).toContain("<button type=\"button\"");
    expect(html).toContain(">code</button>");
    expect(html).toContain(
      '<a href="https://example.com/docs" target="_blank" rel="noopener noreferrer"'
    );
    expect(html).toContain(
      '<a href="mailto:owner@example.com" target="_blank" rel="noopener noreferrer"'
    );
    expect(html).toContain(">bad1</span>");
    expect(html).toContain(">bad2</span>");
    expect(html).not.toContain("javascript:");
    expect(html).not.toContain("data:text/html");
  });
});
