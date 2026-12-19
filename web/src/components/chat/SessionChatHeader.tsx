import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  ArrowLeft,
  Bell,
  BellOff,
  FileCode2,
  GitBranch,
  GitCompare,
  Loader2,
  MoreHorizontal,
  Pin,
  Square,
  Terminal,
} from "lucide-react";
import type { SessionSummary } from "@hydra/protocol";
import { AgentBadge, StatusIndicator } from "../AgentBadge.js";
import { PinnedStrip } from "../PinnedStrip.js";
import { useTranslation } from "../../i18n/index.js";

export interface MobileMenuTriggerRect {
  top: number;
  bottom: number;
  left: number;
  right: number;
}

export interface MobileMenuViewport {
  width: number;
  height: number;
}

export interface MobileMenuPositionOptions {
  menuWidth?: number;
  menuHeight?: number;
  gap?: number;
  margin?: number;
}

export interface MobileMenuPosition {
  top: number;
  right: number;
}

const DEFAULT_MOBILE_MENU_POS: MobileMenuPosition = { top: 52, right: 10 };

export function computeMobileMenuPosition(
  triggerRect: MobileMenuTriggerRect | null | undefined,
  viewport: MobileMenuViewport | null | undefined,
  opts: MobileMenuPositionOptions = {}
): MobileMenuPosition {
  if (
    !triggerRect ||
    !viewport ||
    !Number.isFinite(viewport.width) ||
    !Number.isFinite(viewport.height) ||
    viewport.width <= 0 ||
    viewport.height <= 0
  ) {
    return { ...DEFAULT_MOBILE_MENU_POS };
  }

  const menuWidth = opts.menuWidth ?? 208;
  const menuHeight = opts.menuHeight ?? 220;
  const gap = opts.gap ?? 6;
  const margin = opts.margin ?? 10;

  let top = triggerRect.bottom + gap;
  if (top + menuHeight > viewport.height - margin) {
    const flippedTop = triggerRect.top - gap - menuHeight;
    if (flippedTop >= margin) {
      top = flippedTop;
    } else {
      const maxTop = Math.max(margin, viewport.height - margin - menuHeight);
      top = Math.min(Math.max(margin, top), maxTop);
    }
  } else {
    top = Math.max(margin, top);
  }

  const maxRight = Math.max(margin, viewport.width - margin - menuWidth);
  const rawRight = viewport.width - triggerRect.right;
  const right = Math.min(Math.max(margin, rawRight), maxRight);

  return {
    top: Math.round(top),
    right: Math.round(right),
  };
}

export interface SessionChatHeaderProps {
  session: SessionSummary;
  effectiveSession: SessionSummary;
  sessionKey: string;
  pinnedSessions: SessionSummary[];
  embeddedInTab: boolean;
  hideAbortButton?: boolean;
  hidePinButton?: boolean;
  externalSourceLabel: string;
  isActiveTurn: boolean;
  isNativeControl: boolean;
  hasLocalTmux: boolean;
  showTmux: boolean;
  watchBusy: boolean;
  forkBusySeq: number | null;
  abortBusy: boolean;
  onBack: () => void;
  onSelectSession: (s: SessionSummary) => void;
  onTogglePin: (s: SessionSummary) => void;
  onToggleWatch: () => void;
  onOpenFilesDesktop: () => void;
  onOpenFilesMobile: () => void;
  onOpenDiffDesktop: () => void;
  onOpenDiffMobile: () => void;
  onForkSession: () => void;
  onToggleTmux: () => void;
  onAbort: () => void;
}

