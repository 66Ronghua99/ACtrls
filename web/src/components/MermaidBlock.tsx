import React, { useCallback, useEffect, useRef, useState } from "react";
import { Check, Copy, Maximize2, Minus, Plus, RotateCcw, X } from "lucide-react";
import type { Mermaid, MermaidConfig } from "mermaid";
import { useTheme, type ThemeAppearance } from "../theme/index.js";
import { useTranslation } from "../i18n/index.js";

const MERMAID_LANGUAGE_RE = /^language-mermaid(?:\s|$)/;
const MIN_ZOOM = 0.25;
const MAX_ZOOM = 3;

let nextRenderId = 0;
let mermaidPromise: Promise<Mermaid> | null = null;
let initializedAppearance: ThemeAppearance | null = null;

export type MermaidViewMode = "diagram" | "source";

export interface MermaidRenderState {
  svg: string;
  renderFailed: boolean;
}

export function isMermaidLanguage(className: string | undefined): boolean {
  return Boolean(className && MERMAID_LANGUAGE_RE.test(className.trimStart()));
}

export function buildMermaidConfig(appearance: ThemeAppearance): MermaidConfig {
  return {
    startOnLoad: false,
    securityLevel: "strict",
    suppressErrorRendering: true,
    htmlLabels: false,
    logLevel: "fatal",
    theme: appearance === "dark" ? "dark" : "default",
    flowchart: { useMaxWidth: false },
    sequence: { useMaxWidth: false },
    class: { useMaxWidth: false },
    state: { useMaxWidth: false },
    er: { useMaxWidth: false },
    gantt: { useMaxWidth: false },
    journey: { useMaxWidth: false },
    timeline: { useMaxWidth: false },
    gitGraph: { useMaxWidth: false },
    mindmap: { useMaxWidth: false },
    quadrantChart: { useMaxWidth: false },
    xyChart: { useMaxWidth: false },
  };
}

export function resolveVisibleMermaidView(
  mode: MermaidViewMode,
  hasSvg: boolean
): MermaidViewMode {
  return mode === "diagram" && hasSvg ? "diagram" : "source";
}

export function shouldShowParseError(
  source: string,
  isStreaming: boolean,
  renderFailed: boolean
): boolean {
  return renderFailed && !isStreaming && source.trim().length > 0;
}

export function applyMermaidRenderResult(
  prev: MermaidRenderState,
  result: { ok: true; svg: string } | { ok: false },
  isStreaming: boolean
): MermaidRenderState {
  if (result.ok) {
    return { svg: result.svg, renderFailed: false };
  }
  return isStreaming ? { svg: prev.svg, renderFailed: true } : { svg: "", renderFailed: true };
}

export function clampMermaidZoom(zoom: number): number {
  return Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, Math.round(zoom * 100) / 100));
}

function loadMermaid(): Promise<Mermaid> {
  mermaidPromise ??= import("mermaid").then((mod) => mod.default);
  return mermaidPromise;
}

export async function renderMermaidToSvg(
  source: string,
  appearance: ThemeAppearance
): Promise<string> {
  const mermaid = await loadMermaid();
  if (initializedAppearance !== appearance) {
    mermaid.initialize(buildMermaidConfig(appearance));
    initializedAppearance = appearance;
  }
  const id = `hydra-mermaid-${++nextRenderId}`;
  const { svg } = await mermaid.render(id, source);
  return svg;
}

interface Props {
  text: string;
  isStreaming?: boolean;
}

