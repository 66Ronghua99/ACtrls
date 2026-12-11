import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  ACtrlsClient,
  VaultKeyManager,
  type MachineInfo,
  type SessionSummary,
} from "@actrls/protocol";
import { LoginView } from "./components/LoginView.js";
import { VaultUnlockModal } from "./components/VaultUnlockModal.js";
import { InboxView } from "./views/InboxView.js";
import { MachineTreeView } from "./views/MachineTreeView.js";
import { SessionChatView } from "./views/SessionChatView.js";
import { filterActionableInbox } from "./views/sorting.js";

interface EnrollModalState {
  command: string;
  fingerprint: string;
  expiresAt: number;
}

export function App() {
  const client = useMemo(() => new ACtrlsClient(), []);
  const vault = useMemo(() => new VaultKeyManager(), []);

  const [authMeta, setAuthMeta] = useState<{ vault_salt: string; owner_pubkey: string } | null>(
    null
  );
  const [checkedAuth, setCheckedAuth] = useState(false);
  const [unlocked, setUnlocked] = useState(false);
  const [showUnlock, setShowUnlock] = useState(false);
  const [enrollModal, setEnrollModal] = useState<EnrollModalState | null>(null);
  const [copiedEnroll, setCopiedEnroll] = useState(false);
  const [tab, setTab] = useState<"inbox" | "machines">("inbox");
  const [machines, setMachines] = useState<MachineInfo[]>([]);
  const [sessionsByMachine, setSessionsByMachine] = useState<Record<string, SessionSummary[]>>({});
  const [activeSession, setActiveSession] = useState<SessionSummary | null>(null);
  const [bannerErr, setBannerErr] = useState("");

  const sessionsRef = useRef<Record<string, SessionSummary[]>>({});
  sessionsRef.current = sessionsByMachine;

  const refreshEpochRef = useRef(0);
  const refreshInFlightRef = useRef(false);
  const refreshQueuedEpochRef = useRef<number | null>(null);
  const debounceTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const streamAbortRef = useRef<AbortController | null>(null);

  const refreshAll = useCallback(async () => {
    const epoch = refreshEpochRef.current;
    if (refreshInFlightRef.current) {
      refreshQueuedEpochRef.current = epoch;
      return;
    }
    refreshInFlightRef.current = true;
    const abortCtrl = new AbortController();
    streamAbortRef.current = abortCtrl;

    try {
      const ms = await client.listMachines(abortCtrl.signal);
      if (abortCtrl.signal.aborted || epoch !== refreshEpochRef.current) return;

      let latestMachines = ms;
      const nextSessions: Record<string, SessionSummary[]> = { ...sessionsRef.current };
      const validIds = new Set(ms.map((m) => m.machine_id));
      for (const id of Object.keys(nextSessions)) {
        if (!validIds.has(id)) {
          delete nextSessions[id];
        }
      }

      setMachines(ms);
      setSessionsByMachine(nextSessions);

      await client.streamSessions((machineId, mode, list) => {
        if (abortCtrl.signal.aborted || epoch !== refreshEpochRef.current) return;
        const normalizedMode = mode === "readonly" ? "readonly" : "control";
        latestMachines = latestMachines.map((m) =>
          m.machine_id === machineId ? { ...m, mode: normalizedMode } : m
        );
        nextSessions[machineId] = list;
        setMachines(latestMachines);
        setSessionsByMachine({ ...nextSessions });
      }, abortCtrl.signal);

      if (!abortCtrl.signal.aborted && epoch === refreshEpochRef.current) {
        await client
          .saveCachedSnapshot({
            updated_at: Date.now(),
            machines: latestMachines,
            sessions_by_machine: nextSessions,
          })
          .catch(() => {
            // IndexedDB unavailable or blocked; keep in-memory state working
          });
      }
    } catch (e) {
      if (!abortCtrl.signal.aborted && epoch === refreshEpochRef.current) {
        setBannerErr(e instanceof Error ? e.message : "Failed to refresh machines");
      }
    } finally {
      if (streamAbortRef.current === abortCtrl) {
        streamAbortRef.current = null;
      }
      refreshInFlightRef.current = false;
      const queuedEpoch = refreshQueuedEpochRef.current;
      if (queuedEpoch !== null) {
        refreshQueuedEpochRef.current = null;
        if (queuedEpoch === refreshEpochRef.current) {
          void refreshAll();
        }
      }
    }
  }, [client]);

  const scheduleRefresh = useCallback(() => {
    if (debounceTimerRef.current !== null) {
      return;
    }
    debounceTimerRef.current = setTimeout(() => {
      debounceTimerRef.current = null;
      void refreshAll();
    }, 250);
  }, [refreshAll]);

  const handleSessionChanged = useCallback(() => {
    void refreshAll();
  }, [refreshAll]);

  const handleUnauthorized = useCallback(() => {
    refreshEpochRef.current += 1;
    refreshQueuedEpochRef.current = null;
    if (debounceTimerRef.current !== null) {
      clearTimeout(debounceTimerRef.current);
      debounceTimerRef.current = null;
    }
    streamAbortRef.current?.abort();
    void client.clearCachedSnapshot().catch(() => {});
    void vault.lock(false).catch(() => {});
    setUnlocked(false);
    setShowUnlock(false);
    setEnrollModal(null);
    setActiveSession(null);
    setMachines([]);
    setSessionsByMachine({});
    setBannerErr("");
    setAuthMeta(null);
  }, [client, vault]);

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

  useEffect(() => {
    if (!authMeta) return;
    let cancelled = false;
    refreshEpochRef.current += 1;

    void (async () => {
      try {
        const cached = await client.loadCachedSnapshot();
        if (!cancelled && cached) {
          setMachines((prev) => (prev.length === 0 ? cached.machines : prev));
          setSessionsByMachine((prev) =>
            Object.keys(prev).length === 0 ? cached.sessions_by_machine : prev
          );
        }
      } catch {
        // ignore cache read errors
      }
      if (!cancelled) {
        void refreshAll();
      }
    })();

    const disconnect = client.connectWS((frame) => {
      if (frame.type === "event") {
        scheduleRefresh();
      }
    });

    return () => {
      cancelled = true;
      refreshEpochRef.current += 1;
      disconnect();
      if (debounceTimerRef.current !== null) {
        clearTimeout(debounceTimerRef.current);
        debounceTimerRef.current = null;
      }
      refreshQueuedEpochRef.current = null;
      streamAbortRef.current?.abort();
    };
  }, [authMeta, client, refreshAll, scheduleRefresh]);

  const allSessions = useMemo(
    () => Object.values(sessionsByMachine).flat(),
    [sessionsByMachine]
  );

  const actionableCount = useMemo(
    () => filterActionableInbox(allSessions).length,
    [allSessions]
  );

  // Keep activeSession synchronized with the latest session state from sessionsByMachine
  const syncedActiveSession = useMemo(() => {
    if (!activeSession) return null;
    const machineList = sessionsByMachine[activeSession.machine_id] ?? [];
    const match = machineList.find(
      (s) =>
        s.agent_type === activeSession.agent_type &&
        s.session_id === activeSession.session_id
    );
    return match ?? activeSession;
  }, [activeSession, sessionsByMachine]);

  const handleLoggedIn = async (meta: { vault_salt: string; owner_pubkey: string }) => {
    setBannerErr("");
    setAuthMeta(meta);
    const loaded = await vault.tryLoadPersisted(meta.owner_pubkey).catch(() => false);
    setUnlocked(loaded);
  };

  const handleLogout = async () => {
    refreshEpochRef.current += 1;
    streamAbortRef.current?.abort();
    if (debounceTimerRef.current !== null) {
      clearTimeout(debounceTimerRef.current);
      debounceTimerRef.current = null;
    }
    refreshQueuedEpochRef.current = null;
    try {
      await client.logout();
    } catch {
      // proceed with local lock & logout even if session already expired
    }
    await client.clearCachedSnapshot().catch(() => {});
    await vault.lock(true).catch(() => {});
    setUnlocked(false);
    setShowUnlock(false);
    setEnrollModal(null);
    setActiveSession(null);
    setMachines([]);
    setSessionsByMachine({});
    setBannerErr("");
    setAuthMeta(null);
  };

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
      setBannerErr(e instanceof Error ? e.message : "Failed to switch machine mode");
    }
  };

  const openAddMachine = async () => {
    setBannerErr("");
    try {
      const res = await client.createPairingToken();
      setCopiedEnroll(false);
      setEnrollModal({
        command: res.enroll_command,
        fingerprint: res.owner_fingerprint,
        expiresAt: res.expires_at,
      });
    } catch (e) {
      setBannerErr(e instanceof Error ? e.message : "Failed to create pairing token");
    }
  };

  if (!checkedAuth) {
    return (
      <div className="min-h-screen flex items-center justify-center text-sm text-slate-400">
        Loading...
      </div>
    );
  }
  if (!authMeta) {
    return <LoginView client={client} onLoggedIn={(m) => void handleLoggedIn(m)} />;
  }

  return (
    <div className="min-h-screen bg-slate-950 text-slate-100">
      <header className="sticky top-0 z-30 h-14 border-b border-slate-800 bg-slate-900/90 backdrop-blur px-3 md:px-4 flex items-center justify-between gap-2">
        <div className="flex items-center gap-3 md:gap-4 min-w-0">
          <span className="font-semibold text-white shrink-0">ACtrls</span>
          <nav className="flex gap-1">
            <button
              type="button"
              onClick={() => {
                setActiveSession(null);
                setTab("inbox");
              }}
              className={`rounded-lg px-2.5 md:px-3 py-1 text-xs font-medium flex items-center gap-1.5 ${
                tab === "inbox" && !syncedActiveSession
                  ? "bg-sky-600 text-white"
                  : "text-slate-400 hover:text-white"
              }`}
            >
              <span>Inbox</span>
              {actionableCount > 0 && (
                <span className="rounded-full bg-slate-950/60 px-1.5 py-0.2 text-[10px]">
                  {actionableCount}
                </span>
              )}
            </button>
            <button
              type="button"
              onClick={() => {
                setActiveSession(null);
                setTab("machines");
              }}
              className={`rounded-lg px-2.5 md:px-3 py-1 text-xs font-medium ${
                tab === "machines" && !syncedActiveSession
                  ? "bg-sky-600 text-white"
                  : "text-slate-400 hover:text-white"
              }`}
            >
              Machines
            </button>
          </nav>
        </div>
        <div className="flex items-center gap-2 shrink-0">
          <button
            type="button"
            onClick={() =>
              unlocked
                ? void vault
                    .lock(true)
                    .catch(() => {})
                    .then(() => setUnlocked(false))
                : setShowUnlock(true)
            }
            className={`rounded-lg border px-2.5 py-1 text-xs ${
              unlocked
                ? "border-emerald-700 bg-emerald-950/40 text-emerald-300"
                : "border-amber-700 bg-amber-950/40 text-amber-300"
            }`}
          >
            {unlocked ? "Key Unlocked" : "Unlock Key"}
          </button>
          <button
            type="button"
            onClick={() => void handleLogout()}
            className="rounded-lg border border-slate-700 hover:border-slate-500 px-2.5 py-1 text-xs text-slate-300 hover:text-white"
          >
            Logout
          </button>
        </div>
      </header>

      {bannerErr && (
        <div
          role="alert"
          className="max-w-4xl mx-auto mt-3 px-3"
        >
          <div className="rounded-lg border border-rose-800 bg-rose-950/60 px-3 py-2 text-xs text-rose-200 flex items-center justify-between gap-2">
            <span className="font-mono break-all">{bannerErr}</span>
            <button
              type="button"
              onClick={() => setBannerErr("")}
              className="text-[11px] text-rose-300 hover:text-white shrink-0"
            >
              Dismiss
            </button>
          </div>
        </div>
      )}

      {syncedActiveSession ? (
        <SessionChatView
          client={client}
          vault={vault}
          session={syncedActiveSession}
          onBack={() => setActiveSession(null)}
          onRequestUnlock={() => setShowUnlock(true)}
          onSessionChanged={handleSessionChanged}
        />
      ) : tab === "inbox" ? (
        <InboxView
          machines={machines}
          sessions={allSessions}
          onSelectSession={setActiveSession}
        />
      ) : (
        <MachineTreeView
          client={client}
          vault={vault}
          machines={machines}
          sessions={allSessions}
          onSelectSession={setActiveSession}
          onToggleMode={(id, mode) => void toggleMachineMode(id, mode)}
          onOpenAddMachine={() => void openAddMachine()}
          onRequestUnlock={() => setShowUnlock(true)}
          onSessionChanged={handleSessionChanged}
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
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 p-4"
          role="dialog"
          aria-modal="true"
          aria-label="Enroll New Machine"
        >
          <div className="w-full max-w-lg rounded-2xl border border-slate-800 bg-slate-900 p-5 space-y-3 shadow-2xl">
            <h3 className="text-sm font-semibold text-white">
              Enroll New Machine (10-min one-time token)
            </h3>
            <p className="text-[11px] text-slate-400 font-mono break-all">
              Owner key fingerprint: {enrollModal.fingerprint}
            </p>
            <pre className="rounded-lg bg-slate-950 p-3 text-xs font-mono text-sky-300 overflow-x-auto whitespace-pre-wrap break-all">
              {enrollModal.command}
            </pre>
            <div className="flex justify-end gap-2">
              <button
                type="button"
                onClick={() => {
                  void navigator.clipboard
                    .writeText(enrollModal.command)
                    .then(() => {
                      setCopiedEnroll(true);
                      setTimeout(() => setCopiedEnroll(false), 1500);
                    })
                    .catch(() => {});
                }}
                className="rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1.5 text-xs text-white"
              >
                {copiedEnroll ? "Copied!" : "Copy Command"}
              </button>
              <button
                type="button"
                onClick={() => setEnrollModal(null)}
                className="rounded-lg bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-xs text-slate-300"
              >
                Close
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
