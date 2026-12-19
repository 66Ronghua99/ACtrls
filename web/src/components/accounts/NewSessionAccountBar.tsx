import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { AlertTriangle, Info, KeyRound, Loader2, Plus, RefreshCw } from "lucide-react";
import {
  ActionSwitchCLIAccount,
  EventCLIAccountUpdated,
  type CLIAccountCLIStatus,
  type CLIAccountSummary,
  type CLIAccountUpdatedEvent,
  type HydraClient,
  type MachineInfo,
  type VaultKeyManager,
  type WireFrame,
} from "@hydra/protocol";
import {
  AccountQuotaBadges,
  AccountStatusDot,
  AccountTierChip,
  isUnsupportedAccountsError,
} from "./AccountQuotaBadges.js";
import { HeadlessLoginModal } from "./HeadlessLoginModal.js";
import {
  DEFAULT_LOCALE,
  translate,
  useTranslation,
  type Locale,
  type MessageKey,
} from "../../i18n/index.js";

const OPTION_STATUS_KEYS: Record<string, MessageKey> = {
  expired: "accounts.optionStatus.expired",
  error: "accounts.optionStatus.error",
};

export function isAccountManagedCLI(agent: string): agent is "codex" | "agy" {
  return agent === "codex" || agent === "agy";
}

function normalizeCLIStatus(
  status: CLIAccountCLIStatus | null | undefined
): CLIAccountCLIStatus | null {
  if (!status) return null;
  return {
    ...status,
    accounts: Array.isArray(status.accounts) ? status.accounts : [],
  };
}

export function extractAccountUpdatedEvent(
  frame: WireFrame,
  machineId: string,
  cli: string
): CLIAccountUpdatedEvent | null {
  if (frame.type !== "event" || frame.action !== EventCLIAccountUpdated) {
    return null;
  }
  const payload = frame.payload as CLIAccountUpdatedEvent | undefined;
  if (!payload || payload.machine_id !== machineId || payload.cli !== cli) {
    return null;
  }
  return payload;
}

export function formatAccountOptionLabel(
  account: CLIAccountSummary,
  locale: Locale = DEFAULT_LOCALE
): string {
  const base = account.label?.trim() || account.email?.trim() || account.account_id;
  const details: string[] = [];
  if (account.email && account.email !== base) {
    details.push(account.email);
  }
  if (account.tier) {
    details.push(account.tier);
  }
  if (Object.hasOwn(OPTION_STATUS_KEYS, account.status)) {
    details.push(translate(locale, OPTION_STATUS_KEYS[account.status]!));
  }
  return details.length > 0 ? `${base} (${details.join(" · ")})` : base;
}

export interface NewSessionAccountBarProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machine: MachineInfo;
  agent: string;
  onRequestUnlock: () => void;
  onAccountSwitched: () => void;
  initialStatus?: CLIAccountCLIStatus | null;
  initialEnabled?: boolean;
  initialAllowRemoteLogin?: boolean;
}

