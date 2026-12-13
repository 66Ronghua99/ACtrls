import { describe, expect, it } from "vitest";
import type { SlashCommand } from "@actrls/protocol";
import {
  applySlashCommand,
  detectActiveSlashTrigger,
  filterSlashCommands,
} from "./slashCommand.js";

const SAMPLE_COMMANDS: SlashCommand[] = [
  { name: "compact", description: "Compact conversation context", input_hint: "[focus]", kind: "command" },
  { name: "plan", description: "Plan carefully before coding", kind: "command" },
  { name: "review", description: "Run code review", input_hint: "[instructions]", kind: "command" },
  { name: "skill:brainstorming", description: "Explore intent and design", kind: "skill" },
  { name: "writing-plans", description: "Create step-by-step plan", kind: "skill" },
];

describe("detectActiveSlashTrigger", () => {
  it("triggers / at start of input with optional leading whitespace", () => {
    expect(detectActiveSlashTrigger("/", 1)).toEqual({
      trigger: "/",
      start: 0,
      end: 1,
      query: "",
    });
    expect(detectActiveSlashTrigger("  /com", 6)).toEqual({
      trigger: "/",
      start: 2,
      end: 6,
      query: "com",
    });
  });

  it("does not trigger / mid-text, after space, on URLs, or on file paths", () => {
    expect(detectActiveSlashTrigger("/compact focus", 14)).toBeNull();
    expect(detectActiveSlashTrigger("check https://example.com", 25)).toBeNull();
    expect(detectActiveSlashTrigger("edit src/App.tsx", 16)).toBeNull();
    expect(detectActiveSlashTrigger("hello /compact", 14)).toBeNull();
    expect(detectActiveSlashTrigger("/compact", 3)).toBeNull(); // caret in middle of token
  });

  it("triggers $ only when allowDollarSkill is enabled and preceded by start/whitespace", () => {
    expect(detectActiveSlashTrigger("$brain", 6, false)).toBeNull();
    expect(detectActiveSlashTrigger("$brain", 6, true)).toEqual({
      trigger: "$",
      start: 0,
      end: 6,
      query: "brain",
    });
    expect(detectActiveSlashTrigger("use $wr", 7, true)).toEqual({
      trigger: "$",
      start: 4,
      end: 7,
      query: "wr",
    });
    expect(detectActiveSlashTrigger("price$5", 7, true)).toBeNull();
  });
});

describe("filterSlashCommands", () => {
  it("groups commands and skills and scores skill: short names", () => {
    const all = filterSlashCommands(SAMPLE_COMMANDS, "/", "");
    expect(all.commands.map((c) => c.name)).toEqual(["compact", "plan", "review"]);
    expect(all.skills.map((c) => c.name)).toEqual(["skill:brainstorming", "writing-plans"]);

    const brain = filterSlashCommands(SAMPLE_COMMANDS, "/", "brain");
    expect(brain.commands).toEqual([]);
    expect(brain.skills.map((c) => c.name)).toEqual(["skill:brainstorming"]);

    const plan = filterSlashCommands(SAMPLE_COMMANDS, "/", "plan");
    expect(plan.commands.map((c) => c.name)).toEqual(["plan"]);
    expect(plan.skills.map((c) => c.name)).toEqual(["writing-plans"]);
  });

  it("restricts $ trigger strictly to skills", () => {
    const res = filterSlashCommands(SAMPLE_COMMANDS, "$", "");
    expect(res.commands).toEqual([]);
    expect(res.skills.map((c) => c.name)).toEqual(["skill:brainstorming", "writing-plans"]);
  });
});

describe("applySlashCommand", () => {
  it("replaces active token with trailing space and preserves tail without double spaces", () => {
    const res1 = applySlashCommand(
      "/co",
      { trigger: "/", start: 0, end: 3, query: "co" },
      SAMPLE_COMMANDS[0]
    );
    expect(res1).toEqual({ text: "/compact ", caret: 9 });

    const res2 = applySlashCommand(
      "please $wr now",
      { trigger: "$", start: 7, end: 10, query: "wr" },
      SAMPLE_COMMANDS[4]
    );
    expect(res2).toEqual({ text: "please $writing-plans now", caret: 22 });
  });
});
