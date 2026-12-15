import React, { useEffect, useState } from "react";
import { ArrowUpCircle, Server, Settings, X } from "lucide-react";
import type {
  ACtrlsClient,
  FleetUpdateSnapshot,
  MachineInfo,
  MachineSkillsStatusResponse,
  NetworkAccelConfigView,
  SessionSummary,
  SystemUpdatesResponse,
  VaultKeyManager,
} from "@actrls/protocol";
import { MachineSkillsSection } from "./MachineSkillsSection.js";
import { SystemUpdatesSection, type UpdateTab } from "./SystemUpdatesSection.js";

export type SettingsSection = "machine_skills" | "system_updates";

export interface SettingsModalProps {
  client: ACtrlsClient;
  vault: VaultKeyManager;
  machines: MachineInfo[];
  activeMachine: MachineInfo | null;
  sessions: SessionSummary[];
  initialSection?: SettingsSection;
  skillsNeedsUpdate?: boolean;
  releaseUpdateAvailable?: boolean;
  onToggleMode: (machineId: string, nextMode: "control" | "readonly") => void;
  onRequestUnlock: () => void;
  onSkillsStatusUpdated?: (machineId: string, status: MachineSkillsStatusResponse) => void;
  onReleaseStatusChange?: (available: boolean, resp?: SystemUpdatesResponse) => void;
  onFleetUpdated?: () => void;
  onClose: () => void;
  initialSkillsStatus?: MachineSkillsStatusResponse | null;
  initialMachineNetworkConfig?: NetworkAccelConfigView | null;
  initialReleaseData?: SystemUpdatesResponse | null;
  initialDevData?: SystemUpdatesResponse | null;
  initialUpdatesTab?: UpdateTab;
  initialRollout?: FleetUpdateSnapshot | null;
  initialHubNetworkConfig?: NetworkAccelConfigView | null;
  initialMachineNetworkConfigs?: Record<string, NetworkAccelConfigView>;
}

