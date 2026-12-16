import { argon2id } from "hash-wasm";
import { canonicalWriteBytes } from "./canonical.js";
import type { SignedWriteEnvelope } from "./types.js";

// PKCS#8 ASN.1 DER prefix for raw 32-byte Ed25519 seed (RFC 8410)
const ED25519_PKCS8_PREFIX = new Uint8Array([
  0x30, 0x2e, 0x02, 0x01, 0x00, 0x30, 0x05, 0x06,
  0x03, 0x2b, 0x65, 0x70, 0x04, 0x22, 0x04, 0x20,
]);

const IDB_NAME = "hydra_vault_v1";
const LEGACY_IDB_NAME = "actrls_vault_v1";
const IDB_STORE = "keys";
const IDB_KEY_ID = "owner_signing_key";

// Argon2id parameters matching Go internal/crypto/ed25519.go
const ARGON2_PARALLELISM = 4;
const ARGON2_ITERATIONS = 3;
const ARGON2_MEMORY_KIB = 64 * 1024;
const ED25519_SEED_BYTES = 32;
const ED25519_PUBKEY_BYTES = 32;
const MIN_SALT_BYTES = 16;

function base64ToBytes(b64: string): Uint8Array<ArrayBuffer> {
  const bin = atob(b64);
  const out = new Uint8Array(new ArrayBuffer(bin.length));
  for (let i = 0; i < bin.length; i++) {
    out[i] = bin.charCodeAt(i);
  }
  return out;
}

function bytesToBase64(bytes: Uint8Array): string {
  let bin = "";
  for (let i = 0; i < bytes.length; i++) {
    bin += String.fromCharCode(bytes[i]);
  }
  return btoa(bin);
}

function randomHex(nBytes: number): string {
  const buf = new Uint8Array(nBytes);
  crypto.getRandomValues(buf);
  return Array.from(buf, (b) => b.toString(16).padStart(2, "0")).join("");
}

function toArrayBufferView(bytes: Uint8Array): Uint8Array<ArrayBuffer> {
  const copy = new Uint8Array(new ArrayBuffer(bytes.byteLength));
  copy.set(bytes);
  return copy;
}

async function hasIDBDatabase(dbName: string): Promise<boolean> {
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

function openVaultDB(dbName = IDB_NAME): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    const req = indexedDB.open(dbName, 1);
    req.onupgradeneeded = () => {
      if (!req.result.objectStoreNames.contains(IDB_STORE)) {
        req.result.createObjectStore(IDB_STORE);
      }
    };
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error ?? new Error("Failed to open vault IndexedDB"));
  });
}

async function saveKeyToIDB(key: CryptoKey, dbName = IDB_NAME): Promise<void> {
  const db = await openVaultDB(dbName);
  try {
    await new Promise<void>((resolve, reject) => {
      const tx = db.transaction(IDB_STORE, "readwrite");
      tx.objectStore(IDB_STORE).put(key, IDB_KEY_ID);
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error ?? new Error("Failed to save vault key"));
      tx.onabort = () => reject(tx.error ?? new Error("Vault key transaction aborted"));
    });
  } finally {
    db.close();
  }
}

async function loadKeyFromIDB(dbName = IDB_NAME): Promise<CryptoKey | null> {
  if (typeof indexedDB === "undefined") return null;
  const db = await openVaultDB(dbName);
  try {
    if (!db.objectStoreNames.contains(IDB_STORE)) {
      return null;
    }
    return await new Promise<CryptoKey | null>((resolve, reject) => {
      const tx = db.transaction(IDB_STORE, "readonly");
      const req = tx.objectStore(IDB_STORE).get(IDB_KEY_ID);
      req.onsuccess = () => resolve((req.result as CryptoKey | undefined) ?? null);
      req.onerror = () => reject(req.error ?? new Error("Failed to load vault key"));
    });
  } finally {
    db.close();
  }
}

async function clearKeyFromIDB(dbName = IDB_NAME): Promise<void> {
  if (typeof indexedDB === "undefined") return;
  const db = await openVaultDB(dbName);
  try {
    if (!db.objectStoreNames.contains(IDB_STORE)) {
      return;
    }
    await new Promise<void>((resolve, reject) => {
      const tx = db.transaction(IDB_STORE, "readwrite");
      tx.objectStore(IDB_STORE).delete(IDB_KEY_ID);
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error ?? new Error("Failed to clear vault key"));
      tx.onabort = () => reject(tx.error ?? new Error("Vault key clear transaction aborted"));
    });
  } finally {
    db.close();
  }
}

async function clearAllVaultKeysFromIDB(): Promise<void> {
  await clearKeyFromIDB(IDB_NAME);
  if (await hasIDBDatabase(LEGACY_IDB_NAME)) {
    await clearKeyFromIDB(LEGACY_IDB_NAME);
  }
}

