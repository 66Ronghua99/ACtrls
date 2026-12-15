import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { MachineInfo, SessionSummary } from "@actrls/protocol";
import { AgentBadge, AgentIcon, StatusDot, StatusIndicator } from "./AgentBadge.js";
import { DesktopSidebar } from "./DesktopSidebar.js";
import { PinnedStrip } from "./PinnedStrip.js";
import { InboxView } from "../views/InboxView.js";
import { ProjectDetailView } from "../views/ProjectDetailView.js";
import { WorkspaceView } from "../views/WorkspaceView.js";

function extractSvgBody(html: string): string {
  const withoutTitle = html.replace(/<title>.*?<\/title>/g, "");
  const match = withoutTitle.match(/<svg[^>]*>([\s\S]*?)<\/svg>/);
  return match ? match[1] : "";
}

const sampleMachine: MachineInfo = {
  machine_id: "m-1",
  name: "dev-box",
  os: "darwin",
  mode: "control",
  online: true,
  last_seen_at: Math.floor(Date.now() / 1000),
};

function makeSession(overrides: Partial<SessionSummary>): SessionSummary {
  const now = Math.floor(Date.now() / 1000);
  return {
    machine_id: "m-1",
    agent_type: "codex",
    project_id: "proj-1",
    project_name: "ACtrls",
    project_path: "/Users/dev/ACtrls",
    is_git_repo: true,
    session_id: "sess-1",
    title: "Refactor badges",
    preview: "Replaced dots with SVG icons",
    status: "idle",
    control_mode: "native",
    last_content_seq: 1,
    last_read_seq: 1,
    has_unread: false,
    watched: false,
    last_completed_at: now,
    ...overrides,
  };
}

describe("AgentIcon", () => {
  it("renders distinct inline SVG marks for codex, agy, kimi-code, omp, and fallback", () => {
    const agents = ["codex", "agy", "kimi-code", "omp", "unknown-cli"] as const;
    const bodies = new Map<string, string>();

    for (const agent of agents) {
      const html = renderToStaticMarkup(<AgentIcon agent={agent} />);
      expect(html).toContain("<svg");
      expect(html).toContain('viewBox="0 0 16 16"');
      expect(html).toContain(`data-agent-icon="${agent}"`);
      expect(html).toContain(`aria-label="${agent}"`);
      expect(html).toContain(`<title>${agent}</title>`);
      expect(html).toContain("h-3.5 w-3.5");
      expect(html).not.toContain("rounded-full");

      const body = extractSvgBody(html);
      expect(body.length).toBeGreaterThan(0);
      bodies.set(agent, body);
    }

    expect(new Set(bodies.values()).size).toBe(agents.length);
  });

  it("applies expected agent colors, sizes, and decorative accessibility attributes", () => {
    const codexHtml = renderToStaticMarkup(<AgentIcon agent="codex" size="xs" decorative />);
    expect(codexHtml).toContain("h-3 w-3");
    expect(codexHtml).toContain("text-fg-secondary");
    expect(codexHtml).toContain('aria-hidden="true"');
    expect(codexHtml).not.toContain("<title>");
    expect(codexHtml).not.toContain("aria-label=");

    expect(renderToStaticMarkup(<AgentIcon agent="agy" size="md" />)).toContain("h-4 w-4");
    expect(renderToStaticMarkup(<AgentIcon agent="agy" />)).toContain(
      "text-violet-600 dark:text-violet-400"
    );
    expect(renderToStaticMarkup(<AgentIcon agent="kimi-code" />)).toContain(
      "text-indigo-600 dark:text-indigo-400"
    );
    expect(renderToStaticMarkup(<AgentIcon agent="omp" />)).toContain(
      "text-teal-600 dark:text-teal-400"
    );
    expect(renderToStaticMarkup(<AgentIcon agent="custom" className="opacity-70" />)).toContain(
      "text-fg-muted opacity-70"
    );
  });
});

describe("AgentBadge", () => {
  it("renders inline SVG icon instead of a circular color dot", () => {
    const html = renderToStaticMarkup(<AgentBadge agent="kimi-code" compact />);
    expect(html).toContain("<svg");
    expect(html).toContain('data-agent-icon="kimi-code"');
    expect(html).toContain('aria-hidden="true"');
    expect(html).toContain("h-3 w-3");
    expect(html).toContain(">kimi<");
    expect(html).not.toContain("rounded-full");

    const regularHtml = renderToStaticMarkup(<AgentBadge agent="omp" />);
    expect(regularHtml).toContain("h-3.5 w-3.5");
    expect(regularHtml).toContain(">omp<");
    expect(regularHtml).not.toContain("rounded-full");
  });
});

