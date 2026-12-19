import React, { useEffect, useRef, useState } from "react";
import { ArrowDownToLine, ArrowUpToLine, History, X } from "lucide-react";
import type { ContentMessage } from "@hydra/protocol";
import { formatRelativeTime } from "../views/sorting.js";
import { translate, useTranslation, type Locale } from "../i18n/index.js";

export interface TurnJumpItem {
  index: number;
  seq: number;
  preview: string;
  timestamp: number;
  hasCheckpoint: boolean;
}

export function extractTurnJumpItems(
  messages: ContentMessage[],
  locale: Locale = "en"
): TurnJumpItem[] {
  const out: TurnJumpItem[] = [];
  for (const m of messages) {
    if (m.role !== "user") continue;
    const oneLine = m.markdown.replace(/\s+/g, " ").trim();
    const preview = oneLine.length > 72 ? `${oneLine.slice(0, 72).trimEnd()}...` : oneLine;
    out.push({
      index: out.length + 1,
      seq: m.seq,
      preview: preview || translate(locale, "chat.turnJump.emptyPrompt"),
      timestamp: m.timestamp,
      hasCheckpoint: Boolean(m.has_checkpoint),
    });
  }
  return out;
}

interface Props {
  turns: TurnJumpItem[];
  activeTurnSeq: number | null;
  onJumpToTurn: (seq: number) => void;
  onJumpTop: () => void;
  onJumpBottom: () => void;
}

const MAX_COLLAPSED_TICKS = 24;

export function sampleCollapsedTicks(
  turns: TurnJumpItem[],
  activeTurnSeq: number | null
): TurnJumpItem[] {
  if (turns.length <= MAX_COLLAPSED_TICKS) return turns;
  const indices = new Set<number>([0, turns.length - 1]);
  const step = (turns.length - 1) / (MAX_COLLAPSED_TICKS - 1);
  for (let i = 1; i < MAX_COLLAPSED_TICKS - 1; i++) {
    indices.add(Math.round(i * step));
  }
  const activeIdx = turns.findIndex((t) => t.seq === activeTurnSeq);
  if (activeIdx >= 0) {
    indices.add(activeIdx);
  }
  return Array.from(indices)
    .sort((a, b) => a - b)
    .map((idx) => turns[idx]);
}

