import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  ActionDeleteCLIAccount,
  ActionRefreshCLIAccount,
  ActionUpdateCLIAccount,
  type HydraClient,
  type ListCLIAccountsResponse,
  type MachineInfo,
  type VaultKeyManager,
} from "@hydra/protocol";
import { AccountsSettingsSection } from "./AccountsSettingsSection.js";

const stateHook = vi.hoisted(() => ({
  slots: [] as unknown[],
  cursor: 0,
  effects: [] as Array<() => void | (() => void)>,
}));

vi.mock("react", async (importOriginal) => {
  const actual = await importOriginal<typeof import("react")>();
  const useState = ((init: unknown) => {
    const idx = stateHook.cursor++;
    if (idx >= stateHook.slots.length) {
      stateHook.slots.push(typeof init === "function" ? (init as () => unknown)() : init);
    }
    const setState = (next: unknown) => {
      stateHook.slots[idx] =
        typeof next === "function"
          ? (next as (prev: unknown) => unknown)(stateHook.slots[idx])
          : next;
    };
    return [stateHook.slots[idx], setState];
  }) as unknown as typeof actual.useState;
  const useRef = ((init: unknown) => {
    const idx = stateHook.cursor++;
    if (idx >= stateHook.slots.length) {
      stateHook.slots.push({ current: init });
    }
    return stateHook.slots[idx];
  }) as unknown as typeof actual.useRef;
  const useCallback = ((fn: unknown) => fn) as unknown as typeof actual.useCallback;
  const useMemo = ((fn: () => unknown) => fn()) as unknown as typeof actual.useMemo;
  const useEffect = ((fn: () => void | (() => void)) => {
    stateHook.effects.push(fn);
  }) as unknown as typeof actual.useEffect;
  return {
    ...actual,
    default: { ...actual, useState, useRef, useCallback, useMemo, useEffect },
    useState,
    useRef,
    useCallback,
    useMemo,
    useEffect,
  };
});

function findElements(
  node: React.ReactNode,
  predicate: (el: React.ReactElement<Record<string, unknown>>) => boolean
): Array<React.ReactElement<Record<string, unknown>>> {
  const out: Array<React.ReactElement<Record<string, unknown>>> = [];
  const walk = (n: React.ReactNode) => {
    if (n === null || n === undefined || typeof n === "boolean") return;
    if (Array.isArray(n)) {
      for (const child of n) walk(child);
      return;
    }
    if (React.isValidElement<Record<string, unknown>>(n)) {
      if (predicate(n)) out.push(n);
      walk(n.props.children as React.ReactNode);
    }
  };
  walk(node);
  return out;
}

const controlMachine: MachineInfo = {
  machine_id: "m-mac",
  name: "MacBook Pro",
  os: "darwin",
  arch: "arm64",
  mode: "control",
  online: true,
  last_seen_at: 1700000000,
};

const readonlyMachine: MachineInfo = {
  ...controlMachine,
  machine_id: "m-ro",
  name: "Prod Readonly",
  mode: "readonly",
};

const sampleAccountsData: ListCLIAccountsResponse = {
  machine_id: "m-mac",
  enabled: true,
  allow_remote_login: true,
  keepalive_interval_sec: 1800,
  clis: [
    {
      cli: "codex",
      supported: true,
      storage_backend: "macos_keychain",
      warning: "Codex config uses keyring backend; switch cli_auth_credentials_store to file for Linux parity.",
      active_account_id: "codex-1",
      accounts: [
        {
          account_id: "codex-1",
          cli: "codex",
          label: "Primary Plus",
          email: "dev@example.com",
          tier: "plus",
          auth_method: "chatgpt_oauth",
          storage_format: "keychain",
          active: true,
          keepalive_enabled: true,
          status: "valid",
          last_checked_at: 1700000100,
          quota: {
            updated_at: 1700000100,
            groups: [
              {
                name: "Codex",
                buckets: [
                  { id: "c5h", name: "5h", window: "5h", remaining_fraction: 0.82 },
                  { id: "c7d", name: "Weekly", window: "weekly", remaining_fraction: 0.65 },
                ],
              },
            ],
          },
        },
        {
          account_id: "codex-2",
          cli: "codex",
          label: "Expired Backup",
          email: "backup@example.com",
          tier: "team",
          storage_format: "keychain",
          active: false,
          keepalive_enabled: false,
          status: "expired",
          status_message: "Refresh token revoked",
        },
      ],
    },
    {
      cli: "agy",
      supported: true,
      storage_backend: "linux_file",
      active_account_id: "agy-1",
      accounts: [
        {
          account_id: "agy-1",
          cli: "agy",
          label: "Google Ultra",
          email: "ultra@gmail.com",
          tier: "Google AI Ultra",
          storage_format: "unified",
          active: true,
          keepalive_enabled: true,
          status: "valid",
        },
      ],
    },
  ],
};

