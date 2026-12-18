import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  Clock,
  Info,
  KeyRound,
  Loader2,
  Pencil,
  Plus,
  RefreshCw,
  Server,
  Shield,
  Trash2,
  X,
} from "lucide-react";
import {
  ActionDeleteCLIAccount,
  ActionRefreshCLIAccount,
  ActionSwitchCLIAccount,
  ActionUpdateCLIAccount,
  EventCLIAccountUpdated,
  type CLIAccountCLI,
  type CLIAccountCLIStatus,
  type CLIAccountSummary,
  type CLIAccountUpdatedEvent,
  type HydraClient,
  type ListCLIAccountsResponse,
  type MachineInfo,
  type VaultKeyManager,
} from "@hydra/protocol";
import {
  AccountQuotaBadges,
  AccountStatusBadge,
  AccountTierChip,
  isUnsupportedAccountsError,
  storageBackendLabel,
} from "./AccountQuotaBadges.js";
import { HeadlessLoginModal } from "./HeadlessLoginModal.js";

function formatRelativeOrDate(unixSec?: number): string {
  if (!unixSec || unixSec <= 0) return "";
  const date = new Date(unixSec * 1000);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleString();
}

export function cliDisplayName(cli: CLIAccountCLI): string {
  switch (cli) {
    case "codex":
      return "Codex";
    case "agy":
      return "Antigravity (agy)";
    default:
      return cli;
  }
}

function normalizeCLIStatus(status: CLIAccountCLIStatus): CLIAccountCLIStatus {
  return {
    ...status,
    accounts: Array.isArray(status.accounts) ? status.accounts : [],
  };
}

function normalizeListAccountsResponse(
  resp: ListCLIAccountsResponse | null | undefined
): ListCLIAccountsResponse | null {
  if (!resp) return null;
  const clis = Array.isArray(resp.clis) ? resp.clis.map(normalizeCLIStatus) : [];
  return { ...resp, clis };
}

export function mergeRefreshedAccounts(
  existing: CLIAccountSummary[],
  updated: CLIAccountSummary[],
  singleAccountId?: string
): CLIAccountSummary[] {
  const safeUpdated = Array.isArray(updated) ? updated : [];
  if (!singleAccountId) {
    return safeUpdated;
  }
  const safeExisting = Array.isArray(existing) ? existing : [];
  const updatedById = new Map<string, CLIAccountSummary>();
  for (const acc of safeUpdated) {
    updatedById.set(acc.account_id, acc);
  }
  const seen = new Set<string>();
  const merged = safeExisting.map((acc) => {
    const replacement = updatedById.get(acc.account_id);
    if (replacement) {
      seen.add(acc.account_id);
      return replacement;
    }
    return acc;
  });
  for (const acc of safeUpdated) {
    if (!seen.has(acc.account_id)) {
      merged.push(acc);
    }
  }
  return merged;
}

export interface AccountsSettingsSectionProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machine: MachineInfo | null;
  onRequestUnlock: () => void;
  initialData?: ListCLIAccountsResponse | null;
}