export function TurnJumpRail({
  turns,
  activeTurnSeq,
  onJumpToTurn,
  onJumpTop,
  onJumpBottom,
}: Props) {
  const { t, locale } = useTranslation();
  const [open, setOpen] = useState(false);
  const rootRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const activeItemRef = useRef<HTMLButtonElement | null>(null);
  const firstItemRef = useRef<HTMLButtonElement | null>(null);
  const wasOpenRef = useRef(false);

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        setOpen(false);
      }
    };
    const onPointerDown = (e: MouseEvent | TouchEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node | null)) {
        setOpen(false);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    document.addEventListener("mousedown", onPointerDown);
    document.addEventListener("touchstart", onPointerDown);
    return () => {
      window.removeEventListener("keydown", onKeyDown);
      document.removeEventListener("mousedown", onPointerDown);
      document.removeEventListener("touchstart", onPointerDown);
    };
  }, [open]);

  useEffect(() => {
    if (open) {
      const target = activeItemRef.current ?? firstItemRef.current;
      if (target) {
        target.scrollIntoView({ block: "nearest" });
        target.focus();
      }
    } else if (wasOpenRef.current) {
      triggerRef.current?.focus();
    }
    wasOpenRef.current = open;
  }, [open]);

  if (turns.length < 2) return null;

  const ticks = sampleCollapsedTicks(turns, activeTurnSeq);

  return (
    <div
      ref={rootRef}
      className="pointer-events-none absolute right-2 top-1/2 -translate-y-1/2 z-20 flex items-center gap-2 max-h-[75%]"
    >
      {open && (
        <div
          role="dialog"
          aria-label={t("chat.turnJump.dialogAria")}
          className="pointer-events-auto w-64 sm:w-72 max-w-[78vw] max-h-[60vh] flex flex-col rounded-xl border border-line bg-surface/95 backdrop-blur-md shadow-2xl overflow-hidden"
        >
          <div className="shrink-0 flex items-center justify-between gap-2 border-b border-line-subtle px-3 py-2">
            <span className="text-[11px] font-semibold tracking-tight text-fg tabular-nums">
              {t("chat.turnJump.turnsCount", { count: turns.length })}
            </span>
            <div className="flex items-center gap-1">
              <button
                type="button"
                onClick={() => {
                  onJumpTop();
                  setOpen(false);
                }}
                title={t("chat.turnJump.top")}
                aria-label={t("chat.turnJump.top")}
                className="h-6 w-6 inline-flex items-center justify-center rounded-md text-fg-muted hover:bg-hover hover:text-fg transition"
              >
                <ArrowUpToLine className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                onClick={() => {
                  onJumpBottom();
                  setOpen(false);
                }}
                title={t("chat.turnJump.latest")}
                aria-label={t("chat.turnJump.latest")}
                className="h-6 w-6 inline-flex items-center justify-center rounded-md text-fg-muted hover:bg-hover hover:text-fg transition"
              >
                <ArrowDownToLine className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                onClick={() => setOpen(false)}
                aria-label={t("chat.turnJump.closeAria")}
                className="h-6 w-6 inline-flex items-center justify-center rounded-md text-fg-muted hover:bg-hover hover:text-fg transition"
              >
                <X className="h-3.5 w-3.5" />
              </button>
            </div>
          </div>

          <div className="flex-1 min-h-0 overflow-y-auto p-1.5 space-y-0.5">
            {turns.map((turn, idx) => {
              const active = turn.seq === activeTurnSeq;
              const rel = formatRelativeTime(turn.timestamp, Date.now(), locale);
              return (
                <button
                  key={turn.seq}
                  ref={(el) => {
                    if (active) activeItemRef.current = el;
                    if (idx === 0) firstItemRef.current = el;
                  }}
                  type="button"
                  onClick={() => {
                    onJumpToTurn(turn.seq);
                    setOpen(false);
                  }}
                  className={`w-full text-left rounded-lg px-2.5 py-2 border transition flex items-start gap-2 ${
                    active
                      ? "border-accent-line bg-accent-subtle text-fg"
                      : "border-transparent hover:bg-hover text-fg-secondary hover:text-fg"
                  }`}
                >
                  <span
                    className={`shrink-0 font-mono text-[10px] pt-0.5 tabular-nums ${
                      active ? "text-accent-text font-semibold" : "text-fg-muted"
                    }`}
                  >
                    #{turn.index}
                  </span>
                  <div className="min-w-0 flex-1 space-y-0.5">
                    <div className="text-[11.5px] leading-snug truncate">{turn.preview}</div>
                    <div className="flex items-center gap-1.5 text-[10px] text-fg-muted tabular-nums">
                      {turn.hasCheckpoint && (
                        <History className="h-2.5 w-2.5 text-warning shrink-0" />
                      )}
                      {rel && <span>{rel}</span>}
                    </div>
                  </div>
                </button>
              );
            })}
          </div>
        </div>
      )}

      <button
        ref={triggerRef}
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-haspopup="dialog"
        aria-label={t("chat.turnJump.triggerAria", { count: turns.length })}
        aria-expanded={open}
        title={t("chat.turnJump.triggerTitle", { count: turns.length })}
        className={`pointer-events-auto group flex flex-col items-end justify-center gap-1.5 rounded-full border px-1.5 py-2.5 backdrop-blur-sm transition ${
          open
            ? "border-accent-line bg-elevated/95 shadow-lg"
            : "border-line bg-surface/80 hover:bg-elevated/95 hover:border-line-strong"
        }`}
      >
        {ticks.map((turn) => {
          const active = turn.seq === activeTurnSeq;
          return (
            <span
              key={turn.seq}
              className={`block h-[2px] rounded-full transition-all ${
                active
                  ? "w-4 bg-accent"
                  : "w-2.5 bg-fg-faint group-hover:bg-fg-muted"
              }`}
            />
          );
        })}
      </button>
    </div>
  );
}