function makeVault(unlocked = true) {
  return {
    isUnlocked: vi.fn(() => unlocked),
    signWriteEnvelope: vi.fn(async (machineId: string, action: string, payload: unknown) => ({
      req_id: "req-1",
      machine_id: machineId,
      action,
      issued_at: 1700000000,
      nonce: "nonce-1",
      payload,
      owner_sig: "sig-test",
    })),
  } as unknown as VaultKeyManager & {
    isUnlocked: ReturnType<typeof vi.fn>;
    signWriteEnvelope: ReturnType<typeof vi.fn>;
  };
}

function makeClient() {
  return {
    listCLIAccounts: vi.fn().mockResolvedValue({
      type: "rpc_response",
      payload: sampleAccountsData,
    }),
    switchCLIAccount: vi.fn(),
    refreshCLIAccount: vi.fn().mockResolvedValue({
      type: "rpc_response",
      payload: { ok: true, accounts: sampleAccountsData.clis[0].accounts },
    }),
    updateCLIAccount: vi.fn().mockResolvedValue({
      type: "rpc_response",
      payload: {
        ok: true,
        account: { ...sampleAccountsData.clis[0].accounts[0], keepalive_enabled: false },
      },
    }),
    deleteCLIAccount: vi.fn().mockResolvedValue({
      type: "rpc_response",
      payload: { ok: true },
    }),
    subscribeEvent: vi.fn(() => () => {}),
  } as unknown as HydraClient & {
    refreshCLIAccount: ReturnType<typeof vi.fn>;
    updateCLIAccount: ReturnType<typeof vi.fn>;
    deleteCLIAccount: ReturnType<typeof vi.fn>;
  };
}

