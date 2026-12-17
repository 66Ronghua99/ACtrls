import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { BotSummary } from "@hydra/protocol";
import {
  BotCardView,
  SOUL_PREVIEW_TRUNCATION_RUNES,
  isSoulPreviewTruncated,
} from "./BotRegistryPanels.js";

function extractText(node: React.ReactNode): string {
  if (node === null || node === undefined || typeof node === "boolean") return "";
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (Array.isArray(node)) return node.map(extractText).join("");
  if (React.isValidElement<{ children?: React.ReactNode }>(node)) {
    return extractText(node.props.children);
  }
  return "";
}

function findButton(
  node: React.ReactNode,
  label: string
): React.ReactElement<{ onClick?: () => unknown }> {
  let found: React.ReactElement<{ onClick?: () => unknown }> | undefined;
  const walk = (n: React.ReactNode) => {
    if (n === null || n === undefined || typeof n === "boolean" || found) return;
    if (Array.isArray(n)) {
      for (const child of n) walk(child);
      return;
    }
    if (React.isValidElement<{ children?: React.ReactNode; onClick?: () => unknown }>(n)) {
      if (n.type === "button" && extractText(n.props.children).trim() === label) {
        found = n;
        return;
      }
      walk(n.props.children);
    }
  };
  walk(node);
  if (!found) throw new Error(`button ${label} not found`);
  return found;
}

function makeUntrustedBot(overrides: Partial<BotSummary> = {}): BotSummary {
  return {
    id: "dev-bot",
    scope_root: "/repo/hydra",
    project_name: "Hydra",
    name: "Dev Bot",
    description: "Implements features in worktrees",
    enabled: false,
    trust_status: "untrusted",
    config_hash: "sha256-hash-1",
    accepts: ["dev.code"],
    emits: ["code.review"],
    group_id: "grp-1",
    runtime: { cli: "agy", model: "gemini-4-neon", effort: "high" },
    workspace: { mode: "worktree" },
    permissions: {
      cli_permission: "workspace-write",
      emit_tasks: true,
      notify_owner: true,
      approval_on_start: false,
      approval_on_complete: false,
    },
    gate_commands: ["go test -race ./...", "pnpm --dir web test"],
    soul_preview: "# Dev Bot\nWrite clean, minimal diffs and run all tests.",
    max_concurrency: 2,
    max_retries: 1,
    max_hops: 5,
    active_runs: 0,
    ...overrides,
  };
}

describe("BotRegistryPanels Trust/Re-Trust preview panel", () => {
  it("opens preview on Trust/Re-Trust click instead of signing trust_bot immediately", () => {
    const onOpenTrustPreview = vi.fn();
    const onCancelTrustPreview = vi.fn();
    const onSignedAction = vi.fn();
    const bot = makeUntrustedBot();

    const tree = BotCardView({
      bot,
      showScopeBadge: false,
      busyAction: false,
      expanded: false,
      onToggleExpand: vi.fn(),
      trustPreviewOpen: false,
      onOpenTrustPreview,
      onCancelTrustPreview,
      onOpenMemory: vi.fn(),
      onSignedAction,
    });

    findButton(tree, "Trust").props.onClick?.();
    expect(onOpenTrustPreview).toHaveBeenCalledTimes(1);
    expect(onSignedAction).not.toHaveBeenCalled();
  });

  it("displays cli_permission, workspace.mode, gate_commands, and soul_preview in the confirmation panel and signs trust_bot only on confirm", () => {
    const onCancelTrustPreview = vi.fn();
    const onSignedAction = vi.fn();
    const bot = makeUntrustedBot({
      trust_status: "modified",
      permissions: {
        cli_permission: "full-access",
        emit_tasks: true,
        notify_owner: true,
        approval_on_start: false,
        approval_on_complete: false,
      },
      workspace: { mode: "branch_worktree" },
      gate_commands: ["go vet ./...", "go test -race ./..."],
      soul_preview: "# Modified Soul\nOnly touch owned files.",
    });

    const html = renderToStaticMarkup(
      <BotCardView
        bot={bot}
        showScopeBadge={false}
        busyAction={false}
        expanded={false}
        onToggleExpand={vi.fn()}
        trustPreviewOpen={true}
        onOpenTrustPreview={vi.fn()}
        onCancelTrustPreview={onCancelTrustPreview}
        onOpenMemory={vi.fn()}
        onSignedAction={onSignedAction}
      />
    );

    expect(html).toContain('data-testid="bot-trust-preview-dev-bot"');
    expect(html).toContain("full-access");
    expect(html).toContain("branch_worktree");
    expect(html).toContain("go vet ./...");
    expect(html).toContain("go test -race ./...");
    expect(html).toContain("# Modified Soul");
    expect(html).toContain("Only touch owned files.");
    expect(html).not.toContain('data-testid="bot-soul-truncated-dev-bot"');

    const tree = BotCardView({
      bot,
      showScopeBadge: false,
      busyAction: false,
      expanded: false,
      onToggleExpand: vi.fn(),
      trustPreviewOpen: true,
      onOpenTrustPreview: vi.fn(),
      onCancelTrustPreview,
      onOpenMemory: vi.fn(),
      onSignedAction,
    });

    findButton(tree, "Cancel").props.onClick?.();
    expect(onCancelTrustPreview).toHaveBeenCalledTimes(1);
    expect(onSignedAction).not.toHaveBeenCalled();

    findButton(tree, "Confirm Re-Trust").props.onClick?.();
    expect(onSignedAction).toHaveBeenCalledWith("trust_bot", {
      scope_root: "/repo/hydra",
      bot_id: "dev-bot",
      config_hash: "sha256-hash-1",
      enabled: true,
    });
  });

  it("shows truncation note when soul_preview is >= 1500 runes", () => {
    const longSoul = "a".repeat(SOUL_PREVIEW_TRUNCATION_RUNES);
    expect(isSoulPreviewTruncated("short")).toBe(false);
    expect(isSoulPreviewTruncated(longSoul)).toBe(true);
    expect(isSoulPreviewTruncated("你".repeat(SOUL_PREVIEW_TRUNCATION_RUNES))).toBe(true);

    const html = renderToStaticMarkup(
      <BotCardView
        bot={makeUntrustedBot({ soul_preview: longSoul })}
        showScopeBadge={false}
        busyAction={false}
        expanded={false}
        onToggleExpand={vi.fn()}
        trustPreviewOpen={true}
        onOpenTrustPreview={vi.fn()}
        onCancelTrustPreview={vi.fn()}
        onOpenMemory={vi.fn()}
        onSignedAction={vi.fn()}
      />
    );
    expect(html).toContain('data-testid="bot-soul-truncated-dev-bot"');
    expect(html).toContain("Truncated at 1,500 chars");
  });
});
