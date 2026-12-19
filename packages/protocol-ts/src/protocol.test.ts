import { afterEach, describe, expect, it, vi } from "vitest";
import { canonicalWriteBytes } from "./canonical.js";
import { HydraClient } from "./client.js";
import { parseProjectFileLink } from "./markdownLinks.js";
import { VaultKeyManager } from "./signer.js";
import {
  ActionAbortWorkroomMember,
  ActionAIDraftCoworker,
  ActionApproveTaskGroup,
  ActionArchiveTaskGroup,
  ActionAcknowledgeWorkroom,
  ActionArchiveWorkroom,
  ActionUnarchiveWorkroom,
  ActionCancelCLILogin,
  ActionCancelQueuedPrompt,
  ActionCancelTaskGroup,
  ActionCreateCoworker,
  ActionCreateTaskGroup,
  ActionCreateWorkroom,
  ActionDeleteCLIAccount,
  ActionDeleteCoworker,
  ActionDismissError,
  ActionGetBotSchema,
  ActionGetCLILoginStatus,
  ActionGetCoworker,
  ActionGetMachineNetworkConfig,
  ActionGetTaskGroupDetail,
  ActionGetWorkroom,
  ActionHubSelfUpdate,
  ActionInsertQueuedPrompt,
  ActionInviteWorkroomMember,
  ActionListCLIAccounts,
  ActionListCoworkers,
  ActionListTaskGroups,
  ActionListWorkrooms,
  ActionPauseWorkroom,
  ActionPostWorkroomMessage,
  ActionRefreshCLIAccount,
  ActionRefreshWorkroomMember,
  ActionRemoveWorkroomMember,
  ActionResumeWorkroom,
  ActionSelfUpdate,
  ActionSetHubNetworkConfig,
  ActionSetMachineNetworkConfig,
  ActionSetWorkroomLead,
  ActionStartCLILogin,
  ActionSubmitCLILoginCode,
  ActionSwitchCLIAccount,
  ActionTrustCoworker,
  ActionUpdateCLIAccount,
  ActionUpdateCoworker,
  ActionUpdateTaskGroup,
  ActionUpdateWorkroom,
  AskKindRuntimeInteraction,
  ErrUpdateInProgress,
  EventCLIAccountUpdated,
  EventCLILoginUpdated,
  EventCoworkerRosterUpdated,
  EventFleetUpdateProgress,
  EventSessionQueueUpdated,
  EventTaskAskOpened,
  EventTaskGroupUpdated,
  EventWorkroomMemberStatus,
  EventWorkroomMessage,
  EventWorkroomUpdated,
  type AIDraftCoworkerRequest,
  type ApproveTaskGroupRequest,
  type BotCLIPermission,
  type BotPermissionsSummary,
  type BotSchemaResponse,
  type BotSummary,
  type CLIAccountSummary,
  type CLIAccountUpdatedEvent,
  type CLILoginFlowView,
  type CLILoginUpdatedEvent,
  type CancelCLILoginRequest,
  type CoworkerDetail,
  type CoworkerRosterUpdatedEvent,
  type CoworkerSummary,
  type CreateCoworkerRequest,
  type CreateTaskGroupRequest,
  type CreateTaskRequest,
  type CreateWorkroomRequest,
  type DeleteCLIAccountRequest,
  type DirListResponse,
  type FleetUpdateRequest,
  type FleetUpdateSnapshot,
  type GetCoworkerResponse,
  type GetWorkroomResponse,
  type InitBotPackRequest,
  type InteractionOption,
  type InteractionOptionScope,
  type InteractionRequestedEvent,
  type InteractionResolvedEvent,
  type ListCLIAccountsResponse,
  type ListCoworkersResponse,
  type ListTasksRequest,
  type ListWorkroomsResponse,
  type LiveSegment,
  type NetworkAccelConfigView,
  type PostWorkroomMessageRequest,
  type QueuedPromptActionRequest,
  type QueuedPromptActionResponse,
  type QueuedPromptState,
  type QueuedPromptView,
  type RefreshCLIAccountRequest,
  type RefreshWorkroomMemberRequest,
  type ResolveTaskAskRequest,
  type SelfUpdateRequest,
  type SendPromptResponse,
  type SessionLiveState,
  type SessionLiveUpdateEvent,
  type SessionQueueUpdatedEvent,
  type SessionSummary,
  type SetHubNetworkConfigPayload,
  type SetMachineNetworkConfigPayload,
  type StartCLILoginRequest,
  type SubmitCLILoginCodeRequest,
  type SwitchCLIAccountRequest,
  type SystemUpdatesResponse,
  type SystemVersionResponse,
  type TaskAskItem,
  type TaskAskOpenedEvent,
  type TaskGroupDetailResponse,
  type TaskGroupSummary,
  type TaskPermissionGrant,
  type TrustCoworkerRequest,
  type TurnOutcome,
  type UpdateCLIAccountRequest,
  type WorkroomMember,
  type WorkroomMemberStatusEvent,
  type WorkroomMessage,
  type WorkroomMessageEvent,
  type WorkroomSummary,
  type WorkroomUpdatedEvent,
} from "./index.js";

// Cross-check vectors generated directly from Go internal/crypto/ed25519.go
// DeriveOwnerKeyFromPassphrase("my-strong-vault-pass", []byte("0123456789abcdef"))
const GO_VECTOR_PASSPHRASE = "my-strong-vault-pass";
const GO_VECTOR_SALT_B64 = btoa("0123456789abcdef");
const GO_VECTOR_PUBKEY_B64 = "m+x3JYxPkCxzjbEz9/W4fOzSN+Py1Us8LxkvwFiaNfM=";
const GO_VECTOR_SIG_B64 =
  "aApdpvWTXL1kA8xK/gSxVAde64T+GqtecG7NdnrG0DfFwwWZD9Zk+T0Ox541HcRji5u8w72/iyap6yiLUoioAg==";

function base64ToUint8Array(b64: string): Uint8Array<ArrayBuffer> {
  const bin = atob(b64);
  const out = new Uint8Array(new ArrayBuffer(bin.length));
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

describe("canonicalWriteBytes", () => {
  it("sorts nested keys identically to Go CanonicalWriteBytes", () => {
    const out = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-1",
        machine_id: "m-01",
        action: "send_prompt",
        issued_at: 1796220000,
        nonce: "abcd1234",
        payload: { text: "hello", agent: "codex", nested: { b: 2, a: 1 } },
      })
    );
    expect(out).toBe(
      `{"action":"send_prompt","issued_at":1796220000,"machine_id":"m-01","nonce":"abcd1234","payload":{"agent":"codex","nested":{"a":1,"b":2},"text":"hello"},"req_id":"req-1"}`
    );
  });

  it("matches Go byte-for-byte for send_prompt payloads with multimodal attachments", () => {
    const out = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-att",
        machine_id: "m-01",
        action: "send_prompt",
        issued_at: 1796220010,
        nonce: "nonce-att",
        payload: {
          agent: "agy",
          session_id: "s-1",
          project_path: "/tmp/proj",
          text: "check this",
          attachments: [
            {
              type: "image",
              mime_type: "image/png",
              data_base64: "iVBORw0KGgo=",
              name: "shot.png",
            },
            {
              type: "project_file",
              path: "src/app.ts",
              start_line: 10,
              end_line: 25,
            },
          ],
        },
      })
    );
    expect(out).toBe(
      `{"action":"send_prompt","issued_at":1796220010,"machine_id":"m-01","nonce":"nonce-att","payload":{"agent":"agy","attachments":[{"data_base64":"iVBORw0KGgo=","mime_type":"image/png","name":"shot.png","type":"image"},{"end_line":25,"path":"src/app.ts","start_line":10,"type":"project_file"}],"project_path":"/tmp/proj","session_id":"s-1","text":"check this"},"req_id":"req-att"}`
    );
  });

  it("canonicalizes rewind_session and fork_session write payloads deterministically", () => {
    const rewindOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-rw",
        machine_id: "m-01",
        action: "rewind_session",
        issued_at: 1796220020,
        nonce: "nonce-rw",
        payload: {
          restore_workspace: true,
          rewind_conversation: true,
          target_seq: 5,
          session_id: "s-1",
          agent: "codex",
        },
      })
    );
    expect(rewindOut).toBe(
      `{"action":"rewind_session","issued_at":1796220020,"machine_id":"m-01","nonce":"nonce-rw","payload":{"agent":"codex","restore_workspace":true,"rewind_conversation":true,"session_id":"s-1","target_seq":5},"req_id":"req-rw"}`
    );

    const forkOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-fk",
        machine_id: "m-01",
        action: "fork_session",
        issued_at: 1796220021,
        nonce: "nonce-fk",
        payload: {
          at_seq: 4,
          session_id: "s-1",
          agent: "agy",
        },
      })
    );
    expect(forkOut).toBe(
      `{"action":"fork_session","issued_at":1796220021,"machine_id":"m-01","nonce":"nonce-fk","payload":{"agent":"agy","at_seq":4,"session_id":"s-1"},"req_id":"req-fk"}`
    );
  });

  it("matches Go byte-for-byte for HTML chars, control chars, line separators, and UTF-16 key order", () => {
    const htmlOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-html",
        machine_id: "m-01",
        action: "send_prompt",
        issued_at: 1796220000,
        nonce: "nonce-1",
        payload: {
          z_key: [
            true,
            false,
            null,
            0,
            -42,
            3.14,
            9007199254740991,
            { b: "x & y", a: "<tag>a && b -> c</tag>" },
          ],
          "a<b>&c": 'if (a < b && c > d) { return "ok"; }',
          empty_arr: [],
          empty_obj: {},
        },
      })
    );
    expect(htmlOut).toBe(
      `{"action":"send_prompt","issued_at":1796220000,"machine_id":"m-01","nonce":"nonce-1","payload":{"a<b>&c":"if (a < b && c > d) { return \\"ok\\"; }","empty_arr":[],"empty_obj":{},"z_key":[true,false,null,0,-42,3.14,9007199254740991,{"a":"<tag>a && b -> c</tag>","b":"x & y"}]},"req_id":"req-html"}`
    );

    const escOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-esc",
        machine_id: "m-01",
        action: "send_prompt",
        issued_at: 1796220004,
        nonce: "nonce-esc",
        payload: {
          ["k\u2028\u2029"]:
            '\b\f\n\r\t"\\\u0000\u0001\u000b\u000e\u001f\x7f<>&\u2028\u2029\u{1F600}中文',
        },
      })
    );
    expect(escOut).toBe(
      '{"action":"send_prompt","issued_at":1796220004,"machine_id":"m-01","nonce":"nonce-esc","payload":{"k\u2028\u2029":"\\b\\f\\n\\r\\t\\"\\\\\\u0000\\u0001\\u000b\\u000e\\u001f\x7f<>&\u2028\u2029\u{1F600}中文"},"req_id":"req-esc"}'
    );

    // UTF-16 code unit order: U+1F600 (0xD83D 0xDE00) sorts before U+E000 (0xE000)
    const u16Out = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-u16",
        machine_id: "m-01",
        action: "send_prompt",
        issued_at: 1796220003,
        nonce: "nonce-u16",
        payload: {
          "\uE000": 1,
          "\u{1F600}": 2,
        },
      })
    );
    expect(u16Out).toBe(
      '{"action":"send_prompt","issued_at":1796220003,"machine_id":"m-01","nonce":"nonce-u16","payload":{"\u{1F600}":2,"\uE000":1},"req_id":"req-u16"}'
    );
  });

  it("matches Go ES6 canonical number formatting and handles undefined omission", () => {
    const numOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-num",
        machine_id: "m-01",
        action: "send_prompt",
        issued_at: 1796220005,
        nonce: "nonce-num",
        payload: [
          -0,
          0.0,
          1.0,
          1e2,
          4.5,
          2e-3,
          1e-6,
          1e-7,
          1.23e-6,
          1.23e-7,
          9.999999e-7,
          1e20,
          1e21,
          1.23e20,
          1.23e21,
          -1e-6,
          -1e-7,
          -1e20,
          -1e21,
          333333333.33333329,
          1e-27,
          5e-324,
          1.7976931348623157e308,
        ],
      })
    );
    expect(numOut).toBe(
      `{"action":"send_prompt","issued_at":1796220005,"machine_id":"m-01","nonce":"nonce-num","payload":[0,0,1,100,4.5,0.002,0.000001,1e-7,0.00000123,1.23e-7,9.999999e-7,100000000000000000000,1e+21,123000000000000000000,1.23e+21,-0.000001,-1e-7,-100000000000000000000,-1e+21,333333333.3333333,1e-27,5e-324,1.7976931348623157e+308],"req_id":"req-num"}`
    );

    const undefOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-undef",
        machine_id: "m-01",
        action: "send_prompt",
        issued_at: 1796220006,
        nonce: "nonce-undef",
        payload: {
          keep: 1,
          drop: undefined,
          arr: [1, undefined, 2],
        },
      })
    );
    expect(undefOut).toBe(
      `{"action":"send_prompt","issued_at":1796220006,"machine_id":"m-01","nonce":"nonce-undef","payload":{"arr":[1,null,2],"keep":1},"req_id":"req-undef"}`
    );

    const nullPayloadOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-null",
        machine_id: "m-01",
        action: "abort_session",
        issued_at: 1796220007,
        nonce: "nonce-null",
        payload: undefined,
      })
    );
    expect(nullPayloadOut).toBe(
      `{"action":"abort_session","issued_at":1796220007,"machine_id":"m-01","nonce":"nonce-null","payload":null,"req_id":"req-null"}`
    );
  });

  it("rejects non-finite numbers and missing required envelope fields", () => {
    for (const bad of [Number.NaN, Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY]) {
      expect(() =>
        canonicalWriteBytes({
          req_id: "req-bad",
          machine_id: "m-01",
          action: "send_prompt",
          issued_at: 1796220000,
          nonce: "nonce-bad",
          payload: { x: bad },
        })
      ).toThrow(/Non-finite/);
    }

    expect(() =>
      canonicalWriteBytes({
        req_id: "",
        machine_id: "m-01",
        action: "send_prompt",
        issued_at: 1796220000,
        nonce: "nonce-1",
        payload: {},
      })
    ).toThrow(/Missing required fields/);
  });
});