export function SessionChatHeader({
  session,
  effectiveSession,
  sessionKey,
  pinnedSessions,
  embeddedInTab,
  hideAbortButton = false,
  hidePinButton = false,
  externalSourceLabel,
  isActiveTurn,
  isNativeControl,
  hasLocalTmux,
  showTmux,
  watchBusy,
  forkBusySeq,
  abortBusy,
  onBack,
  onSelectSession,
  onTogglePin,
  onToggleWatch,
  onOpenFilesDesktop,
  onOpenFilesMobile,
  onOpenDiffDesktop,
  onOpenDiffMobile,
  onForkSession,
  onToggleTmux,
  onAbort,
}: SessionChatHeaderProps) {
  const { t } = useTranslation();
  const [menuOpen, setMenuOpen] = useState(false);
  const [menuPos, setMenuPos] = useState<MobileMenuPosition>(DEFAULT_MOBILE_MENU_POS);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);

  const updateMenuPosition = useCallback(() => {
    if (typeof window === "undefined") {
      setMenuPos((prev) =>
        prev.top === DEFAULT_MOBILE_MENU_POS.top && prev.right === DEFAULT_MOBILE_MENU_POS.right
          ? prev
          : { ...DEFAULT_MOBILE_MENU_POS }
      );
      return;
    }
    const triggerRect = triggerRef.current?.getBoundingClientRect();
    const measuredWidth = menuRef.current?.offsetWidth;
    const measuredHeight = menuRef.current?.offsetHeight;
    const nextPos = computeMobileMenuPosition(
      triggerRect,
      { width: window.innerWidth, height: window.innerHeight },
      {
        menuWidth: measuredWidth && measuredWidth > 0 ? measuredWidth : undefined,
        menuHeight: measuredHeight && measuredHeight > 0 ? measuredHeight : undefined,
      }
    );
    setMenuPos((prev) =>
      prev.top === nextPos.top && prev.right === nextPos.right ? prev : nextPos
    );
  }, []);

  useEffect(() => {
    setMenuOpen(false);
  }, [sessionKey]);

  useEffect(() => {
    if (!menuOpen) return;
    updateMenuPosition();
    if (typeof window === "undefined") return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        setMenuOpen(false);
        triggerRef.current?.focus();
      }
    };
    window.addEventListener("resize", updateMenuPosition);
    window.addEventListener("scroll", updateMenuPosition, true);
    window.addEventListener("keydown", onKeyDown);
    return () => {
      window.removeEventListener("resize", updateMenuPosition);
      window.removeEventListener("scroll", updateMenuPosition, true);
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [menuOpen, updateMenuPosition]);

  return (
    <>
      {/* Single-row compact Header */}
      <header
        className={`relative z-20 ${
          embeddedInTab ? "h-9" : "h-11 md:h-9"
        } shrink-0 flex items-center justify-between gap-2 border-b border-line-subtle bg-surface-subtle/95 backdrop-blur px-2.5 md:px-3`}
      >
        <div className="flex items-center gap-2 min-w-0">
          {!embeddedInTab && (
            <button
              type="button"
              onClick={onBack}
              aria-label={t("common.back")}
              className="h-8 w-8 shrink-0 inline-flex items-center justify-center rounded-lg text-fg-muted hover:bg-hover hover:text-fg transition"
            >
              <ArrowLeft className="h-4 w-4" />
            </button>
          )}
          {embeddedInTab ? (
            <div className="flex items-center gap-2 min-w-0 overflow-hidden text-[11px]">
              <AgentBadge agent={session.agent_type} compact />
              {externalSourceLabel && (
                <span className="rounded border border-info-line bg-info-subtle px-1.5 py-0.5 text-[10px] font-medium text-info shrink-0">
                  {externalSourceLabel}
                </span>
              )}
              <span className="truncate text-fg-muted font-medium">{session.project_name}</span>
              <StatusIndicator session={effectiveSession} />
            </div>
          ) : (
            <div className="min-w-0">
              <div className="flex items-center gap-2 min-w-0">
                <span className="text-[13px] font-semibold tracking-tight text-fg truncate">
                  {session.title || session.session_id}
                </span>
                {externalSourceLabel && (
                  <span className="rounded border border-info-line bg-info-subtle px-1.5 py-0.5 text-[10px] font-medium text-info shrink-0">
                    {externalSourceLabel}
                  </span>
                )}
                <StatusIndicator session={effectiveSession} />
              </div>
              <div className="flex items-center gap-1.5 text-[11px] text-fg-muted min-w-0">
                <AgentBadge agent={session.agent_type} compact />
                <span className="truncate">{session.project_name}</span>
              </div>
            </div>
          )}
        </div>

        {/* Actions: Desktop inline, Mobile compact (Pin + Stop + overflow menu) */}
        <div className="flex items-center gap-1 shrink-0 relative">
          {!hidePinButton && (
            <button
              type="button"
              onClick={() => onTogglePin(session)}
              title={session.pinned ? t("workspace.unpin") : t("workspace.pin")}
              aria-label={session.pinned ? t("workspace.unpin") : t("workspace.pin")}
              className={`h-7 w-7 inline-flex items-center justify-center rounded-lg transition ${
                session.pinned
                  ? "bg-active text-fg"
                  : "text-fg-muted hover:bg-hover hover:text-fg"
              }`}
            >
              <Pin className={`h-3.5 w-3.5 ${session.pinned ? "fill-current" : ""}`} />
            </button>
          )}

          {/* Desktop inline secondary buttons */}
          <div className="hidden md:flex items-center gap-1">
            <button
              type="button"
              disabled={watchBusy}
              onClick={onToggleWatch}
              title={session.watched ? t("chat.header.watchingTitle") : t("chat.header.watchTitle")}
              aria-label={
                session.watched ? t("chat.header.stopWatchingAria") : t("chat.header.watchTitle")
              }
              className={`h-7 inline-flex items-center gap-1 rounded-lg border text-[11px] transition ${
                embeddedInTab ? "w-7 justify-center px-0" : "px-2"
              } ${
                session.watched
                  ? "border-accent-line bg-accent-subtle text-accent-text"
                  : "border-line-subtle text-fg-muted hover:bg-hover hover:text-fg"
              }`}
            >
              {session.watched ? (
                <Bell className="h-3.5 w-3.5" />
              ) : (
                <BellOff className="h-3.5 w-3.5" />
              )}
              {!embeddedInTab && (
                <span>{session.watched ? t("chat.header.watching") : t("chat.header.watch")}</span>
              )}
            </button>
            <button
              type="button"
              onClick={onOpenFilesDesktop}
              title={t("chat.header.toggleFilesTitle")}
              aria-label={t("chat.header.files")}
              className={`h-7 inline-flex items-center gap-1 rounded-lg border border-line-subtle text-[11px] text-fg-secondary hover:bg-hover hover:text-fg transition ${
                embeddedInTab ? "w-7 justify-center px-0" : "px-2"
              }`}
            >
              <FileCode2 className="h-3.5 w-3.5" />
              {!embeddedInTab && <span>{t("chat.header.files")}</span>}
            </button>
            {session.is_git_repo && (
              <button
                type="button"
                onClick={onOpenDiffDesktop}
                title={t("chat.header.openDiffTitle")}
                aria-label={t("chat.header.diff")}
                className={`h-7 inline-flex items-center gap-1 rounded-lg border border-line-subtle text-[11px] text-fg-secondary hover:bg-hover hover:text-fg transition ${
                  embeddedInTab ? "w-7 justify-center px-0" : "px-2"
                }`}
              >
                <GitCompare className="h-3.5 w-3.5" />
                {!embeddedInTab && <span>{t("chat.header.diff")}</span>}
              </button>
            )}
            <button
              type="button"
              disabled={isActiveTurn || forkBusySeq !== null || !isNativeControl}
              onClick={onForkSession}
              title={
                !isNativeControl
                  ? t("chat.header.forkRequiresNative")
                  : isActiveTurn
                    ? t("chat.header.forkWaitTurn")
                    : t("chat.header.forkTitle")
              }
              aria-label={t("chat.header.forkSessionAria")}
              className={`h-7 inline-flex items-center gap-1 rounded-lg border border-line-subtle text-[11px] text-fg-secondary hover:bg-hover hover:text-fg disabled:opacity-40 transition ${
                embeddedInTab ? "w-7 justify-center px-0" : "px-2"
              }`}
            >
              {forkBusySeq === -1 ? (
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
              ) : (
                <GitBranch className="h-3.5 w-3.5" />
              )}
              {!embeddedInTab && <span>{t("chat.header.fork")}</span>}
            </button>
            {hasLocalTmux && (
              <button
                type="button"
                onClick={onToggleTmux}
                title={t("chat.header.localTmuxTitle", { pane: session.pane_id ?? "" })}
                aria-label={`tmux ${session.pane_id}`}
                className={`h-7 inline-flex items-center gap-1 rounded-lg border px-2 text-[11px] font-mono transition ${
                  showTmux
                    ? "border-warning-line bg-warning-subtle text-warning"
                    : "border-line-subtle text-fg-secondary hover:bg-hover hover:text-fg"
                }`}
              >
                <Terminal className="h-3.5 w-3.5 shrink-0" />
                <span>tmux {session.pane_id}</span>
              </button>
            )}
          </div>

          {isActiveTurn && !hideAbortButton && (
            <button
              type="button"
              data-testid="session-stop-button"
              disabled={abortBusy}
              onClick={onAbort}
              className="h-8 min-w-[64px] inline-flex items-center justify-center gap-1 rounded-lg border border-danger-line bg-danger-subtle hover:bg-surface disabled:opacity-50 px-2.5 text-[11px] font-semibold text-danger transition"
            >
              <Square className="h-3 w-3 shrink-0 fill-current" />
              <span>{abortBusy ? "..." : t("chat.header.stop")}</span>
            </button>
          )}

          {/* Mobile-only overflow menu (Watch, Files, Diff, local tmux) */}
          <button
            ref={triggerRef}
            type="button"
            data-testid="session-tools-menu-btn"
            onClick={() => {
              const next = !menuOpen;
              if (next) {
                updateMenuPosition();
              }
              setMenuOpen(next);
            }}
            aria-label={t("chat.header.sessionToolsAria")}
            aria-expanded={menuOpen}
            className="md:hidden h-8 w-8 inline-flex items-center justify-center rounded-lg text-fg-muted hover:bg-hover hover:text-fg transition"
          >
            <MoreHorizontal className="h-4 w-4" />
          </button>
        </div>
      </header>

      {/* Mobile overflow menu */}
      {menuOpen && (
        <div className="md:hidden">
          <div
            className="fixed inset-0 z-40 bg-overlay/50"
            onClick={() => setMenuOpen(false)}
            aria-hidden="true"
          />
          <div
            ref={menuRef}
            role="menu"
            data-testid="session-tools-menu"
            aria-label={t("chat.header.sessionToolsMenuAria")}
            style={{ top: `${menuPos.top}px`, right: `${menuPos.right}px` }}
            className="fixed z-50 w-52 rounded-xl border border-line bg-surface p-1.5 shadow-2xl space-y-0.5 text-xs"
          >
            <button
              type="button"
              role="menuitem"
              disabled={watchBusy}
              onClick={() => {
                setMenuOpen(false);
                onToggleWatch();
              }}
              className="w-full min-h-10 flex items-center justify-between rounded-lg px-2.5 py-2 text-fg hover:bg-hover transition"
            >
              <span className="flex items-center gap-2">
                <Bell className="h-3.5 w-3.5 text-fg-muted" />
                <span>{t("chat.header.watchAlerts")}</span>
              </span>
              <span className={session.watched ? "text-success" : "text-fg-muted"}>
                {session.watched ? t("chat.header.on") : t("chat.header.off")}
              </span>
            </button>
            <button
              type="button"
              role="menuitem"
              onClick={() => {
                setMenuOpen(false);
                onOpenFilesMobile();
              }}
              className="w-full min-h-10 flex items-center gap-2 rounded-lg px-2.5 py-2 text-fg hover:bg-hover transition"
            >
              <FileCode2 className="h-3.5 w-3.5 text-fg-muted" />
              <span>{t("chat.header.browseFiles")}</span>
            </button>
            {session.is_git_repo && (
              <button
                type="button"
                role="menuitem"
                onClick={() => {
                  setMenuOpen(false);
                  onOpenDiffMobile();
                }}
                className="w-full min-h-10 flex items-center gap-2 rounded-lg px-2.5 py-2 text-fg hover:bg-hover transition"
              >
                <GitCompare className="h-3.5 w-3.5 text-fg-muted" />
                <span>{t("chat.header.gitDiff")}</span>
              </button>
            )}
            <button
              type="button"
              role="menuitem"
              disabled={isActiveTurn || forkBusySeq !== null || !isNativeControl}
              onClick={() => {
                setMenuOpen(false);
                onForkSession();
              }}
              className="w-full min-h-10 flex items-center gap-2 rounded-lg px-2.5 py-2 text-fg hover:bg-hover disabled:opacity-40 transition"
            >
              <GitBranch className="h-3.5 w-3.5 text-fg-muted" />
              <span>{t("chat.header.forkSession")}</span>
            </button>
            {hasLocalTmux && (
              <button
                type="button"
                role="menuitem"
                onClick={() => {
                  setMenuOpen(false);
                  onToggleTmux();
                }}
                className="w-full min-h-10 flex items-center justify-between rounded-lg px-2.5 py-2 text-fg hover:bg-hover transition"
              >
                <span className="flex items-center gap-2">
                  <Terminal className="h-3.5 w-3.5 text-fg-muted" />
                  <span>tmux {session.pane_id}</span>
                </span>
                <span className="text-fg-muted">
                  {showTmux ? t("chat.header.hide") : t("chat.header.show")}
                </span>
              </button>
            )}
          </div>
        </div>
      )}

      {/* Mobile quick-switcher across pinned sessions */}
      {pinnedSessions.length >= 2 && (
        <div className="md:hidden shrink-0 border-b border-line-subtle bg-surface-subtle px-2.5 py-1.5">
          <PinnedStrip
            pinnedSessions={pinnedSessions}
            activeSessionKey={sessionKey}
            onSelectSession={onSelectSession}
          />
        </div>
      )}
    </>
  );
}
