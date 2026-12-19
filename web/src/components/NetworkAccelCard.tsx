import React, { useCallback, useEffect, useId, useRef, useState } from "react";
import {
  AlertTriangle,
  CheckCircle2,
  Globe,
  KeyRound,
  Loader2,
  Lock,
  RefreshCw,
  Save,
  ShieldCheck,
  ShieldOff,
} from "lucide-react";
import type {
  HydraClient,
  MachineInfo,
  NetworkAccelConfigView,
  NetworkAccelMode,
  SetHubNetworkConfigPayload,
  SetMachineNetworkConfigPayload,
  VaultKeyManager,
} from "@hydra/protocol";
import {
  buildSignedSetHubNetworkConfig,
  buildSignedSetMachineNetworkConfig,
  validateNetworkAccelForm,
} from "../utils/systemUpdates.js";
import {
  DEFAULT_LOCALE,
  translate,
  useTranslation,
  type Locale,
  type MessageKey,
} from "../i18n/index.js";

const MODE_BADGE_KEYS: Record<string, MessageKey> = {
  direct: "networkAccel.mode.direct",
  proxy: "networkAccel.mode.proxy",
  mirror: "networkAccel.mode.mirror",
};

export interface NetworkAccelCardProps {
  target: "hub" | "machine";
  client: HydraClient;
  vault: VaultKeyManager;
  machine?: MachineInfo | null;
  onRequestUnlock: () => void;
  initialConfig?: NetworkAccelConfigView | null;
  onConfigSaved?: (config: NetworkAccelConfigView) => void;
  title?: string;
}

function modeBadgeLabel(
  mode: NetworkAccelMode | string | undefined,
  locale: Locale = DEFAULT_LOCALE
): string {
  const key = mode && Object.hasOwn(MODE_BADGE_KEYS, mode)
    ? MODE_BADGE_KEYS[mode]!
    : "networkAccel.mode.direct";
  return translate(locale, key);
}

function modeBadgeClass(mode: NetworkAccelMode | string | undefined): string {
  switch (mode) {
    case "proxy":
      return "border-info-line bg-info-subtle text-info";
    case "mirror":
      return "border-success-line bg-success-subtle text-success";
    default:
      return "border-line bg-elevated text-fg-secondary";
  }
}

const MODE_OPTIONS: Array<{
  id: NetworkAccelMode;
  labelKey: MessageKey;
  hubHintKey: MessageKey;
  machineHintKey: MessageKey;
}> = [
  {
    id: "direct",
    labelKey: "networkAccel.option.direct.label",
    hubHintKey: "networkAccel.option.direct.hubHint",
    machineHintKey: "networkAccel.option.direct.machineHint",
  },
  {
    id: "proxy",
    labelKey: "networkAccel.option.proxy.label",
    hubHintKey: "networkAccel.option.proxy.hubHint",
    machineHintKey: "networkAccel.option.proxy.machineHint",
  },
  {
    id: "mirror",
    labelKey: "networkAccel.option.mirror.label",
    hubHintKey: "networkAccel.option.mirror.hubHint",
    machineHintKey: "networkAccel.option.mirror.machineHint",
  },
];

