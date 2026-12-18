import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { SessionSummary } from "@hydra/protocol";
import { SessionChatHeader, type SessionChatHeaderProps } from "./SessionChatHeader.js";

const hookHarness = vi.hoisted(() => ({
  slots: [] as unknown[],
  cursor: 0,
  effects: [] as Array<{ deps: unknown[] | undefined; fn: () => void | (() => void) }>,
  prevDeps: [] as Array<unknown[] | undefined>,
  cleanups: [] as Array<(() => void) | undefined>,
}));

vi.mock("react", async (importOriginal) => {
  const actual = await importOriginal<typeof import("react")>();
  const useState = ((init: unknown) => {
    const idx = hookHarness.cursor++;
    if (idx >= hookHarness.slots.length) {
      hookHarness.slots.push(typeof init === "function" ? (init as () => unknown)() : init);
    }
    const setState = (next: unknown) => {
      hookHarness.slots[idx] =
        typeof next === "function"
          ? (next as (prev: unknown) => unknown)(hookHarness.slots[idx])
          : next;
    };
    return [hookHarness.slots[idx], setState];
  }) as unknown as typeof actual.useState;
  const useEffect = ((fn: () => void | (() => void), deps?: unknown[]) => {
    hookHarness.effects.push({ deps, fn });
  }) as unknown as typeof actual.useEffect;
  return {
    ...actual,
    default: { ...actual, useState, useEffect },
    useState,
    useEffect,
  };
});

function resetHarness() {
  for (const cleanup of hookHarness.cleanups) {
    cleanup?.();
  }
  hookHarness.slots = [];
  hookHarness.cursor = 0;
  hookHarness.effects = [];
  hookHarness.prevDeps = [];
  hookHarness.cleanups = [];
}

function depsChanged(prev: unknown[] | undefined, next: unknown[] | undefined): boolean {
  if (!prev || !next || prev.length !== next.length) return true;
  return next.some((v, i) => !Object.is(v, prev[i]));
}

function renderWithHooks(props: SessionChatHeaderProps): React.ReactElement {
  hookHarness.cursor = 0;
  hookHarness.effects = [];
  const tree = SessionChatHeader(props) as React.ReactElement;
  hookHarness.effects.forEach((eff, idx) => {
    if (depsChanged(hookHarness.prevDeps[idx], eff.deps)) {
      hookHarness.cleanups[idx]?.();
      const cleanup = eff.fn();
      hookHarness.cleanups[idx] = typeof cleanup === "function" ? cleanup : undefined;
      hookHarness.prevDeps[idx] = eff.deps;
    }
  });
  return tree;
}

function findElements(
  node: React.ReactNode,
  predicate: (el: React.ReactElement<Record<string, unknown>>) => boolean
): Array<React.ReactElement<Record<string, unknown>>> {
  const out: Array<React.ReactElement<Record<string, unknown>>> = [];
  const walk = (n: React.ReactNode) => {
    if (n === null || n === undefined || typeof n === "boolean") return;
    if (Array.isArray(n)) {
      for (const child of n) walk(child);
      return;
    }
    if (React.isValidElement<Record<string, unknown>>(n)) {
      if (predicate(n)) out.push(n);
      walk(n.props.children as React.ReactNode);
    }
  };
  walk(node);
  return out;
}

