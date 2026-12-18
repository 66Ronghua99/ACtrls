import {
  ActionCancelCLILogin,
  ActionDeleteCLIAccount,
  ActionDismissError,
  ActionGetCLILoginStatus,
  ActionGetMachineNetworkConfig,
  ActionListCLIAccounts,
  ActionRefreshCLIAccount,
  ActionSetMachineNetworkConfig,
  ActionStartCLILogin,
  ActionSubmitCLILoginCode,
  ActionSwitchCLIAccount,
  ActionUpdateCLIAccount,
  type CachedSnapshot,
  type CancelCLILoginRequest,
  type CancelCLILoginResponse,
  type DeleteCLIAccountRequest,
  type DeleteCLIAccountResponse,
  type DismissErrorPayload,
  type DismissErrorResponse,
  type ErrorCode,
  type FleetUpdateRequest,
  type FleetUpdateSnapshot,
  type GetCLILoginStatusRequest,
  type GetCLILoginStatusResponse,
  type ListCLIAccountsRequest,
  type ListCLIAccountsResponse,
  type MachineInfo,
  type NetworkAccelConfigView,
  type RefreshCLIAccountRequest,
  type RefreshCLIAccountResponse,
  type SessionSummary,
  type SetHubNetworkConfigPayload,
  type SetMachineNetworkConfigPayload,
  type SignedWriteEnvelope,
  type StartCLILoginRequest,
  type StartCLILoginResponse,
  type SubmitCLILoginCodeRequest,
  type SubmitCLILoginCodeResponse,
  type SwitchCLIAccountRequest,
  type SwitchCLIAccountResponse,
  type SystemUpdatesResponse,
  type SystemVersionResponse,
  type UpdateCLIAccountRequest,
  type UpdateCLIAccountResponse,
  type WireFrame,
} from "./types.js";
import {
  ActionGetCoworker,
  ActionGetWorkroom,
  ActionListCoworkers,
  ActionListWorkrooms,
  type GetCoworkerRequest,
  type GetCoworkerResponse,
  type GetWorkroomRequest,
  type GetWorkroomResponse,
  type ListCoworkersRequest,
  type ListCoworkersResponse,
  type ListWorkroomsRequest,
  type ListWorkroomsResponse,
} from "./coworkers.js";

const CACHE_IDB_NAME = "hydra_cache_v1";
const LEGACY_CACHE_IDB_NAME = "actrls_cache_v1";
const CACHE_IDB_STORE = "snapshots";
const CACHE_IDB_KEY = "latest";

const KNOWN_ERROR_CODES = new Set<ErrorCode>([
  "ERR_INVALID_SIGNATURE",
  "ERR_CLOCK_SKEW",
  "ERR_REPLAY_NONCE",
  "ERR_MACHINE_READONLY",
  "ERR_MACHINE_OFFLINE",
  "ERR_PATH_FORBIDDEN",
  "ERR_SESSION_BUSY",
  "ERR_UNAUTHORIZED",
  "ERR_BAD_REQUEST",
  "ERR_NOT_FOUND",
  "ERR_INTERNAL",
  "ERR_UPDATE_IN_PROGRESS",
  "ERR_UPDATE_NOT_SUPPORTED",
]);

function isErrorCode(v: unknown): v is ErrorCode {
  return typeof v === "string" && KNOWN_ERROR_CODES.has(v as ErrorCode);
}

function mapStatusToErrorCode(status: number): ErrorCode {
  switch (status) {
    case 400:
      return "ERR_BAD_REQUEST";
    case 401:
    case 403:
      return "ERR_UNAUTHORIZED";
    case 404:
      return "ERR_NOT_FOUND";
    case 409:
      return "ERR_UPDATE_IN_PROGRESS";
    case 503:
      return "ERR_MACHINE_OFFLINE";
    default:
      return "ERR_INTERNAL";
  }
}

