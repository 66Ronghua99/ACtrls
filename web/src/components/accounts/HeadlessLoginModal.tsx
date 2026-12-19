import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  Copy,
  ExternalLink,
  KeyRound,
  Loader2,
  X,
} from "lucide-react";
import {
  ActionCancelCLILogin,
  ActionStartCLILogin,
  ActionSubmitCLILoginCode,
  EventCLILoginUpdated,
  type CLIAccountCLI,
  type CLILoginFlowView,
  type CLILoginUpdatedEvent,
  type HydraClient,
  type StartCLILoginRequest,
  type VaultKeyManager,
  type WireFrame,
} from "@hydra/protocol";
import { useTranslation } from "../../i18n/index.js";

const POLL_INTERVAL_MS = 3000;

export function isSafeHttpUrl(raw?: string): boolean {
  if (!raw) return false;
  try {
    const parsed = new URL(raw);
    return parsed.protocol === "https:" || parsed.protocol === "http:";
  } catch {
    return false;
  }
}

export function isTerminalLoginState(state?: string): boolean {
  return (
    state === "succeeded" ||
    state === "failed" ||
    state === "cancelled" ||
    state === "expired"
  );
}

export function shouldAcceptLoginFlowUpdate(
  prev: CLILoginFlowView | null,
  next: CLILoginFlowView
): boolean {
  if (!prev || prev.flow_id !== next.flow_id) return true;
  if (isTerminalLoginState(prev.state)) return false;
  if (next.updated_at > 0 && prev.updated_at > next.updated_at) return false;
  return true;
}

export function extractLoginUpdatedFlow(
  frame: WireFrame,
  machineId: string,
  flowId: string
): CLILoginFlowView | null {
  if (frame.type !== "event" || frame.action !== EventCLILoginUpdated) {
    return null;
  }
  const payload = frame.payload as CLILoginUpdatedEvent | undefined;
  if (!payload || !payload.flow) return null;
  if (payload.machine_id !== machineId || payload.flow.flow_id !== flowId) {
    return null;
  }
  return payload.flow;
}

export interface HeadlessLoginModalProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machineId: string;
  cli: CLIAccountCLI;
  accountId?: string;
  initialLabel?: string;
  activateOnSuccess?: boolean;
  readonly?: boolean;
  initialFlow?: CLILoginFlowView | null;
  onRequestUnlock: () => void;
  onCompleted?: (flow: CLILoginFlowView) => void;
  onClose: () => void;
}