export function NewSessionAccountBar({
  client,
  vault,
  machine,
  agent,
  onRequestUnlock,
  onAccountSwitched,
  initialStatus = null,
  initialEnabled = true,
  initialAllowRemoteLogin = true,
}: NewSessionAccountBarProps) {
  const { t, locale } = useTranslation();
  const supportedCLI = isAccountManagedCLI(agent);
  const machineId = machine.machine_id;
  const machineOnline = machine.online;
  const isRO = machine.mode === "readonly";

  const [cliStatus, setCLIStatus] = useState<CLIAccountCLIStatus | null>(() =>
    normalizeCLIStatus(initialStatus)
  );
  const [enabled, setEnabled] = useState<boolean>(initialEnabled);
  const [allowRemoteLogin, setAllowRemoteLogin] = useState<boolean>(initialAllowRemoteLogin);
  const [unsupported, setUnsupported] = useState<boolean>(false);
  const [loading, setLoading] = useState<boolean>(false);
  const [switching, setSwitching] = useState<boolean>(false);
  const [notice, setNotice] = useState<string>("");
  const [err, setErr] = useState<string>("");
  const [loginModalOpen, setLoginModalOpen] = useState<boolean>(false);
  const [reloginAccount, setReloginAccount] = useState<CLIAccountSummary | null>(null);

  const reqSeqRef = useRef(0);
  const initialStatusRef = useRef(normalizeCLIStatus(initialStatus));
  const onAccountSwitchedRef = useRef(onAccountSwitched);
  onAccountSwitchedRef.current = onAccountSwitched;
  const mountedRef = useRef(true);
  const contextRef = useRef({ machineId, agent });
  contextRef.current = { machineId, agent };

  const isCurrentContext = useCallback(
    (targetMachineId: string, targetAgent: string) =>
      mountedRef.current &&
      contextRef.current.machineId === targetMachineId &&
      contextRef.current.agent === targetAgent,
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
    if (!supportedCLI || !machineId || !machineOnline) return;
    const targetMachineId = machineId;
    const targetAgent = agent;
    const seq = ++reqSeqRef.current;
    setLoading(true);
    setErr("");
    try {
      const resp = await client.listCLIAccounts(targetMachineId, { cli: targetAgent });
      if (seq !== reqSeqRef.current || !isCurrentContext(targetMachineId, targetAgent)) return;
      if (resp.error) {
        if (isUnsupportedAccountsError(resp.error)) {
          setUnsupported(true);
          setCLIStatus(null);
          return;
        }
        setErr(resp.error.message);
        return;
      }
      if (!resp.payload) {
        setUnsupported(true);
        return;
      }
      setUnsupported(false);
      setEnabled(resp.payload.enabled);
      setAllowRemoteLogin(resp.payload.allow_remote_login);
      const clis = Array.isArray(resp.payload.clis) ? resp.payload.clis : [];
      const found = normalizeCLIStatus(clis.find((c) => c.cli === targetAgent));
      setCLIStatus(found);
    } catch (e) {
      if (seq !== reqSeqRef.current || !isCurrentContext(targetMachineId, targetAgent)) return;
      setErr(e instanceof Error ? e.message : t("accounts.bar.errLoad"));
    } finally {
      if (seq === reqSeqRef.current && isCurrentContext(targetMachineId, targetAgent)) {
        setLoading(false);
      }
    }
  }, [agent, client, isCurrentContext, machineId, machineOnline, supportedCLI, t]);

  useEffect(() => {
    reqSeqRef.current += 1;
    setNotice("");
    setErr("");
    setSwitching(false);
    setLoginModalOpen(false);
    setReloginAccount(null);
    if (!supportedCLI || !machineId || !machineOnline) {
      setLoading(false);
      setCLIStatus(null);
      setUnsupported(false);
      return () => {
        reqSeqRef.current += 1;
      };
    }
    if (initialStatusRef.current) {
      const preset = initialStatusRef.current;
      initialStatusRef.current = null;
      setCLIStatus(preset);
      return () => {
        reqSeqRef.current += 1;
      };
    }
    setCLIStatus(null);
    setUnsupported(false);
    void loadAccounts();
    return () => {
      reqSeqRef.current += 1;
    };
  }, [agent, loadAccounts, machineId, machineOnline, supportedCLI]);

  useEffect(() => {
    if (!supportedCLI || !machineId || !machineOnline) return;
    return client.subscribeEvent((frame) => {
      const updated = extractAccountUpdatedEvent(frame, machineId, agent);
      if (!updated) return;
      const nextAccounts = Array.isArray(updated.accounts) ? updated.accounts : [];
      setCLIStatus((prev) =>
        prev
          ? {
              ...prev,
              active_account_id: updated.active_account_id,
              accounts: nextAccounts,
            }
          : {
              cli: updated.cli,
              supported: true,
              storage_backend: "file",
              active_account_id: updated.active_account_id,
              accounts: nextAccounts,
            }
      );
    });
  }, [agent, client, machineId, machineOnline, supportedCLI]);

  const activeAccount = useMemo(() => {
    if (!cliStatus || cliStatus.accounts.length === 0) return null;
    return (
      cliStatus.accounts.find((a) => a.account_id === cliStatus.active_account_id) ??
      cliStatus.accounts.find((a) => a.active) ??
      cliStatus.accounts[0] ??
      null
    );
  }, [cliStatus]);

  if (!supportedCLI || !machineOnline || unsupported || !enabled) {
    return null;
  }
  if (cliStatus && !cliStatus.supported) {
    return null;
  }

  const handleSwitch = async (nextAccountId: string) => {
    if (!nextAccountId || nextAccountId === activeAccount?.account_id) return;
    if (isRO) {
      setErr(t("accounts.bar.errReadOnly"));
      return;
    }
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    const targetMachineId = machineId;
    const targetAgent = agent;
    setSwitching(true);
    setErr("");
    setNotice("");
    try {
      const env = await vault.signWriteEnvelope(targetMachineId, ActionSwitchCLIAccount, {
        cli: targetAgent,
        account_id: nextAccountId,
      });
      if (!isCurrentContext(targetMachineId, targetAgent)) return;
      const resp = await client.switchCLIAccount(targetMachineId, env);
      if (!isCurrentContext(targetMachineId, targetAgent)) return;
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      if (resp.payload) {
        const switched = resp.payload.account;
        setCLIStatus((prev) =>
          prev
            ? {
                ...prev,
                active_account_id: switched.account_id,
                accounts: prev.accounts.map((a) =>
                  a.account_id === switched.account_id
                    ? { ...switched, active: true }
                    : { ...a, active: false }
                ),
              }
            : prev
        );
        if (resp.payload.deferred_until_idle) {
          setNotice(resp.payload.notice || t("accounts.section.noticeDeferred"));
        } else if (resp.payload.notice) {
          setNotice(resp.payload.notice);
        }
        if (resp.payload.runtime_recycled) {
          onAccountSwitchedRef.current();
        }
      }
    } catch (e) {
      if (!isCurrentContext(targetMachineId, targetAgent)) return;
      setErr(e instanceof Error ? e.message : t("accounts.section.errSwitch"));
    } finally {
      if (isCurrentContext(targetMachineId, targetAgent)) {
        setSwitching(false);
      }
    }
  };

  const needsRelogin =
    activeAccount?.status === "expired" || activeAccount?.status === "error";
  const accounts = cliStatus?.accounts ?? [];

  return (
    <div
      data-testid="new-session-account-bar"
      className="rounded-xl border border-line-subtle bg-surface-subtle px-3 py-2.5 space-y-2"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-1.5 min-w-0">
          <KeyRound className="h-3.5 w-3.5 text-accent-text shrink-0" />
          <span className="text-[11px] font-medium text-fg-muted">{t("accounts.bar.label")}</span>
          {activeAccount && (
            <>
              <AccountStatusDot
                status={activeAccount.status}
                message={activeAccount.status_message}
              />
              <AccountTierChip tier={activeAccount.tier} />
            </>
          )}
          {loading && !cliStatus && (
            <Loader2 className="h-3 w-3 animate-spin text-fg-muted" />
          )}
        </div>

        <div className="flex items-center gap-1.5 min-w-0">
          {accounts.length > 0 ? (
            <select
              aria-label={t("accounts.bar.selectAria")}
              value={activeAccount?.account_id ?? ""}
              disabled={switching || isRO}
              title={
                isRO ? t("accounts.section.roTitle") : t("accounts.bar.switchTitle")
              }
              onChange={(e) => void handleSwitch(e.target.value)}
              className="max-w-[200px] sm:max-w-[230px] rounded-lg bg-input border border-line px-2 py-1 text-xs text-fg disabled:opacity-50 focus:border-line-strong focus:outline-none truncate"
            >
              {accounts.map((acc) => (
                <option key={acc.account_id} value={acc.account_id}>
                  {formatAccountOptionLabel(acc, locale)}
                </option>
              ))}
            </select>
          ) : (
            !loading && (
              <span className="text-[11px] text-fg-muted">{t("accounts.bar.noSaved")}</span>
            )
          )}

          {allowRemoteLogin && (
            <button
              type="button"
              disabled={isRO || switching}
              title={
                isRO
                  ? t("accounts.bar.roSignInTitle")
                  : needsRelogin
                  ? t("accounts.section.reauthTitle")
                  : t("accounts.bar.signInAnotherTitle")
              }
              onClick={() => {
                setReloginAccount(needsRelogin ? activeAccount : null);
                setLoginModalOpen(true);
              }}
              className={`h-7 inline-flex items-center gap-1 rounded-lg border px-2 text-[11px] font-medium disabled:opacity-40 transition shrink-0 ${
                needsRelogin
                  ? "border-warning-line bg-warning-subtle text-warning hover:opacity-90"
                  : "border-line bg-surface text-fg-secondary hover:bg-hover hover:text-fg"
              }`}
            >
              {needsRelogin ? (
                <>
                  <RefreshCw className="h-3 w-3" />
                  <span>{t("accounts.section.relogin")}</span>
                </>
              ) : (
                <>
                  <Plus className="h-3 w-3" />
                  <span>{t("accounts.bar.login")}</span>
                </>
              )}
            </button>
          )}
        </div>
      </div>

      {/* Compact quota summary for active account */}
      {activeAccount?.quota && (
        <div className="flex flex-wrap items-center justify-between gap-2 pt-0.5">
          <span className="text-[10.5px] text-fg-muted truncate max-w-full">
            {activeAccount.email || activeAccount.label}
          </span>
          <AccountQuotaBadges quota={activeAccount.quota} compact />
        </div>
      )}

      {cliStatus?.warning && (
        <div className="rounded-lg border border-warning-line bg-warning-subtle px-2.5 py-1.5 text-[11px] text-warning flex items-start gap-1.5">
          <AlertTriangle className="h-3.5 w-3.5 shrink-0 mt-0.5" />
          <span>{cliStatus.warning}</span>
        </div>
      )}

      {notice && (
        <div
          role="status"
          data-testid="account-switch-notice"
          className="rounded-lg border border-info-line bg-info-subtle px-2.5 py-1.5 text-[11px] text-info flex items-start gap-1.5"
        >
          <Info className="h-3.5 w-3.5 shrink-0 mt-0.5" />
          <span>{notice}</span>
        </div>
      )}

      {err && (
        <div
          role="alert"
          className="rounded-lg border border-danger-line bg-danger-subtle px-2.5 py-1.5 text-[11px] text-danger break-words"
        >
          {err}
        </div>
      )}

      {loginModalOpen && (
        <HeadlessLoginModal
          client={client}
          vault={vault}
          machineId={machineId}
          cli={agent}
          accountId={reloginAccount?.account_id}
          initialLabel={reloginAccount?.label ?? ""}
          activateOnSuccess
          readonly={isRO}
          onRequestUnlock={onRequestUnlock}
          onCompleted={() => {
            void loadAccounts();
            onAccountSwitchedRef.current();
          }}
          onClose={() => {
            setLoginModalOpen(false);
            setReloginAccount(null);
          }}
        />
      )}
    </div>
  );
}
