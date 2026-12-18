import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { BotSummary } from "@hydra/protocol";
import {
  BotCardView,
  BotGroupCard,
  BulkTrustConfirmPanel,
  GlobalBotsSection,
  SOUL_PREVIEW_TRUNCATION_RUNES,
  buildTrustAllActions,
  getTrustableBots,
  isSoulPreviewTruncated,
  trustAllActionLabel,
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

describe("BotRegistryPanels Trust All / Re-Trust All", () => {
  it("filters only untrusted/modified bots without validation errors and builds trust_bot actions", () => {
    const bots = [
      makeUntrustedBot({ id: "dev-bot", trust_status: "modified", config_hash: "h1" }),
      makeUntrustedBot({ id: "review-bot", trust_status: "untrusted", config_hash: "h2" }),
      makeUntrustedBot({ id: "merge-bot", trust_status: "trusted", enabled: true, config_hash: "h3" }),
      makeUntrustedBot({
        id: "broken-bot",
        trust_status: "untrusted",
        validation_error: "invalid yaml",
        config_hash: "h4",
      }),
    ];

    const trustable = getTrustableBots(bots);
    expect(trustable.map((b) => b.id)).toEqual(["dev-bot", "review-bot"]);

    expect(buildTrustAllActions(bots)).toEqual([
      {
        action: "trust_bot",
        payload: {
          scope_root: "/repo/hydra",
          bot_id: "dev-bot",
          config_hash: "h1",
          enabled: true,
        },
      },
      {
        action: "trust_bot",
        payload: {
          scope_root: "/repo/hydra",
          bot_id: "review-bot",
          config_hash: "h2",
          enabled: true,
        },
      },
    ]);
  });

  it("uses Re-Trust All labels when all trustable bots are modified and Trust All otherwise", () => {
    const modifiedOnly = [
      makeUntrustedBot({ id: "a", trust_status: "modified" }),
      makeUntrustedBot({ id: "b", trust_status: "modified" }),
    ];
    expect(trustAllActionLabel(modifiedOnly)).toEqual({
      buttonLabel: "Re-Trust All (2)",
      confirmLabel: "Confirm Re-Trust All (2)",
      verbGerund: "Re-Trusting",
    });

    const mixed = [
      makeUntrustedBot({ id: "a", trust_status: "modified" }),
      makeUntrustedBot({ id: "b", trust_status: "untrusted" }),
    ];
    expect(trustAllActionLabel(mixed)).toEqual({
      buttonLabel: "Trust All (2)",
      confirmLabel: "Confirm Trust All (2)",
      verbGerund: "Trusting",
    });
  });

  it("renders BulkTrustConfirmPanel with bot summaries and invokes confirm/cancel handlers", () => {
    const onCancel = vi.fn();
    const onConfirm = vi.fn();
    const bots = [
      makeUntrustedBot({ id: "dev-bot", name: "Dev Bot", trust_status: "modified" }),
      makeUntrustedBot({
        id: "review-bot",
        name: "Review Bot",
        trust_status: "modified",
        workspace: { mode: "inherit_worktree" },
      }),
    ];

    const html = renderToStaticMarkup(
      <BulkTrustConfirmPanel
        bots={bots}
        busyAction={false}
        onCancel={onCancel}
        onConfirm={onConfirm}
      />
    );
    expect(html).toContain('data-testid="bulk-trust-preview"');
    expect(html).toContain("Dev Bot");
    expect(html).toContain("Review Bot");
    expect(html).toContain("inherit_worktree");
    expect(html).toContain("Confirm Re-Trust All (2)");

    const tree = BulkTrustConfirmPanel({
      bots,
      busyAction: false,
      onCancel,
      onConfirm,
    });
    findButton(tree, "Cancel").props.onClick?.();
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(onConfirm).not.toHaveBeenCalled();

    findButton(tree, "Confirm Re-Trust All (2)").props.onClick?.();
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("shows Trust All button in GlobalBotsSection and BotGroupCard when trustable bots exist", () => {
    const bots = [
      makeUntrustedBot({ id: "dev-bot", trust_status: "modified" }),
      makeUntrustedBot({ id: "review-bot", trust_status: "modified" }),
    ];
    const globalHtml = renderToStaticMarkup(
      <GlobalBotsSection
        bots={bots}
        hasAnyTasksOrGroups={true}
        expandedOverride={true}
        onToggleExpanded={vi.fn()}
        copiedPrompt={false}
        busyAction={false}
        onCopyInitPrompt={vi.fn()}
        onOpenMemory={vi.fn()}
        onSignedAction={vi.fn()}
      />
    );
    expect(globalHtml).toContain("Re-Trust All (2)");

    const botById = new Map(bots.map((b) => [`${b.scope_root}|${b.id}`, b]));
    const groupHtml = renderToStaticMarkup(
      <BotGroupCard
        group={{
          id: "grp-1",
          name: "Dev Pipeline",
          scope_root: "/repo/hydra",
          bot_ids: ["dev-bot", "review-bot"],
          entry_types: ["dev.code"],
          has_cycle: true,
          edges: [],
        }}
        botById={botById}
        busyAction={false}
        onDispatchEntry={vi.fn()}
        onOpenMemory={vi.fn()}
        onSignedAction={vi.fn()}
      />
    );
    expect(groupHtml).toContain("Re-Trust All (2)");
  });
});