async function extractErrorText(resp: Response): Promise<string> {
  const text = await resp.text();
  try {
    const parsed = JSON.parse(text) as { code?: unknown; error?: unknown };
    const errText = typeof parsed.error === "string" ? parsed.error.trim() : "";
    const codeText = typeof parsed.code === "string" ? parsed.code.trim() : "";
    if (errText && codeText) {
      return `${codeText}: ${errText}`;
    }
    if (errText) {
      return errText;
    }
  } catch {
    // fall through to raw text
  }
  const trimmed = text.trim();
  return trimmed || `HTTP ${resp.status} ${resp.statusText}`.trim();
}

async function hasCacheDB(dbName: string): Promise<boolean> {
  if (typeof indexedDB === "undefined") return false;
  if (typeof indexedDB.databases === "function") {
    try {
      const dbs = await indexedDB.databases();
      return dbs.some((db) => db.name === dbName);
    } catch {
      // Fall back to direct open when databases() is unsupported or blocked.
    }
  }
  return true;
}

function openCacheDB(dbName = CACHE_IDB_NAME): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    const req = indexedDB.open(dbName, 1);
    req.onupgradeneeded = () => {
      if (!req.result.objectStoreNames.contains(CACHE_IDB_STORE)) {
        req.result.createObjectStore(CACHE_IDB_STORE);
      }
    };
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error ?? new Error("Failed to open cache IndexedDB"));
  });
}

async function loadSnapshotFromDB(dbName: string): Promise<CachedSnapshot | null> {
  const db = await openCacheDB(dbName);
  try {
    if (!db.objectStoreNames.contains(CACHE_IDB_STORE)) {
      return null;
    }
    return await new Promise<CachedSnapshot | null>((resolve, reject) => {
      const tx = db.transaction(CACHE_IDB_STORE, "readonly");
      const req = tx.objectStore(CACHE_IDB_STORE).get(CACHE_IDB_KEY);
      req.onsuccess = () => resolve((req.result as CachedSnapshot | undefined) ?? null);
      req.onerror = () => reject(req.error ?? new Error("Failed to load cached snapshot"));
    });
  } finally {
    db.close();
  }
}

async function saveSnapshotToDB(snapshot: CachedSnapshot, dbName: string): Promise<void> {
  const db = await openCacheDB(dbName);
  try {
    await new Promise<void>((resolve, reject) => {
      const tx = db.transaction(CACHE_IDB_STORE, "readwrite");
      tx.objectStore(CACHE_IDB_STORE).put(snapshot, CACHE_IDB_KEY);
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error ?? new Error("Failed to save cached snapshot"));
      tx.onabort = () => reject(tx.error ?? new Error("Snapshot cache transaction aborted"));
    });
  } finally {
    db.close();
  }
}

async function clearSnapshotFromDB(dbName: string): Promise<void> {
  const db = await openCacheDB(dbName);
  try {
    if (!db.objectStoreNames.contains(CACHE_IDB_STORE)) {
      return;
    }
    await new Promise<void>((resolve, reject) => {
      const tx = db.transaction(CACHE_IDB_STORE, "readwrite");
      tx.objectStore(CACHE_IDB_STORE).delete(CACHE_IDB_KEY);
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error ?? new Error("Failed to clear cached snapshot"));
      tx.onabort = () => reject(tx.error ?? new Error("Snapshot cache clear transaction aborted"));
    });
  } finally {
    db.close();
  }
}

export class HydraClient {
  private readonly baseURL: string;
  private onUnauthorized?: () => void;
  private refreshInFlight: Promise<"ok" | "unauthorized" | "error"> | null = null;
  private eventListeners = new Set<(frame: WireFrame) => void>();

  constructor(baseURL = "", onUnauthorized?: () => void) {
    this.baseURL = baseURL.replace(/\/+$/, "");
    this.onUnauthorized = onUnauthorized;
  }

