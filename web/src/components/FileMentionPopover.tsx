import React, { forwardRef, useEffect, useImperativeHandle, useMemo, useRef, useState } from "react";
import { FileCode2, FileText, Loader2 } from "lucide-react";
import type { HydraClient, FileSearchResponse, FileTreeEntry } from "@hydra/protocol";
import { hasModifierKey } from "../utils/composerKeyboard.js";
import { formatAttachmentBytes } from "../utils/imageAttachment.js";
import { useTranslation } from "../i18n/index.js";

export interface FileMentionPopoverHandle {
  handleKeyDown: (e: React.KeyboardEvent) => boolean;
}

export type FileMentionPopoverKeyAction =
  | { type: "close" }
  | { type: "move"; nextIdx: number }
  | { type: "select"; entry: FileTreeEntry }
  | { type: "passthrough" };

export function resolveFileMentionPopoverKeyAction(
  key: string,
  entries: FileTreeEntry[],
  activeIdx: number,
  hasModifier: boolean = false
): FileMentionPopoverKeyAction {
  if (key === "Escape") {
    return { type: "close" };
  }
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
    return chosen ? { type: "select", entry: chosen } : { type: "passthrough" };
  }
  return { type: "passthrough" };
}

interface Props {
  client: HydraClient;
  machineId: string;
  projectPath: string;
  query: string;
  attachedPaths: Set<string>;
  onSelect: (entry: FileTreeEntry) => void;
  onClose: () => void;
}

export const FileMentionPopover = forwardRef<FileMentionPopoverHandle, Props>(
  function FileMentionPopover(
    { client, machineId, projectPath, query, attachedPaths, onSelect, onClose },
    ref
  ) {
    const { t } = useTranslation();
    const [allEntries, setAllEntries] = useState<FileTreeEntry[]>([]);
    const [loading, setLoading] = useState(true);
    const [err, setErr] = useState("");
    const [activeIdx, setActiveIdx] = useState(0);
    const reqSeqRef = useRef(0);

    const entries = useMemo(
      () => allEntries.filter((e) => !attachedPaths.has(e.path)),
      [allEntries, attachedPaths]
    );

    useEffect(() => {
      const reqId = ++reqSeqRef.current;
      if (!machineId || !projectPath) {
        setAllEntries([]);
        setLoading(false);
        setErr("");
        return;
      }
      setLoading(true);
      setErr("");
      const timer = setTimeout(() => {
        void (async () => {
          try {
            const resp = await client.rpc<FileSearchResponse>(machineId, "file_search", {
              project_path: projectPath,
              query,
              limit: 20,
            });
            if (reqId !== reqSeqRef.current) return;
            if (resp.error) {
              setErr(`${resp.error.code}: ${resp.error.message}`);
              setAllEntries([]);
            } else {
              setAllEntries(resp.payload?.entries ?? []);
              setActiveIdx(0);
            }
          } catch (e) {
            if (reqId !== reqSeqRef.current) return;
            setErr(e instanceof Error ? e.message : t("chat.popover.searchFilesFailed"));
            setAllEntries([]);
          } finally {
            if (reqId === reqSeqRef.current) {
              setLoading(false);
            }
          }
        })();
      }, 150);
      return () => {
        clearTimeout(timer);
      };
    }, [client, machineId, projectPath, query, t]);

    useEffect(() => {
      if (activeIdx >= entries.length && entries.length > 0) {
        setActiveIdx(entries.length - 1);
      }
    }, [activeIdx, entries.length]);

    useImperativeHandle(
      ref,
      () => ({
        handleKeyDown(e: React.KeyboardEvent): boolean {
          const action = resolveFileMentionPopoverKeyAction(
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
            onSelect(action.entry);
          }
          return true;
        },
      }),
      [entries, activeIdx, onSelect, onClose]
    );

    return (
      <div
        role="listbox"
        aria-label={t("chat.popover.fileSuggestionsAria")}
        className="absolute bottom-full left-0 right-0 mb-1.5 z-30 max-h-56 overflow-y-auto rounded-xl border border-line bg-surface shadow-2xl py-1"
      >
        <div className="flex items-center justify-between px-2.5 py-1 text-[10.5px] text-fg-muted border-b border-line-subtle">
          <span>
            {query
              ? t("chat.popover.attachProjectFileMatching", { query })
              : t("chat.popover.attachProjectFile")}
          </span>
          {loading && <Loader2 className="h-3 w-3 animate-spin text-fg-muted" />}
        </div>

        {err && <div className="px-2.5 py-2 text-[11px] text-danger font-mono">{err}</div>}

        {!err && !loading && entries.length === 0 && (
          <div className="px-2.5 py-2 text-[11px] text-fg-muted">
            {t("chat.popover.noMatchingFiles")}
          </div>
        )}

        {entries.map((entry, idx) => {
          const isMd = entry.name.toLowerCase().endsWith(".md");
          const isActive = idx === activeIdx;
          return (
            <button
              key={entry.path}
              type="button"
              role="option"
              aria-selected={isActive}
              onMouseEnter={() => setActiveIdx(idx)}
              onMouseDown={(e) => {
                // Keep textarea focus clean while clicking an option.
                e.preventDefault();
                onSelect(entry);
              }}
              className={`w-full flex items-center gap-2 px-2.5 py-1.5 text-left text-xs transition ${
                isActive
                  ? "bg-accent-subtle text-fg"
                  : "text-fg-secondary hover:bg-hover hover:text-fg"
              }`}
            >
              {isMd ? (
                <FileText className="h-3.5 w-3.5 text-accent-text shrink-0" />
              ) : (
                <FileCode2 className="h-3.5 w-3.5 text-fg-muted shrink-0" />
              )}
              <span className="truncate font-mono text-[11.5px] flex-1">{entry.path}</span>
              {typeof entry.size === "number" && entry.size > 0 && (
                <span className="text-[10px] text-fg-muted tabular-nums shrink-0">
                  {formatAttachmentBytes(entry.size)}
                </span>
              )}
            </button>
          );
        })}
      </div>
    );
  }
);
