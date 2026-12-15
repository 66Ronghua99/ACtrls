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
  ACtrlsClient,
  MachineInfo,
  NetworkAccelConfigView,
  NetworkAccelMode,
  SetHubNetworkConfigPayload,
  SetMachineNetworkConfigPayload,
  VaultKeyManager,
} from "@actrls/protocol";
import {
  buildSignedSetHubNetworkConfig,
  buildSignedSetMachineNetworkConfig,
  validateNetworkAccelForm,
} from "../utils/systemUpdates.js";

export interface NetworkAccelCardProps {
  target: "hub" | "machine";
  client: ACtrlsClient;
  vault: VaultKeyManager;
  machine?: MachineInfo | null;
  onRequestUnlock: () => void;
  initialConfig?: NetworkAccelConfigView | null;
  onConfigSaved?: (config: NetworkAccelConfigView) => void;
  title?: string;
}

function modeBadgeLabel(mode: NetworkAccelMode | string | undefined): string {
  switch (mode) {
    case "proxy":
      return "Proxy";
    case "mirror":
      return "Mirror";
    default:
      return "Direct";
  }
}

function modeBadgeClass(mode: NetworkAccelMode | string | undefined): string {
  switch (mode) {
    case "proxy":
      return "border-sky-500/35 bg-sky-500/15 text-sky-300";
    case "mirror":
      return "border-emerald-500/35 bg-emerald-500/15 text-emerald-300";
    default:
      return "border-white/[0.12] bg-white/[0.05] text-zinc-300";
  }
}