describe("AccountsSettingsSection", () => {
  afterEach(() => {
    stateHook.slots = [];
    stateHook.cursor = 0;
    stateHook.effects = [];
  });

  it("renders storage backend badge, backend warning, quota badges, and account actions", () => {
    stateHook.cursor = 0;
    const html = renderToStaticMarkup(
      AccountsSettingsSection({
        client: makeClient(),
        vault: makeVault(true),
        machine: controlMachine,
        onRequestUnlock: vi.fn(),
        initialData: sampleAccountsData,
      })
    );

    expect(html).toContain("CLI Accounts — MacBook Pro");
    expect(html).toContain("Storage: macOS Keychain");
    expect(html).toContain("Codex config uses keyring backend");
    expect(html).toContain("Primary Plus");
    expect(html).toContain("dev@example.com");
    expect(html).toContain("82%");
    expect(html).toContain("65%");
    expect(html).toContain("Expired Backup");
    expect(html).toContain("Refresh token revoked");
    expect(html).toContain("Background Keep-Alive");
    expect(html).toContain("Add Account");
    expect(html).toContain("Refresh All");
  });

  it("disables write actions and shows read-only notice when machine is readonly", () => {
    stateHook.cursor = 0;
    const tree = AccountsSettingsSection({
      client: makeClient(),
      vault: makeVault(true),
      machine: readonlyMachine,
      onRequestUnlock: vi.fn(),
      initialData: sampleAccountsData,
    });
    const html = renderToStaticMarkup(tree);
    expect(html).toContain("Machine is in read-only mode");

    const addBtn = findElements(
      tree,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Add Account")
    )[0];
    expect(addBtn?.props.disabled).toBe(true);

    const refreshAllBtn = findElements(
      tree,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Refresh All")
    )[0];
    expect(refreshAllBtn?.props.disabled).toBe(true);
  });

  it("prompts vault unlock when locked, and executes signed keep-alive toggle, refresh, and delete when unlocked", async () => {
    const client = makeClient();
    const lockedVault = makeVault(false);
    const onRequestUnlock = vi.fn();

    stateHook.cursor = 0;
    const lockedTree = AccountsSettingsSection({
      client,
      vault: lockedVault,
      machine: controlMachine,
      onRequestUnlock,
      initialData: sampleAccountsData,
    });
    const refreshAllBtn = findElements(
      lockedTree,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Refresh All")
    )[0];
    await (refreshAllBtn.props.onClick as () => Promise<void>)();
    expect(onRequestUnlock).toHaveBeenCalledTimes(1);
    expect(client.refreshCLIAccount).not.toHaveBeenCalled();

    // Reset and test with unlocked vault
    stateHook.slots = [];
    stateHook.cursor = 0;
    stateHook.effects = [];
    const unlockedVault = makeVault(true);
    const props = {
      client,
      vault: unlockedVault,
      machine: controlMachine,
      onRequestUnlock: vi.fn(),
      initialData: sampleAccountsData,
    };

    stateHook.cursor = 0;
    const tree = AccountsSettingsSection(props);

    // 1. Toggle keep-alive checkbox on first account
    const checkboxes = findElements(
      tree,
      (el) => el.type === "input" && el.props.type === "checkbox"
    );
    expect(checkboxes.length).toBeGreaterThan(0);
    await (checkboxes[0].props.onChange as () => Promise<void>)();
    expect(unlockedVault.signWriteEnvelope).toHaveBeenCalledWith(
      "m-mac",
      ActionUpdateCLIAccount,
      { cli: "codex", account_id: "codex-1", keepalive_enabled: false }
    );
    expect(client.updateCLIAccount).toHaveBeenCalledTimes(1);

    // 2. Refresh All
    stateHook.cursor = 0;
    const tree2 = AccountsSettingsSection(props);
    const refreshAll2 = findElements(
      tree2,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Refresh All")
    )[0];
    await (refreshAll2.props.onClick as () => Promise<void>)();
    expect(unlockedVault.signWriteEnvelope).toHaveBeenCalledWith(
      "m-mac",
      ActionRefreshCLIAccount,
      { cli: "codex" }
    );

    // 3. Delete active account requires confirmation and sends force: true
    stateHook.cursor = 0;
    const tree3 = AccountsSettingsSection(props);
    const deleteBtn = findElements(
      tree3,
      (el) => el.type === "button" && el.props["aria-label"] === "Delete Primary Plus"
    )[0];
    (deleteBtn.props.onClick as () => void)();

    stateHook.cursor = 0;
    const confirmTree = AccountsSettingsSection(props);
    expect(renderToStaticMarkup(confirmTree)).toContain("This is the active account");
    const confirmBtn = findElements(
      confirmTree,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Confirm Delete")
    )[0];
    (confirmBtn.props.onClick as () => void)();
    await vi.waitFor(() => {
      expect(client.deleteCLIAccount).toHaveBeenCalledTimes(1);
    });
    await new Promise((r) => setTimeout(r, 0));

    expect(unlockedVault.signWriteEnvelope).toHaveBeenCalledWith(
      "m-mac",
      ActionDeleteCLIAccount,
      { cli: "codex", account_id: "codex-1", force: true }
    );
    expect(client.deleteCLIAccount).toHaveBeenCalledTimes(1);
  });

  it("merges single-account refresh by account_id without dropping sibling accounts and handles null slices defensively", async () => {
    const refreshedSingle = {
      ...sampleAccountsData.clis[0].accounts[0],
      label: "Primary Plus (Updated)",
    };
    const client = makeClient();
    client.refreshCLIAccount = vi.fn().mockResolvedValue({
      type: "rpc_response",
      payload: { ok: true, accounts: [refreshedSingle] },
    });
    const vault = makeVault(true);
    const props = {
      client,
      vault,
      machine: controlMachine,
      onRequestUnlock: vi.fn(),
      initialData: sampleAccountsData,
    };

    stateHook.cursor = 0;
    const tree = AccountsSettingsSection(props);
    const card1 = findElements(tree, (el) => el.props["data-testid"] === "account-card-codex-1")[0];
    const refreshBtn = findElements(
      card1,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Refresh")
    )[0];
    expect(refreshBtn).toBeDefined();

    (refreshBtn.props.onClick as () => void)();
    await vi.waitFor(() => {
      expect(client.refreshCLIAccount).toHaveBeenCalledTimes(1);
    });
    await new Promise((r) => setTimeout(r, 0));
    expect(vault.signWriteEnvelope).toHaveBeenCalledWith("m-mac", ActionRefreshCLIAccount, {
      cli: "codex",
      account_id: "codex-1",
    });

    stateHook.cursor = 0;
    const afterHtml = renderToStaticMarkup(AccountsSettingsSection(props));
    expect(afterHtml).toContain("Primary Plus (Updated)");
    expect(afterHtml).toContain("Expired Backup");

    // Also verify null Go slices do not throw on render
    stateHook.slots = [];
    stateHook.cursor = 0;
    stateHook.effects = [];
    const nullSliceData = {
      ...sampleAccountsData,
      clis: [
        {
          cli: "codex" as const,
          supported: true,
          storage_backend: "file" as const,
          accounts: null as unknown as ListCLIAccountsResponse["clis"][number]["accounts"],
        },
      ],
    };
    const nullHtml = renderToStaticMarkup(
      AccountsSettingsSection({
        ...props,
        initialData: nullSliceData,
      })
    );
    expect(nullHtml).toContain("No Codex Accounts Saved");
  });

  it("submits inline rename and cancels inline rename on Escape with preventDefault and stopPropagation", async () => {
    const renamedAcc = {
      ...sampleAccountsData.clis[0].accounts[0],
      label: "Work Renamed",
    };
    const client = makeClient();
    client.updateCLIAccount = vi.fn().mockResolvedValue({
      type: "rpc_response",
      payload: { ok: true, account: renamedAcc },
    });
    const vault = makeVault(true);
    const props = {
      client,
      vault,
      machine: controlMachine,
      onRequestUnlock: vi.fn(),
      initialData: sampleAccountsData,
    };

    // Open inline rename
    stateHook.cursor = 0;
    const tree1 = AccountsSettingsSection(props);
    const renameBtn = findElements(
      tree1,
      (el) => el.type === "button" && el.props["aria-label"] === "Rename Primary Plus"
    )[0];
    (renameBtn.props.onClick as () => void)();

    // Press Escape -> prevents default & stops propagation so SettingsModal stays open
    stateHook.cursor = 0;
    const treeEditing = AccountsSettingsSection(props);
    const renameInput = findElements(
      treeEditing,
      (el) => el.type === "input" && el.props["aria-label"] === "Account label"
    )[0];
    expect(renameInput).toBeDefined();
    const preventDefault = vi.fn();
    const stopPropagation = vi.fn();
    (
      renameInput.props.onKeyDown as (e: {
        key: string;
        preventDefault: () => void;
        stopPropagation: () => void;
      }) => void
    )({
      key: "Escape",
      preventDefault,
      stopPropagation,
    });
    expect(preventDefault).toHaveBeenCalledTimes(1);
    expect(stopPropagation).toHaveBeenCalledTimes(1);

    // Re-open inline rename and submit
    stateHook.cursor = 0;
    const treeAfterEsc = AccountsSettingsSection(props);
    expect(
      findElements(
        treeAfterEsc,
        (el) => el.type === "input" && el.props["aria-label"] === "Account label"
      )
    ).toHaveLength(0);

    const renameBtn2 = findElements(
      treeAfterEsc,
      (el) => el.type === "button" && el.props["aria-label"] === "Rename Primary Plus"
    )[0];
    (renameBtn2.props.onClick as () => void)();

    stateHook.cursor = 0;
    const treeEditing2 = AccountsSettingsSection(props);
    const renameInput2 = findElements(
      treeEditing2,
      (el) => el.type === "input" && el.props["aria-label"] === "Account label"
    )[0];
    (renameInput2.props.onChange as (e: { target: { value: string } }) => void)({
      target: { value: "  Work Renamed  " },
    });

    stateHook.cursor = 0;
    const treeEditing3 = AccountsSettingsSection(props);
    const saveBtn = findElements(
      treeEditing3,
      (el) => el.type === "button" && el.props["aria-label"] === "Save label"
    )[0];
    (saveBtn.props.onClick as () => void)();
    await vi.waitFor(() => {
      expect(client.updateCLIAccount).toHaveBeenCalledTimes(1);
    });
    await new Promise((r) => setTimeout(r, 0));

    expect(vault.signWriteEnvelope).toHaveBeenCalledWith("m-mac", ActionUpdateCLIAccount, {
      cli: "codex",
      account_id: "codex-1",
      label: "Work Renamed",
    });
    expect(client.updateCLIAccount).toHaveBeenCalledTimes(1);

    stateHook.cursor = 0;
    const afterRenameHtml = renderToStaticMarkup(AccountsSettingsSection(props));
    expect(afterRenameHtml).toContain("Work Renamed");
  });

  it("sets activateOnSuccess=false when re-logging in an inactive account and true for active account", () => {
    const props = {
      client: makeClient(),
      vault: makeVault(true),
      machine: controlMachine,
      onRequestUnlock: vi.fn(),
      initialData: sampleAccountsData,
    };

    stateHook.cursor = 0;
    const tree = AccountsSettingsSection(props);
    const inactiveCard = findElements(
      tree,
      (el) => el.props["data-testid"] === "account-card-codex-2"
    )[0];
    const reloginInactiveBtn = findElements(
      inactiveCard,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Re-login")
    )[0];
    (reloginInactiveBtn.props.onClick as () => void)();

    stateHook.cursor = 0;
    const modalTreeInactive = AccountsSettingsSection(props);
    const modalElInactive = findElements(
      modalTreeInactive,
      (el) => typeof el.type === "function" && el.props.accountId === "codex-2"
    )[0];
    expect(modalElInactive).toBeDefined();
    expect(modalElInactive.props.activateOnSuccess).toBe(false);

    // Active account re-login should keep activateOnSuccess=true
    const activeCard = findElements(
      modalTreeInactive,
      (el) => el.props["data-testid"] === "account-card-codex-1"
    )[0];
    const reloginActiveBtn = findElements(
      activeCard,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Re-login")
    )[0];
    (reloginActiveBtn.props.onClick as () => void)();

    stateHook.cursor = 0;
    const modalTreeActive = AccountsSettingsSection(props);
    const modalElActive = findElements(
      modalTreeActive,
      (el) => typeof el.type === "function" && el.props.accountId === "codex-1"
    )[0];
    expect(modalElActive).toBeDefined();
    expect(modalElActive.props.activateOnSuccess).toBe(true);
  });

  it("ignores stale RPC results when the selected machine changes while a request is in flight", async () => {
    let resolveRefresh!: (value: unknown) => void;
    const refreshPromise = new Promise((resolve) => {
      resolveRefresh = resolve;
    });
    const client = makeClient();
    client.refreshCLIAccount = vi.fn().mockReturnValue(refreshPromise);
    const vault = makeVault(true);

    const machineB: MachineInfo = {
      ...controlMachine,
      machine_id: "m-linux",
      name: "Linux Box",
    };

    const propsA = {
      client,
      vault,
      machine: controlMachine,
      onRequestUnlock: vi.fn(),
      initialData: sampleAccountsData,
    };

    stateHook.cursor = 0;
    const treeA = AccountsSettingsSection(propsA);
    const refreshAllBtn = findElements(
      treeA,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Refresh All")
    )[0];
    (refreshAllBtn.props.onClick as () => void)();
    await vi.waitFor(() => {
      expect(client.refreshCLIAccount).toHaveBeenCalledTimes(1);
    });

    // Switch to machine B before machine A's refresh resolves
    stateHook.cursor = 0;
    AccountsSettingsSection({
      ...propsA,
      machine: machineB,
      initialData: null,
    });

    // Resolve machine A's stale refresh with a different label
    resolveRefresh({
      type: "rpc_response",
      payload: {
        ok: true,
        accounts: [
          {
            ...sampleAccountsData.clis[0].accounts[0],
            label: "Stale Machine A Account",
          },
        ],
      },
    });
    await new Promise((r) => setTimeout(r, 0));

    stateHook.cursor = 0;
    const htmlB = renderToStaticMarkup(
      AccountsSettingsSection({
        ...propsA,
        machine: machineB,
        initialData: null,
      })
    );
    expect(htmlB).not.toContain("Stale Machine A Account");
    expect(htmlB).not.toContain("Refreshed 1 Codex account(s).");
  });

  it("sends force: true when deleting an account matched via active_account_id even if acc.active is false", async () => {
    const client = makeClient();
    const vault = makeVault(true);
    const activeByIdData: ListCLIAccountsResponse = {
      ...sampleAccountsData,
      clis: [
        {
          ...sampleAccountsData.clis[0],
          active_account_id: "codex-1",
          accounts: [
            {
              ...sampleAccountsData.clis[0].accounts[0],
              active: false,
            },
          ],
        },
      ],
    };
    const props = {
      client,
      vault,
      machine: controlMachine,
      onRequestUnlock: vi.fn(),
      initialData: activeByIdData,
    };

    stateHook.cursor = 0;
    const tree = AccountsSettingsSection(props);
    const deleteBtn = findElements(
      tree,
      (el) => el.type === "button" && el.props["aria-label"] === "Delete Primary Plus"
    )[0];
    (deleteBtn.props.onClick as () => void)();

    stateHook.cursor = 0;
    const confirmTree = AccountsSettingsSection(props);
    const confirmBtn = findElements(
      confirmTree,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Confirm Delete")
    )[0];
    (confirmBtn.props.onClick as () => void)();
    await vi.waitFor(() => {
      expect(client.deleteCLIAccount).toHaveBeenCalledTimes(1);
    });
    await new Promise((r) => setTimeout(r, 0));

    expect(vault.signWriteEnvelope).toHaveBeenCalledWith("m-mac", ActionDeleteCLIAccount, {
      cli: "codex",
      account_id: "codex-1",
      force: true,
    });
  });
});