export function AccountsSettingsSection({
  client,
  vault,
  machine,
  onRequestUnlock,
  initialData = null,
}: AccountsSettingsSectionProps) {
  const [data, setData] = useState<ListCLIAccountsResponse | null>(() =>
    normalizeListAccountsResponse(initialData)
  );
  const [selectedCLI, setSelectedCLI] = useState<CLIAccountCLI>(
    () => normalizeListAccountsResponse(initialData)?.clis[0]?.cli ?? "codex"
  );
  const [loading, setLoading] = useState(false);
  const [unsupported, setUnsupported] = useState(false);
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [err, setErr] = useState("");
  const [notice, setNotice] = useState("");

  // Inline rename state
  const [renamingId, setRenamingId] = useState<string | null>(null);
  const [renameValue, setRenameValue] = useState("");

  // Inline delete confirmation state
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null);

  // HeadlessLoginModal state
  const [loginTarget, setLoginTarget] = useState<{
    cli: CLIAccountCLI;
    accountId?: string;
    initialLabel?: string;
    activateOnSuccess: boolean;
  } | null>(null);

  const reqSeqRef = useRef(0);
  const initialDataRef = useRef(normalizeListAccountsResponse(initialData));
  const mountedRef = useRef(true);

  const machineId = machine?.machine_id ?? null;
  const machineOnline = Boolean(machine?.online);
  const isRO = machine?.mode === "readonly";

  const machineIdRef = useRef<string | null>(machineId);
  machineIdRef.current = machineId;

  const isCurrentMachine = useCallback(
    (targetMachineId: string) => mountedRef.current && machineIdRef.current === targetMachineId,
    []
  );

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      reqSeqRef.current += 1;
    };
  }, []);

  const loadAccounts = useCallback(async () => {
    if (!machineId || !machineOnline) return;
    const targetMachineId = machineId;
    const seq = ++reqSeqRef.current;
    setLoading(true);
    setErr("");
    try {
      const resp = await client.listCLIAccounts(targetMachineId, {});
      if (seq !== reqSeqRef.current || !isCurrentMachine(targetMachineId)) return;
      if (resp.error) {
        if (isUnsupportedAccountsError(resp.error)) {
          setUnsupported(true);
          setData(null);
          return;
        }
        setErr(resp.error.message);
        return;
      }
      if (resp.payload) {
        const loaded = normalizeListAccountsResponse(resp.payload);
        if (!loaded) return;
        setUnsupported(false);
        setData(loaded);
        if (loaded.clis.length > 0) {
          setSelectedCLI((prev) =>
            loaded.clis.some((c) => c.cli === prev) ? prev : loaded.clis[0].cli
          );
        }
      }
    } catch (e) {
      if (seq !== reqSeqRef.current || !isCurrentMachine(targetMachineId)) return;
      setErr(e instanceof Error ? e.message : "Failed to load CLI accounts");
    } finally {
      if (seq === reqSeqRef.current && isCurrentMachine(targetMachineId)) {
        setLoading(false);
      }
    }
  }, [client, isCurrentMachine, machineId, machineOnline]);

  useEffect(() => {
    reqSeqRef.current += 1;
    setRenamingId(null);
    setConfirmDeleteId(null);
    setLoginTarget(null);
    setBusyKey(null);
    setNotice("");
    setErr("");
    if (!machineId || !machineOnline) {
      setLoading(false);
      if (!machineId) {
        setData(null);
        setUnsupported(false);
      }
      return () => {
        reqSeqRef.current += 1;
      };
    }
    if (initialDataRef.current) {
      const preset = initialDataRef.current;
      initialDataRef.current = null;
      setData(preset);
      if (preset.clis.length > 0) {
        setSelectedCLI(preset.clis[0].cli);
      }
      return () => {
        reqSeqRef.current += 1;
      };
    }
    setData(null);
    setUnsupported(false);
    void loadAccounts();
    return () => {
      reqSeqRef.current += 1;
    };
  }, [machineId, machineOnline, loadAccounts]);

  useEffect(() => {
    if (!machineId || !machineOnline) return;
    return client.subscribeEvent((frame) => {
      if (frame.type !== "event" || frame.action !== EventCLIAccountUpdated) return;
      const payload = frame.payload as CLIAccountUpdatedEvent | undefined;
      if (!payload || payload.machine_id !== machineId) return;
      const nextAccounts = Array.isArray(payload.accounts) ? payload.accounts : [];
      setData((prev) => {
        if (!prev) return prev;
        const exists = prev.clis.some((c) => c.cli === payload.cli);
        if (!exists) return prev;
        return {
          ...prev,
          clis: prev.clis.map((c) =>
            c.cli === payload.cli
              ? {
                  ...c,
                  active_account_id: payload.active_account_id,
                  accounts: nextAccounts,
                }
              : c
          ),
        };
      });
    });
  }, [client, machineId, machineOnline]);

  const activeCLIStatus: CLIAccountCLIStatus | null = useMemo(() => {
    if (!data || data.clis.length === 0) return null;
    return data.clis.find((c) => c.cli === selectedCLI) ?? data.clis[0] ?? null;
  }, [data, selectedCLI]);

  const ensureWriteReady = (): boolean => {
    if (!machine || !machine.online) return false;
    if (isRO) {
      setErr("Machine is in read-only mode. Switch to Control mode to manage accounts.");
      return false;
    }
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return false;
    }
    return true;
  };

  const handleSwitch = async (cli: CLIAccountCLI, accountId: string) => {
    if (!ensureWriteReady() || !machineId) return;
    const targetMachineId = machineId;
    setBusyKey(`switch:${accountId}`);
    setErr("");
    setNotice("");
    try {
      const env = await vault.signWriteEnvelope(targetMachineId, ActionSwitchCLIAccount, {
        cli,
        account_id: accountId,
      });
      if (!isCurrentMachine(targetMachineId)) return;
      const resp = await client.switchCLIAccount(targetMachineId, env);
      if (!isCurrentMachine(targetMachineId)) return;
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      if (resp.payload) {
        const switched = resp.payload.account;
        setData((prev) =>
          prev
            ? {
                ...prev,
                clis: prev.clis.map((c) =>
                  c.cli === cli
                    ? {
                        ...c,
                        active_account_id: switched.account_id,
                        accounts: c.accounts.map((a) =>
                          a.account_id === switched.account_id
                            ? { ...switched, active: true }
                            : { ...a, active: false }
                        ),
                      }
                    : c
                ),
              }
            : prev
        );
        if (resp.payload.deferred_until_idle) {
          setNotice(
            resp.payload.notice ||
              "Account saved; active turn unaffected, takes effect once idle."
          );
        } else {
          setNotice(
            resp.payload.notice ||
              `Switched ${cliDisplayName(cli)} active account to ${switched.label || switched.email || switched.account_id}.`
          );
        }
      }
    } catch (e) {
      if (!isCurrentMachine(targetMachineId)) return;
      setErr(e instanceof Error ? e.message : "Failed to switch account");
    } finally {
      if (isCurrentMachine(targetMachineId)) {
        setBusyKey(null);
      }
    }
  };

  const handleRefresh = async (cli: CLIAccountCLI, accountId?: string) => {
    if (!ensureWriteReady() || !machineId) return;
    const targetMachineId = machineId;
    setBusyKey(accountId ? `refresh:${accountId}` : `refresh-all:${cli}`);
    setErr("");
    setNotice("");
    try {
      const payload = accountId ? { cli, account_id: accountId } : { cli };
      const env = await vault.signWriteEnvelope(targetMachineId, ActionRefreshCLIAccount, payload);
      if (!isCurrentMachine(targetMachineId)) return;
      const resp = await client.refreshCLIAccount(targetMachineId, env);
      if (!isCurrentMachine(targetMachineId)) return;
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      if (resp.payload) {
        const updatedAccounts = Array.isArray(resp.payload.accounts) ? resp.payload.accounts : [];
        setData((prev) =>
          prev
            ? {
                ...prev,
                clis: prev.clis.map((c) =>
                  c.cli === cli
                    ? {
                        ...c,
                        accounts: mergeRefreshedAccounts(c.accounts, updatedAccounts, accountId),
                      }
                    : c
                ),
              }
            : prev
        );
        setNotice(
          accountId
            ? "Account status and quota refreshed."
            : `Refreshed ${updatedAccounts.length} ${cliDisplayName(cli)} account(s).`
        );
      }
    } catch (e) {
      if (!isCurrentMachine(targetMachineId)) return;
      setErr(e instanceof Error ? e.message : "Failed to refresh account");
    } finally {
      if (isCurrentMachine(targetMachineId)) {
        setBusyKey(null);
      }
    }
  };

  const handleToggleKeepalive = async (cli: CLIAccountCLI, acc: CLIAccountSummary) => {
    if (!ensureWriteReady() || !machineId) return;
    const targetMachineId = machineId;
    setBusyKey(`keepalive:${acc.account_id}`);
    setErr("");
    setNotice("");
    try {
      const nextKeepalive = !acc.keepalive_enabled;
      const env = await vault.signWriteEnvelope(targetMachineId, ActionUpdateCLIAccount, {
        cli,
        account_id: acc.account_id,
        keepalive_enabled: nextKeepalive,
      });
      if (!isCurrentMachine(targetMachineId)) return;
      const resp = await client.updateCLIAccount(targetMachineId, env);
      if (!isCurrentMachine(targetMachineId)) return;
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      if (resp.payload?.account) {
        const updated = resp.payload.account;
        setData((prev) =>
          prev
            ? {
                ...prev,
                clis: prev.clis.map((c) =>
                  c.cli === cli
                    ? {
                        ...c,
                        accounts: c.accounts.map((a) =>
                          a.account_id === updated.account_id ? updated : a
                        ),
                      }
                    : c
                ),
              }
            : prev
        );
      }
    } catch (e) {
      if (!isCurrentMachine(targetMachineId)) return;
      setErr(e instanceof Error ? e.message : "Failed to update keep-alive setting");
    } finally {
      if (isCurrentMachine(targetMachineId)) {
        setBusyKey(null);
      }
    }
  };

  const handleSaveRename = async (cli: CLIAccountCLI, accountId: string) => {
    const trimmed = renameValue.trim();
    if (!trimmed) {
      setErr("Account label cannot be empty.");
      return;
    }
    if (!ensureWriteReady() || !machineId) return;
    const targetMachineId = machineId;
    setBusyKey(`rename:${accountId}`);
    setErr("");
    setNotice("");
    try {
      const env = await vault.signWriteEnvelope(targetMachineId, ActionUpdateCLIAccount, {
        cli,
        account_id: accountId,
        label: trimmed,
      });
      if (!isCurrentMachine(targetMachineId)) return;
      const resp = await client.updateCLIAccount(targetMachineId, env);
      if (!isCurrentMachine(targetMachineId)) return;
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      if (resp.payload?.account) {
        const updated = resp.payload.account;
        setData((prev) =>
          prev
            ? {
                ...prev,
                clis: prev.clis.map((c) =>
                  c.cli === cli
                    ? {
                        ...c,
                        accounts: c.accounts.map((a) =>
                          a.account_id === updated.account_id ? updated : a
                        ),
                      }
                    : c
                ),
              }
            : prev
        );
        setRenamingId(null);
        setRenameValue("");
        setNotice("Account label updated.");
      }
    } catch (e) {
      if (!isCurrentMachine(targetMachineId)) return;
      setErr(e instanceof Error ? e.message : "Failed to rename account");
    } finally {
      if (isCurrentMachine(targetMachineId)) {
        setBusyKey(null);
      }
    }
  };

  const handleDelete = async (cli: CLIAccountCLI, acc: CLIAccountSummary, isActive: boolean) => {
    if (!ensureWriteReady() || !machineId) return;
    const targetMachineId = machineId;
    setBusyKey(`delete:${acc.account_id}`);
    setErr("");
    setNotice("");
    try {
      const env = await vault.signWriteEnvelope(targetMachineId, ActionDeleteCLIAccount, {
        cli,
        account_id: acc.account_id,
        force: isActive ? true : undefined,
      });
      if (!isCurrentMachine(targetMachineId)) return;
      const resp = await client.deleteCLIAccount(targetMachineId, env);
      if (!isCurrentMachine(targetMachineId)) return;
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      setConfirmDeleteId(null);
      setData((prev) =>
        prev
          ? {
              ...prev,
              clis: prev.clis.map((c) =>
                c.cli === cli
                  ? {
                      ...c,
                      active_account_id:
                        c.active_account_id === acc.account_id
                          ? undefined
                          : c.active_account_id,
                      accounts: c.accounts.filter((a) => a.account_id !== acc.account_id),
                    }
                  : c
              ),
            }
          : prev
      );
      setNotice(`Deleted account ${acc.label || acc.email || acc.account_id}.`);
    } catch (e) {
      if (!isCurrentMachine(targetMachineId)) return;
      setErr(e instanceof Error ? e.message : "Failed to delete account");
    } finally {
      if (isCurrentMachine(targetMachineId)) {
        setBusyKey(null);
      }
    }
  };

  if (!machine) {
    return (
      <div className="flex-1 min-h-0 flex flex-col">
        <div className="flex-1 min-h-0 overflow-y-auto px-5 py-8 flex items-center justify-center">
          <div className="max-w-sm text-center space-y-2 rounded-xl border border-dashed border-line bg-surface-subtle p-6">
            <Server className="h-6 w-6 text-fg-muted mx-auto" />
            <div className="text-xs font-semibold text-fg">No Machine Selected</div>
            <p className="text-[11.5px] text-fg-muted leading-relaxed">
              Select a machine from the top bar to manage its Codex and Antigravity OAuth accounts.
            </p>
          </div>
        </div>
      </div>
    );
  }

  return (
    <div className="flex-1 min-h-0 flex flex-col" data-testid="accounts-settings-section">
      {/* Sub-header */}
      <div className="shrink-0 flex flex-wrap items-center justify-between gap-2.5 border-b border-line-subtle px-5 py-3 bg-surface-subtle">
        <div className="flex items-center gap-2.5 min-w-0">
          <span
            className={`h-2 w-2 rounded-full shrink-0 ${
              machine.online ? "bg-success-solid" : "bg-fg-faint"
            }`}
          />
          <KeyRound className="h-3.5 w-3.5 text-accent-text shrink-0" />
          <div className="min-w-0">
            <h3 className="text-xs font-semibold tracking-tight text-fg truncate">
              CLI Accounts — {machine.name}
            </h3>
            <p className="text-[11px] text-fg-muted truncate">
              Stored locally on {machine.name} · Pure Relay Hub never persists tokens
            </p>
          </div>
        </div>

        {machine.online && data?.enabled && activeCLIStatus?.supported && (
          <div className="flex items-center gap-1.5 shrink-0">
            <button
              type="button"
              disabled={isRO || busyKey !== null || loading}
              title={
                isRO
                  ? "Switch machine to Control mode to refresh accounts"
                  : `Refresh all ${cliDisplayName(activeCLIStatus.cli)} accounts and quotas`
              }
              onClick={() => void handleRefresh(activeCLIStatus.cli)}
              className="h-7 px-2.5 inline-flex items-center gap-1.5 rounded-lg border border-line bg-surface text-[11px] font-medium text-fg-secondary hover:bg-hover hover:text-fg disabled:opacity-40 transition"
            >
              <RefreshCw
                className={`h-3 w-3 ${
                  busyKey === `refresh-all:${activeCLIStatus.cli}` ? "animate-spin" : ""
                }`}
              />
              <span>Refresh All</span>
            </button>

            {data.allow_remote_login && (
              <button
                type="button"
                disabled={isRO || busyKey !== null}
                title={
                  isRO
                    ? "Switch machine to Control mode to add an account"
                    : `Sign in to a new ${cliDisplayName(activeCLIStatus.cli)} account`
                }
                onClick={() =>
                  setLoginTarget({
                    cli: activeCLIStatus.cli,
                    activateOnSuccess: activeCLIStatus.accounts.length === 0,
                  })
                }
                className="h-7 px-2.5 inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 text-[11px] font-semibold text-accent-fg transition"
              >
                <Plus className="h-3.5 w-3.5" />
                <span>Add Account</span>
              </button>
            )}
          </div>
        )}
      </div>

      {/* Scrollable Body */}
      <div className="flex-1 min-h-0 overflow-y-auto px-5 py-4 space-y-4">
        {isRO && machine.online && (
          <div className="rounded-xl border border-warning-line bg-warning-subtle px-3.5 py-2.5 text-xs text-warning flex items-center gap-2">
            <Shield className="h-3.5 w-3.5 shrink-0" />
            <span>
              Machine is in read-only mode. Account switching, login, refresh, and deletion are
              disabled.
            </span>
          </div>
        )}

        {err && (
          <div
            role="alert"
            className="rounded-xl border border-danger-line bg-danger-subtle px-3.5 py-2.5 text-xs text-danger break-words"
          >
            {err}
          </div>
        )}

        {notice && (
          <div
            role="status"
            className="rounded-xl border border-info-line bg-info-subtle px-3.5 py-2.5 text-xs text-info flex items-center gap-2"
          >
            <Info className="h-3.5 w-3.5 shrink-0" />
            <span>{notice}</span>
          </div>
        )}

        {!machine.online ? (
          <div className="rounded-xl border border-dashed border-line p-6 text-center text-xs text-fg-muted">
            Bring <strong>{machine.name}</strong> online to inspect or manage CLI accounts.
          </div>
        ) : unsupported ? (
          <div className="rounded-xl border border-dashed border-line bg-surface-subtle p-6 text-center space-y-1.5">
            <div className="text-xs font-semibold text-fg">
              CLI Account Management Not Supported
            </div>
            <p className="text-[11.5px] text-fg-muted max-w-md mx-auto">
              This machine is running an older <code className="font-mono">agent-server</code> that
              does not support <code className="font-mono">list_cli_accounts</code> yet. Update{" "}
              <strong>{machine.name}</strong> in System Updates to enable multi-account management.
            </p>
          </div>
        ) : !data ? (
          <div className="rounded-xl border border-line-subtle bg-surface-subtle p-6 text-center text-xs text-fg-muted flex items-center justify-center gap-2">
            {loading && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
            <span>{loading ? "Loading CLI accounts..." : "No account data available."}</span>
          </div>
        ) : !data.enabled ? (
          <div className="rounded-xl border border-dashed border-line bg-surface-subtle p-6 text-center space-y-1.5">
            <div className="text-xs font-semibold text-fg">Account Manager Disabled</div>
            <p className="text-[11.5px] text-fg-muted max-w-md mx-auto">
              CLI account management is disabled in <code className="font-mono">~/.hydra/config.yaml</code> on{" "}
              <strong>{machine.name}</strong>.
            </p>
          </div>
        ) : (
          <>
            {/* CLI Tabs + Storage Backend Badge */}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div
                role="tablist"
                aria-label="CLI account providers"
                className="inline-flex items-center gap-1 rounded-lg border border-line-subtle bg-surface-subtle p-1"
              >
                {data.clis.map((cliEntry) => {
                  const active = activeCLIStatus?.cli === cliEntry.cli;
                  return (
                    <button
                      key={cliEntry.cli}
                      type="button"
                      role="tab"
                      aria-selected={active}
                      onClick={() => {
                        setSelectedCLI(cliEntry.cli);
                        setRenamingId(null);
                        setConfirmDeleteId(null);
                        setNotice("");
                        setErr("");
                      }}
                      className={`h-7 inline-flex items-center gap-1.5 rounded-md px-3 text-xs font-medium transition ${
                        active
                          ? "bg-active text-fg shadow-xs"
                          : "text-fg-muted hover:text-fg-secondary"
                      }`}
                    >
                      <span>{cliDisplayName(cliEntry.cli)}</span>
                      <span className="rounded bg-surface px-1.5 py-0.2 text-[10px] font-mono text-fg-muted">
                        {cliEntry.accounts.length}
                      </span>
                    </button>
                  );
                })}
              </div>

              {activeCLIStatus && (
                <div className="flex items-center gap-2 text-[11px] text-fg-muted">
                  <span className="inline-flex items-center gap-1 rounded-md border border-line bg-surface-subtle px-2 py-0.5 font-medium text-fg-secondary">
                    Storage: {storageBackendLabel(activeCLIStatus.storage_backend)}
                  </span>
                  {data.keepalive_interval_sec > 0 && (
                    <span className="hidden sm:inline-flex items-center gap-1 text-[10.5px] text-fg-muted">
                      <Clock className="h-3 w-3" />
                      Keep-alive every {Math.round(data.keepalive_interval_sec / 60)}m
                    </span>
                  )}
                </div>
              )}
            </div>

            {/* Backend Warning */}
            {activeCLIStatus?.warning && (
              <div
                role="alert"
                className="rounded-xl border border-warning-line bg-warning-subtle px-3.5 py-2.5 text-xs text-warning flex items-start gap-2"
              >
                <AlertTriangle className="h-4 w-4 shrink-0 mt-0.5" />
                <span>{activeCLIStatus.warning}</span>
              </div>
            )}

            {/* Account List */}
            {activeCLIStatus && !activeCLIStatus.supported ? (
              <div className="rounded-xl border border-dashed border-line bg-surface-subtle p-6 text-center text-xs text-fg-muted">
                {cliDisplayName(activeCLIStatus.cli)} account management is not supported on this
                machine.
              </div>
            ) : activeCLIStatus && activeCLIStatus.accounts.length === 0 ? (
              <div className="rounded-xl border border-dashed border-line bg-surface-subtle p-6 text-center space-y-2.5">
                <div className="text-xs font-semibold text-fg">
                  No {cliDisplayName(activeCLIStatus.cli)} Accounts Saved
                </div>
                <p className="text-[11.5px] text-fg-muted max-w-sm mx-auto">
                  Sign in remotely using the official headless OAuth flow to save and switch
                  accounts on {machine.name}.
                </p>
                {data.allow_remote_login && (
                  <button
                    type="button"
                    disabled={isRO}
                    onClick={() =>
                      setLoginTarget({
                        cli: activeCLIStatus.cli,
                        activateOnSuccess: activeCLIStatus.accounts.length === 0,
                      })
                    }
                    className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3 py-1.5 text-xs font-semibold text-accent-fg transition"
                  >
                    <Plus className="h-3.5 w-3.5" />
                    <span>Add {cliDisplayName(activeCLIStatus.cli)} Account</span>
                  </button>
                )}
              </div>
            ) : (
              <div className="space-y-2.5">
                {(activeCLIStatus?.accounts ?? []).map((acc) => {
                  const isActive =
                    acc.active || acc.account_id === activeCLIStatus?.active_account_id;
                  const isRenaming = renamingId === acc.account_id;
                  const isConfirmingDelete = confirmDeleteId === acc.account_id;
                  const needsRelogin = acc.status === "expired" || acc.status === "error";
                  const rowBusy = busyKey !== null;

                  return (
                    <div
                      key={acc.account_id}
                      data-testid={`account-card-${acc.account_id}`}
                      className={`rounded-xl border p-3.5 space-y-2.5 transition ${
                        isActive
                          ? "border-accent-line bg-accent-subtle/40"
                          : "border-line-subtle bg-surface-subtle"
                      }`}
                    >
                      {/* Top row: identity + status + primary actions */}
                      <div className="flex flex-col sm:flex-row sm:items-start sm:justify-between gap-2.5">
                        <div className="min-w-0 flex-1 space-y-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            {isRenaming ? (
                              <div className="flex items-center gap-1.5">
                                <input
                                  type="text"
                                  aria-label="Account label"
                                  value={renameValue}
                                  onChange={(e) => setRenameValue(e.target.value)}
                                  onKeyDown={(e) => {
                                    if (e.key === "Enter") {
                                      e.preventDefault();
                                      void handleSaveRename(activeCLIStatus!.cli, acc.account_id);
                                    } else if (e.key === "Escape") {
                                      e.preventDefault();
                                      e.stopPropagation();
                                      setRenamingId(null);
                                      setRenameValue("");
                                    }
                                  }}
                                  className="rounded-md bg-input border border-line-strong px-2 py-0.5 text-xs text-fg focus:outline-none"
                                />
                                <button
                                  type="button"
                                  disabled={rowBusy}
                                  onClick={() =>
                                    void handleSaveRename(activeCLIStatus!.cli, acc.account_id)
                                  }
                                  aria-label="Save label"
                                  className="h-6 px-2 inline-flex items-center rounded-md bg-accent text-accent-fg text-[11px] font-medium disabled:opacity-40"
                                >
                                  <Check className="h-3 w-3" />
                                </button>
                                <button
                                  type="button"
                                  onClick={() => {
                                    setRenamingId(null);
                                    setRenameValue("");
                                  }}
                                  aria-label="Cancel rename"
                                  className="h-6 px-1.5 inline-flex items-center rounded-md border border-line text-fg-muted hover:text-fg text-[11px]"
                                >
                                  <X className="h-3 w-3" />
                                </button>
                              </div>
                            ) : (
                              <span className="text-xs font-semibold text-fg truncate max-w-full">
                                {acc.label || acc.email || acc.account_id}
                              </span>
                            )}

                            {isActive && (
                              <span className="inline-flex items-center gap-1 rounded-md border border-success-line bg-success-subtle px-1.5 py-0.5 text-[10px] font-semibold text-success">
                                <CheckCircle2 className="h-2.5 w-2.5" />
                                <span>Active</span>
                              </span>
                            )}
                            <AccountTierChip tier={acc.tier} />
                            <AccountStatusBadge
                              status={acc.status}
                              message={acc.status_message}
                            />
                          </div>

                          <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-fg-muted">
                            {acc.email && <span className="font-mono truncate max-w-full">{acc.email}</span>}
                            {acc.auth_method && (
                              <span className="text-[10.5px] text-fg-faint">{acc.auth_method}</span>
                            )}
                            {acc.last_refreshed_at ? (
                              <span className="text-[10.5px] text-fg-faint">
                                Refreshed {formatRelativeOrDate(acc.last_refreshed_at)}
                              </span>
                            ) : acc.last_checked_at ? (
                              <span className="text-[10.5px] text-fg-faint">
                                Checked {formatRelativeOrDate(acc.last_checked_at)}
                              </span>
                            ) : null}
                          </div>

                          {acc.status_message && (
                            <p className="text-[11px] text-danger break-words">
                              {acc.status_message}
                            </p>
                          )}
                        </div>

                        {/* Action buttons */}
                        <div className="flex flex-wrap items-center gap-1.5 sm:shrink-0">
                          {!isActive && (
                            <button
                              type="button"
                              disabled={isRO || rowBusy}
                              title={
                                isRO ? "Machine is in read-only mode" : "Switch to this account"
                              }
                              onClick={() => void handleSwitch(activeCLIStatus!.cli, acc.account_id)}
                              className="h-7 px-2.5 inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 text-[11px] font-semibold text-accent-fg transition"
                            >
                              {busyKey === `switch:${acc.account_id}` && (
                                <Loader2 className="h-3 w-3 animate-spin" />
                              )}
                              <span>Use</span>
                            </button>
                          )}

                          <button
                            type="button"
                            disabled={isRO || rowBusy}
                            title={
                              isRO
                                ? "Machine is in read-only mode"
                                : "Refresh token status and quota"
                            }
                            onClick={() => void handleRefresh(activeCLIStatus!.cli, acc.account_id)}
                            className="h-7 px-2 inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 text-[11px] text-fg-secondary hover:text-fg transition"
                          >
                            <RefreshCw
                              className={`h-3 w-3 ${
                                busyKey === `refresh:${acc.account_id}` ? "animate-spin" : ""
                              }`}
                            />
                            <span>Refresh</span>
                          </button>

                          {data.allow_remote_login && (
                            <button
                              type="button"
                              disabled={isRO || rowBusy}
                              title={
                                isRO
                                  ? "Machine is in read-only mode"
                                  : "Re-authenticate this account"
                              }
                              onClick={() =>
                                setLoginTarget({
                                  cli: activeCLIStatus!.cli,
                                  accountId: acc.account_id,
                                  initialLabel: acc.label,
                                  activateOnSuccess: isActive,
                                })
                              }
                              className={`h-7 px-2 inline-flex items-center gap-1 rounded-lg border disabled:opacity-40 text-[11px] font-medium transition ${
                                needsRelogin
                                  ? "border-warning-line bg-warning-subtle text-warning hover:opacity-90"
                                  : "border-line bg-surface text-fg-secondary hover:bg-hover hover:text-fg"
                              }`}
                            >
                              <KeyRound className="h-3 w-3" />
                              <span>Re-login</span>
                            </button>
                          )}

                          {!isRenaming && (
                            <button
                              type="button"
                              disabled={isRO || rowBusy}
                              title={isRO ? "Machine is in read-only mode" : "Rename account label"}
                              aria-label={`Rename ${acc.label || acc.account_id}`}
                              onClick={() => {
                                setRenamingId(acc.account_id);
                                setRenameValue(acc.label || "");
                              }}
                              className="h-7 w-7 inline-flex items-center justify-center rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 text-fg-muted hover:text-fg transition"
                            >
                              <Pencil className="h-3 w-3" />
                            </button>
                          )}

                          {!isConfirmingDelete && (
                            <button
                              type="button"
                              disabled={isRO || rowBusy}
                              title={isRO ? "Machine is in read-only mode" : "Delete account"}
                              aria-label={`Delete ${acc.label || acc.account_id}`}
                              onClick={() => setConfirmDeleteId(acc.account_id)}
                              className="h-7 w-7 inline-flex items-center justify-center rounded-lg border border-danger-line bg-danger-subtle hover:opacity-90 disabled:opacity-40 text-danger transition"
                            >
                              <Trash2 className="h-3 w-3" />
                            </button>
                          )}
                        </div>
                      </div>

                      {/* Quota section */}
                      {acc.quota && (
                        <div className="pt-1 border-t border-line-subtle/70">
                          <AccountQuotaBadges quota={acc.quota} />
                        </div>
                      )}

                      {/* Keep-Alive toggle row */}
                      <div className="flex flex-wrap items-center justify-between gap-2 pt-1 border-t border-line-subtle/70">
                        <label className="inline-flex items-center gap-2 text-[11px] text-fg-secondary cursor-pointer select-none">
                          <input
                            type="checkbox"
                            checked={acc.keepalive_enabled}
                            disabled={isRO || rowBusy}
                            onChange={() => void handleToggleKeepalive(activeCLIStatus!.cli, acc)}
                            className="h-3.5 w-3.5 rounded border-line-strong bg-input accent-accent disabled:opacity-40"
                          />
                          <span>Background Keep-Alive</span>
                        </label>
                        <span className="text-[10.5px] font-mono text-fg-faint">
                          {acc.storage_format}
                        </span>
                      </div>

                      {/* Inline delete confirmation */}
                      {isConfirmingDelete && (
                        <div className="rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 flex flex-wrap items-center justify-between gap-2 text-xs text-danger">
                          <span>
                            {isActive
                              ? "This is the active account. Delete its stored credentials from this machine?"
                              : "Delete this account's stored credentials from this machine?"}
                          </span>
                          <div className="flex items-center gap-1.5">
                            <button
                              type="button"
                              disabled={rowBusy}
                              onClick={() => setConfirmDeleteId(null)}
                              className="rounded-md border border-line bg-surface px-2.5 py-1 text-[11px] font-medium text-fg-secondary hover:text-fg"
                            >
                              Cancel
                            </button>
                            <button
                              type="button"
                              disabled={rowBusy}
                              onClick={() => void handleDelete(activeCLIStatus!.cli, acc, isActive)}
                              className="inline-flex items-center gap-1 rounded-md bg-danger-solid px-2.5 py-1 text-[11px] font-semibold text-white hover:opacity-90 disabled:opacity-40"
                            >
                              {busyKey === `delete:${acc.account_id}` && (
                                <Loader2 className="h-3 w-3 animate-spin" />
                              )}
                              <span>Confirm Delete</span>
                            </button>
                          </div>
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </>
        )}
      </div>

      {/* Footer */}
      <div className="shrink-0 flex items-center justify-between gap-2 border-t border-line-subtle bg-surface-subtle px-5 py-2.5 text-[11px] text-fg-muted">
        <span>
          {isRO
            ? "Switch machine to Control mode to modify CLI accounts."
            : "All account changes are Ed25519-signed and verified locally by agent-server."}
        </span>
        {machine.online && (
          <button
            type="button"
            disabled={loading}
            onClick={() => void loadAccounts()}
            className="inline-flex items-center gap-1 text-[11px] text-fg-secondary hover:text-fg disabled:opacity-40"
          >
            <RefreshCw className={`h-3 w-3 ${loading ? "animate-spin" : ""}`} />
            <span>Reload</span>
          </button>
        )}
      </div>

      {loginTarget && machineId && (
        <HeadlessLoginModal
          client={client}
          vault={vault}
          machineId={machineId}
          cli={loginTarget.cli}
          accountId={loginTarget.accountId}
          initialLabel={loginTarget.initialLabel ?? ""}
          activateOnSuccess={loginTarget.activateOnSuccess}
          readonly={isRO}
          onRequestUnlock={onRequestUnlock}
          onCompleted={() => {
            void loadAccounts();
          }}
          onClose={() => setLoginTarget(null)}
        />
      )}
    </div>
  );
}