  subscribeEvent(listener: (frame: WireFrame) => void): () => void {
    this.eventListeners.add(listener);
    return () => {
      this.eventListeners.delete(listener);
    };
  }

  setOnUnauthorized(cb?: () => void): void {
    this.onUnauthorized = cb;
  }

  private async refreshAuth(): Promise<"ok" | "unauthorized" | "error"> {
    if (this.refreshInFlight) {
      return this.refreshInFlight;
    }
    const pending = (async (): Promise<"ok" | "unauthorized" | "error"> => {
      try {
        const resp = await fetch(`${this.baseURL}/api/auth/refresh`, {
          method: "POST",
          credentials: "include",
        });
        if (resp.ok) return "ok";
        if (resp.status === 401 || resp.status === 403) return "unauthorized";
        return "error";
      } catch {
        return "error";
      }
    })();
    this.refreshInFlight = pending;
    try {
      return await pending;
    } finally {
      if (this.refreshInFlight === pending) {
        this.refreshInFlight = null;
      }
    }
  }

  async ensureRefreshed(): Promise<boolean> {
    return (await this.refreshAuth()) === "ok";
  }

  private async fetchWithAuth(input: string, init: RequestInit = {}): Promise<Response> {
    let resp = await fetch(input, { ...init, credentials: "include" });
    if (resp.status !== 401 || init.signal?.aborted) {
      return resp;
    }
    const refreshed = await this.ensureRefreshed();
    if (init.signal?.aborted) {
      return resp;
    }
    if (!refreshed) {
      this.onUnauthorized?.();
      return resp;
    }
    resp = await fetch(input, { ...init, credentials: "include" });
    if (resp.status === 401 && !init.signal?.aborted) {
      this.onUnauthorized?.();
    }
    return resp;
  }