function makeNamedFakeIDB(
  dbs: Map<string, Map<string, Map<string, unknown>>>,
  opts?: { supportDatabases?: boolean; openedNames?: string[] }
): IDBFactory {
  const factory: Record<string, unknown> = {
    open: (name: string) => {
      opts?.openedNames?.push(name);
      const req: Record<string, unknown> = {};
      let stores = dbs.get(name);
      if (!stores) {
        stores = new Map();
        dbs.set(name, stores);
      }
      const dbStores = stores;
      const db = {
        objectStoreNames: {
          contains: (s: string) => dbStores.has(s),
        },
        createObjectStore: (s: string) => {
          if (!dbStores.has(s)) dbStores.set(s, new Map());
        },
        transaction: (s: string) => {
          if (!dbStores.has(s)) dbStores.set(s, new Map());
          const map = dbStores.get(s)!;
          const tx: Record<string, unknown> = {};
          const objectStore = () => ({
            put: (val: unknown, key: string) => {
              map.set(key, val);
              queueMicrotask(() => (tx.oncomplete as (() => void) | undefined)?.());
            },
            get: (key: string) => {
              const getReq: Record<string, unknown> = { result: map.get(key) };
              queueMicrotask(() => (getReq.onsuccess as (() => void) | undefined)?.());
              return getReq;
            },
            delete: (key: string) => {
              map.delete(key);
              queueMicrotask(() => (tx.oncomplete as (() => void) | undefined)?.());
            },
          });
          tx.objectStore = objectStore;
          return tx;
        },
        close: () => {},
      };
      req.result = db;
      queueMicrotask(() => {
        (req.onupgradeneeded as (() => void) | undefined)?.();
        (req.onsuccess as (() => void) | undefined)?.();
      });
      return req;
    },
  };
  if (opts?.supportDatabases !== false) {
    factory.databases = async () =>
      Array.from(dbs.keys()).map((name) => ({ name, version: 1 }));
  }
  return factory as unknown as IDBFactory;
}