describe("StatusDot & StatusIndicator", () => {
  it("preserves semantic info pulsing for running and success for unread across both components", () => {
    const runningDot = renderToStaticMarkup(
      <StatusDot session={{ status: "running", has_unread: false }} />
    );
    expect(runningDot).toContain("bg-info-solid animate-pulse");

    const runningIndicator = renderToStaticMarkup(
      <StatusIndicator session={{ status: "running", has_unread: false }} />
    );
    expect(runningIndicator).toContain("bg-info-solid animate-pulse");
    expect(runningIndicator).toContain("Running");

    const unreadDot = renderToStaticMarkup(
      <StatusDot session={{ status: "idle", has_unread: true }} />
    );
    expect(unreadDot).toContain("bg-success-solid");
    expect(unreadDot).not.toContain("animate-pulse");

    const unreadIndicator = renderToStaticMarkup(
      <StatusIndicator session={{ status: "idle", has_unread: true }} />
    );
    expect(unreadIndicator).toContain("bg-success-solid");
    expect(unreadIndicator).toContain("Unread");
  });

  it("preserves waiting_input, error, and idle status semantics", () => {
    expect(
      renderToStaticMarkup(<StatusDot session={{ status: "waiting_input", has_unread: false }} />)
    ).toContain("bg-warning-solid animate-pulse");
    const errDot = renderToStaticMarkup(
      <StatusDot session={{ status: "error", has_unread: false, last_error: "API EOF" }} />
    );
    expect(errDot).toContain("bg-danger-solid");
    expect(errDot).toContain('title="API EOF"');
    const errIndicator = renderToStaticMarkup(
      <StatusIndicator session={{ status: "error", has_unread: false, last_error: "API EOF" }} />
    );
    expect(errIndicator).toContain("bg-danger-solid");
    expect(errIndicator).toContain('title="API EOF"');
    expect(errIndicator).toContain("Error");
    expect(
      renderToStaticMarkup(<StatusDot session={{ status: "idle", has_unread: false }} />)
    ).toContain("bg-fg-faint");

    expect(
      renderToStaticMarkup(<StatusIndicator session={{ status: "idle", has_unread: false }} />)
    ).toBe("");
    const idleIndicator = renderToStaticMarkup(
      <StatusIndicator session={{ status: "idle", has_unread: false }} showIdle />
    );
    expect(idleIndicator).toContain("bg-fg-faint");
    expect(idleIndicator).toContain("Idle");
  });
});

