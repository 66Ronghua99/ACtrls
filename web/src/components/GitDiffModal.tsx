import React, { useCallback, useEffect, useState } from "react";
import type { HydraClient, GitDiffResponse } from "@hydra/protocol";
import { useTranslation } from "../i18n/index.js";

interface Props {
  client: HydraClient;
  machineId: string;
  projectPath: string;
  onClose: () => void;
}

export function GitDiffModal({ client, machineId, projectPath, onClose }: Props) {
  const { t } = useTranslation();
  const [data, setData] = useState<GitDiffResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [err, setErr] = useState("");

  const loadDiff = useCallback(async () => {
    setLoading(true);
    setErr("");
    try {
      const resp = await client.rpc<GitDiffResponse>(machineId, "git_diff", {
        project_path: projectPath,
      });
      if (resp.error) {
        setData(null);
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else if (resp.payload) {
        setData(resp.payload);
      }
    } catch (e) {
      setData(null);
      setErr(e instanceof Error ? e.message : t("diff.loadFailed"));
    } finally {
      setLoading(false);
    }
  }, [client, machineId, projectPath, t]);

  useEffect(() => {
    void loadDiff();
  }, [loadDiff]);

  useEffect(() => {
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [onClose]);

  return (
    <div
      className="fixed inset-0 z-50 flex flex-col bg-canvas"
      role="dialog"
      aria-modal="true"
      aria-label={t("diff.title")}
    >
      <header className="h-12 flex items-center justify-between gap-2 border-b border-line-subtle px-4 bg-surface-subtle">
        <span className="text-xs font-mono text-fg truncate">
          {t("diff.modalHeading", { path: projectPath })}
        </span>
        <div className="flex items-center gap-2 shrink-0">
          <button
            type="button"
            disabled={loading}
            onClick={() => void loadDiff()}
            className="rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1 text-xs text-fg-secondary hover:text-fg disabled:opacity-50 transition"
          >
            {loading ? t("common.loading") : t("common.refresh")}
          </button>
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg border border-line bg-elevated hover:bg-active px-3 py-1 text-xs text-fg transition"
          >
            {t("common.close")}
          </button>
        </div>
      </header>
      <div className="flex-1 overflow-auto p-4 space-y-4 font-mono text-xs">
        {err && (
          <div
            role="alert"
            className="rounded-lg border border-warning-line bg-warning-subtle p-3 text-warning"
          >
            {err}
          </div>
        )}
        {loading && !data && !err && <p className="text-fg-muted">{t("diff.loading")}</p>}
        {data && (
          <>
            <section>
              <h3 className="text-fg-muted mb-1.5">git status --short</h3>
              <pre className="rounded-lg border border-line-subtle bg-code p-3 overflow-x-auto text-code-fg">
                {data.status_short || t("diff.workingTreeClean")}
              </pre>
            </section>
            {data.diff_stat && (
              <section>
                <h3 className="text-fg-muted mb-1.5">git diff --stat</h3>
                <pre className="rounded-lg border border-line-subtle bg-code p-3 overflow-x-auto text-code-fg">
                  {data.diff_stat}
                </pre>
              </section>
            )}
            {data.unified_diff && (
              <section>
                <h3 className="text-fg-muted mb-1.5">git diff</h3>
                <div className="rounded-lg border border-line-subtle bg-code p-3 overflow-x-auto leading-5">
                  {data.unified_diff.split("\n").map((line, i) => (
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
                </div>
              </section>
            )}
          </>
        )}
      </div>
    </div>
  );
}