export function NetworkAccelCard({
  target,
  client,
  vault,
  machine = null,
  onRequestUnlock,
  initialConfig = null,
  onConfigSaved,
  title,
}: NetworkAccelCardProps) {
  const { t, locale } = useTranslation();
  const idPrefix = useId();
  const machineId = target === "machine" ? (machine?.machine_id ?? null) : null;
  const machineOnline = target === "machine" ? Boolean(machine?.online) : true;
  const isOffline = target === "machine" && (!machine || !machine.online);
  const isReadOnly = target === "machine" && Boolean(machine?.online) && machine?.mode === "readonly";
  const targetKey = target === "hub" ? "hub" : (machineId ?? "none");

  const [config, setConfig] = useState<NetworkAccelConfigView | null>(initialConfig);
  const [mode, setMode] = useState<NetworkAccelMode>(() => initialConfig?.mode ?? "direct");
  const [proxyUrl, setProxyUrl] = useState<string>(() => initialConfig?.proxy_url ?? "");
  const [mirrorUrl, setMirrorUrl] = useState<string>(() => initialConfig?.mirror_url ?? "");
  const [noProxy, setNoProxy] = useState<string>(() => initialConfig?.no_proxy ?? "");
  const [applyToRuntimes, setApplyToRuntimes] = useState<boolean>(() =>
    Boolean(initialConfig?.apply_to_runtimes)
  );
  const [preserveCredentials, setPreserveCredentials] = useState<boolean>(() =>
    Boolean(initialConfig?.has_proxy_credentials)
  );
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [err, setErr] = useState("");
  const [validationErr, setValidationErr] = useState("");
  const [notice, setNotice] = useState("");

  const reqSeqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);
  const activeTargetKeyRef = useRef(targetKey);
  activeTargetKeyRef.current = targetKey;
  const onConfigSavedRef = useRef(onConfigSaved);
  onConfigSavedRef.current = onConfigSaved;
  const initialConfigRef = useRef(initialConfig);
  initialConfigRef.current = initialConfig;

  const hydrateFromConfig = useCallback((cfg: NetworkAccelConfigView | null) => {
    setConfig(cfg);
    setMode(cfg?.mode ?? "direct");
    setProxyUrl(cfg?.proxy_url ?? "");
    setMirrorUrl(cfg?.mirror_url ?? "");
    setNoProxy(cfg?.no_proxy ?? "");
    setApplyToRuntimes(Boolean(cfg?.apply_to_runtimes));
    setPreserveCredentials(Boolean(cfg?.has_proxy_credentials));
    setValidationErr("");
  }, []);

  const loadConfig = useCallback(async () => {
    if (target === "machine" && (!machineId || !machineOnline)) {
      return;
    }
    abortRef.current?.abort();
    const ctrl = new AbortController();
    abortRef.current = ctrl;
    const seq = ++reqSeqRef.current;

    setLoading(true);
    setErr("");
    setValidationErr("");
    try {
      if (target === "hub") {
        const view = await client.getHubNetworkConfig(ctrl.signal);
        if (seq !== reqSeqRef.current) return;
        hydrateFromConfig(view);
      } else if (machineId) {
        const resp = await client.getMachineNetworkConfig(machineId);
        if (seq !== reqSeqRef.current) return;
        if (resp.error) {
          setErr(resp.error.message);
          return;
        }
        if (resp.payload) {
          hydrateFromConfig(resp.payload);
        }
      }
    } catch (e) {
      if (seq !== reqSeqRef.current || ctrl.signal.aborted) return;
      setErr(e instanceof Error ? e.message : t("networkAccel.errLoad"));
    } finally {
      if (seq === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, [client, hydrateFromConfig, machineId, machineOnline, target, t]);

  useEffect(() => {
    reqSeqRef.current += 1;
    abortRef.current?.abort();
    setLoading(false);
    setErr("");
    setNotice("");
    setValidationErr("");
    if (initialConfigRef.current) {
      hydrateFromConfig(initialConfigRef.current);
      return () => {
        abortRef.current?.abort();
      };
    }
    hydrateFromConfig(null);
    if (target === "hub" || (machineId && machineOnline)) {
      void loadConfig();
    }
    return () => {
      abortRef.current?.abort();
    };
  }, [target, targetKey, machineId, machineOnline, hydrateFromConfig, loadConfig]);

  const handleSelectMode = (nextMode: NetworkAccelMode) => {
    if (isEditingDisabled) return;
    setMode(nextMode);
    setValidationErr("");
    setErr("");
    setNotice("");
    if (target === "machine" && nextMode === "proxy" && mode !== "proxy") {
      setApplyToRuntimes(config?.mode === "proxy" ? Boolean(config.apply_to_runtimes) : true);
    }
  };

  const handleProxyUrlChange = (value: string) => {
    setProxyUrl(value);
    setPreserveCredentials(false);
    setValidationErr("");
    setErr("");
    setNotice("");
  };

  const handleSave = async () => {
    if (isOffline || isReadOnly || saving) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }

    const effectivePreserve = mode === "proxy" && preserveCredentials;
    const preErr = validateNetworkAccelForm(
      {
        mode,
        proxyUrl,
        mirrorUrl,
        preserveProxyCredentials: effectivePreserve,
        noProxy: target === "machine" && mode === "proxy" ? noProxy : undefined,
      },
      locale
    );
    if (preErr) {
      setValidationErr(preErr);
      setNotice("");
      return;
    }

    const saveTargetKey = targetKey;
    setSaving(true);
    setValidationErr("");
    setErr("");
    setNotice("");
    try {
      if (target === "hub") {
        const trimmedProxy = proxyUrl.trim();
        const trimmedMirror = mirrorUrl.trim();
        const payload: SetHubNetworkConfigPayload =
          mode === "direct"
            ? { mode: "direct" }
            : mode === "proxy"
            ? {
                mode: "proxy",
                ...(trimmedProxy ? { proxy_url: trimmedProxy } : {}),
                ...(effectivePreserve ? { preserve_proxy_credentials: true } : {}),
              }
            : {
                mode: "mirror",
                mirror_url: trimmedMirror,
              };
        const envelope = await buildSignedSetHubNetworkConfig(vault, payload);
        const updated = await client.setHubNetworkConfig(envelope);
        if (activeTargetKeyRef.current !== saveTargetKey) return;
        hydrateFromConfig(updated);
        onConfigSavedRef.current?.(updated);
        setNotice(t("networkAccel.noticeHubSaved"));
      } else if (machine) {
        const trimmedProxy = proxyUrl.trim();
        const trimmedMirror = mirrorUrl.trim();
        const trimmedNoProxy = noProxy.trim();
        const payload: SetMachineNetworkConfigPayload =
          mode === "direct"
            ? { mode: "direct", apply_to_runtimes: false }
            : mode === "proxy"
            ? {
                mode: "proxy",
                ...(trimmedProxy ? { proxy_url: trimmedProxy } : {}),
                ...(effectivePreserve ? { preserve_proxy_credentials: true } : {}),
                ...(trimmedNoProxy ? { no_proxy: trimmedNoProxy } : {}),
                apply_to_runtimes: applyToRuntimes,
              }
            : {
                mode: "mirror",
                mirror_url: trimmedMirror,
                apply_to_runtimes: false,
              };
        const envelope = await buildSignedSetMachineNetworkConfig(
          vault,
          machine.machine_id,
          payload
        );
        const resp = await client.setMachineNetworkConfig(machine.machine_id, envelope);
        if (activeTargetKeyRef.current !== saveTargetKey) return;
        if (resp.error) {
          setErr(resp.error.message);
          return;
        }
        if (resp.payload) {
          hydrateFromConfig(resp.payload);
          onConfigSavedRef.current?.(resp.payload);
          setNotice(t("networkAccel.noticeMachineSaved", { name: machine.name }));
        }
      }
    } catch (e) {
      if (activeTargetKeyRef.current !== saveTargetKey) return;
      setErr(e instanceof Error ? e.message : t("networkAccel.errSave"));
    } finally {
      if (activeTargetKeyRef.current === saveTargetKey) {
        setSaving(false);
      }
    }
  };

  const isEditingDisabled = isOffline || isReadOnly || saving;
  const vaultUnlocked = vault.isUnlocked();
  const displayMode = config?.mode ?? mode;
  const cardTitle =
    title ?? (target === "hub" ? t("networkAccel.titleHub") : t("networkAccel.titleMachine"));
  const proxyInputId = `${idPrefix}-proxy-url`;
  const noProxyInputId = `${idPrefix}-no-proxy`;
  const mirrorInputId = `${idPrefix}-mirror-url`;

  return (
    <div
      data-testid={target === "hub" ? "hub-network-accel-card" : "machine-network-accel-card"}
      className="rounded-xl border border-line-subtle bg-surface-subtle p-4 space-y-3"
    >
      {/* Card Header */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <Globe className="h-3.5 w-3.5 text-accent-text shrink-0" />
          <span className="text-xs font-semibold text-fg">{cardTitle}</span>
          <span
            data-testid={`${target}-network-mode-badge`}
            className={`rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${modeBadgeClass(
              displayMode
            )}`}
          >
            {modeBadgeLabel(displayMode, locale)}
          </span>
          {config?.effective_source && (
            <span
              data-testid={`${target}-network-source-badge`}
              title={t("networkAccel.effectiveSourceTitle", { source: config.effective_source })}
              className="rounded-md border border-line-subtle bg-surface px-1.5 py-0.5 font-mono text-[10px] text-fg-muted"
            >
              {config.effective_source}
            </span>
          )}
        </div>

        <button
          type="button"
          disabled={loading || saving || isOffline}
          onClick={() => void loadConfig()}
          title={
            target === "hub"
              ? t("networkAccel.refreshHubAria")
              : t("networkAccel.refreshMachineAria")
          }
          aria-label={
            target === "hub"
              ? t("networkAccel.refreshHubAria")
              : t("networkAccel.refreshMachineAria")
          }
          className="h-7 px-2 inline-flex items-center gap-1.5 rounded-lg border border-line text-[11px] text-fg-muted hover:bg-hover hover:text-fg disabled:opacity-40 transition shrink-0"
        >
          <RefreshCw className={`h-3 w-3 ${loading ? "animate-spin" : ""}`} />
          <span>{t("common.refresh")}</span>
        </button>
      </div>

      {/* Machine Offline / Read-Only Guards */}
      {isOffline && (
        <div className="rounded-lg border border-dashed border-line bg-canvas px-3 py-2.5 text-xs text-fg-muted flex items-center gap-2">
          <AlertTriangle className="h-3.5 w-3.5 text-fg-muted shrink-0" />
          <span>
            {machine
              ? t("networkAccel.offlineNamed", { name: machine.name })
              : t("networkAccel.offlineSelect")}
          </span>
        </div>
      )}

      {isReadOnly && (
        <div className="rounded-lg border border-warning-line bg-warning-subtle px-3 py-2.5 text-xs text-warning flex items-center gap-2">
          <ShieldOff className="h-3.5 w-3.5 text-warning shrink-0" />
          <span>{t("networkAccel.roBanner")}</span>
        </div>
      )}

      {/* Mode Selector */}
      <div
        role="radiogroup"
        aria-label={t("networkAccel.modeGroupAria", { title: cardTitle })}
        className="grid grid-cols-1 sm:grid-cols-3 gap-2"
      >
        {MODE_OPTIONS.map((opt) => {
          const selected = mode === opt.id;
          return (
            <button
              key={opt.id}
              type="button"
              role="radio"
              aria-checked={selected}
              disabled={isEditingDisabled}
              onClick={() => handleSelectMode(opt.id)}
              className={`rounded-lg border p-2.5 text-left transition disabled:opacity-55 disabled:cursor-not-allowed ${
                selected
                  ? "border-accent-line bg-accent-subtle text-fg"
                  : "border-line-subtle bg-canvas text-fg-secondary hover:border-line"
              }`}
            >
              <div className="text-xs font-semibold">{t(opt.labelKey)}</div>
              <div className="text-[11px] text-fg-muted mt-0.5 leading-snug">
                {target === "hub" ? t(opt.hubHintKey) : t(opt.machineHintKey)}
              </div>
            </button>
          );
        })}
      </div>

      {/* Mode-Specific Inputs */}
      {mode === "direct" && (
        <div className="rounded-lg border border-line-subtle bg-canvas px-3 py-2 text-[11.5px] text-fg-muted flex items-center gap-2">
          <ShieldCheck className="h-3.5 w-3.5 text-success shrink-0" />
          <span>{t("networkAccel.directDesc")}</span>
        </div>
      )}

      {mode === "proxy" && (
        <div className="space-y-3 rounded-lg border border-line-subtle bg-canvas p-3">
          <div className="space-y-1.5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <label htmlFor={proxyInputId} className="text-[11.5px] font-medium text-fg-secondary">
                {t("networkAccel.proxyUrlLabel")}
              </label>
              {preserveCredentials && (
                <span
                  data-testid={`${target}-preserved-credentials-badge`}
                  className="inline-flex items-center gap-1 rounded-md border border-success-line bg-success-subtle px-2 py-0.5 text-[10.5px] font-medium text-success"
                >
                  <KeyRound className="h-3 w-3 shrink-0" />
                  <span>{t("networkAccel.savedCredsPreserved")}</span>
                </span>
              )}
            </div>
            <input
              id={proxyInputId}
              type="text"
              value={proxyUrl}
              disabled={isEditingDisabled}
              onChange={(e) => handleProxyUrlChange(e.target.value)}
              placeholder="http://127.0.0.1:17890 or socks5://127.0.0.1:1080"
              autoComplete="off"
              spellCheck={false}
              className="w-full h-8 rounded-lg border border-line bg-input px-2.5 font-mono text-xs text-fg placeholder:text-fg-faint focus:border-accent-line focus:outline-none disabled:opacity-50"
            />
            <p className="text-[11px] text-fg-muted leading-relaxed">
              {t("networkAccel.proxyHelpPrefix")}
              <code className="font-mono text-fg-secondary">http://</code>,{" "}
              <code className="font-mono text-fg-secondary">https://</code>,{" "}
              <code className="font-mono text-fg-secondary">socks5://</code>
              {t("networkAccel.proxyHelpOr")}
              <code className="font-mono text-fg-secondary">socks5h://</code>
              {t("networkAccel.proxyHelpSuffix")}
            </p>
          </div>

          {target === "machine" && (
            <>
              <label
                className={`flex items-start gap-2.5 rounded-lg border border-line-subtle bg-surface px-3 py-2.5 ${
                  isEditingDisabled ? "opacity-60 cursor-not-allowed" : "cursor-pointer"
                }`}
              >
                <input
                  type="checkbox"
                  checked={applyToRuntimes}
                  disabled={isEditingDisabled}
                  onChange={(e) => {
                    setApplyToRuntimes(e.target.checked);
                    setNotice("");
                  }}
                  className="mt-0.5 h-3.5 w-3.5 rounded border-line-strong bg-input accent-accent shrink-0"
                />
                <div className="space-y-0.5">
                  <div className="text-xs font-medium text-fg">
                    {t("networkAccel.applyToRuntimesPrefix")}
                    <code className="font-mono text-[11px] text-fg-secondary">agy</code>,{" "}
                    <code className="font-mono text-[11px] text-fg-secondary">codex</code>,{" "}
                    <code className="font-mono text-[11px] text-fg-secondary">omp</code>,{" "}
                    <code className="font-mono text-[11px] text-fg-secondary">kimi-code</code>
                    {t("networkAccel.applyToRuntimesSuffix")}
                  </div>
                  <p className="text-[11px] text-fg-muted">
                    {t("networkAccel.applyToRuntimesDescPrefix")}
                    <code className="font-mono text-fg-secondary">HTTP_PROXY</code> /{" "}
                    <code className="font-mono text-fg-secondary">HTTPS_PROXY</code> /{" "}
                    <code className="font-mono text-fg-secondary">ALL_PROXY</code>
                    {t("networkAccel.applyToRuntimesDescSuffix")}
                  </p>
                </div>
              </label>

              <div className="space-y-1.5">
                <label htmlFor={noProxyInputId} className="text-[11.5px] font-medium text-fg-secondary">
                  {t("networkAccel.noProxyLabel")}{" "}
                  <span className="text-fg-muted font-normal">
                    {t("networkAccel.noProxyOptional")}
                  </span>
                </label>
                <input
                  id={noProxyInputId}
                  type="text"
                  value={noProxy}
                  disabled={isEditingDisabled}
                  onChange={(e) => {
                    setNoProxy(e.target.value);
                    setValidationErr("");
                    setNotice("");
                  }}
                  placeholder="localhost,127.0.0.1,.internal"
                  autoComplete="off"
                  spellCheck={false}
                  className="w-full h-8 rounded-lg border border-line bg-input px-2.5 font-mono text-xs text-fg placeholder:text-fg-faint focus:border-accent-line focus:outline-none disabled:opacity-50"
                />
                <p className="text-[11px] text-fg-muted leading-relaxed">
                  {t("networkAccel.noProxyDesc")}
                </p>
              </div>
            </>
          )}
        </div>
      )}

      {mode === "mirror" && (
        <div className="space-y-1.5 rounded-lg border border-line-subtle bg-canvas p-3">
          <label htmlFor={mirrorInputId} className="text-[11.5px] font-medium text-fg-secondary">
            {t("networkAccel.mirrorUrlLabel")}
          </label>
          <input
            id={mirrorInputId}
            type="text"
            value={mirrorUrl}
            disabled={isEditingDisabled}
            onChange={(e) => {
              setMirrorUrl(e.target.value);
              setValidationErr("");
              setErr("");
              setNotice("");
            }}
            placeholder="https://gh-proxy.example.com"
            autoComplete="off"
            spellCheck={false}
            className="w-full h-8 rounded-lg border border-line bg-input px-2.5 font-mono text-xs text-fg placeholder:text-fg-faint focus:border-accent-line focus:outline-none disabled:opacity-50"
          />
          <p className="text-[11px] text-fg-muted leading-relaxed flex items-start gap-1.5">
            <ShieldCheck className="h-3.5 w-3.5 text-success shrink-0 mt-0.5" />
            <span>{t("networkAccel.mirrorDesc")}</span>
          </p>
        </div>
      )}

      {/* Inline Validation / RPC / HTTP Errors */}
      {(validationErr || err) && (
        <div
          role="alert"
          className="rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger font-mono break-words"
        >
          {validationErr || err}
        </div>
      )}

      {/* Save Success Notice */}
      {notice && (
        <div className="rounded-lg border border-success-line bg-success-subtle px-3 py-2 text-xs text-success flex items-center gap-2">
          <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />
          <span>{notice}</span>
        </div>
      )}

      {/* Card Footer Actions */}
      <div className="flex flex-wrap items-center justify-between gap-2 pt-1 border-t border-line-subtle">
        <span className="text-[11px] text-fg-muted">
          {target === "hub" ? t("networkAccel.footerHub") : t("networkAccel.footerMachine")}
        </span>

        {!vaultUnlocked && !isOffline && !isReadOnly ? (
          <button
            type="button"
            onClick={onRequestUnlock}
            className="h-7 inline-flex items-center gap-1.5 rounded-lg border border-warning-line bg-warning-subtle hover:opacity-90 px-3 text-xs font-medium text-warning transition"
          >
            <Lock className="h-3 w-3" />
            <span>{t("networkAccel.unlockToSave")}</span>
          </button>
        ) : (
          <button
            type="button"
            disabled={isOffline || isReadOnly || saving || loading}
            onClick={() => void handleSave()}
            className="h-7 inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 disabled:cursor-not-allowed px-3 text-xs font-semibold text-accent-fg transition"
          >
            {saving ? (
              <Loader2 className="h-3 w-3 animate-spin" />
            ) : (
              <Save className="h-3 w-3" />
            )}
            <span>{saving ? t("networkAccel.saving") : t("networkAccel.saveButton")}</span>
          </button>
        )}
      </div>
    </div>
  );
}
