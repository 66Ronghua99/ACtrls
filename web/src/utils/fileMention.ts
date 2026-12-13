export interface ActiveFileMention {
  start: number;
  end: number;
  query: string;
}

/**
 * Detects an active `@<query>` mention immediately before `caret`.
 * Requires `@` to be at index 0 or preceded by whitespace so email addresses
 * like `user@example.com` do not open the file search popover.
 */
export function detectActiveFileMention(text: string, caret: number): ActiveFileMention | null {
  if (caret <= 0 || caret > text.length) return null;
  let i = caret - 1;
  while (i >= 0) {
    const ch = text[i];
    if (ch === "@") {
      if (i > 0 && !/\s/.test(text[i - 1])) {
        return null;
      }
      const query = text.slice(i + 1, caret);
      if (/\s/.test(query)) {
        return null;
      }
      return { start: i, end: caret, query };
    }
    if (/\s/.test(ch)) {
      return null;
    }
    i--;
  }
  return null;
}

/**
 * Removes an active `@<query>` token cleanly from `text`, collapsing adjacent
 * duplicate spaces where appropriate, and returns the updated text and caret offset.
 */
export function removeMentionToken(
  text: string,
  mention: ActiveFileMention
): { text: string; caret: number } {
  const before = text.slice(0, mention.start);
  const after = text.slice(mention.end);
  if (before.endsWith(" ") && after.startsWith(" ")) {
    return { text: before + after.slice(1), caret: before.length };
  }
  return { text: before + after, caret: before.length };
}