const MODE_OPTIONS: Array<{
  id: NetworkAccelMode;
  label: string;
  hubHint: string;
  machineHint: string;
}> = [
  {
    id: "direct",
    label: "Direct",
    hubHint: "Standard direct connection to GitHub (SSRF-guarded).",
    machineHint: "Standard direct connection to GitHub (SSRF-guarded).",
  },
  {
    id: "proxy",
    label: "Local / Custom Proxy",
    hubHint: "Route update checks & downloads via HTTP/SOCKS5 proxy.",
    machineHint: "Route updates & optional CLI runtimes via HTTP/SOCKS5 proxy.",
  },
  {
    id: "mirror",
    label: "GitHub Mirror Prefix",
    hubHint: "Download releases through an HTTPS GitHub mirror.",
    machineHint: "Download releases through an HTTPS GitHub mirror.",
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
      setErr(e instanceof Error ? e.message : "Failed to load network acceleration config");
    } finally {
      if (seq === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, [client, hydrateFromConfig, machineId, machineOnline, target]);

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
    const preErr = validateNetworkAccelForm({
      mode,
      proxyUrl,
      mirrorUrl,
      preserveProxyCredentials: effectivePreserve,
      noProxy: target === "machine" && mode === "proxy" ? noProxy : undefined,
    });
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
        setNotice("Saved Hub update acceleration settings.");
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
          setNotice(`Saved network acceleration settings for ${machine.name}.`);
        }
      }
    } catch (e) {
      if (activeTargetKeyRef.current !== saveTargetKey) return;
      setErr(e instanceof Error ? e.message : "Failed to save network acceleration config");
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
    title ?? (target === "hub" ? "Hub Update Acceleration" : "Network & Proxy Acceleration");
  const proxyInputId = `${idPrefix}-proxy-url`;
  const noProxyInputId = `${idPrefix}-no-proxy`;
  const mirrorInputId = `${idPrefix}-mirror-url`;

  return (
    <div
      data-testid={target === "hub" ? "hub-network-accel-card" : "machine-network-accel-card"}
      className="rounded-xl border border-white/[0.07] bg-[#0D0F14] p-4 space-y-3"
    >
      {/* Card Header */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <Globe className="h-3.5 w-3.5 text-indigo-400 shrink-0" />
          <span className="text-xs font-semibold text-zinc-100">{cardTitle}</span>
          <span
            data-testid={`${target}-network-mode-badge`}
            className={`rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${modeBadgeClass(
              displayMode
            )}`}
          >
            {modeBadgeLabel(displayMode)}
          </span>
          {config?.effective_source && (
            <span
              data-testid={`${target}-network-source-badge`}
              title={`Effective source: ${config.effective_source}`}
              className="rounded-md border border-white/[0.09] bg-white/[0.03] px-1.5 py-0.5 font-mono text-[10px] text-zinc-400"
            >
              {config.effective_source}
            </span>
          )}
        </div>

        <button
          type="button"
          disabled={loading || saving || isOffline}
          onClick={() => void loadConfig()}
          title={`Refresh ${target === "hub" ? "Hub" : "machine"} network config`}
          aria-label={`Refresh ${target === "hub" ? "Hub" : "machine"} network config`}
          className="h-7 px-2 inline-flex items-center gap-1.5 rounded-lg border border-white/[0.08] text-[11px] text-zinc-400 hover:bg-white/[0.05] hover:text-zinc-100 disabled:opacity-40 transition shrink-0"
        >
          <RefreshCw className={`h-3 w-3 ${loading ? "animate-spin" : ""}`} />
          <span>Refresh</span>
        </button>
      </div>

      {/* Machine Offline / Read-Only Guards */}
      {isOffline && (
        <div className="rounded-lg border border-dashed border-white/[0.1] bg-[#090A0D] px-3 py-2.5 text-xs text-zinc-400 flex items-center gap-2">
          <AlertTriangle className="h-3.5 w-3.5 text-zinc-500 shrink-0" />
          <span>
            {machine
              ? `${machine.name} is offline. Bring it online to inspect or edit network acceleration settings.`
              : "Select an online machine to edit network acceleration settings."}
          </span>
        </div>
      )}

      {isReadOnly && (
        <div className="rounded-lg border border-amber-500/30 bg-amber-950/25 px-3 py-2.5 text-xs text-amber-200 flex items-center gap-2">
          <ShieldOff className="h-3.5 w-3.5 text-amber-400 shrink-0" />
          <span>
            Machine is in read-only mode. Switch to Control mode to modify network acceleration
            settings.
          </span>
        </div>
      )}

      {/* Mode Selector */}
      <div
        role="radiogroup"
        aria-label={`${cardTitle} mode`}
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
                  ? "border-indigo-500/45 bg-indigo-500/[0.09] text-zinc-100"
                  : "border-white/[0.07] bg-[#090A0D] text-zinc-300 hover:border-white/[0.14]"
              }`}
            >
              <div className="text-xs font-semibold">{opt.label}</div>
              <div className="text-[11px] text-zinc-400 mt-0.5 leading-snug">
                {target === "hub" ? opt.hubHint : opt.machineHint}
              </div>
            </button>
          );
        })}
      </div>

      {/* Mode-Specific Inputs */}
      {mode === "direct" && (
        <div className="rounded-lg border border-white/[0.06] bg-[#090A0D] px-3 py-2 text-[11.5px] text-zinc-400 flex items-center gap-2">
          <ShieldCheck className="h-3.5 w-3.5 text-emerald-400 shrink-0" />
          <span>
            Connects directly to GitHub release endpoints with strict SSRF protection enabled.
          </span>
        </div>
      )}

      {mode === "proxy" && (
        <div className="space-y-3 rounded-lg border border-white/[0.06] bg-[#090A0D] p-3">
          <div className="space-y-1.5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <label htmlFor={proxyInputId} className="text-[11.5px] font-medium text-zinc-200">
                Proxy URL
              </label>
              {preserveCredentials && (
                <span
                  data-testid={`${target}-preserved-credentials-badge`}
                  className="inline-flex items-center gap-1 rounded-md border border-emerald-500/30 bg-emerald-500/12 px-2 py-0.5 text-[10.5px] font-medium text-emerald-300"
                >
                  <KeyRound className="h-3 w-3 shrink-0" />
                  <span>Saved credentials preserved</span>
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
              className="w-full h-8 rounded-lg border border-white/[0.1] bg-[#111318] px-2.5 font-mono text-xs text-zinc-100 placeholder:text-zinc-600 focus:border-indigo-500/60 focus:outline-none disabled:opacity-50"
            />
            <p className="text-[11px] text-zinc-500 leading-relaxed">
              Supports <code className="font-mono text-zinc-400">http://</code>,{" "}
              <code className="font-mono text-zinc-400">https://</code>,{" "}
              <code className="font-mono text-zinc-400">socks5://</code>, or{" "}
              <code className="font-mono text-zinc-400">socks5h://</code>. Stored proxy credentials
              are never returned in plaintext; edit the URL to replace them.
            </p>
          </div>

          {target === "machine" && (
            <>
              <label
                className={`flex items-start gap-2.5 rounded-lg border border-white/[0.07] bg-[#111318] px-3 py-2.5 ${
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
                  className="mt-0.5 h-3.5 w-3.5 rounded border-white/20 bg-zinc-900 accent-indigo-500 shrink-0"
                />
                <div className="space-y-0.5">
                  <div className="text-xs font-medium text-zinc-200">
                    Apply proxy to spawned CLI runtimes (
                    <code className="font-mono text-[11px] text-zinc-300">agy</code>,{" "}
                    <code className="font-mono text-[11px] text-zinc-300">codex</code>,{" "}
                    <code className="font-mono text-[11px] text-zinc-300">omp</code>,{" "}
                    <code className="font-mono text-[11px] text-zinc-300">kimi-code</code>)
                  </div>
                  <p className="text-[11px] text-zinc-500">
                    Injects <code className="font-mono text-zinc-400">HTTP_PROXY</code> /{" "}
                    <code className="font-mono text-zinc-400">HTTPS_PROXY</code> /{" "}
                    <code className="font-mono text-zinc-400">ALL_PROXY</code> into newly spawned
                    agent processes.
                  </p>
                </div>
              </label>

              <div className="space-y-1.5">
                <label htmlFor={noProxyInputId} className="text-[11.5px] font-medium text-zinc-200">
                  No Proxy <span className="text-zinc-500 font-normal">(optional, comma-separated)</span>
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
                  className="w-full h-8 rounded-lg border border-white/[0.1] bg-[#111318] px-2.5 font-mono text-xs text-zinc-100 placeholder:text-zinc-600 focus:border-indigo-500/60 focus:outline-none disabled:opacity-50"
                />
                <p className="text-[11px] text-zinc-400 leading-relaxed">
                  Loopback (127.0.0.1, localhost, ::1) and Hub address are always bypassed so your
                  machine never disconnects from Hub. Newly spawned CLI sessions inherit proxy env
                  immediately.
                </p>
              </div>
            </>
          )}
        </div>
      )}

      {mode === "mirror" && (
        <div className="space-y-1.5 rounded-lg border border-white/[0.06] bg-[#090A0D] p-3">
          <label htmlFor={mirrorInputId} className="text-[11.5px] font-medium text-zinc-200">
            Mirror URL Prefix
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
            className="w-full h-8 rounded-lg border border-white/[0.1] bg-[#111318] px-2.5 font-mono text-xs text-zinc-100 placeholder:text-zinc-600 focus:border-indigo-500/60 focus:outline-none disabled:opacity-50"
          />
          <p className="text-[11px] text-zinc-400 leading-relaxed flex items-start gap-1.5">
            <ShieldCheck className="h-3.5 w-3.5 text-emerald-400 shrink-0 mt-0.5" />
            <span>
              HTTPS only without embedded credentials, query string, or fragment. SHA-256 checksum
              verification and Owner Ed25519 signature checks remain strictly enforced.
            </span>
          </p>
        </div>
      )}

      {/* Inline Validation / RPC / HTTP Errors */}
      {(validationErr || err) && (
        <div
          role="alert"
          className="rounded-lg border border-rose-500/30 bg-rose-950/40 px-3 py-2 text-xs text-rose-200 font-mono break-words"
        >
          {validationErr || err}
        </div>
      )}

      {/* Save Success Notice */}
      {notice && (
        <div className="rounded-lg border border-emerald-500/30 bg-emerald-950/35 px-3 py-2 text-xs text-emerald-200 flex items-center gap-2">
          <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />
          <span>{notice}</span>
        </div>
      )}

      {/* Card Footer Actions */}
      <div className="flex flex-wrap items-center justify-between gap-2 pt-1 border-t border-white/[0.06]">
        <span className="text-[11px] text-zinc-500">
          {target === "hub"
            ? "Signed with Owner Ed25519 key (Hub)."
            : "Signed with Owner Ed25519 key & verified locally by ControlGuard."}
        </span>

        {!vaultUnlocked && !isOffline && !isReadOnly ? (
          <button
            type="button"
            onClick={onRequestUnlock}
            className="h-7 inline-flex items-center gap-1.5 rounded-lg border border-amber-500/35 bg-amber-500/15 hover:bg-amber-500/25 px-3 text-xs font-medium text-amber-200 transition"
          >
            <Lock className="h-3 w-3" />
            <span>Unlock Vault to Save</span>
          </button>
        ) : (
          <button
            type="button"
            disabled={isOffline || isReadOnly || saving || loading}
            onClick={() => void handleSave()}
            className="h-7 inline-flex items-center gap-1.5 rounded-lg bg-indigo-500 hover:bg-indigo-400 disabled:opacity-40 disabled:cursor-not-allowed px-3 text-xs font-semibold text-white transition"
          >
            {saving ? (
              <Loader2 className="h-3 w-3 animate-spin" />
            ) : (
              <Save className="h-3 w-3" />
            )}
            <span>{saving ? "Saving..." : "Save Network Config"}</span>
          </button>
        )}
      </div>
    </div>
  );
}
