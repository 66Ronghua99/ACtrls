import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { DirListResponse, HydraClient } from "@hydra/protocol";
import { DirectoryPicker, UnrestrictedRootWarningBanner } from "./DirectoryPicker.js";

const stateHook = vi.hoisted(() => ({
  slots: [] as unknown[],
  cursor: 0,
  effects: [] as Array<() => void>,
}));

vi.mock("react", async (importOriginal) => {
  const actual = await importOriginal<typeof import("react")>();
  const useState = ((init: unknown) => {
    const idx = stateHook.cursor++;
    if (idx >= stateHook.slots.length) {
      stateHook.slots.push(typeof init === "function" ? (init as () => unknown)() : init);
    }
    const setState = (next: unknown) => {
      stateHook.slots[idx] =
        typeof next === "function"
          ? (next as (prev: unknown) => unknown)(stateHook.slots[idx])
          : next;
    };
    return [stateHook.slots[idx], setState];
  }) as unknown as typeof actual.useState;
  const useRef = ((init: unknown) => ({ current: init })) as unknown as typeof actual.useRef;
  const useCallback = ((fn: unknown) => fn) as unknown as typeof actual.useCallback;
  const useMemo = ((fn: () => unknown) => fn()) as unknown as typeof actual.useMemo;
  const useEffect = ((fn: () => void) => {
    stateHook.effects.push(fn);
  }) as unknown as typeof actual.useEffect;
  return {
    ...actual,
    default: { ...actual, useState, useRef, useCallback, useMemo, useEffect },
    useState,
    useRef,
    useCallback,
    useMemo,
    useEffect,
  };
});

function findDismissButton(
  node: React.ReactNode
): React.ReactElement<{ onClick?: () => void }> | undefined {
  let found: React.ReactElement<{ onClick?: () => void }> | undefined;
  const walk = (n: React.ReactNode) => {
    if (n === null || n === undefined || typeof n === "boolean" || found) return;
    if (Array.isArray(n)) {
      for (const child of n) walk(child);
      return;
    }
    if (
      React.isValidElement<{
        children?: React.ReactNode;
        "aria-label"?: string;
        onClick?: () => void;
        onDismiss?: () => void;
      }>(n)
    ) {
      if (n.type === UnrestrictedRootWarningBanner && n.props.onDismiss) {
        walk(UnrestrictedRootWarningBanner({ onDismiss: n.props.onDismiss }));
        return;
      }
      if (n.type === "button" && n.props["aria-label"] === "Dismiss unrestricted root warning") {
        found = n;
        return;
      }
      walk(n.props.children);
    }
  };
  walk(node);
  return found;
}

describe("DirectoryPicker unrestricted_root_warning banner", () => {
  afterEach(() => {
    stateHook.slots = [];
    stateHook.cursor = 0;
    stateHook.effects = [];
  });

  it("UnrestrictedRootWarningBanner advises narrowing allowed_roots in ~/.hydra/config.yaml and invokes onDismiss", () => {
    const onDismiss = vi.fn();
    const html = renderToStaticMarkup(<UnrestrictedRootWarningBanner onDismiss={onDismiss} />);
    expect(html).toContain('data-testid="unrestricted-root-warning"');
    expect(html).toContain('role="alert"');
    expect(html).toContain("allowed_roots");
    expect(html).toContain("~/.hydra/config.yaml");

    const tree = UnrestrictedRootWarningBanner({ onDismiss });
    const btn = findDismissButton(tree);
    expect(btn).toBeDefined();
    btn?.props.onClick?.();
    expect(onDismiss).toHaveBeenCalledTimes(1);
  });

  it("shows dismissible warning banner when list_dirs returns unrestricted_root_warning=true", async () => {
    const payload: DirListResponse = {
      current_path: "/Users/dev/code",
      parent_path: "/Users/dev",
      home_path: "/Users/dev",
      allowed_roots: ["/"],
      entries: [{ name: "hydra", path: "/Users/dev/code/hydra", is_git_repo: true }],
      unrestricted_root_warning: true,
    };
    const client = {
      rpc: vi.fn(async () => ({ type: "rpc_response", payload })),
    } as unknown as HydraClient;

    const props = {
      client,
      machineId: "m-1",
      selectedPath: "/Users/dev/code",
      recentPaths: [],
      onSelectPath: vi.fn(),
    };

    // Initial render registers mount effect that calls list_dirs
    stateHook.cursor = 0;
    DirectoryPicker(props);
    for (const eff of stateHook.effects.splice(0)) {
      eff();
    }
    await vi.waitFor(() => {
      expect(client.rpc).toHaveBeenCalledWith("m-1", "list_dirs", {
        path: "/Users/dev/code",
        show_hidden: false,
      });
    });

    // Re-render with updated state from list_dirs response
    stateHook.cursor = 0;
    const loadedTree = DirectoryPicker(props);
    const loadedHtml = renderToStaticMarkup(loadedTree);
    expect(loadedHtml).toContain('data-testid="unrestricted-root-warning"');
    expect(loadedHtml).toContain("~/.hydra/config.yaml");

    // Dismiss the banner and re-render
    const dismissBtn = findDismissButton(loadedTree);
    expect(dismissBtn).toBeDefined();
    dismissBtn?.props.onClick?.();

    stateHook.cursor = 0;
    const dismissedTree = DirectoryPicker(props);
    const dismissedHtml = renderToStaticMarkup(dismissedTree);
    expect(dismissedHtml).not.toContain('data-testid="unrestricted-root-warning"');
  });

  it("does not show warning banner when unrestricted_root_warning is false", async () => {
    const payload: DirListResponse = {
      current_path: "/Users/dev/code",
      parent_path: "/Users/dev",
      home_path: "/Users/dev",
      allowed_roots: ["/Users/dev/code"],
      entries: [],
      unrestricted_root_warning: false,
    };
    const client = {
      rpc: vi.fn(async () => ({ type: "rpc_response", payload })),
    } as unknown as HydraClient;

    const props = {
      client,
      machineId: "m-1",
      selectedPath: "/Users/dev/code",
      recentPaths: [],
      onSelectPath: vi.fn(),
    };

    stateHook.cursor = 0;
    DirectoryPicker(props);
    for (const eff of stateHook.effects.splice(0)) {
      eff();
    }
    await vi.waitFor(() => {
      expect(client.rpc).toHaveBeenCalledTimes(1);
    });

    stateHook.cursor = 0;
    const loadedHtml = renderToStaticMarkup(DirectoryPicker(props));
    expect(loadedHtml).not.toContain('data-testid="unrestricted-root-warning"');
  });
});
