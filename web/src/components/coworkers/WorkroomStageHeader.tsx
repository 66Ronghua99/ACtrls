import React, { useEffect, useState } from "react";
import {
  Archive,
  Loader2,
  Pause,
  Play,
  RotateCcw,
  Settings2,
  SlidersHorizontal,
  X,
} from "lucide-react";
import {
  ActionArchiveWorkroom,
  ActionPauseWorkroom,
  ActionResumeWorkroom,
  ActionUnarchiveWorkroom,
  ActionUpdateWorkroom,
  type HydraClient,
  type UpdateWorkroomRequest,
  type UpdateWorkroomResponse,
  type VaultKeyManager,
  type WorkroomMember,
  type WorkroomSummary,
} from "@hydra/protocol";
import { dispatchSignedCoworkerAction } from "./coworkerUtils.js";
import type { WorkroomCenterPerspective } from "./coworkersState.js";
import { useTranslation } from "../../i18n/index.js";

export interface WorkroomStageHeaderProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machineId: string;
  workroom: WorkroomSummary;
  perspective: WorkroomCenterPerspective;
  inspectedMember: WorkroomMember | null;
  writesDisabled: boolean;
  roomActionBusy: string | null;
  roomActionErr: string;
  onSelectFeed: () => void;
  onSelectMemberView: () => void;
  onOpenMobileRightRail: () => void;
  onRunLifecycleAction: (key: string, action: string, payload: unknown) => Promise<boolean>;
  onWorkroomUpdated: (updated: WorkroomSummary) => void;
  onRoomActionErr: (err: string) => void;
  onRequestUnlock: () => void;
  hideBarOnMobile?: boolean;
  initialSettingsOpen?: boolean;
}

