import React, { useEffect, useMemo, useRef, useState } from "react";
import { FileCode2, FileText, Loader2, Search, X } from "lucide-react";
import type { FileSearchResponse, FileTreeEntry, HydraClient } from "@hydra/protocol";
import { resolveFileMentionPopoverKeyAction } from "../FileMentionPopover.js";
import { hasModifierKey } from "../../utils/composerKeyboard.js";
import { formatAttachmentBytes } from "../../utils/imageAttachment.js";
import { useTranslation } from "../../i18n/index.js";

export interface FeedFilePickerPopoverProps {
  client: HydraClient;
  machineId: string;
  projectPath: string;
  attachedPaths: Set<string>;
  onSelect: (entry: FileTreeEntry) => void;
  onClose: () => void;
}

export function FeedFilePickerPopover({
  client,
  machineId,
  projectPath,
  attachedPaths,
  onSelect,
  onClose,
}: FeedFilePickerPopoverProps) {
  const { t } = useTranslation();
  const [query, setQuery] = useState("");
  const [allEntries, setAllEntries] = useState<FileTreeEntry[]>([]);
  const [loading, setLoading] = useState(true);
  const [err, setErr] = useState("");
  const [activeIdx, setActiveIdx] = useState(0);
  const reqSeqRef = useRef(0);
  const inputRef = useRef<HTMLInputElement | null>(null);

  const entries = useMemo(
    () => allEntries.filter((e) => !attachedPaths.has(e.path)),
    [allEntries, attachedPaths]
  );

  useEffect(() => {
    inputRef.current?.focus();
  }, []);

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
            query: query.trim(),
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
    }, 120);
    return () => {
      reqSeqRef.current += 1;
      clearTimeout(timer);
    };
  }, [client, machineId, projectPath, query, t]);

  useEffect(() => {
    if (activeIdx >= entries.length && entries.length > 0) {
      setActiveIdx(entries.length - 1);
    }
  }, [activeIdx, entries.length]);

  const handleKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    const action = resolveFileMentionPopoverKeyAction(
      e.key,
      entries,
      activeIdx,
      hasModifierKey(e)
    );
    if (action.type === "passthrough") return;
    e.preventDefault();
    if (action.type === "close") {
      onClose();
    } else if (action.type === "move") {
      setActiveIdx(action.nextIdx);
    } else if (action.type === "select") {
      onSelect(action.entry);
    }
  };

  return (
    <div
      data-testid="feed-file-picker-popover"
      role="dialog"
      aria-label={t("chat.popover.fileSuggestionsAria")}
      className="absolute bottom-full left-0 right-0 mb-1.5 z-30 rounded-xl border border-line bg-surface shadow-2xl overflow-hidden"
    >
      <div className="flex items-center gap-1.5 px-2.5 py-1.5 border-b border-line-subtle bg-surface-subtle">
        <Search className="h-3.5 w-3.5 text-fg-muted shrink-0" />
        <input
          ref={inputRef}
          type="text"
          data-testid="feed-file-picker-input"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          onKeyDown={handleKeyDown}
          placeholder={t("feed.filePickerPlaceholder")}
          aria-label={t("feed.filePickerPlaceholder")}
          className="flex-1 min-w-0 bg-transparent text-xs text-fg placeholder:text-fg-faint focus:outline-none"
        />
        {loading && <Loader2 className="h-3 w-3 animate-spin text-fg-muted shrink-0" />}
        <button
          type="button"
          onClick={onClose}
          aria-label={t("feed.filePickerCloseAria")}
          className="h-5 w-5 inline-flex items-center justify-center rounded text-fg-muted hover:text-fg hover:bg-hover shrink-0 transition"
        >
          <X className="h-3.5 w-3.5" />
        </button>
      </div>

      <div role="listbox" className="max-h-52 overflow-y-auto py-1">
        {err ? (
          <div className="px-3 py-2 text-[11px] text-danger font-mono">{err}</div>
        ) : !loading && entries.length === 0 ? (
          <div className="px-3 py-2 text-[11px] text-fg-muted">
            {t("chat.popover.noMatchingFiles")}
          </div>
        ) : (
          entries.map((entry, idx) => {
            const active = idx === activeIdx;
            const isCode = /\.(ts|tsx|js|jsx|go|py|rs|java|c|cpp|h|css|html|json|yaml|yml|sh|sql)$/i.test(
              entry.name
            );
            return (
              <button
                key={entry.path}
                type="button"
                role="option"
                aria-selected={active}
                data-testid={`feed-file-option-${entry.path}`}
                onMouseDown={(e) => {
                  e.preventDefault();
                  onSelect(entry);
                }}
                onMouseEnter={() => setActiveIdx(idx)}
                className={`w-full flex items-center justify-between gap-2 px-2.5 py-1.5 text-left text-xs transition ${
                  active ? "bg-active text-fg" : "text-fg-secondary hover:bg-hover"
                }`}
              >
                <span className="flex items-center gap-2 min-w-0">
                  {isCode ? (
                    <FileCode2 className="h-3.5 w-3.5 text-accent-text shrink-0" />
                  ) : (
                    <FileText className="h-3.5 w-3.5 text-fg-muted shrink-0" />
                  )}
                  <span className="truncate font-mono text-[11.5px]">{entry.path}</span>
                </span>
                {typeof entry.size === "number" && entry.size > 0 && (
                  <span className="text-[10px] text-fg-muted shrink-0 tabular-nums">
                    {formatAttachmentBytes(entry.size)}
                  </span>
                )}
              </button>
            );
          })
        )}
      </div>
    </div>
  );
}
