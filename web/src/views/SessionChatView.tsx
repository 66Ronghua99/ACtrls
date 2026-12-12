import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import {
  ArrowDown,
  ArrowLeft,
  ArrowUp,
  Bell,
  BellOff,
  FileCode2,
  GitCompare,
  MoreHorizontal,
  Pin,
  Square,
  Terminal,
} from "lucide-react";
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
import { AgentBadge, StatusIndicator } from "../components/AgentBadge.js";
import { PinnedStrip } from "../components/PinnedStrip.js";
import { formatRelativeTime, sessionCompositeKey } from "./sorting.js";

const QUICK_CHIPS = ["继续", "运行测试并汇报", "总结刚才的改动"];
const TMUX_QUICK_KEYS = ["y", "n", "Enter", "C-c"] as const;
const BOTTOM_STICKY_PX = 100;

interface Props {
  client: ACtrlsClient;
  vault: VaultKeyManager;
  session: SessionSummary;
  canLaunchManagedTmux?: boolean;
  pinnedSessions: SessionSummary[];
  embeddedInTab?: boolean;
  onBack: () => void;
  onSelectSession: (s: SessionSummary) => void;
  onTogglePin: (s: SessionSummary) => void;
  onRequestUnlock: () => void;
  onSessionChanged: () => void;
  syncGeneration?: number;
  onOpenFileLinkTab?: (link: ParsedFileLink) => void;
  onOpenFilesPanel?: () => void;
  onOpenDiffTab?: () => void;
}