async function verifyKeyMatchesPublicKey(
  privateKey: CryptoKey,
  expectedOwnerPubKeyB64: string
): Promise<boolean> {
  const pubBytes = base64ToBytes(expectedOwnerPubKeyB64);
  if (pubBytes.length !== ED25519_PUBKEY_BYTES) {
    throw new Error("Invalid expected owner public key");
  }
  const pubKey = await crypto.subtle.importKey(
    "raw",
    pubBytes,
    { name: "Ed25519" },
    false,
    ["verify"]
  );
  const challenge = new Uint8Array(new ArrayBuffer(32));
  crypto.getRandomValues(challenge);
  const sig = await crypto.subtle.sign({ name: "Ed25519" }, privateKey, challenge);
  return crypto.subtle.verify({ name: "Ed25519" }, pubKey, sig, challenge);
}

export class VaultKeyManager {
  private signingKey: CryptoKey | null = null;

  isUnlocked(): boolean {
    return this.signingKey !== null;
  }

  async tryLoadPersisted(expectedOwnerPubKeyB64?: string): Promise<boolean> {
    const key = await loadKeyFromIDB(IDB_NAME);
    if (key) {
      if (key.extractable) {
        return false;
      }
      if (expectedOwnerPubKeyB64) {
        const valid = await verifyKeyMatchesPublicKey(key, expectedOwnerPubKeyB64);
        if (!valid) {
          return false;
        }
      }
      this.signingKey = key;
      return true;
    }

    if (!(await hasIDBDatabase(LEGACY_IDB_NAME))) {
      return false;
    }
    const legacyKey = await loadKeyFromIDB(LEGACY_IDB_NAME);
    if (!legacyKey || legacyKey.extractable) {
      return false;
    }
    if (expectedOwnerPubKeyB64) {
      const valid = await verifyKeyMatchesPublicKey(legacyKey, expectedOwnerPubKeyB64);
      if (!valid) {
        return false;
      }
    }

    try {
      await saveKeyToIDB(legacyKey, IDB_NAME);
      try {
        await clearKeyFromIDB(LEGACY_IDB_NAME);
      } catch {
        // Key is already safely persisted in hydra_vault_v1; ignore legacy cleanup error.
      }
    } catch {
      // Keep legacy key intact so future loads can retry migration; still unlock in memory.
    }
    this.signingKey = legacyKey;
    return true;
  }

  async unlockWithPassphrase(
    passphrase: string,
    vaultSaltB64: string,
    persistIndexedDB: boolean,
    expectedOwnerPubKeyB64?: string
  ): Promise<void> {
    if (!passphrase) {
      throw new Error(
        expectedOwnerPubKeyB64 ? "Invalid vault passphrase" : "Vault passphrase is required"
      );
    }

    const salt = base64ToBytes(vaultSaltB64);
    if (salt.length < MIN_SALT_BYTES) {
      throw new Error("Vault salt must be at least 16 bytes");
    }

    const seed = await argon2id({
      password: passphrase,
      salt,
      parallelism: ARGON2_PARALLELISM,
      iterations: ARGON2_ITERATIONS,
      memorySize: ARGON2_MEMORY_KIB,
      hashLength: ED25519_SEED_BYTES,
      outputType: "binary",
    });

    const pkcs8 = new Uint8Array(new ArrayBuffer(ED25519_PKCS8_PREFIX.length + seed.length));
    let key: CryptoKey;
    try {
      pkcs8.set(ED25519_PKCS8_PREFIX, 0);
      pkcs8.set(seed, ED25519_PKCS8_PREFIX.length);
      seed.fill(0);

      // Import strictly as non-extractable CryptoKey (extractable: false)
      key = await crypto.subtle.importKey(
        "pkcs8",
        pkcs8,
        { name: "Ed25519" },
        false,
        ["sign"]
      );
    } finally {
      seed.fill(0);
      pkcs8.fill(0);
    }

    if (expectedOwnerPubKeyB64) {
      const valid = await verifyKeyMatchesPublicKey(key, expectedOwnerPubKeyB64);
      if (!valid) {
        throw new Error("Invalid vault passphrase");
      }
    }

    if (persistIndexedDB) {
      if (typeof indexedDB !== "undefined") {
        await saveKeyToIDB(key, IDB_NAME);
        if (await hasIDBDatabase(LEGACY_IDB_NAME)) {
          try {
            await clearKeyFromIDB(LEGACY_IDB_NAME);
          } catch {
            // Key is already safely persisted in hydra_vault_v1; ignore legacy cleanup error.
          }
        }
      }
    } else {
      await clearAllVaultKeysFromIDB();
    }
    this.signingKey = key;
  }

  async lock(clearPersisted = false): Promise<void> {
    this.signingKey = null;
    if (clearPersisted) {
      await clearAllVaultKeysFromIDB();
    }
  }

  async signWriteEnvelope<P>(
    machineId: string,
    action: string,
    payload: P
  ): Promise<SignedWriteEnvelope<P>> {
    if (!this.signingKey) {
      throw new Error("Vault signing key is locked");
    }
    const unsigned = {
      req_id: crypto.randomUUID(),
      machine_id: machineId,
      action,
      issued_at: Math.floor(Date.now() / 1000),
      nonce: randomHex(16),
      payload,
    };
    const msg = canonicalWriteBytes(unsigned);
    const sigBuf = await crypto.subtle.sign(
      { name: "Ed25519" },
      this.signingKey,
      toArrayBufferView(msg)
    );
    return {
      ...unsigned,
      owner_sig: bytesToBase64(new Uint8Array(sigBuf)),
    };
  }
}