export function SettingsModal({
  client,
  vault,
  machines,
  activeMachine,
  sessions,
  initialSection = "machine_skills",
  skillsNeedsUpdate = false,
  releaseUpdateAvailable = false,
  onToggleMode,
  onRequestUnlock,
  onSkillsStatusUpdated,
  onReleaseStatusChange,
  onFleetUpdated,
  onClose,
  initialSkillsStatus = null,
  initialMachineNetworkConfig = null,
  initialReleaseData = null,
  initialDevData = null,
  initialUpdatesTab = "release",
  initialRollout = null,
  initialHubNetworkConfig = null,
  initialMachineNetworkConfigs,
}: SettingsModalProps) {
  const [section, setSection] = useState<SettingsSection>(initialSection);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [onClose]);

  const showSkillsDot = Boolean(skillsNeedsUpdate && activeMachine?.online);

  const navItems: Array<{
    id: SettingsSection;
    label: string;
    icon: React.ReactNode;
    hasDot: boolean;
  }> = [
    {
      id: "machine_skills",
      label: "Machine & Skills",
      icon: <Server className="h-3.5 w-3.5 shrink-0" />,
      hasDot: showSkillsDot,
    },
    {
      id: "system_updates",
      label: "System Updates",
      icon: <ArrowUpCircle className="h-3.5 w-3.5 shrink-0" />,
      hasDot: releaseUpdateAvailable,
    },
  ];

  return (
    <div
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-black/75 backdrop-blur-xs p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label="Settings"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="w-full sm:max-w-4xl h-[90dvh] sm:h-[82dvh] max-h-[760px] flex flex-col rounded-t-2xl sm:rounded-2xl border border-white/[0.09] bg-[#111318] text-zinc-100 shadow-2xl overflow-hidden safe-pb">
        {/* Top Modal Header */}
        <div className="shrink-0 flex items-center justify-between gap-3 border-b border-white/[0.07] px-5 py-3.5 bg-[#0D0F14]">
          <div className="flex items-center gap-2.5 min-w-0">
            <Settings className="h-4 w-4 text-indigo-400 shrink-0" />
            <div className="min-w-0">
              <h2 className="text-sm font-semibold tracking-tight text-zinc-100 truncate">
                Settings
              </h2>
              <p className="text-[11px] text-zinc-500 truncate">
                {section === "machine_skills"
                  ? activeMachine
                    ? `Machine & Skills — ${activeMachine.name}`
                    : "Machine & Platform Skills"
                  : "System Updates & Fleet Rollout"}
              </p>
            </div>
          </div>

          <button
            type="button"
            onClick={onClose}
            aria-label="Close settings"
            className="h-7 w-7 inline-flex items-center justify-center rounded-lg border border-white/[0.08] text-zinc-400 hover:bg-white/[0.05] hover:text-zinc-100 transition shrink-0"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {/* Mobile Pill Section Switcher */}
        <div
          role="tablist"
          aria-label="Settings sections"
          className="md:hidden shrink-0 flex items-center gap-1.5 border-b border-white/[0.07] bg-[#0D0F14] px-4 py-2"
        >
          {navItems.map((item) => {
            const active = section === item.id;
            return (
              <button
                key={item.id}
                type="button"
                role="tab"
                aria-selected={active}
                onClick={() => setSection(item.id)}
                className={`relative flex-1 h-8 inline-flex items-center justify-center gap-1.5 rounded-lg border px-3 text-xs font-medium transition ${
                  active
                    ? "border-indigo-500/40 bg-indigo-500/15 text-zinc-100"
                    : "border-white/[0.07] bg-white/[0.02] text-zinc-400 hover:text-zinc-200"
                }`}
              >
                {item.icon}
                <span className="truncate">{item.label}</span>
                {item.hasDot && (
                  <span
                    aria-hidden="true"
                    className="h-1.5 w-1.5 rounded-full bg-amber-400 shrink-0"
                  />
                )}
              </button>
            );
          })}
        </div>

        {/* Main Split Layout (Desktop Left Nav + Active Section Body) */}
        <div className="flex-1 min-h-0 flex flex-col md:flex-row overflow-hidden">
          <nav
            aria-label="Settings navigation"
            className="hidden md:flex md:flex-col w-52 shrink-0 border-r border-white/[0.07] bg-[#0D0F14] p-2.5 gap-1"
          >
            {navItems.map((item) => {
              const active = section === item.id;
              return (
                <button
                  key={item.id}
                  type="button"
                  aria-current={active ? "page" : undefined}
                  onClick={() => setSection(item.id)}
                  className={`w-full flex items-center justify-between gap-2 rounded-lg px-3 py-2 text-xs font-medium transition text-left ${
                    active
                      ? "bg-white/[0.09] text-zinc-100"
                      : "text-zinc-400 hover:bg-white/[0.04] hover:text-zinc-200"
                  }`}
                >
                  <span className="flex items-center gap-2 min-w-0">
                    {item.icon}
                    <span className="truncate">{item.label}</span>
                  </span>
                  {item.hasDot && (
                    <span
                      aria-hidden="true"
                      className="h-2 w-2 rounded-full bg-amber-400 shrink-0"
                    />
                  )}
                </button>
              );
            })}
          </nav>

          <div className="flex-1 min-w-0 min-h-0 flex flex-col overflow-hidden">
            {section === "machine_skills" ? (
              <MachineSkillsSection
                client={client}
                vault={vault}
                machine={activeMachine}
                onToggleMode={onToggleMode}
                onRequestUnlock={onRequestUnlock}
                onStatusUpdated={onSkillsStatusUpdated}
                initialStatus={initialSkillsStatus}
                initialNetworkConfig={initialMachineNetworkConfig}
              />
            ) : (
              <SystemUpdatesSection
                client={client}
                vault={vault}
                machines={machines}
                sessions={sessions}
                onRequestUnlock={onRequestUnlock}
                onReleaseStatusChange={onReleaseStatusChange}
                onFleetUpdated={onFleetUpdated}
                initialTab={initialUpdatesTab}
                initialReleaseData={initialReleaseData}
                initialDevData={initialDevData}
                initialRollout={initialRollout}
                initialHubNetworkConfig={initialHubNetworkConfig}
                initialMachineNetworkConfigs={initialMachineNetworkConfigs}
              />
            )}
          </div>
        </div>
      </div>
    </div>
  );
}
