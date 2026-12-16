import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { MachineInfo } from "@hydra/protocol";
import { GlobalMachineSelector } from "./GlobalMachineSelector.js";
import { DesktopSidebar } from "./DesktopSidebar.js";
import { WorkspaceView } from "../views/WorkspaceView.js";

const m1: MachineInfo = {
  machine_id: "m-1",
  name: "mac-mini",
  os: "darwin",
  mode: "control",
  online: true,
  last_seen_at: 1796220000,
};

const m2: MachineInfo = {
  machine_id: "m-2",
  name: "aliyun-box",
  os: "linux",
  mode: "readonly",
  online: true,
  last_seen_at: 1796220000,
};

describe("GlobalMachineSelector & single-source machine selection", () => {
  it("renders active machine, mode toggle, and other-machine unread indicator", () => {
    const html = renderToStaticMarkup(
      <GlobalMachineSelector
        machines={[m1, m2]}
        activeMachine={m1}
        unreadByMachine={{ "m-2": 3 }}
        onSelectMachine={() => {}}
        onToggleMode={() => {}}
        onOpenAddMachine={() => {}}
      />
    );
    expect(html).toContain('aria-label="Select active machine"');
    expect(html).toContain('aria-haspopup="menu"');
    expect(html).toContain("mac-mini");
    expect(html).toContain("darwin");
    expect(html).toContain("Control");
    expect(html).toContain("3 unread on other machine(s)");
    expect(html).toContain("sr-only");
    expect(html).not.toContain('data-testid="other-machine-needs-you-dot"');
  });

  it("renders amber Needs You trigger indicator for other machines and dropdown badges alongside unread", () => {
    const triggerHtml = renderToStaticMarkup(
      <GlobalMachineSelector
        machines={[m1, m2]}
        activeMachine={m1}
        unreadByMachine={{ "m-1": 1, "m-2": 3 }}
        tasksNeedsYouByMachine={{ "m-1": 2, "m-2": 4 }}
        onSelectMachine={() => {}}
        onToggleMode={() => {}}
        onOpenAddMachine={() => {}}
      />
    );
    expect(triggerHtml).toContain('data-testid="other-machine-needs-you-dot"');
    expect(triggerHtml).toContain("bg-warning-solid");
    expect(triggerHtml).toContain("4 task approval(s) on other machine(s)");
    expect(triggerHtml).toContain("3 unread on other machine(s)");

    // Active-only Needs You should NOT show the other-machine trigger dot.
    const activeOnlyHtml = renderToStaticMarkup(
      <GlobalMachineSelector
        machines={[m1, m2]}
        activeMachine={m1}
        unreadByMachine={{}}
        tasksNeedsYouByMachine={{ "m-1": 2, "m-2": 0 }}
        onSelectMachine={() => {}}
        onToggleMode={() => {}}
        onOpenAddMachine={() => {}}
      />
    );
    expect(activeOnlyHtml).not.toContain('data-testid="other-machine-needs-you-dot"');

    // Open dropdown displays per-machine amber Needs You pill alongside emerald unread pill.
    const openHtml = renderToStaticMarkup(
      <GlobalMachineSelector
        machines={[m1, m2]}
        activeMachine={m1}
        unreadByMachine={{ "m-1": 1, "m-2": 3 }}
        tasksNeedsYouByMachine={{ "m-1": 2, "m-2": 4 }}
        onSelectMachine={() => {}}
        onToggleMode={() => {}}
        onOpenAddMachine={() => {}}
        defaultOpen
      />
    );
    expect(openHtml).toContain('data-testid="machine-needs-you-m-1"');
    expect(openHtml).toContain('title="2 task(s) need you"');
    expect(openHtml).toContain('data-testid="machine-needs-you-m-2"');
    expect(openHtml).toContain('title="4 task(s) need you"');
    expect(openHtml).toContain("bg-warning-subtle");
    expect(openHtml).toContain("text-warning");
    expect(openHtml).toContain("bg-success-subtle");
  });

  it("renders Add Machine CTA when no machines are enrolled", () => {
    const html = renderToStaticMarkup(
      <GlobalMachineSelector
        machines={[]}
        activeMachine={null}
        unreadByMachine={{}}
        onSelectMachine={() => {}}
        onToggleMode={() => {}}
        onOpenAddMachine={() => {}}
      />
    );
    expect(html).toContain("Add Machine");
    expect(html).not.toContain('aria-label="Select active machine"');
  });

  it("renders a single Settings button with combined skills and release update dot", () => {
    const noDotHtml = renderToStaticMarkup(
      <GlobalMachineSelector
        machines={[m1]}
        activeMachine={m1}
        unreadByMachine={{}}
        onSelectMachine={() => {}}
        onToggleMode={() => {}}
        onOpenAddMachine={() => {}}
        onOpenSettings={() => {}}
        skillsNeedsUpdate={false}
        releaseUpdateAvailable={false}
      />
    );
    expect(noDotHtml).toContain('aria-label="Settings"');
    expect(noDotHtml).not.toContain('data-testid="settings-update-dot"');

    const releaseDotHtml = renderToStaticMarkup(
      <GlobalMachineSelector
        machines={[]}
        activeMachine={null}
        unreadByMachine={{}}
        onSelectMachine={() => {}}
        onToggleMode={() => {}}
        onOpenAddMachine={() => {}}
        onOpenSettings={() => {}}
        skillsNeedsUpdate={false}
        releaseUpdateAvailable={true}
      />
    );
    expect(releaseDotHtml).toContain('aria-label="Settings"');
    expect(releaseDotHtml).toContain('data-testid="settings-update-dot"');
    expect(releaseDotHtml).toContain("System Update available");

    const skillsDotHtml = renderToStaticMarkup(
      <GlobalMachineSelector
        machines={[m1]}
        activeMachine={m1}
        unreadByMachine={{}}
        onSelectMachine={() => {}}
        onToggleMode={() => {}}
        onOpenAddMachine={() => {}}
        onOpenSettings={() => {}}
        skillsNeedsUpdate={true}
        releaseUpdateAvailable={false}
      />
    );
    expect(skillsDotHtml).toContain('data-testid="settings-update-dot"');
    expect(skillsDotHtml).toContain("Hydra Platform Skills");
  });

  it("constrains containerRef and trigger button width in compact mode to avoid overlapping Shield and Settings", () => {
    const compactHtml = renderToStaticMarkup(
      <GlobalMachineSelector
        machines={[
          {
            ...m1,
            name: "very-long-development-machine-hostname-that-must-truncate",
          },
          m2,
        ]}
        activeMachine={{
          ...m1,
          name: "very-long-development-machine-hostname-that-must-truncate",
        }}
        unreadByMachine={{}}
        onSelectMachine={() => {}}
        onToggleMode={() => {}}
        onOpenAddMachine={() => {}}
        onOpenSettings={() => {}}
        compact
        defaultOpen
      />
    );

    // Outer wrapper and containerRef flex-shrink with explicit max-w cap so Shield & Settings stay unoccluded.
    expect(compactHtml).toMatch(/<div class="[^"]*min-w-0[^"]*flex-1[^"]*max-w-\[165px\][^"]*">/);
    // Trigger button fills its constrained container and clips overflow instead of overflowing into siblings.
    expect(compactHtml).toMatch(
      /<button[^>]*aria-label="Select active machine"[^>]*class="[^"]*w-full[^"]*max-w-full[^"]*overflow-hidden[^"]*h-7 sm:h-8[^"]*"/
    );
    // Shield and Settings buttons remain rendered alongside the selector at matching compact size.
    expect(compactHtml).toContain('aria-label="Switch machine to Read-Only mode"');
    expect(compactHtml).toContain('aria-label="Settings"');
    expect(compactHtml).toContain("h-7 w-7 sm:h-8 sm:w-8");
    // Dropdown menu clamps width to viewport on narrow phones and aligns with compact trigger height.
    expect(compactHtml).toContain("max-w-[calc(100vw-1.5rem)]");
    expect(compactHtml).toContain("top-7 sm:top-8");
  });

  it("omits local machine selectors from DesktopSidebar and WorkspaceView", () => {
    const sidebarHtml = renderToStaticMarkup(
      <DesktopSidebar
        machines={[m1, m2]}
        sessions={[]}
        actionableCount={0}
        section="workspace"
        selectedMachineId="m-1"
        expandedProjectIds={{}}
        focusedProject={null}
        activeSessionKey={null}
        onOpenInbox={() => {}}
        onOpenTasks={() => {}}
        onToggleExpandProject={() => {}}
        onOpenProjectHistory={() => {}}
        onSelectSession={() => {}}
      />
    );
    expect(sidebarHtml).not.toContain("+ Machine");
    expect(sidebarHtml).not.toContain("mac-mini");

    const workspaceHtml = renderToStaticMarkup(
      <WorkspaceView
        machines={[m1, m2]}
        sessions={[]}
        selectedMachineId="m-1"
        expandedProjectIds={{}}
        activeSessionKey={null}
        onToggleExpandProject={() => {}}
        onOpenProjectHistory={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onOpenAddMachine={() => {}}
        onOpenNewSession={() => {}}
      />
    );
    expect(workspaceHtml).toContain("Workspace");
    expect(workspaceHtml).not.toContain("mac-mini");
    expect(workspaceHtml).not.toContain("Enroll New Machine");
  });
});