function makeSession(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    machine_id: "m-1",
    agent_type: "agy",
    project_id: "p-1",
    project_name: "Hydra",
    project_path: "/tmp/Hydra",
    is_git_repo: true,
    session_id: "sess-1",
    title: "Refactor chat view",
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

function makeProps(overrides: Partial<SessionChatHeaderProps> = {}): SessionChatHeaderProps {
  const session = overrides.session ?? makeSession();
  return {
    session,
    effectiveSession: overrides.effectiveSession ?? session,
    sessionKey: "m-1:agy:sess-1",
    pinnedSessions: [],
    embeddedInTab: false,
    externalSourceLabel: "",
    isActiveTurn: false,
    isNativeControl: true,
    hasLocalTmux: false,
    showTmux: false,
    watchBusy: false,
    forkBusySeq: null,
    abortBusy: false,
    onBack: vi.fn(),
    onSelectSession: vi.fn(),
    onTogglePin: vi.fn(),
    onToggleWatch: vi.fn(),
    onOpenFilesDesktop: vi.fn(),
    onOpenFilesMobile: vi.fn(),
    onOpenDiffDesktop: vi.fn(),
    onOpenDiffMobile: vi.fn(),
    onForkSession: vi.fn(),
    onToggleTmux: vi.fn(),
    onAbort: vi.fn(),
    ...overrides,
  };
}

afterEach(() => {
  resetHarness();
});

describe("SessionChatHeader", () => {
  it("renders standalone vs embeddedInTab layouts, external source badge, stop button, and pinned strip", () => {
    const s1 = makeSession({ session_id: "sess-1", title: "Alpha", pinned: true, watched: true });
    const s2 = makeSession({ session_id: "sess-2", title: "Beta", pinned: true });

    const standaloneHtml = renderToStaticMarkup(
      <SessionChatHeader
        {...makeProps({
          session: s1,
          pinnedSessions: [s1, s2],
          externalSourceLabel: "Orca",
          isActiveTurn: true,
          hasLocalTmux: true,
          showTmux: false,
        })}
      />
    );
    expect(standaloneHtml).toContain('aria-label="Back"');
    expect(standaloneHtml).toContain("Alpha");
    expect(standaloneHtml).toContain("Orca");
    expect(standaloneHtml).toContain("Watching");
    expect(standaloneHtml).toContain("Files");
    expect(standaloneHtml).toContain("Diff");
    expect(standaloneHtml).toContain("Fork");
    expect(standaloneHtml).toContain('data-testid="session-stop-button"');
    expect(standaloneHtml).toContain("Stop");
    expect(standaloneHtml).toContain("Beta"); // PinnedStrip renders when >= 2 pinned sessions

    resetHarness();
    const embeddedHtml = renderToStaticMarkup(
      <SessionChatHeader
        {...makeProps({
          session: makeSession({ is_git_repo: false }),
          embeddedInTab: true,
          isActiveTurn: false,
        })}
      />
    );
    expect(embeddedHtml).not.toContain('aria-label="Back"');
    expect(embeddedHtml).not.toContain('aria-label="Diff"');
    expect(embeddedHtml).not.toContain('data-testid="session-stop-button"');
  });

  it("toggles mobile overflow menu, invokes mobile handlers, and closes when sessionKey changes", () => {
    const props = makeProps({
      session: makeSession({ pane_id: "%7", control_mode: "local_tmux" }),
      isNativeControl: false,
      hasLocalTmux: true,
      showTmux: false,
    });

    let tree = renderWithHooks(props);
    expect(findElements(tree, (el) => el.props.role === "menu")).toHaveLength(0);

    const toggleBtn = findElements(tree, (el) => el.props["aria-label"] === "Session tools")[0];
    expect(toggleBtn.props["aria-expanded"]).toBe(false);
    (toggleBtn.props.onClick as () => void)();

    tree = renderWithHooks(props);
    expect(findElements(tree, (el) => el.props.role === "menu")).toHaveLength(1);

    // Fork menuitem should be disabled because isNativeControl is false
    const menuItems = findElements(tree, (el) => el.props.role === "menuitem");
    const forkItem = menuItems.find((el) =>
      JSON.stringify(el.props.children).includes("Fork Session")
    );
    expect(forkItem?.props.disabled).toBe(true);

    // Click Browse Files -> invokes mobile handler and closes menu
    const filesItem = menuItems.find((el) =>
      JSON.stringify(el.props.children).includes("Browse Files")
    );
    (filesItem?.props.onClick as () => void)();
    expect(props.onOpenFilesMobile).toHaveBeenCalledTimes(1);
    expect(props.onOpenFilesDesktop).not.toHaveBeenCalled();

    tree = renderWithHooks(props);
    expect(findElements(tree, (el) => el.props.role === "menu")).toHaveLength(0);

    // Re-open menu, then switch sessionKey -> effect closes menu
    const reopenBtn = findElements(tree, (el) => el.props["aria-label"] === "Session tools")[0];
    (reopenBtn.props.onClick as () => void)();
    tree = renderWithHooks(props);
    expect(findElements(tree, (el) => el.props.role === "menu")).toHaveLength(1);

    renderWithHooks({ ...props, sessionKey: "m-1:agy:sess-2" });
    tree = renderWithHooks({ ...props, sessionKey: "m-1:agy:sess-2" });
    expect(findElements(tree, (el) => el.props.role === "menu")).toHaveLength(0);
  });
});
