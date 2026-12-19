import {
  ActionHubSelfUpdate,
  ActionSelfUpdate,
  ActionSetHubNetworkConfig,
  ActionSetMachineNetworkConfig,
  EventFleetUpdateProgress,
  type FleetMachineCommand,
  type FleetNodeProgress,
  type FleetUpdateRequest,
  type FleetUpdateSnapshot,
  type MachineInfo,
  type NetworkAccelMode,
  type ReleaseCommit,
  type SelfUpdateRequest,
  type SessionSummary,
  type SetHubNetworkConfigPayload,
  type SetMachineNetworkConfigPayload,
  type SignedWriteEnvelope,
  type SystemUpdatesResponse,
  type SystemVersionResponse,
  type UpdateManifest,
  type UpdateNodeStatus,
  type VaultKeyManager,
  type WireFrame,
} from "@hydra/protocol";
import { DEFAULT_LOCALE, translate, type Locale } from "../i18n/index.js";

export type UpdateTab = "release" | "dev";

export type RolloutSnapshotSource = "start" | "ws" | "poll";

export interface GroupedCommits {
  feat: ReleaseCommit[];
  fix: ReleaseCommit[];
  other: ReleaseCommit[];
}

export interface FleetSelection {
  selectHub: boolean;
  selectedMachineIds: string[];
}

const COMMIT_PREFIX_RE = /^([a-z]+)(?:\([^)]+\))?!?:/i;
const CONTROL_CHAR_RE = /[\u0000-\u001f\u007f]/;
const PROXY_SCHEME_RE = /^(https?|socks5h?):\/\//i;
const MIRROR_SCHEME_RE = /^https:\/\//i;
const ALLOWED_PROXY_PROTOCOLS = new Set(["http:", "https:", "socks5:", "socks5h:"]);
const MAX_NO_PROXY_LENGTH = 2048;

export function isValidExternalHttpUrl(raw: string | undefined): boolean {
  const trimmed = raw?.trim() ?? "";
  if (!trimmed || CONTROL_CHAR_RE.test(trimmed)) return false;
  try {
    const parsed = new URL(trimmed);
    return parsed.protocol === "https:" && !parsed.username && !parsed.password;
  } catch {
    return false;
  }
}

export function hasFleetUpdateAvailable(resp: SystemUpdatesResponse | null | undefined): boolean {
  if (!resp || !resp.available || !resp.manifest) return false;
  if (resp.hub?.update_available) return true;
  return (resp.machines ?? []).some((m) => m.online && m.update_available);
}

export function isNodeSelectable(node: UpdateNodeStatus | undefined): boolean {
  return Boolean(node && node.eligible && node.artifact?.url && node.artifact?.sha256);
}

export function defaultFleetSelection(resp: SystemUpdatesResponse | null | undefined): FleetSelection {
  if (!resp || !resp.available || !resp.manifest) {
    return { selectHub: false, selectedMachineIds: [] };
  }
  const selectHub = Boolean(isNodeSelectable(resp.hub) && resp.hub.update_available);
  const selectedMachineIds = (resp.machines ?? [])
    .filter((m) => m.online && isNodeSelectable(m) && m.update_available && Boolean(m.machine_id))
    .map((m) => m.machine_id as string);
  return { selectHub, selectedMachineIds };
}

export function groupReleaseCommits(commits: ReleaseCommit[] | undefined): GroupedCommits {
  const grouped: GroupedCommits = { feat: [], fix: [], other: [] };
  if (!commits || commits.length === 0) return grouped;

  for (const commit of commits) {
    let kind = commit.type?.trim().toLowerCase() ?? "";
    if (!kind) {
      const m = COMMIT_PREFIX_RE.exec(commit.subject?.trim() ?? "");
      kind = m ? m[1].toLowerCase() : "other";
    }
    if (kind === "feat") {
      grouped.feat.push(commit);
    } else if (kind === "fix") {
      grouped.fix.push(commit);
    } else {
      grouped.other.push(commit);
    }
  }
  return grouped;
}

