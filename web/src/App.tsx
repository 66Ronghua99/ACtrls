import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { FolderKanban, Inbox as InboxIcon, KeyRound, Languages, Lock, LogOut, Users, Workflow } from "lucide-react";
import {
  HydraClient,
  VaultKeyManager,
  type MachineSkillsStatusResponse,
  type SessionSummary,
} from "@hydra/protocol";
import { useTranslation } from "./i18n/index.js";
import { LoginView } from "./components/LoginView.js";
import { VaultUnlockModal } from "./components/VaultUnlockModal.js";
import { NewSessionModal } from "./components/NewSessionModal.js";
import { SettingsModal, type SettingsSection } from "./components/SettingsModal.js";
import { DesktopWorkbench } from "./components/DesktopWorkbench.js";
import { GlobalMachineSelector } from "./components/GlobalMachineSelector.js";
import { TaskApprovalToast, type TaskApprovalToastItem } from "./components/TaskApprovalToast.js";
import { EnrollMachineModal, type EnrollModalState } from "./components/EnrollMachineModal.js";
import { useFleetSync } from "./hooks/useFleetSync.js";
import {
  useTaskNotifications,
  type UseTaskNotificationsResult,
} from "./hooks/useTaskNotifications.js";
import {
  useCoworkerNotifications,
  type UseCoworkerNotificationsResult,
} from "./hooks/useCoworkerNotifications.js";
import { hasFleetUpdateAvailable } from "./utils/systemUpdates.js";
import { InboxView } from "./views/InboxView.js";
import { CoworkersView } from "./views/CoworkersView.js";
import { WorkspaceView } from "./views/WorkspaceView.js";
import { ProjectDetailView } from "./views/ProjectDetailView.js";
import { SessionChatView } from "./views/SessionChatView.js";
import { TasksView } from "./views/TasksView.js";
import {
  countUnreadByMachine,
  filterActionableInbox,
  filterPinnedSessions,
  sessionCompositeKey,
} from "./views/sorting.js";
import {
  closeProjectNav,
  closeSessionNav,
  initialNavState,
  openProjectNav,
  openSessionNav,
  parseNavFromHash,
  serializeNavToHash,
  toggleProjectExpandedNav,
  type ReturnTarget,
  type WorkspaceNavState,
} from "./views/workspaceState.js";

interface NewSessionDefaults {
  machineId?: string;
  projectPath?: string;
  agent?: string;
}

export interface SessionTeardownDeps {
  resetFleetSync: () => void;
  resetTaskNotifications: () => void;
  clearLocalSessionState: () => void;
  logout: () => Promise<void>;
  clearCachedSnapshot: () => Promise<void>;
  lockVault: (clearPersisted: boolean) => Promise<void>;
}

export async function executeSessionTeardown(
  deps: SessionTeardownDeps,
  opts: { callServerLogout: boolean; clearPersistedVault: boolean }
): Promise<void> {
  deps.resetFleetSync();
  deps.resetTaskNotifications();
  if (opts.callServerLogout) {
    try {
      await deps.logout();
    } catch {
      // proceed with local lock & logout
    }
    await deps.clearCachedSnapshot().catch(() => {});
    await deps.lockVault(opts.clearPersistedVault).catch(() => {});
    deps.resetFleetSync();
    deps.resetTaskNotifications();
  } else {
    void deps.clearCachedSnapshot().catch(() => {});
    void deps.lockVault(opts.clearPersistedVault).catch(() => {});
  }
  deps.clearLocalSessionState();
}

function useIsDesktop(): boolean {
  const [isDesktop, setIsDesktop] = useState<boolean>(() =>
    typeof window !== "undefined" ? window.matchMedia("(min-width: 1024px)").matches : false
  );

  useEffect(() => {
    if (typeof window === "undefined") return;
    const mq = window.matchMedia("(min-width: 1024px)");
    const update = () => setIsDesktop(mq.matches);
    update();
    mq.addEventListener("change", update);
    return () => mq.removeEventListener("change", update);
  }, []);

  return isDesktop;
}

