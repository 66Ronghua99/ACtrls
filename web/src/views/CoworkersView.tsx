import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  CheckCircle2,
  Loader2,
  Menu,
  MessageSquare,
  Plus,
  RefreshCw,
  ShieldAlert,
  UserPlus,
  Users,
  WifiOff,
  X,
} from "lucide-react";
import {
  ActionAIDraftCoworker,
  ActionCancelCoworkerDraft,
  ActionDismissCoworkerDraft,
  type AIDraftCoworkerResponse,
  type CoworkerDetail,
  type CoworkerDraftJob,
  type CoworkerSummary,
  type HydraClient,
  type MachineInfo,
  type ParsedFileLink,
  type VaultKeyManager,
  type WorkroomActionResponse,
  type WorkroomMember,
  type WorkroomMessage,
  type WorkroomSummary,
  type WorkroomWorkspaceMount,
} from "@hydra/protocol";
import { CoworkerProfileDrawer } from "../components/coworkers/CoworkerProfileDrawer.js";
import { NewWorkroomModal } from "../components/coworkers/NewWorkroomModal.js";
import { RecruitCoworkerModal } from "../components/coworkers/RecruitCoworkerModal.js";
import { RoomFeedPanel } from "../components/coworkers/RoomFeedPanel.js";
import { TeamRosterPanel } from "../components/coworkers/TeamRosterPanel.js";
import { WorkroomMemberView } from "../components/coworkers/WorkroomMemberView.js";
import { WorkroomRightRail } from "../components/coworkers/WorkroomRightRail.js";
import { WorkroomStageHeader } from "../components/coworkers/WorkroomStageHeader.js";
import { WorkroomsListRail } from "../components/coworkers/WorkroomsListRail.js";
import {
  getWorkroomPrimaryWorkspace,
  resolveEffectiveWorkspacePath,
  type CoworkersSubView,
  type WorkroomCenterPerspective,
} from "../components/coworkers/coworkersState.js";
import {
  coworkerCompositeKey,
  dispatchSignedCoworkerAction,
} from "../components/coworkers/coworkerUtils.js";
import { FileViewerModal } from "../components/FileViewerModal.js";
import { GitDiffModal } from "../components/GitDiffModal.js";
import {
  upsertDraftJobInList,
  useCoworkersData,
} from "../hooks/useCoworkersData.js";
import { useTranslation } from "../i18n/index.js";

export {
  appendUniqueWorkroomMessage,
  applyMemberStatusToWorkroom,
  applyWorkroomMessageToList,
  buildMemberSessionSummary,
  getHistoricalMemberSessions,
  getWorkroomPrimaryWorkspace,
  markRoomMessageSeen,
  mergeWorkroomInList,
  resolveEffectiveWorkspacePath,
  type CoworkersSubView,
  type HistoricalMemberSessionOption,
  type WorkroomCenterPerspective,
} from "../components/coworkers/coworkersState.js";

export interface CoworkersViewProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machines: MachineInfo[];
  selectedMachineId: string | null;
  onRequestUnlock: () => void;
  onNeedsBossCountChange?: (
    machineId: string,
    count: number,
    rooms?: ReadonlyArray<WorkroomSummary>
  ) => void;
  onBrowseWorkspace?: (opts: {
    machineId: string;
    mount: WorkroomWorkspaceMount;
    effectivePath: string;
  }) => void;
  onOpenWorkspaceDiff?: (opts: {
    machineId: string;
    mount: WorkroomWorkspaceMount;
    effectivePath: string;
  }) => void;
  onOpenFileLink?: (opts: {
    machineId: string;
    projectPath: string;
    projectName: string;
    link: ParsedFileLink;
  }) => void;
  syncGeneration?: number;
  onMobileImmersiveChange?: (immersive: boolean) => void;
  // Optional initial state props for deterministic SSR / unit tests
  initialSubView?: CoworkersSubView;
  initialWorkrooms?: WorkroomSummary[];
  initialCoworkers?: CoworkerSummary[];
  initialSelectedWorkroomId?: string | null;
  initialMessages?: WorkroomMessage[];
  initialPerspective?: WorkroomCenterPerspective;
  initialInspectedMemberId?: string | null;
}

