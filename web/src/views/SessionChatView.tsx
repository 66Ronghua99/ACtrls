import React, { useCallback, useEffect, useRef, useState } from "react";
import type {
  ACtrlsClient,
  ContentMessage,
  ParsedFileLink,
  SessionSummary,
  VaultKeyManager,
} from "@actrls/protocol";
import { MarkdownContent } from "../components/MarkdownContent.js";
import { FileViewerModal } from "../components/FileViewerModal.js";
import { GitDiffModal } from "../components/GitDiffModal.js";

const QUICK_CHIPS = ["继续", "运行测试并汇报", "总结刚才的改动"];
const TMUX_QUICK_KEYS = ["y", "n", "Enter", "C-c"] as const;

interface Props {
  client: ACtrlsClient;
  vault: VaultKeyManager;
  session: SessionSummary;
  onBack: () => void;
  onRequestUnlock: () => void;
  onSessionChanged: () => void;
}

function statusBadge(status: SessionSummary["status"]): { label: string; className: string } {
  switch (status) {
    case "waiting_input":
      return { label: "Needs Input", className: "bg-amber-500/20 text-amber-300" };
    case "running":
      return { label: "Running", className: "bg-sky-500/20 text-sky-300" };
    case "error":
      return { label: "Error", className: "bg-rose-500/20 text-rose-300" };
    default:
      return { label: "Idle", className: "bg-slate-800 text-slate-400" };
  }
}

