import React, { useCallback, useEffect, useRef, useState } from "react";
import { RefreshCw } from "lucide-react";
import type { ACtrlsClient, GitDiffResponse } from "@actrls/protocol";
import { shortenPath } from "../views/sorting.js";

interface Props {
  client: ACtrlsClient;
  machineId: string;
  projectPath: string;
}

export function GitDiffContent({ client, machineId, projectPath }: Props) {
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
      setErr(e instanceof Error ? e.message : "Failed to load git diff");
    } finally {
      if (reqId === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, [client, machineId, projectPath]);

  useEffect(() => {
    setData(null);
    void loadDiff();
  }, [loadDiff]);

  return (
    <div className="flex flex-col h-full bg-[#090A0D]">
      <div className="h-9 shrink-0 flex items-center justify-between gap-2 border-b border-white/[0.06] bg-[#0D0F14]/70 px-3 text-[11px]">
        <span className="font-mono text-zinc-400 truncate" title={projectPath}>
          git diff · {shortenPath(projectPath)}
        </span>
        <button
          type="button"
          disabled={loading}
          onClick={() => void loadDiff()}
          className="h-6 inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-[#111318] hover:bg-[#171A21] px-2 text-[11px] text-zinc-300 hover:text-zinc-100 disabled:opacity-40 transition"
        >
          <RefreshCw className={`h-3 w-3 ${loading ? "animate-spin" : ""}`} />
          <span>Refresh</span>
        </button>
      </div>

      <div className="flex-1 min-h-0 overflow-auto p-4 space-y-4 font-mono text-xs">
        {err && (
          <div
            role="alert"
            className="rounded-lg border border-amber-500/30 bg-amber-950/30 p-3 text-amber-200"
          >
            {err}
          </div>
        )}
        {loading && !data && !err && (
          <p className="text-zinc-500">Loading git status and diff...</p>
        )}
        {data && (
          <>
            <section>
              <h3 className="text-zinc-500 mb-1.5 text-[11px]">git status --short</h3>
              <pre className="rounded-lg border border-white/[0.06] bg-[#111318] p-3 overflow-x-auto text-zinc-200">
                {data.status_short || "(working tree clean)"}
              </pre>
            </section>
            {data.diff_stat && (
              <section>
                <h3 className="text-zinc-500 mb-1.5 text-[11px]">git diff --stat</h3>
                <pre className="rounded-lg border border-white/[0.06] bg-[#111318] p-3 overflow-x-auto text-zinc-300">
                  {data.diff_stat}
                </pre>
              </section>
            )}
            {data.unified_diff && (
              <section>
                <h3 className="text-zinc-500 mb-1.5 text-[11px]">git diff</h3>
                <div className="rounded-lg border border-white/[0.06] bg-[#111318] p-3 overflow-x-auto leading-5">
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