describe("VaultKeyManager", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("derives non-extractable Ed25519 key matching Go vector, verifies against Go pubkey, and signs envelopes", async () => {
    const importSpy = vi.spyOn(crypto.subtle, "importKey");
    const vm = new VaultKeyManager();

    await vm.unlockWithPassphrase(
      GO_VECTOR_PASSPHRASE,
      GO_VECTOR_SALT_B64,
      false,
      GO_VECTOR_PUBKEY_B64
    );
    expect(vm.isUnlocked()).toBe(true);

    // Ensure the PKCS8 private key was imported strictly as non-extractable (extractable: false)
    const pkcs8Call = importSpy.mock.calls.find(([format]) => format === "pkcs8");
    expect(pkcs8Call).toBeDefined();
    expect(pkcs8Call?.[3]).toBe(false);
    expect(pkcs8Call?.[4]).toEqual(["sign"]);

    // Verify that the resulting imported CryptoKey rejects exportKey
    const importedPrivateKey = await importSpy.mock.results[
      importSpy.mock.calls.indexOf(pkcs8Call!)
    ].value;
    expect(importedPrivateKey.extractable).toBe(false);
    await expect(crypto.subtle.exportKey("pkcs8", importedPrivateKey)).rejects.toThrow();

    // Verify exact byte-for-byte deterministic signature parity with Go SignBytes!
    const fixedCanonical = canonicalWriteBytes({
      req_id: "req-1",
      machine_id: "m-01",
      action: "send_prompt",
      issued_at: 1796220000,
      nonce: "abcd1234",
      payload: { text: "hello", agent: "codex", nested: { b: 2, a: 1 } },
    });
    const fixedSigBuf = await crypto.subtle.sign(
      { name: "Ed25519" },
      importedPrivateKey,
      new Uint8Array(fixedCanonical)
    );
    const fixedSigB64 = btoa(String.fromCharCode(...new Uint8Array(fixedSigBuf)));
    expect(fixedSigB64).toBe(GO_VECTOR_SIG_B64);

    // Sign a full envelope and verify using Web Crypto Ed25519 public key from Go vector
    const env = await vm.signWriteEnvelope("m-01", "send_prompt", { text: "hi <world> & all" });
    expect(env.owner_sig.length).toBeGreaterThan(20);

    const goPubKey = await crypto.subtle.importKey(
      "raw",
      base64ToUint8Array(GO_VECTOR_PUBKEY_B64),
      { name: "Ed25519" },
      false,
      ["verify"]
    );
    const { owner_sig, ...unsigned } = env;
    const msgBytes = new Uint8Array(canonicalWriteBytes(unsigned));
    const verified = await crypto.subtle.verify(
      { name: "Ed25519" },
      goPubKey,
      base64ToUint8Array(owner_sig),
      msgBytes
    );
    expect(verified).toBe(true);

    await vm.lock();
    expect(vm.isUnlocked()).toBe(false);
    await expect(vm.signWriteEnvelope("m-01", "send_prompt", { text: "x" })).rejects.toThrow(
      "Vault signing key is locked"
    );
  });

  it("rejects wrong vault passphrase before unlocking when expectedOwnerPubKeyB64 is provided", async () => {
    const vm = new VaultKeyManager();
    await expect(
      vm.unlockWithPassphrase(
        "wrong-vault-passphrase",
        GO_VECTOR_SALT_B64,
        false,
        GO_VECTOR_PUBKEY_B64
      )
    ).rejects.toThrow("Invalid vault passphrase");
    expect(vm.isUnlocked()).toBe(false);
  });

  it("persists non-extractable CryptoKey to IndexedDB only in trusted mode, clears on RAM-only unlock, and clears on lock(true)", async () => {
    const dbs = new Map<string, Map<string, Map<string, unknown>>>();
    vi.stubGlobal("indexedDB", makeNamedFakeIDB(dbs, { supportDatabases: false }));
    try {
      // Temporary mode must NOT persist to IndexedDB
      const tempVm = new VaultKeyManager();
      await tempVm.unlockWithPassphrase(
        GO_VECTOR_PASSPHRASE,
        GO_VECTOR_SALT_B64,
        false,
        GO_VECTOR_PUBKEY_B64
      );
      expect(dbs.get("hydra_vault_v1")?.get("keys")?.size ?? 0).toBe(0);

      // Trusted mode persists non-extractable CryptoKey to IndexedDB
      const trustedVm = new VaultKeyManager();
      await trustedVm.unlockWithPassphrase(
        GO_VECTOR_PASSPHRASE,
        GO_VECTOR_SALT_B64,
        true,
        GO_VECTOR_PUBKEY_B64
      );
      const saved = dbs
        .get("hydra_vault_v1")
        ?.get("keys")
        ?.get("owner_signing_key") as CryptoKey | undefined;
      expect(saved).toBeDefined();
      expect(saved?.extractable).toBe(false);

      // RAM-only unlock (persistIndexedDB=false) clears previously persisted key from IndexedDB
      const ramVm = new VaultKeyManager();
      await ramVm.unlockWithPassphrase(
        GO_VECTOR_PASSPHRASE,
        GO_VECTOR_SALT_B64,
        false,
        GO_VECTOR_PUBKEY_B64
      );
      expect(ramVm.isUnlocked()).toBe(true);
      expect(dbs.get("hydra_vault_v1")?.get("keys")?.has("owner_signing_key")).toBe(false);
      const reloadAfterRamVm = new VaultKeyManager();
      await expect(reloadAfterRamVm.tryLoadPersisted(GO_VECTOR_PUBKEY_B64)).resolves.toBe(false);

      // Re-persist in trusted mode and verify fresh VaultKeyManager loads + lock(true) clears
      await trustedVm.unlockWithPassphrase(
        GO_VECTOR_PASSPHRASE,
        GO_VECTOR_SALT_B64,
        true,
        GO_VECTOR_PUBKEY_B64
      );
      const reloadedVm = new VaultKeyManager();
      await expect(reloadedVm.tryLoadPersisted(GO_VECTOR_PUBKEY_B64)).resolves.toBe(true);
      expect(reloadedVm.isUnlocked()).toBe(true);
      const env = await reloadedVm.signWriteEnvelope("m-01", "abort_session", { session_id: "s1" });
      expect(env.owner_sig.length).toBeGreaterThan(20);

      // lock(true) clears persisted key from IndexedDB
      await reloadedVm.lock(true);
      expect(reloadedVm.isUnlocked()).toBe(false);
      expect(dbs.get("hydra_vault_v1")?.get("keys")?.has("owner_signing_key")).toBe(false);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("migrates non-extractable Ed25519 key from legacy actrls_vault_v1 to hydra_vault_v1 on read", async () => {
    const dbs = new Map<string, Map<string, Map<string, unknown>>>();
    vi.stubGlobal("indexedDB", makeNamedFakeIDB(dbs));
    try {
      // Seed legacy actrls_vault_v1 with a genuine non-extractable key from Go vector
      const seedVm = new VaultKeyManager();
      await seedVm.unlockWithPassphrase(
        GO_VECTOR_PASSPHRASE,
        GO_VECTOR_SALT_B64,
        true,
        GO_VECTOR_PUBKEY_B64
      );
      const migratedSourceKey = dbs.get("hydra_vault_v1")?.get("keys")?.get("owner_signing_key");
      expect(migratedSourceKey).toBeDefined();
      dbs.delete("hydra_vault_v1");
      dbs.set(
        "actrls_vault_v1",
        new Map([["keys", new Map([["owner_signing_key", migratedSourceKey]])]])
      );

      // Fresh VaultKeyManager loads legacy key, migrates to hydra_vault_v1, and clears legacy entry
      const vm = new VaultKeyManager();
      await expect(vm.tryLoadPersisted(GO_VECTOR_PUBKEY_B64)).resolves.toBe(true);
      expect(vm.isUnlocked()).toBe(true);

      const migratedKey = dbs
        .get("hydra_vault_v1")
        ?.get("keys")
        ?.get("owner_signing_key") as CryptoKey | undefined;
      expect(migratedKey).toBeDefined();
      expect(migratedKey?.extractable).toBe(false);
      expect(dbs.get("actrls_vault_v1")?.get("keys")?.has("owner_signing_key")).toBe(false);

      // Verify migrated key signs validly against Go pubkey
      const env = await vm.signWriteEnvelope("m-01", "abort_session", { session_id: "s-mig" });
      const goPubKey = await crypto.subtle.importKey(
        "raw",
        base64ToUint8Array(GO_VECTOR_PUBKEY_B64),
        { name: "Ed25519" },
        false,
        ["verify"]
      );
      const { owner_sig, ...unsigned } = env;
      const verified = await crypto.subtle.verify(
        { name: "Ed25519" },
        goPubKey,
        base64ToUint8Array(owner_sig),
        new Uint8Array(canonicalWriteBytes(unsigned))
      );
      expect(verified).toBe(true);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("clears legacy actrls_vault_v1 on RAM-only unlock and lock(true), rejects extractable legacy keys, and skips legacy open on fresh browsers", async () => {
    const dbs = new Map<string, Map<string, Map<string, unknown>>>();
    const openedNames: string[] = [];
    vi.stubGlobal("indexedDB", makeNamedFakeIDB(dbs, { openedNames }));
    try {
      // Fresh browser (no actrls_vault_v1 in databases()): tryLoadPersisted must not create legacy DB
      const freshVm = new VaultKeyManager();
      await expect(freshVm.tryLoadPersisted(GO_VECTOR_PUBKEY_B64)).resolves.toBe(false);
      expect(openedNames).toEqual(["hydra_vault_v1"]);
      expect(dbs.has("actrls_vault_v1")).toBe(false);

      // Extractable legacy key is rejected and never migrated
      const extractableKeyPair = (await crypto.subtle.generateKey(
        { name: "Ed25519" },
        true,
        ["sign", "verify"]
      )) as CryptoKeyPair;
      dbs.set(
        "actrls_vault_v1",
        new Map([["keys", new Map([["owner_signing_key", extractableKeyPair.privateKey]])]])
      );
      const rejectVm = new VaultKeyManager();
      await expect(rejectVm.tryLoadPersisted(GO_VECTOR_PUBKEY_B64)).resolves.toBe(false);
      expect(rejectVm.isUnlocked()).toBe(false);
      expect(dbs.get("hydra_vault_v1")?.get("keys")?.has("owner_signing_key")).toBe(false);

      // RAM-only unlock clears legacy actrls_vault_v1 so reload cannot auto-unlock
      const ramVm = new VaultKeyManager();
      await ramVm.unlockWithPassphrase(
        GO_VECTOR_PASSPHRASE,
        GO_VECTOR_SALT_B64,
        false,
        GO_VECTOR_PUBKEY_B64
      );
      expect(dbs.get("actrls_vault_v1")?.get("keys")?.has("owner_signing_key")).toBe(false);
      expect(dbs.get("hydra_vault_v1")?.get("keys")?.has("owner_signing_key")).toBe(false);

      // Trusted unlock clears stale legacy key
      dbs.set(
        "actrls_vault_v1",
        new Map([["keys", new Map([["owner_signing_key", extractableKeyPair.privateKey]])]])
      );
      await ramVm.unlockWithPassphrase(
        GO_VECTOR_PASSPHRASE,
        GO_VECTOR_SALT_B64,
        true,
        GO_VECTOR_PUBKEY_B64
      );
      expect(dbs.get("actrls_vault_v1")?.get("keys")?.has("owner_signing_key")).toBe(false);

      // Re-seed legacy DB and verify lock(true) clears both DBs
      dbs.set(
        "actrls_vault_v1",
        new Map([["keys", new Map([["owner_signing_key", extractableKeyPair.privateKey]])]])
      );
      await ramVm.lock(true);
      expect(dbs.get("hydra_vault_v1")?.get("keys")?.has("owner_signing_key")).toBe(false);
      expect(dbs.get("actrls_vault_v1")?.get("keys")?.has("owner_signing_key")).toBe(false);
    } finally {
      vi.unstubAllGlobals();
    }
  });
});

describe("parseProjectFileLink", () => {
  const proj = "/Users/cory/codes/Hydra";

  it("parses valid file:// and relative project file links", () => {
    expect(
      parseProjectFileLink("file:///Users/cory/codes/Hydra/docs/spec.md#L10-L25", proj)
    ).toEqual({ path: "docs/spec.md", startLine: 10, endLine: 25 });

    expect(
      parseProjectFileLink("file:///Users/cory/codes/Hydra/docs/spec.md:42", proj)
    ).toEqual({ path: "docs/spec.md", startLine: 42, endLine: 42 });

    expect(
      parseProjectFileLink("file:///Users/cory/codes/Hydra/docs/my%20notes.md:10-20", proj)
    ).toEqual({ path: "docs/my notes.md", startLine: 10, endLine: 20 });

    expect(parseProjectFileLink("./src/main.go:42", proj)).toEqual({
      path: "src/main.go",
      startLine: 42,
      endLine: 42,
    });

    expect(parseProjectFileLink("src/main.go:10-20", proj)).toEqual({
      path: "src/main.go",
      startLine: 10,
      endLine: 20,
    });

    expect(parseProjectFileLink("README.md:42", proj)).toEqual({
      path: "README.md",
      startLine: 42,
      endLine: 42,
    });

    expect(parseProjectFileLink("docs/a.md#L5", proj)).toEqual({
      path: "docs/a.md",
      startLine: 5,
      endLine: 5,
    });

    expect(parseProjectFileLink("docs/a.md", proj)).toEqual({
      path: "docs/a.md",
    });
  });

  it("rejects anchors, external URLs, and unsafe/non-file URI schemes", () => {
    const rejected = [
      "",
      "#section",
      "#L10",
      "//example.com/a.md",
      "http://example.com/a.md",
      "https://example.com/a.md",
      "mailto:owner@example.com",
      "tel:+1234567890",
      "javascript:alert(1)",
      "  JaVaScRiPt:alert(1)",
      "data:text/html,<script>alert(1)</script>",
      "vbscript:msgbox(1)",
      "ftp://example.com/file.txt",
      "ftp:example.com/file.txt",
      "custom:foo/bar.md",
      "file:///Users/cory/codes/Hydra/bad%ZZ.md",
    ];
    for (const href of rejected) {
      expect(parseProjectFileLink(href, proj), `expected null for ${href}`).toBeNull();
    }
  });
});

describe("HydraClient", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("returns typed WireFrame error on non-2xx and non-JSON RPC responses", async () => {
    const client = new HydraClient("https://hub.example.com");

    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ error: "unauthorized" }), {
          status: 401,
          headers: { "Content-Type": "application/json" },
        })
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ error: "refresh expired" }), {
          status: 401,
          headers: { "Content-Type": "application/json" },
        })
      );
    const unauth = await client.rpc("m-01", "file_tree", {});
    expect(unauth).toEqual({
      type: "rpc_response",
      machine_id: "m-01",
      action: "file_tree",
      error: { code: "ERR_UNAUTHORIZED", message: "unauthorized" },
    });
    expect(fetchSpy).toHaveBeenCalledTimes(2);

    fetchSpy.mockResolvedValueOnce(
      new Response("<html>502 Bad Gateway</html>", {
        status: 502,
        statusText: "Bad Gateway",
      })
    );
    const badGw = await client.rpc("m-01", "file_tree", {});
    expect(badGw.type).toBe("rpc_response");
    expect(badGw.error?.code).toBe("ERR_INTERNAL");
    expect(badGw.error?.message).toContain("502 Bad Gateway");
  });

  it("deduplicates concurrent 401 refresh requests (single-flight), retries once, and triggers onUnauthorized on refresh failure", async () => {
    const onUnauthorized = vi.fn();
    const client = new HydraClient("https://hub.example.com");
    client.setOnUnauthorized(onUnauthorized);

    let machinesAttempts = 0;
    let rpcAttempts = 0;
    let refreshAttempts = 0;
    let resolveRefresh!: (resp: Response) => void;

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.endsWith("/api/machines")) {
        machinesAttempts += 1;
        if (machinesAttempts === 1) {
          return Promise.resolve(new Response(JSON.stringify({ error: "expired" }), { status: 401 }));
        }
        return Promise.resolve(
          new Response(JSON.stringify({ machines: [{ machine_id: "m-01", name: "box", online: true, mode: "control" }] }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          })
        );
      }
      if (url.endsWith("/api/machines/m-01/rpc")) {
        rpcAttempts += 1;
        if (rpcAttempts === 1) {
          return Promise.resolve(new Response(JSON.stringify({ error: "expired" }), { status: 401 }));
        }
        return Promise.resolve(
          new Response(
            JSON.stringify({ type: "rpc_response", machine_id: "m-01", action: "read_messages", payload: { messages: [] } }),
            { status: 200, headers: { "Content-Type": "application/json" } }
          )
        );
      }
      if (url.endsWith("/api/auth/refresh")) {
        refreshAttempts += 1;
        return new Promise<Response>((resolve) => {
          resolveRefresh = resolve;
        });
      }
      return Promise.reject(new Error(`Unexpected URL: ${url}`));
    });

    const pMachines = client.listMachines();
    const pRpc = client.rpc("m-01", "read_messages", {});

    // Allow both initial 401s to settle and join the single-flight refresh
    await Promise.resolve();
    await Promise.resolve();
    expect(refreshAttempts).toBe(1);

    resolveRefresh(
      new Response(JSON.stringify({ status: "refreshed", device_id: "d-1" }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      })
    );

    const [machines, rpcRes] = await Promise.all([pMachines, pRpc]);
    expect(refreshAttempts).toBe(1);
    expect(machinesAttempts).toBe(2);
    expect(rpcAttempts).toBe(2);
    expect(machines).toHaveLength(1);
    expect(machines[0].machine_id).toBe("m-01");
    expect(rpcRes.error).toBeUndefined();
    expect(onUnauthorized).not.toHaveBeenCalled();

    // Now simulate refresh failure -> onUnauthorized must fire
    vi.spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(new Response(JSON.stringify({ error: "unauthorized" }), { status: 401 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ error: "revoked" }), { status: 401 }));

    await expect(client.listMachines()).rejects.toThrow("unauthorized");
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
  });

  it("cleans up WebSocket reconnect timers on disconnect and stops reconnecting when refresh is unauthorized", async () => {
    vi.useFakeTimers();

    const created: FakeWebSocket[] = [];
    class FakeWebSocket {
      onopen: (() => void) | null = null;
      onmessage: ((ev: { data: string }) => void) | null = null;
      onclose: (() => void) | null = null;
      onerror: (() => void) | null = null;
      closed = false;
      constructor(public url: string) {
        created.push(this);
      }
      close() {
        this.closed = true;
      }
    }

    vi.stubGlobal("WebSocket", FakeWebSocket as unknown as typeof WebSocket);
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(JSON.stringify({ status: "refreshed" }), { status: 200 })
    );

    const client = new HydraClient("https://hub.example.com");
    const disconnect = client.connectWS(() => {});

    expect(created).toHaveLength(1);
    expect(created[0].url).toBe("wss://hub.example.com/ws/client");

    // Simulate an unexpected close -> triggers refresh then schedules reconnect timer
    created[0].onclose?.();
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchSpy).toHaveBeenCalledTimes(1);

    // Unmount/disconnect BEFORE reconnect timer fires
    disconnect();

    // Advance timers well past backoff -> no new WebSocket should be created
    await vi.advanceTimersByTimeAsync(30000);
    expect(created).toHaveLength(1);

    // When refresh returns 401 after unexpected close, invoke onUnauthorized and do NOT reconnect
    const onUnauthorized = vi.fn();
    client.setOnUnauthorized(onUnauthorized);
    fetchSpy.mockResolvedValueOnce(new Response(JSON.stringify({ error: "revoked" }), { status: 401 }));

    const disconnect2 = client.connectWS(() => {});
    expect(created).toHaveLength(2);
    created[1].onclose?.();
    await vi.advanceTimersByTimeAsync(0);

    expect(onUnauthorized).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(30000);
    expect(created).toHaveLength(2);
    disconnect2();
  });

  it("invokes onReconnect callback only after a WebSocket reconnect, not on initial connect", async () => {
    vi.useFakeTimers();

    const created: FakeWebSocket[] = [];
    class FakeWebSocket {
      onopen: (() => void) | null = null;
      onmessage: ((ev: { data: string }) => void) | null = null;
      onclose: (() => void) | null = null;
      onerror: (() => void) | null = null;
      constructor(public url: string) {
        created.push(this);
      }
      close() {}
    }

    vi.stubGlobal("WebSocket", FakeWebSocket as unknown as typeof WebSocket);
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ status: "refreshed" }), { status: 200 })
    );

    const onReconnect = vi.fn();
    const client = new HydraClient("https://hub.example.com");
    const disconnect = client.connectWS(() => {}, onReconnect);

    expect(created).toHaveLength(1);
    created[0].onopen?.();
    expect(onReconnect).not.toHaveBeenCalled();

    created[0].onclose?.();
    await vi.advanceTimersByTimeAsync(0);
    await vi.advanceTimersByTimeAsync(1100);
    expect(created).toHaveLength(2);

    created[1].onopen?.();
    expect(onReconnect).toHaveBeenCalledTimes(1);
    disconnect();
  });

  it("saves, loads, migrates legacy actrls_cache_v1, and clears cached snapshot in hydra_cache_v1 IndexedDB", async () => {
    const dbs = new Map<string, Map<string, Map<string, unknown>>>();
    vi.stubGlobal("indexedDB", makeNamedFakeIDB(dbs));

    const client = new HydraClient();
    const snapshot = {
      updated_at: 1796220000,
      machines: [
        {
          machine_id: "m-01",
          name: "devbox",
          os: "linux",
          online: true,
          last_seen_at: 1796220000,
          mode: "control" as const,
        },
      ],
      sessions_by_machine: {},
    };

    // Legacy snapshot in actrls_cache_v1 migrates cleanly into hydra_cache_v1 on read
    dbs.set("actrls_cache_v1", new Map([["snapshots", new Map([["latest", snapshot]])]]));
    await expect(client.loadCachedSnapshot()).resolves.toEqual(snapshot);
    expect(dbs.get("hydra_cache_v1")?.get("snapshots")?.has("latest")).toBe(true);
    expect(dbs.get("actrls_cache_v1")?.get("snapshots")?.has("latest")).toBe(false);

    // Save + load + clear across both primary and legacy DBs
    dbs.set("actrls_cache_v1", new Map([["snapshots", new Map([["latest", snapshot]])]]));
    await client.saveCachedSnapshot(snapshot);
    await expect(client.loadCachedSnapshot()).resolves.toEqual(snapshot);
    expect(dbs.get("hydra_cache_v1")?.get("snapshots")?.has("latest")).toBe(true);
    expect(dbs.get("actrls_cache_v1")?.get("snapshots")?.has("latest")).toBe(false);

    dbs.set("actrls_cache_v1", new Map([["snapshots", new Map([["latest", snapshot]])]]));
    await client.clearCachedSnapshot();
    await expect(client.loadCachedSnapshot()).resolves.toBeNull();
    expect(dbs.get("hydra_cache_v1")?.get("snapshots")?.has("latest")).toBe(false);
    expect(dbs.get("actrls_cache_v1")?.get("snapshots")?.has("latest")).toBe(false);
  });

  it("delivers WebSocket event frames to subscribeEvent listeners independently", async () => {
    const created: { onmessage: ((ev: { data: string }) => void) | null; close: () => void }[] = [];
    class FakeWebSocket {
      onopen: (() => void) | null = null;
      onmessage: ((ev: { data: string }) => void) | null = null;
      onclose: (() => void) | null = null;
      onerror: (() => void) | null = null;
      constructor(_url: string) {
        created.push(this);
      }
      close() {}
    }
    vi.stubGlobal("WebSocket", FakeWebSocket as unknown as typeof WebSocket);

    const client = new HydraClient("https://hub.example.com");
    const received: unknown[] = [];
    const unsub = client.subscribeEvent((frame) => received.push(frame));
    const disconnect = client.connectWS(() => {});

    created[0].onmessage?.({
      data: JSON.stringify({
        type: "event",
        action: "session.interaction_requested",
        machine_id: "m-1",
        payload: { interaction_id: "int-1", kind: "approval", title: "Run tests" },
      }),
    });
    expect(received).toHaveLength(1);
    unsub();
    created[0].onmessage?.({
      data: JSON.stringify({ type: "event", action: "session.live_update" }),
    });
    expect(received).toHaveLength(1);
    disconnect();
  });

  it("gracefully no-ops snapshot cache methods when indexedDB is unavailable", async () => {
    const client = new HydraClient();
    await expect(client.loadCachedSnapshot()).resolves.toBeNull();
    await expect(
      client.saveCachedSnapshot({
        updated_at: Date.now(),
        machines: [],
        sessions_by_machine: {},
      })
    ).resolves.toBeUndefined();
    await expect(client.clearCachedSnapshot()).resolves.toBeUndefined();
  });
});

