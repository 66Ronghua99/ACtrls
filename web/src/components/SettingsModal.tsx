import React, { useEffect, useState } from "react";
import { ArrowUpCircle, KeyRound, Palette, Server, Settings, X } from "lucide-react";
import type {
  HydraClient,
  FleetUpdateSnapshot,
  ListCLIAccountsResponse,
  MachineInfo,
  MachineSkillsStatusResponse,
  NetworkAccelConfigView,
  SessionSummary,
  SystemUpdatesResponse,
  VaultKeyManager,
} from "@hydra/protocol";
import { AppearanceSection } from "./AppearanceSection.js";
import { MachineSkillsSection } from "./MachineSkillsSection.js";
import { SystemUpdatesSection, type UpdateTab } from "./SystemUpdatesSection.js";
import { AccountsSettingsSection } from "./accounts/AccountsSettingsSection.js";
import { useTranslation } from "../i18n/index.js";

export type SettingsSection = "appearance" | "machine_skills" | "accounts" | "system_updates";

export interface SettingsModalProps {
  client: HydraClient;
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
  initialAccountsData?: ListCLIAccountsResponse | null;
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
  initialAccountsData = null,
}: SettingsModalProps) {
  const { t } = useTranslation();
  const [section, setSection] = useState<SettingsSection>(initialSection);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !e.defaultPrevented) {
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
      id: "appearance",
      label: t("settings.nav.appearance"),
      icon: <Palette className="h-3.5 w-3.5 shrink-0" />,
      hasDot: false,
    },
    {
      id: "machine_skills",
      label: t("settings.nav.machineSkills"),
      icon: <Server className="h-3.5 w-3.5 shrink-0" />,
      hasDot: showSkillsDot,
    },
    {
      id: "accounts",
      label: t("settings.nav.accounts"),
      icon: <KeyRound className="h-3.5 w-3.5 shrink-0" />,
      hasDot: false,
    },
    {
      id: "system_updates",
      label: t("settings.nav.systemUpdates"),
      icon: <ArrowUpCircle className="h-3.5 w-3.5 shrink-0" />,
      hasDot: releaseUpdateAvailable,
    },
  ];

  const sectionSubtitle =
    section === "appearance"
      ? t("settings.subtitle.appearance")
      : section === "machine_skills"
      ? activeMachine
        ? t("settings.subtitle.machineSkillsNamed", { name: activeMachine.name })
        : t("settings.subtitle.machineSkills")
      : section === "accounts"
      ? activeMachine
        ? t("settings.subtitle.accountsNamed", { name: activeMachine.name })
        : t("settings.subtitle.accounts")
      : t("settings.subtitle.systemUpdates");

  return (
    <div
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-overlay backdrop-blur-xs p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label={t("settings.title")}
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="w-full sm:max-w-4xl h-[90dvh] sm:h-[82dvh] max-h-[760px] flex flex-col rounded-t-2xl sm:rounded-2xl border border-line bg-surface text-fg shadow-2xl overflow-hidden safe-pb">
        {/* Top Modal Header */}
        <div className="shrink-0 flex items-center justify-between gap-3 border-b border-line-subtle px-5 py-3.5 bg-surface-subtle">
          <div className="flex items-center gap-2.5 min-w-0">
            <Settings className="h-4 w-4 text-accent-text shrink-0" />
            <div className="min-w-0">
              <h2 className="text-sm font-semibold tracking-tight text-fg truncate">
                {t("settings.title")}
              </h2>
              <p className="text-[11px] text-fg-muted truncate">{sectionSubtitle}</p>
            </div>
          </div>

          <button
            type="button"
            onClick={onClose}
            aria-label={t("settings.closeAria")}
            className="h-7 w-7 inline-flex items-center justify-center rounded-lg border border-line text-fg-muted hover:bg-hover hover:text-fg transition shrink-0"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {/* Mobile Pill Section Switcher */}
        <div
          role="tablist"
          aria-label={t("settings.sectionsAria")}
          className="md:hidden shrink-0 flex items-center gap-1.5 border-b border-line-subtle bg-surface-subtle px-4 py-2 overflow-x-auto no-scrollbar"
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
                className={`relative flex-1 min-w-fit h-8 inline-flex items-center justify-center gap-1.5 rounded-lg border px-3 text-xs font-medium transition ${
                  active
                    ? "border-accent-line bg-accent-subtle text-fg"
                    : "border-line-subtle bg-surface text-fg-muted hover:text-fg-secondary"
                }`}
              >
                {item.icon}
                <span className="truncate">{item.label}</span>
                {item.hasDot && (
                  <span
                    aria-hidden="true"
                    className="h-1.5 w-1.5 rounded-full bg-warning-solid shrink-0"
                  />
                )}
              </button>
            );
          })}
        </div>

        {/* Main Split Layout (Desktop Left Nav + Active Section Body) */}
        <div className="flex-1 min-h-0 flex flex-col md:flex-row overflow-hidden">
          <nav
            aria-label={t("settings.navAria")}
            className="hidden md:flex md:flex-col w-52 shrink-0 border-r border-line-subtle bg-surface-subtle p-2.5 gap-1"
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
                      ? "bg-active text-fg"
                      : "text-fg-muted hover:bg-hover hover:text-fg-secondary"
                  }`}
                >
                  <span className="flex items-center gap-2 min-w-0">
                    {item.icon}
                    <span className="truncate">{item.label}</span>
                  </span>
                  {item.hasDot && (
                    <span
                      aria-hidden="true"
                      className="h-2 w-2 rounded-full bg-warning-solid shrink-0"
                    />
                  )}
                </button>
              );
            })}
          </nav>

          <div className="flex-1 min-w-0 min-h-0 flex flex-col overflow-hidden">
            {section === "appearance" ? (
              <AppearanceSection />
            ) : section === "machine_skills" ? (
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
            ) : section === "accounts" ? (
              <AccountsSettingsSection
                client={client}
                vault={vault}
                machine={activeMachine}
                onRequestUnlock={onRequestUnlock}
                initialData={initialAccountsData}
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