export function countActiveSessions(sessions: SessionSummary[]): number {
  let count = 0;
  for (const s of sessions) {
    const st = String(s.status);
    if (st === "running" || st === "waiting_input" || st === "busy") {
      count += 1;
    }
  }
  return count;
}

export function formatTargetSummary(
  selectHub: boolean,
  machineCount: number,
  locale: Locale = DEFAULT_LOCALE
): string {
  const parts: string[] = [];
  if (machineCount > 0) {
    parts.push(
      machineCount === 1
        ? translate(locale, "updates.target.agentOne")
        : translate(locale, "updates.target.agentMany", { count: machineCount })
    );
  }
  if (selectHub) {
    parts.push(translate(locale, "updates.target.hub"));
  }
  return parts.join(" + ");
}

export function formatIsoTime(raw: string | undefined): string {
  if (!raw) return "";
  const d = new Date(raw);
  if (Number.isNaN(d.getTime())) return raw;
  return d.toISOString().replace("T", " ").slice(0, 16) + " UTC";
}

export function shortCommit(commit: string | undefined, fallback?: string): string {
  if (fallback?.trim()) return fallback.trim();
  const c = commit?.trim() ?? "";
  return c.length > 7 ? c.slice(0, 7) : c;
}

export function isRolloutInProgress(snap: FleetUpdateSnapshot | null | undefined): boolean {
  return Boolean(snap && (snap.status === "running" || snap.status === "restarting_hub"));
}

function rolloutStatusRank(status: string): number {
  switch (status) {
    case "running":
      return 1;
    case "restarting_hub":
      return 2;
    case "completed":
    case "failed":
    case "aborted":
      return 3;
    default:
      return 0;
  }
}

function nodeStatusRank(status: string): number {
  switch (status) {
    case "pending":
    case "queued":
      return 1;
    case "downloading":
    case "updating":
    case "verifying":
      return 2;
    case "restarting":
      return 3;
    case "completed":
    case "failed":
    case "skipped":
      return 4;
    default:
      return 0;
  }
}

function fleetNodeKey(node: FleetNodeProgress): string {
  return node.machine_id || node.name;
}

/**
 * Monotonically merges an incoming FleetUpdateSnapshot onto the current snapshot.
 *
 * Guarantees:
 * - Initial HTTP 202 ("start") responses never overwrite an existing snapshot with the
 *   same rollout_id (preventing races against fast WS transitions or polls).
 * - For the same rollout_id, rollout lifecycle rank and per-node progress ranks never
 *   regress, even when multiple transitions occur within the same Unix second.
 * - Genuinely newer rollout_ids replace previous snapshots cleanly, while stale
 *   background polls for an older rollout_id cannot clobber a newer rollout.
 */
export function mergeRolloutSnapshot(
  prev: FleetUpdateSnapshot | null | undefined,
  next: FleetUpdateSnapshot,
  source: RolloutSnapshotSource
): FleetUpdateSnapshot {
  if (!prev) {
    return next;
  }

  if (prev.rollout_id !== next.rollout_id) {
    if (source === "start") {
      return next;
    }
    if (next.started_at > prev.started_at) {
      return next;
    }
    if (next.started_at < prev.started_at) {
      return prev;
    }
    if (source === "ws") {
      return next;
    }
    return next.updated_at > prev.updated_at ? next : prev;
  }

  if (source === "start") {
    return prev;
  }

  const prevRolloutRank = rolloutStatusRank(prev.status);
  const nextRolloutRank = rolloutStatusRank(next.status);
  if (nextRolloutRank < prevRolloutRank) {
    return prev;
  }
  let advanced = nextRolloutRank > prevRolloutRank;

  if (prev.hub) {
    if (!next.hub) {
      return prev;
    }
    const prevHubRank = nodeStatusRank(prev.hub.status);
    const nextHubRank = nodeStatusRank(next.hub.status);
    if (nextHubRank < prevHubRank) {
      return prev;
    }
    if (nextHubRank > prevHubRank) {
      advanced = true;
    }
  } else if (next.hub) {
    advanced = true;
  }

  const nextMachinesByKey = new Map<string, FleetNodeProgress>();
  for (const m of next.machines) {
    nextMachinesByKey.set(fleetNodeKey(m), m);
  }
  for (const pm of prev.machines) {
    const nm = nextMachinesByKey.get(fleetNodeKey(pm));
    if (!nm) {
      return prev;
    }
    const prevRank = nodeStatusRank(pm.status);
    const nextRank = nodeStatusRank(nm.status);
    if (nextRank < prevRank) {
      return prev;
    }
    if (nextRank > prevRank) {
      advanced = true;
    }
  }
  if (next.machines.length > prev.machines.length) {
    advanced = true;
  }

  if (advanced) {
    return next;
  }

  if (next.updated_at < prev.updated_at) {
    return prev;
  }
  if (next.updated_at > prev.updated_at) {
    return next;
  }

  return source === "ws" ? next : prev;
}