  async login(body: {
    password: string;
    totp_code?: string;
    recovery_code?: string;
    device_label?: string;
  }): Promise<{ device_id: string; vault_salt: string; owner_pubkey: string }> {
    const resp = await fetch(`${this.baseURL}/api/auth/login`, {
      method: "POST",
      credentials: "include",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    if (!resp.ok) throw new Error(await extractErrorText(resp));
    return resp.json();
  }

  async logout(): Promise<void> {
    const resp = await fetch(`${this.baseURL}/api/auth/logout`, {
      method: "POST",
      credentials: "include",
    });
    if (!resp.ok) throw new Error(await extractErrorText(resp));
  }

  async refresh(): Promise<{ status: string; device_id: string }> {
    const resp = await fetch(`${this.baseURL}/api/auth/refresh`, {
      method: "POST",
      credentials: "include",
    });
    if (!resp.ok) throw new Error(await extractErrorText(resp));
    return resp.json();
  }

  async me(): Promise<{ vault_salt: string; owner_pubkey: string } | null> {
    const resp = await this.fetchWithAuth(`${this.baseURL}/api/auth/me`);
    if (resp.status === 401) return null;
    if (!resp.ok) throw new Error(await extractErrorText(resp));
    return resp.json();
  }

  async listMachines(signal?: AbortSignal): Promise<MachineInfo[]> {
    const resp = await this.fetchWithAuth(`${this.baseURL}/api/machines`, {
      signal,
    });
    if (!resp.ok) throw new Error(await extractErrorText(resp));
    const data = (await resp.json()) as { machines?: MachineInfo[] };
    return data.machines ?? [];
  }

  async revokeMachine(machineId: string): Promise<{ revoked: string }> {
    const resp = await this.fetchWithAuth(
      `${this.baseURL}/api/machines/${encodeURIComponent(machineId)}`,
      {
        method: "DELETE",
      }
    );
    if (!resp.ok) throw new Error(await extractErrorText(resp));
    return resp.json();
  }

  async createPairingToken(): Promise<{
    token: string;
    expires_at: number;
    owner_fingerprint: string;
    enroll_command: string;
  }> {
    const resp = await this.fetchWithAuth(`${this.baseURL}/api/machines/pairing-token`, {
      method: "POST",
    });
    if (!resp.ok) throw new Error(await extractErrorText(resp));
    return resp.json();
  }

  async getSystemVersion(signal?: AbortSignal): Promise<SystemVersionResponse> {
    const resp = await this.fetchWithAuth(`${this.baseURL}/api/system/version`, {
      signal,
    });
    if (!resp.ok) throw new Error(await extractErrorText(resp));
    return resp.json();
  }

  async getSystemUpdates(
    channel: "release" | "dev",
    refresh = false,
    signal?: AbortSignal
  ): Promise<SystemUpdatesResponse> {
    const params = new URLSearchParams({
      channel,
      refresh: refresh ? "1" : "0",
    });
    const resp = await this.fetchWithAuth(
      `${this.baseURL}/api/system/updates?${params.toString()}`,
      { signal }
    );
    if (!resp.ok) throw new Error(await extractErrorText(resp));
    return resp.json();
  }

  async startFleetUpdate(req: FleetUpdateRequest): Promise<FleetUpdateSnapshot> {
    const resp = await this.fetchWithAuth(`${this.baseURL}/api/system/fleet-update`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(req),
    });
    if (!resp.ok) throw new Error(await extractErrorText(resp));
    return resp.json();
  }

  async getFleetUpdateStatus(signal?: AbortSignal): Promise<FleetUpdateSnapshot | null> {
    const resp = await this.fetchWithAuth(`${this.baseURL}/api/system/fleet-update/status`, {
      signal,
    });
    if (!resp.ok) throw new Error(await extractErrorText(resp));
    return (await resp.json()) as FleetUpdateSnapshot | null;
  }

  async getHubNetworkConfig(signal?: AbortSignal): Promise<NetworkAccelConfigView> {
    const resp = await this.fetchWithAuth(`${this.baseURL}/api/system/network-config`, {
      signal,
    });
    if (!resp.ok) throw new Error(await extractErrorText(resp));
    return resp.json();
  }

  async setHubNetworkConfig(
    envelope: SignedWriteEnvelope<SetHubNetworkConfigPayload>
  ): Promise<NetworkAccelConfigView> {
    const resp = await this.fetchWithAuth(`${this.baseURL}/api/system/network-config`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(envelope),
    });
    if (!resp.ok) throw new Error(await extractErrorText(resp));
    return resp.json();
  }

  async getMachineNetworkConfig(machineId: string): Promise<WireFrame<NetworkAccelConfigView>> {
    return this.rpc<NetworkAccelConfigView>(machineId, ActionGetMachineNetworkConfig, {});
  }

  async setMachineNetworkConfig(
    machineId: string,
    envelope: SignedWriteEnvelope<SetMachineNetworkConfigPayload>
  ): Promise<WireFrame<NetworkAccelConfigView>> {
    return this.signedWriteRPC<NetworkAccelConfigView, SetMachineNetworkConfigPayload>(
      machineId,
      ActionSetMachineNetworkConfig,
      envelope
    );
  }

  private signedWriteRPC<T, P>(
    machineId: string,
    action: string,
    envelope: SignedWriteEnvelope<P>
  ): Promise<WireFrame<T>> {
    return this.rpc<T>(machineId, action, envelope);
  }

  async listCLIAccounts(
    machineId: string,
    req: ListCLIAccountsRequest = {}
  ): Promise<WireFrame<ListCLIAccountsResponse>> {
    return this.rpc<ListCLIAccountsResponse>(machineId, ActionListCLIAccounts, req);
  }

  async getCLILoginStatus(
    machineId: string,
    req: GetCLILoginStatusRequest
  ): Promise<WireFrame<GetCLILoginStatusResponse>> {
    return this.rpc<GetCLILoginStatusResponse>(machineId, ActionGetCLILoginStatus, req);
  }