export function HeadlessLoginModal({
  client,
  vault,
  machineId,
  cli,
  accountId,
  initialLabel = "",
  activateOnSuccess = true,
  readonly = false,
  initialFlow = null,
  onRequestUnlock,
  onCompleted,
  onClose,
}: HeadlessLoginModalProps) {
  const { t } = useTranslation();
  const [label, setLabel] = useState(initialLabel);
  const [flow, setFlow] = useState<CLILoginFlowView | null>(initialFlow);
  const [authCode, setAuthCode] = useState("");
  const [starting, setStarting] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [cancelling, setCancelling] = useState(false);
  const [copiedKey, setCopiedKey] = useState<"code" | "url" | null>(null);
  const [err, setErr] = useState("");

  const flowRef = useRef<CLILoginFlowView | null>(flow);
  flowRef.current = flow;
  const completedFlowIdRef = useRef<string | null>(null);
  const onCompletedRef = useRef(onCompleted);
  onCompletedRef.current = onCompleted;
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const mountedRef = useRef(true);
  const modalRef = useRef<HTMLDivElement | null>(null);

  const isRelogin = Boolean(accountId);
  const cliTitle = cli === "codex" ? "Codex" : cli === "agy" ? "Antigravity (agy)" : cli;

  const notifyIfSucceeded = useCallback((nextFlow: CLILoginFlowView) => {
    if (nextFlow.state === "succeeded" && completedFlowIdRef.current !== nextFlow.flow_id) {
      completedFlowIdRef.current = nextFlow.flow_id;
      setAuthCode("");
      onCompletedRef.current?.(nextFlow);
    }
  }, []);

  const applyFlowUpdate = useCallback(
    (nextFlow: CLILoginFlowView) => {
      if (!shouldAcceptLoginFlowUpdate(flowRef.current, nextFlow)) return;
      flowRef.current = nextFlow;
      setFlow((prev) => (shouldAcceptLoginFlowUpdate(prev, nextFlow) ? nextFlow : prev));
      notifyIfSucceeded(nextFlow);
    },
    [notifyIfSucceeded]
  );

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      if (copyTimerRef.current) {
        clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  // Subscribe to live cli_account.login_updated events and poll as fallback while flow is active.
  const activeFlowId = flow && !isTerminalLoginState(flow.state) ? flow.flow_id : null;
  useEffect(() => {
    if (!activeFlowId) return;
    let disposed = false;

    const unsubscribe = client.subscribeEvent((frame) => {
      if (disposed) return;
      const updated = extractLoginUpdatedFlow(frame, machineId, activeFlowId);
      if (!updated) return;
      applyFlowUpdate(updated);
    });

    const poll = async () => {
      try {
        const resp = await client.getCLILoginStatus(machineId, { flow_id: activeFlowId });
        if (disposed || resp.error || !resp.payload?.flow) return;
        applyFlowUpdate(resp.payload.flow);
      } catch {
        // Ignore transient polling failures; next tick or WS event will update.
      }
    };

    const timer = setInterval(() => {
      void poll();
    }, POLL_INTERVAL_MS);

    return () => {
      disposed = true;
      unsubscribe();
      clearInterval(timer);
    };
  }, [activeFlowId, applyFlowUpdate, client, machineId]);

  const handleCopy = async (value: string, key: "code" | "url") => {
    try {
      await navigator.clipboard.writeText(value);
      if (!mountedRef.current) return;
      setCopiedKey(key);
      if (copyTimerRef.current) clearTimeout(copyTimerRef.current);
      copyTimerRef.current = setTimeout(() => {
        if (mountedRef.current) {
          setCopiedKey(null);
        }
      }, 1800);
    } catch {
      if (mountedRef.current) {
        setErr(t("accounts.login.errCopy"));
      }
    }
  };

  const handleStart = async () => {
    if (readonly) {
      setErr(t("accounts.login.roBanner"));
      return;
    }
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setStarting(true);
    setErr("");
    try {
      const req: StartCLILoginRequest = {
        cli,
        activate_on_success: activateOnSuccess,
      };
      const trimmedLabel = label.trim();
      if (trimmedLabel) {
        req.label = trimmedLabel;
      }
      if (accountId) {
        req.account_id = accountId;
      }
      const env = await vault.signWriteEnvelope(machineId, ActionStartCLILogin, req);
      const resp = await client.startCLILogin(machineId, env);
      if (!mountedRef.current) return;
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      if (resp.payload?.flow) {
        applyFlowUpdate(resp.payload.flow);
      } else {
        setErr(t("accounts.login.errEmptyResponse"));
      }
    } catch (e) {
      if (mountedRef.current) {
        setErr(e instanceof Error ? e.message : t("accounts.login.errStart"));
      }
    } finally {
      if (mountedRef.current) {
        setStarting(false);
      }
    }
  };

  const handleSubmitCode = async () => {
    const currentFlow = flowRef.current;
    const trimmedCode = authCode.trim();
    if (!currentFlow || !trimmedCode) return;
    if (readonly) {
      setErr(t("accounts.login.errReadOnlyShort"));
      return;
    }
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setSubmitting(true);
    setErr("");
    try {
      const env = await vault.signWriteEnvelope(machineId, ActionSubmitCLILoginCode, {
        flow_id: currentFlow.flow_id,
        code: trimmedCode,
      });
      const resp = await client.submitCLILoginCode(machineId, env);
      if (!mountedRef.current) return;
      setAuthCode("");
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      if (resp.payload?.flow) {
        applyFlowUpdate(resp.payload.flow);
      }
    } catch (e) {
      if (mountedRef.current) {
        setErr(e instanceof Error ? e.message : t("accounts.login.errSubmitCode"));
      }
    } finally {
      if (mountedRef.current) {
        setSubmitting(false);
      }
    }
  };

  const handleCancelAndClose = useCallback(async () => {
    if (!mountedRef.current) return;
    const currentFlow = flowRef.current;
    setAuthCode("");
    if (currentFlow && !isTerminalLoginState(currentFlow.state)) {
      if (!readonly && vault.isUnlocked()) {
        setCancelling(true);
        try {
          const env = await vault.signWriteEnvelope(machineId, ActionCancelCLILogin, {
            flow_id: currentFlow.flow_id,
          });
          if (!mountedRef.current) return;
          await client.cancelCLILogin(machineId, env);
        } catch {
          // Best-effort cancellation on close; do not trap the user in the modal.
        } finally {
          if (mountedRef.current) {
            setCancelling(false);
          }
        }
      }
    }
    if (mountedRef.current) {
      onClose();
    }
  }, [client, machineId, onClose, readonly, vault]);

  useEffect(() => {
    if (typeof window === "undefined") return;
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        if (typeof document !== "undefined" && modalRef.current) {
          const dialogs = document.querySelectorAll('[role="dialog"]');
          if (dialogs.length > 0 && dialogs[dialogs.length - 1] !== modalRef.current) {
            return;
          }
        }
        ev.preventDefault();
        ev.stopPropagation();
        if (!starting && !submitting && !cancelling) {
          void handleCancelAndClose();
        }
      }
    };
    window.addEventListener("keydown", onKeyDown, true);
    return () => window.removeEventListener("keydown", onKeyDown, true);
  }, [cancelling, handleCancelAndClose, starting, submitting]);

  const safeAuthUrl = flow?.auth_url && isSafeHttpUrl(flow.auth_url) ? flow.auth_url : null;
  const isUrlCodeMode =
    flow?.mode === "url_code" || Boolean(flow?.needs_code_input);
  const isFlowActive = Boolean(flow && !isTerminalLoginState(flow.state));

  return (
    <div
      ref={modalRef}
      className="fixed inset-0 z-[60] flex items-end sm:items-center justify-center bg-overlay backdrop-blur-xs p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label={
        isRelogin
          ? t("accounts.login.reloginAria", { cli: cliTitle })
          : t("accounts.login.signinAria", { cli: cliTitle })
      }
      data-testid="headless-login-modal"
      onClick={(e) => {
        if (e.target === e.currentTarget && !starting && !submitting && !cancelling) {
          void handleCancelAndClose();
        }
      }}
    >
      <div className="w-full sm:max-w-md rounded-t-2xl sm:rounded-2xl border border-line bg-surface text-fg p-5 space-y-4 shadow-2xl safe-pb">
        {/* Header */}
        <div className="flex items-center justify-between gap-3">
          <div className="flex items-center gap-2 min-w-0">
            <KeyRound className="h-4 w-4 text-accent-text shrink-0" />
            <div className="min-w-0">
              <h3 className="text-sm font-semibold tracking-tight text-fg truncate">
                {isRelogin
                  ? t("accounts.login.reloginHeading", { cli: cliTitle })
                  : t("accounts.login.signinHeading", { cli: cliTitle })}
              </h3>
              <p className="text-[11px] text-fg-muted truncate">
                {t("accounts.login.subtitle")}
              </p>
            </div>
          </div>
          <button
            type="button"
            disabled={starting || submitting || cancelling}
            onClick={() => void handleCancelAndClose()}
            aria-label={t("accounts.login.closeAria")}
            className="rounded-lg p-1.5 text-fg-muted hover:bg-hover hover:text-fg disabled:opacity-40 transition"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {err && (
          <div
            role="alert"
            className="rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger break-words"
          >
            {err}
          </div>
        )}

        {readonly && (
          <div className="rounded-lg border border-warning-line bg-warning-subtle px-3 py-2 text-xs text-warning flex items-center gap-2">
            <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
            <span>{t("accounts.login.roBanner")}</span>
          </div>
        )}

        {/* Step 1: Before starting login */}
        {!flow && (
          <div className="space-y-3">
            <div className="space-y-1.5">
              <label
                htmlFor="hydra-account-label-input"
                className="block text-[11px] font-medium text-fg-muted"
              >
                {t("accounts.login.labelOptional")}
              </label>
              <input
                id="hydra-account-label-input"
                type="text"
                value={label}
                disabled={starting || readonly}
                onChange={(e) => setLabel(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    void handleStart();
                  }
                }}
                placeholder={
                  cli === "codex"
                    ? t("accounts.login.placeholderCodex")
                    : t("accounts.login.placeholderAgy")
                }
                className="w-full rounded-lg bg-input border border-line px-3 py-2 text-xs text-fg placeholder:text-fg-faint focus:border-line-strong focus:outline-none disabled:opacity-50"
              />
            </div>

            <p className="text-[11.5px] text-fg-muted leading-relaxed">
              {cli === "codex"
                ? t("accounts.login.descCodex")
                : t("accounts.login.descAgy")}
            </p>

            <div className="flex justify-end gap-2 pt-1">
              <button
                type="button"
                disabled={starting}
                onClick={() => void handleCancelAndClose()}
                className="rounded-lg px-3 py-1.5 text-xs text-fg-muted hover:text-fg transition"
              >
                {t("common.cancel")}
              </button>
              <button
                type="button"
                disabled={starting || readonly}
                onClick={() => void handleStart()}
                className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3.5 py-1.5 text-xs font-semibold text-accent-fg transition"
              >
                {starting && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
                <span>
                  {starting
                    ? t("accounts.login.starting")
                    : isRelogin
                    ? t("accounts.login.startRelogin")
                    : t("accounts.login.startLogin")}
                </span>
              </button>
            </div>
          </div>
        )}

        {/* Step 2: Active flow */}
        {flow && isFlowActive && (
          <div className="space-y-3.5">
            {/* Live state indicator */}
            <div className="flex items-center gap-2 rounded-lg border border-info-line bg-info-subtle px-3 py-2 text-xs text-info">
              <Loader2 className="h-3.5 w-3.5 animate-spin shrink-0" />
              <span className="truncate">
                {flow.state === "verifying"
                  ? t("accounts.login.verifying")
                  : flow.state === "starting"
                  ? t("accounts.login.initializing")
                  : flow.message || t("accounts.login.waitingBrowser")}
              </span>
            </div>

            {/* Verification / OAuth URL */}
            {safeAuthUrl && (
              <div className="space-y-1.5">
                <div className="text-[11px] font-medium text-fg-muted">
                  {t("accounts.login.stepOpenUrl")}
                </div>
                <div className="flex items-center gap-1.5">
                  <a
                    href={safeAuthUrl}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="flex-1 min-w-0 inline-flex items-center justify-between gap-2 rounded-lg border border-accent-line bg-accent-subtle px-3 py-2 text-xs font-medium text-accent-text hover:opacity-90 transition"
                  >
                    <span className="truncate font-mono">{safeAuthUrl}</span>
                    <ExternalLink className="h-3.5 w-3.5 shrink-0" />
                  </a>
                  <button
                    type="button"
                    onClick={() => void handleCopy(safeAuthUrl, "url")}
                    title={t("accounts.login.copyUrlTitle")}
                    aria-label={t("accounts.login.copyUrlAria")}
                    className="h-9 px-2.5 inline-flex items-center gap-1 rounded-lg border border-line bg-surface-subtle hover:bg-hover text-xs text-fg-secondary hover:text-fg transition shrink-0"
                  >
                    {copiedKey === "url" ? (
                      <Check className="h-3.5 w-3.5 text-success" />
                    ) : (
                      <Copy className="h-3.5 w-3.5" />
                    )}
                  </button>
                </div>
              </div>
            )}

            {/* Codex device_auth one-time user_code */}
            {flow.user_code && (
              <div className="space-y-1.5">
                <div className="text-[11px] font-medium text-fg-muted">
                  {t("accounts.login.stepEnterCode")}
                </div>
                <div className="flex items-center justify-between gap-2 rounded-xl border border-line bg-surface-subtle px-3.5 py-2.5">
                  <span
                    data-testid="device-user-code"
                    className="font-mono text-lg font-bold tracking-widest text-fg select-all"
                  >
                    {flow.user_code}
                  </span>
                  <button
                    type="button"
                    onClick={() => void handleCopy(flow.user_code ?? "", "code")}
                    className="inline-flex items-center gap-1.5 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1.5 text-xs font-medium text-fg-secondary hover:text-fg transition"
                  >
                    {copiedKey === "code" ? (
                      <>
                        <Check className="h-3.5 w-3.5 text-success" />
                        <span>{t("accounts.login.copied")}</span>
                      </>
                    ) : (
                      <>
                        <Copy className="h-3.5 w-3.5" />
                        <span>{t("accounts.login.copyCode")}</span>
                      </>
                    )}
                  </button>
                </div>
              </div>
            )}

            {/* Antigravity url_code input */}
            {isUrlCodeMode && (
              <div className="space-y-1.5">
                <label
                  htmlFor="hydra-oauth-code-input"
                  className="block text-[11px] font-medium text-fg-muted"
                >
                  {t("accounts.login.stepPasteCode")}
                </label>
                <div className="flex items-center gap-2">
                  <input
                    id="hydra-oauth-code-input"
                    type="text"
                    autoComplete="off"
                    spellCheck={false}
                    value={authCode}
                    disabled={submitting || readonly || flow.state === "verifying"}
                    onChange={(e) => setAuthCode(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        void handleSubmitCode();
                      }
                    }}
                    placeholder={t("accounts.login.pasteCodePlaceholder")}
                    className="flex-1 min-w-0 rounded-lg bg-input border border-line px-3 py-2 text-xs font-mono text-fg placeholder:text-fg-faint focus:border-line-strong focus:outline-none disabled:opacity-50"
                  />
                  <button
                    type="button"
                    disabled={
                      submitting ||
                      readonly ||
                      !authCode.trim() ||
                      flow.state === "verifying"
                    }
                    onClick={() => void handleSubmitCode()}
                    className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3 py-2 text-xs font-semibold text-accent-fg transition shrink-0"
                  >
                    {submitting && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
                    <span>
                      {submitting
                        ? t("accounts.login.verifyingBtn")
                        : t("accounts.login.submitCode")}
                    </span>
                  </button>
                </div>
              </div>
            )}

            <div className="flex justify-end pt-1">
              <button
                type="button"
                disabled={cancelling || submitting}
                onClick={() => void handleCancelAndClose()}
                className="rounded-lg border border-line bg-surface-subtle hover:bg-hover disabled:opacity-40 px-3 py-1.5 text-xs font-medium text-fg-secondary hover:text-fg transition"
              >
                {cancelling ? t("accounts.login.cancelling") : t("common.cancel")}
              </button>
            </div>
          </div>
        )}

        {/* Step 3: Terminal states */}
        {flow && isTerminalLoginState(flow.state) && (
          <div className="space-y-3.5">
            {flow.state === "succeeded" ? (
              <div className="rounded-xl border border-success-line bg-success-subtle px-3.5 py-3 text-xs text-success flex items-start gap-2.5">
                <CheckCircle2 className="h-4 w-4 shrink-0 mt-0.5" />
                <div className="space-y-0.5">
                  <div className="font-semibold">{t("accounts.login.connectedTitle")}</div>
                  <div className="opacity-90">
                    {flow.message || t("accounts.login.connectedDefault", { cli: cliTitle })}
                  </div>
                </div>
              </div>
            ) : (
              <div className="rounded-xl border border-danger-line bg-danger-subtle px-3.5 py-3 text-xs text-danger flex items-start gap-2.5">
                <AlertTriangle className="h-4 w-4 shrink-0 mt-0.5" />
                <div className="space-y-0.5">
                  <div className="font-semibold">
                    {flow.state === "expired"
                      ? t("accounts.login.expiredTitle")
                      : flow.state === "cancelled"
                      ? t("accounts.login.cancelledTitle")
                      : t("accounts.login.failedTitle")}
                  </div>
                  {flow.message && <div className="opacity-90 break-words">{flow.message}</div>}
                </div>
              </div>
            )}

            <div className="flex justify-end gap-2">
              {flow.state !== "succeeded" && !readonly && (
                <button
                  type="button"
                  onClick={() => {
                    setFlow(null);
                    setAuthCode("");
                    setErr("");
                  }}
                  className="rounded-lg border border-line bg-surface-subtle hover:bg-hover px-3 py-1.5 text-xs font-medium text-fg-secondary hover:text-fg transition"
                >
                  {t("accounts.login.tryAgain")}
                </button>
              )}
              <button
                type="button"
                onClick={onClose}
                className="rounded-lg bg-accent hover:bg-accent-hover px-3.5 py-1.5 text-xs font-semibold text-accent-fg transition"
              >
                {t("accounts.login.done")}
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
