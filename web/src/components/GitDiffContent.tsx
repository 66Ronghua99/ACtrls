import React, { useCallback, useEffect, useRef, useState } from "react";
import { RefreshCw } from "lucide-react";
import type { HydraClient, GitDiffResponse } from "@hydra/protocol";
import { shortenPath } from "../views/sorting.js";
import { useTranslation } from "../i18n/index.js";

interface Props {
  client: HydraClient;
  machineId: string;
  projectPath: string;
}

export function GitDiffContent({ client, machineId, projectPath }: Props) {
  const { t } = useTranslation();
  const [data, setData] = useState<GitDiffResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [err, setErr] = useState("");
  const reqSeqRef = useRef(0);

  const loadDiff = useCallback(async () => {
    const reqId = ++reqSeqRef.current;
    setLoading(true);
    setErr("");
    try {
      const resp = await client.rpc<GitDiffResponse>(machineId, "git_diff", {
        project_path: projectPath,
      });
      if (reqId !== reqSeqRef.current) return;
      if (resp.error) {
        setData(null);
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else if (resp.payload) {
        setData(resp.payload);
      }
    } catch (e) {
      if (reqId !== reqSeqRef.current) return;
      setData(null);
      setErr(e instanceof Error ? e.message : t("diff.loadFailed"));
    } finally {
      if (reqId === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, [client, machineId, projectPath, t]);

  useEffect(() => {
    setData(null);
    void loadDiff();
  }, [loadDiff]);

  return (
    <div className="flex flex-col h-full bg-canvas">
      <div className="h-9 shrink-0 flex items-center justify-between gap-2 border-b border-line-subtle bg-surface-subtle px-3 text-[11px]">
        <span className="font-mono text-fg-muted truncate" title={projectPath}>
          git diff · {shortenPath(projectPath)}
        </span>
        <button
          type="button"
          disabled={loading}
          onClick={() => void loadDiff()}
          className="h-6 inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 text-[11px] text-fg-secondary hover:text-fg disabled:opacity-40 transition"
        >
          <RefreshCw className={`h-3 w-3 ${loading ? "animate-spin" : ""}`} />
          <span>{t("common.refresh")}</span>
        </button>
      </div>

      <div className="flex-1 min-h-0 overflow-auto p-4 space-y-4 font-mono text-xs">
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
              <h3 className="text-fg-muted mb-1.5 text-[11px]">git status --short</h3>
              <pre className="rounded-lg border border-line-subtle bg-code p-3 overflow-x-auto text-code-fg">
                {data.status_short || t("diff.workingTreeClean")}
              </pre>
            </section>
            {data.diff_stat && (
              <section>
                <h3 className="text-fg-muted mb-1.5 text-[11px]">git diff --stat</h3>
                <pre className="rounded-lg border border-line-subtle bg-code p-3 overflow-x-auto text-code-fg">
                  {data.diff_stat}
                </pre>
              </section>
            )}
            {data.unified_diff && (
              <section>
                <h3 className="text-fg-muted mb-1.5 text-[11px]">git diff</h3>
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
