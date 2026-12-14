import {
  ActionHubSelfUpdate,
  ActionSelfUpdate,
  EventFleetUpdateProgress,
  type FleetMachineCommand,
  type FleetNodeProgress,
  type FleetUpdateRequest,
  type FleetUpdateSnapshot,
  type ReleaseCommit,
  type SelfUpdateRequest,
  type SessionSummary,
  type SystemUpdatesResponse,
  type SystemVersionResponse,
  type UpdateManifest,
  type UpdateNodeStatus,
  type VaultKeyManager,
  type WireFrame,
} from "@actrls/protocol";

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

export function formatTargetSummary(selectHub: boolean, machineCount: number): string {
  const parts: string[] = [];
  if (machineCount > 0) {
    parts.push(`${machineCount} ${machineCount === 1 ? "Agent" : "Agents"}`);
  }
  if (selectHub) {
    parts.push("Hub");
  }
  return parts.join(" + ");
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
  ver: SystemVersionResponse,
  targetVersion: string,
  targetCommit?: string,
  targetChannel?: string
): boolean {
  if (targetChannel === "dev" && targetCommit) {
    return commitsMatch(ver.commit, targetCommit);
  }
  if (ver.version === targetVersion) {
    if (targetCommit && ver.commit) {
      return commitsMatch(ver.commit, targetCommit);
    }
    return true;
  }
  return false;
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