export function extractFleetUpdateSnapshot(frame: WireFrame): FleetUpdateSnapshot | null {
  if (frame.type !== "event" || frame.action !== EventFleetUpdateProgress) {
    return null;
  }
  const p = frame.payload;
  if (!p || typeof p !== "object") return null;
  const obj = p as Partial<FleetUpdateSnapshot>;
  if (
    typeof obj.rollout_id !== "string" ||
    !obj.rollout_id ||
    typeof obj.status !== "string" ||
    !Array.isArray(obj.machines)
  ) {
    return null;
  }
  return obj as FleetUpdateSnapshot;
}

export function commitsMatch(a: string | undefined, b: string | undefined): boolean {
  const na = (a ?? "").trim().toLowerCase();
  const nb = (b ?? "").trim().toLowerCase();
  if (na.length < 7 || nb.length < 7) return false;
  return na === nb || na.startsWith(nb) || nb.startsWith(na);
}

export function versionMatchesTarget(
  ver: SystemVersionResponse | { version?: string; commit?: string },
  targetVersion: string,
  targetCommit?: string,
  targetChannel?: string
): boolean {
  if (targetChannel === "dev" && targetCommit) {
    return commitsMatch(ver.commit, targetCommit);
  }
  const actualNorm = (ver.version ?? "").trim().toLowerCase().replace(/^v/, "");
  const targetNorm = targetVersion.trim().toLowerCase().replace(/^v/, "");
  if (actualNorm && targetNorm && actualNorm === targetNorm) {
    if (targetCommit && ver.commit) {
      return commitsMatch(ver.commit, targetCommit);
    }
    return true;
  }
  return false;
}

/**
 * Reconciles restarting agent nodes against live online machine metadata so an
 * agent that has already restarted and reconnected on the target version renders
 * as "completed" instead of spinning indefinitely in "restarting".
 */
export function reconcileRolloutMachines(
  rollout: FleetUpdateSnapshot | null,
  machines: MachineInfo[]
): FleetUpdateSnapshot | null {
  if (!rollout || rollout.machines.length === 0 || machines.length === 0) {
    return rollout;
  }
  const byId = new Map<string, MachineInfo>();
  for (const m of machines) {
    if (m.machine_id) {
      byId.set(m.machine_id, m);
    }
  }
  let changed = false;
  const nextMachines = rollout.machines.map((node) => {
    if (node.status !== "restarting" || !node.machine_id) {
      return node;
    }
    const live = byId.get(node.machine_id);
    if (!live || !live.online) {
      return node;
    }
    const targetVer = (node.target_version || rollout.version || "").trim();
    const prevNorm = (node.previous_version ?? "").trim().toLowerCase().replace(/^v/, "");
    const targetNorm = targetVer.toLowerCase().replace(/^v/, "");
    if (prevNorm && targetNorm && prevNorm === targetNorm) {
      return node;
    }
    if (
      versionMatchesTarget(
        { version: live.version ?? "", commit: live.commit },
        targetVer,
        rollout.commit,
        rollout.channel
      )
    ) {
      changed = true;
      return {
        ...node,
        status: "completed",
        error: undefined,
      };
    }
    return node;
  });
  if (!changed) {
    return rollout;
  }
  return {
    ...rollout,
    machines: nextMachines,
  };
}

