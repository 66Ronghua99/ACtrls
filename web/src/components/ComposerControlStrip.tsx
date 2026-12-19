import React, { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { Check, ChevronDown, Cpu, Gauge, Lock, Shield, ShieldAlert, Sparkles, Terminal, X } from "lucide-react";
import type { SessionConfigState } from "@hydra/protocol";
import { translate, useTranslation, type Locale, type MessageKey } from "../i18n/index.js";

export interface ConfigUpdatePatch {
  permission_mode?: "default" | "full-access";
  model?: string;
  effort?: string;
  agent_mode?: string;
}

interface Props {
  controlMode: "native" | "managed" | "local_tmux" | "local_readonly";
  paneId?: string;
  config: SessionConfigState | null;
  busy?: boolean;
  takeoverBusy?: boolean;
  onUpdateConfig: (patch: ConfigUpdatePatch) => void;
  onTakeoverNative?: () => void;
}

type PickerKind = "model" | "effort" | "mode" | null;

const EFFORT_LABEL_KEYS: Record<string, MessageKey> = {
  none: "chat.controls.effort.none",
  minimal: "chat.controls.effort.minimal",
  low: "chat.controls.effort.low",
  medium: "chat.controls.effort.medium",
  high: "chat.controls.effort.high",
  xhigh: "chat.controls.effort.xhigh",
  max: "chat.controls.effort.max",
  ultra: "chat.controls.effort.ultra",
  auto: "chat.controls.effort.auto",
};

function formatEffortLabel(effort: string, locale: Locale = "en"): string {
  const key = effort.toLowerCase();
  if (Object.hasOwn(EFFORT_LABEL_KEYS, key)) {
    return translate(locale, EFFORT_LABEL_KEYS[key]);
  }
  return effort;
}

export function ComposerControlStrip({
  controlMode,
  paneId,
  config,
  busy = false,
  takeoverBusy = false,
  onUpdateConfig,
  onTakeoverNative,
}: Props) {
  const { t, locale } = useTranslation();
  const [openPicker, setOpenPicker] = useState<PickerKind>(null);

  useEffect(() => {
    if (!openPicker) return;
    const onKey = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") setOpenPicker(null);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [openPicker]);

  if (controlMode === "local_tmux") {
    return (
      <div className="flex items-center justify-between gap-2 text-[11px]">
        <span className="inline-flex items-center gap-1.5 text-fg-muted truncate">
          <Terminal className="h-3.5 w-3.5 text-warning shrink-0" />
          <span className="truncate">
            {paneId
              ? t("chat.controls.localTmuxBanner", { pane: paneId })
              : t("chat.controls.localTmuxBannerNoPane")}
          </span>
        </span>
        {onTakeoverNative && (
          <button
            type="button"
            disabled={takeoverBusy || busy}
            onClick={onTakeoverNative}
            className="shrink-0 inline-flex items-center gap-1 rounded-full border border-accent-line bg-accent-subtle hover:bg-surface disabled:opacity-50 px-2.5 py-1 text-[11px] font-medium text-accent-text transition"
          >
            <Sparkles className="h-3 w-3" />
            <span>
              {takeoverBusy ? t("chat.controls.takingOver") : t("chat.controls.takeoverNative")}
            </span>
          </button>
        )}
      </div>
    );
  }

  const permMode = config?.permission_mode === "full-access" ? "full-access" : "default";
  const allowFull = config?.allow_full_access ?? false;
  const models = config?.available_models ?? [];
  const efforts = config?.available_efforts ?? [];
  const modes = config?.available_agent_modes ?? [];

  const activeModelObj = models.find((m) => m.id === config?.current_model);
  const modelLabel = activeModelObj?.name || config?.current_model || t("chat.controls.defaultModel");
  const effortLabel = config?.current_effort ? formatEffortLabel(config.current_effort, locale) : "";
  const activeModeObj = modes.find((m) => m.id === config?.current_agent_mode);

  const togglePermission = () => {
    if (busy) return;
    if (permMode === "default") {
      if (!allowFull) return;
      onUpdateConfig({ permission_mode: "full-access" });
    } else {
      onUpdateConfig({ permission_mode: "default" });
    }
  };

  return (
    <div className="relative">
      <div
        role="toolbar"
        aria-label={t("chat.controls.toolbarAria")}
        className="flex items-center gap-1.5 overflow-x-auto no-scrollbar py-0.5"
      >
        {/* One-tap Permission Toggle (always visible on Desktop & Mobile) */}
        <button
          type="button"
          disabled={busy || (!allowFull && permMode === "default")}
          onClick={togglePermission}
          aria-pressed={permMode === "full-access"}
          title={
            !allowFull && permMode === "default"
              ? t("chat.controls.permDisabledByPolicy")
              : permMode === "full-access"
                ? t("chat.controls.permFullAccessTitle")
                : t("chat.controls.permDefaultTitle")
          }
          className={`shrink-0 inline-flex items-center gap-1 rounded-full border px-2.5 py-1 text-[11.5px] font-medium transition ${
            permMode === "full-access"
              ? "border-warning-line bg-warning-subtle text-warning hover:bg-surface"
              : "border-line bg-surface text-fg-secondary hover:bg-hover hover:text-fg"
          } disabled:opacity-45`}
        >
          {permMode === "full-access" ? (
            <ShieldAlert className="h-3.5 w-3.5 text-warning" />
          ) : !allowFull ? (
            <Lock className="h-3 w-3 text-fg-faint" />
          ) : (
            <Shield className="h-3.5 w-3.5 text-fg-muted" />
          )}
          <span>
            {permMode === "full-access"
              ? t("chat.controls.fullAccess")
              : t("chat.controls.default")}
          </span>
        </button>

        {/* Model Selector Pill */}
        {(models.length > 0 || config?.current_model) && (
          <button
            type="button"
            disabled={busy || models.length === 0}
            onClick={() => setOpenPicker((p) => (p === "model" ? null : "model"))}
            aria-label={t("chat.controls.selectModelAria")}
            aria-expanded={openPicker === "model"}
            className="shrink-0 inline-flex items-center gap-1 rounded-full border border-line bg-surface hover:bg-hover disabled:opacity-60 px-2.5 py-1 text-[11.5px] text-fg-secondary hover:text-fg max-w-[190px] transition"
          >
            <Cpu className="h-3 w-3 text-fg-muted shrink-0" />
            <span className="truncate">{modelLabel}</span>
            {models.length > 0 && <ChevronDown className="h-3 w-3 text-fg-faint shrink-0" />}
          </button>
        )}

        {/* Reasoning Effort Pill */}
        {efforts.length > 0 && (
          <button
            type="button"
            disabled={busy}
            onClick={() => setOpenPicker((p) => (p === "effort" ? null : "effort"))}
            aria-label={t("chat.controls.selectEffortAria")}
            aria-expanded={openPicker === "effort"}
            className="shrink-0 inline-flex items-center gap-1 rounded-full border border-line bg-surface hover:bg-hover disabled:opacity-60 px-2.5 py-1 text-[11.5px] text-fg-secondary hover:text-fg transition"
          >
            <Gauge className="h-3 w-3 text-fg-muted shrink-0" />
            <span>{effortLabel || t("chat.controls.effort")}</span>
            <ChevronDown className="h-3 w-3 text-fg-faint shrink-0" />
          </button>
        )}

        {/* Agent Workflow Mode Pill (e.g. Default / Plan) */}
        {modes.length > 1 && (
          <button
            type="button"
            disabled={busy}
            onClick={() => setOpenPicker((p) => (p === "mode" ? null : "mode"))}
            aria-label={t("chat.controls.selectModeAria")}
            aria-expanded={openPicker === "mode"}
            className="shrink-0 inline-flex items-center gap-1 rounded-full border border-line bg-surface hover:bg-hover disabled:opacity-60 px-2.5 py-1 text-[11.5px] text-fg-secondary hover:text-fg transition"
          >
            <span>{activeModeObj?.name || config?.current_agent_mode || t("chat.controls.mode")}</span>
            <ChevronDown className="h-3 w-3 text-fg-faint shrink-0" />
          </button>
        )}
      </div>

      {/* Picker Popover (Desktop) / Viewport-Anchored Bottom Sheet via Portal (avoids backdrop-blur containing block trap on mobile) */}
      {openPicker && (() => {
        const sheet = (
          <div>
            <div
              className="fixed inset-0 z-40 bg-overlay md:bg-overlay/40"
              onClick={() => setOpenPicker(null)}
              aria-hidden="true"
            />
            <div
              role="listbox"
              aria-label={
                openPicker === "model"
                  ? t("chat.controls.availableModelsAria")
                  : openPicker === "effort"
                    ? t("chat.controls.effortOptionsAria")
                    : t("chat.controls.modeOptionsAria")
              }
              className="fixed inset-x-0 bottom-0 md:left-1/2 md:right-auto md:bottom-16 md:-translate-x-1/2 z-50 w-full md:w-80 max-h-[60dvh] md:max-h-80 overflow-y-auto rounded-t-2xl md:rounded-xl border border-line bg-surface p-2 shadow-2xl space-y-1 safe-pb"
            >
              <div className="flex items-center justify-between px-2 py-1 border-b border-line-subtle mb-1">
                <span className="text-[11px] font-semibold text-fg-secondary">
                  {openPicker === "model"
                    ? t("chat.controls.pickerModelTitle")
                    : openPicker === "effort"
                      ? t("chat.controls.pickerEffortTitle")
                      : t("chat.controls.pickerModeTitle")}
                </span>
                <button
                  type="button"
                  onClick={() => setOpenPicker(null)}
                  aria-label={t("chat.controls.closeSelectorAria")}
                  className="rounded p-0.5 text-fg-muted hover:text-fg transition"
                >
                  <X className="h-3.5 w-3.5" />
                </button>
              </div>

              {openPicker === "model" &&
                models.map((m) => {
                  const selected = m.id === config?.current_model;
                  return (
                    <button
                      key={m.id}
                      type="button"
                      role="option"
                      aria-selected={selected}
                      onClick={() => {
                        setOpenPicker(null);
                        onUpdateConfig({ model: m.id });
                      }}
                      className={`w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-2 text-left text-xs transition ${
                        selected
                          ? "bg-active text-fg"
                          : "text-fg-secondary hover:bg-hover hover:text-fg"
                      }`}
                    >
                      <div className="min-w-0">
                        <div className="font-medium truncate">{m.name}</div>
                        {m.name !== m.id && (
                          <div className="text-[10.5px] font-mono text-fg-muted truncate">{m.id}</div>
                        )}
                      </div>
                      {selected && <Check className="h-3.5 w-3.5 text-success shrink-0" />}
                    </button>
                  );
                })}

              {openPicker === "effort" &&
                efforts.map((eff) => {
                  const selected = eff === config?.current_effort;
                  return (
                    <button
                      key={eff}
                      type="button"
                      role="option"
                      aria-selected={selected}
                      onClick={() => {
                        setOpenPicker(null);
                        onUpdateConfig({ effort: eff });
                      }}
                      className={`w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-2 text-left text-xs transition ${
                        selected
                          ? "bg-active text-fg"
                          : "text-fg-secondary hover:bg-hover hover:text-fg"
                      }`}
                    >
                      <span className="font-medium">{formatEffortLabel(eff, locale)}</span>
                      {selected && <Check className="h-3.5 w-3.5 text-success shrink-0" />}
                    </button>
                  );
                })}

              {openPicker === "mode" &&
                modes.map((md) => {
                  const selected = md.id === config?.current_agent_mode;
                  return (
                    <button
                      key={md.id}
                      type="button"
                      role="option"
                      aria-selected={selected}
                      onClick={() => {
                        setOpenPicker(null);
                        onUpdateConfig({ agent_mode: md.id });
                      }}
                      className={`w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-2 text-left text-xs transition ${
                        selected
                          ? "bg-active text-fg"
                          : "text-fg-secondary hover:bg-hover hover:text-fg"
                      }`}
                    >
                      <div className="min-w-0">
                        <div className="font-medium truncate">{md.name}</div>
                        {md.description && (
                          <div className="text-[10.5px] text-fg-muted line-clamp-2">
                            {md.description}
                          </div>
                        )}
                      </div>
                      {selected && <Check className="h-3.5 w-3.5 text-success shrink-0" />}
                    </button>
                  );
                })}
            </div>
          </div>
        );
        return typeof document !== "undefined" ? createPortal(sheet, document.body) : sheet;
      })()}
    </div>
  );
}
