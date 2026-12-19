import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { PendingInteraction } from "@hydra/protocol";
import { I18nProvider } from "../i18n/index.js";
import {
  InteractionCard,
  approvalOptionAppearance,
  shouldOfferPreviewToggle,
} from "./InteractionCard.js";

function makeApprovalInteraction(
  overrides: Partial<PendingInteraction> = {}
): PendingInteraction {
  return {
    interaction_id: "int-1",
    machine_id: "m-1",
    agent_type: "codex",
    session_id: "sess-1",
    kind: "approval",
    title: "Run shell command",
    summary: "git status",
    options: [
      { id: "allow-once", label: "Allow", scope: "once", style: "primary" },
      { id: "allow-session", label: "Allow for session", scope: "session", style: "secondary" },
      { id: "reject", label: "Reject", scope: "reject", style: "danger" },
    ],
    created_at: 1797414000,
    ...overrides,
  };
}

describe("InteractionCard", () => {
  it("visually distinguishes session, once, and reject option scopes and falls back when scope is absent", () => {
    const once = approvalOptionAppearance({ id: "1", label: "Allow", scope: "once" });
    const session = approvalOptionAppearance({ id: "2", label: "Allow always", scope: "session" });
    const reject = approvalOptionAppearance({ id: "3", label: "Reject", scope: "reject" });
    const fallbackPrimary = approvalOptionAppearance({
      id: "4",
      label: "Primary",
      style: "primary",
    });
    const fallbackDanger = approvalOptionAppearance({
      id: "5",
      label: "Danger",
      style: "danger",
    });
    const fallbackNeutral = approvalOptionAppearance({ id: "6", label: "Neutral" });

    expect(session.buttonClass).toContain("border-warning-line");
    expect(session.buttonClass).toContain("bg-warning-subtle");
    expect(session.badgeLabel).toBe("Session");

    expect(once.buttonClass).toContain("border-success-line");
    expect(once.badgeLabel).toBe("Once");

    expect(reject.buttonClass).toContain("border-danger-line");
    expect(reject.badgeLabel).toBeNull();

    expect(fallbackPrimary.buttonClass).toContain("border-success-line");
    expect(fallbackPrimary.badgeLabel).toBeNull();
    expect(fallbackDanger.buttonClass).toContain("border-danger-line");
    expect(fallbackNeutral.buttonClass).toContain("border-line");

    const html = renderToStaticMarkup(
      <InteractionCard
        interactions={[makeApprovalInteraction()]}
        submittingId={null}
        onRespond={vi.fn()}
      />
    );
    expect(html).toContain('data-option-scope="once"');
    expect(html).toContain('data-option-scope="session"');
    expect(html).toContain('data-option-scope="reject"');
    expect(html).toContain(">Session<");
    expect(html).toContain(">Once<");
    expect(html).toContain("border-warning-line");
    expect(html).not.toContain('data-testid="interaction-preview-toggle"');
  });

  it("offers expandable full-command preview toggle when summary or detail is long or multiline", () => {
    expect(shouldOfferPreviewToggle("git status")).toBe(false);
    expect(shouldOfferPreviewToggle("a".repeat(140))).toBe(true);
    expect(shouldOfferPreviewToggle("line1\nline2\nline3\nline4")).toBe(true);
    expect(shouldOfferPreviewToggle("short", "d".repeat(150))).toBe(true);

    const longCommand = `bash -lc "${"echo hello && ".repeat(15)}done"`;
    const html = renderToStaticMarkup(
      <InteractionCard
        interactions={[
          makeApprovalInteraction({
            summary: longCommand,
            detail: "Working dir: /Users/dev/project\nExtra argument payload:\n" + "x".repeat(130),
          }),
        ]}
        submittingId={null}
        onRespond={vi.fn()}
      />
    );
    expect(html).toContain('data-testid="interaction-summary-preview"');
    expect(html).toContain('data-testid="interaction-detail-preview"');
    expect(html).toContain('data-testid="interaction-preview-toggle"');
    expect(html).toContain('aria-expanded="false"');
    expect(html).toContain("Expand full command");
    expect(html).toContain("max-h-28");
  });

  it("gracefully renders fallback options when active.options is omitted", () => {
    const html = renderToStaticMarkup(
      <InteractionCard
        interactions={[makeApprovalInteraction({ options: undefined })]}
        submittingId={null}
        onRespond={vi.fn()}
      />
    );
    expect(html).toContain('data-option-scope="once"');
    expect(html).toContain('data-option-scope="reject"');
  });

  it("renders a secondary Cancel button in question mode alongside submit in EN and zh-CN", () => {
    const questionInteraction = makeApprovalInteraction({
      interaction_id: "int-q-1",
      kind: "question",
      title: "Select target",
      questions: [
        {
          id: "q1",
          prompt: "Which target?",
          allow_custom_text: true,
          options: [{ id: "dev", label: "Dev" }],
        },
      ],
    });
    const enHtml = renderToStaticMarkup(
      <InteractionCard
        interactions={[questionInteraction]}
        submittingId={null}
        onRespond={vi.fn()}
      />
    );
    expect(enHtml).toContain('data-testid="interaction-question-cancel"');
    expect(enHtml).toContain(">Cancel<");
    expect(enHtml).toContain("Submit Answer");
    expect(enHtml).toContain("Or type a custom answer...");

    const zhHtml = renderToStaticMarkup(
      <I18nProvider initialLocale="zh-CN">
        <InteractionCard
          interactions={[questionInteraction]}
          submittingId={null}
          onRespond={vi.fn()}
        />
      </I18nProvider>
    );
    expect(zhHtml).toContain(">取消<");
    expect(zhHtml).toContain("提交回答");
    expect(zhHtml).toContain("或输入自定义回答...");
  });
});