export function SessionChatView({
  client,
  vault,
  session,
  onBack,
  onRequestUnlock,
  onSessionChanged,
}: Props) {
  const sessionKey = `${session.machine_id}:${session.agent_type}:${session.session_id}`;
  const [messageState, setMessageState] = useState<{ key: string; list: ContentMessage[] }>({
    key: sessionKey,
    list: [],
  });
  const messages = messageState.key === sessionKey ? messageState.list : [];
  const [loadingMessages, setLoadingMessages] = useState(true);
  const [input, setInput] = useState("");
  const [permMode, setPermMode] = useState<"default" | "full-access">("default");
  const [sending, setSending] = useState(false);
  const [watchBusy, setWatchBusy] = useState(false);
  const [abortBusy, setAbortBusy] = useState(false);
  const [err, setErr] = useState("");
  const [fileModal, setFileModal] = useState<ParsedFileLink | { path?: string } | null>(null);
  const [showDiff, setShowDiff] = useState(false);

  const hasTmux = session.control_mode === "local_tmux" && Boolean(session.pane_id);
  const [showTmux, setShowTmux] = useState(false);
  const [tmuxTail, setTmuxTail] = useState("");
  const [tmuxLoading, setTmuxLoading] = useState(false);
  const [tmuxBusyKey, setTmuxBusyKey] = useState<string | null>(null);

  const lastMarkedRef = useRef<string>("");
  const markInFlightRef = useRef<string>("");
  const reqSeqRef = useRef(0);
  const onSessionChangedRef = useRef(onSessionChanged);
  onSessionChangedRef.current = onSessionChanged;

  const loadMessages = useCallback(async () => {
    const reqId = ++reqSeqRef.current;
    try {
      const resp = await client.rpc<{ messages: ContentMessage[] }>(
        session.machine_id,
        "read_messages",
        {
          agent: session.agent_type,
          session_id: session.session_id,
          before_seq: 0,
          limit: 50,
        }
      );
      if (reqId !== reqSeqRef.current) return;
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      setMessageState({ key: sessionKey, list: resp.payload?.messages ?? [] });
    } catch (e) {
      if (reqId !== reqSeqRef.current) return;
      setErr(e instanceof Error ? e.message : "Failed to load messages");
    } finally {
      if (reqId === reqSeqRef.current) {
        setLoadingMessages(false);
      }
    }
  }, [client, session.agent_type, session.machine_id, session.session_id, sessionKey]);

  useEffect(() => {
    setMessageState({ key: sessionKey, list: [] });
    setLoadingMessages(true);
    setErr("");
    lastMarkedRef.current = "";
    markInFlightRef.current = "";
  }, [sessionKey]);

  useEffect(() => {
    void loadMessages();
  }, [loadMessages, session.last_content_seq]);

  useEffect(() => {
    if (!session.has_unread || messageState.key !== sessionKey) return;
    const last = messageState.list[messageState.list.length - 1];
    if (!last) return;
    const targetSeq = Math.min(last.seq, session.last_content_seq);
    if (targetSeq <= 0) return;

    const markKey = `${sessionKey}:${targetSeq}`;
    if (lastMarkedRef.current === markKey || markInFlightRef.current === markKey) {
      return;
    }

    let cancelled = false;
    markInFlightRef.current = markKey;

    void (async () => {
      try {
        const markResp = await client.rpc(session.machine_id, "mark_read", {
          agent: session.agent_type,
          session_id: session.session_id,
          seq: targetSeq,
        });
        if (cancelled) return;
        if (!markResp.error) {
          lastMarkedRef.current = markKey;
          onSessionChangedRef.current();
        }
      } catch {
        // Leave lastMarkedRef unset so transient errors can retry cleanly
      } finally {
        if (markInFlightRef.current === markKey) {
          markInFlightRef.current = "";
        }
      }
    })();

    return () => {
      cancelled = true;
      if (markInFlightRef.current === markKey) {
        markInFlightRef.current = "";
      }
    };
  }, [
    client,
    messageState,
    session.agent_type,
    session.has_unread,
    session.last_content_seq,
    session.machine_id,
    session.session_id,
    sessionKey,
  ]);

  const loadTmuxTail = useCallback(async () => {
    if (!session.pane_id) return;
    setTmuxLoading(true);
    try {
      const resp = await client.rpc<{ output: string }>(session.machine_id, "tmux_tail", {
        pane_id: session.pane_id,
        lines: 20,
      });
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        setTmuxTail(resp.payload?.output ?? "");
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Failed to fetch tmux tail");
    } finally {
      setTmuxLoading(false);
    }
  }, [client, session.machine_id, session.pane_id]);

  useEffect(() => {
    if (showTmux && hasTmux) {
      void loadTmuxTail();
    }
  }, [showTmux, hasTmux, loadTmuxTail]);

  const toggleWatch = async () => {
    setWatchBusy(true);
    setErr("");
    try {
      const resp = await client.rpc(session.machine_id, "set_watch", {
        agent: session.agent_type,
        session_id: session.session_id,
        watched: !session.watched,
      });
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        onSessionChanged();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Failed to toggle watch");
    } finally {
      setWatchBusy(false);
    }
  };

  const sendTmuxKey = async (key: (typeof TMUX_QUICK_KEYS)[number]) => {
    if (!session.pane_id) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setTmuxBusyKey(key);
    setErr("");
    try {
      const signed = await vault.signWriteEnvelope(session.machine_id, "tmux_send_keys", {
        pane_id: session.pane_id,
        key,
      });
      const resp = await client.rpc(session.machine_id, "tmux_send_keys", signed);
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        setTimeout(() => {
          void loadTmuxTail();
        }, 250);
        onSessionChanged();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Failed to send tmux key");
    } finally {
      setTmuxBusyKey(null);
    }
  };

  const sendPrompt = async (textToSend: string) => {
    const trimmed = textToSend.trim();
    if (!trimmed) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setSending(true);
    setErr("");
    try {
      const signed = await vault.signWriteEnvelope(session.machine_id, "send_prompt", {
        agent: session.agent_type,
        session_id: session.session_id,
        project_path: session.project_path,
        text: trimmed,
        permission_mode: permMode,
      });
      const resp = await client.rpc(session.machine_id, "send_prompt", signed);
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        setInput("");
        onSessionChanged();
        void loadMessages();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Failed to send prompt");
    } finally {
      setSending(false);
    }
  };

  const abortRun = async () => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setAbortBusy(true);
    setErr("");
    try {
      const signed = await vault.signWriteEnvelope(session.machine_id, "abort_session", {
        agent: session.agent_type,
        session_id: session.session_id,
      });
      const resp = await client.rpc(session.machine_id, "abort_session", signed);
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        onSessionChanged();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Failed to abort session");
    } finally {
      setAbortBusy(false);
    }
  };

  const badge = statusBadge(session.status);

  return (
    <div className="flex flex-col h-[calc(100vh-3.5rem)] max-w-4xl mx-auto">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 px-3 py-2 bg-slate-900/70">
        <div className="flex items-center gap-2 min-w-0">
          <button
            type="button"
            onClick={onBack}
            className="text-xs text-sky-400 hover:text-sky-300 shrink-0"
          >
            ← Back
          </button>
          <div className="min-w-0">
            <div className="flex items-center gap-2">
              <span className="text-xs font-medium text-white truncate">
                {session.title || session.session_id}
              </span>
              <span
                className={`shrink-0 rounded-full px-2 py-0.5 text-[10px] font-medium ${badge.className}`}
              >
                {badge.label}
              </span>
            </div>
            <div className="text-[11px] font-mono text-slate-400 truncate">
              {session.agent_type} · {session.project_name} · {session.control_mode}
            </div>
          </div>
        </div>
        <div className="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            disabled={watchBusy}
            onClick={() => void toggleWatch()}
            className={`rounded border px-2 py-1 text-[11px] transition ${
              session.watched
                ? "border-sky-500 bg-sky-950/60 text-sky-300"
                : "border-slate-700 text-slate-300 hover:border-slate-500"
            }`}
          >
            {session.watched ? "Watching" : "Watch"}
          </button>
          <button
            type="button"
            onClick={() => setFileModal({})}
            className="rounded border border-slate-700 px-2 py-1 text-[11px] text-slate-200 hover:border-slate-500"
          >
            Files
          </button>
          {session.is_git_repo && (
            <button
              type="button"
              onClick={() => setShowDiff(true)}
              className="rounded border border-slate-700 px-2 py-1 text-[11px] text-slate-200 hover:border-slate-500"
            >
              Diff
            </button>
          )}
          {hasTmux && (
            <button
              type="button"
              onClick={() => setShowTmux((v) => !v)}
              className={`rounded border px-2 py-1 text-[11px] font-mono ${
                showTmux
                  ? "border-amber-500 bg-amber-950/50 text-amber-200"
                  : "border-slate-700 text-slate-200 hover:border-slate-500"
              }`}
            >
              tmux
            </button>
          )}
          {session.status === "running" && (
            <button
              type="button"
              disabled={abortBusy}
              onClick={() => void abortRun()}
              className="rounded bg-rose-600 hover:bg-rose-500 disabled:opacity-50 px-2.5 py-1 text-[11px] font-medium text-white"
            >
              {abortBusy ? "Stopping..." : "Stop"}
            </button>
          )}
        </div>
      </div>

      {hasTmux && showTmux && (
        <section className="border-b border-slate-800 bg-slate-950 px-3 py-2.5 space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-[11px] font-mono text-amber-300">
              tmux pane {session.pane_id} (last 20 lines)
            </span>
            <div className="flex flex-wrap items-center gap-1.5">
              {TMUX_QUICK_KEYS.map((key) => (
                <button
                  key={key}
                  type="button"
                  disabled={tmuxBusyKey !== null}
                  onClick={() => void sendTmuxKey(key)}
                  className="rounded border border-slate-700 bg-slate-900 hover:border-amber-500 disabled:opacity-50 px-2 py-0.5 text-[11px] font-mono text-slate-200"
                >
                  {key}
                </button>
              ))}
              <button
                type="button"
                disabled={tmuxLoading}
                onClick={() => void loadTmuxTail()}
                className="rounded border border-slate-700 px-2 py-0.5 text-[11px] text-slate-300 hover:text-white disabled:opacity-50"
              >
                {tmuxLoading ? "..." : "Refresh"}
              </button>
            </div>
          </div>
          <pre className="max-h-48 overflow-auto rounded-lg border border-slate-800 bg-black/70 p-2.5 font-mono text-[11px] leading-4 text-slate-200 whitespace-pre-wrap break-all">
            {tmuxTail || (tmuxLoading ? "Capturing tmux pane..." : "(empty pane output)")}
          </pre>
        </section>
      )}

      <div className="flex-1 overflow-y-auto p-3 md:p-5 space-y-4">
        {loadingMessages && messages.length === 0 && (
          <p className="text-xs text-slate-500 text-center py-6">Loading conversation...</p>
        )}
        {!loadingMessages && messages.length === 0 && (
          <p className="text-xs text-slate-500 text-center py-6">
            No content messages recorded yet.
          </p>
        )}
        {messages.map((m) => (
          <div
            key={m.seq}
            className={`rounded-2xl px-4 py-3 ${
              m.role === "user"
                ? "ml-8 bg-sky-950/60 border border-sky-800/60"
                : "mr-4 bg-slate-900 border border-slate-800"
            }`}
          >
            <div className="mb-1 flex items-center justify-between text-[10px] uppercase tracking-wider text-slate-500">
              <span>{m.role}</span>
              {m.origin === "remote" && <span className="text-sky-500/80">remote</span>}
            </div>
            <MarkdownContent
              markdown={m.markdown}
              projectPath={session.project_path}
              onOpenFileLink={(link) => setFileModal(link)}
            />
          </div>
        ))}
      </div>

      <div className="border-t border-slate-800 bg-slate-900/90 p-3 space-y-2">
        {err && (
          <div
            role="alert"
            className="rounded-lg border border-rose-800 bg-rose-950/60 px-3 py-1.5 text-xs text-rose-200 flex items-center justify-between gap-2"
          >
            <span className="font-mono break-all">{err}</span>
            <button
              type="button"
              onClick={() => setErr("")}
              className="text-[11px] text-rose-300 hover:text-white shrink-0"
            >
              Dismiss
            </button>
          </div>
        )}
        <div className="flex flex-wrap items-center gap-1.5">
          {QUICK_CHIPS.map((chip) => (
            <button
              key={chip}
              type="button"
              disabled={sending}
              onClick={() => void sendPrompt(chip)}
              className="rounded-full border border-slate-700 bg-slate-950 px-2.5 py-0.5 text-[11px] text-slate-300 hover:border-sky-500 disabled:opacity-40"
            >
              {chip}
            </button>
          ))}
          <select
            value={permMode}
            onChange={(e) => setPermMode(e.target.value as "default" | "full-access")}
            aria-label="Permission Mode"
            className="ml-auto rounded bg-slate-950 border border-slate-700 px-2 py-0.5 text-[11px] text-slate-300"
          >
            <option value="default">Default Policy</option>
            <option value="full-access">Full Access</option>
          </select>
        </div>
        <div className="flex gap-2">
          <textarea
            rows={2}
            value={input}
            onChange={(e) => setInput(e.target.value)}
            onKeyDown={(e) => {
              if ((e.metaKey || e.ctrlKey) && e.key === "Enter" && input.trim() && !sending) {
                e.preventDefault();
                void sendPrompt(input);
              }
            }}
            placeholder="Send next instruction to this session..."
            className="flex-1 rounded-xl bg-slate-950 border border-slate-700 px-3 py-2 text-sm text-white focus:border-sky-500 focus:outline-none"
          />
          <button
            type="button"
            disabled={sending || !input.trim()}
            onClick={() => void sendPrompt(input)}
            className="rounded-xl bg-sky-600 hover:bg-sky-500 disabled:opacity-40 px-4 text-sm font-medium text-white"
          >
            {sending ? "..." : "Send"}
          </button>
        </div>
      </div>

      {fileModal && (
        <FileViewerModal
          client={client}
          machineId={session.machine_id}
          projectPath={session.project_path}
          initialPath={fileModal.path}
          highlightStart={"startLine" in fileModal ? fileModal.startLine : undefined}
          highlightEnd={"endLine" in fileModal ? fileModal.endLine : undefined}
          onClose={() => setFileModal(null)}
        />
      )}
      {showDiff && (
        <GitDiffModal
          client={client}
          machineId={session.machine_id}
          projectPath={session.project_path}
          onClose={() => setShowDiff(false)}
        />
      )}
    </div>
  );
}
