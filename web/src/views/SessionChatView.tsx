import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import {
  ArrowDown,
  ArrowLeft,
  ArrowUp,
  Bell,
  BellOff,
  FileCode2,
  GitCompare,
  Loader2,
  MoreHorizontal,
  Pin,
  Square,
  Terminal,
} from "lucide-react";
import type {
  ACtrlsClient,
  ContentMessage,
  InteractionRequestedEvent,
  InteractionResolvedEvent,
  LiveActivity,
  ParsedFileLink,
  PendingInteraction,
  SessionConfigState,
  SessionLiveState,
  SessionLiveUpdateEvent,
  SessionSummary,
  VaultKeyManager,
} from "@actrls/protocol";
import { MarkdownContent } from "../components/MarkdownContent.js";
import { FileViewerModal } from "../components/FileViewerModal.js";
import { GitDiffModal } from "../components/GitDiffModal.js";
import { AgentBadge, StatusIndicator } from "../components/AgentBadge.js";
import { PinnedStrip } from "../components/PinnedStrip.js";
import {
  ComposerControlStrip,
  type ConfigUpdatePatch,
} from "../components/ComposerControlStrip.js";
import {
  InteractionCard,
  type InteractionAnswerPayload,
} from "../components/InteractionCard.js";
import { formatRelativeTime, sessionCompositeKey } from "./sorting.js";

const QUICK_CHIPS = ["继续", "运行测试并汇报", "总结刚才的改动"];
const TMUX_QUICK_KEYS = ["y", "n", "Enter", "C-c"] as const;
const BOTTOM_STICKY_PX = 100;

