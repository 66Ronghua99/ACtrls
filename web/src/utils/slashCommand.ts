import type { SlashCommand } from "@actrls/protocol";

export interface ActiveSlashTrigger {
  trigger: "/" | "$";
  start: number;
  end: number;
  query: string;
}

export interface FilteredSlashCommands {
  commands: SlashCommand[];
  skills: SlashCommand[];
  flat: SlashCommand[];
}

/**
 * Detects an active composer command or skill trigger right before `caret`.
 *
 * - `/` triggers ONLY at the start of the composer (ignoring leading whitespace)
 *   before the first whitespace, preventing false positives on URLs and file paths.
 * - `$` triggers (when `allowDollarSkill` is true, e.g. Codex) at index 0 or
 *   immediately after whitespace.
 */
export function detectActiveSlashTrigger(
  text: string,
  caret: number,
  allowDollarSkill = false
): ActiveSlashTrigger | null {
  if (caret <= 0 || caret > text.length) return null;
  if (caret < text.length && !/\s/.test(text[caret])) {
    return null;
  }

  const beforeCaret = text.slice(0, caret);
  const slashMatch = beforeCaret.match(/^(\s*)\/([^\s]*)$/);
  if (slashMatch) {
    return {
      trigger: "/",
      start: slashMatch[1].length,
      end: caret,
      query: slashMatch[2],
    };
  }

  if (!allowDollarSkill) {
    return null;
  }

  let i = caret - 1;
  while (i >= 0) {
    const ch = text[i];
    if (ch === "$") {
      if (i > 0 && !/\s/.test(text[i - 1])) {
        return null;
      }
      const query = text.slice(i + 1, caret);
      if (/\s/.test(query)) {
        return null;
      }
      return {
        trigger: "$",
        start: i,
        end: caret,
        query,
      };
    }
    if (/\s/.test(ch)) {
      return null;
    }
    i--;
  }
  return null;
}

function matchScore(cmd: SlashCommand, q: string): number | null {
  const nameLower = cmd.name.toLowerCase();
  const shortLower = nameLower.startsWith("skill:") ? nameLower.slice(6) : nameLower;
  if (nameLower === q || shortLower === q) return 0;
  if (nameLower.startsWith(q) || shortLower.startsWith(q)) return 1;
  if (nameLower.includes(q) || shortLower.includes(q)) return 2;
  if ((cmd.description ?? "").toLowerCase().includes(q)) return 3;
  return null;
}

/**
 * Filters and groups slash commands and skills for the popover.
 * When triggered via `$`, restricts results to `kind === "skill"`.
 */
export function filterSlashCommands(
  list: SlashCommand[],
  trigger: "/" | "$",
  query: string
): FilteredSlashCommands {
  const pool = trigger === "$" ? list.filter((c) => c.kind === "skill") : list;
  const q = query.trim().toLowerCase();

  if (!q) {
    const commands = pool.filter((c) => c.kind !== "skill");
    const skills = pool.filter((c) => c.kind === "skill");
    return { commands, skills, flat: [...commands, ...skills] };
  }

  const scoredCommands: Array<{ cmd: SlashCommand; score: number; idx: number }> = [];
  const scoredSkills: Array<{ cmd: SlashCommand; score: number; idx: number }> = [];

  pool.forEach((cmd, idx) => {
    const score = matchScore(cmd, q);
    if (score === null) return;
    const item = { cmd, score, idx };
    if (cmd.kind === "skill") {
      scoredSkills.push(item);
    } else {
      scoredCommands.push(item);
    }
  });

  const byScoreThenOrder = (
    a: { score: number; idx: number },
    b: { score: number; idx: number }
  ) => (a.score !== b.score ? a.score - b.score : a.idx - b.idx);

  scoredCommands.sort(byScoreThenOrder);
  scoredSkills.sort(byScoreThenOrder);

  const commands = scoredCommands.map((x) => x.cmd);
  const skills = scoredSkills.map((x) => x.cmd);
  return { commands, skills, flat: [...commands, ...skills] };
}

/**
 * Replaces the active trigger token with `/<name> ` (or `$<name> `),
 * keeping focus cleanly after the trailing space without auto-sending.
 */
export function applySlashCommand(
  text: string,
  active: ActiveSlashTrigger,
  cmd: SlashCommand
): { text: string; caret: number } {
  const before = text.slice(0, active.start);
  const after = text.slice(active.end);
  const inserted = `${active.trigger}${cmd.name}`;
  if (after.startsWith(" ")) {
    return {
      text: before + inserted + after,
      caret: before.length + inserted.length + 1,
    };
  }
  return {
    text: before + inserted + " " + after,
    caret: before.length + inserted.length + 1,
  };
}
