import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { ComposerControlStrip } from "./ComposerControlStrip.js";
import { InteractionCard } from "./InteractionCard.js";
import { I18nProvider } from "../i18n/index.js";

describe("ComposerControlStrip", () => {
  it("renders direct permission, model, effort, and mode pills in native mode", () => {
    const html = renderToStaticMarkup(
      React.createElement(ComposerControlStrip, {
        controlMode: "native",
        config: {
          permission_mode: "full-access",
          allow_full_access: true,
          current_model: "gpt-6.2-sol",
          available_models: [
            { id: "gpt-6.2-sol", name: "GPT-6.2-Sol" },
            { id: "gpt-6.2-astra", name: "GPT-6.2-Astra" },
          ],
          current_effort: "xhigh",
          available_efforts: ["low", "medium", "high", "xhigh"],
          current_agent_mode: "plan",
          available_agent_modes: [
            { id: "default", name: "Default" },
            { id: "plan", name: "Plan" },
          ],
          runtime_active: true,
        },
        onUpdateConfig: () => {},
      })
    );
    expect(html).toContain("Full Access");
    expect(html).toContain("GPT-6.2-Sol");
    expect(html).toContain("XHigh");
    expect(html).toContain("Plan");
  });

  it("disables full-access toggle when local machine policy disallows it", () => {
    const html = renderToStaticMarkup(
      React.createElement(ComposerControlStrip, {
        controlMode: "native",
        config: {
          permission_mode: "default",
          allow_full_access: false,
          available_models: [],
          runtime_active: true,
        },
        onUpdateConfig: () => {},
      })
    );
    expect(html).toContain("Default");
    expect(html).toContain("disabled");
  });

  it("shows native takeover action for local_tmux sessions in EN and zh-CN", () => {
    const el = React.createElement(ComposerControlStrip, {
      controlMode: "local_tmux",
      paneId: "%9",
      config: null,
      onUpdateConfig: () => {},
      onTakeoverNative: () => {},
    });
    const enHtml = renderToStaticMarkup(el);
    expect(enHtml).toContain("Local tmux %9");
    expect(enHtml).toContain("Take over natively");

    const zhHtml = renderToStaticMarkup(
      React.createElement(I18nProvider, { initialLocale: "zh-CN" }, el)
    );
    expect(zhHtml).toContain("本地 tmux %9");
    expect(zhHtml).toContain("切为原生接管");
  });
});

describe("InteractionCard", () => {
  it("renders approval card with command summary, queue badge, and decision buttons", () => {
    const html = renderToStaticMarkup(
      React.createElement(InteractionCard, {
        interactions: [
          {
            interaction_id: "int-1",
            machine_id: "m-1",
            agent_type: "codex",
            session_id: "s-1",
            kind: "approval",
            title: "Approve command execution",
            summary: "go test -race ./...",
            options: [
              { id: "accept", label: "Allow once", style: "primary" },
              { id: "acceptForSession", label: "Allow for session", style: "secondary" },
              { id: "decline", label: "Decline", style: "danger" },
            ],
            created_at: 1700000000,
          },
          {
            interaction_id: "int-2",
            machine_id: "m-1",
            agent_type: "codex",
            session_id: "s-1",
            kind: "approval",
            title: "Second approval",
            created_at: 1700000001,
          },
        ],
        submittingId: null,
        onRespond: () => {},
      })
    );
    expect(html).toContain("Approve command execution");
    expect(html).toContain("go test -race ./...");
    expect(html).toContain("Allow once");
    expect(html).toContain("Allow for session");
    expect(html).toContain("Decline");
    expect(html).toContain("1 / 2");
  });

  it("renders ask_user_question card with structured options and custom text input in EN and zh-CN", () => {
    const card = React.createElement(InteractionCard, {
      interactions: [
        {
          interaction_id: "int-q1",
          machine_id: "m-1",
          agent_type: "codex",
          session_id: "s-1",
          kind: "question",
          title: "Deployment Target",
          questions: [
            {
              id: "q_env",
              header: "Environment",
              prompt: "Which target should we deploy to?",
              allow_custom_text: true,
              options: [
                { id: "Staging", label: "Staging", description: "Isolated test environment" },
                { id: "Prod", label: "Prod", description: "Live production" },
              ],
            },
          ],
          created_at: 1700000000,
        },
      ],
      submittingId: null,
      onRespond: () => {},
    });
    const enHtml = renderToStaticMarkup(card);
    expect(enHtml).toContain("Which target should we deploy to?");
    expect(enHtml).toContain("Staging");
    expect(enHtml).toContain("Isolated test environment");
    expect(enHtml).toContain("Submit Answer");
    expect(enHtml).toContain("Or type a custom answer...");

    const zhHtml = renderToStaticMarkup(
      React.createElement(I18nProvider, { initialLocale: "zh-CN" }, card)
    );
    expect(zhHtml).toContain("Which target should we deploy to?");
    expect(zhHtml).toContain("Staging");
    expect(zhHtml).toContain("提交回答");
    expect(zhHtml).toContain("或输入自定义回答");
  });
});