export async function buildSignedFleetUpdateRequest(params: {
  vault: VaultKeyManager;
  channel: "release" | "dev";
  manifest: UpdateManifest;
  hub: UpdateNodeStatus;
  machines: UpdateNodeStatus[];
  selectHub: boolean;
  selectedMachineIds: string[];
  continueOnAgentError: boolean;
}): Promise<FleetUpdateRequest> {
  const {
    vault,
    channel,
    manifest,
    hub,
    machines,
    selectHub,
    selectedMachineIds,
    continueOnAgentError,
  } = params;

  if (!vault.isUnlocked()) {
    throw new Error("Vault signing key is locked");
  }

  const commit = manifest.commit?.trim() || undefined;
  let hubCommand: FleetUpdateRequest["hub_command"];

  if (selectHub) {
    if (!isNodeSelectable(hub) || !hub.artifact) {
      throw new Error(hub.ineligible_reason || "Hub is not eligible for self-update");
    }
    const hubPayload: SelfUpdateRequest = {
      channel,
      version: manifest.version,
      ...(commit ? { commit } : {}),
      asset_url: hub.artifact.url,
      sha256: hub.artifact.sha256,
    };
    hubCommand = await vault.signWriteEnvelope("hub", ActionHubSelfUpdate, hubPayload);
  }

  const machineCommands: FleetMachineCommand[] = [];
  const selectedSet = new Set(selectedMachineIds);
  const byId = new Map<string, UpdateNodeStatus>();
  for (const m of machines) {
    if (m.machine_id) byId.set(m.machine_id, m);
  }

  for (const machineId of selectedSet) {
    const node = byId.get(machineId);
    if (!node || !isNodeSelectable(node) || !node.artifact) {
      throw new Error(
        node?.ineligible_reason || `Machine ${machineId} is not eligible for self-update`
      );
    }
    const payload: SelfUpdateRequest = {
      channel,
      version: manifest.version,
      ...(commit ? { commit } : {}),
      asset_url: node.artifact.url,
      sha256: node.artifact.sha256,
    };
    const signed = await vault.signWriteEnvelope(machineId, ActionSelfUpdate, payload);
    machineCommands.push({
      machine_id: machineId,
      command: signed,
    });
  }

  if (!hubCommand && machineCommands.length === 0) {
    throw new Error("Select at least one eligible node to update");
  }

  return {
    channel,
    version: manifest.version,
    ...(commit ? { commit } : {}),
    continue_on_agent_error: continueOnAgentError,
    ...(hubCommand ? { hub_command: hubCommand } : {}),
    ...(machineCommands.length > 0 ? { machine_commands: machineCommands } : {}),
  };
}

function splitUrlAuthorityAndPath(raw: string): { authority: string; path: string } {
  const schemeSep = raw.indexOf("://");
  const rest = schemeSep >= 0 ? raw.slice(schemeSep + 3) : raw;
  let end = rest.length;
  for (const sep of ["/", "?", "#"]) {
    const idx = rest.indexOf(sep);
    if (idx >= 0 && idx < end) {
      end = idx;
    }
  }
  return {
    authority: rest.slice(0, end),
    path: rest.slice(end),
  };
}

function hasEmptyPortSuffix(hostPart: string): boolean {
  return !hostPart.endsWith("]") && hostPart.endsWith(":");
}

