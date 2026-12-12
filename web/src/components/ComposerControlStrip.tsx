import React, { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { Check, ChevronDown, Cpu, Gauge, Lock, Shield, ShieldAlert, Sparkles, Terminal, X } from "lucide-react";
import type { SessionConfigState } from "@actrls/protocol";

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

function formatEffortLabel(effort: string): string {
  const map: Record<string, string> = {
    none: "Off",
    minimal: "Min",
    low: "Low",
    medium: "Med",
    high: "High",
    xhigh: "XHigh",
    max: "Max",
    ultra: "Ultra",
    auto: "Auto",
  };
  return map[effort.toLowerCase()] ?? effort;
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
        <span className="inline-flex items-center gap-1.5 text-zinc-400 truncate">
          <Terminal className="h-3.5 w-3.5 text-amber-300/80 shrink-0" />
          <span className="truncate">
            本地 tmux {paneId ?? ""} 控制中（模型与权限由原终端管理）
          </span>
        </span>
        {onTakeoverNative && (
          <button
            type="button"
            disabled={takeoverBusy || busy}
            onClick={onTakeoverNative}
            className="shrink-0 inline-flex items-center gap-1 rounded-full border border-sky-500/35 bg-sky-950/40 hover:bg-sky-900/50 disabled:opacity-50 px-2.5 py-1 text-[11px] font-medium text-sky-200 transition"
          >
            <Sparkles className="h-3 w-3" />
            <span>{takeoverBusy ? "接管中..." : "切为原生接管"}</span>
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
  const modelLabel = activeModelObj?.name || config?.current_model || "Default Model";
  const effortLabel = config?.current_effort ? formatEffortLabel(config.current_effort) : "";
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
        aria-label="Session runtime controls"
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
              ? "本机策略已禁用 Full Access（allow_full_access: false）"
              : permMode === "full-access"
                ? "当前为 Full Access（自动放行工具权限）；点击切回 Default 确认模式"
                : "当前为 Default 确认模式；点击一键切换为 Full Access"
          }
          className={`shrink-0 inline-flex items-center gap-1 rounded-full border px-2.5 py-1 text-[11.5px] font-medium transition ${
            permMode === "full-access"
              ? "border-amber-500/45 bg-amber-500/15 text-amber-200 hover:bg-amber-500/25"
              : "border-white/[0.1] bg-[#111318] text-zinc-200 hover:bg-white/[0.06]"
          } disabled:opacity-45`}
        >
          {permMode === "full-access" ? (
            <ShieldAlert className="h-3.5 w-3.5 text-amber-300" />
          ) : !allowFull ? (
            <Lock className="h-3 w-3 text-zinc-500" />
          ) : (
            <Shield className="h-3.5 w-3.5 text-zinc-400" />
          )}
          <span>{permMode === "full-access" ? "Full Access" : "Default"}</span>
        </button>

        {/* Model Selector Pill */}
        {(models.length > 0 || config?.current_model) && (
          <button
            type="button"
            disabled={busy || models.length === 0}
            onClick={() => setOpenPicker((p) => (p === "model" ? null : "model"))}
            aria-label="Select model"
            aria-expanded={openPicker === "model"}
            className="shrink-0 inline-flex items-center gap-1 rounded-full border border-white/[0.1] bg-[#111318] hover:bg-white/[0.06] disabled:opacity-60 px-2.5 py-1 text-[11.5px] text-zinc-200 max-w-[190px] transition"
          >
            <Cpu className="h-3 w-3 text-zinc-400 shrink-0" />
            <span className="truncate">{modelLabel}</span>
            {models.length > 0 && <ChevronDown className="h-3 w-3 text-zinc-500 shrink-0" />}
          </button>
        )}

        {/* Reasoning Effort Pill */}
        {efforts.length > 0 && (
          <button
            type="button"
            disabled={busy}
            onClick={() => setOpenPicker((p) => (p === "effort" ? null : "effort"))}
            aria-label="Select reasoning effort"
            aria-expanded={openPicker === "effort"}
            className="shrink-0 inline-flex items-center gap-1 rounded-full border border-white/[0.1] bg-[#111318] hover:bg-white/[0.06] disabled:opacity-60 px-2.5 py-1 text-[11.5px] text-zinc-200 transition"
          >
            <Gauge className="h-3 w-3 text-zinc-400 shrink-0" />
            <span>{effortLabel || "Effort"}</span>
            <ChevronDown className="h-3 w-3 text-zinc-500 shrink-0" />
          </button>
        )}

        {/* Agent Workflow Mode Pill (e.g. Default / Plan) */}
        {modes.length > 1 && (
          <button
            type="button"
            disabled={busy}
            onClick={() => setOpenPicker((p) => (p === "mode" ? null : "mode"))}
            aria-label="Select agent mode"
            aria-expanded={openPicker === "mode"}
            className="shrink-0 inline-flex items-center gap-1 rounded-full border border-white/[0.1] bg-[#111318] hover:bg-white/[0.06] disabled:opacity-60 px-2.5 py-1 text-[11.5px] text-zinc-300 transition"
          >
            <span>{activeModeObj?.name || config?.current_agent_mode || "Mode"}</span>
            <ChevronDown className="h-3 w-3 text-zinc-500 shrink-0" />
          </button>
        )}
      </div>

      {/* Picker Popover (Desktop) / Viewport-Anchored Bottom Sheet via Portal (avoids backdrop-blur containing block trap on mobile) */}
      {openPicker && (() => {
        const sheet = (
          <div>
            <div
              className="fixed inset-0 z-40 bg-black/50 md:bg-black/20"
              onClick={() => setOpenPicker(null)}
              aria-hidden="true"
            />
            <div
              role="listbox"
              aria-label={
                openPicker === "model"
                  ? "Available models"
                  : openPicker === "effort"
                    ? "Reasoning effort options"
                    : "Agent mode options"
              }
              className="fixed inset-x-0 bottom-0 md:left-1/2 md:right-auto md:bottom-16 md:-translate-x-1/2 z-50 w-full md:w-80 max-h-[60dvh] md:max-h-80 overflow-y-auto rounded-t-2xl md:rounded-xl border border-white/[0.12] bg-[#13161D] p-2 shadow-2xl space-y-1 safe-pb"
            >
              <div className="flex items-center justify-between px-2 py-1 border-b border-white/[0.06] mb-1">
                <span className="text-[11px] font-semibold text-zinc-300">
                  {openPicker === "model"
                    ? "切换模型"
                    : openPicker === "effort"
                      ? "推理强度 (Effort)"
                      : "执行模式"}
                </span>
                <button
                  type="button"
                  onClick={() => setOpenPicker(null)}
                  aria-label="Close selector"
                  className="rounded p-0.5 text-zinc-400 hover:text-zinc-100"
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
                          ? "bg-white/[0.1] text-zinc-100"
                          : "text-zinc-300 hover:bg-white/[0.05]"
                      }`}
                    >
                      <div className="min-w-0">
                        <div className="font-medium truncate">{m.name}</div>
                        {m.name !== m.id && (
                          <div className="text-[10.5px] font-mono text-zinc-500 truncate">{m.id}</div>
                        )}
                      </div>
                      {selected && <Check className="h-3.5 w-3.5 text-emerald-400 shrink-0" />}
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
                          ? "bg-white/[0.1] text-zinc-100"
                          : "text-zinc-300 hover:bg-white/[0.05]"
                      }`}
                    >
                      <span className="font-medium">{formatEffortLabel(eff)}</span>
                      {selected && <Check className="h-3.5 w-3.5 text-emerald-400 shrink-0" />}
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
                          ? "bg-white/[0.1] text-zinc-100"
                          : "text-zinc-300 hover:bg-white/[0.05]"
                      }`}
                    >
                      <div className="min-w-0">
                        <div className="font-medium truncate">{md.name}</div>
                        {md.description && (
                          <div className="text-[10.5px] text-zinc-500 line-clamp-2">
                            {md.description}
                          </div>
                        )}
                      </div>
                      {selected && <Check className="h-3.5 w-3.5 text-emerald-400 shrink-0" />}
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