export function CoworkersView({
  client,
  vault,
  machines,
  selectedMachineId,
  onRequestUnlock,
  onNeedsBossCountChange,
  onBrowseWorkspace,
  onOpenWorkspaceDiff,
  onOpenFileLink,
  syncGeneration = 0,
  onMobileImmersiveChange,
  initialSubView = "workrooms",
  initialWorkrooms,
  initialCoworkers,
  initialSelectedWorkroomId,
  initialMessages,
  initialPerspective = "feed",
  initialInspectedMemberId = null,
}: CoworkersViewProps) {
  const { t } = useTranslation();
  const activeMachine = useMemo(() => {
    if (machines.length === 0) return null;
    if (selectedMachineId) {
      const found = machines.find((m) => m.machine_id === selectedMachineId);
      if (found) return found;
    }
    return machines.find((m) => m.online) ?? machines[0] ?? null;
  }, [machines, selectedMachineId]);

  const activeMachineId = activeMachine?.machine_id ?? "";
  const isOnline = Boolean(activeMachine?.online);
  const isReadOnly = activeMachine?.mode === "readonly";
  const writesDisabled = !isOnline || isReadOnly;

  const [completedDraftToast, setCompletedDraftToast] = useState<CoworkerSummary | null>(null);

  useEffect(() => {
    if (!completedDraftToast) return;
    const timer = window.setTimeout(() => setCompletedDraftToast(null), 10000);
    return () => window.clearTimeout(timer);
  }, [completedDraftToast]);

  const {
    workrooms,
    coworkers,
    setCoworkers,
    templates,
    draftJobs,
    setDraftJobs,
    loading,
    error,
    setError,
    roomActionErr,
    setRoomActionErr,
    selectedWorkroomId,
    selectedWorkroom,
    messages,
    hasMoreMessages,
    loadingRoom,
    loadingMoreMessages,
    groupedWorkrooms,
    needsBossCount,
    untrustedCoworkerCount,
    loadAll,
    loadWorkroomDetail,
    handleLoadMoreMessages,
    handleWorkroomUpdated,
    handleMessagePosted,
    handleWorkroomCreated,
    selectWorkroom,
  } = useCoworkersData({
    client,
    activeMachineId,
    isOnline,
    syncGeneration,
    onNeedsBossCountChange,
    onDraftJobCompleted: (created) => {
      setCompletedDraftToast(created);
    },
    initialWorkrooms,
    initialCoworkers,
    initialSelectedWorkroomId,
    initialMessages,
  });

  const runningDraftCount = useMemo(
    () => draftJobs.filter((j) => j.status === "running").length,
    [draftJobs]
  );

  const failedDraftCount = useMemo(
    () => draftJobs.filter((j) => j.status === "failed").length,
    [draftJobs]
  );

  const handleCancelDraftJob = useCallback(
    async (jobId: string) => {
      const res = await dispatchSignedCoworkerAction({
        client,
        vault,
        machineId: activeMachineId,
        action: ActionCancelCoworkerDraft,
        payload: { job_id: jobId },
        onRequestUnlock,
      });
      if (res.locked) return;
      if (!res.ok) {
        setError(res.error ?? t("coworkers.errCancelDraft"));
        return;
      }
      setDraftJobs((prev) => prev.filter((j) => j.job_id !== jobId));
    },
    [client, vault, activeMachineId, onRequestUnlock, setError, setDraftJobs, t]
  );

  const handleDismissDraftJob = useCallback(
    async (jobId: string) => {
      const res = await dispatchSignedCoworkerAction({
        client,
        vault,
        machineId: activeMachineId,
        action: ActionDismissCoworkerDraft,
        payload: { job_id: jobId },
        onRequestUnlock,
      });
      if (res.locked) return;
      if (!res.ok) {
        setError(res.error ?? t("coworkers.errDismissDraft"));
        return;
      }
      setDraftJobs((prev) => prev.filter((j) => j.job_id !== jobId));
    },
    [client, vault, activeMachineId, onRequestUnlock, setError, setDraftJobs, t]
  );

  const handleRetryDraftJob = useCallback(
    async (job: CoworkerDraftJob) => {
      const res = await dispatchSignedCoworkerAction<AIDraftCoworkerResponse>({
        client,
        vault,
        machineId: activeMachineId,
        action: ActionAIDraftCoworker,
        payload: {
          prompt: job.prompt,
          cli: job.cli || undefined,
          model: job.model || undefined,
          scope_root: job.scope_root || undefined,
        },
        onRequestUnlock,
      });
      if (res.locked) return;
      if (!res.ok || !res.payload?.job) {
        setError(res.error ?? t("coworkers.errRetryDraft"));
        return;
      }
      setDraftJobs((prev) =>
        upsertDraftJobInList(
          prev.filter((j) => j.job_id !== job.job_id),
          res.payload!.job,
          false
        )
      );
      void dispatchSignedCoworkerAction({
        client,
        vault,
        machineId: activeMachineId,
        action: ActionDismissCoworkerDraft,
        payload: { job_id: job.job_id },
        onRequestUnlock,
      });
    },
    [client, vault, activeMachineId, onRequestUnlock, setError, setDraftJobs, t]
  );

  const [subView, setSubView] = useState<CoworkersSubView>(initialSubView);
  const [perspective, setPerspective] = useState<WorkroomCenterPerspective>(initialPerspective);
  const [inspectedMemberId, setInspectedMemberId] = useState<string | null>(
    initialInspectedMemberId
  );

  const [selectedRosterKey, setSelectedRosterKey] = useState<string | null>(null);
  const [showNewWorkroomModal, setShowNewWorkroomModal] = useState(false);
  const [newWorkroomInitialMemberIds, setNewWorkroomInitialMemberIds] = useState<string[]>([]);
  const [showRecruitModal, setShowRecruitModal] = useState(false);

  // Mobile responsive drawers
  const [mobileLeftOpen, setMobileLeftOpen] = useState(false);
  const [mobileRightOpen, setMobileRightOpen] = useState(false);

  // Shared busy state for signed room/member lifecycle actions
  const [roomActionBusy, setRoomActionBusy] = useState<string | null>(null);

  // Mobile / standalone FileViewer & GitDiff modals
  const [inlineFileModal, setInlineFileModal] = useState<{
    projectPath: string;
    filePath?: string;
    highlightStart?: number;
    highlightEnd?: number;
  } | null>(null);
  const [inlineDiffModal, setInlineDiffModal] = useState<{
    projectPath: string;
  } | null>(null);

  const inspectedMember = useMemo(() => {
    if (!selectedWorkroom) return null;
    if (inspectedMemberId) {
      const found = selectedWorkroom.members.find((m) => m.coworker_id === inspectedMemberId);
      if (found) return found;
    }
    return selectedWorkroom.members[0] ?? null;
  }, [selectedWorkroom, inspectedMemberId]);

  const isMemberImmersive =
    machines.length > 0 &&
    subView === "workrooms" &&
    perspective === "member" &&
    Boolean(selectedWorkroom) &&
    Boolean(inspectedMember);

  const onMobileImmersiveChangeRef = useRef(onMobileImmersiveChange);
  onMobileImmersiveChangeRef.current = onMobileImmersiveChange;

  useEffect(() => {
    if (perspective === "member" && selectedWorkroom && selectedWorkroom.members.length === 0) {
      setPerspective("feed");
    }
  }, [perspective, selectedWorkroom]);

  useEffect(() => {
    onMobileImmersiveChange?.(isMemberImmersive);
  }, [isMemberImmersive, onMobileImmersiveChange]);

  useEffect(() => {
    return () => {
      onMobileImmersiveChangeRef.current?.(false);
    };
  }, []);

  const selectedRosterCoworker = useMemo(() => {
    if (!selectedRosterKey) return null;
    return coworkers.find((c) => coworkerCompositeKey(c) === selectedRosterKey) ?? null;
  }, [coworkers, selectedRosterKey]);

  const handleSelectWorkroom = useCallback(
    (roomId: string) => {
      selectWorkroom(roomId);
      setPerspective("feed");
      setInspectedMemberId(null);
      setMobileLeftOpen(false);
    },
    [selectWorkroom]
  );

  const handleInspectMember = useCallback((member: WorkroomMember) => {
    setInspectedMemberId(member.coworker_id);
    setPerspective("member");
    setMobileRightOpen(false);
  }, []);

  const openNewWorkroomModal = useCallback(() => {
    setNewWorkroomInitialMemberIds([]);
    setShowNewWorkroomModal(true);
    setMobileLeftOpen(false);
  }, []);

  const runRoomLifecycleAction = useCallback(
    async (key: string, action: string, payload: unknown): Promise<boolean> => {
      if (!activeMachineId) return false;
      setRoomActionBusy(key);
      setRoomActionErr("");
      const res = await dispatchSignedCoworkerAction<WorkroomActionResponse>({
        client,
        vault,
        machineId: activeMachineId,
        action,
        payload,
        onRequestUnlock,
      });
      setRoomActionBusy(null);
      if (res.locked) return false;
      if (!res.ok) {
        setRoomActionErr(res.error ?? t("coworkers.errActionFailed", { action }));
        return false;
      }
      if (res.payload?.workroom) {
        handleWorkroomUpdated(res.payload.workroom);
      }
      return true;
    },
    [activeMachineId, client, vault, onRequestUnlock, handleWorkroomUpdated, setRoomActionErr, t]
  );

  const handleBrowseWorkspaceMount = useCallback(
    (mount: WorkroomWorkspaceMount) => {
      if (!activeMachineId) return;
      const effectivePath = resolveEffectiveWorkspacePath(mount);
      if (!effectivePath) return;
      if (onBrowseWorkspace) {
        onBrowseWorkspace({ machineId: activeMachineId, mount, effectivePath });
      } else {
        setInlineFileModal({ projectPath: effectivePath });
      }
    },
    [activeMachineId, onBrowseWorkspace]
  );

  const handleOpenWorkspaceMountDiff = useCallback(
    (mount: WorkroomWorkspaceMount) => {
      if (!activeMachineId) return;
      const effectivePath = resolveEffectiveWorkspacePath(mount);
      if (!effectivePath) return;
      if (onOpenWorkspaceDiff) {
        onOpenWorkspaceDiff({ machineId: activeMachineId, mount, effectivePath });
      } else {
        setInlineDiffModal({ projectPath: effectivePath });
      }
    },
    [activeMachineId, onOpenWorkspaceDiff]
  );

  const handleOpenFeedFileLink = useCallback(
    (link: ParsedFileLink) => {
      if (!activeMachineId || !selectedWorkroom) return;
      const primary = getWorkroomPrimaryWorkspace(selectedWorkroom);
      const projectPath = resolveEffectiveWorkspacePath(primary);
      if (!projectPath) return;
      if (onOpenFileLink) {
        onOpenFileLink({
          machineId: activeMachineId,
          projectPath,
          projectName: primary?.label || selectedWorkroom.title,
          link,
        });
      } else {
        setInlineFileModal({
          projectPath,
          filePath: link.path,
          highlightStart: link.startLine,
          highlightEnd: link.endLine,
        });
      }
    },
    [activeMachineId, selectedWorkroom, onOpenFileLink]
  );

  // Empty state: no machines enrolled
  if (machines.length === 0) {
    return (
      <div
        data-testid="coworkers-no-machines"
        className="h-full min-h-0 flex items-center justify-center p-6"
      >
        <div className="max-w-md w-full rounded-2xl border border-line bg-surface p-6 text-center space-y-3">
          <div className="mx-auto h-10 w-10 rounded-xl border border-line bg-elevated flex items-center justify-center">
            <Users className="h-5 w-5 text-accent-text" />
          </div>
          <h1 className="text-base font-semibold text-fg">{t("coworkers.noMachinesTitle")}</h1>
          <p className="text-xs text-fg-muted leading-relaxed">
            {t("coworkers.noMachinesDesc")}
          </p>
        </div>
      </div>
    );
  }

  return (
    <div
      data-testid="coworkers-view"
      className="h-full min-h-0 flex flex-col bg-canvas text-fg overflow-hidden"
    >
      {/* Top Bar */}
      <header
        data-testid="coworkers-top-bar"
        className={`shrink-0 border-b border-line-subtle bg-surface-subtle px-2.5 sm:px-3 py-1.5 flex-nowrap items-center justify-between gap-1.5 ${
          isMemberImmersive ? "hidden lg:flex" : "flex"
        }`}
      >
        <div className="flex items-center gap-1.5 sm:gap-2.5 min-w-0">
          {subView === "workrooms" && (
            <button
              type="button"
              onClick={() => setMobileLeftOpen(true)}
              aria-label={t("coworkers.openWorkroomsDrawerAria")}
              data-testid="mobile-workrooms-drawer-btn"
              className="md:hidden h-8 w-8 shrink-0 inline-flex items-center justify-center rounded-lg border border-line bg-surface text-fg-secondary hover:bg-hover transition"
            >
              <Menu className="h-4 w-4" />
            </button>
          )}
          <Users className="hidden md:block h-4 w-4 text-accent-text shrink-0" />
          <h1 className="sr-only md:not-sr-only text-sm font-semibold text-fg truncate">
            {t("coworkers.title")}
          </h1>

          {/* Segmented Sub-View Switcher */}
          <div
            role="tablist"
            aria-label={t("coworkers.sectionsAria")}
            className="inline-flex items-center rounded-lg border border-line-subtle bg-canvas p-0.5 min-w-0"
          >
            <button
              type="button"
              role="tab"
              aria-selected={subView === "workrooms"}
              data-testid="coworkers-tab-workrooms"
              onClick={() => setSubView("workrooms")}
              className={`inline-flex items-center gap-1.5 whitespace-nowrap rounded-md px-2 sm:px-2.5 py-1 text-xs font-medium transition ${
                subView === "workrooms"
                  ? "bg-surface text-fg shadow-xs"
                  : "text-fg-muted hover:text-fg-secondary"
              }`}
            >
              <span>{t("coworkers.tab.workrooms")}</span>
              {needsBossCount > 0 && (
                <span
                  data-testid="coworkers-subview-needs-boss-badge"
                  className="tabular-nums rounded-full bg-warning-subtle px-1.5 py-0.25 text-[10px] font-semibold text-warning"
                >
                  {needsBossCount}
                </span>
              )}
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={subView === "roster"}
              data-testid="coworkers-tab-roster"
              onClick={() => setSubView("roster")}
              className={`inline-flex items-center gap-1.5 whitespace-nowrap rounded-md px-2 sm:px-2.5 py-1 text-xs font-medium transition ${
                subView === "roster"
                  ? "bg-surface text-fg shadow-xs"
                  : "text-fg-muted hover:text-fg-secondary"
              }`}
            >
              <span className="hidden sm:inline">{t("coworkers.tab.roster")}</span>
              <span className="sm:hidden">{t("coworkers.tab.rosterShort")}</span>
              {runningDraftCount > 0 && (
                <span className="inline-flex items-center gap-0.5 tabular-nums rounded-full bg-accent-subtle px-1.5 py-0.25 text-[10px] font-semibold text-accent-text">
                  <Loader2 className="h-2.5 w-2.5 animate-spin" />
                  {runningDraftCount}
                </span>
              )}
              {failedDraftCount > 0 && (
                <span
                  data-testid="roster-failed-draft-count"
                  className="tabular-nums rounded-full bg-danger-subtle px-1.5 py-0.25 text-[10px] font-semibold text-danger"
                >
                  {failedDraftCount}
                </span>
              )}
              {untrustedCoworkerCount > 0 && (
                <span className="tabular-nums rounded-full bg-warning-subtle px-1.5 py-0.25 text-[10px] font-semibold text-warning">
                  {untrustedCoworkerCount}
                </span>
              )}
            </button>
          </div>
        </div>

        {/* Right Actions */}
        <div className="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            onClick={() => void loadAll()}
            disabled={loading || !isOnline}
            title={t("coworkers.refreshTitle")}
            aria-label={t("coworkers.refreshAria")}
            className="h-7 w-7 inline-flex items-center justify-center rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 text-fg-secondary transition"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} />
          </button>

          {subView === "workrooms" ? (
            <button
              type="button"
              data-testid="btn-new-workroom"
              onClick={openNewWorkroomModal}
              disabled={writesDisabled}
              className="h-7 inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-2.5 text-xs font-medium text-accent-fg transition"
            >
              <Plus className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">{t("coworkers.newWorkroom")}</span>
              <span className="sm:hidden">{t("coworkers.newRoomShort")}</span>
            </button>
          ) : (
            <button
              type="button"
              data-testid="btn-recruit-coworker"
              onClick={() => setShowRecruitModal(true)}
              disabled={writesDisabled}
              className="h-7 inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-2.5 text-xs font-medium text-accent-fg transition"
            >
              <UserPlus className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">{t("coworkers.recruitCoworker")}</span>
              <span className="sm:hidden">{t("coworkers.recruit")}</span>
            </button>
          )}
        </div>
      </header>

      {/* Machine Status Banners */}
      {!isOnline && activeMachine && (
        <div
          role="status"
          data-testid="coworkers-offline-banner"
          className="shrink-0 flex items-center gap-2 border-b border-warning-line bg-warning-subtle px-3 py-2 text-xs text-warning"
        >
          <WifiOff className="h-3.5 w-3.5 shrink-0" />
          <span>
            {t("coworkers.offlineBannerBefore")}
            <strong className="font-semibold">{activeMachine.name}</strong>
            {t("coworkers.offlineBannerAfter")}
          </span>
        </div>
      )}

      {isOnline && isReadOnly && activeMachine && (
        <div
          role="status"
          data-testid="coworkers-readonly-banner"
          className="shrink-0 flex items-center gap-2 border-b border-warning-line bg-warning-subtle px-3 py-2 text-xs text-warning"
        >
          <ShieldAlert className="h-3.5 w-3.5 shrink-0" />
          <span>
            {t("coworkers.readOnlyBannerBefore")}
            <strong className="font-semibold">{activeMachine.name}</strong>
            {t("coworkers.readOnlyBannerAfter")}
          </span>
        </div>
      )}

      {error && (
        <div
          role="alert"
          className="shrink-0 flex items-center justify-between gap-2 border-b border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger"
        >
          <span>{error}</span>
          <button
            type="button"
            onClick={() => setError("")}
            className="text-danger hover:opacity-80"
            aria-label={t("coworkers.dismissErrorAria")}
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {completedDraftToast && (
        <div
          role="status"
          data-testid="coworker-draft-completed-toast"
          className="px-4 py-2 bg-success-subtle border-b border-success-line text-xs text-success flex items-center justify-between gap-2 shrink-0"
        >
          <div className="flex items-center gap-2 min-w-0">
            <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />
            <span className="truncate">
              {t("coworkers.draftReadyBefore")}
              <strong className="font-semibold">{completedDraftToast.name}</strong>
              {t("coworkers.draftReadyAfter")}
            </span>
          </div>
          <div className="flex items-center gap-2 shrink-0">
            <button
              type="button"
              onClick={() => {
                setSubView("roster");
                setSelectedRosterKey(coworkerCompositeKey(completedDraftToast));
                setCompletedDraftToast(null);
              }}
              className="rounded-md border border-success-line bg-surface px-2 py-0.5 text-[11px] font-medium text-fg hover:bg-hover transition"
            >
              {t("coworkers.viewProfile")}
            </button>
            <button
              type="button"
              onClick={() => setCompletedDraftToast(null)}
              aria-label={t("coworkers.dismissNotifAria")}
              className="text-success hover:opacity-80"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      )}

      {/* Main Content */}
      {subView === "roster" ? (
        <div className="flex-1 min-h-0 overflow-y-auto p-3 sm:p-4">
          <div className="max-w-6xl mx-auto">
            <TeamRosterPanel
              coworkers={coworkers}
              draftJobs={draftJobs}
              loading={loading}
              error={error || undefined}
              selectedCoworkerKey={selectedRosterKey}
              onSelectCoworker={(c) => setSelectedRosterKey(coworkerCompositeKey(c))}
              onRecruitClick={() => setShowRecruitModal(true)}
              onStartWorkroomWith={(c) => {
                setNewWorkroomInitialMemberIds([c.id]);
                setShowNewWorkroomModal(true);
              }}
              onCancelDraftJob={(jobId) => void handleCancelDraftJob(jobId)}
              onDismissDraftJob={(jobId) => void handleDismissDraftJob(jobId)}
              onRetryDraftJob={(job) => void handleRetryDraftJob(job)}
            />
          </div>
        </div>
      ) : (
        /* 3-Pane Workrooms Layout */
        <div className="flex-1 min-h-0 flex overflow-hidden relative">
          {/* Desktop Left Rail */}
          <aside
            aria-label={t("coworkers.workroomsRailAria")}
            data-testid="workrooms-left-rail"
            className={`hidden ${
              isMemberImmersive ? "lg:flex" : "md:flex"
            } flex-col w-68 shrink-0 border-r border-line-subtle bg-surface-subtle overflow-hidden`}
          >
            <WorkroomsListRail
              workrooms={workrooms}
              groupedWorkrooms={groupedWorkrooms}
              selectedWorkroomId={selectedWorkroomId}
              writesDisabled={writesDisabled}
              onSelectWorkroom={handleSelectWorkroom}
              onNewWorkroom={openNewWorkroomModal}
            />
          </aside>

          {/* Mobile Left Drawer */}
          {mobileLeftOpen && (
            <div className="md:hidden fixed inset-0 z-40 flex">
              <div
                className="fixed inset-0 bg-black/50"
                onClick={() => setMobileLeftOpen(false)}
                aria-hidden="true"
              />
              <aside
                aria-label={t("coworkers.workroomsDrawerAria")}
                className="relative z-10 w-72 max-w-[85vw] h-full bg-surface-subtle border-r border-line flex flex-col"
              >
                <div className="flex items-center justify-between px-3 py-2 border-b border-line-subtle">
                  <span className="text-xs font-semibold text-fg">
                    {t("coworkers.tab.workrooms")}
                  </span>
                  <button
                    type="button"
                    onClick={() => setMobileLeftOpen(false)}
                    aria-label={t("coworkers.closeWorkroomsDrawerAria")}
                    className="p-1 rounded-md text-fg-muted hover:text-fg"
                  >
                    <X className="h-4 w-4" />
                  </button>
                </div>
                <div className="flex-1 min-h-0 overflow-hidden">
                  <WorkroomsListRail
                    workrooms={workrooms}
                    groupedWorkrooms={groupedWorkrooms}
                    selectedWorkroomId={selectedWorkroomId}
                    writesDisabled={writesDisabled}
                    onSelectWorkroom={handleSelectWorkroom}
                    onNewWorkroom={openNewWorkroomModal}
                  />
                </div>
              </aside>
            </div>
          )}

          {/* Center Stage */}
          <main className="flex-1 min-w-0 min-h-0 flex flex-col h-full overflow-hidden bg-canvas">
            {!selectedWorkroom ? (
              <div className="flex-1 flex items-center justify-center p-6">
                <div className="max-w-sm text-center space-y-2.5">
                  <MessageSquare className="h-6 w-6 text-fg-muted mx-auto" />
                  <p className="text-sm font-medium text-fg">
                    {t("coworkers.selectWorkroomTitle")}
                  </p>
                  <p className="text-xs text-fg-muted">{t("coworkers.selectWorkroomDesc")}</p>
                  <button
                    type="button"
                    onClick={openNewWorkroomModal}
                    disabled={writesDisabled}
                    className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3 py-1.5 text-xs font-medium text-accent-fg transition"
                  >
                    <Plus className="h-3.5 w-3.5" />
                    <span>{t("coworkers.newWorkroom")}</span>
                  </button>
                </div>
              </div>
            ) : (
              <>
                <WorkroomStageHeader
                  client={client}
                  vault={vault}
                  machineId={activeMachineId}
                  workroom={selectedWorkroom}
                  perspective={perspective}
                  inspectedMember={inspectedMember}
                  writesDisabled={writesDisabled}
                  roomActionBusy={roomActionBusy}
                  roomActionErr={roomActionErr}
                  onSelectFeed={() => setPerspective("feed")}
                  onSelectMemberView={() => {
                    if (!inspectedMemberId && selectedWorkroom.members[0]) {
                      setInspectedMemberId(selectedWorkroom.members[0].coworker_id);
                    }
                    setPerspective("member");
                  }}
                  onOpenMobileRightRail={() => setMobileRightOpen(true)}
                  onRunLifecycleAction={runRoomLifecycleAction}
                  onWorkroomUpdated={handleWorkroomUpdated}
                  onRoomActionErr={setRoomActionErr}
                  onRequestUnlock={onRequestUnlock}
                  hideBarOnMobile={isMemberImmersive}
                />

                {/* Center Body: Room Feed OR Live Member View */}
                {perspective === "feed" ? (
                  <div className="flex-1 min-h-0 overflow-hidden p-2 sm:p-3">
                    {loadingRoom && messages.length === 0 ? (
                      <div className="h-full flex items-center justify-center text-xs text-fg-muted gap-2">
                        <Loader2 className="h-4 w-4 animate-spin" />
                        <span>{t("coworkers.loadingFeed")}</span>
                      </div>
                    ) : (
                      <div className="h-full overflow-hidden">
                        <RoomFeedPanel
                          client={client}
                          vault={vault}
                          machineId={activeMachineId}
                          workroom={selectedWorkroom}
                          messages={messages}
                          hasMore={hasMoreMessages}
                          loadingMore={loadingMoreMessages}
                          writesDisabled={writesDisabled}
                          onLoadMore={() => void handleLoadMoreMessages()}
                          onMessagePosted={handleMessagePosted}
                          onWorkroomUpdated={handleWorkroomUpdated}
                          onOpenFileLink={handleOpenFeedFileLink}
                          onRequestUnlock={onRequestUnlock}
                        />
                      </div>
                    )}
                  </div>
                ) : (
                  <WorkroomMemberView
                    client={client}
                    vault={vault}
                    activeMachine={activeMachine}
                    activeMachineId={activeMachineId}
                    isOnline={isOnline}
                    isReadOnly={isReadOnly}
                    writesDisabled={writesDisabled}
                    workroom={selectedWorkroom}
                    inspectedMember={inspectedMember}
                    roomActionBusy={roomActionBusy}
                    syncGeneration={syncGeneration}
                    onBackToFeed={() => setPerspective("feed")}
                    onSelectMemberId={setInspectedMemberId}
                    onRunLifecycleAction={runRoomLifecycleAction}
                    onMessagePosted={handleMessagePosted}
                    onReloadWorkroom={() => {
                      if (selectedWorkroomId) {
                        void loadWorkroomDetail(selectedWorkroomId);
                      }
                    }}
                    onRoomActionErr={setRoomActionErr}
                    onOpenFileLink={handleOpenFeedFileLink}
                    onBrowseWorkspaceMount={handleBrowseWorkspaceMount}
                    onOpenWorkspaceMountDiff={handleOpenWorkspaceMountDiff}
                    onRequestUnlock={onRequestUnlock}
                    onOpenMobileRightRail={() => setMobileRightOpen(true)}
                  />
                )}
              </>
            )}
          </main>

          {/* Desktop Right Rail */}
          {selectedWorkroom && (
            <aside
              aria-label={t("coworkers.rightRailAria")}
              data-testid="workrooms-right-rail"
              className="hidden lg:flex flex-col w-76 shrink-0 border-l border-line-subtle bg-surface-subtle overflow-y-auto p-2.5"
            >
              <WorkroomRightRail
                client={client}
                vault={vault}
                machineId={activeMachineId}
                workroom={selectedWorkroom}
                messages={messages}
                availableCoworkers={coworkers}
                onInspectMember={handleInspectMember}
                onWorkroomUpdated={handleWorkroomUpdated}
                onBrowseWorkspace={handleBrowseWorkspaceMount}
                onOpenWorkspaceDiff={handleOpenWorkspaceMountDiff}
                onRequestUnlock={onRequestUnlock}
              />
            </aside>
          )}

          {/* Mobile / Tablet Right Drawer */}
          {mobileRightOpen && selectedWorkroom && (
            <div className="lg:hidden fixed inset-0 z-40 flex justify-end">
              <div
                className="fixed inset-0 bg-black/50"
                onClick={() => setMobileRightOpen(false)}
                aria-hidden="true"
              />
              <aside
                aria-label={t("coworkers.rightDrawerAria")}
                className="relative z-10 w-80 max-w-[90vw] h-full bg-surface-subtle border-l border-line flex flex-col"
              >
                <div className="flex items-center justify-between px-3 py-2 border-b border-line-subtle">
                  <span className="text-xs font-semibold text-fg">
                    {t("coworkers.membersAndWorkspaces")}
                  </span>
                  <button
                    type="button"
                    onClick={() => setMobileRightOpen(false)}
                    aria-label={t("coworkers.closeInfoDrawerAria")}
                    className="p-1 rounded-md text-fg-muted hover:text-fg"
                  >
                    <X className="h-4 w-4" />
                  </button>
                </div>
                <div className="flex-1 overflow-y-auto p-2.5">
                  <WorkroomRightRail
                    client={client}
                    vault={vault}
                    machineId={activeMachineId}
                    workroom={selectedWorkroom}
                    messages={messages}
                    availableCoworkers={coworkers}
                    onInspectMember={handleInspectMember}
                    onWorkroomUpdated={handleWorkroomUpdated}
                    onBrowseWorkspace={handleBrowseWorkspaceMount}
                    onOpenWorkspaceDiff={handleOpenWorkspaceMountDiff}
                    onRequestUnlock={onRequestUnlock}
                  />
                </div>
              </aside>
            </div>
          )}
        </div>
      )}

      {/* Team Roster Profile Drawer */}
      {selectedRosterCoworker && activeMachineId && (
        <CoworkerProfileDrawer
          client={client}
          vault={vault}
          machineId={activeMachineId}
          coworker={selectedRosterCoworker}
          onClose={() => setSelectedRosterKey(null)}
          onUpdated={(detail: CoworkerDetail) => {
            setCoworkers((prev) =>
              prev.map((c) =>
                coworkerCompositeKey(c) === coworkerCompositeKey(detail.summary)
                  ? detail.summary
                  : c
              )
            );
          }}
          onDeleted={(coworkerId, scopeRoot) => {
            const removedKey = `${scopeRoot || ""}::${coworkerId}`;
            setCoworkers((prev) => prev.filter((c) => coworkerCompositeKey(c) !== removedKey));
            setSelectedRosterKey(null);
          }}
          onTrusted={(summary) => {
            setCoworkers((prev) =>
              prev.map((c) =>
                coworkerCompositeKey(c) === coworkerCompositeKey(summary) ? summary : c
              )
            );
          }}
          onRequestUnlock={onRequestUnlock}
        />
      )}

      {/* New Workroom Modal */}
      {showNewWorkroomModal && activeMachineId && (
        <NewWorkroomModal
          client={client}
          vault={vault}
          machineId={activeMachineId}
          coworkers={coworkers}
          initialMemberIds={newWorkroomInitialMemberIds}
          onClose={() => setShowNewWorkroomModal(false)}
          onCreated={(resp) => {
            setShowNewWorkroomModal(false);
            if (resp.workroom) {
              handleWorkroomCreated(resp);
              setSubView("workrooms");
              setPerspective("feed");
            }
          }}
          onRequestUnlock={onRequestUnlock}
        />
      )}

      {/* Recruit Coworker Modal */}
      {showRecruitModal && activeMachineId && (
        <RecruitCoworkerModal
          client={client}
          vault={vault}
          machineId={activeMachineId}
          templates={templates}
          onClose={() => setShowRecruitModal(false)}
          onDraftStarted={(job) => {
            setDraftJobs((prev) => upsertDraftJobInList(prev, job, false));
          }}
          onCreated={(detail) => {
            setShowRecruitModal(false);
            setCoworkers((prev) => {
              const key = coworkerCompositeKey(detail.summary);
              const exists = prev.some((c) => coworkerCompositeKey(c) === key);
              return exists
                ? prev.map((c) => (coworkerCompositeKey(c) === key ? detail.summary : c))
                : [detail.summary, ...prev];
            });
            setSubView("roster");
            setSelectedRosterKey(coworkerCompositeKey(detail.summary));
          }}
          onRequestUnlock={onRequestUnlock}
        />
      )}

      {/* Inline File Viewer & Git Diff Modals (used on mobile / when parent doesn't supply workbench callbacks) */}
      {inlineFileModal && activeMachineId && (
        <FileViewerModal
          client={client}
          machineId={activeMachineId}
          projectPath={inlineFileModal.projectPath}
          initialPath={inlineFileModal.filePath}
          highlightStart={inlineFileModal.highlightStart}
          highlightEnd={inlineFileModal.highlightEnd}
          onClose={() => setInlineFileModal(null)}
        />
      )}
      {inlineDiffModal && activeMachineId && (
        <GitDiffModal
          client={client}
          machineId={activeMachineId}
          projectPath={inlineDiffModal.projectPath}
          onClose={() => setInlineDiffModal(null)}
        />
      )}
    </div>
  );
}