  async startCLILogin(
    machineId: string,
    envelope: SignedWriteEnvelope<StartCLILoginRequest>
  ): Promise<WireFrame<StartCLILoginResponse>> {
    return this.signedWriteRPC<StartCLILoginResponse, StartCLILoginRequest>(
      machineId,
      ActionStartCLILogin,
      envelope
    );
  }

  async submitCLILoginCode(
    machineId: string,
    envelope: SignedWriteEnvelope<SubmitCLILoginCodeRequest>
  ): Promise<WireFrame<SubmitCLILoginCodeResponse>> {
    return this.signedWriteRPC<SubmitCLILoginCodeResponse, SubmitCLILoginCodeRequest>(
      machineId,
      ActionSubmitCLILoginCode,
      envelope
    );
  }

  async cancelCLILogin(
    machineId: string,
    envelope: SignedWriteEnvelope<CancelCLILoginRequest>
  ): Promise<WireFrame<CancelCLILoginResponse>> {
    return this.signedWriteRPC<CancelCLILoginResponse, CancelCLILoginRequest>(
      machineId,
      ActionCancelCLILogin,
      envelope
    );
  }

  async switchCLIAccount(
    machineId: string,
    envelope: SignedWriteEnvelope<SwitchCLIAccountRequest>
  ): Promise<WireFrame<SwitchCLIAccountResponse>> {
    return this.signedWriteRPC<SwitchCLIAccountResponse, SwitchCLIAccountRequest>(
      machineId,
      ActionSwitchCLIAccount,
      envelope
    );
  }

  async refreshCLIAccount(
    machineId: string,
    envelope: SignedWriteEnvelope<RefreshCLIAccountRequest>
  ): Promise<WireFrame<RefreshCLIAccountResponse>> {
    return this.signedWriteRPC<RefreshCLIAccountResponse, RefreshCLIAccountRequest>(
      machineId,
      ActionRefreshCLIAccount,
      envelope
    );
  }

  async updateCLIAccount(
    machineId: string,
    envelope: SignedWriteEnvelope<UpdateCLIAccountRequest>
  ): Promise<WireFrame<UpdateCLIAccountResponse>> {
    return this.signedWriteRPC<UpdateCLIAccountResponse, UpdateCLIAccountRequest>(
      machineId,
      ActionUpdateCLIAccount,
      envelope
    );
  }

  async deleteCLIAccount(
    machineId: string,
    envelope: SignedWriteEnvelope<DeleteCLIAccountRequest>
  ): Promise<WireFrame<DeleteCLIAccountResponse>> {
    return this.signedWriteRPC<DeleteCLIAccountResponse, DeleteCLIAccountRequest>(
      machineId,
      ActionDeleteCLIAccount,
      envelope
    );
  }

  async listCoworkers(
    machineId: string,
    req: ListCoworkersRequest = {}
  ): Promise<WireFrame<ListCoworkersResponse>> {
    return this.rpc<ListCoworkersResponse>(machineId, ActionListCoworkers, req);
  }

  async getCoworker(
    machineId: string,
    req: GetCoworkerRequest
  ): Promise<WireFrame<GetCoworkerResponse>> {
    return this.rpc<GetCoworkerResponse>(machineId, ActionGetCoworker, req);
  }

  async listWorkrooms(
    machineId: string,
    req: ListWorkroomsRequest = {}
  ): Promise<WireFrame<ListWorkroomsResponse>> {
    return this.rpc<ListWorkroomsResponse>(machineId, ActionListWorkrooms, req);
  }

  async getWorkroom(
    machineId: string,
    req: GetWorkroomRequest
  ): Promise<WireFrame<GetWorkroomResponse>> {
    return this.rpc<GetWorkroomResponse>(machineId, ActionGetWorkroom, req);
  }