export function App() {
  const { t, locale, setLocale } = useTranslation();
  const client = useMemo(() => new HydraClient(), []);
  const vault = useMemo(() => new VaultKeyManager(), []);
  const isDesktop = useIsDesktop();

  const [authMeta, setAuthMeta] = useState<{ vault_salt: string; owner_pubkey: string } | null>(
    null
  );
  const [checkedAuth, setCheckedAuth] = useState(false);
  const [unlocked, setUnlocked] = useState(false);
  const [showUnlock, setShowUnlock] = useState(false);
  const [settingsModalSection, setSettingsModalSection] = useState<SettingsSection | null>(null);
  const [releaseUpdateAvailable, setReleaseUpdateAvailable] = useState(false);
  const [skillsNeedsUpdateByMachine, setSkillsNeedsUpdateByMachine] = useState<
    Record<string, boolean>
  >({});
  const [enrollModal, setEnrollModal] = useState<EnrollModalState | null>(null);
  const [newSessionDefaults, setNewSessionDefaults] = useState<NewSessionDefaults | null>(null);
  const [createdSessionForDesktop, setCreatedSessionForDesktop] = useState<SessionSummary | null>(
    null
  );

  const [nav, setNav] = useState<WorkspaceNavState>(() =>
    typeof window !== "undefined" ? parseNavFromHash(window.location.hash) : initialNavState()
  );
  const [fallbackActiveSession, setFallbackActiveSession] = useState<SessionSummary | null>(null);
  const [coworkersMobileImmersive, setCoworkersMobileImmersive] = useState(false);
  const [bannerErr, setBannerErr] = useState("");
  const [externalOpenTasksSeq, setExternalOpenTasksSeq] = useState(0);

  const isDesktopRef = useRef(isDesktop);
  isDesktopRef.current = isDesktop;

  const navSectionRef = useRef(nav.section);
  navSectionRef.current = nav.section;

  const activeMachineIdRef = useRef<string | null>(null);
  const syncedActiveSessionRef = useRef<SessionSummary | null>(null);
  const taskNotificationsRef = useRef<UseTaskNotificationsResult | null>(null);
  const coworkerNotificationsRef = useRef<UseCoworkerNotificationsResult | null>(null);

  const mainScrollRef = useRef<HTMLDivElement | null>(null);
  const savedScrollTopRef = useRef<Record<string, number>>({});
  const prevMainViewKeyRef = useRef<string>("");
  const fromHistoryEventRef = useRef<boolean>(false);
  const prevStructuralKeyRef = useRef<string>("");

  const fleetSync = useFleetSync({
    client,
    authenticated: Boolean(authMeta),
    onMachinesPruned: (validIds) => {
      taskNotificationsRef.current?.pruneRemovedMachines(validIds);
      coworkerNotificationsRef.current?.pruneRemovedMachines(validIds);
    },
    onStreamMachineCaps: (machineId, caps) => {
      taskNotificationsRef.current?.syncStreamNeedsYou(machineId, caps?.tasks_needs_you);
    },
    onTaskNeedsYouEvent: (machineId, frame) => {
      if (machineId) {
        taskNotificationsRef.current?.scheduleMachineNeedsYouRefresh(machineId);
      }
      taskNotificationsRef.current?.handleLiveTaskNotification(frame);
    },
    onQueueCountUpdated: ({ machineId, agentType, sessionId, queuedPromptCount }) => {
      setFallbackActiveSession((prev) =>
        prev &&
        prev.machine_id === machineId &&
        prev.agent_type === agentType &&
        prev.session_id === sessionId &&
        (prev.queued_prompt_count ?? 0) !== queuedPromptCount
          ? { ...prev, queued_prompt_count: queuedPromptCount }
          : prev
      );
    },
    onSessionReboundApplied: (oldSessionKey, newSessionKey, nextSummary) => {
      setFallbackActiveSession((prev) =>
        prev && sessionCompositeKey(prev) === oldSessionKey ? nextSummary : prev
      );
      setNav((prev) =>
        prev.activeSessionKey === oldSessionKey ? { ...prev, activeSessionKey: newSessionKey } : prev
      );
    },
    onRefreshError: (message) => {
      setBannerErr(message);
    },
    onPinError: (message) => {
      setBannerErr(message);
    },
    onPinOptimistic: (session, pinned) => {
      setFallbackActiveSession((prev) =>
        prev &&
        prev.machine_id === session.machine_id &&
        prev.agent_type === session.agent_type &&
        prev.session_id === session.session_id
          ? { ...prev, pinned }
          : prev
      );
    },
    onCleanupBeforeResync: () => {
      taskNotificationsRef.current?.clearNeedsYouTimers();
    },
  });

  const {
    machines,
    machinesRef,
    sessionsByMachine,
    setSessionsByMachine,
    syncGeneration,
    reboundEvent,
    refreshAll,
    togglePin,
    handleSessionChanged,
    handleSessionRebound,
    reset: resetFleetSync,
  } = fleetSync;

  // Sync mobile navigation state to URL hash using pushState for structural view transitions
  // (so Android hardware Back steps cleanly out of chat -> project -> workspace).
  useEffect(() => {
    if (typeof window === "undefined" || isDesktop) return;
    const nextHash = serializeNavToHash(nav);
    const structuralKey = [
      nav.section,
      nav.focusedProject ? `${nav.focusedProject.machineId}:${nav.focusedProject.projectId}` : "",
      nav.activeSessionKey ?? "",
    ].join("|");

    if (fromHistoryEventRef.current) {
      fromHistoryEventRef.current = false;
      prevStructuralKeyRef.current = structuralKey;
      return;
    }

    const isInitial = prevStructuralKeyRef.current === "";
    const isStructuralChange = !isInitial && prevStructuralKeyRef.current !== structuralKey;
    prevStructuralKeyRef.current = structuralKey;

    if (window.location.hash !== nextHash) {
      if (isStructuralChange) {
        window.history.pushState(null, "", nextHash);
      } else {
        window.history.replaceState(null, "", nextHash);
      }
    }
  }, [nav, isDesktop]);

  useEffect(() => {
    if (typeof window === "undefined" || isDesktop) return;
    const onHistoryNav = () => {
      fromHistoryEventRef.current = true;
      setNav(parseNavFromHash(window.location.hash));
    };
    window.addEventListener("popstate", onHistoryNav);
    window.addEventListener("hashchange", onHistoryNav);
    return () => {
      window.removeEventListener("popstate", onHistoryNav);
      window.removeEventListener("hashchange", onHistoryNav);
    };
  }, [isDesktop]);

  const clearLocalSessionState = useCallback(() => {
    setUnlocked(false);
    setShowUnlock(false);
    setSettingsModalSection(null);
    setReleaseUpdateAvailable(false);
    setEnrollModal(null);
    setNewSessionDefaults(null);
    setFallbackActiveSession(null);
    setCoworkersMobileImmersive(false);
    setCreatedSessionForDesktop(null);
    setNav(initialNavState());
    setBannerErr("");
    setAuthMeta(null);
  }, []);

  const teardownSession = useCallback(
    async (opts: { callServerLogout: boolean; clearPersistedVault: boolean }) => {
      await executeSessionTeardown(
        {
          resetFleetSync,
          resetTaskNotifications: () => {
            taskNotificationsRef.current?.reset();
            coworkerNotificationsRef.current?.reset();
          },
          clearLocalSessionState,
          logout: () => client.logout(),
          clearCachedSnapshot: () => client.clearCachedSnapshot(),
          lockVault: (clearPersisted) => vault.lock(clearPersisted),
        },
        opts
      );
    },
    [client, vault, resetFleetSync, clearLocalSessionState]
  );

  const handleUnauthorized = useCallback(() => {
    void teardownSession({ callServerLogout: false, clearPersistedVault: false });
  }, [teardownSession]);

  useEffect(() => {
    client.setOnUnauthorized(handleUnauthorized);
    return () => {
      client.setOnUnauthorized(undefined);
    };
  }, [client, handleUnauthorized]);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const me = await client.me();
        if (cancelled) return;
        setAuthMeta(me);
        if (me) {
          const loaded = await vault.tryLoadPersisted(me.owner_pubkey).catch(() => false);
          if (!cancelled) setUnlocked(loaded);
        }
      } catch {
        if (!cancelled) setAuthMeta(null);
      } finally {
        if (!cancelled) setCheckedAuth(true);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [client, vault]);

  const allSessions = useMemo(
    () => Object.values(sessionsByMachine).flat(),
    [sessionsByMachine]
  );

  const activeMachine = useMemo(() => {
    if (machines.length === 0) return null;
    if (nav.selectedMachineId) {
      const found = machines.find((m) => m.machine_id === nav.selectedMachineId);
      if (found) return found;
    }
    return machines.find((m) => m.online) ?? machines[0];
  }, [machines, nav.selectedMachineId]);

  const activeMachineId = activeMachine?.machine_id ?? null;
  activeMachineIdRef.current = activeMachineId;

  const taskNotifications = useTaskNotifications({
    client,
    authenticated: Boolean(authMeta),
    activeMachineId,
    activeMachineOnline: Boolean(activeMachine?.online),
    syncGeneration,
    getMachineName: (mid) => machinesRef.current.find((m) => m.machine_id === mid)?.name,
    getToastContext: () => ({
      activeMachineId: activeMachineIdRef.current,
      isDesktop: isDesktopRef.current,
      mobileNavSection: navSectionRef.current,
      hasMobileActiveSession: Boolean(syncedActiveSessionRef.current),
    }),
  });
  taskNotificationsRef.current = taskNotifications;

  const {
    tasksNeedsYouByMachine,
    approvalToasts,
    handleTasksNeedsYouCountChange,
    dismissApprovalToast,
    setDesktopTasksVisible: handleDesktopTasksVisibleChange,
  } = taskNotifications;

  const activeTasksNeedsYouCount = activeMachineId
    ? (tasksNeedsYouByMachine[activeMachineId] ?? 0)
    : 0;

  const coworkerNotifications = useCoworkerNotifications({
    client,
    authenticated: Boolean(authMeta),
    activeMachineId,
    activeMachineOnline: Boolean(activeMachine?.online),
    syncGeneration,
  });
  coworkerNotificationsRef.current = coworkerNotifications;

  const {
    coworkersNeedsBossByMachine,
    handleCoworkersNeedsBossCountChange,
  } = coworkerNotifications;

  const activeCoworkersNeedsBossCount = activeMachineId
    ? (coworkersNeedsBossByMachine[activeMachineId] ?? 0)
    : 0;

  const machineSessions = useMemo(
    () => (activeMachineId ? sessionsByMachine[activeMachineId] ?? [] : []),
    [sessionsByMachine, activeMachineId]
  );

  const unreadByMachine = useMemo(() => countUnreadByMachine(allSessions), [allSessions]);

  const actionableCount = useMemo(
    () => filterActionableInbox(machineSessions).length,
    [machineSessions]
  );

  const pinnedSessions = useMemo(
    () => filterPinnedSessions(machineSessions),
    [machineSessions]
  );

  const handleActiveTasksNeedsYouCountChange = useCallback(
    (count: number) => {
      if (activeMachineId) {
        handleTasksNeedsYouCountChange(activeMachineId, count);
      }
    },
    [activeMachineId, handleTasksNeedsYouCountChange]
  );

  useEffect(() => {
    if (!authMeta || !activeMachineId || !activeMachine?.online) return;
    let cancelled = false;
    void client
      .rpc<MachineSkillsStatusResponse>(activeMachineId, "get_machine_skills_status", {})
      .then((resp) => {
        if (cancelled || resp.error || !resp.payload) return;
        setSkillsNeedsUpdateByMachine((prev) => ({
          ...prev,
          [activeMachineId]: Boolean(resp.payload?.needs_update),
        }));
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [authMeta, client, activeMachineId, activeMachine?.online, syncGeneration]);

  const activeMachineSkillsNeedsUpdate = activeMachineId
    ? Boolean(skillsNeedsUpdateByMachine[activeMachineId])
    : false;

  // Background Release update poll: once on authenticated load and every 30 minutes.
  // Fails silently on network/GitHub errors without nagging the user.
  useEffect(() => {
    if (!authMeta) {
      setReleaseUpdateAvailable(false);
      return;
    }
    let cancelled = false;
    let activeAbort: AbortController | null = null;

    const checkRelease = () => {
      activeAbort?.abort();
      const ctrl = new AbortController();
      activeAbort = ctrl;
      void client
        .getSystemUpdates("release", false, ctrl.signal)
        .then((resp) => {
          if (cancelled || ctrl.signal.aborted) return;
          setReleaseUpdateAvailable(hasFleetUpdateAvailable(resp));
        })
        .catch(() => {
          // Fail silently on transient network or GitHub API errors
        });
    };

    checkRelease();
    const timer = setInterval(checkRelease, 30 * 60 * 1000);
    return () => {
      cancelled = true;
      clearInterval(timer);
      activeAbort?.abort();
    };
  }, [authMeta, client]);

  const openSettings = useCallback(
    (section?: SettingsSection) => {
      if (section) {
        setSettingsModalSection(section);
        return;
      }
      if (releaseUpdateAvailable && (!activeMachine || !activeMachineSkillsNeedsUpdate)) {
        setSettingsModalSection("system_updates");
        return;
      }
      setSettingsModalSection("machine_skills");
    },
    [releaseUpdateAvailable, activeMachine, activeMachineSkillsNeedsUpdate]
  );

  const handleSelectMachine = useCallback((id: string) => {
    setNav((prev) => ({
      ...prev,
      selectedMachineId: id,
      focusedProject:
        prev.focusedProject && prev.focusedProject.machineId !== id
          ? null
          : prev.focusedProject,
    }));
  }, []);

  const syncedActiveSession = useMemo(() => {
    if (!nav.activeSessionKey) return null;
    const match = allSessions.find((s) => sessionCompositeKey(s) === nav.activeSessionKey);
    if (match) return match;
    if (fallbackActiveSession && sessionCompositeKey(fallbackActiveSession) === nav.activeSessionKey) {
      return fallbackActiveSession;
    }
    return null;
  }, [allSessions, nav.activeSessionKey, fallbackActiveSession]);
  syncedActiveSessionRef.current = syncedActiveSession;

  // Preserve & restore scroll positions on mobile when navigating between lists and SessionChatView.
  const currentMainViewKey = syncedActiveSession
    ? `chat:${nav.activeSessionKey}`
    : nav.section === "inbox"
      ? `inbox:${activeMachineId ?? "default"}`
      : nav.section === "tasks"
        ? `tasks:${activeMachineId ?? "default"}`
        : nav.section === "coworkers"
          ? `coworkers:${activeMachineId ?? "default"}`
          : nav.focusedProject
          ? `project:${nav.focusedProject.machineId}:${nav.focusedProject.projectId}`
          : `workspace:${activeMachineId ?? "default"}`;

  const saveCurrentScroll = useCallback(() => {
    const el = mainScrollRef.current;
    if (el && prevMainViewKeyRef.current && !prevMainViewKeyRef.current.startsWith("chat:")) {
      savedScrollTopRef.current[prevMainViewKeyRef.current] = el.scrollTop;
    }
  }, []);

  const handleViewToastTasks = useCallback(
    (toast: TaskApprovalToastItem) => {
      dismissApprovalToast(toast.id);
      if (isDesktopRef.current) {
        handleSelectMachine(toast.machineId);
        setExternalOpenTasksSeq((n) => n + 1);
      } else {
        saveCurrentScroll();
        setFallbackActiveSession(null);
        setNav((prev) => ({
          ...prev,
          selectedMachineId: toast.machineId,
          focusedProject:
            prev.focusedProject && prev.focusedProject.machineId !== toast.machineId
              ? null
              : prev.focusedProject,
          activeSessionKey: null,
          section: "tasks",
        }));
      }
    },
    [dismissApprovalToast, handleSelectMachine, saveCurrentScroll]
  );

  useEffect(() => {
    if (isDesktop) return;
    prevMainViewKeyRef.current = currentMainViewKey;
    const el = mainScrollRef.current;
    if (!el || currentMainViewKey.startsWith("chat:")) return;
    const saved = savedScrollTopRef.current[currentMainViewKey] ?? 0;
    requestAnimationFrame(() => {
      if (mainScrollRef.current) {
        mainScrollRef.current.scrollTop = saved;
      }
    });
  }, [currentMainViewKey, isDesktop]);

  const handleSelectSession = useCallback(
    (s: SessionSummary, source: ReturnTarget) => {
      saveCurrentScroll();
      setFallbackActiveSession(s);
      setNav((prev) => openSessionNav(prev, s, source));
    },
    [saveCurrentScroll]
  );

  const handleBackFromSession = useCallback(() => {
    setNav((prev) => closeSessionNav(prev));
  }, []);

  const handleLoggedIn = async (meta: { vault_salt: string; owner_pubkey: string }) => {
    setBannerErr("");
    setAuthMeta(meta);
    const loaded = await vault.tryLoadPersisted(meta.owner_pubkey).catch(() => false);
    setUnlocked(loaded);
  };

  const handleLogout = useCallback(async () => {
    await teardownSession({ callServerLogout: true, clearPersistedVault: true });
  }, [teardownSession]);

  const toggleMachineMode = async (machineId: string, nextMode: "control" | "readonly") => {
    if (!vault.isUnlocked()) {
      setShowUnlock(true);
      return;
    }
    setBannerErr("");
    try {
      const signed = await vault.signWriteEnvelope(machineId, "set_machine_mode", {
        mode: nextMode,
      });
      const resp = await client.rpc(machineId, "set_machine_mode", signed);
      if (resp.error) {
        setBannerErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      await refreshAll();
    } catch (e) {
      setBannerErr(e instanceof Error ? e.message : t("app.failedSwitchMode"));
    }
  };

  const handleTogglePin = useCallback(
    async (session: SessionSummary) => {
      setBannerErr("");
      await togglePin(session);
    },
    [togglePin]
  );

  const handleDismissError = useCallback(
    async (session: SessionSummary): Promise<string | null> => {
      setBannerErr("");
      const prevStatus = session.status;
      const prevLastError = session.last_error;
      const prevLastErrorAt = session.last_error_at;

      const clearErrorFields = (item: SessionSummary): SessionSummary =>
        item.status === "error"
          ? { ...item, status: "idle", last_error: undefined, last_error_at: undefined }
          : item;

      setSessionsByMachine((prev) => {
        const list = prev[session.machine_id];
        if (!list) return prev;
        return {
          ...prev,
          [session.machine_id]: list.map((item) =>
            item.agent_type === session.agent_type && item.session_id === session.session_id
              ? clearErrorFields(item)
              : item
          ),
        };
      });
      setFallbackActiveSession((prev) =>
        prev &&
        prev.machine_id === session.machine_id &&
        prev.agent_type === session.agent_type &&
        prev.session_id === session.session_id
          ? clearErrorFields(prev)
          : prev
      );

      const revertOnError = (msg: string): string => {
        const restore = (item: SessionSummary): SessionSummary =>
          item.status === "idle"
            ? {
                ...item,
                status: prevStatus,
                last_error: prevLastError,
                last_error_at: prevLastErrorAt,
              }
            : item;
        setSessionsByMachine((prev) => {
          const list = prev[session.machine_id];
          if (!list) return prev;
          return {
            ...prev,
            [session.machine_id]: list.map((item) =>
              item.agent_type === session.agent_type && item.session_id === session.session_id
                ? restore(item)
                : item
            ),
          };
        });
        setFallbackActiveSession((prev) =>
          prev &&
          prev.machine_id === session.machine_id &&
          prev.agent_type === session.agent_type &&
          prev.session_id === session.session_id
            ? restore(prev)
            : prev
        );
        setBannerErr(msg);
        return msg;
      };

      try {
        const resp = await client.dismissError(
          session.machine_id,
          session.agent_type,
          session.session_id
        );
        if (resp.error) {
          return revertOnError(`${resp.error.code}: ${resp.error.message}`);
        }
        return null;
      } catch (e) {
        return revertOnError(e instanceof Error ? e.message : t("app.failedDismissError"));
      }
    },
    [client, t]
  );

  const openAddMachine = async () => {
    setBannerErr("");
    try {
      const res = await client.createPairingToken();
      setEnrollModal({
        command: res.enroll_command,
        fingerprint: res.owner_fingerprint,
        expiresAt: res.expires_at,
      });
    } catch (e) {
      setBannerErr(e instanceof Error ? e.message : t("app.failedPairingToken"));
    }
  };

  const toggleUnlock = () => {
    if (unlocked) {
      void vault
        .lock(true)
        .catch(() => {})
        .then(() => setUnlocked(false));
    } else {
      setShowUnlock(true);
    }
  };

  if (!checkedAuth) {
    return (
      <div className="h-dvh flex items-center justify-center bg-canvas text-xs text-fg-muted">
        {t("common.loading")}
      </div>
    );
  }
  if (!authMeta) {
    return <LoginView client={client} onLoggedIn={(m) => void handleLoggedIn(m)} />;
  }

  const focusedMachineObj = nav.focusedProject
    ? machines.find((m) => m.machine_id === nav.focusedProject?.machineId) ?? null
    : null;
  const onlineCount = machines.filter((m) => m.online).length;
  const hideMobileChrome =
    Boolean(syncedActiveSession) || (nav.section === "coworkers" && coworkersMobileImmersive);

  return (
    <>
      {isDesktop ? (
        /* Desktop (>= 1024px): Global Header + Orca / VS Code 3-zone Workbench */
        <DesktopWorkbench
          client={client}
          vault={vault}
          machines={machines}
          sessions={allSessions}
          actionableCount={actionableCount}
          selectedMachineId={activeMachineId}
          expandedProjectIds={nav.expandedProjectIds}
          unlocked={unlocked}
          bannerErr={bannerErr}
          onDismissBannerErr={() => setBannerErr("")}
          onSelectMachine={handleSelectMachine}
          onToggleExpandProject={(mId, pId) =>
            setNav((prev) => toggleProjectExpandedNav(prev, mId, pId))
          }
          onTogglePin={(s) => void handleTogglePin(s)}
          onDismissError={handleDismissError}
          onToggleMode={(id, mode) => void toggleMachineMode(id, mode)}
          onOpenAddMachine={() => void openAddMachine()}
          onOpenSettings={openSettings}
          skillsNeedsUpdate={activeMachineSkillsNeedsUpdate}
          releaseUpdateAvailable={releaseUpdateAvailable}
          onOpenNewSession={(opts) => setNewSessionDefaults(opts ?? {})}
          onToggleUnlock={toggleUnlock}
          onRequestUnlock={() => setShowUnlock(true)}
          onLogout={() => void handleLogout()}
          onSessionChanged={handleSessionChanged}
          onSessionRebound={handleSessionRebound}
          reboundEvent={reboundEvent}
          syncGeneration={syncGeneration}
          externalOpenSession={createdSessionForDesktop}
          onConsumeExternalOpenSession={() => setCreatedSessionForDesktop(null)}
          tasksNeedsYouCount={activeTasksNeedsYouCount}
          tasksNeedsYouByMachine={tasksNeedsYouByMachine}
          onTasksNeedsYouCountChange={handleTasksNeedsYouCountChange}
          onTasksVisibleChange={handleDesktopTasksVisibleChange}
          externalOpenTasksSeq={externalOpenTasksSeq}
          coworkersNeedsBossCount={activeCoworkersNeedsBossCount}
          onCoworkersNeedsBossCountChange={handleCoworkersNeedsBossCountChange}
        />
      ) : (
        /* Mobile (< 1024px): Global Header + Standalone Full-Screen Pages */
        <div className="h-dvh flex flex-col bg-canvas text-fg overflow-hidden">
          {!hideMobileChrome && (
            <header
              data-testid="mobile-global-header"
              className="h-12 shrink-0 border-b border-line-subtle bg-surface-subtle px-2.5 sm:px-3 flex items-center justify-between gap-1.5 sm:gap-2 z-30"
            >
              <div className="flex items-center gap-1.5 sm:gap-2 min-w-0 flex-1">
                <div className="flex items-center gap-1.5 shrink-0">
                  <span
                    className={`h-2 w-2 rounded-full shrink-0 ${
                      onlineCount > 0 ? "bg-success-solid" : "bg-fg-faint"
                    }`}
                  />
                  <span className="text-[13px] font-semibold tracking-tight text-fg">
                    Hydra
                  </span>
                </div>
                <span className="h-4 w-px bg-line shrink-0" aria-hidden="true" />
                <GlobalMachineSelector
                  machines={machines}
                  activeMachine={activeMachine}
                  unreadByMachine={unreadByMachine}
                  tasksNeedsYouByMachine={tasksNeedsYouByMachine}
                  onSelectMachine={handleSelectMachine}
                  onToggleMode={(id, mode) => void toggleMachineMode(id, mode)}
                  onOpenAddMachine={() => void openAddMachine()}
                  onOpenSettings={() => openSettings()}
                  skillsNeedsUpdate={activeMachineSkillsNeedsUpdate}
                  releaseUpdateAvailable={releaseUpdateAvailable}
                  compact
                />
              </div>
              <div className="flex items-center gap-1 sm:gap-1.5 shrink-0">
                <button
                  type="button"
                  data-testid="mobile-header-locale-toggle"
                  onClick={() => setLocale(locale === "en" ? "zh-CN" : "en")}
                  aria-label={t("locale.toggleAria")}
                  title={t("locale.switchTo", {
                    lang: locale === "en" ? "简体中文" : "English",
                  })}
                  className="h-7 sm:h-8 inline-flex items-center justify-center gap-1 rounded-lg border border-line px-1.5 sm:px-2 text-[11px] font-medium text-fg-muted hover:bg-hover hover:text-fg transition"
                >
                  <Languages className="h-3.5 w-3.5" />
                  <span>{locale === "en" ? "EN" : "中"}</span>
                </button>
                <button
                  type="button"
                  onClick={toggleUnlock}
                  aria-label={unlocked ? t("nav.signingKeyUnlocked") : t("nav.unlockSigningKey")}
                  title={unlocked ? t("nav.signingKeyUnlocked") : t("nav.unlockSigningKey")}
                  className={`h-7 sm:h-8 inline-flex items-center justify-center gap-1 rounded-lg border px-1.5 sm:px-2.5 text-[11px] font-medium transition ${
                    unlocked
                      ? "border-success-line bg-success-subtle text-success"
                      : "border-warning-line bg-warning-subtle text-warning"
                  }`}
                >
                  {unlocked ? <KeyRound className="h-3.5 w-3.5" /> : <Lock className="h-3.5 w-3.5" />}
                  <span className="hidden sm:inline">
                    {unlocked ? t("nav.unlocked") : t("nav.unlock")}
                  </span>
                </button>
                <button
                  type="button"
                  onClick={() => void handleLogout()}
                  aria-label={t("nav.logout")}
                  className="h-7 w-7 sm:h-8 sm:w-8 inline-flex items-center justify-center rounded-lg border border-line text-fg-muted hover:bg-hover hover:text-fg transition"
                >
                  <LogOut className="h-3.5 w-3.5" />
                </button>
              </div>
            </header>
          )}

          {bannerErr && (
            <div role="alert" className="shrink-0 px-3 pt-2.5">
              <div className="max-w-3xl mx-auto rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger flex items-center justify-between gap-2">
                <span className="font-mono break-all">{bannerErr}</span>
                <button
                  type="button"
                  onClick={() => setBannerErr("")}
                  className="text-[11px] text-danger hover:text-fg shrink-0 transition"
                >
                  {t("common.dismiss")}
                </button>
              </div>
            </div>
          )}

          {syncedActiveSession ? (
            <div className="flex-1 min-h-0 flex flex-col overflow-hidden">
              <SessionChatView
                client={client}
                vault={vault}
                session={syncedActiveSession}
                machine={
                  machines.find((m) => m.machine_id === syncedActiveSession.machine_id) ?? null
                }
                pinnedSessions={pinnedSessions}
                onBack={handleBackFromSession}
                onSelectSession={(s) => handleSelectSession(s, nav.returnTo)}
                onTogglePin={(s) => void handleTogglePin(s)}
                onDismissError={handleDismissError}
                onRequestUnlock={() => setShowUnlock(true)}
                onSessionChanged={handleSessionChanged}
                onSessionRebound={handleSessionRebound}
                syncGeneration={syncGeneration}
              />
            </div>
          ) : (
            <main
              ref={mainScrollRef}
              className={`flex-1 min-h-0 ${
                nav.section === "tasks" || nav.section === "coworkers"
                  ? "flex flex-col overflow-hidden"
                  : "overflow-y-auto"
              }`}
            >
              {nav.section === "inbox" ? (
                <InboxView
                  machines={machines}
                  sessions={machineSessions}
                  activeSessionKey={nav.activeSessionKey}
                  onSelectSession={(s) => handleSelectSession(s, "inbox")}
                  onTogglePin={(s) => void handleTogglePin(s)}
                  onDismissError={handleDismissError}
                />
              ) : nav.section === "tasks" ? (
                <TasksView
                  key={activeMachineId ?? "none"}
                  client={client}
                  vault={vault}
                  machines={machines}
                  selectedMachineId={activeMachineId}
                  onRequestUnlock={() => setShowUnlock(true)}
                  onNeedsYouCountChange={handleActiveTasksNeedsYouCountChange}
                  onOpenMachineSettings={() => openSettings("machine_skills")}
                  skillsNeedsUpdate={activeMachineSkillsNeedsUpdate}
                  onOpenBotSession={(opts) => {
                    const sKey = `${opts.machineId}:${opts.agentType}:${opts.sessionId}`;
                    const existing = allSessions.find((s) => sessionCompositeKey(s) === sKey);
                    const target: SessionSummary = existing ?? {
                      machine_id: opts.machineId,
                      agent_type: opts.agentType,
                      project_id: opts.projectPath || "bot-task",
                      project_name:
                        opts.projectPath.split("/").filter(Boolean).pop() || "Bot Task",
                      project_path: opts.projectPath,
                      is_git_repo: true,
                      session_id: opts.sessionId,
                      title: opts.title,
                      status: opts.status ?? "idle",
                      control_mode: "managed",
                      is_automated: true,
                      is_bot: true,
                      last_content_seq: 0,
                      last_read_seq: 0,
                      has_unread: false,
                      watched: false,
                      last_completed_at: Math.floor(Date.now() / 1000),
                    };
                    setFallbackActiveSession(target);
                    handleSelectSession(target, "tasks");
                  }}
                />
              ) : nav.section === "coworkers" ? (
                <CoworkersView
                  key={activeMachineId ?? "none"}
                  client={client}
                  vault={vault}
                  machines={machines}
                  selectedMachineId={activeMachineId}
                  onRequestUnlock={() => setShowUnlock(true)}
                  onNeedsBossCountChange={handleCoworkersNeedsBossCountChange}
                  onMobileImmersiveChange={setCoworkersMobileImmersive}
                  syncGeneration={syncGeneration}
                />
              ) : nav.focusedProject ? (
                <ProjectDetailView
                  machine={focusedMachineObj}
                  sessions={allSessions}
                  machineId={nav.focusedProject.machineId}
                  projectId={nav.focusedProject.projectId}
                  agentFilter={nav.agentFilter}
                  showAutomated={nav.showAutomated}
                  activeSessionKey={nav.activeSessionKey}
                  onBack={() => {
                    saveCurrentScroll();
                    setNav((prev) => closeProjectNav(prev));
                  }}
                  onChangeAgentFilter={(agent) =>
                    setNav((prev) => ({ ...prev, agentFilter: agent }))
                  }
                  onToggleShowAutomated={() =>
                    setNav((prev) => ({ ...prev, showAutomated: !prev.showAutomated }))
                  }
                  onSelectSession={(s) => handleSelectSession(s, "project")}
                  onTogglePin={(s) => void handleTogglePin(s)}
                  onOpenNewSession={(opts) => setNewSessionDefaults(opts)}
                />
              ) : (
                <WorkspaceView
                  machines={machines}
                  sessions={machineSessions}
                  selectedMachineId={activeMachineId}
                  expandedProjectIds={nav.expandedProjectIds}
                  activeSessionKey={nav.activeSessionKey}
                  onToggleExpandProject={(mId, pId) =>
                    setNav((prev) => toggleProjectExpandedNav(prev, mId, pId))
                  }
                  onOpenProjectHistory={(mId, pId) => {
                    saveCurrentScroll();
                    setNav((prev) => openProjectNav(prev, mId, pId));
                  }}
                  onSelectSession={(s) => handleSelectSession(s, "workspace")}
                  onTogglePin={(s) => void handleTogglePin(s)}
                  onOpenAddMachine={() => void openAddMachine()}
                  onOpenNewSession={(opts) => setNewSessionDefaults(opts ?? {})}
                />
              )}
            </main>
          )}

          {!hideMobileChrome && (
            <nav
              data-testid="mobile-bottom-nav"
              aria-label={t("nav.primary")}
              className="shrink-0 relative z-30 border-t border-line-subtle bg-surface-subtle/95 backdrop-blur safe-nav-pb"
            >
              <div className="grid grid-cols-4 px-2 pt-1.5">
                <button
                  type="button"
                  data-testid="mobile-nav-inbox"
                  onClick={() => {
                    saveCurrentScroll();
                    setNav((prev) => ({ ...prev, section: "inbox" }));
                  }}
                  className={`h-11 flex flex-col items-center justify-center gap-0.5 rounded-lg text-[11px] font-medium transition ${
                    nav.section === "inbox" ? "text-fg" : "text-fg-muted"
                  }`}
                >
                  <span className="relative">
                    <InboxIcon className="h-4 w-4" />
                    {actionableCount > 0 && (
                      <span className="absolute -top-1.5 -right-3 min-w-[16px] h-4 rounded-full bg-success-solid px-1 text-[9.5px] font-bold text-fg dark:text-canvas flex items-center justify-center tabular-nums">
                        {actionableCount > 99 ? "99+" : actionableCount}
                      </span>
                    )}
                  </span>
                  <span>{t("nav.inbox")}</span>
                </button>
                <button
                  type="button"
                  data-testid="mobile-nav-workspace"
                  onClick={() => {
                    saveCurrentScroll();
                    setNav((prev) => ({ ...prev, section: "workspace" }));
                  }}
                  className={`h-11 flex flex-col items-center justify-center gap-0.5 rounded-lg text-[11px] font-medium transition ${
                    nav.section === "workspace" ? "text-fg" : "text-fg-muted"
                  }`}
                >
                  <FolderKanban className="h-4 w-4" />
                  <span>{t("nav.workspace")}</span>
                </button>
                <button
                  type="button"
                  data-testid="mobile-nav-tasks"
                  onClick={() => {
                    saveCurrentScroll();
                    setNav((prev) => ({ ...prev, section: "tasks" }));
                  }}
                  className={`h-11 flex flex-col items-center justify-center gap-0.5 rounded-lg text-[11px] font-medium transition ${
                    nav.section === "tasks" ? "text-fg" : "text-fg-muted"
                  }`}
                >
                  <span className="relative">
                    <Workflow className="h-4 w-4" />
                    {activeTasksNeedsYouCount > 0 && (
                      <span className="absolute -top-1.5 -right-3 min-w-[16px] h-4 rounded-full bg-warning-solid px-1 text-[9.5px] font-bold text-fg dark:text-canvas flex items-center justify-center tabular-nums">
                        {activeTasksNeedsYouCount > 99 ? "99+" : activeTasksNeedsYouCount}
                      </span>
                    )}
                  </span>
                  <span>{t("nav.workflow")}</span>
                </button>
                <button
                  type="button"
                  data-testid="mobile-nav-coworkers"
                  onClick={() => {
                    saveCurrentScroll();
                    setNav((prev) => ({ ...prev, section: "coworkers" }));
                  }}
                  className={`h-11 flex flex-col items-center justify-center gap-0.5 rounded-lg text-[11px] font-medium transition ${
                    nav.section === "coworkers" ? "text-fg" : "text-fg-muted"
                  }`}
                >
                  <span className="relative">
                    <Users className="h-4 w-4" />
                    {activeCoworkersNeedsBossCount > 0 && (
                      <span className="absolute -top-1.5 -right-3 min-w-[16px] h-4 rounded-full bg-warning-solid px-1 text-[9.5px] font-bold text-fg dark:text-canvas flex items-center justify-center tabular-nums">
                        {activeCoworkersNeedsBossCount > 99 ? "99+" : activeCoworkersNeedsBossCount}
                      </span>
                    )}
                  </span>
                  <span>{t("nav.coworkers")}</span>
                </button>
              </div>
            </nav>
          )}
        </div>
      )}

      {/* Floating Task Approval / Needs You Toasts */}
      <TaskApprovalToast
        toasts={approvalToasts}
        onViewTasks={handleViewToastTasks}
        onDismiss={dismissApprovalToast}
      />

      {/* Shared Modals */}
      {newSessionDefaults && (
        <NewSessionModal
          client={client}
          vault={vault}
          machines={machines}
          sessions={allSessions}
          defaultMachineId={newSessionDefaults.machineId ?? activeMachineId ?? undefined}
          defaultProjectPath={newSessionDefaults.projectPath}
          defaultAgent={newSessionDefaults.agent}
          onClose={() => setNewSessionDefaults(null)}
          onRequestUnlock={() => setShowUnlock(true)}
          onCreated={(created) => {
            setNewSessionDefaults(null);
            handleSessionChanged();
            if (created && created.session_id) {
              if (isDesktop) {
                setCreatedSessionForDesktop(created);
              } else {
                handleSelectSession(created, nav.focusedProject ? "project" : "workspace");
              }
            }
          }}
        />
      )}

      {settingsModalSection && (
        <SettingsModal
          client={client}
          vault={vault}
          machines={machines}
          activeMachine={activeMachine}
          sessions={allSessions}
          initialSection={settingsModalSection}
          skillsNeedsUpdate={activeMachineSkillsNeedsUpdate}
          releaseUpdateAvailable={releaseUpdateAvailable}
          onToggleMode={(id, mode) => void toggleMachineMode(id, mode)}
          onRequestUnlock={() => setShowUnlock(true)}
          onSkillsStatusUpdated={(machineId, st) => {
            setSkillsNeedsUpdateByMachine((prev) => ({
              ...prev,
              [machineId]: Boolean(st.needs_update),
            }));
          }}
          onReleaseStatusChange={(avail) => setReleaseUpdateAvailable(avail)}
          onFleetUpdated={() => void refreshAll()}
          onClose={() => setSettingsModalSection(null)}
        />
      )}

      {showUnlock && (
        <VaultUnlockModal
          vault={vault}
          vaultSalt={authMeta.vault_salt}
          ownerPubKey={authMeta.owner_pubkey}
          onUnlocked={() => {
            setUnlocked(true);
            setShowUnlock(false);
          }}
          onClose={() => setShowUnlock(false)}
        />
      )}

      {enrollModal && (
        <EnrollMachineModal enroll={enrollModal} onClose={() => setEnrollModal(null)} />
      )}
    </>
  );
}