export function WorkroomStageHeader({
  client,
  vault,
  machineId,
  workroom,
  perspective,
  inspectedMember,
  writesDisabled,
  roomActionBusy,
  roomActionErr,
  onSelectFeed,
  onSelectMemberView,
  onOpenMobileRightRail,
  onRunLifecycleAction,
  onWorkroomUpdated,
  onRoomActionErr,
  onRequestUnlock,
  hideBarOnMobile = false,
  initialSettingsOpen = false,
}: WorkroomStageHeaderProps) {
  const { t } = useTranslation();
  const [settingsOpen, setSettingsOpen] = useState(initialSettingsOpen);
  const [settingsTitle, setSettingsTitle] = useState(workroom.title);
  const [settingsGoal, setSettingsGoal] = useState(workroom.goal ?? "");
  const [settingsMaxTurns, setSettingsMaxTurns] = useState(
    String(workroom.max_autonomous_turns || 20)
  );
  const [settingsSoftTurns, setSettingsSoftTurns] = useState(
    String(workroom.soft_escalate_turns || 10)
  );
  const [savingSettings, setSavingSettings] = useState(false);

  useEffect(() => {
    setSettingsOpen(false);
  }, [workroom.id]);

  useEffect(() => {
    if (hideBarOnMobile) {
      setSettingsOpen(false);
    }
  }, [hideBarOnMobile]);

  const openRoomSettings = () => {
    setSettingsTitle(workroom.title);
    setSettingsGoal(workroom.goal ?? "");
    setSettingsMaxTurns(String(workroom.max_autonomous_turns || 20));
    setSettingsSoftTurns(String(workroom.soft_escalate_turns || 10));
    setSettingsOpen(true);
  };

  const handleSaveRoomSettings = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!machineId) return;
    setSavingSettings(true);
    onRoomActionErr("");
    const payload: UpdateWorkroomRequest = {
      room_id: workroom.id,
      title: settingsTitle.trim() || workroom.title,
      goal: settingsGoal.trim(),
      max_autonomous_turns: Math.max(1, parseInt(settingsMaxTurns, 10) || 20),
      soft_escalate_turns: Math.max(1, parseInt(settingsSoftTurns, 10) || 10),
    };
    const res = await dispatchSignedCoworkerAction<UpdateWorkroomResponse>({
      client,
      vault,
      machineId,
      action: ActionUpdateWorkroom,
      payload,
      onRequestUnlock,
    });
    setSavingSettings(false);
    if (res.locked) return;
    if (!res.ok) {
      onRoomActionErr(res.error ?? t("workroom.settings.errUpdate"));
      return;
    }
    if (res.payload?.workroom) {
      onWorkroomUpdated(res.payload.workroom);
    }
    setSettingsOpen(false);
  };

  return (
    <>
      {/* Center Stage Header: Perspective Switcher + Room Controls */}
      <div
        data-testid="workroom-stage-header"
        className={`shrink-0 border-b border-line-subtle bg-surface px-2.5 sm:px-3 py-1.5 flex-nowrap items-center justify-between gap-1.5 ${
          hideBarOnMobile ? "hidden lg:flex" : "flex"
        }`}
      >
        <div className="flex items-center gap-1.5 sm:gap-2 min-w-0">
          {/* Dual Perspective Switcher */}
          <div
            role="tablist"
            aria-label={t("workroom.perspectiveAria")}
            className="inline-flex items-center rounded-lg border border-line-subtle bg-surface-subtle p-0.5 min-w-0"
          >
            <button
              type="button"
              role="tab"
              aria-selected={perspective === "feed"}
              data-testid="perspective-tab-feed"
              onClick={onSelectFeed}
              className={`whitespace-nowrap rounded-md px-2 sm:px-2.5 py-1 text-xs font-medium transition ${
                perspective === "feed"
                  ? "bg-surface text-fg shadow-xs"
                  : "text-fg-muted hover:text-fg-secondary"
              }`}
            >
              <span className="hidden sm:inline">{t("workroom.perspective.feed")}</span>
              <span className="sm:hidden">{t("workroom.perspective.feedShort")}</span>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={perspective === "member"}
              data-testid="perspective-tab-member"
              disabled={workroom.members.length === 0}
              onClick={onSelectMemberView}
              className={`inline-flex items-center gap-1 whitespace-nowrap rounded-md px-2 sm:px-2.5 py-1 text-xs font-medium disabled:opacity-40 transition min-w-0 ${
                perspective === "member"
                  ? "bg-surface text-fg shadow-xs"
                  : "text-fg-muted hover:text-fg-secondary"
              }`}
            >
              <span className="hidden sm:inline">
                {inspectedMember
                  ? t("workroom.perspective.memberLive", { id: inspectedMember.coworker_id })
                  : t("workroom.perspective.member")}
              </span>
              <span className="sm:hidden max-w-[92px] truncate">
                {inspectedMember
                  ? `@${inspectedMember.coworker_id}`
                  : t("workroom.perspective.memberShort")}
              </span>
            </button>
          </div>

          <span className="hidden sm:inline text-xs font-medium text-fg-secondary truncate">
            {workroom.title}
          </span>
        </div>

        {/* Quick Room Lifecycle & Mobile Info Drawer Controls */}
        <div className="flex items-center gap-1 sm:gap-1.5 shrink-0">
          {workroom.status === "active" && (
            <button
              type="button"
              disabled={roomActionBusy !== null || writesDisabled}
              onClick={() =>
                void onRunLifecycleAction("pause", ActionPauseWorkroom, {
                  room_id: workroom.id,
                })
              }
              title={t("workroom.action.pauseTitle")}
              aria-label={t("workroom.action.pauseTitle")}
              className="h-7 w-7 sm:w-auto justify-center px-0 sm:px-2 inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 text-[11px] font-medium text-fg-secondary transition"
            >
              <Pause className="h-3 w-3 shrink-0" />
              <span className="hidden sm:inline">{t("workroom.action.pause")}</span>
            </button>
          )}
          {(workroom.status === "paused" || workroom.status === "completed") && (
            <button
              type="button"
              disabled={roomActionBusy !== null || writesDisabled}
              onClick={() =>
                void onRunLifecycleAction("resume", ActionResumeWorkroom, {
                  room_id: workroom.id,
                })
              }
              title={t("workroom.action.resumeTitle")}
              aria-label={t("workroom.action.resumeTitle")}
              className="h-7 w-7 sm:w-auto justify-center px-0 sm:px-2 inline-flex items-center gap-1 rounded-lg border border-success-line bg-success-subtle hover:opacity-90 disabled:opacity-40 text-[11px] font-medium text-success transition"
            >
              <Play className="h-3 w-3 shrink-0" />
              <span className="hidden sm:inline">{t("workroom.action.resume")}</span>
            </button>
          )}
          {workroom.status !== "archived" ? (
            <button
              type="button"
              disabled={roomActionBusy !== null || writesDisabled}
              onClick={() =>
                void onRunLifecycleAction("archive", ActionArchiveWorkroom, {
                  room_id: workroom.id,
                })
              }
              title={t("workroom.action.archiveTitle")}
              aria-label={t("workroom.action.archiveTitle")}
              className="h-7 w-7 sm:w-auto justify-center px-0 sm:px-2 inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 text-[11px] font-medium text-fg-muted transition"
            >
              <Archive className="h-3 w-3 shrink-0" />
              <span className="hidden sm:inline">{t("workroom.action.archive")}</span>
            </button>
          ) : (
            <button
              type="button"
              data-testid="header-unarchive-btn"
              disabled={roomActionBusy !== null || writesDisabled}
              onClick={() =>
                void onRunLifecycleAction("unarchive", ActionUnarchiveWorkroom, {
                  room_id: workroom.id,
                })
              }
              title={t("workroom.action.unarchiveTitle")}
              aria-label={t("workroom.action.unarchiveTitle")}
              className="h-7 w-7 sm:w-auto justify-center px-0 sm:px-2 inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 text-[11px] font-medium text-fg-secondary transition"
            >
              {roomActionBusy === "unarchive" ? (
                <Loader2 className="h-3 w-3 shrink-0 animate-spin" />
              ) : (
                <RotateCcw className="h-3 w-3 shrink-0" />
              )}
              <span className="hidden sm:inline">{t("workroom.action.unarchive")}</span>
            </button>
          )}
          <button
            type="button"
            disabled={writesDisabled}
            onClick={openRoomSettings}
            title={t("workroom.settings.aria")}
            aria-label={t("workroom.settings.aria")}
            className="h-7 w-7 justify-center px-0 inline-flex items-center rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 text-fg-muted hover:text-fg transition"
          >
            <Settings2 className="h-3.5 w-3.5" />
          </button>
          <button
            type="button"
            onClick={onOpenMobileRightRail}
            aria-label={t("workroom.openRightRailAria")}
            data-testid="mobile-right-rail-btn"
            className="lg:hidden h-7 w-7 justify-center px-0 inline-flex items-center rounded-lg border border-line bg-surface hover:bg-hover text-fg-secondary transition"
          >
            <SlidersHorizontal className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      {roomActionErr && (
        <div
          role="alert"
          className="shrink-0 flex items-center justify-between gap-2 border-b border-danger-line bg-danger-subtle px-3 py-1.5 text-xs text-danger"
        >
          <span>{roomActionErr}</span>
          <button
            type="button"
            onClick={() => onRoomActionErr("")}
            aria-label={t("workroom.dismissErrorAria")}
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {/* Inline Workroom Settings Drawer/Bar */}
      {settingsOpen && (
        <form
          onSubmit={(e) => void handleSaveRoomSettings(e)}
          className="shrink-0 border-b border-line bg-surface-subtle px-3 py-2.5 space-y-2"
        >
          <div className="flex items-center justify-between">
            <span className="text-xs font-semibold text-fg">{t("workroom.settings.title")}</span>
            <button
              type="button"
              onClick={() => setSettingsOpen(false)}
              className="text-fg-muted hover:text-fg"
              aria-label={t("workroom.settings.closeAria")}
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
            <label className="space-y-1">
              <span className="text-[11px] text-fg-muted">{t("workroom.settings.fieldTitle")}</span>
              <input
                type="text"
                value={settingsTitle}
                onChange={(e) => setSettingsTitle(e.target.value)}
                className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-line-strong"
              />
            </label>
            <label className="space-y-1">
              <span className="text-[11px] text-fg-muted">{t("workroom.settings.fieldGoal")}</span>
              <input
                type="text"
                value={settingsGoal}
                onChange={(e) => setSettingsGoal(e.target.value)}
                className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-line-strong"
              />
            </label>
            <label className="space-y-1">
              <span className="text-[11px] text-fg-muted">
                {t("workroom.settings.fieldSoftTurns")}
              </span>
              <input
                type="number"
                min={1}
                value={settingsSoftTurns}
                onChange={(e) => setSettingsSoftTurns(e.target.value)}
                className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-line-strong"
              />
            </label>
            <label className="space-y-1">
              <span className="text-[11px] text-fg-muted">
                {t("workroom.settings.fieldMaxTurns")}
              </span>
              <input
                type="number"
                min={1}
                value={settingsMaxTurns}
                onChange={(e) => setSettingsMaxTurns(e.target.value)}
                className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-line-strong"
              />
            </label>
          </div>
          <div className="flex justify-end gap-1.5">
            <button
              type="button"
              onClick={() => setSettingsOpen(false)}
              className="rounded-lg border border-line bg-surface px-2.5 py-1 text-xs text-fg-secondary hover:bg-hover"
            >
              {t("common.cancel")}
            </button>
            <button
              type="submit"
              disabled={savingSettings || writesDisabled}
              className="inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3 py-1 text-xs font-medium text-accent-fg"
            >
              {savingSettings && <Loader2 className="h-3 w-3 animate-spin" />}
              <span>{t("workroom.settings.save")}</span>
            </button>
          </div>
        </form>
      )}
    </>
  );
}
