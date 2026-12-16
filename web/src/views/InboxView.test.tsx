import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { MachineInfo, SessionSummary } from "@hydra/protocol";
import { InboxView } from "./InboxView.js";
import { filterActionableInbox, groupProjectsForMachine } from "./sorting.js";

const machines: MachineInfo[] = [
  {
    machine_id: "m-1",
    name: "dev-box",
    os: "linux",
    online: true,
    last_seen_at: 1700000000,
    mode: "control",
  },
];

function makeSession(overrides: Partial<SessionSummary>): SessionSummary {
  return {
    machine_id: "m-1",
    agent_type: "codex",
    project_id: "p-1",
    project_name: "Hydra",
    project_path: "/tmp/Hydra",
    is_git_repo: true,
    session_id: "sess-1",
    title: "Fix build",
    status: "idle",
    control_mode: "native",
    last_content_seq: 1,
    last_read_seq: 1,
    has_unread: false,
    watched: false,
    last_completed_at: 1700000000,
    ...overrides,
  };
}

describe("InboxView quick Dismiss action", () => {
  it("renders quick Dismiss button only on errored rows when onDismissError is provided", () => {
    const errored = makeSession({
      session_id: "sess-err",
      title: "Crashed run",
      status: "error",
      last_error: "API error 502 Bad Gateway",
      last_error_at: 1700000100,
    });
    const unread = makeSession({
      session_id: "sess-unread",
      title: "Unread reply",
      status: "idle",
      has_unread: true,
      preview: "Done with changes",
    });

    const html = renderToStaticMarkup(
      <InboxView
        machines={machines}
        sessions={[errored, unread]}
        activeSessionKey={null}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onDismissError={() => {}}
      />
    );

    const dismissMatches = html.match(/data-testid="inbox-dismiss-error-button"/g) ?? [];
    expect(dismissMatches).toHaveLength(1);
    expect(html).toContain('aria-label="Dismiss error"');
    expect(html).toContain('title="Dismiss error"');
    expect(html).toContain('<span class="hidden sm:inline">Dismiss</span>');
    expect(html).toContain("px-1.5 sm:px-2");
    expect(html).toContain("API error 502 Bad Gateway");
    expect(html).toContain("Unread reply");

    // Without errored sessions, no Dismiss button is rendered.
    const unreadOnlyHtml = renderToStaticMarkup(
      <InboxView
        machines={machines}
        sessions={[unread]}
        activeSessionKey={null}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onDismissError={() => {}}
      />
    );
    expect(unreadOnlyHtml).not.toContain('data-testid="inbox-dismiss-error-button"');
  });

  it("clears Inbox row and project error counter when errored session transitions to idle", () => {
    const before = makeSession({
      session_id: "sess-err",
      status: "error",
      last_error: "stream disconnected",
      last_error_at: 1700000100,
    });
    expect(filterActionableInbox([before])).toHaveLength(1);
    expect(groupProjectsForMachine([before], "m-1")[0].errorCount).toBe(1);

    const after: SessionSummary = {
      ...before,
      status: "idle",
      last_error: undefined,
      last_error_at: undefined,
    };
    expect(filterActionableInbox([after])).toHaveLength(0);
    expect(groupProjectsForMachine([after], "m-1")[0].errorCount).toBe(0);

    const emptyHtml = renderToStaticMarkup(
      <InboxView
        machines={machines}
        sessions={[after]}
        activeSessionKey={null}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onDismissError={() => {}}
      />
    );
    expect(emptyHtml).toContain("All caught up");
    expect(emptyHtml).not.toContain('data-testid="inbox-dismiss-error-button"');
  });
});
