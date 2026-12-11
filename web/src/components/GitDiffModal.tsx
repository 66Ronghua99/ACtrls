import React, { useCallback, useEffect, useState } from "react";
import type { ACtrlsClient, GitDiffResponse } from "@actrls/protocol";

interface Props {
  client: ACtrlsClient;
  machineId: string;
  projectPath: string;
  onClose: () => void;
}

export function GitDiffModal({ client, machineId, projectPath, onClose }: Props) {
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
      setErr(e instanceof Error ? e.message : "Failed to load git diff");
    } finally {
      setLoading(false);
    }
  }, [client, machineId, projectPath]);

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
      className="fixed inset-0 z-50 flex flex-col bg-slate-950"
      role="dialog"
      aria-modal="true"
      aria-label="Git Diff"
    >
      <header className="flex items-center justify-between gap-2 border-b border-slate-800 px-4 py-3 bg-slate-900">
        <span className="text-sm font-medium text-white truncate">Git Diff — {projectPath}</span>
        <div className="flex items-center gap-2 shrink-0">
          <button
            type="button"
            disabled={loading}
            onClick={() => void loadDiff()}
            className="rounded border border-slate-700 px-2.5 py-1 text-xs text-slate-300 hover:text-white disabled:opacity-50"
          >
            {loading ? "Loading..." : "Refresh"}
          </button>
          <button
            type="button"
            onClick={onClose}
            className="rounded bg-slate-800 hover:bg-slate-700 px-3 py-1 text-xs text-slate-200"
          >
            Close
          </button>
        </div>
      </header>
      <div className="flex-1 overflow-auto p-4 space-y-4 font-mono text-xs">
        {err && (
          <div
            role="alert"
            className="rounded-lg border border-amber-700 bg-amber-950/40 p-3 text-amber-200"
          >
            {err}
          </div>
        )}
        {loading && !data && !err && <p className="text-slate-400">Loading git status and diff...</p>}
        {data && (
          <>
            <section>
              <h3 className="text-slate-400 mb-1">git status --short</h3>
              <pre className="rounded-lg bg-slate-900 p-3 overflow-x-auto text-slate-200">
                {data.status_short || "(working tree clean)"}
              </pre>
            </section>
            {data.diff_stat && (
              <section>
                <h3 className="text-slate-400 mb-1">git diff --stat</h3>
                <pre className="rounded-lg bg-slate-900 p-3 overflow-x-auto text-slate-300">
                  {data.diff_stat}
                </pre>
              </section>
            )}
            {data.unified_diff && (
              <section>
                <h3 className="text-slate-400 mb-1">git diff</h3>
                <div className="rounded-lg bg-slate-900 p-3 overflow-x-auto">
                  {data.unified_diff.split("\n").map((line, i) => (
                    <div
                      key={i}
                      className={
                        line.startsWith("+") && !line.startsWith("+++")
                          ? "text-emerald-400"
                          : line.startsWith("-") && !line.startsWith("---")
                            ? "text-rose-400"
                            : line.startsWith("@@")
                              ? "text-sky-400"
                              : "text-slate-300"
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
