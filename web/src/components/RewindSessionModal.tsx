import React, { useEffect, useRef, useState } from "react";
import { ChevronDown, ChevronRight, FolderGit2, Loader2, RotateCcw, X } from "lucide-react";
import type {
  HydraClient,
  CheckpointDiffResponse,
  ContentMessage,
  SessionSummary,
} from "@hydra/protocol";
import { translate, useTranslation, type Locale } from "../i18n/index.js";

export interface RewindConfirmOptions {
  rewindConversation: boolean;
  restoreWorkspace: boolean;
}

interface Props {
  client: HydraClient;
  session: SessionSummary;
  targetMessage: ContentMessage;
  subsequentCount: number;
  submitting: boolean;
  errorMsg?: string;
  initialDiff?: CheckpointDiffResponse | null;
  onClose: () => void;
  onConfirm: (opts: RewindConfirmOptions) => void;
}

export function summarizeCheckpointFiles(
  diff: CheckpointDiffResponse | null,
  locale: Locale = "en"
): string {
  if (!diff || !diff.available) return "";
  if (diff.files.length === 0) return translate(locale, "chat.rewind.summaryZero");
  let added = 0;
  let modified = 0;
  let deleted = 0;
  for (const f of diff.files) {
    if (f.status === "added") added += 1;
    else if (f.status === "deleted") deleted += 1;
    else modified += 1;
  }
  const parts: string[] = [];
  if (modified > 0) parts.push(translate(locale, "chat.rewind.summaryModified", { count: modified }));
  if (added > 0) parts.push(translate(locale, "chat.rewind.summaryRestored", { count: added }));
  if (deleted > 0) parts.push(translate(locale, "chat.rewind.summaryRemoved", { count: deleted }));
  const joined = parts.join(", ");
  return diff.files.length === 1
    ? translate(locale, "chat.rewind.summaryOneFile", { parts: joined })
    : translate(locale, "chat.rewind.summaryManyFiles", {
        count: diff.files.length,
        parts: joined,
      });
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
  const { t, locale } = useTranslation();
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
          setDiffErr(e instanceof Error ? e.message : t("chat.rewind.loadDiffFailed"));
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
    t,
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
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-overlay backdrop-blur-xs p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label={t("chat.rewind.title")}
      onClick={(e) => {
        if (e.target === e.currentTarget && !submitting) onClose();
      }}
    >
      <div className="w-full sm:max-w-lg max-h-[88dvh] flex flex-col rounded-t-2xl sm:rounded-2xl border border-line bg-surface shadow-2xl overflow-hidden safe-pb">
        {/* Header */}
        <div className="shrink-0 flex items-center justify-between gap-2 border-b border-line-subtle px-4 py-3">
          <div className="flex items-center gap-2 min-w-0">
            <RotateCcw className="h-4 w-4 text-accent-text shrink-0" />
            <h3 className="text-sm font-semibold tracking-tight text-fg truncate">
              {t("chat.rewind.title")}
            </h3>
          </div>
          <button
            type="button"
            disabled={submitting}
            onClick={onClose}
            aria-label={t("chat.rewind.closeAria")}
            className="h-7 w-7 inline-flex items-center justify-center rounded-lg text-fg-muted hover:bg-hover hover:text-fg disabled:opacity-40 transition"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {/* Body */}
        <div className="flex-1 min-h-0 overflow-y-auto px-4 py-3.5 space-y-3.5 text-xs">
          {errorMsg && (
            <div
              role="alert"
              className="rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 font-mono text-[11.5px] text-danger break-all"
            >
              {errorMsg}
            </div>
          )}

          {/* Target message preview */}
          <div className="rounded-xl border border-line-subtle bg-surface-subtle px-3 py-2.5 space-y-1.5">
            <div className="flex items-center justify-between gap-2 text-[11px] text-fg-muted">
              <span>{t("chat.rewind.targetPrompt")}</span>
              {subsequentCount > 0 && (
                <span className="rounded-full border border-line bg-surface px-2 py-0.5 text-[10px] text-fg-secondary tabular-nums">
                  {subsequentCount === 1
                    ? t("chat.rewind.oneMsgAfter")
                    : t("chat.rewind.manyMsgsAfter", { count: subsequentCount })}
                </span>
              )}
            </div>
            <p className="text-[12px] text-fg whitespace-pre-wrap break-words line-clamp-3">
              {truncatedPreview || t("chat.turnJump.emptyPrompt")}
            </p>
          </div>

          {/* Checkbox 1: Conversation rollback */}
          <label className="flex items-start gap-2.5 rounded-xl border border-line-subtle bg-elevated px-3 py-2.5 cursor-pointer hover:border-line-strong transition">
            <input
              type="checkbox"
              checked={rewindConversation}
              disabled={submitting}
              onChange={(e) => setRewindConversation(e.target.checked)}
              className="mt-0.5 h-4 w-4 rounded border-line bg-input accent-accent"
            />
            <div className="space-y-0.5 min-w-0">
              <div className="text-[12.5px] font-medium text-fg">
                {t("chat.rewind.rewindConversation")}
              </div>
              <p className="text-[11px] text-fg-muted leading-relaxed">
                {t("chat.rewind.rewindConversationDesc")}
              </p>
            </div>
          </label>

          {/* Checkbox 2: Workspace files rollback */}
          <div
            className={`rounded-xl border px-3 py-2.5 space-y-2 transition ${
              canRestoreWorkspace
                ? "border-line-subtle bg-elevated hover:border-line-strong"
                : "border-line-subtle bg-surface-subtle opacity-75"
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
                className="mt-0.5 h-4 w-4 rounded border-line bg-input accent-accent disabled:opacity-40"
              />
              <div className="space-y-0.5 min-w-0 flex-1">
                <div className="flex items-center gap-1.5 text-[12.5px] font-medium text-fg">
                  <FolderGit2 className="h-3.5 w-3.5 text-warning shrink-0" />
                  <span>{t("chat.rewind.restoreWorkspace")}</span>
                </div>
                <p className="text-[11px] text-fg-muted leading-relaxed">
                  {!hasCheckpoint
                    ? t("chat.rewind.noCheckpoint")
                    : loadingDiff
                      ? t("chat.rewind.inspectingChanges")
                      : diffErr
                        ? diffErr
                        : diffData && !diffData.available
                          ? diffData.reason || t("chat.rewind.checkpointUnavailable")
                          : workspaceHasChanges
                            ? t("chat.rewind.restoreWorkspaceDesc")
                            : t("chat.rewind.workspaceMatches")}
                </p>
              </div>
            </label>

            {hasCheckpoint && loadingDiff && (
              <div className="flex items-center gap-1.5 pl-6 text-[11px] text-fg-muted">
                <Loader2 className="h-3 w-3 animate-spin text-accent-text" />
                <span>{t("chat.rewind.checkingDiff")}</span>
              </div>
            )}

            {hasCheckpoint && !loadingDiff && diffData?.available && diffData.files.length > 0 && (
              <div className="pl-6 space-y-2">
                <button
                  type="button"
                  onClick={() => setShowDiffBody((v) => !v)}
                  className="inline-flex items-center gap-1 text-[11px] text-accent-text hover:opacity-80 transition"
                >
                  {showDiffBody ? (
                    <ChevronDown className="h-3.5 w-3.5" />
                  ) : (
                    <ChevronRight className="h-3.5 w-3.5" />
                  )}
                  <span>{summarizeCheckpointFiles(diffData, locale)}</span>
                </button>

                {showDiffBody && (
                  <div className="space-y-2">
                    <ul className="rounded-lg border border-line-subtle bg-code px-2.5 py-2 space-y-1 font-mono text-[11px] max-h-32 overflow-y-auto">
                      {diffData.files.map((f) => (
                        <li key={f.path} className="flex items-center gap-2 truncate">
                          <span
                            className={`w-2.5 shrink-0 font-semibold ${
                              f.status === "added"
                                ? "text-diff-add"
                                : f.status === "deleted"
                                  ? "text-diff-del"
                                  : "text-warning"
                            }`}
                          >
                            {f.status === "added" ? "+" : f.status === "deleted" ? "-" : "M"}
                          </span>
                          <span className="text-code-fg truncate">{f.path}</span>
                        </li>
                      ))}
                    </ul>
                    {diffData.diff && (
                      <div className="rounded-lg border border-line-subtle bg-code p-2.5 max-h-48 overflow-auto font-mono text-[11px] leading-4">
                        {diffData.diff.split("\n").map((line, i) => (
                          <div
                            key={i}
                            className={
                              line.startsWith("+") && !line.startsWith("+++")
                                ? "text-diff-add bg-diff-add-bg px-1 -mx-1 rounded-xs"
                                : line.startsWith("-") && !line.startsWith("---")
                                  ? "text-diff-del bg-diff-del-bg px-1 -mx-1 rounded-xs"
                                  : line.startsWith("@@")
                                    ? "text-diff-hunk bg-diff-hunk-bg px-1 -mx-1 rounded-xs"
                                    : "text-code-fg"
                            }
                          >
                            {line || " "}
                          </div>
                        ))}
                        {diffData.truncated && (
                          <div className="pt-1 text-warning">
                            {t("chat.rewind.diffTruncated")}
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
        <div className="shrink-0 flex items-center justify-end gap-2 border-t border-line-subtle px-4 py-3 bg-surface-subtle">
          <button
            type="button"
            disabled={submitting}
            onClick={onClose}
            className="rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 px-3.5 py-2 text-xs text-fg-secondary hover:text-fg transition"
          >
            {t("common.cancel")}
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
            className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3.5 py-2 text-xs font-semibold text-accent-fg transition"
          >
            {submitting && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
            <span>{submitting ? t("chat.rewind.rewinding") : t("chat.rewind.confirm")}</span>
          </button>
        </div>
      </div>
    </div>
  );
}
