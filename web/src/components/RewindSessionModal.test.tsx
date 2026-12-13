import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type {
  ACtrlsClient,
  CheckpointDiffResponse,
  ContentMessage,
  SessionSummary,
} from "@actrls/protocol";
import { RewindSessionModal, summarizeCheckpointFiles } from "./RewindSessionModal.js";

const SAMPLE_SESSION: SessionSummary = {
  machine_id: "m-1",
  agent_type: "agy",
  project_id: "p-1",
  project_name: "demo",
  project_path: "/tmp/demo",
  is_git_repo: false,
  session_id: "s-1",
  title: "Demo Session",
  status: "idle",
  control_mode: "native",
  last_content_seq: 4,
  last_read_seq: 4,
  has_unread: false,
  watched: false,
};

const DUMMY_CLIENT = {} as ACtrlsClient;

describe("RewindSessionModal", () => {
  it("renders both checkboxes and file change summary when checkpoint diff has changes", () => {
    const msg: ContentMessage = {
      seq: 3,
      role: "user",
      markdown: "refactor the parser module",
      timestamp: 1700000000,
      origin: "remote",
      has_checkpoint: true,
    };
    const diff: CheckpointDiffResponse = {
      available: true,
      files: [
        { path: "src/parser.ts", status: "modified" },
        { path: "src/extra.ts", status: "deleted" },
      ],
      diff: "--- a/src/parser.ts\n+++ b/src/parser.ts\n",
    };

    const html = renderToStaticMarkup(
      React.createElement(RewindSessionModal, {
        client: DUMMY_CLIENT,
        session: SAMPLE_SESSION,
        targetMessage: msg,
        subsequentCount: 2,
        submitting: false,
        initialDiff: diff,
        onClose: () => {},
        onConfirm: () => {},
      })
    );

    expect(html).toContain("Back to this message");
    expect(html).toContain("refactor the parser module");
    expect(html).toContain("2 messages after this");
    expect(html).toContain("Rewind conversation");
    expect(html).toContain("Restore workspace files");
    expect(html).toContain("2 files (1 modified, 1 removed)");
    expect(html).toContain("Confirm Back");
  });

  it("explains when no workspace checkpoint exists for the turn", () => {
    const msg: ContentMessage = {
      seq: 1,
      role: "user",
      markdown: "initial prompt",
      timestamp: 1700000000,
      origin: "local",
      has_checkpoint: false,
    };

    const html = renderToStaticMarkup(
      React.createElement(RewindSessionModal, {
        client: DUMMY_CLIENT,
        session: SAMPLE_SESSION,
        targetMessage: msg,
        subsequentCount: 1,
        submitting: false,
        onClose: () => {},
        onConfirm: () => {},
      })
    );

    expect(html).toContain("No workspace checkpoint was recorded for this turn");
    expect(html).toContain("1 message after this");

    const errHtml = renderToStaticMarkup(
      React.createElement(RewindSessionModal, {
        client: DUMMY_CLIENT,
        session: SAMPLE_SESSION,
        targetMessage: msg,
        subsequentCount: 1,
        submitting: false,
        errorMsg: "ERR_SESSION_BUSY: session is currently running",
        onClose: () => {},
        onConfirm: () => {},
      })
    );
    expect(errHtml).toContain('role="alert"');
    expect(errHtml).toContain("ERR_SESSION_BUSY: session is currently running");
  });

  it("summarizes added, modified, and deleted checkpoint files accurately", () => {
    expect(
      summarizeCheckpointFiles({
        available: true,
        files: [],
        diff: "",
      })
    ).toContain("0 files changed");

    expect(
      summarizeCheckpointFiles({
        available: true,
        files: [
          { path: "a.go", status: "modified" },
          { path: "b.go", status: "added" },
          { path: "c.go", status: "deleted" },
        ],
        diff: "",
      })
    ).toBe("3 files (1 modified, 1 restored, 1 removed)");
  });
});
