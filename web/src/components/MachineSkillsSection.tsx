import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  CheckCircle2,
  Download,
  FolderSymlink,
  RefreshCw,
  Server,
  Shield,
  ShieldOff,
  Sparkles,
  Terminal,
  Trash2,
} from "lucide-react";
import type {
  HydraClient,
  AgentSkillsTargetStatus,
  MachineInfo,
  MachineSkillsStatusResponse,
  NetworkAccelConfigView,
  VaultKeyManager,
} from "@hydra/protocol";
import { NetworkAccelCard } from "./NetworkAccelCard.js";
import {
  DEFAULT_LOCALE,
  translate,
  useTranslation,
  type Locale,
  type MessageKey,
} from "../i18n/index.js";

const SKILL_STATUS_KEYS: Record<string, MessageKey> = {
  installed: "skills.status.installed",
  outdated: "skills.status.outdated",
  partial: "skills.status.partial",
  conflict: "skills.status.conflict",
  missing: "skills.status.missing",
  not_installed: "skills.status.not_installed",
};

export interface MachineSkillsSectionProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machine: MachineInfo | null;
  onToggleMode: (machineId: string, nextMode: "control" | "readonly") => void;
  onRequestUnlock: () => void;
  onStatusUpdated?: (machineId: string, status: MachineSkillsStatusResponse) => void;
  initialStatus?: MachineSkillsStatusResponse | null;
  initialNetworkConfig?: NetworkAccelConfigView | null;
}

function statusPillClass(status: string): string {
  switch (status) {
    case "installed":
      return "border-success-line bg-success-subtle text-success";
    case "outdated":
    case "partial":
      return "border-warning-line bg-warning-subtle text-warning";
    case "conflict":
      return "border-danger-line bg-danger-subtle text-danger";
    default:
      return "border-line bg-hover text-fg-muted";
  }
}

function statusLabel(status: string, locale: Locale = DEFAULT_LOCALE): string {
  if (Object.hasOwn(SKILL_STATUS_KEYS, status)) {
    return translate(locale, SKILL_STATUS_KEYS[status]!);
  }
  return status;
}

export function defaultSelectedAgents(targets: AgentSkillsTargetStatus[]): string[] {
  const chosen = targets
    .filter(
      (t) =>
        t.enabled ||
        t.status === "installed" ||
        t.status === "outdated" ||
        t.status === "partial"
    )
    .map((t) => t.agent);
  if (chosen.length > 0) return chosen;
  return targets.map((t) => t.agent);
}

