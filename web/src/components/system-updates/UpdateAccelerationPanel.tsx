import React, { useEffect, useId, useMemo, useState } from "react";
import { ChevronDown, ChevronRight, Globe, Server } from "lucide-react";
import type {
  HydraClient,
  MachineInfo,
  NetworkAccelConfigView,
  VaultKeyManager,
} from "@hydra/protocol";
import { NetworkAccelCard } from "../NetworkAccelCard.js";
import { useTranslation } from "../../i18n/index.js";

export interface UpdateAccelerationPanelProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machines: MachineInfo[];
  onRequestUnlock: () => void;
  initialHubNetworkConfig?: NetworkAccelConfigView | null;
  initialMachineNetworkConfigs?: Record<string, NetworkAccelConfigView>;
}

export function UpdateAccelerationPanel({
  client,
  vault,
  machines,
  onRequestUnlock,
  initialHubNetworkConfig = null,
  initialMachineNetworkConfigs,
}: UpdateAccelerationPanelProps) {
  const { t } = useTranslation();
  const accelMachineSelectId = useId();
  const [accelOpen, setAccelOpen] = useState(true);
  const [hubNetConfig, setHubNetConfig] = useState<NetworkAccelConfigView | null>(
    initialHubNetworkConfig
  );
  const [machineNetConfigs, setMachineNetConfigs] = useState<
    Record<string, NetworkAccelConfigView>
  >(() => (initialMachineNetworkConfigs ? { ...initialMachineNetworkConfigs } : {}));

  const { orderedAccelMachines, onlineMachineCount } = useMemo(() => {
    const online = machines.filter((m) => m.online);
    const offline = machines.filter((m) => !m.online);
    return {
      orderedAccelMachines: [...online, ...offline],
      onlineMachineCount: online.length,
    };
  }, [machines]);

  const [selectedAccelMachineId, setSelectedAccelMachineId] = useState<string>(
    () => orderedAccelMachines[0]?.machine_id ?? ""
  );

  useEffect(() => {
    if (
      selectedAccelMachineId &&
      orderedAccelMachines.some((m) => m.machine_id === selectedAccelMachineId)
    ) {
      return;
    }
    setSelectedAccelMachineId(orderedAccelMachines[0]?.machine_id ?? "");
  }, [orderedAccelMachines, selectedAccelMachineId]);

  const selectedAccelMachine = useMemo(
    () =>
      orderedAccelMachines.find((m) => m.machine_id === selectedAccelMachineId) ??
      orderedAccelMachines[0] ??
      null,
    [orderedAccelMachines, selectedAccelMachineId]
  );

  return (
    <div
      data-testid="update-acceleration-section"
      className="rounded-xl border border-line-subtle bg-surface-subtle overflow-hidden"
    >
      <button
        type="button"
        aria-expanded={accelOpen}
        onClick={() => setAccelOpen((prev) => !prev)}
        className="w-full px-3.5 py-2.5 flex items-center justify-between gap-2 text-left hover:bg-hover transition"
      >
        <div className="flex items-center gap-2 min-w-0">
          <Globe className="h-3.5 w-3.5 text-accent-text shrink-0" />
          <span className="text-xs font-semibold text-fg">{t("updates.accel.heading")}</span>
        </div>
        <div className="flex items-center gap-2 shrink-0 text-[11px] text-fg-muted">
          <span>
            {onlineMachineCount === 1
              ? t("updates.accel.summaryOne")
              : t("updates.accel.summaryMany", { count: onlineMachineCount })}
          </span>
          {accelOpen ? (
            <ChevronDown className="h-3.5 w-3.5" />
          ) : (
            <ChevronRight className="h-3.5 w-3.5" />
          )}
        </div>
      </button>

      {accelOpen && (
        <div className="border-t border-line-subtle p-3.5 space-y-3 bg-canvas">
          <NetworkAccelCard
            target="hub"
            client={client}
            vault={vault}
            onRequestUnlock={onRequestUnlock}
            initialConfig={hubNetConfig}
            onConfigSaved={(cfg) => setHubNetConfig(cfg)}
          />

          {orderedAccelMachines.length > 0 ? (
            <div className="space-y-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <label
                  htmlFor={accelMachineSelectId}
                  className="text-[11.5px] font-medium text-fg-secondary flex items-center gap-1.5"
                >
                  <Server className="h-3 w-3 text-accent-text shrink-0" />
                  <span>{t("updates.accel.machineLabel")}</span>
                </label>
                <select
                  id={accelMachineSelectId}
                  aria-label={t("updates.accel.selectMachineAria")}
                  value={selectedAccelMachine?.machine_id ?? ""}
                  onChange={(e) => setSelectedAccelMachineId(e.target.value)}
                  className="h-7 rounded-lg border border-line bg-input px-2 text-xs text-fg focus:border-accent-line focus:outline-none max-w-full"
                >
                  {orderedAccelMachines.map((m) => (
                    <option key={m.machine_id} value={m.machine_id}>
                      {m.name}
                      {!m.online
                        ? t("updates.accel.optionOffline")
                        : m.mode === "readonly"
                        ? t("updates.accel.optionReadOnly")
                        : t("updates.accel.optionOnline")}
                    </option>
                  ))}
                </select>
              </div>

              {selectedAccelMachine && (
                <NetworkAccelCard
                  key={selectedAccelMachine.machine_id}
                  target="machine"
                  client={client}
                  vault={vault}
                  machine={selectedAccelMachine}
                  onRequestUnlock={onRequestUnlock}
                  initialConfig={machineNetConfigs[selectedAccelMachine.machine_id] ?? null}
                  onConfigSaved={(cfg) =>
                    setMachineNetConfigs((prev) => ({
                      ...prev,
                      [selectedAccelMachine.machine_id]: cfg,
                    }))
                  }
                  title={t("updates.accel.machineTitle", { name: selectedAccelMachine.name })}
                />
              )}
            </div>
          ) : (
            <div className="rounded-lg border border-dashed border-line px-3 py-2.5 text-xs text-fg-muted">
              {t("updates.accel.noMachines")}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
