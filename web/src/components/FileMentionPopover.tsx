import React, { forwardRef, useEffect, useImperativeHandle, useMemo, useRef, useState } from "react";
import { FileCode2, FileText, Loader2 } from "lucide-react";
import type { ACtrlsClient, FileSearchResponse, FileTreeEntry } from "@actrls/protocol";
import { formatAttachmentBytes } from "../utils/imageAttachment.js";

export interface FileMentionPopoverHandle {
  handleKeyDown: (e: React.KeyboardEvent) => boolean;
}

interface Props {
  client: ACtrlsClient;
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
            setErr(e instanceof Error ? e.message : "Failed to search project files");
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
    }, [client, machineId, projectPath, query]);

    useEffect(() => {
      if (activeIdx >= entries.length && entries.length > 0) {
        setActiveIdx(entries.length - 1);
      }
    }, [activeIdx, entries.length]);

    useImperativeHandle(
      ref,
      () => ({
        handleKeyDown(e: React.KeyboardEvent): boolean {
          if (e.key === "Escape") {
            e.preventDefault();
            onClose();
            return true;
          }
          if (entries.length === 0) return false;
          if (e.key === "ArrowDown") {
            e.preventDefault();
            setActiveIdx((i) => (i + 1) % entries.length);
            return true;
          }
          if (e.key === "ArrowUp") {
            e.preventDefault();
            setActiveIdx((i) => (i - 1 + entries.length) % entries.length);
            return true;
          }
          if (e.key === "Enter" || e.key === "Tab") {
            e.preventDefault();
            const chosen = entries[activeIdx] ?? entries[0];
            if (chosen) onSelect(chosen);
            return true;
          }
          return false;
        },
      }),
      [entries, activeIdx, onSelect, onClose]
    );

    return (
      <div
        role="listbox"
        aria-label="Project file suggestions"
        className="absolute bottom-full left-0 right-0 mb-1.5 z-30 max-h-56 overflow-y-auto rounded-xl border border-white/[0.1] bg-[#111318] shadow-2xl py-1"
      >
        <div className="flex items-center justify-between px-2.5 py-1 text-[10.5px] text-zinc-500 border-b border-white/[0.05]">
          <span>Attach project file {query ? `matching "${query}"` : ""}</span>
          {loading && <Loader2 className="h-3 w-3 animate-spin text-zinc-400" />}
        </div>

        {err && <div className="px-2.5 py-2 text-[11px] text-rose-300 font-mono">{err}</div>}

        {!err && !loading && entries.length === 0 && (
          <div className="px-2.5 py-2 text-[11px] text-zinc-500">
            No matching project files found.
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
                  ? "bg-sky-500/15 text-zinc-100"
                  : "text-zinc-300 hover:bg-white/[0.05]"
              }`}
            >
              {isMd ? (
                <FileText className="h-3.5 w-3.5 text-indigo-400/80 shrink-0" />
              ) : (
                <FileCode2 className="h-3.5 w-3.5 text-zinc-400 shrink-0" />
              )}
              <span className="truncate font-mono text-[11.5px] flex-1">{entry.path}</span>
              {typeof entry.size === "number" && entry.size > 0 && (
                <span className="text-[10px] text-zinc-500 tabular-nums shrink-0">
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
