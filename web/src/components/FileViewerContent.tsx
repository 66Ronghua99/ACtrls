import React, { useCallback, useEffect, useRef, useState } from "react";
import { Check, Code2, Copy, Eye, Plus, RefreshCw } from "lucide-react";
import type {
  ACtrlsClient,
  FileContentResponse,
  ParsedFileLink,
} from "@actrls/protocol";
import { MarkdownContent } from "./MarkdownContent.js";

interface Props {
  client: ACtrlsClient;
  machineId: string;
  projectPath: string;
  filePath: string;
  highlightStart?: number;
  highlightEnd?: number;
  onOpenFileLink: (link: ParsedFileLink) => void;
  onAttachToChat?: (filePath: string, startLine?: number, endLine?: number) => void;
}

export function FileViewerContent({
  client,
  machineId,
  projectPath,
  filePath,
  highlightStart,
  highlightEnd,
  onOpenFileLink,
  onAttachToChat,
}: Props) {
  const [file, setFile] = useState<FileContentResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [err, setErr] = useState("");
  const [mdPreview, setMdPreview] = useState(highlightStart === undefined);
  const [copied, setCopied] = useState(false);
  const [attached, setAttached] = useState(false);

  const lineRef = useRef<HTMLDivElement | null>(null);
  const reqSeqRef = useRef(0);
  const attachedTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (attachedTimerRef.current !== null) {
        clearTimeout(attachedTimerRef.current);
      }
    };
  }, []);

  const isMarkdown = filePath.toLowerCase().endsWith(".md");

  const loadFile = useCallback(async () => {
    const reqId = ++reqSeqRef.current;
    setLoading(true);
    setErr("");
    try {
      const resp = await client.rpc<FileContentResponse>(machineId, "file_read", {
        project_path: projectPath,
        path: filePath,
      });
      if (reqId !== reqSeqRef.current) return;
      if (resp.error) {
        setFile(null);
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else if (resp.payload) {
        setFile(resp.payload);
      }
    } catch (e) {
      if (reqId !== reqSeqRef.current) return;
      setFile(null);
      setErr(e instanceof Error ? e.message : "Failed to read file");
    } finally {
      if (reqId === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, [client, machineId, projectPath, filePath]);

  useEffect(() => {
    setMdPreview(highlightStart === undefined);
  }, [filePath, highlightStart]);

  useEffect(() => {
    void loadFile();
  }, [loadFile]);

  useEffect(() => {
    if (lineRef.current && (!isMarkdown || !mdPreview)) {
      lineRef.current.scrollIntoView({ block: "center" });
    }
  }, [file, highlightStart, isMarkdown, mdPreview]);

  const copyContent = async () => {
    if (!file) return;
    try {
      await navigator.clipboard.writeText(file.content);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      // ignore clipboard errors
    }
  };

  const lines = file ? file.content.split("\n") : [];

  return (
    <div className="flex flex-col h-full bg-[#090A0D]">
      {/* Compact Read-Only File Sub-Header */}
      <div className="h-9 shrink-0 flex items-center justify-between gap-2 border-b border-white/[0.06] bg-[#0D0F14]/70 px-3 text-[11px]">
        <div className="flex items-center gap-2 min-w-0">
          <span className="font-mono text-zinc-300 truncate" title={filePath}>
            {filePath}
          </span>
          {file && (
            <span className="text-zinc-500 tabular-nums shrink-0">
              {lines.length} lines · Read-only
            </span>
          )}
        </div>
        <div className="flex items-center gap-1 shrink-0">
          {isMarkdown && file && (
            <button
              type="button"
              onClick={() => setMdPreview((p) => !p)}
              title={mdPreview ? "View raw Markdown source" : "Preview rendered Markdown"}
              className="h-6 inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-[#111318] hover:bg-[#171A21] px-2 text-[11px] text-zinc-300 hover:text-zinc-100 transition"
            >
              {mdPreview ? <Code2 className="h-3 w-3" /> : <Eye className="h-3 w-3" />}
              <span>{mdPreview ? "Raw" : "Preview"}</span>
            </button>
          )}
          {file && onAttachToChat && (
            <button
              type="button"
              onClick={() => {
                onAttachToChat(filePath, highlightStart, highlightEnd);
                setAttached(true);
                if (attachedTimerRef.current !== null) {
                  clearTimeout(attachedTimerRef.current);
                }
                attachedTimerRef.current = setTimeout(() => {
                  attachedTimerRef.current = null;
                  setAttached(false);
                }, 1500);
              }}
              title={
                highlightStart
                  ? `Attach ${filePath}:L${highlightStart}${highlightEnd && highlightEnd > highlightStart ? `-L${highlightEnd}` : ""} to chat`
                  : `Attach ${filePath} to chat context`
              }
              className="h-6 inline-flex items-center gap-1 rounded-md border border-sky-500/25 bg-sky-500/10 hover:bg-sky-500/20 px-2 text-[11px] text-sky-300 hover:text-sky-100 transition"
            >
              {attached ? <Check className="h-3 w-3 text-emerald-400" /> : <Plus className="h-3 w-3" />}
              <span>{attached ? "Added" : "Attach"}</span>
            </button>
          )}
          {file && (
            <button
              type="button"
              onClick={() => void copyContent()}
              title="Copy file content"
              className="h-6 inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-[#111318] hover:bg-[#171A21] px-2 text-[11px] text-zinc-300 hover:text-zinc-100 transition"
            >
              {copied ? <Check className="h-3 w-3 text-emerald-400" /> : <Copy className="h-3 w-3" />}
              <span>{copied ? "Copied" : "Copy"}</span>
            </button>
          )}
          <button
            type="button"
            disabled={loading}
            onClick={() => void loadFile()}
            title="Reload file"
            aria-label="Reload file"
            className="h-6 w-6 inline-flex items-center justify-center rounded-md border border-white/[0.08] bg-[#111318] hover:bg-[#171A21] text-zinc-400 hover:text-zinc-100 disabled:opacity-40 transition"
          >
            <RefreshCw className={`h-3 w-3 ${loading ? "animate-spin" : ""}`} />
          </button>
        </div>
      </div>

      {/* Scrollable File Body */}
      <div className="flex-1 min-h-0 overflow-auto">
        {err && (
          <div className="p-4">
            <div
              role="alert"
              className="rounded-lg border border-amber-500/30 bg-amber-950/30 p-3 text-xs text-amber-200 font-mono"
            >
              {err}
            </div>
          </div>
        )}
        {loading && !file && !err && (
          <p className="p-5 text-xs text-zinc-500">Loading {filePath}...</p>
        )}
        {file && (
          <>
            {file.truncated && (
              <div className="mx-4 mt-3 rounded-lg border border-amber-500/30 bg-amber-950/30 px-3 py-1.5 text-xs text-amber-200">
                File exceeds 1 MiB read-only cap; displaying first 1 MiB.
              </div>
            )}
            {isMarkdown && mdPreview ? (
              <div className="max-w-[68ch] mx-auto px-5 py-6">
                <MarkdownContent
                  markdown={file.content}
                  projectPath={projectPath}
                  onOpenFileLink={onOpenFileLink}
                />
              </div>
            ) : (
              <div className="py-3 font-mono text-xs leading-5">
                {lines.map((line, i) => {
                  const num = i + 1;
                  const highlighted =
                    highlightStart !== undefined &&
                    num >= highlightStart &&
                    num <= (highlightEnd ?? highlightStart);
                  return (
                    <div
                      key={num}
                      ref={num === highlightStart ? lineRef : undefined}
                      className={`flex gap-4 px-3 ${
                        highlighted ? "bg-amber-500/15 border-l-2 border-amber-400" : ""
                      }`}
                    >
                      <span className="w-10 shrink-0 select-none text-right tabular-nums text-zinc-600">
                        {num}
                      </span>
                      <span className="whitespace-pre-wrap break-all text-zinc-200">
                        {line || " "}
                      </span>
                    </div>
                  );
                })}
              </div>
            )}
          </>
        )}
      </div>
    </div>
  );
}
