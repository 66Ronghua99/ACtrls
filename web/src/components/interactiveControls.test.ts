import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { ComposerControlStrip } from "./ComposerControlStrip.js";
import { InteractionCard } from "./InteractionCard.js";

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

  it("shows native takeover action for local_tmux sessions", () => {
    const html = renderToStaticMarkup(
      React.createElement(ComposerControlStrip, {
        controlMode: "local_tmux",
        paneId: "%9",
        config: null,
        onUpdateConfig: () => {},
        onTakeoverNative: () => {},
      })
    );
    expect(html).toContain("本地 tmux %9");
    expect(html).toContain("切为原生接管");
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

  it("renders ask_user_question card with structured options and custom text input", () => {
    const html = renderToStaticMarkup(
      React.createElement(InteractionCard, {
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
      })
    );
    expect(html).toContain("Which target should we deploy to?");
    expect(html).toContain("Staging");
    expect(html).toContain("Isolated test environment");
    expect(html).toContain("提交回答");
    expect(html).toContain("或输入自定义回答");
  });
});