describe("taskhub signed write canonicalization", () => {
  it("canonicalizes create_task and resolve_task_ask deterministically", () => {
    const createOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-ct",
        machine_id: "m-01",
        action: "create_task",
        issued_at: 1796220050,
        nonce: "nonce-ct",
        payload: {
          title: "Build bot panel",
          type: "dev.code",
          fields: { base_branch: "main", kind: "feature" },
          runtime_override: { effort: "high", model: "gemini-4-neon" },
        },
      })
    );
    expect(createOut).toBe(
      `{"action":"create_task","issued_at":1796220050,"machine_id":"m-01","nonce":"nonce-ct","payload":{"fields":{"base_branch":"main","kind":"feature"},"runtime_override":{"effort":"high","model":"gemini-4-neon"},"title":"Build bot panel","type":"dev.code"},"req_id":"req-ct"}`
    );

    const askOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-ask",
        machine_id: "m-01",
        action: "resolve_task_ask",
        issued_at: 1796220051,
        nonce: "nonce-ask",
        payload: {
          note: "Ship it",
          decision: "approve",
          ask_id: "ask-1",
        },
      })
    );
    expect(askOut).toBe(
      `{"action":"resolve_task_ask","issued_at":1796220051,"machine_id":"m-01","nonce":"nonce-ask","payload":{"ask_id":"ask-1","decision":"approve","note":"Ship it"},"req_id":"req-ask"}`
    );

    const syncSkillsOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-sk",
        machine_id: "m-01",
        action: "sync_machine_skills",
        issued_at: 1796220052,
        nonce: "nonce-sk",
        payload: {
          agents: ["agy", "codex"],
        },
      })
    );
    expect(syncSkillsOut).toBe(
      `{"action":"sync_machine_skills","issued_at":1796220052,"machine_id":"m-01","nonce":"nonce-sk","payload":{"agents":["agy","codex"]},"req_id":"req-sk"}`
    );
  });
});

describe("self-update & fleet rollout signed write canonicalization", () => {
  it("matches Go byte-for-byte for self_update and hub_self_update envelopes", async () => {
    const agentPayload: SelfUpdateRequest = {
      version: "v0.2.0",
      sha256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
      asset_url:
        "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-linux-amd64.tar.gz",
      commit: "5026a8b91234567890abcdef1234567890abcdef",
      channel: "release",
    };
    const agentOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-su-1",
        machine_id: "m-01",
        action: "self_update",
        issued_at: 1796220100,
        nonce: "nonce-su-1",
        payload: agentPayload,
      })
    );
    expect(agentOut).toBe(
      `{"action":"self_update","issued_at":1796220100,"machine_id":"m-01","nonce":"nonce-su-1","payload":{"asset_url":"https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-linux-amd64.tar.gz","channel":"release","commit":"5026a8b91234567890abcdef1234567890abcdef","sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","version":"v0.2.0"},"req_id":"req-su-1"}`
    );

    const hubPayload: SelfUpdateRequest = {
      version: "v0.2.0",
      sha256: "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210",
      asset_url:
        "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-hub-linux-amd64.tar.gz",
      commit: "5026a8b91234567890abcdef1234567890abcdef",
      channel: "release",
    };
    const hubOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-hub-1",
        machine_id: "hub",
        action: "hub_self_update",
        issued_at: 1796220101,
        nonce: "nonce-hub-1",
        payload: hubPayload,
      })
    );
    expect(hubOut).toBe(
      `{"action":"hub_self_update","issued_at":1796220101,"machine_id":"hub","nonce":"nonce-hub-1","payload":{"asset_url":"https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-hub-linux-amd64.tar.gz","channel":"release","commit":"5026a8b91234567890abcdef1234567890abcdef","sha256":"fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210","version":"v0.2.0"},"req_id":"req-hub-1"}`
    );

    // Sign both envelopes via VaultKeyManager and assemble a typed FleetUpdateRequest
    const vm = new VaultKeyManager();
    await vm.unlockWithPassphrase(
      GO_VECTOR_PASSPHRASE,
      GO_VECTOR_SALT_B64,
      false,
      GO_VECTOR_PUBKEY_B64
    );
    const signedAgent = await vm.signWriteEnvelope("m-01", ActionSelfUpdate, agentPayload);
    const signedHub = await vm.signWriteEnvelope("hub", ActionHubSelfUpdate, hubPayload);

    const fleetReq: FleetUpdateRequest = {
      channel: "release",
      version: "v0.2.0",
      commit: agentPayload.commit,
      continue_on_agent_error: true,
      hub_command: signedHub,
      machine_commands: [{ machine_id: "m-01", command: signedAgent }],
    };

    const roundTrip = JSON.parse(JSON.stringify(fleetReq)) as FleetUpdateRequest;
    expect(roundTrip.hub_command?.action).toBe("hub_self_update");
    expect(roundTrip.hub_command?.machine_id).toBe("hub");
    expect(roundTrip.machine_commands?.[0].command.action).toBe("self_update");
    expect(roundTrip.machine_commands?.[0].command.owner_sig.length).toBeGreaterThan(20);
    expect(EventFleetUpdateProgress).toBe("system.fleet_update");
    expect(ErrUpdateInProgress).toBe("ERR_UPDATE_IN_PROGRESS");

    // Verify signed envelopes against Go vector Ed25519 public key
    const goPubKey = await crypto.subtle.importKey(
      "raw",
      base64ToUint8Array(GO_VECTOR_PUBKEY_B64),
      { name: "Ed25519" },
      false,
      ["verify"]
    );
    for (const env of [signedAgent, signedHub]) {
      const { owner_sig, ...unsigned } = env;
      const verified = await crypto.subtle.verify(
        { name: "Ed25519" },
        goPubKey,
        base64ToUint8Array(owner_sig),
        new Uint8Array(canonicalWriteBytes(unsigned))
      );
      expect(verified).toBe(true);
    }
  });
});

describe("HydraClient system update & fleet rollout endpoints", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("fetches system version, release/dev updates, fleet rollout status, starts rollout, and checks healthz", async () => {
    const client = new HydraClient("https://hub.example.com");

    const versionPayload: SystemVersionResponse = {
      version: "v0.1.0",
      channel: "release",
      commit: "aaaa111122223333444455556666777788889999",
      short_commit: "aaaa111",
      build_time: "2026-12-14T00:00:00Z",
      os: "linux",
      arch: "amd64",
      eligible: true,
    };

    const updatesPayload: SystemUpdatesResponse = {
      channel: "dev",
      available: true,
      checked_at: 1796220200,
      manifest: {
        schema_version: 1,
        channel: "dev",
        version: "dev-20261214-bbbb222",
        tag: "dev-latest",
        commit: "bbbb222233334444555566667777888899990000",
        short_commit: "bbbb222",
        built_at: "2026-12-14T12:00:00Z",
        artifacts: {},
      },
      commits_since_current: [
        { sha: "bbbb222", type: "feat", subject: "feat(web): add fleet updates", date: "2026-12-14T11:00:00Z" },
      ],
      hub: {
        role: "hub",
        name: "Hub",
        online: true,
        version: "v0.1.0",
        channel: "release",
        os: "linux",
        arch: "amd64",
        update_available: true,
        eligible: true,
      },
      machines: [],
    };

    const rolloutSnap: FleetUpdateSnapshot = {
      rollout_id: "rollout_1234567890ab",
      channel: "dev",
      version: "dev-20261214-bbbb222",
      commit: "bbbb222233334444555566667777888899990000",
      status: "running",
      continue_on_agent_error: true,
      started_at: 1796220210,
      updated_at: 1796220210,
      hub: {
        role: "hub",
        name: "Hub",
        status: "pending",
        previous_version: "v0.1.0",
        target_version: "dev-20261214-bbbb222",
        updated_at: 1796220210,
      },
      machines: [],
    };

    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(
        new Response(JSON.stringify(versionPayload), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        })
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(updatesPayload), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        })
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(rolloutSnap), {
          status: 202,
          headers: { "Content-Type": "application/json" },
        })
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(rolloutSnap), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        })
      )
      .mockResolvedValueOnce(
        new Response("null", {
          status: 200,
          headers: { "Content-Type": "application/json" },
        })
      )
      .mockResolvedValueOnce(new Response("ok", { status: 200 }))
      .mockResolvedValueOnce(new Response("down", { status: 503 }))
      .mockRejectedValueOnce(new Error("ECONNREFUSED"));

    await expect(client.getSystemVersion()).resolves.toEqual(versionPayload);
    expect(fetchSpy.mock.calls[0]?.[0]).toBe("https://hub.example.com/api/system/version");

    await expect(client.getSystemUpdates("dev", true)).resolves.toEqual(updatesPayload);
    expect(fetchSpy.mock.calls[1]?.[0]).toBe(
      "https://hub.example.com/api/system/updates?channel=dev&refresh=1"
    );

    const req: FleetUpdateRequest = {
      channel: "dev",
      version: "dev-20261214-bbbb222",
      commit: "bbbb222233334444555566667777888899990000",
      continue_on_agent_error: true,
    };
    await expect(client.startFleetUpdate(req)).resolves.toEqual(rolloutSnap);
    expect(fetchSpy.mock.calls[2]?.[0]).toBe("https://hub.example.com/api/system/fleet-update");
    expect(fetchSpy.mock.calls[2]?.[1]?.method).toBe("POST");

    await expect(client.getFleetUpdateStatus()).resolves.toEqual(rolloutSnap);
    expect(fetchSpy.mock.calls[3]?.[0]).toBe(
      "https://hub.example.com/api/system/fleet-update/status"
    );
    await expect(client.getFleetUpdateStatus()).resolves.toBeNull();

    await expect(client.checkHealthz()).resolves.toBe(true);
    expect(fetchSpy.mock.calls[5]?.[0]).toBe("https://hub.example.com/healthz");
    await expect(client.checkHealthz()).resolves.toBe(false);
    await expect(client.checkHealthz()).resolves.toBe(false);
  });

  it("surfaces 409 ERR_UPDATE_IN_PROGRESS and structured RPC error codes cleanly", async () => {
    const client = new HydraClient("https://hub.example.com");

    vi.spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            code: "ERR_UPDATE_IN_PROGRESS",
            error: "a fleet update rollout is already in progress",
          }),
          { status: 409, headers: { "Content-Type": "application/json" } }
        )
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: "conflict without explicit code",
          }),
          { status: 409, headers: { "Content-Type": "application/json" } }
        )
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            code: "ERR_UPDATE_NOT_SUPPORTED",
            error: "service manager not detected",
          }),
          { status: 400, headers: { "Content-Type": "application/json" } }
        )
      );

    await expect(
      client.startFleetUpdate({
        channel: "release",
        version: "v0.2.0",
        continue_on_agent_error: true,
      })
    ).rejects.toThrow("ERR_UPDATE_IN_PROGRESS: a fleet update rollout is already in progress");

    const conflictRpc = await client.rpc("m-01", ActionSelfUpdate, {});
    expect(conflictRpc.error).toEqual({
      code: "ERR_UPDATE_IN_PROGRESS",
      message: "conflict without explicit code",
    });

    const unsupportedRpc = await client.rpc("m-01", ActionSelfUpdate, {});
    expect(unsupportedRpc.error).toEqual({
      code: "ERR_UPDATE_NOT_SUPPORTED",
      message: "service manager not detected",
    });
  });
});