interface Props {
  client: ACtrlsClient;
  vault: VaultKeyManager;
  session: SessionSummary;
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

function initialConfigFromSummary(s: SessionSummary): SessionConfigState {
  return {
    permission_mode: s.permission_mode === "full-access" ? "full-access" : "default",
    allow_full_access: false, // fail-closed until get_session_live_state confirms local policy
    current_model: s.model,
    available_models: [],
    current_effort: s.effort,
    available_efforts: [],
    current_agent_mode: s.agent_mode,
    available_agent_modes: [],
    runtime_active: s.control_mode === "native",
  };
}

export function SessionChatView({
  client,
  vault,
  session,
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
  const [sending, setSending] = useState(false);
  const [configBusy, setConfigBusy] = useState(false);
  const [takeoverBusy, setTakeoverBusy] = useState(false);
  const [watchBusy, setWatchBusy] = useState(false);
  const [abortBusy, setAbortBusy] = useState(false);
  const [submittingInteractionId, setSubmittingInteractionId] = useState<string | null>(null);
  const [err, setErr] = useState("");
  const [fileModal, setFileModal] = useState<ParsedFileLink | { path?: string } | null>(null);
  const [showDiff, setShowDiff] = useState(false);
  const [menuOpen, setMenuOpen] = useState(false);

  // Live native interactive state (warm re-attach + real-time WSS events).
  const [liveConfig, setLiveConfig] = useState<SessionConfigState>(() =>
    initialConfigFromSummary(session)
  );
  const [pendingInteractions, setPendingInteractions] = useState<PendingInteraction[]>([]);
  const [liveActivity, setLiveActivity] = useState<LiveActivity | null>(null);
  const [streamingMarkdown, setStreamingMarkdown] = useState("");

  // Local terminal tmux compatibility (user's own personal tmux panes only).
  const hasLocalTmux = session.control_mode === "local_tmux" && Boolean(session.pane_id);
  const [showTmux, setShowTmux] = useState(false);
  const [tmuxTail, setTmuxTail] = useState("");
  const [tmuxLoading, setTmuxLoading] = useState(false);
  const [tmuxBusyKey, setTmuxBusyKey] = useState<string | null>(null);

  // Smart scroll tracking: instant jump on initial load, smooth follow only when near bottom.
  const scrollContainerRef = useRef<HTMLDivElement | null>(null);
  const initialScrolledKeyRef = useRef<string>("");
  const isNearBottomRef = useRef<boolean>(true);
  const [showJumpLatest, setShowJumpLatest] = useState(false);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);

  const lastMarkedRef = useRef<string>("");
  const markInFlightRef = useRef<string>("");
  const reqSeqRef = useRef(0);
  const liveReqSeqRef = useRef(0);
  const retryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const unmountedRef = useRef(false);
  const tmuxReqSeqRef = useRef(0);
  const onSessionChangedRef = useRef(onSessionChanged);
  onSessionChangedRef.current = onSessionChanged;

  const scrollToBottom = useCallback(
    (behavior: ScrollBehavior = "instant", userTriggered = false) => {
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
    },
    []
  );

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
          if (
            !isRetry &&
            resp.error.code !== "ERR_UNAUTHORIZED" &&
            resp.error.code !== "ERR_PATH_FORBIDDEN"
          ) {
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

  const loadLiveState = useCallback(async () => {
    const reqId = ++liveReqSeqRef.current;
    try {
      const resp = await client.rpc<SessionLiveState>(
        session.machine_id,
        "get_session_live_state",
        {
          agent: session.agent_type,
          session_id: session.session_id,
        }
      );
      if (unmountedRef.current || reqId !== liveReqSeqRef.current) return;
      if (!resp.error && resp.payload) {
        setLiveConfig(resp.payload.config);
        setPendingInteractions(resp.payload.pending_interactions ?? []);
        setLiveActivity(resp.payload.activity ?? null);
        setStreamingMarkdown(resp.payload.streaming_markdown ?? "");
      }
    } catch {
      // keep existing fallback config on transient fetch failure
    }
  }, [client, session.agent_type, session.machine_id, session.session_id]);

  // Reset per-session state when switching sessions.
  useEffect(() => {
    clearRetryTimer();
    setMessageState({ key: sessionKey, list: [] });
    setLoadingMessages(true);
    setErr("");
    setShowJumpLatest(false);
    setMenuOpen(false);
    setShowTmux(false);
    setTmuxTail("");
    setLiveConfig(initialConfigFromSummary(session));
    setPendingInteractions([]);
    setLiveActivity(null);
    setStreamingMarkdown("");
    tmuxReqSeqRef.current += 1;
    initialScrolledKeyRef.current = "";
    isNearBottomRef.current = true;
    lastMarkedRef.current = "";
    markInFlightRef.current = "";
    return () => {
      clearRetryTimer();
    };
  }, [clearRetryTimer, sessionKey]);

  // Warm re-attach on open, reconnect (syncGeneration), or control_mode transition.
  // Deliberately exclude pending_interaction_count so in-flight RPCs never race/overwrite newer WS events.
  useEffect(() => {
    void loadLiveState();
  }, [loadLiveState, syncGeneration, session.control_mode]);

  // Keep liveConfig synchronized with cross-device session.updated broadcasts and clear stale stream on idle/error.
  useEffect(() => {
    setLiveConfig((prev) => ({
      ...prev,
      ...(session.permission_mode ? { permission_mode: session.permission_mode } : {}),
      ...(session.model ? { current_model: session.model } : {}),
      ...(session.effort ? { current_effort: session.effort } : {}),
      ...(session.agent_mode ? { current_agent_mode: session.agent_mode } : {}),
    }));
    if (session.status === "idle" || session.status === "error") {
      setStreamingMarkdown("");
      setLiveActivity(null);
    }
  }, [
    session.permission_mode,
    session.model,
    session.effort,
    session.agent_mode,
    session.status,
  ]);

  // Subscribe to real-time interaction & streaming events for this session.
  useEffect(() => {
    return client.subscribeEvent((frame) => {
      if (frame.type !== "event") return;
      if (frame.action === "session.interaction_requested") {
        const ev = frame.payload as InteractionRequestedEvent | undefined;
        const mid = ev?.machine_id || frame.machine_id;
        if (
          mid !== session.machine_id ||
          ev?.agent_type !== session.agent_type ||
          ev?.session_id !== session.session_id
        ) {
          return;
        }
        setPendingInteractions((prev) =>
          prev.some((x) => x.interaction_id === ev.interaction_id) ? prev : [...prev, ev]
        );
        setLiveActivity({
          phase: "waiting_input",
          label: "Waiting for your response",
          updated_at: ev.created_at || Math.floor(Date.now() / 1000),
        });
      } else if (frame.action === "session.interaction_resolved") {
        const ev = frame.payload as InteractionResolvedEvent | undefined;
        const mid = ev?.machine_id || frame.machine_id;
        if (
          mid !== session.machine_id ||
          ev?.agent_type !== session.agent_type ||
          ev?.session_id !== session.session_id
        ) {
          return;
        }
        setPendingInteractions((prev) =>
          prev.filter((x) => x.interaction_id !== ev.interaction_id)
        );
      } else if (frame.action === "session.live_update") {
        const ev = frame.payload as SessionLiveUpdateEvent | undefined;
        const mid = ev?.machine_id || frame.machine_id;
        if (
          mid !== session.machine_id ||
          ev?.agent_type !== session.agent_type ||
          ev?.session_id !== session.session_id
        ) {
          return;
        }
        if (ev.activity) {
          setLiveActivity(ev.activity.phase === "idle" ? null : ev.activity);
        }
        if (ev.reset_stream) {
          setStreamingMarkdown("");
        } else if (typeof ev.streaming_markdown === "string") {
          setStreamingMarkdown(ev.streaming_markdown);
        }
      }
    });
  }, [client, session.agent_type, session.machine_id, session.session_id]);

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

  // Auto-scroll to bottom on initial load (instant) and on new messages / streaming updates (if near bottom).
  useLayoutEffect(() => {
    if (messageState.key !== sessionKey) return;
    if (messageState.list.length === 0 && !streamingMarkdown) return;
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
  }, [messageState, streamingMarkdown, sessionKey, scrollToBottom]);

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
    if (!hasLocalTmux) {
      if (showTmux) setShowTmux(false);
      if (tmuxTail) setTmuxTail("");
      return;
    }
    if (showTmux) {
      void loadTmuxTail();
    }
  }, [showTmux, hasLocalTmux, tmuxTail, loadTmuxTail]);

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