function hasPathTraversalSegment(rawPath: string): boolean {
  if (!rawPath) return false;
  for (const segment of rawPath.split("/")) {
    if (!segment) continue;
    if (segment === "..") return true;
    try {
      if (decodeURIComponent(segment) === "..") return true;
    } catch {
      return true;
    }
  }
  return false;
}

function isValidPortString(portStr: string): boolean {
  if (!portStr) return true;
  if (!/^\d+$/.test(portStr)) return false;
  const num = Number(portStr);
  return Number.isInteger(num) && num >= 1 && num <= 65535;
}

export interface NetworkAccelFormInput {
  mode: NetworkAccelMode;
  proxyUrl: string;
  mirrorUrl: string;
  preserveProxyCredentials?: boolean;
  noProxy?: string;
}

export function validateNetworkAccelForm(
  input: NetworkAccelFormInput,
  locale: Locale = DEFAULT_LOCALE
): string | null {
  const { mode, proxyUrl, mirrorUrl, preserveProxyCredentials = false, noProxy } = input;

  if (mode !== "direct" && mode !== "proxy" && mode !== "mirror") {
    return translate(locale, "networkAccel.val.unsupportedMode", { mode: String(mode) });
  }

  if (noProxy !== undefined) {
    if (CONTROL_CHAR_RE.test(noProxy)) {
      return translate(locale, "networkAccel.val.noProxyControlChars");
    }
    if (noProxy.length > MAX_NO_PROXY_LENGTH) {
      return translate(locale, "networkAccel.val.noProxyMaxLen", {
        max: MAX_NO_PROXY_LENGTH,
      });
    }
  }

  if (mode === "direct") {
    return null;
  }

  if (mode === "proxy") {
    if (CONTROL_CHAR_RE.test(proxyUrl)) {
      return translate(locale, "networkAccel.val.proxyControlChars");
    }
    if (preserveProxyCredentials) {
      return null;
    }
    const trimmed = proxyUrl.trim();
    if (!trimmed) {
      return translate(locale, "networkAccel.val.proxyRequired");
    }
    if (!PROXY_SCHEME_RE.test(trimmed)) {
      return translate(locale, "networkAccel.val.proxyScheme");
    }
    if (trimmed.includes("?") || trimmed.includes("#")) {
      return translate(locale, "networkAccel.val.proxyQuery");
    }
    const { authority } = splitUrlAuthorityAndPath(trimmed);
    const atIdx = authority.lastIndexOf("@");
    const hostPart = atIdx >= 0 ? authority.slice(atIdx + 1) : authority;
    if (!hostPart || hasEmptyPortSuffix(hostPart)) {
      return translate(locale, "networkAccel.val.proxyHostPort");
    }
    let parsed: URL;
    try {
      parsed = new URL(trimmed);
    } catch {
      return translate(locale, "networkAccel.val.proxyInvalid");
    }
    if (!ALLOWED_PROXY_PROTOCOLS.has(parsed.protocol.toLowerCase())) {
      return translate(locale, "networkAccel.val.proxyScheme");
    }
    if (!parsed.hostname.trim()) {
      return translate(locale, "networkAccel.val.proxyHostname");
    }
    if (parsed.search || parsed.hash) {
      return translate(locale, "networkAccel.val.proxyQuery");
    }
    if (!isValidPortString(parsed.port)) {
      return translate(locale, "networkAccel.val.proxyPort");
    }
    return null;
  }

  // mode === "mirror"
  if (CONTROL_CHAR_RE.test(mirrorUrl)) {
    return translate(locale, "networkAccel.val.mirrorControlChars");
  }
  const trimmed = mirrorUrl.trim();
  if (!trimmed) {
    return translate(locale, "networkAccel.val.mirrorRequired");
  }
  if (!MIRROR_SCHEME_RE.test(trimmed)) {
    return translate(locale, "networkAccel.val.mirrorScheme");
  }
  if (trimmed.includes("?") || trimmed.includes("#")) {
    return translate(locale, "networkAccel.val.mirrorQuery");
  }
  const { authority, path } = splitUrlAuthorityAndPath(trimmed);
  if (authority.includes("@")) {
    return translate(locale, "networkAccel.val.mirrorCreds");
  }
  if (!authority || hasEmptyPortSuffix(authority)) {
    return translate(locale, "networkAccel.val.mirrorHostPort");
  }
  if (hasPathTraversalSegment(path)) {
    return translate(locale, "networkAccel.val.mirrorTraversal");
  }
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return translate(locale, "networkAccel.val.mirrorInvalid");
  }
  if (parsed.protocol.toLowerCase() !== "https:") {
    return translate(locale, "networkAccel.val.mirrorScheme");
  }
  if (parsed.username || parsed.password) {
    return translate(locale, "networkAccel.val.mirrorCreds");
  }
  if (parsed.search || parsed.hash) {
    return translate(locale, "networkAccel.val.mirrorQuery");
  }
  if (!parsed.hostname.trim()) {
    return translate(locale, "networkAccel.val.mirrorHostname");
  }
  if (!isValidPortString(parsed.port)) {
    return translate(locale, "networkAccel.val.mirrorPort");
  }
  return null;
}