describe("network acceleration config protocol & client methods", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("matches Go canonical bytes and Ed25519 signing for set_machine_network_config and set_hub_network_config", async () => {
    expect(ActionGetMachineNetworkConfig).toBe("get_machine_network_config");
    expect(ActionSetMachineNetworkConfig).toBe("set_machine_network_config");
    expect(ActionSetHubNetworkConfig).toBe("set_hub_network_config");

    const machinePayload: SetMachineNetworkConfigPayload = {
      proxy_url: "http://proxy.example.com:8080",
      preserve_proxy_credentials: true,
      no_proxy: "localhost,127.0.0.1,.internal",
      mirror_url: "https://mirror.example.com/github",
      apply_to_runtimes: true,
      mode: "proxy",
    };
    const machineOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-net-m1",
        machine_id: "m-01",
        action: ActionSetMachineNetworkConfig,
        issued_at: 1796220200,
        nonce: "nonce-net-m1",
        payload: machinePayload,
      })
    );
    expect(machineOut).toBe(
      `{"action":"set_machine_network_config","issued_at":1796220200,"machine_id":"m-01","nonce":"nonce-net-m1","payload":{"apply_to_runtimes":true,"mirror_url":"https://mirror.example.com/github","mode":"proxy","no_proxy":"localhost,127.0.0.1,.internal","preserve_proxy_credentials":true,"proxy_url":"http://proxy.example.com:8080"},"req_id":"req-net-m1"}`
    );

    const directPayload: SetMachineNetworkConfigPayload = {
      mode: "direct",
      apply_to_runtimes: false,
    };
    const directOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-net-m2",
        machine_id: "m-01",
        action: ActionSetMachineNetworkConfig,
        issued_at: 1796220201,
        nonce: "nonce-net-m2",
        payload: directPayload,
      })
    );
    expect(directOut).toBe(
      `{"action":"set_machine_network_config","issued_at":1796220201,"machine_id":"m-01","nonce":"nonce-net-m2","payload":{"apply_to_runtimes":false,"mode":"direct"},"req_id":"req-net-m2"}`
    );

    const hubPayload: SetHubNetworkConfigPayload = {
      proxy_url: "socks5://127.0.0.1:1080",
      preserve_proxy_credentials: true,
      mirror_url: "https://ghproxy.example.com/",
      mode: "mirror",
    };
    const hubOut = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-net-hub-1",
        machine_id: "hub",
        action: ActionSetHubNetworkConfig,
        issued_at: 1796220202,
        nonce: "nonce-net-hub-1",
        payload: hubPayload,
      })
    );
    expect(hubOut).toBe(
      `{"action":"set_hub_network_config","issued_at":1796220202,"machine_id":"hub","nonce":"nonce-net-hub-1","payload":{"mirror_url":"https://ghproxy.example.com/","mode":"mirror","preserve_proxy_credentials":true,"proxy_url":"socks5://127.0.0.1:1080"},"req_id":"req-net-hub-1"}`
    );

    // Sign both payloads via VaultKeyManager and verify against Go Ed25519 public key.
    const vm = new VaultKeyManager();
    await vm.unlockWithPassphrase(
      GO_VECTOR_PASSPHRASE,
      GO_VECTOR_SALT_B64,
      false,
      GO_VECTOR_PUBKEY_B64
    );
    const signedMachine = await vm.signWriteEnvelope(
      "m-01",
      ActionSetMachineNetworkConfig,
      machinePayload
    );
    const signedHub = await vm.signWriteEnvelope("hub", ActionSetHubNetworkConfig, hubPayload);

    const goPubKey = await crypto.subtle.importKey(
      "raw",
      base64ToUint8Array(GO_VECTOR_PUBKEY_B64),
      { name: "Ed25519" },
      false,
      ["verify"]
    );
    for (const env of [signedMachine, signedHub]) {
      const { owner_sig, ...unsigned } = env;
      const verified = await crypto.subtle.verify(
        { name: "Ed25519" },
        goPubKey,
        base64ToUint8Array(owner_sig),
        new Uint8Array(canonicalWriteBytes(unsigned))
      );
      expect(verified).toBe(true);
    }
  });

  it("calls Hub GET/PUT /api/system/network-config and extracts errors cleanly", async () => {
    const client = new HydraClient("https://hub.example.com");

    const hubView: NetworkAccelConfigView = {
      mode: "mirror",
      mirror_url: "https://ghproxy.example.com/",
      effective_source: "store",
      updated_at: 1796220202,
    };

    const vm = new VaultKeyManager();
    await vm.unlockWithPassphrase(
      GO_VECTOR_PASSPHRASE,
      GO_VECTOR_SALT_B64,
      false,
      GO_VECTOR_PUBKEY_B64
    );
    const signedHub = await vm.signWriteEnvelope<SetHubNetworkConfigPayload>(
      "hub",
      ActionSetHubNetworkConfig,
      {
        mode: "mirror",
        mirror_url: "https://ghproxy.example.com/",
      }
    );

    const ac = new AbortController();
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(
        new Response(JSON.stringify(hubView), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        })
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(hubView), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        })
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            code: "ERR_INVALID_SIGNATURE",
            error: "invalid owner signature",
          }),
          { status: 403, headers: { "Content-Type": "application/json" } }
        )
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ error: "hub network config unavailable" }), {
          status: 500,
          headers: { "Content-Type": "application/json" },
        })
      );

    await expect(client.getHubNetworkConfig(ac.signal)).resolves.toEqual(hubView);
    expect(fetchSpy.mock.calls[0]?.[0]).toBe("https://hub.example.com/api/system/network-config");
    expect(fetchSpy.mock.calls[0]?.[1]?.signal).toBe(ac.signal);
    expect(fetchSpy.mock.calls[0]?.[1]?.credentials).toBe("include");

    await expect(client.setHubNetworkConfig(signedHub)).resolves.toEqual(hubView);
    expect(fetchSpy.mock.calls[1]?.[0]).toBe("https://hub.example.com/api/system/network-config");
    expect(fetchSpy.mock.calls[1]?.[1]?.method).toBe("PUT");
    expect(fetchSpy.mock.calls[1]?.[1]?.headers).toEqual({ "Content-Type": "application/json" });
    expect(fetchSpy.mock.calls[1]?.[1]?.body).toBe(JSON.stringify(signedHub));
    expect(fetchSpy.mock.calls[1]?.[1]?.credentials).toBe("include");

    await expect(client.setHubNetworkConfig(signedHub)).rejects.toThrow(
      "ERR_INVALID_SIGNATURE: invalid owner signature"
    );
    await expect(client.getHubNetworkConfig()).rejects.toThrow("hub network config unavailable");
  });

  it("routes getMachineNetworkConfig and setMachineNetworkConfig via machine RPC", async () => {
    const client = new HydraClient("https://hub.example.com");

    const machineView: NetworkAccelConfigView = {
      mode: "proxy",
      proxy_url: "http://proxy.example.com:8080",
      has_proxy_credentials: true,
      no_proxy: "localhost,127.0.0.1",
      apply_to_runtimes: true,
      effective_source: "config",
      updated_at: 1796220210,
    };

    const vm = new VaultKeyManager();
    await vm.unlockWithPassphrase(
      GO_VECTOR_PASSPHRASE,
      GO_VECTOR_SALT_B64,
      false,
      GO_VECTOR_PUBKEY_B64
    );
    const signedMachine = await vm.signWriteEnvelope<SetMachineNetworkConfigPayload>(
      "m-01",
      ActionSetMachineNetworkConfig,
      {
        mode: "proxy",
        proxy_url: "http://proxy.example.com:8080",
        preserve_proxy_credentials: true,
        no_proxy: "localhost,127.0.0.1",
        apply_to_runtimes: true,
      }
    );

    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            type: "rpc_response",
            machine_id: "m-01",
            action: ActionGetMachineNetworkConfig,
            payload: machineView,
          }),
          { status: 200, headers: { "Content-Type": "application/json" } }
        )
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            type: "rpc_response",
            machine_id: "m-01",
            action: ActionSetMachineNetworkConfig,
            payload: machineView,
          }),
          { status: 200, headers: { "Content-Type": "application/json" } }
        )
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            type: "rpc_response",
            machine_id: "m-01",
            action: ActionSetMachineNetworkConfig,
            error: {
              code: "ERR_MACHINE_READONLY",
              message: "machine is in readonly mode",
            },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } }
        )
      );

    const getRes = await client.getMachineNetworkConfig("m-01");
    expect(getRes).toEqual({
      type: "rpc_response",
      machine_id: "m-01",
      action: ActionGetMachineNetworkConfig,
      payload: machineView,
    });
    expect(fetchSpy.mock.calls[0]?.[0]).toBe("https://hub.example.com/api/machines/m-01/rpc");
    expect(fetchSpy.mock.calls[0]?.[1]?.method).toBe("POST");
    expect(fetchSpy.mock.calls[0]?.[1]?.body).toBe(
      JSON.stringify({ action: ActionGetMachineNetworkConfig, payload: {} })
    );

    const setRes = await client.setMachineNetworkConfig("m-01", signedMachine);
    expect(setRes).toEqual({
      type: "rpc_response",
      machine_id: "m-01",
      action: ActionSetMachineNetworkConfig,
      payload: machineView,
    });
    expect(fetchSpy.mock.calls[1]?.[0]).toBe("https://hub.example.com/api/machines/m-01/rpc");
    expect(fetchSpy.mock.calls[1]?.[1]?.method).toBe("POST");
    expect(fetchSpy.mock.calls[1]?.[1]?.body).toBe(
      JSON.stringify({ action: ActionSetMachineNetworkConfig, payload: signedMachine })
    );

    const errRes = await client.setMachineNetworkConfig("m-01", signedMachine);
    expect(errRes.error).toEqual({
      code: "ERR_MACHINE_READONLY",
      message: "machine is in readonly mode",
    });
  });

  it("calls dismiss_error RPC via HydraClient.dismissError", async () => {
    const client = new HydraClient("https://hub.example.com");
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          type: "rpc_response",
          machine_id: "m-01",
          action: ActionDismissError,
          payload: { ok: true },
        }),
        { status: 200, headers: { "Content-Type": "application/json" } }
      )
    );

    const res = await client.dismissError("m-01", "codex", "sess-err-1");
    expect(ActionDismissError).toBe("dismiss_error");
    expect(res).toEqual({
      type: "rpc_response",
      machine_id: "m-01",
      action: ActionDismissError,
      payload: { ok: true },
    });
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(fetchSpy.mock.calls[0]?.[0]).toBe("https://hub.example.com/api/machines/m-01/rpc");
    expect(fetchSpy.mock.calls[0]?.[1]?.body).toBe(
      JSON.stringify({
        action: ActionDismissError,
        payload: { agent: "codex", session_id: "sess-err-1" },
      })
    );
  });
});

describe("Task Groups, Resource Locks, Branch Worktree & Bot Schema contracts", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("exports all 8 Task Group and Bot Schema RPC action constants and live event constant", () => {
    expect(ActionListTaskGroups).toBe("list_task_groups");
    expect(ActionGetTaskGroupDetail).toBe("get_task_group_detail");
    expect(ActionGetBotSchema).toBe("get_bot_schema");
    expect(ActionCreateTaskGroup).toBe("create_task_group");
    expect(ActionApproveTaskGroup).toBe("approve_task_group");
    expect(ActionUpdateTaskGroup).toBe("update_task_group");
    expect(ActionCancelTaskGroup).toBe("cancel_task_group");
    expect(ActionArchiveTaskGroup).toBe("archive_task_group");
    expect(EventTaskGroupUpdated).toBe("task_group.updated");
  });

  it("matches Go canonical bytes and Ed25519 signing for create_task_group and approve_task_group", async () => {
    const createPayload: CreateTaskGroupRequest = {
      title: "Issue #5 Rollout",
      project_root: "/Users/dev/Hydra",
      description: "Task groups & branch worktree",
      context: { issue: 5, base_branch: "dev" },
      bot_limits: { "review-bot": 1, "dev-bot": 2 },
      draft: true,
    };
    const createCanonical = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-tg-create",
        machine_id: "m-01",
        action: ActionCreateTaskGroup,
        issued_at: 1796220300,
        nonce: "nonce-tg-create",
        payload: createPayload,
      })
    );
    expect(createCanonical).toBe(
      `{"action":"create_task_group","issued_at":1796220300,"machine_id":"m-01","nonce":"nonce-tg-create","payload":{"bot_limits":{"dev-bot":2,"review-bot":1},"context":{"base_branch":"dev","issue":5},"description":"Task groups & branch worktree","draft":true,"project_root":"/Users/dev/Hydra","title":"Issue #5 Rollout"},"req_id":"req-tg-create"}`
    );

    const approvePayload: ApproveTaskGroupRequest = {
      note: "go ahead",
      bot_limits: { "dev-bot": 3 },
      decision: "approve",
      task_group_id: "tg-123",
    };
    const approveCanonical = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-tg-approve",
        machine_id: "m-01",
        action: ActionApproveTaskGroup,
        issued_at: 1796220301,
        nonce: "nonce-tg-approve",
        payload: approvePayload,
      })
    );
    expect(approveCanonical).toBe(
      `{"action":"approve_task_group","issued_at":1796220301,"machine_id":"m-01","nonce":"nonce-tg-approve","payload":{"bot_limits":{"dev-bot":3},"decision":"approve","note":"go ahead","task_group_id":"tg-123"},"req_id":"req-tg-approve"}`
    );

    const vm = new VaultKeyManager();
    await vm.unlockWithPassphrase(
      GO_VECTOR_PASSPHRASE,
      GO_VECTOR_SALT_B64,
      false,
      GO_VECTOR_PUBKEY_B64
    );
    const signedCreate = await vm.signWriteEnvelope(
      "m-01",
      ActionCreateTaskGroup,
      createPayload
    );
    const signedApprove = await vm.signWriteEnvelope(
      "m-01",
      ActionApproveTaskGroup,
      approvePayload
    );

    const goPubKey = await crypto.subtle.importKey(
      "raw",
      base64ToUint8Array(GO_VECTOR_PUBKEY_B64),
      { name: "Ed25519" },
      false,
      ["verify"]
    );
    for (const env of [signedCreate, signedApprove]) {
      const { owner_sig, ...unsigned } = env;
      const verified = await crypto.subtle.verify(
        { name: "Ed25519" },
        goPubKey,
        base64ToUint8Array(owner_sig),
        new Uint8Array(canonicalWriteBytes(unsigned))
      );
      expect(verified).toBe(true);
    }
  });

  it("serializes TaskGroupSummary, BotSchemaResponse, and extended Task/Bot types cleanly", () => {
    const group: TaskGroupSummary = {
      id: "tg-123",
      project_root: "/Users/dev/Hydra",
      project_name: "Hydra",
      title: "Issue #5 Rollout",
      description: "Task groups & branch worktree",
      status: "active",
      derived_status: "running",
      context: { base_branch: "dev" },
      bot_limits: { "dev-bot": 2 },
      counts: {
        total: 4,
        ready: 1,
        running: 2,
        completed: 1,
      },
      created_by: "owner",
      created_at: 1796220300,
      updated_at: 1796220310,
    };

    const detail: TaskGroupDetailResponse = {
      machine_id: "m-01",
      group,
      tasks: [
        {
          id: "tsk-1",
          root_id: "tsk-1",
          hop_count: 0,
          type: "dev.code",
          title: "Step 1",
          project_root: "/Users/dev/Hydra",
          group_id: "grp-topo-1",
          task_group_id: "tg-123",
          status: "ready",
          waiting_reason: "lock:branch:feat/issue-5",
          created_by: "owner",
          created_at: 1796220305,
          updated_at: 1796220305,
        },
      ],
    };
    const parsedDetail = JSON.parse(JSON.stringify(detail)) as TaskGroupDetailResponse;
    expect(parsedDetail).toEqual(detail);
    expect(parsedDetail.tasks[0]?.group_id).toBe("grp-topo-1");
    expect(parsedDetail.tasks[0]?.task_group_id).toBe("tg-123");
    expect(parsedDetail.tasks[0]?.waiting_reason).toBe("lock:branch:feat/issue-5");

    const schema: BotSchemaResponse = {
      version: "1",
      workspace_modes: [
        {
          name: "branch_worktree",
          description: "Shared branch worktree",
          requires_git: true,
          implicit_lock: "branch:{{field:branch}}",
        },
      ],
      cli_permissions: [{ name: "full-access", description: "Full access" }],
      lock_placeholders: [{ name: "{{field:<name>}}", description: "Task field value" }],
      depends_modes: [{ name: "chain", description: "Wait for full downstream chain" }],
      starter_packs: [
        {
          name: "feature-branch-flow",
          description: "Feature branch flow",
          requires_git: true,
        },
      ],
    };
    const parsedSchema = JSON.parse(JSON.stringify(schema)) as BotSchemaResponse;
    expect(parsedSchema).toEqual(schema);

    const bot: BotSummary = {
      id: "dev-bot",
      scope_root: "/Users/dev/Hydra",
      name: "Dev Bot",
      enabled: true,
      trust_status: "trusted",
      config_hash: "sha256:abc",
      accepts: ["dev.code"],
      emits: ["code.review"],
      group_id: "grp-topo-1",
      runtime: { cli: "codex" },
      workspace: {
        mode: "branch_worktree",
        branch_field: "branch",
        create_from_field: "base_branch",
      },
      permissions: {
        cli_permission: "full-access",
        emit_tasks: true,
        notify_owner: true,
        approval_on_start: false,
        approval_on_complete: false,
      },
      locks: [{ key: "branch:{{field:branch}}", limit: 1 }],
      max_concurrency: 2,
      max_retries: 1,
      max_hops: 5,
      active_runs: 0,
    };
    const listReq: ListTasksRequest = { task_group_id: "tg-123" };
    const createReq: CreateTaskRequest = {
      type: "dev.code",
      title: "Step 1",
      task_group_id: "tg-123",
    };
    const initPack: InitBotPackRequest = { pack: "feature-branch-flow", auto_trust: true };

    expect(JSON.parse(JSON.stringify(bot))).toEqual(bot);
    expect(listReq.task_group_id).toBe("tg-123");
    expect(createReq.task_group_id).toBe("tg-123");
    expect(initPack.pack).toBe("feature-branch-flow");
  });

  it("exports EventTaskAskOpened, TaskAskOpenedEvent, and TaskGroupSummary notification fields", () => {
    expect(EventTaskAskOpened).toBe("task.ask");

    const askEvent: TaskAskOpenedEvent = {
      machine_id: "m-01",
      machine_name: "BuildMac",
      project_name: "ACtrls",
      task_title: "Run migration",
      ask: {
        id: "ask-1",
        task_id: "tsk-1",
        kind: "bot_question",
        prompt: "Proceed with schema update?",
        options: ["Approve", "Reject"],
        status: "open",
        created_at: 1796220400,
      },
      notify: true,
    };
    expect(JSON.parse(JSON.stringify(askEvent))).toEqual(askEvent);

    const groupEvent: TaskGroupSummary = {
      id: "tg-notify-1",
      machine_id: "m-01",
      machine_name: "BuildMac",
      project_root: "/Users/dev/ACtrls",
      project_name: "ACtrls",
      title: "Global Tasks Sync",
      status: "pending_approval",
      counts: { total: 2, staged: 2 },
      created_by: "local-cli",
      created_at: 1796220400,
      updated_at: 1796220401,
      notify: true,
    };
    expect(JSON.parse(JSON.stringify(groupEvent))).toEqual(groupEvent);
  });

  it("parses caps.tasks_needs_you in streamSessions when numeric and omits when absent or invalid", async () => {
    const ndjson = [
      JSON.stringify({
        machine_id: "m-1",
        data: { mode: "control", sessions: [], tmux_available: true, tasks_needs_you: 3 },
      }),
      JSON.stringify({
        machine_id: "m-2",
        data: { mode: "readonly", sessions: [], tmux_available: false, tasks_needs_you: 0 },
      }),
      JSON.stringify({
        machine_id: "m-3",
        data: { mode: "control", sessions: [], tmux_available: false },
      }),
      JSON.stringify({
        machine_id: "m-4",
        data: { mode: "control", sessions: [], tmux_available: true, tasks_needs_you: "bad" },
      }),
    ].join("\n") + "\n";

    const encoder = new TextEncoder();
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(encoder.encode(ndjson));
        controller.close();
      },
    });
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(stream, { status: 200, headers: { "Content-Type": "application/x-ndjson" } })
    );

    const received: Array<{
      machineId: string;
      mode: string;
      caps?: { tmux_available?: boolean; tasks_needs_you?: number };
    }> = [];

    const client = new HydraClient("https://hub.example.com");
    await client.streamSessions((machineId, mode, _sessions, caps) => {
      received.push({ machineId, mode, caps });
    });

    expect(received).toEqual([
      { machineId: "m-1", mode: "control", caps: { tmux_available: true, tasks_needs_you: 3 } },
      { machineId: "m-2", mode: "readonly", caps: { tmux_available: false, tasks_needs_you: 0 } },
      { machineId: "m-3", mode: "control", caps: { tmux_available: false } },
      { machineId: "m-4", mode: "control", caps: { tmux_available: true } },
    ]);
  });
});

