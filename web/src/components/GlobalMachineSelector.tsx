import React, { useEffect, useMemo, useRef, useState } from "react";
import { Check, ChevronDown, Plus, Server, Settings, Shield, ShieldOff } from "lucide-react";
import type { MachineInfo } from "@hydra/protocol";
import { useTranslation } from "../i18n/index.js";

const EMPTY_COUNTS: Record<string, number> = {};

interface Props {
  machines: MachineInfo[];
  activeMachine: MachineInfo | null;
  unreadByMachine: Record<string, number>;
  tasksNeedsYouByMachine?: Record<string, number>;
  onSelectMachine: (machineId: string) => void;
  onToggleMode: (machineId: string, nextMode: "control" | "readonly") => void;
  onOpenAddMachine: () => void;
  onOpenSettings?: () => void;
  skillsNeedsUpdate?: boolean;
  releaseUpdateAvailable?: boolean;
  compact?: boolean;
  defaultOpen?: boolean;
}

export function GlobalMachineSelector({
  machines,
  activeMachine,
  unreadByMachine,
  tasksNeedsYouByMachine = EMPTY_COUNTS,
  onSelectMachine,
  onToggleMode,
  onOpenAddMachine,
  onOpenSettings,
  skillsNeedsUpdate = false,
  releaseUpdateAvailable = false,
  compact = false,
  defaultOpen = false,
}: Props) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(defaultOpen);
  const containerRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (!open) return;

    const getMenuItems = (): HTMLButtonElement[] =>
      menuRef.current
        ? Array.from(
            menuRef.current.querySelectorAll<HTMLButtonElement>(
              'button[role="menuitemradio"], button[role="menuitem"]'
            )
          )
        : [];

    // Focus the currently selected machine option (or first item) on open.
    const items = getMenuItems();
    const selectedItem =
      items.find((el) => el.getAttribute("aria-checked") === "true") ?? items[0];
    selectedItem?.focus();

    const onPointerDown = (e: PointerEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    };

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        setOpen(false);
        triggerRef.current?.focus();
        return;
      }
      if (
        e.key === "ArrowDown" ||
        e.key === "ArrowUp" ||
        e.key === "Home" ||
        e.key === "End"
      ) {
        const currentItems = getMenuItems();
        if (currentItems.length === 0) return;
        e.preventDefault();
        const activeIdx = currentItems.indexOf(document.activeElement as HTMLButtonElement);
        let nextIdx = 0;
        if (e.key === "ArrowDown") {
          nextIdx = activeIdx >= 0 ? (activeIdx + 1) % currentItems.length : 0;
        } else if (e.key === "ArrowUp") {
          nextIdx =
            activeIdx >= 0
              ? (activeIdx - 1 + currentItems.length) % currentItems.length
              : currentItems.length - 1;
        } else if (e.key === "End") {
          nextIdx = currentItems.length - 1;
        }
        currentItems[nextIdx]?.focus();
      }
    };

    document.addEventListener("pointerdown", onPointerDown);
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [open]);

  const onlineCount = useMemo(() => machines.filter((m) => m.online).length, [machines]);
  const otherUnreadCount = useMemo(() => {
    let sum = 0;
    for (const m of machines) {
      if (m.machine_id !== activeMachine?.machine_id) {
        sum += unreadByMachine[m.machine_id] ?? 0;
      }
    }
    return sum;
  }, [machines, activeMachine, unreadByMachine]);

  const otherTasksNeedsYouCount = useMemo(() => {
    let sum = 0;
    for (const m of machines) {
      if (m.machine_id !== activeMachine?.machine_id) {
        sum += tasksNeedsYouByMachine[m.machine_id] ?? 0;
      }
    }
    return sum;
  }, [machines, activeMachine, tasksNeedsYouByMachine]);

  const isRO = activeMachine?.mode === "readonly";
  const showSkillsDot = Boolean(skillsNeedsUpdate && activeMachine?.online);
  const showUpdateDot = showSkillsDot || Boolean(releaseUpdateAvailable);

  const settingsTitle =
    showSkillsDot && releaseUpdateAvailable
      ? t("machine.settingsBothUpdates")
      : releaseUpdateAvailable
      ? t("machine.settingsSystemUpdate")
      : showSkillsDot
      ? t("machine.settingsSkillsUpdate")
      : t("nav.settings");

  const settingsButton = onOpenSettings ? (
    <button
      type="button"
      onClick={onOpenSettings}
      title={settingsTitle}
      aria-label={t("nav.settings")}
      className={`relative shrink-0 inline-flex items-center justify-center gap-1 rounded-lg border border-line bg-surface text-fg-muted hover:bg-elevated hover:text-fg text-[11px] font-medium transition ${
        compact ? "h-7 w-7 sm:h-8 sm:w-8" : "h-7 px-2"
      }`}
    >
      <Settings className="h-3.5 w-3.5" />
      {!compact && <span className="hidden xl:inline">{t("nav.settings")}</span>}
      {showUpdateDot && (
        <>
          <span
            data-testid="settings-update-dot"
            aria-hidden="true"
            className="absolute -top-0.5 -right-0.5 h-2 w-2 rounded-full bg-warning-solid ring-2 ring-surface-subtle"
          />
          <span className="sr-only">{t("machine.updateAvailable")}</span>
        </>
      )}
    </button>
  ) : null;

  if (machines.length === 0) {
    return (
      <div className="flex items-center gap-1 sm:gap-1.5 shrink-0">
        <button
          type="button"
          onClick={onOpenAddMachine}
          className={`inline-flex items-center gap-1.5 rounded-lg border border-line bg-surface hover:bg-elevated text-xs font-medium text-fg-secondary hover:text-fg transition shrink-0 ${
            compact ? "h-7 sm:h-8 px-2 sm:px-2.5" : "h-7 px-2.5"
          }`}
        >
          <Plus className="h-3.5 w-3.5" />
          <span>{t("nav.addMachine")}</span>
        </button>
        {settingsButton}
      </div>
    );
  }

  return (
    <div
      className={`flex items-center gap-1 sm:gap-1.5 min-w-0 ${compact ? "flex-1" : ""}`}
    >
      <div
        ref={containerRef}
        className={`relative min-w-0 ${compact ? "flex-1 max-w-[165px]" : "max-w-[260px]"}`}
      >
        <button
          ref={triggerRef}
          type="button"
          onClick={() => setOpen((v) => !v)}
          aria-haspopup="menu"
          aria-expanded={open}
          aria-label={t("machine.selectAria")}
          className={`w-full max-w-full overflow-hidden inline-flex items-center gap-1 sm:gap-1.5 rounded-lg border border-line bg-surface hover:bg-elevated text-xs text-fg transition min-w-0 ${
            compact ? "h-7 sm:h-8 px-1.5 sm:px-2" : "h-7 px-2.5"
          }`}
        >
          <span
            className={`h-2 w-2 rounded-full shrink-0 ${
              activeMachine?.online ? "bg-success-solid" : "bg-fg-faint"
            }`}
          />
          {!compact && <Server className="h-3 w-3 text-fg-muted shrink-0" />}
          <span className={`truncate font-medium min-w-0 ${compact ? "flex-1 text-left" : ""}`}>
            {activeMachine?.name ?? t("machine.selectPlaceholder")}
          </span>
          {!compact && activeMachine?.os && (
            <span className="text-[10px] text-fg-muted shrink-0 hidden sm:inline">
              {activeMachine.os}
            </span>
          )}
          {!activeMachine?.online && (
            <span className="text-[10px] text-fg-muted shrink-0 hidden sm:inline">
              {t("common.offline")}
            </span>
          )}
          {otherTasksNeedsYouCount > 0 && (
            <>
              <span
                data-testid="other-machine-needs-you-dot"
                title={t("machine.otherTasksNeedsYou", { count: otherTasksNeedsYouCount })}
                aria-hidden="true"
                className="h-1.5 w-1.5 rounded-full bg-warning-solid shrink-0"
              />
              <span className="sr-only">
                {t("machine.otherTasksNeedsYou", { count: otherTasksNeedsYouCount })}
              </span>
            </>
          )}
          {otherUnreadCount > 0 && (
            <>
              <span
                title={t("machine.otherUnread", { count: otherUnreadCount })}
                aria-hidden="true"
                className="h-1.5 w-1.5 rounded-full bg-success-solid shrink-0"
              />
              <span className="sr-only">
                {t("machine.otherUnread", { count: otherUnreadCount })}
              </span>
            </>
          )}
          <ChevronDown className="h-3.5 w-3.5 text-fg-muted shrink-0" />
        </button>

        {open && (
          <div
            ref={menuRef}
            role="menu"
            aria-label={t("machine.menuAria")}
            className={`absolute left-0 z-50 mt-1.5 w-64 max-w-[calc(100vw-1.5rem)] max-h-[calc(100dvh-4rem)] flex flex-col rounded-xl border border-line bg-surface p-1.5 shadow-2xl ${
              compact ? "top-7 sm:top-8" : "top-7"
            }`}
          >
            <div className="px-2.5 py-1 flex items-center justify-between text-[10px] font-medium uppercase tracking-wider text-fg-muted shrink-0">
              <span>{t("machine.machines")}</span>
              <span className="tabular-nums">
                {t("machine.onlineRatio", { online: onlineCount, total: machines.length })}
              </span>
            </div>

            <div className="min-h-0 flex-1 overflow-y-auto space-y-0.5 py-0.5">
              {machines.map((m) => {
                const isSelected = m.machine_id === activeMachine?.machine_id;
                const unread = unreadByMachine[m.machine_id] ?? 0;
                const needsYou = tasksNeedsYouByMachine[m.machine_id] ?? 0;
                return (
                  <button
                    key={m.machine_id}
                    type="button"
                    role="menuitemradio"
                    aria-checked={isSelected}
                    onClick={() => {
                      onSelectMachine(m.machine_id);
                      setOpen(false);
                      triggerRef.current?.focus();
                    }}
                    className={`w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-2 text-left text-xs transition focus:outline-none focus:ring-1 focus:ring-accent-line ${
                      isSelected
                        ? "bg-active text-fg"
                        : "text-fg-secondary hover:bg-hover hover:text-fg"
                    }`}
                  >
                    <span className="flex items-center gap-2 min-w-0">
                      <span
                        className={`h-2 w-2 rounded-full shrink-0 ${
                          m.online ? "bg-success-solid" : "bg-fg-faint"
                        }`}
                      />
                      <span className="truncate font-medium">{m.name}</span>
                      {m.os && <span className="text-[10px] text-fg-muted shrink-0">{m.os}</span>}
                      {m.online && m.mode === "readonly" && (
                        <span className="rounded bg-warning-subtle px-1 py-0.2 text-[9.5px] font-medium text-warning shrink-0">
                          {t("common.readOnlyShort")}
                        </span>
                      )}
                    </span>
                    <span className="flex items-center gap-1.5 shrink-0">
                      {needsYou > 0 && (
                        <span
                          data-testid={`machine-needs-you-${m.machine_id}`}
                          title={t("machine.tasksNeedYou", { count: needsYou })}
                          className="tabular-nums rounded bg-warning-subtle px-1.5 py-0.5 text-[10px] font-medium text-warning"
                        >
                          {needsYou}
                        </span>
                      )}
                      {unread > 0 && (
                        <span className="tabular-nums rounded bg-success-subtle px-1.5 py-0.5 text-[10px] font-medium text-success">
                          {unread}
                        </span>
                      )}
                      {isSelected && <Check className="h-3.5 w-3.5 text-accent-text" />}
                    </span>
                  </button>
                );
              })}
            </div>

            <div className="pt-1 mt-1 border-t border-line-subtle shrink-0">
              <button
                type="button"
                role="menuitem"
                onClick={() => {
                  setOpen(false);
                  onOpenAddMachine();
                }}
                className="w-full flex items-center gap-2 rounded-lg px-2.5 py-2 text-xs text-fg-secondary hover:bg-hover hover:text-fg transition focus:outline-none focus:ring-1 focus:ring-accent-line"
              >
                <Plus className="h-3.5 w-3.5" />
                <span>{t("nav.enrollNewMachine")}</span>
              </button>
            </div>
          </div>
        )}
      </div>

      {activeMachine?.online && (
        <button
          type="button"
          onClick={() => onToggleMode(activeMachine.machine_id, isRO ? "control" : "readonly")}
          title={
            isRO ? t("machine.modeReadOnlyTitle") : t("machine.modeControlTitle")
          }
          aria-label={isRO ? t("machine.switchToControlAria") : t("machine.switchToReadOnlyAria")}
          className={`shrink-0 inline-flex items-center justify-center gap-1 rounded-lg border text-[11px] font-medium transition ${
            compact ? "h-7 w-7 sm:h-8 sm:w-8" : "h-7 px-2"
          } ${
            isRO
              ? "border-warning-line bg-warning-subtle text-warning hover:opacity-90"
              : "border-line bg-surface text-fg-muted hover:bg-elevated hover:text-fg"
          }`}
        >
          {isRO ? <ShieldOff className="h-3.5 w-3.5" /> : <Shield className="h-3.5 w-3.5" />}
          {!compact && (
            <span className="hidden md:inline">
              {isRO ? t("common.readOnly") : t("common.control")}
            </span>
          )}
        </button>
      )}

      {settingsButton}
    </div>
  );
}
