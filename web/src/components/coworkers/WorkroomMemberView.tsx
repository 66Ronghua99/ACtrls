import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ArrowLeft, History, Info, RefreshCw, Send, SlidersHorizontal, Square, Star } from "lucide-react";
import {
  ActionAbortWorkroomMember,
  ActionPostWorkroomMessage,
  ActionRefreshWorkroomMember,
  type HydraClient,
  type MachineInfo,
  type ParsedFileLink,
  type PostWorkroomMessageRequest,
  type PostWorkroomMessageResponse,
  type VaultKeyManager,
  type WorkroomMember,
  type WorkroomSummary,
  type WorkroomWorkspaceMount,
} from "@hydra/protocol";
import { SessionChatView } from "../../views/SessionChatView.js";
import {
  handleImeSafeFormInputKeyDown,
  useImeCompositionGuard,
} from "../../utils/composerKeyboard.js";
import {
  buildMemberSessionSummary,
  getHistoricalMemberSessions,
  getWorkroomPrimaryWorkspace,
} from "./coworkersState.js";
import {
  dispatchSignedCoworkerAction,
  formatRelativeTime,
  workroomMemberStatusDotClass,
} from "./coworkerUtils.js";
import { useTranslation } from "../../i18n/index.js";

export interface WorkroomMemberViewProps {
  client: HydraClient;
  vault: VaultKeyManager;
  activeMachine: MachineInfo | null;
  activeMachineId: string;
  isOnline: boolean;
  isReadOnly: boolean;
  writesDisabled: boolean;
  workroom: WorkroomSummary;
  inspectedMember: WorkroomMember | null;
  roomActionBusy: string | null;
  syncGeneration: number;
  onBackToFeed: () => void;
  onSelectMemberId: (memberId: string) => void;
  onRunLifecycleAction: (key: string, action: string, payload: unknown) => Promise<boolean>;
  onMessagePosted: (resp: PostWorkroomMessageResponse) => void;
  onReloadWorkroom: () => void;
  onRoomActionErr: (err: string) => void;
  onOpenFileLink: (link: ParsedFileLink) => void;
  onBrowseWorkspaceMount: (mount: WorkroomWorkspaceMount) => void;
  onOpenWorkspaceMountDiff: (mount: WorkroomWorkspaceMount) => void;
  onRequestUnlock: () => void;
  onOpenMobileRightRail?: () => void;
  initialHistorySessionId?: string;
}