export async function buildSignedSetHubNetworkConfig(
  vault: VaultKeyManager,
  payload: SetHubNetworkConfigPayload
): Promise<SignedWriteEnvelope<SetHubNetworkConfigPayload>> {
  if (!vault.isUnlocked()) {
    throw new Error("Vault signing key is locked");
  }

  const proxyUrl = payload.proxy_url?.trim() ?? "";
  const mirrorUrl = payload.mirror_url?.trim() ?? "";
  const preserveCreds = Boolean(payload.preserve_proxy_credentials);

  const validationError = validateNetworkAccelForm({
    mode: payload.mode,
    proxyUrl,
    mirrorUrl,
    preserveProxyCredentials: preserveCreds,
  });
  if (validationError) {
    throw new Error(validationError);
  }

  const normalized: SetHubNetworkConfigPayload = {
    mode: payload.mode,
    ...(proxyUrl ? { proxy_url: proxyUrl } : {}),
    ...(preserveCreds ? { preserve_proxy_credentials: true } : {}),
    ...(mirrorUrl ? { mirror_url: mirrorUrl } : {}),
  };

  return vault.signWriteEnvelope("hub", ActionSetHubNetworkConfig, normalized);
}

export async function buildSignedSetMachineNetworkConfig(
  vault: VaultKeyManager,
  machineId: string,
  payload: SetMachineNetworkConfigPayload
): Promise<SignedWriteEnvelope<SetMachineNetworkConfigPayload>> {
  if (!vault.isUnlocked()) {
    throw new Error("Vault signing key is locked");
  }

  const trimmedMachineId = machineId.trim();
  if (!trimmedMachineId) {
    throw new Error("Machine ID is required");
  }

  const proxyUrl = payload.proxy_url?.trim() ?? "";
  const mirrorUrl = payload.mirror_url?.trim() ?? "";
  const noProxy = payload.no_proxy?.trim() ?? "";
  const preserveCreds = Boolean(payload.preserve_proxy_credentials);

  const validationError = validateNetworkAccelForm({
    mode: payload.mode,
    proxyUrl,
    mirrorUrl,
    preserveProxyCredentials: preserveCreds,
    noProxy,
  });
  if (validationError) {
    throw new Error(validationError);
  }

  const normalized: SetMachineNetworkConfigPayload = {
    mode: payload.mode,
    ...(proxyUrl ? { proxy_url: proxyUrl } : {}),
    ...(preserveCreds ? { preserve_proxy_credentials: true } : {}),
    ...(mirrorUrl ? { mirror_url: mirrorUrl } : {}),
    ...(noProxy ? { no_proxy: noProxy } : {}),
    apply_to_runtimes: Boolean(payload.apply_to_runtimes),
  };

  return vault.signWriteEnvelope(trimmedMachineId, ActionSetMachineNetworkConfig, normalized);
}