export function MermaidBlock({ text, isStreaming = false }: Props) {
  const { appearance } = useTheme();
  const { t } = useTranslation();
  const [requestedView, setRequestedView] = useState<MermaidViewMode>("diagram");
  const [renderState, setRenderState] = useState<MermaidRenderState>({
    svg: "",
    renderFailed: false,
  });
  const [copied, setCopied] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const [zoom, setZoom] = useState(1);
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    if (!text.trim()) {
      setRenderState({ svg: "", renderFailed: false });
      return;
    }
    let cancelled = false;
    const timer = setTimeout(
      () => {
        renderMermaidToSvg(text, appearance)
          .then((svg) => {
            if (!cancelled) {
              setRenderState((prev) =>
                applyMermaidRenderResult(prev, { ok: true, svg }, isStreaming)
              );
            }
          })
          .catch(() => {
            if (!cancelled) {
              setRenderState((prev) =>
                applyMermaidRenderResult(prev, { ok: false }, isStreaming)
              );
            }
          });
      },
      isStreaming ? 300 : 0
    );
    return () => {
      cancelled = true;
      clearTimeout(timer);
    };
  }, [text, appearance, isStreaming]);

  useEffect(() => {
    if (!expanded) return;
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        setExpanded(false);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [expanded]);

  useEffect(
    () => () => {
      if (copyTimerRef.current) clearTimeout(copyTimerRef.current);
    },
    []
  );

  const copy = useCallback(async () => {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(true);
      if (copyTimerRef.current) clearTimeout(copyTimerRef.current);
      copyTimerRef.current = setTimeout(() => setCopied(false), 1500);
    } catch {
      // ignore clipboard denial in insecure contexts
    }
  }, [text]);

  const { svg, renderFailed } = renderState;
  const visibleView = resolveVisibleMermaidView(requestedView, Boolean(svg));
  const showParseError = shouldShowParseError(text, isStreaming, renderFailed);

  return (
    <div className="my-2.5 rounded-lg border border-line bg-code overflow-hidden">
      <div className="flex items-center justify-between gap-2 px-3 py-1.5 bg-code-header border-b border-line-subtle text-[11px] text-fg-muted">
        <div className="flex items-center gap-2 min-w-0">
          <span className="font-mono">mermaid</span>
          {showParseError && (
            <span className="text-warning truncate" data-testid="mermaid-parse-error">
              {t("mermaid.unavailable")}
            </span>
          )}
        </div>
        <div className="flex items-center gap-2.5 shrink-0">
          <div className="flex items-center rounded border border-line-subtle overflow-hidden">
            <button
              type="button"
              aria-pressed={requestedView === "diagram"}
              onClick={() => setRequestedView("diagram")}
              className={`px-1.5 py-0.5 transition ${
                requestedView === "diagram"
                  ? "bg-accent-subtle text-accent-text"
                  : "hover:text-fg"
              }`}
            >
              {t("mermaid.diagram")}
            </button>
            <button
              type="button"
              aria-pressed={requestedView === "source"}
              onClick={() => setRequestedView("source")}
              className={`px-1.5 py-0.5 transition ${
                requestedView === "source"
                  ? "bg-accent-subtle text-accent-text"
                  : "hover:text-fg"
              }`}
            >
              {t("mermaid.source")}
            </button>
          </div>
          <button type="button" onClick={() => void copy()} className="hover:text-fg transition">
            {copied ? t("mermaid.copied") : t("common.copy")}
          </button>
          <button
            type="button"
            disabled={!svg}
            onClick={() => {
              setZoom(1);
              setExpanded(true);
            }}
            className="inline-flex items-center gap-1 hover:text-fg disabled:opacity-40 disabled:cursor-not-allowed transition"
          >
            <Maximize2 className="h-3 w-3" />
            {t("mermaid.expand")}
          </button>
        </div>
      </div>
      {visibleView === "diagram" && svg ? (
        <div
          className="overflow-x-auto overscroll-x-contain p-3"
          data-testid="mermaid-diagram"
          dangerouslySetInnerHTML={{ __html: svg }}
        />
      ) : (
        <pre className="p-3 overflow-x-auto overscroll-x-contain text-xs leading-relaxed text-code-fg font-mono">
          <code>{text}</code>
        </pre>
      )}
      {expanded && svg && (
        <div
          className="fixed inset-0 z-50 flex flex-col bg-overlay"
          role="dialog"
          aria-modal="true"
          aria-label={t("mermaid.modalAria")}
        >
          <header className="h-12 flex items-center justify-between gap-2 border-b border-line-subtle px-4 bg-surface-subtle">
            <span className="text-xs font-mono text-fg truncate">{t("mermaid.modalHeading")}</span>
            <div className="flex items-center gap-2 shrink-0">
              <button
                type="button"
                aria-label={t("mermaid.zoomOutAria")}
                onClick={() => setZoom((z) => clampMermaidZoom(z - 0.25))}
                className="rounded border border-line bg-surface p-1 text-fg-secondary hover:bg-hover hover:text-fg transition"
              >
                <Minus className="h-3.5 w-3.5" />
              </button>
              <span className="w-12 text-center text-xs tabular-nums text-fg-secondary">
                {Math.round(zoom * 100)}%
              </span>
              <button
                type="button"
                aria-label={t("mermaid.zoomInAria")}
                onClick={() => setZoom((z) => clampMermaidZoom(z + 0.25))}
                className="rounded border border-line bg-surface p-1 text-fg-secondary hover:bg-hover hover:text-fg transition"
              >
                <Plus className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                onClick={() => setZoom(1)}
                className="inline-flex items-center gap-1 rounded border border-line bg-surface px-2 py-1 text-xs text-fg-secondary hover:bg-hover hover:text-fg transition"
              >
                <RotateCcw className="h-3 w-3" />
                {t("mermaid.reset")}
              </button>
              <button
                type="button"
                onClick={() => setExpanded(false)}
                className="inline-flex items-center gap-1 rounded border border-line bg-elevated px-2.5 py-1 text-xs text-fg hover:bg-active transition"
              >
                <X className="h-3.5 w-3.5" />
                {t("common.close")}
              </button>
            </div>
          </header>
          <div className="flex-1 overflow-auto p-6 bg-canvas">
            <div
              style={{ transform: `scale(${zoom})`, transformOrigin: "top left", width: "max-content" }}
              dangerouslySetInnerHTML={{ __html: svg }}
            />
          </div>
        </div>
      )}
    </div>
  );
}
