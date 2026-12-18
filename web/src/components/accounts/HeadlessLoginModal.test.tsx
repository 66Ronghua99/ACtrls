import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  ActionCancelCLILogin,
  ActionStartCLILogin,
  ActionSubmitCLILoginCode,
  EventCLILoginUpdated,
  type CLILoginFlowView,
  type HydraClient,
  type VaultKeyManager,
  type WireFrame,
} from "@hydra/protocol";
import {
  HeadlessLoginModal,
  extractLoginUpdatedFlow,
  isSafeHttpUrl,
  isTerminalLoginState,
} from "./HeadlessLoginModal.js";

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

function makeClient(overrides?: Partial<HydraClient>) {
  let listener: ((frame: WireFrame) => void) | null = null;
  const client = {
    startCLILogin: vi.fn(),
    submitCLILoginCode: vi.fn(),
    cancelCLILogin: vi.fn().mockResolvedValue({ type: "rpc_response", payload: {} }),
    getCLILoginStatus: vi.fn().mockResolvedValue({ type: "rpc_response", payload: {} }),
    subscribeEvent: vi.fn((cb: (frame: WireFrame) => void) => {
      listener = cb;
      return () => {
        listener = null;
      };
    }),
    ...overrides,
  } as unknown as HydraClient & {
    startCLILogin: ReturnType<typeof vi.fn>;
    submitCLILoginCode: ReturnType<typeof vi.fn>;
    cancelCLILogin: ReturnType<typeof vi.fn>;
    getCLILoginStatus: ReturnType<typeof vi.fn>;
    subscribeEvent: ReturnType<typeof vi.fn>;
  };
  return { client, emit: (frame: WireFrame) => listener?.(frame) };
}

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

