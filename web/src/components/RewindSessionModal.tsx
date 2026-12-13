import React, { useEffect, useRef, useState } from "react";
import { ChevronDown, ChevronRight, FolderGit2, Loader2, RotateCcw, X } from "lucide-react";
import type {
  ACtrlsClient,
  CheckpointDiffResponse,
  ContentMessage,
  SessionSummary,
} from "@actrls/protocol";

export interface RewindConfirmOptions {
  rewindConversation: boolean;
  restoreWorkspace: boolean;
}

interface Props {
  client: ACtrlsClient;
  session: SessionSummary;
  targetMessage: ContentMessage;
  subsequentCount: number;
  submitting: boolean;
  errorMsg?: string;
  initialDiff?: CheckpointDiffResponse | null;
  onClose: () => void;
  onConfirm: (opts: RewindConfirmOptions) => void;
}

export function summarizeCheckpointFiles(diff: CheckpointDiffResponse | null): string {
  if (!diff || !diff.available) return "";
  if (diff.files.length === 0) return "Workspace matches this checkpoint (0 files changed)";
  let added = 0;
  let modified = 0;
  let deleted = 0;
  for (const f of diff.files) {
    if (f.status === "added") added += 1;
    else if (f.status === "deleted") deleted += 1;
    else modified += 1;
  }
  const parts: string[] = [];
  if (modified > 0) parts.push(`${modified} modified`);
  if (added > 0) parts.push(`${added} restored`);
  if (deleted > 0) parts.push(`${deleted} removed`);
  return `${diff.files.length} file${diff.files.length === 1 ? "" : "s"} (${parts.join(", ")})`;
}