describe("Web UI surfaces use AgentIcon and preserve status lights", () => {
  const sessions: SessionSummary[] = [
    makeSession({
      session_id: "s-run",
      agent_type: "codex",
      status: "running",
      pinned: true,
    }),
    makeSession({
      session_id: "s-unread",
      agent_type: "agy",
      status: "idle",
      has_unread: true,
    }),
    makeSession({
      session_id: "s-wait",
      agent_type: "omp",
      status: "waiting_input",
    }),
  ];

  it("WorkspaceView renders AgentIcon SVG marks separated from running/unread/waiting lights", () => {
    const html = renderToStaticMarkup(
      <WorkspaceView
        machines={[sampleMachine]}
        sessions={sessions}
        selectedMachineId="m-1"
        expandedProjectIds={{ "m-1:proj-1": true }}
        activeSessionKey={null}
        onToggleExpandProject={() => {}}
        onOpenProjectHistory={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onOpenAddMachine={() => {}}
        onOpenNewSession={() => {}}
      />
    );
    expect(html).toContain('data-agent-icon="codex"');
    expect(html).toContain('data-agent-icon="agy"');
    expect(html).toContain('data-agent-icon="omp"');
    expect(html).toContain("bg-info-solid animate-pulse");
    expect(html).toContain("bg-warning-solid animate-pulse");
    expect(html).toContain("bg-success-solid");
    expect(html).toContain("1 unread");
  });

  it("DesktopSidebar renders AgentIcon in project row, pinned list, and expanded sessions", () => {
    const html = renderToStaticMarkup(
      <DesktopSidebar
        machines={[sampleMachine]}
        sessions={sessions}
        actionableCount={2}
        section="workspace"
        selectedMachineId="m-1"
        expandedProjectIds={{ "m-1:proj-1": true }}
        focusedProject={null}
        activeSessionKey={null}
        onOpenInbox={() => {}}
        onOpenTasks={() => {}}
        onToggleExpandProject={() => {}}
        onOpenProjectHistory={() => {}}
        onSelectSession={() => {}}
      />
    );
    expect(html).toContain('data-agent-icon="codex"');
    expect(html).toContain('data-agent-icon="agy"');
    expect(html).toContain('data-agent-icon="omp"');
    expect(html).toContain("bg-info-solid animate-pulse");
    expect(html).toContain("bg-success-solid");
  });

  it("PinnedStrip renders AgentIcon alongside StatusDot and agent label", () => {
    const html = renderToStaticMarkup(
      <PinnedStrip pinnedSessions={[sessions[0]]} onSelectSession={() => {}} />
    );
    expect(html).toContain('data-agent-icon="codex"');
    expect(html).toContain("bg-info-solid animate-pulse");
    expect(html).toContain(">codex<");
  });

  it("ProjectDetailView renders AgentIcon in agent filter pills", () => {
    const html = renderToStaticMarkup(
      <ProjectDetailView
        machine={sampleMachine}
        sessions={sessions}
        machineId="m-1"
        projectId="proj-1"
        agentFilter="all"
        showAutomated={false}
        activeSessionKey={null}
        onBack={() => {}}
        onChangeAgentFilter={() => {}}
        onToggleShowAutomated={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onOpenNewSession={() => {}}
      />
    );
    expect(html).toContain('data-agent-icon="codex"');
    expect(html).toContain('data-agent-icon="agy"');
    expect(html).toContain('data-agent-icon="omp"');
    expect(html).toContain("bg-info-solid animate-pulse");
    expect(html).toContain("bg-success-solid");
  });

  it("surfaces error counts and error snippets across WorkspaceView, DesktopSidebar, InboxView, and ProjectDetailView", () => {
    const errSessions: SessionSummary[] = [
      ...sessions,
      makeSession({
        session_id: "s-err",
        agent_type: "kimi-code",
        status: "error",
        last_error: "API error (attempt 8/8): unexpected EOF",
        last_error_at: Math.floor(Date.now() / 1000),
      }),
    ];

    const workspaceHtml = renderToStaticMarkup(
      <WorkspaceView
        machines={[sampleMachine]}
        sessions={errSessions}
        selectedMachineId="m-1"
        expandedProjectIds={{ "m-1:proj-1": true }}
        activeSessionKey={null}
        onToggleExpandProject={() => {}}
        onOpenProjectHistory={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onOpenAddMachine={() => {}}
        onOpenNewSession={() => {}}
      />
    );
    expect(workspaceHtml).toContain("1 error");
    expect(workspaceHtml).toContain("bg-danger-solid");
    expect(workspaceHtml).toContain("API error (attempt 8/8): unexpected EOF");

    const sidebarHtml = renderToStaticMarkup(
      <DesktopSidebar
        machines={[sampleMachine]}
        sessions={errSessions}
        actionableCount={4}
        section="workspace"
        selectedMachineId="m-1"
        expandedProjectIds={{ "m-1:proj-1": true }}
        focusedProject={null}
        activeSessionKey={null}
        onOpenInbox={() => {}}
        onOpenTasks={() => {}}
        onToggleExpandProject={() => {}}
        onOpenProjectHistory={() => {}}
        onSelectSession={() => {}}
      />
    );
    expect(sidebarHtml).toContain("1 interrupted by error");
    expect(sidebarHtml).toContain("bg-danger-solid");

    const inboxHtml = renderToStaticMarkup(
      <InboxView
        machines={[sampleMachine]}
        sessions={errSessions}
        activeSessionKey={null}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
      />
    );
    expect(inboxHtml).toContain("Error");
    expect(inboxHtml).toContain("API error (attempt 8/8): unexpected EOF");

    const detailHtml = renderToStaticMarkup(
      <ProjectDetailView
        machine={sampleMachine}
        sessions={errSessions}
        machineId="m-1"
        projectId="proj-1"
        agentFilter="all"
        showAutomated={false}
        activeSessionKey={null}
        onBack={() => {}}
        onChangeAgentFilter={() => {}}
        onToggleShowAutomated={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onOpenNewSession={() => {}}
      />
    );
    expect(detailHtml).toContain("API error (attempt 8/8): unexpected EOF");
  });
});