  async dismissError(
    machineId: string,
    agent: string,
    sessionId: string
  ): Promise<WireFrame<DismissErrorResponse>> {
    const payload: DismissErrorPayload = {
      agent,
      session_id: sessionId,
    };
    return this.rpc<DismissErrorResponse>(machineId, ActionDismissError, payload);
  }

  async checkHealthz(signal?: AbortSignal): Promise<boolean> {
    try {
      const resp = await fetch(`${this.baseURL}/healthz`, {
        method: "GET",
        cache: "no-store",
        signal,
      });
      return resp.ok;
    } catch {
      return false;
    }
  }

  async rpc<T = unknown>(
    machineId: string,
    action: string,
    payload: unknown
  ): Promise<WireFrame<T>> {
    const resp = await this.fetchWithAuth(
      `${this.baseURL}/api/machines/${encodeURIComponent(machineId)}/rpc`,
      {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ action, payload }),
      }
    );

    const text = await resp.text();
    let parsed: unknown = null;
    try {
      parsed = text ? JSON.parse(text) : null;
    } catch {
      parsed = null;
    }

    if (
      parsed !== null &&
      typeof parsed === "object" &&
      "type" in parsed &&
      (parsed as { type?: unknown }).type === "rpc_response"
    ) {
      return parsed as WireFrame<T>;
    }

    if (!resp.ok) {
      let message = text.trim() || `HTTP ${resp.status} ${resp.statusText}`.trim();
      let code: ErrorCode = mapStatusToErrorCode(resp.status);
      if (parsed !== null && typeof parsed === "object") {
        const obj = parsed as { code?: unknown; error?: unknown };
        if (typeof obj.error === "string" && obj.error.trim()) {
          message = obj.error;
        }
        if (isErrorCode(obj.code)) {
          code = obj.code;
        }
      }
      return {
        type: "rpc_response",
        machine_id: machineId,
        action,
        error: {
          code,
          message,
        },
      };
    }

    return {
      type: "rpc_response",
      machine_id: machineId,
      action,
      error: {
        code: "ERR_INTERNAL",
        message: "Invalid JSON response from hub",
      },
    };
  }

  async streamSessions(
    onMachineChunk: (
      machineId: string,
      mode: string,
      sessions: SessionSummary[],
      caps?: { tmux_available?: boolean; tasks_needs_you?: number }
    ) => void,
    signal?: AbortSignal
  ): Promise<void> {
    const resp = await this.fetchWithAuth(`${this.baseURL}/api/machines/sessions/stream`, {
      signal,
    });
    if (!resp.ok || !resp.body) return;

    const reader = resp.body.getReader();
    const dec = new TextDecoder();
    let buf = "";

    const handleLine = (rawLine: string) => {
      const line = rawLine.trim();
      if (!line) return;
      try {
        const chunk = JSON.parse(line) as {
          machine_id?: string;
          data?: {
            mode?: string;
            sessions?: SessionSummary[];
            tmux_available?: boolean;
            tasks_needs_you?: unknown;
          };
        };
        if (chunk.machine_id && Array.isArray(chunk.data?.sessions)) {
          const caps: { tmux_available?: boolean; tasks_needs_you?: number } = {
            tmux_available: chunk.data.tmux_available,
          };
          if (
            typeof chunk.data.tasks_needs_you === "number" &&
            Number.isFinite(chunk.data.tasks_needs_you)
          ) {
            caps.tasks_needs_you = chunk.data.tasks_needs_you;
          }
          onMachineChunk(
            chunk.machine_id,
            chunk.data.mode ?? "control",
            chunk.data.sessions,
            caps
          );
        }
      } catch {
        // ignore malformed NDJSON line
      }
    };

    try {
      while (true) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        let idx: number;
        while ((idx = buf.indexOf("\n")) >= 0) {
          handleLine(buf.slice(0, idx));
          buf = buf.slice(idx + 1);
        }
      }
      buf += dec.decode();
      if (buf.trim()) {
        handleLine(buf);
      }
    } finally {
      reader.releaseLock();
    }
  }

  connectWS(onEvent: (frame: WireFrame) => void, onReconnect?: () => void): () => void {
    let closed = false;
    let ws: WebSocket | null = null;
    let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
    let retryMs = 1000;
    let hasConnectedOnce = false;

    const clearReconnectTimer = () => {
      if (reconnectTimer !== null) {
        clearTimeout(reconnectTimer);
        reconnectTimer = null;
      }
    };

    const open = () => {
      if (closed) return;
      clearReconnectTimer();

      const url = this.baseURL
        ? this.baseURL.replace(/^http/i, "ws") + "/ws/client"
        : `${location.protocol === "https:" ? "wss:" : "ws:"}//${location.host}/ws/client`;

      const socket = new WebSocket(url);
      ws = socket;

      socket.onopen = () => {
        if (closed) {
          socket.close();
          return;
        }
        retryMs = 1000;
        if (hasConnectedOnce) {
          onReconnect?.();
        }
        hasConnectedOnce = true;
      };

      socket.onmessage = (ev) => {
        if (closed) return;
        try {
          const parsed = JSON.parse(String(ev.data)) as WireFrame;
          onEvent(parsed);
          for (const listener of this.eventListeners) {
            try {
              listener(parsed);
            } catch {
              // isolate subscriber errors
            }
          }
        } catch {
          // ignore malformed frame
        }
      };

      socket.onclose = () => {
        if (ws === socket) {
          ws = null;
        }
        if (closed) return;
        void (async () => {
          const status = await this.refreshAuth();
          if (closed) return;
          if (status === "unauthorized") {
            closed = true;
            this.onUnauthorized?.();
            return;
          }
          clearReconnectTimer();
          reconnectTimer = setTimeout(open, retryMs);
          retryMs = Math.min(retryMs * 2, 15000);
        })();
      };
    };

    open();

    return () => {
      closed = true;
      clearReconnectTimer();
      if (ws) {
        ws.onopen = null;
        ws.onmessage = null;
        ws.onclose = null;
        ws.onerror = null;
        ws.close();
        ws = null;
      }
    };
  }

  async loadCachedSnapshot(): Promise<CachedSnapshot | null> {
    if (typeof indexedDB === "undefined") return null;
    const current = await loadSnapshotFromDB(CACHE_IDB_NAME);
    if (current) {
      return current;
    }
    if (!(await hasCacheDB(LEGACY_CACHE_IDB_NAME))) {
      return null;
    }
    const legacy = await loadSnapshotFromDB(LEGACY_CACHE_IDB_NAME);
    if (!legacy) {
      return null;
    }
    try {
      await saveSnapshotToDB(legacy, CACHE_IDB_NAME);
      try {
        await clearSnapshotFromDB(LEGACY_CACHE_IDB_NAME);
      } catch {
        // Ignore legacy cleanup error once migrated to hydra_cache_v1.
      }
    } catch {
      // Keep legacy cache intact if migration write fails; still return cached snapshot.
    }
    return legacy;
  }

  async saveCachedSnapshot(snapshot: CachedSnapshot): Promise<void> {
    if (typeof indexedDB === "undefined") return;
    await saveSnapshotToDB(snapshot, CACHE_IDB_NAME);
    if (await hasCacheDB(LEGACY_CACHE_IDB_NAME)) {
      try {
        await clearSnapshotFromDB(LEGACY_CACHE_IDB_NAME);
      } catch {
        // Ignore legacy cache cleanup error after saving to hydra_cache_v1.
      }
    }
  }

  async clearCachedSnapshot(): Promise<void> {
    if (typeof indexedDB === "undefined") return;
    await clearSnapshotFromDB(CACHE_IDB_NAME);
    if (await hasCacheDB(LEGACY_CACHE_IDB_NAME)) {
      await clearSnapshotFromDB(LEGACY_CACHE_IDB_NAME);
    }
  }
}