describe("Pending prompt queue contracts", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("exports pending prompt queue action and event constants", () => {
    expect(ActionCancelQueuedPrompt).toBe("cancel_queued_prompt");
    expect(ActionInsertQueuedPrompt).toBe("insert_queued_prompt");
    expect(EventSessionQueueUpdated).toBe("session.queue_updated");
  });

  it("matches Go canonical bytes and Ed25519 signing for cancel_queued_prompt and insert_queued_prompt", async () => {
    const cancelPayload: QueuedPromptActionRequest = {
      queue_id: "q-001",
      session_id: "sess-q-1",
      agent: "codex",
    };
    const cancelCanonical = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-q-cancel",
        machine_id: "m-01",
        action: ActionCancelQueuedPrompt,
        issued_at: 1796220400,
        nonce: "nonce-q-cancel",
        payload: cancelPayload,
      })
    );
    expect(cancelCanonical).toBe(
      `{"action":"cancel_queued_prompt","issued_at":1796220400,"machine_id":"m-01","nonce":"nonce-q-cancel","payload":{"agent":"codex","queue_id":"q-001","session_id":"sess-q-1"},"req_id":"req-q-cancel"}`
    );

    const insertPayload: QueuedPromptActionRequest = {
      queue_id: "q-002",
      session_id: "sess-q-2",
      agent: "agy",
    };
    const insertCanonical = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-q-insert",
        machine_id: "m-01",
        action: ActionInsertQueuedPrompt,
        issued_at: 1796220401,
        nonce: "nonce-q-insert",
        payload: insertPayload,
      })
    );
    expect(insertCanonical).toBe(
      `{"action":"insert_queued_prompt","issued_at":1796220401,"machine_id":"m-01","nonce":"nonce-q-insert","payload":{"agent":"agy","queue_id":"q-002","session_id":"sess-q-2"},"req_id":"req-q-insert"}`
    );

    const vm = new VaultKeyManager();
    await vm.unlockWithPassphrase(
      GO_VECTOR_PASSPHRASE,
      GO_VECTOR_SALT_B64,
      false,
      GO_VECTOR_PUBKEY_B64
    );
    const signedCancel = await vm.signWriteEnvelope(
      "m-01",
      ActionCancelQueuedPrompt,
      cancelPayload
    );
    const signedInsert = await vm.signWriteEnvelope(
      "m-01",
      ActionInsertQueuedPrompt,
      insertPayload
    );

    expect(signedCancel.action).toBe(ActionCancelQueuedPrompt);
    expect(signedInsert.action).toBe(ActionInsertQueuedPrompt);

    const goPubKey = await crypto.subtle.importKey(
      "raw",
      base64ToUint8Array(GO_VECTOR_PUBKEY_B64),
      { name: "Ed25519" },
      false,
      ["verify"]
    );
    for (const env of [signedCancel, signedInsert]) {
      const { owner_sig, ...unsigned } = env;
      const verified = await crypto.subtle.verify(
        { name: "Ed25519" },
        goPubKey,
        base64ToUint8Array(owner_sig),
        new Uint8Array(canonicalWriteBytes(unsigned))
      );
      expect(verified).toBe(true);
    }
  });

  it("aligns QueuedPromptView, queue events, SendPromptResponse, SessionLiveState, and SessionSummary wire fields", () => {
    const state: QueuedPromptState = "queued";
    const view: QueuedPromptView = {
      queue_id: "q-001",
      text: "Refactor queue handler and add tests",
      preview: "Refactor queue handler and add tests",
      attachment_count: 2,
      image_count: 1,
      file_paths: ["internal/protocol/types.go"],
      created_at: 1796220400,
      state,
    };
    const serializedView = JSON.stringify(view);
    expect(serializedView).not.toContain("data_base64");
    expect(JSON.parse(serializedView)).toEqual(view);

    const actionResp: QueuedPromptActionResponse = {
      ok: true,
      queued_prompts: [view],
      queue_paused: true,
      pause_reason: "pending_interaction",
    };
    expect(JSON.parse(JSON.stringify(actionResp))).toEqual(actionResp);

    const ev: SessionQueueUpdatedEvent = {
      machine_id: "m-01",
      agent_type: "codex",
      session_id: "sess-q-1",
      queued_prompts: [view],
      queue_paused: true,
      pause_reason: "turn_error",
    };
    const serializedEv = JSON.stringify(ev);
    expect(serializedEv).not.toContain("data_base64");
    expect(JSON.parse(serializedEv)).toEqual(ev);

    const summary: SessionSummary = {
      machine_id: "m-01",
      agent_type: "codex",
      project_id: "proj-1",
      project_name: "ACtrls",
      project_path: "/Users/dev/ACtrls",
      is_git_repo: true,
      session_id: "sess-q-1",
      title: "Queue test",
      status: "running",
      control_mode: "native",
      queued_prompt_count: 2,
      last_content_seq: 10,
      last_read_seq: 10,
      has_unread: false,
      watched: false,
    };
    const sendResp: SendPromptResponse = {
      ok: true,
      summary,
      queued: true,
      queued_prompt: view,
      queued_prompts: [view],
      queue_paused: false,
      pause_reason: undefined,
    };
    expect(JSON.parse(JSON.stringify(sendResp))).toEqual({
      ok: true,
      summary,
      queued: true,
      queued_prompt: view,
      queued_prompts: [view],
      queue_paused: false,
    });

    const liveState: SessionLiveState = {
      agent_type: "codex",
      session_id: "sess-q-1",
      status: "running",
      config: {
        permission_mode: "default",
        allow_full_access: false,
        available_models: [],
        runtime_active: true,
      },
      pending_interactions: [],
      queued_prompts: [view],
      queue_paused: true,
      queue_pause_reason: "turn_aborted",
    };
    expect(JSON.parse(JSON.stringify(liveState))).toEqual(liveState);
  });

  it("supports permission refactor wire fields (InteractionOption.scope, BotSummary.soul_preview, DirListResponse.unrestricted_root_warning)", () => {
    const scopes: InteractionOptionScope[] = ["once", "session", "reject"];
    const options: InteractionOption[] = scopes.map((scope, idx) => ({
      id: `opt-${idx}`,
      label: `Option ${scope}`,
      scope,
    }));
    expect(JSON.parse(JSON.stringify(options))).toEqual(options);

    const cliPerms: BotCLIPermission[] = ["default", "workspace-write", "full-access"];
    const perms: BotPermissionsSummary = {
      cli_permission: cliPerms[1],
      emit_tasks: true,
      notify_owner: true,
      approval_on_start: false,
      approval_on_complete: true,
    };
    const grant: TaskPermissionGrant = {
      workspace_mode: "worktree",
      cli_permission: cliPerms[2],
      emit_tasks: false,
    };
    expect("network" in perms).toBe(false);
    expect("network" in grant).toBe(false);

    const bot: BotSummary = {
      id: "review-bot",
      scope_root: "/repo/hydra",
      name: "Review Bot",
      enabled: true,
      trust_status: "untrusted",
      config_hash: "sha256:def",
      accepts: ["code.review"],
      emits: ["review.result"],
      group_id: "grp-1",
      runtime: { cli: "agy" },
      workspace: { mode: "readonly" },
      permissions: perms,
      max_concurrency: 1,
      max_retries: 0,
      max_hops: 3,
      active_runs: 0,
      soul_preview: "# Review Bot\nInspect diffs carefully.",
    };
    expect(JSON.parse(JSON.stringify(bot)).soul_preview).toBe(
      "# Review Bot\nInspect diffs carefully."
    );

    const dirResp: DirListResponse = {
      current_path: "/repo",
      parent_path: "/",
      home_path: "/Users/dev",
      allowed_roots: ["/"],
      entries: [],
      unrestricted_root_warning: true,
    };
    expect(JSON.parse(JSON.stringify(dirResp)).unrestricted_root_warning).toBe(true);
  });

  it("supports optional SessionLiveProjection, TurnOutcome, and runtime_interaction TaskAsk contracts", () => {
    const seg: LiveSegment = {
      segment_id: "seg-1",
      status: "sealed",
      markdown: "Part 1",
      truncated: false,
      updated_at: 1700000100,
    };
    const outcome: TurnOutcome = {
      turn_id: "turn-1",
      state: "completed",
      stop_reason: "end_turn",
      occurred_at: 1700000105,
    };
    const liveState: SessionLiveState = {
      agent_type: "agy",
      session_id: "s-1",
      status: "idle",
      config: {
        permission_mode: "default",
        allow_full_access: false,
        available_models: [],
        runtime_active: true,
      },
      pending_interactions: [],
      live_revision: 7,
      turn_id: "turn-1",
      turn_base_seq: 4,
      live_segments: [seg],
      stream_truncated: false,
      stream_degraded: false,
      last_outcome: outcome,
      unpersisted_partial_segments: [seg],
    };
    const liveEv: SessionLiveUpdateEvent = {
      machine_id: "m-1",
      agent_type: "agy",
      session_id: "s-1",
      live_revision: 8,
      status: "waiting_input",
      turn_id: "turn-1",
      turn_base_seq: 4,
      live_segments: [seg],
      streaming_markdown: "Part 1",
      outcome,
      reset_stream: false,
    };
    const reqEv: InteractionRequestedEvent = {
      interaction_id: "int-0123456789abcdef",
      machine_id: "m-1",
      agent_type: "agy",
      session_id: "s-1",
      kind: "approval",
      title: "Run tests",
      created_at: 1700000101,
      live_revision: 8,
      status: "waiting_input",
    };
    const resEv: InteractionResolvedEvent = {
      machine_id: "m-1",
      agent_type: "agy",
      session_id: "s-1",
      interaction_id: "int-0123456789abcdef",
      live_revision: 9,
      status: "running",
    };
    const ask: TaskAskItem = {
      id: "ask-1",
      task_id: "tsk-1",
      kind: AskKindRuntimeInteraction,
      prompt: "Approve tool",
      status: "open",
      created_at: 1700000101,
      interaction: reqEv,
    };
    const resolveReq: ResolveTaskAskRequest = {
      ask_id: "ask-1",
      decision: "approve",
      option_id: "allow_once",
      answers: { q1: ["yes"] },
      custom_texts: { q1: "looks good" },
    };

    expect(liveState.live_revision).toBe(7);
    expect(liveEv.status).toBe("waiting_input");
    expect(resEv.live_revision).toBe(9);
    expect(ask.kind).toBe("runtime_interaction");
    expect(ask.interaction?.interaction_id).toBe("int-0123456789abcdef");

    const canon = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-ask-1",
        machine_id: "m-1",
        action: "resolve_task_ask",
        issued_at: 1700000102,
        nonce: "n-1",
        payload: resolveReq,
      })
    );
    expect(canon).toContain(`"option_id":"allow_once"`);
    expect(canon).toContain(`"answers":{"q1":["yes"]}`);
    expect(canon).toContain(`"custom_texts":{"q1":"looks good"}`);
  });

  it("exports CLI account constants, canonicalizes writes, and routes all 9 HydraClient account RPCs", async () => {
    expect(ActionListCLIAccounts).toBe("list_cli_accounts");
    expect(ActionGetCLILoginStatus).toBe("get_cli_login_status");
    expect(ActionStartCLILogin).toBe("start_cli_login");
    expect(ActionSubmitCLILoginCode).toBe("submit_cli_login_code");
    expect(ActionCancelCLILogin).toBe("cancel_cli_login");
    expect(ActionSwitchCLIAccount).toBe("switch_cli_account");
    expect(ActionRefreshCLIAccount).toBe("refresh_cli_account");
    expect(ActionUpdateCLIAccount).toBe("update_cli_account");
    expect(ActionDeleteCLIAccount).toBe("delete_cli_account");
    expect(EventCLIAccountUpdated).toBe("cli_account.updated");
    expect(EventCLILoginUpdated).toBe("cli_account.login_updated");

    // Byte-for-byte parity with Go TestCLIAccountActionsAndCanonicalization.
    const updateCanon = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-acc-1",
        machine_id: "m-01",
        action: ActionUpdateCLIAccount,
        issued_at: 1796220100,
        nonce: "nonce-acc-1",
        payload: {
          cli: "codex",
          account_id: "acc-1",
          label: "work-account",
          keepalive_enabled: false,
        } satisfies UpdateCLIAccountRequest,
      })
    );
    expect(updateCanon).toBe(
      `{"action":"update_cli_account","issued_at":1796220100,"machine_id":"m-01","nonce":"nonce-acc-1","payload":{"account_id":"acc-1","cli":"codex","keepalive_enabled":false,"label":"work-account"},"req_id":"req-acc-1"}`
    );

    const vm = new VaultKeyManager();
    await vm.unlockWithPassphrase(
      GO_VECTOR_PASSPHRASE,
      GO_VECTOR_SALT_B64,
      false,
      GO_VECTOR_PUBKEY_B64
    );

    const sampleAccount: CLIAccountSummary = {
      account_id: "acc-1",
      cli: "codex",
      label: "Personal",
      email: "owner@example.com",
      tier: "plus",
      storage_format: "file",
      active: true,
      keepalive_enabled: true,
      status: "valid",
    };
    const sampleFlow: CLILoginFlowView = {
      flow_id: "flow-1",
      cli: "agy",
      label: "Work",
      mode: "url_code",
      state: "awaiting_user",
      auth_url: "https://accounts.google.com/o/oauth2/v2/auth",
      needs_code_input: true,
      created_at: 1796220000,
      expires_at: 1796220600,
      updated_at: 1796220005,
    };
    const accEvent: CLIAccountUpdatedEvent = {
      machine_id: "m-01",
      cli: "codex",
      active_account_id: "acc-1",
      accounts: [sampleAccount],
    };
    const loginEvent: CLILoginUpdatedEvent = {
      machine_id: "m-01",
      flow: sampleFlow,
    };
    expect(accEvent.accounts).toHaveLength(1);
    expect(loginEvent.flow.flow_id).toBe("flow-1");

    const seenActions: string[] = [];
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(async (_input, init) => {
      const body = JSON.parse(String(init?.body ?? "{}")) as {
        action: string;
        payload: Record<string, unknown>;
      };
      seenActions.push(body.action);
      if (body.action === ActionListCLIAccounts) {
        const resp: ListCLIAccountsResponse = {
          machine_id: "m-01",
          enabled: true,
          allow_remote_login: true,
          keepalive_interval_sec: 14400,
          clis: [
            {
              cli: "codex",
              supported: true,
              storage_backend: "linux_file",
              active_account_id: "acc-1",
              accounts: [sampleAccount],
            },
          ],
        };
        return new Response(
          JSON.stringify({ type: "rpc_response", machine_id: "m-01", action: body.action, payload: resp }),
          { status: 200, headers: { "Content-Type": "application/json" } }
        );
      }
      if (
        body.action === ActionGetCLILoginStatus ||
        body.action === ActionStartCLILogin ||
        body.action === ActionSubmitCLILoginCode ||
        body.action === ActionCancelCLILogin
      ) {
        return new Response(
          JSON.stringify({
            type: "rpc_response",
            machine_id: "m-01",
            action: body.action,
            payload: { flow: sampleFlow },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } }
        );
      }
      return new Response(
        JSON.stringify({
          type: "rpc_response",
          machine_id: "m-01",
          action: body.action,
          payload: { ok: true, account: sampleAccount, accounts: [sampleAccount], runtime_recycled: true },
        }),
        { status: 200, headers: { "Content-Type": "application/json" } }
      );
    });

    const client = new HydraClient("https://hub.example.com");

    const listed = await client.listCLIAccounts("m-01", { cli: "codex" });
    expect(listed.payload?.machine_id).toBe("m-01");

    const loginStatus = await client.getCLILoginStatus("m-01", { flow_id: "flow-1" });
    expect(loginStatus.payload?.flow.flow_id).toBe("flow-1");

    const startEnv = await vm.signWriteEnvelope<StartCLILoginRequest>("m-01", ActionStartCLILogin, {
      cli: "agy",
      label: "Work",
      activate_on_success: true,
    });
    expect((await client.startCLILogin("m-01", startEnv)).payload?.flow.state).toBe("awaiting_user");

    const submitEnv = await vm.signWriteEnvelope<SubmitCLILoginCodeRequest>(
      "m-01",
      ActionSubmitCLILoginCode,
      { flow_id: "flow-1", code: "4/0A-code" }
    );
    expect((await client.submitCLILoginCode("m-01", submitEnv)).payload?.flow.flow_id).toBe("flow-1");

    const cancelEnv = await vm.signWriteEnvelope<CancelCLILoginRequest>("m-01", ActionCancelCLILogin, {
      flow_id: "flow-1",
    });
    expect((await client.cancelCLILogin("m-01", cancelEnv)).payload?.flow.flow_id).toBe("flow-1");

    const switchEnv = await vm.signWriteEnvelope<SwitchCLIAccountRequest>(
      "m-01",
      ActionSwitchCLIAccount,
      { cli: "codex", account_id: "acc-1" }
    );
    expect((await client.switchCLIAccount("m-01", switchEnv)).payload?.runtime_recycled).toBe(true);

    const refreshEnv = await vm.signWriteEnvelope<RefreshCLIAccountRequest>(
      "m-01",
      ActionRefreshCLIAccount,
      { cli: "codex" }
    );
    expect((await client.refreshCLIAccount("m-01", refreshEnv)).payload?.accounts).toHaveLength(1);

    const updateEnv = await vm.signWriteEnvelope<UpdateCLIAccountRequest>(
      "m-01",
      ActionUpdateCLIAccount,
      { cli: "codex", account_id: "acc-1", label: "Renamed", keepalive_enabled: true }
    );
    expect((await client.updateCLIAccount("m-01", updateEnv)).payload?.ok).toBe(true);

    const deleteEnv = await vm.signWriteEnvelope<DeleteCLIAccountRequest>(
      "m-01",
      ActionDeleteCLIAccount,
      { cli: "codex", account_id: "acc-1", force: false }
    );
    expect((await client.deleteCLIAccount("m-01", deleteEnv)).payload?.ok).toBe(true);

    expect(seenActions).toEqual([
      ActionListCLIAccounts,
      ActionGetCLILoginStatus,
      ActionStartCLILogin,
      ActionSubmitCLILoginCode,
      ActionCancelCLILogin,
      ActionSwitchCLIAccount,
      ActionRefreshCLIAccount,
      ActionUpdateCLIAccount,
      ActionDeleteCLIAccount,
    ]);
    fetchSpy.mockRestore();
  });

  it("exports coworker/workroom constants, canonicalizes and signs writes, and routes HydraClient read RPCs", async () => {
    // 4 read actions
    expect(ActionListCoworkers).toBe("list_coworkers");
    expect(ActionGetCoworker).toBe("get_coworker");
    expect(ActionListWorkrooms).toBe("list_workrooms");
    expect(ActionGetWorkroom).toBe("get_workroom");

    // 16 write actions
    expect(ActionCreateCoworker).toBe("create_coworker");
    expect(ActionUpdateCoworker).toBe("update_coworker");
    expect(ActionDeleteCoworker).toBe("delete_coworker");
    expect(ActionTrustCoworker).toBe("trust_coworker");
    expect(ActionAIDraftCoworker).toBe("ai_draft_coworker");
    expect(ActionCreateWorkroom).toBe("create_workroom");
    expect(ActionUpdateWorkroom).toBe("update_workroom");
    expect(ActionPostWorkroomMessage).toBe("post_workroom_message");
    expect(ActionPauseWorkroom).toBe("pause_workroom");
    expect(ActionResumeWorkroom).toBe("resume_workroom");
    expect(ActionAcknowledgeWorkroom).toBe("acknowledge_workroom");
    expect(ActionArchiveWorkroom).toBe("archive_workroom");
    expect(ActionUnarchiveWorkroom).toBe("unarchive_workroom");
    expect(ActionInviteWorkroomMember).toBe("invite_workroom_member");
    expect(ActionRemoveWorkroomMember).toBe("remove_workroom_member");
    expect(ActionSetWorkroomLead).toBe("set_workroom_lead");
    expect(ActionRefreshWorkroomMember).toBe("refresh_workroom_member");
    expect(ActionAbortWorkroomMember).toBe("abort_workroom_member");

    // 4 WS events
    expect(EventCoworkerRosterUpdated).toBe("coworker.roster_updated");
    expect(EventWorkroomUpdated).toBe("workroom.updated");
    expect(EventWorkroomMessage).toBe("workroom.message");
    expect(EventWorkroomMemberStatus).toBe("workroom.member_status");

    // Deterministic canonicalWriteBytes checks for key signed write payloads
    const createCoworkerPayload: CreateCoworkerRequest = {
      id: "video-editor",
      name: "Mia",
      title: "Video Editor",
      avatar: "film",
      color: "amber",
      runtime: { cli: "agy", model: "gemini-4-neon", effort: "high" },
      permissions: { cli_permission: "workspace-write" },
      skills: ["auto-motion"],
      soul_md: "# Mia\nTurns scripts into edits.",
    };
    const createCoworkerCanon = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-cw-1",
        machine_id: "m-01",
        action: ActionCreateCoworker,
        issued_at: 1796220200,
        nonce: "nonce-cw-1",
        payload: createCoworkerPayload,
      })
    );
    expect(createCoworkerCanon).toBe(
      `{"action":"create_coworker","issued_at":1796220200,"machine_id":"m-01","nonce":"nonce-cw-1","payload":{"avatar":"film","color":"amber","id":"video-editor","name":"Mia","permissions":{"cli_permission":"workspace-write"},"runtime":{"cli":"agy","effort":"high","model":"gemini-4-neon"},"skills":["auto-motion"],"soul_md":"# Mia\\nTurns scripts into edits.","title":"Video Editor"},"req_id":"req-cw-1"}`
    );

    const createWorkroomPayload: CreateWorkroomRequest = {
      title: "Episode 12 Launch",
      goal: "Finalize edit and brand review",
      lead_coworker_id: "video-editor",
      workspaces: [
        {
          id: "ws-1",
          path: "/Users/cory/Videos/ep12",
          label: "ep12",
          access: "rw",
          is_primary: true,
          git_worktree: null,
        },
      ],
      members: [
        { coworker_id: "video-editor", workspace_access: { "ws-1": "rw" } },
        { coworker_id: "reviewer", scope_root: "/Users/cory/Videos/ep12", workspace_access: { "ws-1": "ro" } },
      ],
      max_autonomous_turns: 40,
      soft_escalate_turns: 10,
    };
    const createWorkroomCanon = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-wr-1",
        machine_id: "m-01",
        action: ActionCreateWorkroom,
        issued_at: 1796220201,
        nonce: "nonce-wr-1",
        payload: createWorkroomPayload,
      })
    );
    expect(createWorkroomCanon).toBe(
      `{"action":"create_workroom","issued_at":1796220201,"machine_id":"m-01","nonce":"nonce-wr-1","payload":{"goal":"Finalize edit and brand review","lead_coworker_id":"video-editor","max_autonomous_turns":40,"members":[{"coworker_id":"video-editor","workspace_access":{"ws-1":"rw"}},{"coworker_id":"reviewer","scope_root":"/Users/cory/Videos/ep12","workspace_access":{"ws-1":"ro"}}],"soft_escalate_turns":10,"title":"Episode 12 Launch","workspaces":[{"access":"rw","git_worktree":null,"id":"ws-1","is_primary":true,"label":"ep12","path":"/Users/cory/Videos/ep12"}]},"req_id":"req-wr-1"}`
    );

    const postMsgPayload: PostWorkroomMessageRequest = {
      room_id: "rm-1a2b3c4d",
      recipients: ["video-editor"],
      body_md: "Please tighten the intro pacing.",
      ref_msg_id: 3,
    };
    const postMsgCanon = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-msg-1",
        machine_id: "m-01",
        action: ActionPostWorkroomMessage,
        issued_at: 1796220202,
        nonce: "nonce-msg-1",
        payload: postMsgPayload,
      })
    );
    expect(postMsgCanon).toBe(
      `{"action":"post_workroom_message","issued_at":1796220202,"machine_id":"m-01","nonce":"nonce-msg-1","payload":{"body_md":"Please tighten the intro pacing.","recipients":["video-editor"],"ref_msg_id":3,"room_id":"rm-1a2b3c4d"},"req_id":"req-msg-1"}`
    );

    const trustPayload: TrustCoworkerRequest = {
      id: "reviewer",
      scope_root: "/Users/cory/repo",
      config_hash: "sha256:abcdef0123456789",
      trusted: true,
    };
    const trustCanon = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-trust-1",
        machine_id: "m-01",
        action: ActionTrustCoworker,
        issued_at: 1796220203,
        nonce: "nonce-trust-1",
        payload: trustPayload,
      })
    );
    expect(trustCanon).toBe(
      `{"action":"trust_coworker","issued_at":1796220203,"machine_id":"m-01","nonce":"nonce-trust-1","payload":{"config_hash":"sha256:abcdef0123456789","id":"reviewer","scope_root":"/Users/cory/repo","trusted":true},"req_id":"req-trust-1"}`
    );

    const aiDraftPayload: AIDraftCoworkerRequest = {
      prompt: "Recruit a sharp legal contract reviewer",
      cli: "agy",
      model: "gemini-4-neon",
    };
    const aiDraftCanon = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-draft-1",
        machine_id: "m-01",
        action: ActionAIDraftCoworker,
        issued_at: 1796220204,
        nonce: "nonce-draft-1",
        payload: aiDraftPayload,
      })
    );
    expect(aiDraftCanon).toBe(
      `{"action":"ai_draft_coworker","issued_at":1796220204,"machine_id":"m-01","nonce":"nonce-draft-1","payload":{"cli":"agy","model":"gemini-4-neon","prompt":"Recruit a sharp legal contract reviewer"},"req_id":"req-draft-1"}`
    );

    const refreshMemberPayload: RefreshWorkroomMemberRequest = {
      room_id: "rm-1a2b3c4d",
      coworker_id: "video-editor",
      handoff_summary: "Phase 1 cut approved",
    };
    const refreshMemberCanon = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-ref-1",
        machine_id: "m-01",
        action: ActionRefreshWorkroomMember,
        issued_at: 1796220205,
        nonce: "nonce-ref-1",
        payload: refreshMemberPayload,
      })
    );
    expect(refreshMemberCanon).toBe(
      `{"action":"refresh_workroom_member","issued_at":1796220205,"machine_id":"m-01","nonce":"nonce-ref-1","payload":{"coworker_id":"video-editor","handoff_summary":"Phase 1 cut approved","room_id":"rm-1a2b3c4d"},"req_id":"req-ref-1"}`
    );

    // VaultKeyManager.signWriteEnvelope Ed25519 verification for all 6 key write actions
    const vm = new VaultKeyManager();
    await vm.unlockWithPassphrase(
      GO_VECTOR_PASSPHRASE,
      GO_VECTOR_SALT_B64,
      false,
      GO_VECTOR_PUBKEY_B64
    );
    const pubKey = await crypto.subtle.importKey(
      "raw",
      base64ToUint8Array(GO_VECTOR_PUBKEY_B64),
      { name: "Ed25519" },
      false,
      ["verify"]
    );

    const signedCases: Array<[string, unknown]> = [
      [ActionCreateCoworker, createCoworkerPayload],
      [ActionCreateWorkroom, createWorkroomPayload],
      [ActionPostWorkroomMessage, postMsgPayload],
      [ActionTrustCoworker, trustPayload],
      [ActionAIDraftCoworker, aiDraftPayload],
      [ActionRefreshWorkroomMember, refreshMemberPayload],
    ];
    for (const [action, payload] of signedCases) {
      const env = await vm.signWriteEnvelope("m-01", action, payload);
      expect(env.action).toBe(action);
      expect(env.machine_id).toBe("m-01");
      expect(env.owner_sig.length).toBeGreaterThan(0);
      const { owner_sig, ...unsigned } = env;
      const valid = await crypto.subtle.verify(
        { name: "Ed25519" },
        pubKey,
        base64ToUint8Array(owner_sig),
        new Uint8Array(canonicalWriteBytes(unsigned))
      );
      expect(valid).toBe(true);
    }

    // Typed DTO & WS event smoke checks
    const sampleCoworker: CoworkerSummary = {
      id: "video-editor",
      scope_root: "",
      name: "Mia",
      title: "Video Editor",
      avatar: "film",
      color: "amber",
      runtime: { cli: "agy", model: "gemini-4-neon" },
      permissions: { cli_permission: "workspace-write" },
      skills: ["auto-motion"],
      trust_status: "trusted",
      config_hash: "sha256:1234",
      updated_at: 1796220000,
    };
    const sampleDetail: CoworkerDetail = {
      summary: sampleCoworker,
      soul_md: "# Mia",
      memory_md: "# Memory",
    };
    const sampleMember: WorkroomMember = {
      room_id: "rm-1a2b3c4d",
      coworker_id: "video-editor",
      scope_root: "",
      display_name: "Mia",
      title: "Video Editor",
      workspace_access: { "ws-1": "rw" },
      session_agent_type: "agy",
      session_id: "sess-1",
      status: "idle",
      consecutive_failures: 0,
      last_read_msg_id: 2,
      joined_at: 1796220000,
      last_active_at: 1796220100,
      sessions: [
        {
          id: 1,
          session_agent_type: "agy",
          session_id: "sess-1",
          started_at: 1796220000,
        },
      ],
    };
    const sampleWorkroom: WorkroomSummary = {
      id: "rm-1a2b3c4d",
      title: "Episode 12 Launch",
      goal: "Finalize edit",
      status: "active",
      pause_reason: "",
      lead_coworker_id: "video-editor",
      workspaces: [
        {
          id: "ws-1",
          path: "/Users/cory/Videos/ep12",
          label: "ep12",
          access: "rw",
          is_primary: true,
          git_worktree: null,
        },
      ],
      max_autonomous_turns: 40,
      soft_escalate_turns: 10,
      autonomous_turns_since_owner: 2,
      needs_owner_attention: false,
      members: [sampleMember],
      message_count: 1,
      created_at: 1796220000,
      updated_at: 1796220100,
    };
    const sampleMsg: WorkroomMessage = {
      id: 1,
      room_id: "rm-1a2b3c4d",
      sender_type: "owner",
      sender_id: "owner",
      recipients: ["video-editor"],
      kind: "message",
      body_md: "Let's ship ep12.",
      created_at: 1796220001,
    };

    const rosterEv: CoworkerRosterUpdatedEvent = {
      machine_id: "m-01",
      coworkers: [sampleCoworker],
    };
    const roomEv: WorkroomUpdatedEvent = {
      machine_id: "m-01",
      workroom: sampleWorkroom,
    };
    const msgEv: WorkroomMessageEvent = {
      machine_id: "m-01",
      room_id: "rm-1a2b3c4d",
      message: sampleMsg,
    };
    const statusEv: WorkroomMemberStatusEvent = {
      machine_id: "m-01",
      room_id: "rm-1a2b3c4d",
      member: {
        ...sampleMember,
        status: "running",
        session_agent_type: "agy",
        session_id: "sess-1",
      },
    };
    expect(rosterEv.coworkers).toHaveLength(1);
    expect(roomEv.workroom.id).toBe("rm-1a2b3c4d");
    expect(msgEv.message.kind).toBe("message");
    expect(statusEv.member.status).toBe("running");

    // HydraClient read RPC helper tests
    const seenCalls: Array<{ action: string; payload: unknown }> = [];
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(async (_input, init) => {
      const body = JSON.parse(String(init?.body ?? "{}")) as {
        action: string;
        payload: unknown;
      };
      seenCalls.push(body);
      if (body.action === ActionListCoworkers) {
        const resp: ListCoworkersResponse = {
          machine_id: "m-01",
          coworkers: [sampleCoworker],
          templates: [],
        };
        return new Response(
          JSON.stringify({ type: "rpc_response", machine_id: "m-01", action: body.action, payload: resp }),
          { status: 200, headers: { "Content-Type": "application/json" } }
        );
      }
      if (body.action === ActionGetCoworker) {
        const resp: GetCoworkerResponse = {
          coworker: sampleDetail,
        };
        return new Response(
          JSON.stringify({ type: "rpc_response", machine_id: "m-01", action: body.action, payload: resp }),
          { status: 200, headers: { "Content-Type": "application/json" } }
        );
      }
      if (body.action === ActionListWorkrooms) {
        const resp: ListWorkroomsResponse = {
          machine_id: "m-01",
          workrooms: [sampleWorkroom],
          needs_boss_count: 0,
        };
        return new Response(
          JSON.stringify({ type: "rpc_response", machine_id: "m-01", action: body.action, payload: resp }),
          { status: 200, headers: { "Content-Type": "application/json" } }
        );
      }
      const resp: GetWorkroomResponse = {
        machine_id: "m-01",
        workroom: sampleWorkroom,
        messages: [sampleMsg],
        has_more: false,
      };
      return new Response(
        JSON.stringify({ type: "rpc_response", machine_id: "m-01", action: body.action, payload: resp }),
        { status: 200, headers: { "Content-Type": "application/json" } }
      );
    });

    const client = new HydraClient("https://hub.example.com");

    const listedCoworkers = await client.listCoworkers("m-01", { include_templates: true });
    expect(listedCoworkers.payload?.coworkers).toHaveLength(1);
    expect(listedCoworkers.payload?.coworkers[0].id).toBe("video-editor");

    const gotCoworker = await client.getCoworker("m-01", { id: "video-editor" });
    expect(gotCoworker.payload?.coworker.soul_md).toBe("# Mia");

    const listedWorkrooms = await client.listWorkrooms("m-01", { include_archived: false });
    expect(listedWorkrooms.payload?.workrooms).toHaveLength(1);
    expect(listedWorkrooms.payload?.needs_boss_count).toBe(0);

    const gotWorkroom = await client.getWorkroom("m-01", { room_id: "rm-1a2b3c4d", limit: 50 });
    expect(gotWorkroom.payload?.workroom.id).toBe("rm-1a2b3c4d");
    expect(gotWorkroom.payload?.messages).toHaveLength(1);
    expect(gotWorkroom.payload?.has_more).toBe(false);

    expect(seenCalls).toEqual([
      { action: ActionListCoworkers, payload: { include_templates: true } },
      { action: ActionGetCoworker, payload: { id: "video-editor" } },
      { action: ActionListWorkrooms, payload: { include_archived: false } },
      { action: ActionGetWorkroom, payload: { room_id: "rm-1a2b3c4d", limit: 50 } },
    ]);
    fetchSpy.mockRestore();
  });

  it("matches Go canonical bytes for post_workroom_message with mixed & pure attachments and deserializes lightweight WorkroomMessage metadata", () => {
    const mixedPayload: PostWorkroomMessageRequest = {
      room_id: "rm-001",
      recipients: ["staff-eng"],
      body_md: "Check this screenshot",
      attachments: [
        {
          type: "image",
          mime_type: "image/png",
          data_base64: "iVBORw0KGgo=",
          name: "shot.png",
        },
        {
          type: "project_file",
          path: "src/app.ts",
          start_line: 10,
          end_line: 25,
        },
      ],
    };
    const mixedCanon = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-wrm-att-1",
        machine_id: "m-01",
        action: ActionPostWorkroomMessage,
        issued_at: 1796220600,
        nonce: "nonce-wrm-att-1",
        payload: mixedPayload,
      })
    );
    expect(mixedCanon).toBe(
      '{"action":"post_workroom_message","issued_at":1796220600,"machine_id":"m-01","nonce":"nonce-wrm-att-1","payload":{"attachments":[{"data_base64":"iVBORw0KGgo=","mime_type":"image/png","name":"shot.png","type":"image"},{"end_line":25,"path":"src/app.ts","start_line":10,"type":"project_file"}],"body_md":"Check this screenshot","recipients":["staff-eng"],"room_id":"rm-001"},"req_id":"req-wrm-att-1"}'
    );

    const purePayload: PostWorkroomMessageRequest = {
      room_id: "rm-001",
      recipients: ["staff-eng"],
      body_md: "",
      attachments: [
        {
          type: "image",
          mime_type: "image/png",
          data_base64: "iVBORw0KGgo=",
          name: "only.png",
        },
      ],
    };
    const pureCanon = new TextDecoder().decode(
      canonicalWriteBytes({
        req_id: "req-wrm-att-2",
        machine_id: "m-01",
        action: ActionPostWorkroomMessage,
        issued_at: 1796220601,
        nonce: "nonce-wrm-att-2",
        payload: purePayload,
      })
    );
    expect(pureCanon).toBe(
      '{"action":"post_workroom_message","issued_at":1796220601,"machine_id":"m-01","nonce":"nonce-wrm-att-2","payload":{"attachments":[{"data_base64":"iVBORw0KGgo=","mime_type":"image/png","name":"only.png","type":"image"}],"body_md":"","recipients":["staff-eng"],"room_id":"rm-001"},"req_id":"req-wrm-att-2"}'
    );

    // Lightweight persisted/broadcast WorkroomMessage carries size_bytes without data_base64
    const parsedMsg = JSON.parse(
      '{"id":7,"room_id":"rm-001","sender_type":"owner","sender_id":"owner","recipients":["staff-eng"],"kind":"message","body_md":"","attachments":[{"type":"image","mime_type":"image/png","name":"only.png","size_bytes":68},{"type":"project_file","path":"src/app.ts"}],"created_at":1796220601}'
    ) as WorkroomMessage;
    expect(parsedMsg.attachments).toHaveLength(2);
    const imgAtt = parsedMsg.attachments![0];
    expect(imgAtt.type).toBe("image");
    if (imgAtt.type === "image") {
      expect(imgAtt.size_bytes).toBe(68);
      expect(imgAtt.data_base64).toBeUndefined();
    }
    const fileAtt = parsedMsg.attachments![1];
    expect(fileAtt.type).toBe("project_file");
    if (fileAtt.type === "project_file") {
      expect(fileAtt.path).toBe("src/app.ts");
    }
  });
});