export function WorkroomMemberView({
  client,
  vault,
  activeMachine,
  activeMachineId,
  isOnline,
  isReadOnly,
  writesDisabled,
  workroom,
  inspectedMember,
  roomActionBusy,
  syncGeneration,
  onBackToFeed,
  onSelectMemberId,
  onRunLifecycleAction,
  onMessagePosted,
  onReloadWorkroom,
  onRoomActionErr,
  onOpenFileLink,
  onBrowseWorkspaceMount,
  onOpenWorkspaceMountDiff,
  onRequestUnlock,
  onOpenMobileRightRail,
  initialHistorySessionId = "live",
}: WorkroomMemberViewProps) {
  const { t, locale } = useTranslation();
  const [selectedHistorySessionId, setSelectedHistorySessionId] =
    useState<string>(initialHistorySessionId);
  const [memberWakeDraft, setMemberWakeDraft] = useState("");
  const [memberWakeSending, setMemberWakeSending] = useState(false);
  const memberWakeSendingRef = useRef(false);
  const wakeIme = useImeCompositionGuard();

  const inspectedMemberCoworkerId = inspectedMember?.coworker_id ?? null;

  // Reset history selector and wake draft when switching inspected member or room
  useEffect(() => {
    setSelectedHistorySessionId("live");
    setMemberWakeDraft("");
  }, [workroom.id, inspectedMemberCoworkerId]);

  const historicalMemberSessions = useMemo(
    () => getHistoricalMemberSessions(inspectedMember),
    [inspectedMember]
  );

  const selectedHistoricalSession = useMemo(() => {
    if (!inspectedMember || selectedHistorySessionId === "live") return null;
    return (
      historicalMemberSessions.find((item) => item.session.session_id === selectedHistorySessionId)
        ?.session ?? null
    );
  }, [inspectedMember, historicalMemberSessions, selectedHistorySessionId]);

  const memberSessionSummary = useMemo(() => {
    if (!activeMachineId || !inspectedMember) return null;
    return buildMemberSessionSummary({
      machineId: activeMachineId,
      workroom,
      member: inspectedMember,
      historicalSession: selectedHistoricalSession,
    });
  }, [activeMachineId, workroom, inspectedMember, selectedHistoricalSession]);

  const handleSendToInspectedMember = useCallback(
    async (text: string): Promise<{ ok: boolean; error?: string; locked?: boolean }> => {
      if (!activeMachineId || !inspectedMember) {
        return { ok: false, error: t("memberView.errNoMember") };
      }
      const payload: PostWorkroomMessageRequest = {
        room_id: workroom.id,
        recipients: [inspectedMember.coworker_id],
        body_md: text,
      };
      const res = await dispatchSignedCoworkerAction<PostWorkroomMessageResponse>({
        client,
        vault,
        machineId: activeMachineId,
        action: ActionPostWorkroomMessage,
        payload,
        onRequestUnlock,
      });
      if (res.ok && res.payload) {
        onMessagePosted(res.payload);
      }
      return { ok: res.ok, error: res.error, locked: res.locked };
    },
    [
      activeMachineId,
      workroom.id,
      inspectedMember,
      client,
      vault,
      onRequestUnlock,
      onMessagePosted,
      t,
    ]
  );

  return (
    <div
      data-testid="coworkers-member-view"
      className="flex-1 min-h-0 flex flex-col overflow-hidden"
    >
      {/* Member View Control Bar */}
      {inspectedMember && (
        <div
          data-testid="member-view-control-bar"
          className="shrink-0 h-11 md:h-auto border-b border-line-subtle bg-surface-subtle px-2 md:px-3 md:py-2 flex flex-nowrap md:flex-wrap items-center justify-between gap-1.5 md:gap-2"
        >
          <div className="flex items-center gap-1.5 min-w-0 flex-1">
            <button
              type="button"
              data-testid="member-view-back-btn"
              onClick={onBackToFeed}
              aria-label={t("memberView.backToFeed")}
              title={t("memberView.backToFeed")}
              className="h-8 w-8 sm:w-auto sm:px-2 shrink-0 inline-flex items-center justify-center gap-1 rounded-md border border-line bg-surface hover:bg-hover text-[11px] font-medium text-fg-secondary transition"
            >
              <ArrowLeft className="h-3.5 w-3.5 sm:h-3 sm:w-3 shrink-0" />
              <span className="hidden sm:inline">{t("memberView.backToFeed")}</span>
            </button>

            <span
              className={`h-2 w-2 rounded-full shrink-0 ${workroomMemberStatusDotClass(
                inspectedMember.status
              )}`}
            />
            <select
              aria-label={t("memberView.inspectMemberAria")}
              value={inspectedMember.coworker_id}
              onChange={(e) => onSelectMemberId(e.target.value)}
              className="min-w-0 flex-1 max-w-[160px] sm:max-w-none h-8 truncate rounded-lg border border-line bg-input px-2 text-xs font-medium text-fg focus:outline-none"
            >
              {workroom.members.map((m) => (
                <option key={m.coworker_id} value={m.coworker_id}>
                  @{m.coworker_id} ({m.display_name || m.coworker_id})
                </option>
              ))}
            </select>

            {workroom.lead_coworker_id === inspectedMember.coworker_id && (
              <span
                title={t("rightRail.leadBadge")}
                aria-label={t("rightRail.leadBadge")}
                className="shrink-0 inline-flex items-center justify-center gap-0.5 rounded border border-warning-line bg-warning-subtle px-1 sm:px-1.5 py-0.5 text-[10px] font-medium text-warning"
              >
                <Star className="h-2.5 w-2.5 fill-current" />
                <span className="hidden sm:inline">{t("rightRail.leadBadge")}</span>
              </span>
            )}
          </div>

          <div className="flex items-center gap-1 shrink-0">
            {/* Session History Selector for Pre-Refresh Sessions */}
            {historicalMemberSessions.length > 0 && (
              <label className="inline-flex items-center gap-1 text-[11px] text-fg-muted shrink-0">
                <History className="hidden sm:block h-3 w-3 shrink-0" />
                <select
                  aria-label={t("memberView.historySelectAria")}
                  data-testid="member-session-history-select"
                  value={selectedHistorySessionId}
                  onChange={(e) => setSelectedHistorySessionId(e.target.value)}
                  className="h-8 max-w-[78px] sm:max-w-none truncate rounded-md border border-line bg-input px-1.5 sm:px-2 text-[11px] text-fg focus:outline-none"
                >
                  <option value="live">{t("memberView.currentLiveSession")}</option>
                  {historicalMemberSessions.map(({ session: s, sessionNumber }) => (
                    <option key={s.session_id} value={s.session_id}>
                      {t("memberView.sessionOption", {
                        num: sessionNumber,
                        time: formatRelativeTime(s.ended_at || s.started_at, Date.now(), locale),
                      })}
                    </option>
                  ))}
                </select>
              </label>
            )}

            {(inspectedMember.status === "running" ||
              inspectedMember.status === "waiting_input") && (
              <button
                type="button"
                data-testid="member-view-abort-btn"
                disabled={roomActionBusy !== null || writesDisabled}
                onClick={() =>
                  void onRunLifecycleAction(
                    `abort:${inspectedMember.coworker_id}`,
                    ActionAbortWorkroomMember,
                    {
                      room_id: workroom.id,
                      coworker_id: inspectedMember.coworker_id,
                    }
                  )
                }
                className="h-8 shrink-0 inline-flex items-center gap-1 rounded-lg border border-danger-line bg-danger-subtle hover:opacity-90 disabled:opacity-40 px-2 text-[11px] font-medium text-danger transition"
              >
                <Square className="h-3 w-3 shrink-0" />
                <span>{t("rightRail.abort")}</span>
              </button>
            )}

            {workroom.status !== "archived" && (
              <button
                type="button"
                data-testid="member-view-refresh-btn"
                disabled={roomActionBusy !== null || writesDisabled}
                onClick={() =>
                  void onRunLifecycleAction(
                    `refresh:${inspectedMember.coworker_id}`,
                    ActionRefreshWorkroomMember,
                    {
                      room_id: workroom.id,
                      coworker_id: inspectedMember.coworker_id,
                    }
                  )
                }
                aria-label={t("rightRail.refreshContext")}
                title={t("rightRail.refreshContext")}
                className="h-8 w-8 sm:w-auto sm:px-2 shrink-0 inline-flex items-center justify-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 text-[11px] font-medium text-fg-secondary transition"
              >
                <RefreshCw className="h-3.5 w-3.5 sm:h-3 sm:w-3 shrink-0" />
                <span className="hidden sm:inline">{t("rightRail.refreshContext")}</span>
              </button>
            )}

            {onOpenMobileRightRail && (
              <button
                type="button"
                data-testid="member-view-right-rail-btn"
                onClick={onOpenMobileRightRail}
                aria-label={t("workroom.openRightRailAria")}
                title={t("workroom.openRightRailAria")}
                className="lg:hidden h-8 w-8 shrink-0 inline-flex items-center justify-center rounded-lg border border-line bg-surface hover:bg-hover text-fg-secondary transition"
              >
                <SlidersHorizontal className="h-3.5 w-3.5" />
              </button>
            )}
          </div>
        </div>
      )}

      {/* Historical Handoff Summary Banner */}
      {selectedHistoricalSession && (
        <div className="shrink-0 border-b border-info-line bg-info-subtle px-3 py-1.5 text-[11px] text-info flex items-center gap-2">
          <Info className="h-3.5 w-3.5 shrink-0" />
          <span className="truncate">
            {selectedHistoricalSession.handoff_summary
              ? t("memberView.viewingHistoryWithHandoff", {
                  summary: selectedHistoricalSession.handoff_summary,
                })
              : t("memberView.viewingHistory")}
          </span>
        </div>
      )}

      {/* Live SessionChatView or Pending-Start Prompt */}
      {memberSessionSummary ? (
        <div className="flex-1 min-h-0 flex flex-col overflow-hidden">
          <SessionChatView
            key={`${memberSessionSummary.machine_id}:${memberSessionSummary.agent_type}:${memberSessionSummary.session_id}`}
            client={client}
            vault={vault}
            session={memberSessionSummary}
            machine={activeMachine}
            pinnedSessions={[]}
            embeddedInTab={true}
            hideAbortButton={true}
            hidePinButton={true}
            onBack={onBackToFeed}
            onSelectSession={() => {}}
            onTogglePin={() => {}}
            onRequestUnlock={onRequestUnlock}
            onSessionChanged={onReloadWorkroom}
            syncGeneration={syncGeneration}
            onOpenFileLinkTab={onOpenFileLink}
            onOpenFilesPanel={() => {
              const primary = getWorkroomPrimaryWorkspace(workroom);
              if (primary) onBrowseWorkspaceMount(primary);
            }}
            onOpenDiffTab={() => {
              const primary = getWorkroomPrimaryWorkspace(workroom);
              if (primary) onOpenWorkspaceMountDiff(primary);
            }}
            onCustomSendPrompt={handleSendToInspectedMember}
            composerDisabled={
              Boolean(selectedHistoricalSession) ||
              workroom.status === "archived" ||
              writesDisabled
            }
            composerPlaceholder={
              selectedHistoricalSession
                ? t("memberView.placeholderHistory")
                : workroom.status === "archived"
                  ? t("memberView.placeholderArchived")
                  : !isOnline
                    ? t("memberView.placeholderOffline")
                    : isReadOnly
                      ? t("memberView.placeholderReadOnly")
                      : t("memberView.placeholderActive", {
                          id: inspectedMember?.coworker_id ?? "member",
                        })
            }
          />
        </div>
      ) : (
        <div className="flex-1 min-h-0 overflow-y-auto flex items-center justify-center p-6">
          <div className="max-w-md w-full rounded-2xl border border-line bg-surface p-5 space-y-3">
            <p className="text-xs font-semibold text-fg">
              {t("memberView.notStartedTitle", { id: inspectedMember?.coworker_id ?? "" })}
            </p>
            <p className="text-[11px] text-fg-muted">
              {t("memberView.notStartedDesc", { id: inspectedMember?.coworker_id ?? "" })}
            </p>
            <form
              onSubmit={(e) => {
                e.preventDefault();
                if (!memberWakeDraft.trim() || memberWakeSendingRef.current) return;
                memberWakeSendingRef.current = true;
                setMemberWakeSending(true);
                void handleSendToInspectedMember(memberWakeDraft.trim())
                  .then((res) => {
                    if (res.ok) {
                      setMemberWakeDraft("");
                    } else if (res.error) {
                      onRoomActionErr(res.error);
                    }
                  })
                  .finally(() => {
                    memberWakeSendingRef.current = false;
                    setMemberWakeSending(false);
                  });
              }}
              className="flex gap-2"
            >
              <input
                type="text"
                value={memberWakeDraft}
                onChange={(e) => setMemberWakeDraft(e.target.value)}
                onCompositionStart={wakeIme.onCompositionStart}
                onCompositionEnd={wakeIme.onCompositionEnd}
                onBlur={wakeIme.onBlur}
                onKeyDown={(e) => {
                  handleImeSafeFormInputKeyDown(e, wakeIme.stateRef.current);
                }}
                disabled={workroom.status === "archived" || writesDisabled}
                placeholder={t("memberView.wakePlaceholder", {
                  id: inspectedMember?.coworker_id ?? "",
                })}
                className="flex-1 rounded-lg border border-line bg-input px-3 py-1.5 text-xs text-fg focus:outline-none focus:border-line-strong"
              />
              <button
                type="submit"
                disabled={
                  !memberWakeDraft.trim() ||
                  memberWakeSending ||
                  workroom.status === "archived" ||
                  writesDisabled
                }
                className="inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3 py-1.5 text-xs font-medium text-accent-fg transition"
              >
                <Send className="h-3.5 w-3.5" />
                <span>{t("common.send")}</span>
              </button>
            </form>
          </div>
        </div>
      )}
    </div>
  );
}
