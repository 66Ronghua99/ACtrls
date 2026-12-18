import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  ActionSwitchCLIAccount,
  type CLIAccountCLIStatus,
  type HydraClient,
  type MachineInfo,
  type VaultKeyManager,
} from "@hydra/protocol";
import {
  NewSessionAccountBar,
  formatAccountOptionLabel,
  isAccountManagedCLI,
} from "./NewSessionAccountBar.js";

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

const onlineMachine: MachineInfo = {
  machine_id: "m-linux",
  name: "Linux Box",
  os: "linux",
  mode: "control",
  online: true,
  last_seen_at: 1700000000,
};

const sampleCLIStatus: CLIAccountCLIStatus = {
  cli: "codex",
  supported: true,
  storage_backend: "linux_file",
  active_account_id: "acc-1",
  accounts: [
    {
      account_id: "acc-1",
      cli: "codex",
      label: "Work Plus",
      email: "work@example.com",
      tier: "plus",
      storage_format: "file",
      active: true,
      keepalive_enabled: true,
      status: "valid",
      quota: {
        updated_at: 1700000000,
        groups: [
          {
            name: "Codex",
            buckets: [
              { id: "b1", name: "5h", window: "5h", remaining_fraction: 0.76 },
              { id: "b2", name: "Weekly", window: "weekly", remaining_fraction: 0.79 },
            ],
          },
        ],
      },
    },
    {
      account_id: "acc-2",
      cli: "codex",
      label: "Team Backup",
      email: "team@example.com",
      tier: "team",
      storage_format: "file",
      active: false,
      keepalive_enabled: false,
      status: "valid",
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

describe("NewSessionAccountBar", () => {
  afterEach(() => {
    stateHook.slots = [];
    stateHook.cursor = 0;
    stateHook.effects = [];
  });

  it("only enables for codex and agy and formats option labels cleanly", () => {
    expect(isAccountManagedCLI("codex")).toBe(true);
    expect(isAccountManagedCLI("agy")).toBe(true);
    expect(isAccountManagedCLI("omp")).toBe(false);
    expect(isAccountManagedCLI("kimi-code")).toBe(false);

    expect(formatAccountOptionLabel(sampleCLIStatus.accounts[0])).toBe(
      "Work Plus (work@example.com · plus)"
    );
  });

  it("renders null for non-account CLIs like omp", () => {
    const client = {
      listCLIAccounts: vi.fn(),
      subscribeEvent: vi.fn(() => () => {}),
    } as unknown as HydraClient;
    stateHook.cursor = 0;
    const node = NewSessionAccountBar({
      client,
      vault: makeVault(),
      machine: onlineMachine,
      agent: "omp",
      onRequestUnlock: vi.fn(),
      onAccountSwitched: vi.fn(),
    });
    expect(node).toBeNull();
  });

  it("renders active account, tier, compact quota badges, and triggers catalog refresh when runtime_recycled is true", async () => {
    const client = {
      listCLIAccounts: vi.fn(),
      switchCLIAccount: vi.fn().mockResolvedValue({
        type: "rpc_response",
        payload: {
          ok: true,
          account: { ...sampleCLIStatus.accounts[1], active: true },
          runtime_recycled: true,
        },
      }),
      subscribeEvent: vi.fn(() => () => {}),
    } as unknown as HydraClient & { switchCLIAccount: ReturnType<typeof vi.fn> };
    const vault = makeVault(true);
    const onAccountSwitched = vi.fn();

    const props = {
      client,
      vault,
      machine: onlineMachine,
      agent: "codex",
      initialStatus: sampleCLIStatus,
      onRequestUnlock: vi.fn(),
      onAccountSwitched,
    };

    stateHook.cursor = 0;
    const tree = NewSessionAccountBar(props);
    const html = renderToStaticMarkup(tree);
    expect(html).toContain('data-testid="new-session-account-bar"');
    expect(html).toContain("Work Plus");
    expect(html).toContain("plus");
    expect(html).toContain("5h");
    expect(html).toContain("76%");
    expect(html).toContain("7d");
    expect(html).toContain("79%");

    const selectEl = findElements(tree, (el) => el.type === "select")[0];
    expect(selectEl).toBeDefined();
    (selectEl.props.onChange as (e: { target: { value: string } }) => void)({
      target: { value: "acc-2" },
    });
    await vi.waitFor(() => {
      expect(onAccountSwitched).toHaveBeenCalledTimes(1);
    });

    expect(vault.signWriteEnvelope).toHaveBeenCalledWith("m-linux", ActionSwitchCLIAccount, {
      cli: "codex",
      account_id: "acc-2",
    });
    expect(client.switchCLIAccount).toHaveBeenCalledTimes(1);
  });

  it("displays deferred-until-idle notice without recycling when deferred_until_idle is true", async () => {
    const client = {
      listCLIAccounts: vi.fn(),
      switchCLIAccount: vi.fn().mockResolvedValue({
        type: "rpc_response",
        payload: {
          ok: true,
          account: { ...sampleCLIStatus.accounts[1], active: true },
          runtime_recycled: false,
          deferred_until_idle: true,
          active_turns: 1,
          notice: "Account saved; active turn unaffected, takes effect once idle",
        },
      }),
      subscribeEvent: vi.fn(() => () => {}),
    } as unknown as HydraClient;
    const onAccountSwitched = vi.fn();

    const props = {
      client,
      vault: makeVault(true),
      machine: onlineMachine,
      agent: "codex",
      initialStatus: sampleCLIStatus,
      onRequestUnlock: vi.fn(),
      onAccountSwitched,
    };

    stateHook.cursor = 0;
    const tree = NewSessionAccountBar(props);
    const selectEl = findElements(tree, (el) => el.type === "select")[0];
    (selectEl.props.onChange as (e: { target: { value: string } }) => void)({
      target: { value: "acc-2" },
    });
    await vi.waitFor(() => {
      expect(client.switchCLIAccount).toHaveBeenCalledTimes(1);
    });
    await new Promise((r) => setTimeout(r, 0));

    expect(onAccountSwitched).not.toHaveBeenCalled();

    stateHook.cursor = 0;
    const updatedHtml = renderToStaticMarkup(NewSessionAccountBar(props));
    expect(updatedHtml).toContain('data-testid="account-switch-notice"');
    expect(updatedHtml).toContain("Account saved; active turn unaffected, takes effect once idle");
  });

  it("hides gracefully when older agent-server returns ERR_BAD_REQUEST unknown action", async () => {
    const client = {
      listCLIAccounts: vi.fn().mockResolvedValue({
        type: "rpc_response",
        error: { code: "ERR_BAD_REQUEST", message: "unknown action: list_cli_accounts" },
      }),
      subscribeEvent: vi.fn(() => () => {}),
    } as unknown as HydraClient;

    const props = {
      client,
      vault: makeVault(true),
      machine: onlineMachine,
      agent: "codex",
      onRequestUnlock: vi.fn(),
      onAccountSwitched: vi.fn(),
    };

    stateHook.cursor = 0;
    NewSessionAccountBar(props);
    for (const eff of stateHook.effects.splice(0)) {
      eff();
    }
    await vi.waitFor(() => {
      expect(client.listCLIAccounts).toHaveBeenCalledTimes(1);
    });

    stateHook.cursor = 0;
    const afterTree = NewSessionAccountBar(props);
    expect(afterTree).toBeNull();
  });

  it("ignores stale switchCLIAccount response after agent changes mid-switch", async () => {
    let resolveSwitch!: (value: unknown) => void;
    const switchPromise = new Promise((resolve) => {
      resolveSwitch = resolve;
    });
    const client = {
      listCLIAccounts: vi.fn(),
      switchCLIAccount: vi.fn().mockReturnValue(switchPromise),
      subscribeEvent: vi.fn(() => () => {}),
    } as unknown as HydraClient & { switchCLIAccount: ReturnType<typeof vi.fn> };
    const onAccountSwitched = vi.fn();

    const codexProps = {
      client,
      vault: makeVault(true),
      machine: onlineMachine,
      agent: "codex",
      initialStatus: sampleCLIStatus,
      onRequestUnlock: vi.fn(),
      onAccountSwitched,
    };

    stateHook.cursor = 0;
    const tree1 = NewSessionAccountBar(codexProps);
    const selectEl = findElements(tree1, (el) => el.type === "select")[0];
    (selectEl.props.onChange as (e: { target: { value: string } }) => void)({
      target: { value: "acc-2" },
    });
    await vi.waitFor(() => {
      expect(client.switchCLIAccount).toHaveBeenCalledTimes(1);
    });

    // Switch CLI to agy before codex switch completes
    const agyProps = { ...codexProps, agent: "agy" };
    stateHook.cursor = 0;
    NewSessionAccountBar(agyProps);

    resolveSwitch({
      type: "rpc_response",
      payload: {
        ok: true,
        account: { ...sampleCLIStatus.accounts[1], active: true },
        runtime_recycled: true,
        notice: "Stale codex switch notice",
      },
    });
    await new Promise((r) => setTimeout(r, 0));

    expect(onAccountSwitched).not.toHaveBeenCalled();
    stateHook.cursor = 0;
    const html = renderToStaticMarkup(NewSessionAccountBar(agyProps));
    expect(html).not.toContain("Stale codex switch notice");
  });

  it("reloads accounts and invokes onAccountSwitched when inline HeadlessLoginModal completes", async () => {
    const client = {
      listCLIAccounts: vi.fn().mockResolvedValue({
        type: "rpc_response",
        payload: {
          machine_id: "m-linux",
          enabled: true,
          allow_remote_login: true,
          keepalive_interval_sec: 1800,
          clis: [sampleCLIStatus],
        },
      }),
      subscribeEvent: vi.fn(() => () => {}),
    } as unknown as HydraClient & { listCLIAccounts: ReturnType<typeof vi.fn> };
    const onAccountSwitched = vi.fn();

    const props = {
      client,
      vault: makeVault(true),
      machine: onlineMachine,
      agent: "codex",
      initialStatus: sampleCLIStatus,
      onRequestUnlock: vi.fn(),
      onAccountSwitched,
    };

    stateHook.cursor = 0;
    const tree = NewSessionAccountBar(props);
    const loginBtn = findElements(
      tree,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Login")
    )[0];
    expect(loginBtn).toBeDefined();
    (loginBtn.props.onClick as () => void)();

    stateHook.cursor = 0;
    const treeWithModal = NewSessionAccountBar(props);
    const modalEl = findElements(
      treeWithModal,
      (el) => typeof el.type === "function" && el.props.cli === "codex"
    )[0];
    expect(modalEl).toBeDefined();

    (modalEl.props.onCompleted as () => void)();
    await vi.waitFor(() => {
      expect(client.listCLIAccounts).toHaveBeenCalledWith("m-linux", { cli: "codex" });
    });
    expect(onAccountSwitched).toHaveBeenCalledTimes(1);
  });
});
