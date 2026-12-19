import React, { forwardRef, useEffect, useImperativeHandle, useMemo, useRef, useState } from "react";
import { Sparkles, Terminal } from "lucide-react";
import type { SlashCommand } from "@hydra/protocol";
import { hasModifierKey } from "../utils/composerKeyboard.js";
import { filterSlashCommands } from "../utils/slashCommand.js";
import { useTranslation } from "../i18n/index.js";

export interface SlashCommandPopoverHandle {
  handleKeyDown: (e: React.KeyboardEvent) => boolean;
}

export type SlashPopoverKeyAction =
  | { type: "close" }
  | { type: "move"; nextIdx: number }
  | { type: "select"; cmd: SlashCommand }
  | { type: "passthrough" };

export function resolveSlashPopoverKeyAction(
  key: string,
  entries: SlashCommand[],
  activeIdx: number,
  hasModifier: boolean = false
): SlashPopoverKeyAction {
  if (key === "Escape") {
    return { type: "close" };
  }
  // When no command matches (e.g. manually typed custom slash command),
  // do NOT swallow Enter so the user can submit normally.
  if (entries.length === 0) {
    return { type: "passthrough" };
  }
  if (key === "ArrowDown") {
    return { type: "move", nextIdx: (activeIdx + 1) % entries.length };
  }
  if (key === "ArrowUp") {
    return { type: "move", nextIdx: (activeIdx - 1 + entries.length) % entries.length };
  }
  if (key === "Enter" || key === "Tab") {
    if (hasModifier) return { type: "passthrough" };
    const chosen = entries[activeIdx] ?? entries[0];
    return chosen ? { type: "select", cmd: chosen } : { type: "passthrough" };
  }
  return { type: "passthrough" };
}

interface Props {
  commands: SlashCommand[];
  trigger: "/" | "$";
  query: string;
  onSelect: (cmd: SlashCommand) => void;
  onClose: () => void;
}

export const SlashCommandPopover = forwardRef<SlashCommandPopoverHandle, Props>(
  function SlashCommandPopover({ commands, trigger, query, onSelect, onClose }, ref) {
    const { t } = useTranslation();
    const [activeIdx, setActiveIdx] = useState(0);
    const listRef = useRef<HTMLDivElement | null>(null);

    const grouped = useMemo(
      () => filterSlashCommands(commands, trigger, query),
      [commands, trigger, query]
    );
    const entries = grouped.flat;

    useEffect(() => {
      setActiveIdx(0);
    }, [trigger, query]);

    useEffect(() => {
      if (activeIdx >= entries.length && entries.length > 0) {
        setActiveIdx(entries.length - 1);
      }
    }, [activeIdx, entries.length]);

    useEffect(() => {
      const container = listRef.current;
      if (!container) return;
      const activeEl = container.querySelector<HTMLElement>('[aria-selected="true"]');
      if (activeEl && typeof activeEl.scrollIntoView === "function") {
        activeEl.scrollIntoView({ block: "nearest" });
      }
    }, [activeIdx]);

    useImperativeHandle(
      ref,
      () => ({
        handleKeyDown(e: React.KeyboardEvent): boolean {
          const action = resolveSlashPopoverKeyAction(
            e.key,
            entries,
            activeIdx,
            hasModifierKey(e)
          );
          if (action.type === "passthrough") return false;
          e.preventDefault();
          if (action.type === "close") {
            onClose();
          } else if (action.type === "move") {
            setActiveIdx(action.nextIdx);
          } else if (action.type === "select") {
            onSelect(action.cmd);
          }
          return true;
        },
      }),
      [entries, activeIdx, onSelect, onClose]
    );

    const headerLabel =
      trigger === "$"
        ? query
          ? t("chat.popover.skillsHeaderMatching", { query })
          : t("chat.popover.skillsHeader")
        : query
          ? t("chat.popover.commandsAndSkillsMatching", { query })
          : t("chat.popover.commandsAndSkillsHeader");

    const renderRow = (cmd: SlashCommand, flatIdx: number) => {
      const isActive = flatIdx === activeIdx;
      const isSkill = cmd.kind === "skill";
      return (
        <button
          key={`${cmd.kind}:${cmd.name}`}
          type="button"
          role="option"
          aria-selected={isActive}
          onMouseEnter={() => setActiveIdx(flatIdx)}
          onMouseDown={(e) => {
            // Keep textarea focus intact while clicking an option.
            e.preventDefault();
            onSelect(cmd);
          }}
          className={`w-full flex items-start gap-2 px-2.5 py-1.5 text-left text-xs transition ${
            isActive ? "bg-accent-subtle text-fg" : "text-fg-secondary hover:bg-hover hover:text-fg"
          }`}
        >
          {isSkill ? (
            <Sparkles className="h-3.5 w-3.5 text-warning shrink-0 mt-0.5" />
          ) : (
            <Terminal className="h-3.5 w-3.5 text-info shrink-0 mt-0.5" />
          )}
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-1.5 min-w-0">
              <span className="font-mono text-[11.5px] font-medium text-fg truncate">
                {trigger}
                {cmd.name}
              </span>
              {cmd.input_hint && (
                <span className="font-mono text-[10px] text-fg-muted truncate">
                  {cmd.input_hint}
                </span>
              )}
            </div>
            {cmd.description && (
              <div className="text-[11px] text-fg-muted truncate mt-0.5">{cmd.description}</div>
            )}
          </div>
        </button>
      );
    };

    const cmdOffset = 0;
    const skillOffset = grouped.commands.length;

    return (
      <div
        ref={listRef}
        role="listbox"
        aria-label={
          trigger === "$"
            ? t("chat.popover.skillSuggestionsAria")
            : t("chat.popover.slashSuggestionsAria")
        }
        className="absolute bottom-full left-0 right-0 mb-1.5 z-30 max-h-64 overflow-y-auto rounded-xl border border-line bg-surface shadow-2xl py-1"
      >
        <div className="flex items-center justify-between px-2.5 py-1 text-[10.5px] text-fg-muted border-b border-line-subtle">
          <span>{headerLabel}</span>
          <span className="text-[10px] text-fg-muted">↑↓ · Enter / Tab</span>
        </div>

        {entries.length === 0 && (
          <div className="px-2.5 py-2 text-[11px] text-fg-muted">
            {trigger === "$" ? t("chat.popover.noMatchSkills") : t("chat.popover.noMatchCommands")}
          </div>
        )}

        {grouped.commands.length > 0 && (
          <div>
            <div className="px-2.5 pt-1.5 pb-0.5 text-[9.5px] font-semibold uppercase tracking-wider text-fg-muted">
              {t("chat.popover.commands")}
            </div>
            {grouped.commands.map((cmd, idx) => renderRow(cmd, cmdOffset + idx))}
          </div>
        )}

        {grouped.skills.length > 0 && (
          <div>
            <div className="px-2.5 pt-1.5 pb-0.5 text-[9.5px] font-semibold uppercase tracking-wider text-fg-muted">
              {t("chat.popover.skills")}
            </div>
            {grouped.skills.map((cmd, idx) => renderRow(cmd, skillOffset + idx))}
          </div>
        )}
      </div>
    );
  }
);