export function SessionChatView({
  client,
  vault,
  session,
  canLaunchManagedTmux = false,
  pinnedSessions,
  embeddedInTab = false,
  onBack,
  onSelectSession,
  onTogglePin,
  onRequestUnlock,
  onSessionChanged,
  syncGeneration = 0,
  onOpenFileLinkTab,
  onOpenFilesPanel,
  onOpenDiffTab,
}: Props) {
  const sessionKey = sessionCompositeKey(session);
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
  const [menuOpen, setMenuOpen] = useState(false);

  const isManagedTmux = session.control_mode === "managed_tmux" && Boolean(session.pane_id);
  const hasTmux =
    (session.control_mode === "local_tmux" || session.control_mode === "managed_tmux") &&
    Boolean(session.pane_id);
  const [useTmux, setUseTmux] = useState(false);
  const [showTmux, setShowTmux] = useState(false);
  const [tmuxTail, setTmuxTail] = useState("");
  const [tmuxLoading, setTmuxLoading] = useState(false);
  const [tmuxBusyKey, setTmuxBusyKey] = useState<string | null>(null);
  const [closingTmux, setClosingTmux] = useState(false);

  // Smart scroll tracking: instant jump on initial load, smooth follow only when near bottom.
  const scrollContainerRef = useRef<HTMLDivElement | null>(null);
  const initialScrolledKeyRef = useRef<string>("");
  const isNearBottomRef = useRef<boolean>(true);
  const [showJumpLatest, setShowJumpLatest] = useState(false);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);

  const lastMarkedRef = useRef<string>("");
  const markInFlightRef = useRef<string>("");
  const reqSeqRef = useRef(0);
  const retryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const unmountedRef = useRef(false);
  const tmuxReqSeqRef = useRef(0);
  const onSessionChangedRef = useRef(onSessionChanged);
  onSessionChangedRef.current = onSessionChanged;

  const scrollToBottom = useCallback((behavior: ScrollBehavior = "instant", userTriggered = false) => {
    const el = scrollContainerRef.current;
    if (!el) return;
    if (behavior === "instant") {
      el.scrollTop = el.scrollHeight;
      isNearBottomRef.current = true;
      setShowJumpLatest(false);
      return;
    }
    if (userTriggered) {
      isNearBottomRef.current = true;
      setShowJumpLatest(false);
    }
    el.scrollTo({ top: el.scrollHeight, behavior });
  }, []);

  const handleUserScrollInterrupt = useCallback(() => {
    const el = scrollContainerRef.current;
    if (!el) return;
    const distanceFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight;
    if (distanceFromBottom > BOTTOM_STICKY_PX) {
      isNearBottomRef.current = false;
      setShowJumpLatest(true);
    }
  }, []);

  const handleScroll = useCallback(() => {
    const el = scrollContainerRef.current;
    if (!el) return;
    const distanceFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight;
    const nearBottom = distanceFromBottom <= BOTTOM_STICKY_PX;
    isNearBottomRef.current = nearBottom;
    setShowJumpLatest(!nearBottom && el.scrollHeight > el.clientHeight + BOTTOM_STICKY_PX);
  }, []);

  const clearRetryTimer = useCallback(() => {
    if (retryTimerRef.current !== null) {
      clearTimeout(retryTimerRef.current);
      retryTimerRef.current = null;
    }
  }, []);

  useEffect(() => {
    unmountedRef.current = false;
    return () => {
      unmountedRef.current = true;
      clearRetryTimer();
    };
  }, [clearRetryTimer]);

  const loadMessages = useCallback(
    async (isRetry = false) => {
      clearRetryTimer();
      const reqId = ++reqSeqRef.current;
      try {
        const resp = await client.rpc<{ messages: ContentMessage[] }>(
          session.machine_id,
          "read_messages",
          {
            agent: session.agent_type,
            session_id: session.session_id,
            before_seq: 0,
            limit: 80,
          }
        );
        if (unmountedRef.current || reqId !== reqSeqRef.current) return;
        if (resp.error) {
          setErr(`${resp.error.code}: ${resp.error.message}`);
          if (!isRetry && resp.error.code !== "ERR_UNAUTHORIZED" && resp.error.code !== "ERR_PATH_FORBIDDEN") {
            retryTimerRef.current = setTimeout(() => {
              retryTimerRef.current = null;
              if (!unmountedRef.current && reqId === reqSeqRef.current) {
                void loadMessages(true);
              }
            }, 1500);
          }
          return;
        }
        setErr("");
        setMessageState({ key: sessionKey, list: resp.payload?.messages ?? [] });
      } catch (e) {
        if (unmountedRef.current || reqId !== reqSeqRef.current) return;
        setErr(e instanceof Error ? e.message : "Failed to load messages");
        if (!isRetry) {
          retryTimerRef.current = setTimeout(() => {
            retryTimerRef.current = null;
            if (!unmountedRef.current && reqId === reqSeqRef.current) {
              void loadMessages(true);
            }
          }, 1500);
        }
      } finally {
        if (!unmountedRef.current && reqId === reqSeqRef.current) {
          setLoadingMessages(false);
        }
      }
    },
    [clearRetryTimer, client, session.agent_type, session.machine_id, session.session_id, sessionKey]
  );

  useEffect(() => {
    clearRetryTimer();
    setMessageState({ key: sessionKey, list: [] });
    setLoadingMessages(true);
    setErr("");
    setShowJumpLatest(false);
    setMenuOpen(false);
    setUseTmux(false);
    setShowTmux(false);
    setTmuxTail("");
    tmuxReqSeqRef.current += 1;
    initialScrolledKeyRef.current = "";
    isNearBottomRef.current = true;
    lastMarkedRef.current = "";
    markInFlightRef.current = "";
    return () => {
      clearRetryTimer();
    };
  }, [clearRetryTimer, sessionKey]);

  useEffect(() => {
    void loadMessages();
  }, [
    loadMessages,
    session.last_content_seq,
    session.last_user_seq,
    session.content_hash,
    session.status,
    session.last_completed_at,
    session.preview,
    syncGeneration,
  ]);

  // Auto-scroll to bottom on initial load (instant) and on new messages (only if near bottom).
  useLayoutEffect(() => {
    if (messageState.key !== sessionKey || messageState.list.length === 0) return;
    if (initialScrolledKeyRef.current !== sessionKey) {
      initialScrolledKeyRef.current = sessionKey;
      scrollToBottom("instant");
      return;
    }
    if (isNearBottomRef.current) {
      scrollToBottom("smooth");
    } else {
      setShowJumpLatest(true);
    }
  }, [messageState, sessionKey, scrollToBottom]);

  // Auto-grow textarea up to 4 lines.
  useEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, 112)}px`;
  }, [input]);

  useEffect(() => {
    if (!session.has_unread || messageState.key !== sessionKey) return;
    const last = messageState.list[messageState.list.length - 1];
    if (!last) return;
    const targetSeq = Math.min(last.seq, session.last_content_seq);
    if (targetSeq <= 0) return;

    const markKey = `${sessionKey}:${targetSeq}:${session.content_hash ?? ""}`;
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
        // retry cleanly on next render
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
    session.content_hash,
    session.has_unread,
    session.last_content_seq,
    session.machine_id,
    session.session_id,
    sessionKey,
  ]);

  const loadTmuxTail = useCallback(async () => {
    if (!session.pane_id) return;
    const reqId = ++tmuxReqSeqRef.current;
    setTmuxLoading(true);
    try {
      const resp = await client.rpc<{ output: string }>(session.machine_id, "tmux_tail", {
        pane_id: session.pane_id,
        lines: 20,
      });
      if (reqId !== tmuxReqSeqRef.current) return;
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        setTmuxTail(resp.payload?.output ?? "");
      }
    } catch (e) {
      if (reqId !== tmuxReqSeqRef.current) return;
      setErr(e instanceof Error ? e.message : "Failed to fetch tmux tail");
    } finally {
      if (reqId === tmuxReqSeqRef.current) {
        setTmuxLoading(false);
      }
    }
  }, [client, session.machine_id, session.pane_id]);

  useEffect(() => {
    if (!hasTmux) {
      if (showTmux) setShowTmux(false);
      if (tmuxTail) setTmuxTail("");
      return;
    }
    if (showTmux) {
      void loadTmuxTail();
    }
    if (useTmux) {
      setUseTmux(false);
    }
  }, [showTmux, hasTmux, useTmux, tmuxTail, loadTmuxTail]);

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

  const closeManagedTmux = async () => {
    if (!isManagedTmux || !session.pane_id) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setClosingTmux(true);
    setErr("");
    try {
      const signed = await vault.signWriteEnvelope(session.machine_id, "tmux_close_pane", {
        agent: session.agent_type,
        session_id: session.session_id,
        pane_id: session.pane_id,
      });
      const resp = await client.rpc(session.machine_id, "tmux_close_pane", signed);
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        setShowTmux(false);
        setTmuxTail("");
        onSessionChanged();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Failed to close managed tmux pane");
    } finally {
      setClosingTmux(false);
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
      const payload: Record<string, unknown> = {
        agent: session.agent_type,
        session_id: session.session_id,
        project_path: session.project_path,
        text: trimmed,
        permission_mode: permMode,
      };
      if (!hasTmux && useTmux && canLaunchManagedTmux) {
        payload.use_tmux = true;
      }
      const signed = await vault.signWriteEnvelope(session.machine_id, "send_prompt", payload);
      const resp = await client.rpc(session.machine_id, "send_prompt", signed);
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        setInput("");
        setUseTmux(false);
        isNearBottomRef.current = true;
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

  return (
    <div className="flex flex-col h-dvh md:h-full bg-[#090A0D]">
      {/* Single-row compact Header */}
      <header className="relative z-20 h-11 md:h-9 shrink-0 flex items-center justify-between gap-2 border-b border-white/[0.06] bg-[#0D0F14]/95 backdrop-blur px-2.5 md:px-3">
        <div className="flex items-center gap-2 min-w-0">
          {!embeddedInTab && (
            <button
              type="button"
              onClick={onBack}
              aria-label="Back"
              className="h-8 w-8 shrink-0 inline-flex items-center justify-center rounded-lg text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition"
            >
              <ArrowLeft className="h-4 w-4" />
            </button>
          )}
          {embeddedInTab ? (
            <div className="flex items-center gap-2 min-w-0 overflow-hidden text-[11px]">
              <AgentBadge agent={session.agent_type} compact />
              <span className="truncate text-zinc-400 font-medium">{session.project_name}</span>
              <StatusIndicator session={session} />
            </div>
          ) : (
            <div className="min-w-0">
              <div className="flex items-center gap-2 min-w-0">
                <span className="text-[13px] font-semibold tracking-tight text-zinc-100 truncate">
                  {session.title || session.session_id}
                </span>
                <StatusIndicator session={session} />
              </div>
              <div className="flex items-center gap-1.5 text-[11px] text-zinc-500 min-w-0">
                <AgentBadge agent={session.agent_type} compact />
                <span className="truncate">{session.project_name}</span>
                {permMode === "full-access" && (
                  <span className="text-[10px] text-amber-400 shrink-0">· Full</span>
                )}
              </div>
            </div>
          )}
        </div>

        {/* Actions: Desktop inline, Mobile compact (Pin + Stop + overflow menu) */}
        <div className="flex items-center gap-1 shrink-0 relative">
          <button
            type="button"
            onClick={() => onTogglePin(session)}
            title={session.pinned ? "Unpin session" : "Pin session"}
            aria-label={session.pinned ? "Unpin session" : "Pin session"}
            className={`h-7 w-7 inline-flex items-center justify-center rounded-lg transition ${
              session.pinned
                ? "bg-white/[0.09] text-zinc-100"
                : "text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100"
            }`}
          >
            <Pin className={`h-3.5 w-3.5 ${session.pinned ? "fill-current" : ""}`} />
          </button>

          {/* Desktop inline secondary buttons */}
          <div className="hidden md:flex items-center gap-1">
            <button
              type="button"
              disabled={watchBusy}
              onClick={() => void toggleWatch()}
              title={session.watched ? "Watching alerts (click to mute)" : "Watch notifications"}
              aria-label={session.watched ? "Stop watching" : "Watch notifications"}
              className={`h-7 inline-flex items-center gap-1 rounded-lg border text-[11px] transition ${
                embeddedInTab ? "w-7 justify-center px-0" : "px-2"
              } ${
                session.watched
                  ? "border-sky-500/30 bg-sky-950/30 text-sky-300"
                  : "border-white/[0.07] text-zinc-400 hover:bg-white/[0.05] hover:text-zinc-100"
              }`}
            >
              {session.watched ? <Bell className="h-3.5 w-3.5" /> : <BellOff className="h-3.5 w-3.5" />}
              {!embeddedInTab && <span>{session.watched ? "Watching" : "Watch"}</span>}
            </button>
            <button
              type="button"
              onClick={() => (onOpenFilesPanel ? onOpenFilesPanel() : setFileModal({}))}
              title="Toggle Project File Tree"
              aria-label="Files"
              className={`h-7 inline-flex items-center gap-1 rounded-lg border border-white/[0.07] text-[11px] text-zinc-300 hover:bg-white/[0.05] hover:text-zinc-100 transition ${
                embeddedInTab ? "w-7 justify-center px-0" : "px-2"
              }`}
            >
              <FileCode2 className="h-3.5 w-3.5" />
              {!embeddedInTab && <span>Files</span>}
            </button>
            {session.is_git_repo && (
              <button
                type="button"
                onClick={() => (onOpenDiffTab ? onOpenDiffTab() : setShowDiff(true))}
                title="Open Git Diff tab"
                aria-label="Diff"
                className={`h-7 inline-flex items-center gap-1 rounded-lg border border-white/[0.07] text-[11px] text-zinc-300 hover:bg-white/[0.05] hover:text-zinc-100 transition ${
                  embeddedInTab ? "w-7 justify-center px-0" : "px-2"
                }`}
              >
                <GitCompare className="h-3.5 w-3.5" />
                {!embeddedInTab && <span>Diff</span>}
              </button>
            )}
            {hasTmux && (
              <button
                type="button"
                onClick={() => setShowTmux((v) => !v)}
                title={
                  isManagedTmux
                    ? `ACtrls managed tmux ${session.pane_id} (idle 24h auto-reap)`
                    : `Local tmux ${session.pane_id}`
                }
                aria-label={isManagedTmux ? `managed tmux ${session.pane_id}` : `tmux ${session.pane_id}`}
                className={`h-7 inline-flex items-center gap-1 rounded-lg border px-2 text-[11px] font-mono transition ${
                  showTmux
                    ? "border-amber-500/30 bg-amber-950/30 text-amber-200"
                    : isManagedTmux
                      ? "border-amber-500/20 text-amber-200/90 hover:bg-amber-950/20"
                      : "border-white/[0.07] text-zinc-300 hover:bg-white/[0.05]"
                }`}
              >
                <Terminal className="h-3.5 w-3.5 shrink-0" />
                <span>
                  {isManagedTmux ? `managed ${session.pane_id}` : `tmux ${session.pane_id}`}
                </span>
              </button>
            )}
            <div
              role="group"
              aria-label="Permission policy"
              className="inline-flex items-center rounded-lg border border-white/[0.07] bg-[#111318] p-0.5 text-[11px]"
            >
              {(["default", "full-access"] as const).map((m) => (
                <button
                  key={m}
                  type="button"
                  onClick={() => setPermMode(m)}
                  className={`rounded-md px-2 py-1 font-medium transition ${
                    permMode === m
                      ? m === "full-access"
                        ? "bg-amber-500/20 text-amber-200"
                        : "bg-white/[0.1] text-zinc-100"
                      : "text-zinc-400 hover:text-zinc-200"
                  }`}
                >
                  {m === "default" ? "Default" : "Full"}
                </button>
              ))}
            </div>
          </div>

          {session.status === "running" && (
            <button
              type="button"
              disabled={abortBusy}
              onClick={() => void abortRun()}
              className="h-8 inline-flex items-center gap-1 rounded-lg bg-rose-600/90 hover:bg-rose-500 disabled:opacity-50 px-2.5 text-[11px] font-medium text-white transition"
            >
              <Square className="h-3 w-3 fill-current" />
              <span>{abortBusy ? "..." : "Stop"}</span>
            </button>
          )}

          {/* Mobile-only overflow menu (desktop shows all actions inline) */}
          <button
            type="button"
            onClick={() => setMenuOpen((v) => !v)}
            aria-label="Session tools"
            aria-expanded={menuOpen}
            className="md:hidden h-8 w-8 inline-flex items-center justify-center rounded-lg text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition"
          >
            <MoreHorizontal className="h-4 w-4" />
          </button>
        </div>
      </header>

      {/* Mobile overflow menu rendered outside backdrop-blur header so fixed positioning & z-index are never trapped */}
      {menuOpen && (
        <div className="md:hidden">
          <div
            className="fixed inset-0 z-40 bg-black/30"
            onClick={() => setMenuOpen(false)}
            aria-hidden="true"
          />
          <div
            role="menu"
            aria-label="Session tools menu"
            className="fixed right-2.5 top-[52px] z-50 w-56 rounded-xl border border-white/[0.1] bg-[#111318] p-1.5 shadow-2xl space-y-0.5 text-xs"
          >
            <button
              type="button"
              role="menuitem"
              disabled={watchBusy}
              onClick={() => {
                setMenuOpen(false);
                void toggleWatch();
              }}
              className="w-full min-h-10 flex items-center justify-between rounded-lg px-2.5 py-2 text-zinc-200 hover:bg-white/[0.06]"
            >
              <span className="flex items-center gap-2">
                <Bell className="h-3.5 w-3.5 text-zinc-400" />
                <span>Watch alerts</span>
              </span>
              <span className={session.watched ? "text-emerald-400" : "text-zinc-500"}>
                {session.watched ? "On" : "Off"}
              </span>
            </button>
            <button
              type="button"
              role="menuitem"
              onClick={() => {
                setMenuOpen(false);
                setFileModal({});
              }}
              className="w-full min-h-10 flex items-center gap-2 rounded-lg px-2.5 py-2 text-zinc-200 hover:bg-white/[0.06]"
            >
              <FileCode2 className="h-3.5 w-3.5 text-zinc-400" />
              <span>Browse Files</span>
            </button>
            {session.is_git_repo && (
              <button
                type="button"
                role="menuitem"
                onClick={() => {
                  setMenuOpen(false);
                  setShowDiff(true);
                }}
                className="w-full min-h-10 flex items-center gap-2 rounded-lg px-2.5 py-2 text-zinc-200 hover:bg-white/[0.06]"
              >
                <GitCompare className="h-3.5 w-3.5 text-zinc-400" />
                <span>Git Diff</span>
              </button>
            )}
            {hasTmux && (
              <button
                type="button"
                role="menuitem"
                onClick={() => {
                  setMenuOpen(false);
                  setShowTmux((v) => !v);
                }}
                className="w-full min-h-10 flex items-center justify-between rounded-lg px-2.5 py-2 text-zinc-200 hover:bg-white/[0.06]"
              >
                <span className="flex items-center gap-2">
                  <Terminal className="h-3.5 w-3.5 text-zinc-400" />
                  <span>{isManagedTmux ? `managed ${session.pane_id}` : `tmux ${session.pane_id}`}</span>
                </span>
                <span className="text-zinc-500">{showTmux ? "Hide" : "Show"}</span>
              </button>
            )}
            {isManagedTmux && (
              <button
                type="button"
                role="menuitem"
                disabled={closingTmux}
                onClick={() => {
                  setMenuOpen(false);
                  void closeManagedTmux();
                }}
                className="w-full min-h-10 flex items-center justify-between rounded-lg px-2.5 py-2 text-rose-300 hover:bg-rose-950/40 disabled:opacity-50"
              >
                <span className="flex items-center gap-2">
                  <Terminal className="h-3.5 w-3.5 text-rose-400" />
                  <span>{closingTmux ? "关闭中..." : "关闭 tmux"}</span>
                </span>
              </button>
            )}
            <div className="px-2.5 py-2 space-y-1.5 border-t border-white/[0.06]">
              <div className="text-[10.5px] font-medium text-zinc-400">Permission Policy</div>
              <div className="grid grid-cols-2 gap-1">
                {(["default", "full-access"] as const).map((m) => (
                  <button
                    key={m}
                    type="button"
                    onClick={() => {
                      setPermMode(m);
                      setMenuOpen(false);
                    }}
                    className={`min-h-8 rounded-md py-1 text-[11px] font-medium transition ${
                      permMode === m
                        ? m === "full-access"
                          ? "bg-amber-500/20 text-amber-200"
                          : "bg-white/[0.12] text-zinc-100"
                        : "bg-white/[0.03] text-zinc-400 hover:text-zinc-200"
                    }`}
                  >
                    {m === "default" ? "Default" : "Full"}
                  </button>
                ))}
              </div>
            </div>
          </div>
        </div>
      )}

      {/* Mobile quick-switcher across pinned sessions (only when >=2 pinned) */}
      {pinnedSessions.length >= 2 && (
        <div className="md:hidden shrink-0 border-b border-white/[0.05] bg-[#0D0F14]/70 px-2.5 py-1.5">
          <PinnedStrip
            pinnedSessions={pinnedSessions}
            activeSessionKey={sessionKey}
            onSelectSession={onSelectSession}
          />
        </div>
      )}

      {/* Optional tmux tail drawer */}
      {hasTmux && showTmux && (
        <section className="shrink-0 border-b border-white/[0.06] bg-[#0D0F14] px-3 py-2.5 space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-[11px] font-mono text-amber-300">
              {isManagedTmux ? "managed tmux" : "tmux"} {session.pane_id} (last 20 lines)
            </span>
            <div className="flex flex-wrap items-center gap-1.5">
              {TMUX_QUICK_KEYS.map((key) => (
                <button
                  key={key}
                  type="button"
                  disabled={tmuxBusyKey !== null || closingTmux}
                  onClick={() => void sendTmuxKey(key)}
                  className="rounded border border-white/[0.08] bg-[#111318] hover:bg-[#171A21] disabled:opacity-50 px-2 py-0.5 text-[11px] font-mono text-zinc-200"
                >
                  {key}
                </button>
              ))}
              <button
                type="button"
                disabled={tmuxLoading || closingTmux}
                onClick={() => void loadTmuxTail()}
                className="rounded border border-white/[0.08] px-2 py-0.5 text-[11px] text-zinc-400 hover:text-zinc-100 disabled:opacity-50"
              >
                {tmuxLoading ? "..." : "Refresh"}
              </button>
              {isManagedTmux && (
                <button
                  type="button"
                  disabled={closingTmux}
                  onClick={() => void closeManagedTmux()}
                  className="rounded border border-rose-500/30 bg-rose-950/30 hover:bg-rose-900/40 disabled:opacity-50 px-2 py-0.5 text-[11px] text-rose-200 transition"
                >
                  {closingTmux ? "关闭中..." : "关闭 tmux"}
                </button>
              )}
            </div>
          </div>
          <pre className="max-h-44 overflow-auto rounded-lg border border-white/[0.06] bg-[#090A0D] p-2.5 font-mono text-[11px] leading-4 text-zinc-300 whitespace-pre-wrap break-all">
            {tmuxTail || (tmuxLoading ? "Capturing tmux pane..." : "(empty pane output)")}
          </pre>
        </section>
      )}

      {/* Messages Container */}
      <div className="relative flex-1 min-h-0">
        <div
          ref={scrollContainerRef}
          onScroll={handleScroll}
          onWheel={handleUserScrollInterrupt}
          onTouchMove={handleUserScrollInterrupt}
          className="h-full overflow-y-auto px-3 py-4 md:px-6 md:py-6"
        >
          <div className="max-w-3xl mx-auto space-y-5">
            {loadingMessages && messages.length === 0 && (
              <p className="text-xs text-zinc-500 text-center py-8">Loading conversation...</p>
            )}
            {!loadingMessages && messages.length === 0 && (
              <p className="text-xs text-zinc-500 text-center py-8">
                No conversation messages recorded yet.
              </p>
            )}
            {messages.map((m) => {
              const rel = formatRelativeTime(m.timestamp);
              if (m.role === "user") {
                return (
                  <div key={m.seq} className="flex justify-end">
                    <div className="max-w-[88%] md:max-w-[78%] rounded-2xl rounded-br-md border border-white/[0.07] bg-[#171A21] px-3.5 py-2.5 space-y-1">
                      <MarkdownContent
                        markdown={m.markdown}
                        projectPath={session.project_path}
                        onOpenFileLink={(link) =>
                          onOpenFileLinkTab ? onOpenFileLinkTab(link) : setFileModal(link)
                        }
                      />
                      {(rel || m.origin === "remote") && (
                        <div className="flex items-center justify-end gap-1.5 text-[10px] text-zinc-500 tabular-nums pt-0.5">
                          {m.origin === "remote" && <span className="text-zinc-400">remote</span>}
                          {rel && <span>{rel}</span>}
                        </div>
                      )}
                    </div>
                  </div>
                );
              }
              return (
                <div key={m.seq} className="space-y-1.5 px-0.5">
                  <MarkdownContent
                    markdown={m.markdown}
                    projectPath={session.project_path}
                    onOpenFileLink={(link) =>
                      onOpenFileLinkTab ? onOpenFileLinkTab(link) : setFileModal(link)
                    }
                  />
                  {rel && (
                    <div className="text-[11px] text-zinc-500 tabular-nums">{rel}</div>
                  )}
                </div>
              );
            })}
          </div>
        </div>

        {/* Floating Jump to Latest button when user scrolled up */}
        {showJumpLatest && (
          <button
            type="button"
            onClick={() => scrollToBottom("smooth", true)}
            className="absolute bottom-3 left-1/2 -translate-x-1/2 inline-flex items-center gap-1.5 rounded-full border border-white/[0.14] bg-[#171A21]/95 backdrop-blur px-3.5 py-2 text-xs font-medium text-zinc-100 shadow-lg hover:bg-[#1E222B] transition"
          >
            <ArrowDown className="h-3.5 w-3.5" />
            <span>Latest</span>
          </button>
        )}
      </div>

      {/* Compact Mobile-Ergonomic Composer */}
      <div className="shrink-0 border-t border-white/[0.06] bg-[#0D0F14]/95 backdrop-blur px-3 pt-2 safe-pb">
        <div className="max-w-3xl mx-auto space-y-2">
          {err && (
            <div
              role="alert"
              className="rounded-lg border border-rose-500/30 bg-rose-950/40 px-3 py-1.5 text-xs text-rose-200 flex items-center justify-between gap-2"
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

          {/* Single-row horizontally scrollable quick chips + opt-in managed tmux toggle */}
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 overflow-x-auto no-scrollbar min-w-0">
              {QUICK_CHIPS.map((chip) => (
                <button
                  key={chip}
                  type="button"
                  disabled={sending}
                  onClick={() => void sendPrompt(chip)}
                  className="shrink-0 rounded-full border border-white/[0.08] bg-[#111318] hover:bg-[#171A21] disabled:opacity-40 px-3 py-1.5 text-xs text-zinc-300 transition"
                >
                  {chip}
                </button>
              ))}
            </div>
            {session.control_mode === "managed" && canLaunchManagedTmux && (
              <button
                type="button"
                disabled={sending}
                aria-pressed={useTmux}
                onClick={() => setUseTmux((v) => !v)}
                title="在托管 tmux 窗口中启动本次会话（闲置 24h 自动关闭）"
                className={`shrink-0 inline-flex items-center gap-1 rounded-full border px-2.5 py-1.5 text-[11px] font-mono transition ${
                  useTmux
                    ? "border-amber-500/40 bg-amber-950/35 text-amber-200"
                    : "border-white/[0.08] bg-[#111318] text-zinc-400 hover:text-zinc-200"
                }`}
              >
                <Terminal className="h-3 w-3" />
                <span>tmux</span>
              </button>
            )}
          </div>

          <div className="flex items-end gap-2">
            <textarea
              ref={textareaRef}
              rows={1}
              value={input}
              onChange={(e) => setInput(e.target.value)}
              onKeyDown={(e) => {
                if ((e.metaKey || e.ctrlKey) && e.key === "Enter" && input.trim() && !sending) {
                  e.preventDefault();
                  void sendPrompt(input);
                }
              }}
              placeholder="Send next instruction..."
              className="flex-1 resize-none rounded-xl border border-white/[0.08] bg-[#111318] px-3.5 py-2.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-white/25 focus:outline-none leading-snug"
            />
            <button
              type="button"
              disabled={sending || !input.trim()}
              onClick={() => void sendPrompt(input)}
              aria-label="Send"
              className="h-11 w-11 shrink-0 inline-flex items-center justify-center rounded-xl bg-zinc-100 hover:bg-white disabled:bg-white/[0.06] disabled:text-zinc-500 text-zinc-950 transition"
            >
              <ArrowUp className="h-4 w-4 stroke-[2.25]" />
            </button>
          </div>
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
