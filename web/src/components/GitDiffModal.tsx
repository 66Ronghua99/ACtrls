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
      className="fixed inset-0 z-50 flex flex-col bg-[#090A0D]"
      role="dialog"
      aria-modal="true"
      aria-label="Git Diff"
    >
      <header className="h-12 flex items-center justify-between gap-2 border-b border-white/[0.06] px-4 bg-[#0D0F14]">
        <span className="text-xs font-mono text-zinc-200 truncate">Git Diff — {projectPath}</span>
        <div className="flex items-center gap-2 shrink-0">
          <button
            type="button"
            disabled={loading}
            onClick={() => void loadDiff()}
            className="rounded-lg border border-white/[0.08] px-2.5 py-1 text-xs text-zinc-300 hover:text-zinc-100 disabled:opacity-50"
          >
            {loading ? "Loading..." : "Refresh"}
          </button>
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg border border-white/[0.08] bg-[#171A21] hover:bg-white/[0.1] px-3 py-1 text-xs text-zinc-200"
          >
            Close
          </button>
        </div>
      </header>
      <div className="flex-1 overflow-auto p-4 space-y-4 font-mono text-xs">
        {err && (
          <div
            role="alert"
            className="rounded-lg border border-amber-500/30 bg-amber-950/30 p-3 text-amber-200"
          >
            {err}
          </div>
        )}
        {loading && !data && !err && <p className="text-zinc-500">Loading git status and diff...</p>}
        {data && (
          <>
            <section>
              <h3 className="text-zinc-500 mb-1.5">git status --short</h3>
              <pre className="rounded-lg border border-white/[0.06] bg-[#111318] p-3 overflow-x-auto text-zinc-200">
                {data.status_short || "(working tree clean)"}
              </pre>
            </section>
            {data.diff_stat && (
              <section>
                <h3 className="text-zinc-500 mb-1.5">git diff --stat</h3>
                <pre className="rounded-lg border border-white/[0.06] bg-[#111318] p-3 overflow-x-auto text-zinc-300">
                  {data.diff_stat}
                </pre>
              </section>
            )}
            {data.unified_diff && (
              <section>
                <h3 className="text-zinc-500 mb-1.5">git diff</h3>
                <div className="rounded-lg border border-white/[0.06] bg-[#111318] p-3 overflow-x-auto">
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
                              : "text-zinc-300"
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