describe("HeadlessLoginModal", () => {
  afterEach(() => {
    stateHook.slots = [];
    stateHook.cursor = 0;
    stateHook.effects = [];
  });

  it("validates safe HTTP(S) URLs, terminal states, and login_updated events", () => {
    expect(isSafeHttpUrl("https://auth.openai.com/codex/device")).toBe(true);
    expect(isSafeHttpUrl("http://localhost:8080/callback")).toBe(true);
    expect(isSafeHttpUrl("javascript:alert(1)")).toBe(false);
    expect(isSafeHttpUrl("data:text/html,hi")).toBe(false);
    expect(isSafeHttpUrl("")).toBe(false);

    expect(isTerminalLoginState("succeeded")).toBe(true);
    expect(isTerminalLoginState("failed")).toBe(true);
    expect(isTerminalLoginState("cancelled")).toBe(true);
    expect(isTerminalLoginState("expired")).toBe(true);
    expect(isTerminalLoginState("awaiting_user")).toBe(false);

    const flow: CLILoginFlowView = {
      flow_id: "flow-1",
      cli: "codex",
      label: "Work",
      mode: "device_auth",
      state: "succeeded",
      created_at: 1,
      expires_at: 2,
      updated_at: 2,
    };
    expect(
      extractLoginUpdatedFlow(
        {
          type: "event",
          action: EventCLILoginUpdated,
          payload: { machine_id: "m-1", flow },
        },
        "m-1",
        "flow-1"
      )
    ).toEqual(flow);
    expect(
      extractLoginUpdatedFlow(
        {
          type: "event",
          action: EventCLILoginUpdated,
          payload: { machine_id: "m-other", flow },
        },
        "m-1",
        "flow-1"
      )
    ).toBeNull();
  });

  it("prompts vault unlock before starting login when vault is locked", async () => {
    const { client } = makeClient();
    const vault = makeVault(false);
    const onRequestUnlock = vi.fn();

    stateHook.cursor = 0;
    const tree = HeadlessLoginModal({
      client,
      vault,
      machineId: "m-1",
      cli: "codex",
      onRequestUnlock,
      onClose: vi.fn(),
    });

    const startBtn = findElements(
      tree,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Start Login")
    )[0];
    expect(startBtn).toBeDefined();
    await (startBtn.props.onClick as () => Promise<void>)();

    expect(onRequestUnlock).toHaveBeenCalledTimes(1);
    expect(client.startCLILogin).not.toHaveBeenCalled();
  });

  it("renders Codex device_auth verification URL and one-time user_code, and reacts to login_updated", async () => {
    const deviceFlow: CLILoginFlowView = {
      flow_id: "flow-codex-1",
      cli: "codex",
      label: "Work Plus",
      mode: "device_auth",
      state: "awaiting_user",
      auth_url: "https://auth.openai.com/codex/device",
      user_code: "ABCD-1234",
      message: "Enter the code in your browser",
      created_at: 1700000000,
      expires_at: 1700000600,
      updated_at: 1700000001,
    };
    const { client, emit } = makeClient({
      startCLILogin: vi.fn().mockResolvedValue({
        type: "rpc_response",
        payload: { flow: deviceFlow },
      }),
    });
    const vault = makeVault(true);
    const onCompleted = vi.fn();
    const props = {
      client,
      vault,
      machineId: "m-1",
      cli: "codex" as const,
      onRequestUnlock: vi.fn(),
      onCompleted,
      onClose: vi.fn(),
    };

    stateHook.cursor = 0;
    const initialTree = HeadlessLoginModal(props);
    const startBtn = findElements(
      initialTree,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Start Login")
    )[0];
    (startBtn.props.onClick as () => void)();
    await vi.waitFor(() => {
      expect(client.startCLILogin).toHaveBeenCalledTimes(1);
    });
    await new Promise((r) => setTimeout(r, 0));

    expect(vault.signWriteEnvelope).toHaveBeenCalledWith(
      "m-1",
      ActionStartCLILogin,
      expect.objectContaining({ cli: "codex", activate_on_success: true })
    );

    stateHook.cursor = 0;
    const activeTree = HeadlessLoginModal(props);
    const html = renderToStaticMarkup(activeTree);
    expect(html).toContain("https://auth.openai.com/codex/device");
    expect(html).toContain("ABCD-1234");
    expect(html).toContain("Copy Code");

    // Run effects to subscribe to cli_account.login_updated
    const cleanups: Array<() => void> = [];
    for (const eff of stateHook.effects.splice(0)) {
      const cleanup = eff();
      if (typeof cleanup === "function") cleanups.push(cleanup);
    }

    // Emit succeeded event
    emit({
      type: "event",
      action: EventCLILoginUpdated,
      payload: {
        machine_id: "m-1",
        flow: { ...deviceFlow, state: "succeeded", account_id: "acc-1" },
      },
    });
    expect(onCompleted).toHaveBeenCalledTimes(1);

    stateHook.cursor = 0;
    const doneHtml = renderToStaticMarkup(HeadlessLoginModal(props));
    expect(doneHtml).toContain("Account Connected");

    for (const c of cleanups) c();
  });

  it("renders Antigravity url_code flow and submits signed authorization code", async () => {
    const agyFlow: CLILoginFlowView = {
      flow_id: "flow-agy-1",
      cli: "agy",
      label: "Ultra",
      mode: "url_code",
      state: "awaiting_user",
      auth_url: "https://accounts.google.com/o/oauth2/v2/auth?client_id=test",
      needs_code_input: true,
      created_at: 1700000000,
      expires_at: 1700000600,
      updated_at: 1700000001,
    };
    const { client } = makeClient({
      submitCLILoginCode: vi.fn().mockResolvedValue({
        type: "rpc_response",
        payload: { flow: { ...agyFlow, state: "succeeded", account_id: "agy-acc-1" } },
      }),
    });
    const vault = makeVault(true);
    const onCompleted = vi.fn();
    const props = {
      client,
      vault,
      machineId: "m-1",
      cli: "agy" as const,
      initialFlow: agyFlow,
      onRequestUnlock: vi.fn(),
      onCompleted,
      onClose: vi.fn(),
    };

    stateHook.cursor = 0;
    const tree1 = HeadlessLoginModal(props);
    const html1 = renderToStaticMarkup(tree1);
    expect(html1).toContain("accounts.google.com/o/oauth2/v2/auth");
    expect(html1).toContain("Paste Authorization Code");

    const codeInput = findElements(
      tree1,
      (el) => el.type === "input" && el.props.id === "hydra-oauth-code-input"
    )[0];
    expect(codeInput).toBeDefined();
    (codeInput.props.onChange as (e: { target: { value: string } }) => void)({
      target: { value: "4/0AbCD-auth-code" },
    });

    stateHook.cursor = 0;
    const tree2 = HeadlessLoginModal(props);
    const submitBtn = findElements(
      tree2,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Submit Code")
    )[0];
    (submitBtn.props.onClick as () => void)();
    await vi.waitFor(() => {
      expect(onCompleted).toHaveBeenCalledTimes(1);
    });

    expect(vault.signWriteEnvelope).toHaveBeenCalledWith("m-1", ActionSubmitCLILoginCode, {
      flow_id: "flow-agy-1",
      code: "4/0AbCD-auth-code",
    });
    expect(client.submitCLILoginCode).toHaveBeenCalledTimes(1);
  });

  it("cancels an active login flow via signed cancelCLILogin when clicking Cancel", async () => {
    const activeFlow: CLILoginFlowView = {
      flow_id: "flow-cancel-1",
      cli: "codex",
      label: "",
      mode: "device_auth",
      state: "awaiting_user",
      auth_url: "https://auth.openai.com/codex/device",
      user_code: "WXYZ-9999",
      created_at: 1700000000,
      expires_at: 1700000600,
      updated_at: 1700000001,
    };
    const { client } = makeClient();
    const vault = makeVault(true);
    const onClose = vi.fn();

    stateHook.cursor = 0;
    const tree = HeadlessLoginModal({
      client,
      vault,
      machineId: "m-1",
      cli: "codex",
      initialFlow: activeFlow,
      onRequestUnlock: vi.fn(),
      onClose,
    });

    const cancelBtn = findElements(
      tree,
      (el) => el.type === "button" && renderToStaticMarkup(el).includes("Cancel")
    )[0];
    (cancelBtn.props.onClick as () => void)();
    await vi.waitFor(() => {
      expect(onClose).toHaveBeenCalledTimes(1);
    });

    expect(vault.signWriteEnvelope).toHaveBeenCalledWith("m-1", ActionCancelCLILogin, {
      flow_id: "flow-cancel-1",
    });
    expect(client.cancelCLILogin).toHaveBeenCalledTimes(1);
  });

  it("does not intercept Escape when another [role=dialog] (such as VaultUnlockModal) is on top", () => {
    const keydownListeners: Array<(ev: KeyboardEvent) => void> = [];
    const mockModalEl = { id: "headless-login" };
    const mockVaultModalEl = { id: "vault-unlock" };

    const prevWindow = globalThis.window;
    const prevDocument = globalThis.document;
    let dialogs: unknown[] = [mockModalEl, mockVaultModalEl];

    Object.defineProperty(globalThis, "window", {
      configurable: true,
      value: {
        addEventListener: vi.fn((type: string, fn: (ev: KeyboardEvent) => void) => {
          if (type === "keydown") keydownListeners.push(fn);
        }),
        removeEventListener: vi.fn(),
      },
    });
    Object.defineProperty(globalThis, "document", {
      configurable: true,
      value: {
        querySelectorAll: vi.fn(() => dialogs),
      },
    });

    try {
      const { client } = makeClient();
      const onClose = vi.fn();

      stateHook.cursor = 0;
      const tree = HeadlessLoginModal({
        client,
        vault: makeVault(false),
        machineId: "m-1",
        cli: "codex",
        onRequestUnlock: vi.fn(),
        onClose,
      });

      // Attach the rendered ref to our mock modal DOM element
      const modalRef = (tree.props as { ref?: { current: unknown } }).ref;
      expect(modalRef).toBeDefined();
      modalRef!.current = mockModalEl;

      const cleanups: Array<() => void> = [];
      for (const eff of stateHook.effects.splice(0)) {
        const c = eff();
        if (typeof c === "function") cleanups.push(c);
      }
      expect(keydownListeners.length).toBe(1);

      // Escape while VaultUnlockModal is on top -> must NOT preventDefault, stopPropagation, or close
      const evTop = {
        key: "Escape",
        preventDefault: vi.fn(),
        stopPropagation: vi.fn(),
      } as unknown as KeyboardEvent;
      keydownListeners[0](evTop);
      expect(evTop.preventDefault).not.toHaveBeenCalled();
      expect(evTop.stopPropagation).not.toHaveBeenCalled();
      expect(onClose).not.toHaveBeenCalled();

      // Once VaultUnlockModal closes and HeadlessLoginModal is topmost -> Escape closes it
      dialogs = [mockModalEl];
      const evSelf = {
        key: "Escape",
        preventDefault: vi.fn(),
        stopPropagation: vi.fn(),
      } as unknown as KeyboardEvent;
      keydownListeners[0](evSelf);
      expect(evSelf.preventDefault).toHaveBeenCalledTimes(1);
      expect(evSelf.stopPropagation).toHaveBeenCalledTimes(1);
      expect(onClose).toHaveBeenCalledTimes(1);

      for (const c of cleanups) c();
    } finally {
      Object.defineProperty(globalThis, "window", { configurable: true, value: prevWindow });
      Object.defineProperty(globalThis, "document", { configurable: true, value: prevDocument });
    }
  });

  it("does not allow an older getCLILoginStatus poll response to regress flow state", async () => {
    vi.useFakeTimers();
    try {
      const newerFlow: CLILoginFlowView = {
        flow_id: "flow-poll-1",
        cli: "agy",
        label: "Ultra",
        mode: "url_code",
        state: "verifying",
        auth_url: "https://accounts.google.com/o/oauth2/v2/auth?client_id=test",
        needs_code_input: true,
        created_at: 1700000000,
        expires_at: 1700000600,
        updated_at: 1700000020,
      };
      const olderFlow: CLILoginFlowView = {
        ...newerFlow,
        state: "awaiting_user",
        updated_at: 1700000010,
      };
      const { client } = makeClient({
        getCLILoginStatus: vi.fn().mockResolvedValue({
          type: "rpc_response",
          payload: { flow: olderFlow },
        }),
      });
      const props = {
        client,
        vault: makeVault(true),
        machineId: "m-1",
        cli: "agy" as const,
        initialFlow: newerFlow,
        onRequestUnlock: vi.fn(),
        onClose: vi.fn(),
      };

      stateHook.cursor = 0;
      HeadlessLoginModal(props);
      const cleanups: Array<() => void> = [];
      for (const eff of stateHook.effects.splice(0)) {
        const c = eff();
        if (typeof c === "function") cleanups.push(c);
      }

      await vi.advanceTimersByTimeAsync(3100);
      expect(client.getCLILoginStatus).toHaveBeenCalledTimes(1);

      stateHook.cursor = 0;
      const html = renderToStaticMarkup(HeadlessLoginModal(props));
      expect(html).toContain("Verifying authorization...");
      expect(html).not.toContain("Waiting for browser authorization...");

      for (const c of cleanups) c();
    } finally {
      vi.useRealTimers();
    }
  });
});
