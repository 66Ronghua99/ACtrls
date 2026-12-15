import React, { useEffect, useId, useMemo, useState } from "react";
import { ChevronDown, ChevronRight, Globe, Server } from "lucide-react";
import type {
  ACtrlsClient,
  MachineInfo,
  NetworkAccelConfigView,
  VaultKeyManager,
} from "@actrls/protocol";
import { NetworkAccelCard } from "../NetworkAccelCard.js";

export interface UpdateAccelerationPanelProps {
  client: ACtrlsClient;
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
          <span className="text-xs font-semibold text-fg">
            Update Acceleration — Hub &amp; Machines
          </span>
        </div>
        <div className="flex items-center gap-2 shrink-0 text-[11px] text-fg-muted">
          <span>
            Hub + {onlineMachineCount} online machine{onlineMachineCount === 1 ? "" : "s"}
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
                  <span>Machine Acceleration</span>
                </label>
                <select
                  id={accelMachineSelectId}
                  aria-label="Select machine for network acceleration"
                  value={selectedAccelMachine?.machine_id ?? ""}
                  onChange={(e) => setSelectedAccelMachineId(e.target.value)}
                  className="h-7 rounded-lg border border-line bg-input px-2 text-xs text-fg focus:border-accent-line focus:outline-none max-w-full"
                >
                  {orderedAccelMachines.map((m) => (
                    <option key={m.machine_id} value={m.machine_id}>
                      {m.name}
                      {!m.online
                        ? " (offline)"
                        : m.mode === "readonly"
                        ? " (read-only)"
                        : " (online)"}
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
                  title={`Machine Acceleration — ${selectedAccelMachine.name}`}
                />
              )}
            </div>
          ) : (
            <div className="rounded-lg border border-dashed border-line px-3 py-2.5 text-xs text-fg-muted">
              No machines enrolled yet. Enroll a machine to configure per-machine proxy or mirror
              acceleration.
            </div>
          )}
        </div>
      )}
    </div>
  );
}