  const updateSessionConfig = async (patch: ConfigUpdatePatch) => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setConfigBusy(true);
    setErr("");
    try {
      const payload: Record<string, unknown> = {
        agent: session.agent_type,
        session_id: session.session_id,
        project_path: session.project_path,
      };
      if (patch.permission_mode) payload.permission_mode = patch.permission_mode;
      if (patch.model) payload.model = patch.model;
      if (patch.effort) payload.effort = patch.effort;
      if (patch.agent_mode) payload.agent_mode = patch.agent_mode;

      const signed = await vault.signWriteEnvelope(
        session.machine_id,
        "set_session_config",
        payload
      );
      const resp = await client.rpc<SessionConfigState>(
        session.machine_id,
        "set_session_config",
        signed
      );
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else if (resp.payload) {
        setLiveConfig(resp.payload);
        onSessionChanged();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Failed to update session configuration");
    } finally {
      setConfigBusy(false);
    }
  };

  const takeoverNative = async () => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setTakeoverBusy(true);
    setErr("");
    try {
      const signed = await vault.signWriteEnvelope(session.machine_id, "takeover_native", {
        agent: session.agent_type,
        session_id: session.session_id,
        project_path: session.project_path,
      });
      const resp = await client.rpc<SessionSummary>(
        session.machine_id,
        "takeover_native",
        signed
      );
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        setShowTmux(false);
        onSessionChanged();
        void loadLiveState();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Failed to switch to native control");
    } finally {
      setTakeoverBusy(false);
    }
  };

  const respondToInteraction = async (answer: InteractionAnswerPayload) => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setSubmittingInteractionId(answer.interaction_id);
    setErr("");
    try {
      const payload: Record<string, unknown> = {
        agent: session.agent_type,
        session_id: session.session_id,
        interaction_id: answer.interaction_id,
      };
      if (answer.decision) payload.decision = answer.decision;
      if (answer.answers) payload.answers = answer.answers;
      if (answer.custom_texts) payload.custom_texts = answer.custom_texts;

      const signed = await vault.signWriteEnvelope(
        session.machine_id,
        "respond_interaction",
        payload
      );
      const resp = await client.rpc(session.machine_id, "respond_interaction", signed);
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        setPendingInteractions((prev) =>
          prev.filter((x) => x.interaction_id !== answer.interaction_id)
        );
        onSessionChanged();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Failed to submit response");
    } finally {
      setSubmittingInteractionId(null);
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
      };
      // Only attach permission_mode for legacy headless fallback sessions; native sessions
      // persist authoritative config via set_session_config.
      if (session.control_mode === "managed" && liveConfig.permission_mode) {
        payload.permission_mode = liveConfig.permission_mode;
      }
      const signed = await vault.signWriteEnvelope(session.machine_id, "send_prompt", payload);
      const resp = await client.rpc(session.machine_id, "send_prompt", signed);
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        setInput("");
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
        setPendingInteractions([]);
        setLiveActivity(null);
        setStreamingMarkdown("");
        onSessionChanged();
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Failed to abort session");
    } finally {
      setAbortBusy(false);
    }
  };

  const isActiveTurn =
    session.status === "running" ||
    session.status === "waiting_input" ||
    pendingInteractions.length > 0;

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
              {session.watched ? (
                <Bell className="h-3.5 w-3.5" />
              ) : (
                <BellOff className="h-3.5 w-3.5" />
              )}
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
            {hasLocalTmux && (
              <button
                type="button"
                onClick={() => setShowTmux((v) => !v)}
                title={`Local tmux ${session.pane_id}`}
                aria-label={`tmux ${session.pane_id}`}
                className={`h-7 inline-flex items-center gap-1 rounded-lg border px-2 text-[11px] font-mono transition ${
                  showTmux
                    ? "border-amber-500/30 bg-amber-950/30 text-amber-200"
                    : "border-white/[0.07] text-zinc-300 hover:bg-white/[0.05]"
                }`}
              >
                <Terminal className="h-3.5 w-3.5 shrink-0" />
                <span>tmux {session.pane_id}</span>
              </button>
            )}
          </div>

          {isActiveTurn && (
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

          {/* Mobile-only overflow menu (Watch, Files, Diff, local tmux) */}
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

      {/* Mobile overflow menu */}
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
            className="fixed right-2.5 top-[52px] z-50 w-52 rounded-xl border border-white/[0.1] bg-[#111318] p-1.5 shadow-2xl space-y-0.5 text-xs"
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
            {hasLocalTmux && (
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
                  <span>tmux {session.pane_id}</span>
                </span>
                <span className="text-zinc-500">{showTmux ? "Hide" : "Show"}</span>
              </button>
            )}
          </div>
        </div>
      )}

      {/* Mobile quick-switcher across pinned sessions */}
      {pinnedSessions.length >= 2 && (
        <div className="md:hidden shrink-0 border-b border-white/[0.05] bg-[#0D0F14]/70 px-2.5 py-1.5">
          <PinnedStrip
            pinnedSessions={pinnedSessions}
            activeSessionKey={sessionKey}
            onSelectSession={onSelectSession}
          />
        </div>
      )}

      {/* Optional local_tmux tail drawer */}
      {hasLocalTmux && showTmux && (
        <section className="shrink-0 border-b border-white/[0.06] bg-[#0D0F14] px-3 py-2.5 space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-[11px] font-mono text-amber-300">
              local tmux {session.pane_id} (last 20 lines)
            </span>
            <div className="flex flex-wrap items-center gap-1.5">
              {TMUX_QUICK_KEYS.map((key) => (
                <button
                  key={key}
                  type="button"
                  disabled={tmuxBusyKey !== null}
                  onClick={() => void sendTmuxKey(key)}
                  className="rounded border border-white/[0.08] bg-[#111318] hover:bg-[#171A21] disabled:opacity-50 px-2 py-0.5 text-[11px] font-mono text-zinc-200"
                >
                  {key}
                </button>
              ))}
              <button
                type="button"
                disabled={tmuxLoading}
                onClick={() => void loadTmuxTail()}
                className="rounded border border-white/[0.08] px-2 py-0.5 text-[11px] text-zinc-400 hover:text-zinc-100 disabled:opacity-50"
              >
                {tmuxLoading ? "..." : "Refresh"}
              </button>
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
            {loadingMessages && messages.length === 0 && !streamingMarkdown && (
              <p className="text-xs text-zinc-500 text-center py-8">Loading conversation...</p>
            )}
            {!loadingMessages && messages.length === 0 && !streamingMarkdown && (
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
                  {rel && <div className="text-[11px] text-zinc-500 tabular-nums">{rel}</div>}
                </div>
              );
            })}

            {/* Transient in-flight streaming prose bubble (memory-only, gated on active turn) */}
            {streamingMarkdown && isActiveTurn && (
              <div className="space-y-1.5 px-0.5 opacity-95">
                <MarkdownContent
                  markdown={streamingMarkdown}
                  projectPath={session.project_path}
                  onOpenFileLink={(link) =>
                    onOpenFileLinkTab ? onOpenFileLinkTab(link) : setFileModal(link)
                  }
                />
                <div className="inline-flex items-center gap-1.5 text-[11px] text-sky-400/90">
                  <Loader2 className="h-3 w-3 animate-spin" />
                  <span>Streaming...</span>
                </div>
              </div>
            )}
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

      {/* Interactive Confirmation Dock + Direct Runtime Controls + Composer */}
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

          {/* Lightweight single-line live activity bar */}
          {liveActivity && liveActivity.phase !== "idle" && pendingInteractions.length === 0 && (
            <div className="flex items-center gap-1.5 px-1 text-[11.5px] text-zinc-400">
              <Loader2 className="h-3 w-3 animate-spin text-sky-400 shrink-0" />
              <span className="truncate">{liveActivity.label || "Working..."}</span>
            </div>
          )}

          {/* Structured approval / ask_user_question card (always visible without scrolling) */}
          {pendingInteractions.length > 0 && (
            <InteractionCard
              interactions={pendingInteractions}
              submittingId={submittingInteractionId}
              onRespond={(ans) => void respondToInteraction(ans)}
            />
          )}

          {/* Direct Permission / Model / Effort / Mode strip (Desktop & Mobile unified) */}
          <ComposerControlStrip
            controlMode={session.control_mode}
            paneId={session.pane_id}
            config={liveConfig}
            busy={configBusy || sending}
            takeoverBusy={takeoverBusy}
            onUpdateConfig={(patch) => void updateSessionConfig(patch)}
            onTakeoverNative={() => void takeoverNative()}
          />

          {/* Quick instruction chips */}
          <div className="flex items-center gap-1.5 overflow-x-auto no-scrollbar">
            {QUICK_CHIPS.map((chip) => (
              <button
                key={chip}
                type="button"
                disabled={sending || pendingInteractions.length > 0}
                onClick={() => void sendPrompt(chip)}
                className="shrink-0 rounded-full border border-white/[0.08] bg-[#111318] hover:bg-[#171A21] disabled:opacity-40 px-3 py-1 text-xs text-zinc-300 transition"
              >
                {chip}
              </button>
            ))}
          </div>

          <div className="flex items-end gap-2">
            <textarea
              ref={textareaRef}
              rows={1}
              value={input}
              disabled={pendingInteractions.length > 0}
              onChange={(e) => setInput(e.target.value)}
              onKeyDown={(e) => {
                if (
                  (e.metaKey || e.ctrlKey) &&
                  e.key === "Enter" &&
                  input.trim() &&
                  !sending &&
                  pendingInteractions.length === 0
                ) {
                  e.preventDefault();
                  void sendPrompt(input);
                }
              }}
              placeholder={
                pendingInteractions.length > 0
                  ? "请先在上方卡片中确认或回答问题..."
                  : "Send next instruction..."
              }
              className="flex-1 resize-none rounded-xl border border-white/[0.08] bg-[#111318] px-3.5 py-2.5 text-sm text-zinc-100 placeholder:text-zinc-500 disabled:opacity-50 focus:border-white/25 focus:outline-none leading-snug"
            />
            <button
              type="button"
              disabled={sending || !input.trim() || pendingInteractions.length > 0}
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