export function MachineSkillsSection({
  client,
  vault,
  machine,
  onToggleMode,
  onRequestUnlock,
  onStatusUpdated,
  initialStatus = null,
  initialNetworkConfig = null,
}: MachineSkillsSectionProps) {
  const { t, locale } = useTranslation();
  const [status, setStatus] = useState<MachineSkillsStatusResponse | null>(initialStatus);
  const [selectedAgents, setSelectedAgents] = useState<string[]>(() =>
    initialStatus ? defaultSelectedAgents(initialStatus.targets) : []
  );
  const [initializedSelection, setInitializedSelection] = useState(Boolean(initialStatus));
  const initializedSelectionRef = useRef(Boolean(initialStatus));
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState<"sync" | "uninstall" | null>(null);
  const [err, setErr] = useState("");
  const [notice, setNotice] = useState("");
  const reqSeqRef = useRef(0);
  const onStatusUpdatedRef = useRef(onStatusUpdated);
  onStatusUpdatedRef.current = onStatusUpdated;
  const initialStatusRef = useRef(initialStatus);

  const machineId = machine?.machine_id ?? null;
  const machineOnline = Boolean(machine?.online);

  const loadStatus = useCallback(async () => {
    if (!machineId || !machineOnline) return;
    const seq = ++reqSeqRef.current;
    setLoading(true);
    setErr("");
    try {
      const resp = await client.rpc<MachineSkillsStatusResponse>(
        machineId,
        "get_machine_skills_status",
        {}
      );
      if (seq !== reqSeqRef.current) return;
      if (resp.error) {
        setErr(resp.error.message);
        return;
      }
      if (resp.payload) {
        setStatus(resp.payload);
        onStatusUpdatedRef.current?.(machineId, resp.payload);
        if (!initializedSelectionRef.current) {
          initializedSelectionRef.current = true;
          setSelectedAgents(defaultSelectedAgents(resp.payload.targets));
          setInitializedSelection(true);
        }
      }
    } catch (e) {
      if (seq !== reqSeqRef.current) return;
      setErr(e instanceof Error ? e.message : t("skills.errInspect"));
    } finally {
      if (seq === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, [client, machineId, machineOnline, t]);

  useEffect(() => {
    if (!machineId) {
      setStatus(null);
      setSelectedAgents([]);
      initializedSelectionRef.current = false;
      setInitializedSelection(false);
      setNotice("");
      setErr("");
      return;
    }
    if (initialStatusRef.current) {
      const preset = initialStatusRef.current;
      initialStatusRef.current = null;
      setStatus(preset);
      setSelectedAgents(defaultSelectedAgents(preset.targets));
      initializedSelectionRef.current = true;
      setInitializedSelection(true);
      return;
    }
    setStatus(null);
    setSelectedAgents([]);
    initializedSelectionRef.current = false;
    setInitializedSelection(false);
    setNotice("");
    setErr("");
    void loadStatus();
  }, [machineId, loadStatus]);

  const toggleAgent = (agent: string) => {
    setSelectedAgents((prev) =>
      prev.includes(agent) ? prev.filter((a) => a !== agent) : [...prev, agent]
    );
  };

  const hasInstalledInSelection = useMemo(() => {
    if (!status) return false;
    return status.targets.some(
      (t) =>
        selectedAgents.includes(t.agent) &&
        (t.status === "installed" || t.status === "outdated" || t.status === "partial")
    );
  }, [status, selectedAgents]);

  const anyUpdateInSelection = useMemo(() => {
    if (!status) return true;
    return status.targets.some(
      (t) =>
        selectedAgents.includes(t.agent) &&
        (t.status === "outdated" || t.status === "partial" || t.status === "not_installed")
    );
  }, [status, selectedAgents]);

  const runSignedAction = async (kind: "sync" | "uninstall") => {
    if (!machine || !machine.online || selectedAgents.length === 0) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setBusy(kind);
    setErr("");
    setNotice("");
    try {
      const action =
        kind === "sync" ? "sync_machine_skills" : "uninstall_machine_skills";
      const env = await vault.signWriteEnvelope(machine.machine_id, action, {
        agents: selectedAgents,
      });
      const resp = await client.rpc<MachineSkillsStatusResponse>(
        machine.machine_id,
        action,
        env
      );
      if (resp.error) {
        setErr(resp.error.message);
        return;
      }
      if (resp.payload) {
        setStatus(resp.payload);
        onStatusUpdatedRef.current?.(machine.machine_id, resp.payload);
        setNotice(
          kind === "sync"
            ? t("skills.noticeSynced", {
                count: resp.payload.skills.length,
                agents: selectedAgents.join(", "),
              })
            : t("skills.noticeUninstalled", { agents: selectedAgents.join(", ") })
        );
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : t("skills.errUpdate"));
    } finally {
      setBusy(null);
    }
  };

  if (!machine) {
    return (
      <div className="flex-1 min-h-0 flex flex-col">
        <div className="flex-1 min-h-0 overflow-y-auto px-5 py-8 flex items-center justify-center">
          <div className="max-w-sm text-center space-y-2 rounded-xl border border-dashed border-line bg-surface-subtle p-6">
            <Server className="h-6 w-6 text-fg-muted mx-auto" />
            <div className="text-xs font-semibold text-fg">{t("skills.noMachineTitle")}</div>
            <p className="text-[11.5px] text-fg-muted leading-relaxed">
              {t("skills.noMachineDesc")}
            </p>
          </div>
        </div>
      </div>
    );
  }

  const isRO = machine.mode === "readonly";

  return (
    <div className="flex-1 min-h-0 flex flex-col">
      {/* Section sub-header */}
      <div className="shrink-0 flex items-center justify-between gap-3 border-b border-line-subtle px-5 py-3 bg-surface-subtle">
        <div className="flex items-center gap-2.5 min-w-0">
          <span
            className={`h-2 w-2 rounded-full shrink-0 ${
              machine.online ? "bg-success-solid" : "bg-fg-faint"
            }`}
          />
          <Server className="h-3.5 w-3.5 text-accent-text shrink-0" />
          <div className="min-w-0">
            <h3 className="text-xs font-semibold tracking-tight text-fg truncate">
              {machine.name}
            </h3>
            <p className="text-[11px] text-fg-muted font-mono truncate">
              {machine.machine_id}
              {machine.os ? ` · ${machine.os}` : ""}
              {machine.arch ? `/${machine.arch}` : ""}
              {machine.version ? ` · ${machine.version}` : ""}
            </p>
          </div>
        </div>

        {machine.online && (
          <button
            type="button"
            disabled={loading || busy !== null}
            onClick={() => void loadStatus()}
            title={t("skills.refreshTitle")}
            aria-label={t("skills.refreshTitle")}
            className="h-7 px-2 inline-flex items-center gap-1.5 rounded-lg border border-line text-[11px] text-fg-muted hover:bg-hover hover:text-fg disabled:opacity-40 transition shrink-0"
          >
            <RefreshCw className={`h-3 w-3 ${loading ? "animate-spin" : ""}`} />
            <span className="hidden sm:inline">{t("common.refresh")}</span>
          </button>
        )}
      </div>

      {/* Scrollable Body */}
      <div className="flex-1 min-h-0 overflow-y-auto px-5 py-4 space-y-4">
        {/* Machine Control & CLI Health */}
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
          <div className="rounded-xl border border-line-subtle bg-surface-subtle p-3 flex items-center justify-between gap-2">
            <div className="min-w-0">
              <div className="text-[10.5px] font-medium uppercase tracking-wider text-fg-muted">
                {t("skills.controlMode")}
              </div>
              <div className="text-xs font-medium text-fg mt-0.5">
                {isRO ? t("skills.modeReadOnlyDesc") : t("skills.modeControlDesc")}
              </div>
            </div>
            {machine.online && (
              <button
                type="button"
                onClick={() =>
                  onToggleMode(machine.machine_id, isRO ? "control" : "readonly")
                }
                className={`h-7 shrink-0 inline-flex items-center gap-1.5 rounded-lg border px-2.5 text-[11px] font-medium transition ${
                  isRO
                    ? "border-warning-line bg-warning-subtle text-warning hover:opacity-90"
                    : "border-line bg-surface text-fg-secondary hover:bg-elevated hover:text-fg"
                }`}
              >
                {isRO ? <ShieldOff className="h-3.5 w-3.5" /> : <Shield className="h-3.5 w-3.5" />}
                <span>{isRO ? t("skills.enableControl") : t("skills.setReadOnly")}</span>
              </button>
            )}
          </div>

          <div className="rounded-xl border border-line-subtle bg-surface-subtle p-3 min-w-0">
            <div className="flex items-center gap-1.5 text-[10.5px] font-medium uppercase tracking-wider text-fg-muted">
              <Terminal className="h-3 w-3" />
              <span>{t("skills.localCli")}</span>
            </div>
            {!machine.online ? (
              <div className="text-xs text-fg-muted mt-0.5">{t("skills.machineOffline")}</div>
            ) : !status ? (
              <div className="text-xs text-fg-muted mt-0.5">
                {loading ? t("skills.checking") : t("skills.unavailable")}
              </div>
            ) : status.actrl_cli_available ? (
              <div className="flex items-center gap-1.5 text-xs text-success mt-0.5 truncate">
                <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />
                <span className="font-mono truncate" title={status.actrl_cli_path}>
                  {status.actrl_cli_path}
                </span>
              </div>
            ) : (
              <div className="flex items-center gap-1.5 text-xs text-warning mt-0.5">
                <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                <span>{t("skills.cliNotFound")}</span>
              </div>
            )}
          </div>
        </div>

        {/* Per-Machine Network & Proxy Acceleration */}
        <NetworkAccelCard
          key={machine.machine_id}
          target="machine"
          client={client}
          vault={vault}
          machine={machine}
          onRequestUnlock={onRequestUnlock}
          initialConfig={initialNetworkConfig}
        />

        {err && (
          <div
            role="alert"
            className="rounded-xl border border-danger-line bg-danger-subtle px-3.5 py-2.5 text-xs text-danger font-mono break-words"
          >
            {err}
          </div>
        )}

        {notice && (
          <div className="rounded-xl border border-success-line bg-success-subtle px-3.5 py-2.5 text-xs text-success flex items-center gap-2">
            <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />
            <span>{notice}</span>
          </div>
        )}

        {!machine.online ? (
          <div className="rounded-xl border border-dashed border-line p-6 text-center text-xs text-fg-muted">
            {t("skills.offlinePromptPrefix")}
            <strong>{machine.name}</strong>
            {t("skills.offlinePromptSuffix")}
          </div>
        ) : !status ? (
          <div className="rounded-xl border border-line-subtle bg-surface-subtle p-6 text-center text-xs text-fg-muted">
            {loading ? t("skills.inspecting") : t("skills.noStatus")}
          </div>
        ) : (
          <>
            {/* Bundled Platform Skills */}
            <div className="space-y-2">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-1.5 text-xs font-semibold text-fg">
                  <Sparkles className="h-3.5 w-3.5 text-accent-text" />
                  <span>{t("skills.bundledHeading")}</span>
                </div>
                <span className="text-[10.5px] font-mono text-fg-muted truncate">
                  {status.managed_dir} · #{status.bundle_hash.slice(0, 8)}
                </span>
              </div>

              <div className="rounded-xl border border-line-subtle bg-surface-subtle divide-y divide-line-subtle">
                {status.skills.map((sk) => (
                  <div
                    key={sk.name}
                    className="px-3.5 py-2.5 flex items-start justify-between gap-3"
                  >
                    <div className="min-w-0">
                      <div className="flex items-center gap-2">
                        <span className="font-mono text-xs font-semibold text-fg">
                          {sk.name}
                        </span>
                        <span className="font-mono text-[10px] text-fg-faint">
                          {sk.sha256.slice(0, 7)}
                        </span>
                      </div>
                      {sk.description && (
                        <p className="text-[11px] text-fg-muted mt-0.5 leading-relaxed">
                          {sk.description}
                        </p>
                      )}
                    </div>
                    <span
                      className={`shrink-0 rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${statusPillClass(
                        sk.managed_status
                      )}`}
                    >
                      {statusLabel(sk.managed_status, locale)}
                    </span>
                  </div>
                ))}
              </div>
            </div>

            {/* Target Agent Directories */}
            <div className="space-y-2">
              <div className="flex items-center justify-between gap-2">
                <div className="text-xs font-semibold text-fg">
                  {t("skills.targetDirsHeading")}
                </div>
                <span className="text-[11px] text-fg-muted">
                  {t("skills.linksIntoPrefix")}
                  <code className="font-mono text-fg-secondary">~/.hydra/skills/</code>
                </span>
              </div>

              <div className="space-y-2">
                {status.targets.map((tg) => {
                  const checked = selectedAgents.includes(tg.agent);
                  const conflicts = tg.skills.filter((s) => s.status === "conflict");
                  return (
                    <label
                      key={tg.agent}
                      className={`block rounded-xl border p-3 transition cursor-pointer ${
                        checked
                          ? "border-accent-line bg-accent-subtle"
                          : "border-line-subtle bg-surface-subtle hover:border-line"
                      }`}
                    >
                      <div className="flex items-start justify-between gap-3">
                        <div className="flex items-start gap-2.5 min-w-0">
                          <input
                            type="checkbox"
                            checked={checked}
                            onChange={() => toggleAgent(tg.agent)}
                            className="mt-0.5 h-3.5 w-3.5 rounded border-line-strong bg-input accent-accent shrink-0"
                          />
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="text-xs font-semibold text-fg">
                                {tg.label}
                              </span>
                              {tg.enabled && (
                                <span className="rounded bg-elevated px-1.5 py-0.5 text-[10px] text-fg-secondary">
                                  {t("skills.enabledBadge")}
                                </span>
                              )}
                              {tg.shared_with && tg.shared_with.length > 0 && (
                                <span className="inline-flex items-center gap-1 rounded bg-info-subtle border border-info-line px-1.5 py-0.5 text-[10px] text-info">
                                  <FolderSymlink className="h-2.5 w-2.5" />
                                  <span>
                                    {t("skills.sharesDirWith", {
                                      agents: tg.shared_with.join(", "),
                                    })}
                                  </span>
                                </span>
                              )}
                            </div>
                            <div className="text-[11px] font-mono text-fg-muted mt-1 break-all">
                              {tg.skills_dir}
                              {!tg.dir_exists && (
                                <span className="text-fg-faint ml-1.5">
                                  {t("skills.willBeCreated")}
                                </span>
                              )}
                            </div>
                            {tg.is_symlink_dir && tg.resolved_dir !== tg.skills_dir && (
                              <div className="text-[10.5px] font-mono text-info mt-0.5 break-all">
                                → {tg.resolved_dir}
                              </div>
                            )}
                          </div>
                        </div>

                        <span
                          className={`shrink-0 rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${statusPillClass(
                            tg.status
                          )}`}
                        >
                          {statusLabel(tg.status, locale)}
                        </span>
                      </div>

                      {conflicts.length > 0 && (
                        <div className="mt-2 rounded-lg border border-danger-line bg-danger-subtle px-2.5 py-1.5 text-[11px] text-danger space-y-0.5">
                          {conflicts.map((c) => (
                            <div key={c.skill} className="font-mono break-all">
                              {t("skills.skippedConflict", {
                                skill: c.skill,
                                target: c.existing_target || t("skills.existingNonManaged"),
                              })}
                            </div>
                          ))}
                        </div>
                      )}
                    </label>
                  );
                })}
              </div>
            </div>
          </>
        )}
      </div>

      {/* Section Footer */}
      <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 border-t border-line-subtle bg-surface-subtle px-5 py-3">
        <div className="text-[11px] text-fg-muted">
          {isRO ? t("skills.footerRO") : t("skills.footerControl")}
        </div>

        <div className="flex items-center gap-2">
          {machine.online && hasInstalledInSelection && (
            <button
              type="button"
              disabled={busy !== null || isRO || selectedAgents.length === 0}
              onClick={() => void runSignedAction("uninstall")}
              className="h-8 inline-flex items-center gap-1.5 rounded-lg border border-danger-line bg-danger-subtle hover:opacity-90 disabled:opacity-40 px-3 text-xs font-medium text-danger transition"
            >
              <Trash2 className="h-3.5 w-3.5" />
              <span>{busy === "uninstall" ? t("skills.removing") : t("skills.uninstall")}</span>
            </button>
          )}
          {machine.online && (
            <button
              type="button"
              disabled={busy !== null || isRO || selectedAgents.length === 0 || !initializedSelection}
              onClick={() => void runSignedAction("sync")}
              className="h-8 inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3.5 text-xs font-semibold text-accent-fg transition"
            >
              <Download className="h-3.5 w-3.5" />
              <span>
                {busy === "sync"
                  ? t("skills.syncing")
                  : anyUpdateInSelection
                  ? t("skills.installOrUpdate")
                  : t("skills.resync")}
              </span>
            </button>
          )}
        </div>
      </div>
    </div>
  );
}