export function RewindSessionModal({
  client,
  session,
  targetMessage,
  subsequentCount,
  submitting,
  errorMsg = "",
  initialDiff = null,
  onClose,
  onConfirm,
}: Props) {
  const hasCheckpoint = Boolean(targetMessage.has_checkpoint);
  const [rewindConversation, setRewindConversation] = useState(true);
  const [restoreWorkspace, setRestoreWorkspace] = useState(
    Boolean(initialDiff?.available && (initialDiff.files?.length ?? 0) > 0)
  );
  const [diffData, setDiffData] = useState<CheckpointDiffResponse | null>(initialDiff);
  const [loadingDiff, setLoadingDiff] = useState(hasCheckpoint && initialDiff === null);
  const [diffErr, setDiffErr] = useState("");
  const [showDiffBody, setShowDiffBody] = useState(false);
  const userToggledWorkspaceRef = useRef(false);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !submitting) {
        onClose();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose, submitting]);

  useEffect(() => {
    if (!hasCheckpoint || initialDiff !== null) {
      setLoadingDiff(false);
      return;
    }
    let cancelled = false;
    setLoadingDiff(true);
    setDiffErr("");
    void (async () => {
      try {
        const resp = await client.rpc<CheckpointDiffResponse>(
          session.machine_id,
          "checkpoint_diff",
          {
            agent_type: session.agent_type,
            session_id: session.session_id,
            target_seq: targetMessage.seq,
          }
        );
        if (cancelled) return;
        if (resp.error) {
          setDiffErr(`${resp.error.code}: ${resp.error.message}`);
          setDiffData(null);
        } else if (resp.payload) {
          setDiffData(resp.payload);
          if (
            !userToggledWorkspaceRef.current &&
            resp.payload.available &&
            resp.payload.files.length > 0
          ) {
            setRestoreWorkspace(true);
          }
        }
      } catch (e) {
        if (!cancelled) {
          setDiffErr(e instanceof Error ? e.message : "Failed to load checkpoint diff");
          setDiffData(null);
        }
      } finally {
        if (!cancelled) {
          setLoadingDiff(false);
        }
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [
    client,
    hasCheckpoint,
    initialDiff,
    session.agent_type,
    session.machine_id,
    session.session_id,
    targetMessage.seq,
  ]);

  const workspaceHasChanges = Boolean(diffData?.available && diffData.files.length > 0);
  const canRestoreWorkspace = hasCheckpoint && !loadingDiff && workspaceHasChanges;
  const effectiveRestoreWorkspace = canRestoreWorkspace && restoreWorkspace;
  const canConfirm = !submitting && (rewindConversation || effectiveRestoreWorkspace);

  const previewText = targetMessage.markdown.trim();
  const truncatedPreview =
    previewText.length > 220 ? `${previewText.slice(0, 220).trimEnd()}...` : previewText;

  return (
    <div
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-black/75 backdrop-blur-xs p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label="Back to this message"
      onClick={(e) => {
        if (e.target === e.currentTarget && !submitting) onClose();
      }}
    >
      <div className="w-full sm:max-w-lg max-h-[88dvh] flex flex-col rounded-t-2xl sm:rounded-2xl border border-white/[0.09] bg-[#111318] shadow-2xl overflow-hidden safe-pb">
        {/* Header */}
        <div className="shrink-0 flex items-center justify-between gap-2 border-b border-white/[0.06] px-4 py-3">
          <div className="flex items-center gap-2 min-w-0">
            <RotateCcw className="h-4 w-4 text-sky-400 shrink-0" />
            <h3 className="text-sm font-semibold tracking-tight text-zinc-100 truncate">
              Back to this message
            </h3>
          </div>
          <button
            type="button"
            disabled={submitting}
            onClick={onClose}
            aria-label="Close rewind dialog"
            className="h-7 w-7 inline-flex items-center justify-center rounded-lg text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 disabled:opacity-40 transition"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {/* Body */}
        <div className="flex-1 min-h-0 overflow-y-auto px-4 py-3.5 space-y-3.5 text-xs">
          {errorMsg && (
            <div
              role="alert"
              className="rounded-lg border border-rose-500/35 bg-rose-950/45 px-3 py-2 font-mono text-[11.5px] text-rose-200 break-all"
            >
              {errorMsg}
            </div>
          )}

          {/* Target message preview */}
          <div className="rounded-xl border border-white/[0.07] bg-[#0B0D12] px-3 py-2.5 space-y-1.5">
            <div className="flex items-center justify-between gap-2 text-[11px] text-zinc-400">
              <span>Target prompt</span>
              {subsequentCount > 0 && (
                <span className="rounded-full border border-white/[0.08] bg-white/[0.04] px-2 py-0.5 text-[10px] text-zinc-300 tabular-nums">
                  {subsequentCount} message{subsequentCount === 1 ? "" : "s"} after this
                </span>
              )}
            </div>
            <p className="text-[12px] text-zinc-200 whitespace-pre-wrap break-words line-clamp-3">
              {truncatedPreview || "(empty prompt)"}
            </p>
          </div>

          {/* Checkbox 1: Conversation rollback */}
          <label className="flex items-start gap-2.5 rounded-xl border border-white/[0.07] bg-[#151821] px-3 py-2.5 cursor-pointer hover:border-white/[0.14] transition">
            <input
              type="checkbox"
              checked={rewindConversation}
              disabled={submitting}
              onChange={(e) => setRewindConversation(e.target.checked)}
              className="mt-0.5 h-4 w-4 rounded border-white/20 bg-[#0D0F14] accent-sky-500"
            />
            <div className="space-y-0.5 min-w-0">
              <div className="text-[12.5px] font-medium text-zinc-100">
                Rewind conversation
              </div>
              <p className="text-[11px] text-zinc-400 leading-relaxed">
                Steps the chat back before this message and restores its text into your input box
                so you can edit and resend.
              </p>
            </div>
          </label>

          {/* Checkbox 2: Workspace files rollback */}
          <div
            className={`rounded-xl border px-3 py-2.5 space-y-2 transition ${
              canRestoreWorkspace
                ? "border-white/[0.07] bg-[#151821] hover:border-white/[0.14]"
                : "border-white/[0.05] bg-[#12141B]/60 opacity-75"
            }`}
          >
            <label
              className={`flex items-start gap-2.5 ${
                canRestoreWorkspace ? "cursor-pointer" : "cursor-not-allowed"
              }`}
            >
              <input
                type="checkbox"
                checked={effectiveRestoreWorkspace}
                disabled={!canRestoreWorkspace || submitting}
                onChange={(e) => {
                  userToggledWorkspaceRef.current = true;
                  setRestoreWorkspace(e.target.checked);
                }}
                className="mt-0.5 h-4 w-4 rounded border-white/20 bg-[#0D0F14] accent-amber-500 disabled:opacity-40"
              />
              <div className="space-y-0.5 min-w-0 flex-1">
                <div className="flex items-center gap-1.5 text-[12.5px] font-medium text-zinc-100">
                  <FolderGit2 className="h-3.5 w-3.5 text-amber-400/90 shrink-0" />
                  <span>Restore workspace files</span>
                </div>
                <p className="text-[11px] text-zinc-400 leading-relaxed">
                  {!hasCheckpoint
                    ? "No workspace checkpoint was recorded for this turn (e.g. sent locally or before checkpoints were enabled)."
                    : loadingDiff
                      ? "Inspecting workspace changes since this checkpoint..."
                      : diffErr
                        ? diffErr
                        : diffData && !diffData.available
                          ? diffData.reason || "Workspace checkpoint unavailable."
                          : workspaceHasChanges
                            ? "Reverts tracked workspace files to their state before this turn. Ignored files (.env, node_modules, .git) stay untouched, and an undo snapshot is saved automatically."
                            : "Workspace already matches this checkpoint — no file changes to restore."}
                </p>
              </div>
            </label>

            {hasCheckpoint && loadingDiff && (
              <div className="flex items-center gap-1.5 pl-6 text-[11px] text-zinc-400">
                <Loader2 className="h-3 w-3 animate-spin text-sky-400" />
                <span>Checking workspace diff...</span>
              </div>
            )}

            {hasCheckpoint && !loadingDiff && diffData?.available && diffData.files.length > 0 && (
              <div className="pl-6 space-y-2">
                <button
                  type="button"
                  onClick={() => setShowDiffBody((v) => !v)}
                  className="inline-flex items-center gap-1 text-[11px] text-sky-300 hover:text-sky-200 transition"
                >
                  {showDiffBody ? (
                    <ChevronDown className="h-3.5 w-3.5" />
                  ) : (
                    <ChevronRight className="h-3.5 w-3.5" />
                  )}
                  <span>{summarizeCheckpointFiles(diffData)}</span>
                </button>

                {showDiffBody && (
                  <div className="space-y-2">
                    <ul className="rounded-lg border border-white/[0.06] bg-[#090A0D] px-2.5 py-2 space-y-1 font-mono text-[11px] max-h-32 overflow-y-auto">
                      {diffData.files.map((f) => (
                        <li key={f.path} className="flex items-center gap-2 truncate">
                          <span
                            className={`w-2.5 shrink-0 font-semibold ${
                              f.status === "added"
                                ? "text-emerald-400"
                                : f.status === "deleted"
                                  ? "text-rose-400"
                                  : "text-amber-300"
                            }`}
                          >
                            {f.status === "added" ? "+" : f.status === "deleted" ? "-" : "M"}
                          </span>
                          <span className="text-zinc-300 truncate">{f.path}</span>
                        </li>
                      ))}
                    </ul>
                    {diffData.diff && (
                      <div className="rounded-lg border border-white/[0.06] bg-[#090A0D] p-2.5 max-h-48 overflow-auto font-mono text-[11px] leading-4">
                        {diffData.diff.split("\n").map((line, i) => (
                          <div
                            key={i}
                            className={
                              line.startsWith("+") && !line.startsWith("+++")
                                ? "text-emerald-400"
                                : line.startsWith("-") && !line.startsWith("---")
                                  ? "text-rose-400"
                                  : line.startsWith("@@")
                                    ? "text-sky-400"
                                    : "text-zinc-400"
                            }
                          >
                            {line || " "}
                          </div>
                        ))}
                        {diffData.truncated && (
                          <div className="pt-1 text-amber-300/90">
                            ... diff truncated at 1 MiB limit ...
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )}
              </div>
            )}
          </div>
        </div>

        {/* Footer */}
        <div className="shrink-0 flex items-center justify-end gap-2 border-t border-white/[0.06] px-4 py-3 bg-[#0D0F14]/80">
          <button
            type="button"
            disabled={submitting}
            onClick={onClose}
            className="rounded-lg border border-white/[0.08] hover:bg-white/[0.05] disabled:opacity-40 px-3.5 py-2 text-xs text-zinc-300 transition"
          >
            Cancel
          </button>
          <button
            type="button"
            disabled={!canConfirm}
            onClick={() =>
              onConfirm({
                rewindConversation,
                restoreWorkspace: effectiveRestoreWorkspace,
              })
            }
            className="inline-flex items-center gap-1.5 rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-40 px-3.5 py-2 text-xs font-semibold text-zinc-950 transition"
          >
            {submitting && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
            <span>{submitting ? "Rewinding..." : "Confirm Back"}</span>
          </button>
        </div>
      </div>
    </div>
  );
}
