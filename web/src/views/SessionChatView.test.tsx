import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type {
  HydraClient,
  QueuedPromptView,
  SessionSummary,
  VaultKeyManager,
} from "@hydra/protocol";
import {
  COMPOSER_TEXTAREA_MAX_HEIGHT,
  OptimisticUserMessageBubble,
  SMOOTH_SCROLL_LOCK_MS,
  SessionChatView,
  reconcileChatBottomScrollState,
  syncComposerTextareaSize,
} from "./SessionChatView.js";
import { SessionAlertBanners } from "../components/SessionAlertBanners.js";
import { QueuedPromptsDock } from "../components/QueuedPromptsDock.js";

const mockClient = {
  rpc: async () => ({ type: "rpc_response", payload: {} }),
  subscribeEvent: () => () => {},
} as unknown as HydraClient;

const mockVault = {
  isUnlocked: () => true,
  signWriteEnvelope: async () => ({}),
} as unknown as VaultKeyManager;

function makeSession(overrides: Partial<SessionSummary>): SessionSummary {
  const now = Math.floor(Date.now() / 1000);
  return {
    machine_id: "m-1",
    agent_type: "agy",
    project_id: "p-1",
    project_name: "Hydra",
    project_path: "/tmp/Hydra",
    is_git_repo: true,
    session_id: "sess-1",
    title: "Fix network stall",
    status: "idle",
    control_mode: "native",
    last_content_seq: 1,
    last_read_seq: 1,
    has_unread: false,
    watched: false,
    last_completed_at: now,
    ...overrides,
  };
}

describe("SessionChatView error, retrying, and stall alerts", () => {
  it("renders prominent terminal error banner with sanitized detail and recovery actions", () => {
    const now = Math.floor(Date.now() / 1000);
    const html = renderToStaticMarkup(
      <SessionChatView
        client={mockClient}
        vault={mockVault}
        session={makeSession({
          status: "error",
          last_error: "API error (attempt 8/8): Post https://api.example.com: EOF",
          last_error_at: now - 120,
        })}
        pinnedSessions={[]}
        onBack={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onRequestUnlock={() => {}}
        onSessionChanged={() => {}}
      />
    );
    expect(html).toContain('data-testid="session-error-banner"');
    expect(html).toContain('role="alert"');
    expect(html).toContain("Agent interrupted");
    expect(html).toContain("API error (attempt 8/8): Post https://api.example.com: EOF");
    expect(html).toContain("Continue");
    expect(html).toContain('data-testid="session-dismiss-error-button"');
    expect(html).toContain("Dismiss");

    const busyBannerHtml = renderToStaticMarkup(
      <SessionAlertBanners
        showTerminalError={true}
        errorMessage="API error"
        onContinue={() => {}}
        onDismissError={() => {}}
        dismissBusy={true}
        hasPendingInteractions={false}
        liveActivity={null}
        stallState={{ level: "none", silentSec: 0 }}
        abortBusy={false}
        onAbort={() => {}}
      />
    );
    expect(busyBannerHtml).toContain('data-testid="session-dismiss-error-button"');
    expect(busyBannerHtml).toContain("disabled");
    expect(busyBannerHtml).toContain("Dismissing...");
  });

  it("renders warning silence-stall banner at >=60s and escalates to danger critical at >=180s with Stop action", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-01-01T00:10:00.000Z"));
    try {
      const now = Math.floor(Date.now() / 1000);

      const warnHtml = renderToStaticMarkup(
        <SessionChatView
          client={mockClient}
          vault={mockVault}
          session={makeSession({
            status: "running",
            running_since: now - 75,
            last_activity_at: now - 75,
          })}
          pinnedSessions={[]}
          onBack={() => {}}
          onSelectSession={() => {}}
          onTogglePin={() => {}}
          onRequestUnlock={() => {}}
          onSessionChanged={() => {}}
        />
      );
      expect(warnHtml).toContain('data-testid="session-stall-banner"');
      expect(warnHtml).toContain("No activity for 1m 15s");
      expect(warnHtml).toContain("border-warning-line");
      expect(warnHtml).toContain("Stop");

      const criticalHtml = renderToStaticMarkup(
        <SessionChatView
          client={mockClient}
          vault={mockVault}
          session={makeSession({
            status: "running",
            running_since: now - 200,
            last_activity_at: now - 200,
          })}
          pinnedSessions={[]}
          onBack={() => {}}
          onSelectSession={() => {}}
          onTogglePin={() => {}}
          onRequestUnlock={() => {}}
          onSessionChanged={() => {}}
        />
      );
      expect(criticalHtml).toContain('data-testid="session-stall-banner"');
      expect(criticalHtml).toContain("No activity for 3m 20s");
      expect(criticalHtml).toContain("border-danger-line");
      expect(criticalHtml).toContain("Stop");
    } finally {
      vi.useRealTimers();
    }
  });

  it("renders warning retrying bar with Stop button when liveActivity phase is retrying", () => {
    const html = renderToStaticMarkup(
      <SessionAlertBanners
        showTerminalError={false}
        errorMessage=""
        onContinue={() => {}}
        onDismissError={() => {}}
        hasPendingInteractions={false}
        liveActivity={{
          phase: "retrying",
          label: "Retrying (attempt 3/8): unexpected EOF",
          updated_at: 1700000000,
        }}
        stallState={{ level: "none", silentSec: 0 }}
        abortBusy={false}
        onAbort={() => {}}
      />
    );
    expect(html).toContain('data-testid="session-retrying-banner"');
    expect(html).toContain("Retrying (attempt 3/8): unexpected EOF");
    expect(html).toContain("border-warning-line");
    expect(html).toContain("Stop");
  });

  it("renders Orca source badge alongside full native interactive composer", () => {
    const html = renderToStaticMarkup(
      <SessionChatView
        client={mockClient}
        vault={mockVault}
        session={makeSession({
          control_mode: "native",
          external_source: "orca",
          title: "Benchmark and Baseline Planning",
          status: "idle",
        })}
        pinnedSessions={[]}
        onBack={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onRequestUnlock={() => {}}
        onSessionChanged={() => {}}
      />
    );
    expect(html).toContain(">Orca<");
    expect(html).toContain('aria-label="Send"');
    expect(html).not.toContain('data-testid="readonly-fork-banner"');
  });

  it("renders width-stabilized header Stop button during active turns and hides it when idle", () => {
    const runningHtml = renderToStaticMarkup(
      <SessionChatView
        client={mockClient}
        vault={mockVault}
        session={makeSession({ status: "running" })}
        pinnedSessions={[]}
        onBack={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onRequestUnlock={() => {}}
        onSessionChanged={() => {}}
      />
    );
    expect(runningHtml).toContain('data-testid="session-stop-button"');
    expect(runningHtml).toContain("min-w-[64px]");
    expect(runningHtml).toContain("justify-center");
    expect(runningHtml).toContain(">Stop<");

    const idleHtml = renderToStaticMarkup(
      <SessionChatView
        client={mockClient}
        vault={mockVault}
        session={makeSession({ status: "idle" })}
        pinnedSessions={[]}
        onBack={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onRequestUnlock={() => {}}
        onSessionChanged={() => {}}
      />
    );
    expect(idleHtml).not.toContain('data-testid="session-stop-button"');

    // Retrying banner Stop button keeps a fixed minimum width across normal and abortBusy states.
    const bannerIdleHtml = renderToStaticMarkup(
      <SessionAlertBanners
        showTerminalError={false}
        errorMessage=""
        onContinue={() => {}}
        onDismissError={() => {}}
        hasPendingInteractions={false}
        liveActivity={{ phase: "retrying", label: "Retrying...", updated_at: 1700000000 }}
        stallState={{ level: "none", silentSec: 0 }}
        abortBusy={false}
        onAbort={() => {}}
      />
    );
    const bannerBusyHtml = renderToStaticMarkup(
      <SessionAlertBanners
        showTerminalError={false}
        errorMessage=""
        onContinue={() => {}}
        onDismissError={() => {}}
        hasPendingInteractions={false}
        liveActivity={{ phase: "retrying", label: "Retrying...", updated_at: 1700000000 }}
        stallState={{ level: "none", silentSec: 0 }}
        abortBusy={true}
        onAbort={() => {}}
      />
    );
    expect(bannerIdleHtml).toContain("min-w-[58px]");
    expect(bannerIdleHtml).toContain(">Stop<");
    expect(bannerBusyHtml).toContain("min-w-[58px]");
    expect(bannerBusyHtml).toContain("disabled");
    expect(bannerBusyHtml).toContain(">...<");
  });

  it("renders optimistic user bubble with disabled Back/Fork, remote origin, and no checkpoint badge", () => {
    const nativeHtml = renderToStaticMarkup(
      <OptimisticUserMessageBubble
        message={{
          id: "opt-1",
          sessionKey: "m-1:agy:sess-1",
          markdown: "fix issue #7\n\n[Image]",
          timestamp: Math.floor(Date.now() / 1000),
          baseUserCount: 1,
        }}
        projectPath="/tmp/Hydra"
        isNativeControl={true}
        isCopied={false}
        onCopy={() => {}}
        onOpenFileLink={() => {}}
      />
    );
    expect(nativeHtml).toContain('data-testid="optimistic-user-message"');
    expect(nativeHtml).toContain("fix issue #7");
    expect(nativeHtml).toContain("[Image]");
    expect(nativeHtml).toContain(">remote<");
    expect(nativeHtml).toContain("Wait for message to be recorded");
    expect(nativeHtml).toContain(">Back<");
    expect(nativeHtml).toContain(">Fork<");
    expect(nativeHtml).not.toContain("Workspace checkpoint recorded before this turn");
    // Both Back and Fork buttons must be disabled on optimistic bubbles.
    const disabledCount = (nativeHtml.match(/disabled=""/g) ?? []).length;
    expect(disabledCount).toBe(2);

    const nonNativeHtml = renderToStaticMarkup(
      <OptimisticUserMessageBubble
        message={{
          id: "opt-2",
          sessionKey: "m-1:codex:sess-2",
          markdown: "@src/app.ts#L10-L20",
          timestamp: Math.floor(Date.now() / 1000),
          baseUserCount: 0,
        }}
        projectPath="/tmp/Hydra"
        isNativeControl={false}
        isCopied={true}
        onCopy={() => {}}
        onOpenFileLink={() => {}}
      />
    );
    expect(nonNativeHtml).toContain("@src/app.ts#L10-L20");
    expect(nonNativeHtml).toContain(">Copied<");
    expect(nonNativeHtml).toContain(">Back<");
    expect(nonNativeHtml).not.toContain(">Fork<");
    expect((nonNativeHtml.match(/disabled=""/g) ?? []).length).toBe(1);
  });
});

describe("QueuedPromptsDock and SessionChatView busy composer UX", () => {
  const sampleQueue: QueuedPromptView[] = [
    {
      queue_id: "q-1",
      text: "Fix lint warnings and run the full test suite",
      preview: "Fix lint warnings and run the full test suite",
      image_count: 2,
      file_paths: ["web/src/App.tsx", "internal/protocol/types.go"],
      attachment_count: 4,
      created_at: 1796220400,
      state: "queued",
    },
    {
      queue_id: "q-2",
      text: "Update README documentation with screenshots",
      preview: "Update README documentation...",
      created_at: 1796220405,
      state: "queued",
    },
  ];

  it("hides QueuedPromptsDock completely when queue is empty", () => {
    const html = renderToStaticMarkup(
      <QueuedPromptsDock
        items={[]}
        paused={false}
        pauseReason=""
        isActiveTurn={true}
        onInsert={() => {}}
        onCancel={() => {}}
      />
    );
    expect(html).toBe("");
  });

  it("renders FIFO queued items, attachment badges, and active Insert/Cancel controls", () => {
    const html = renderToStaticMarkup(
      <QueuedPromptsDock
        items={sampleQueue}
        paused={false}
        pauseReason=""
        isActiveTurn={true}
        onInsert={() => {}}
        onCancel={() => {}}
      />
    );
    expect(html).toContain('data-testid="queued-prompts-dock"');
    expect(html).toContain("Queued (2)");
    expect(html).not.toContain('data-testid="queued-prompts-paused-banner"');
    expect(html).toContain("#1");
    expect(html).toContain("#2");
    expect(html).toContain("Fix lint warnings and run the full test suite");
    expect(html).toContain('title="Update README documentation with screenshots"');
    expect(html).toContain("2 images");
    expect(html).toContain("@web/src/App.tsx");
    expect(html).toContain("@internal/protocol/types.go");
    expect(html).toContain('data-testid="queued-prompt-insert-q-1"');
    expect(html).toContain('data-testid="queued-prompt-cancel-q-1"');
    expect(html).toContain('data-testid="queued-prompt-insert-q-2"');
    expect(html).toContain('data-testid="queued-prompt-cancel-q-2"');
    expect(html).toContain("Stop current turn and send this message immediately");
    expect(html).toContain('aria-label="Cancel queued message"');
    expect(html).toContain(">Insert<");
    expect(html).not.toContain('disabled=""');
  });

  it("renders amber paused banner with reason and Send now label when idle and paused", () => {
    const html = renderToStaticMarkup(
      <QueuedPromptsDock
        items={[{ ...sampleQueue[0], state: "paused" }]}
        paused={true}
        pauseReason="turn_aborted"
        isActiveTurn={false}
        onInsert={() => {}}
        onCancel={() => {}}
      />
    );
    expect(html).toContain('data-testid="queued-prompts-paused-banner"');
    expect(html).toContain("border-warning-line");
    expect(html).toContain("bg-warning-subtle");
    expect(html).toContain("Queue paused: Previous turn stopped");
    expect(html).toContain(">Send now<");
    expect(html).not.toContain(">Insert<");
  });

  it("shows Sending... and disables actions for dispatching items, busyIds, and read-only/offline machines", () => {
    const dispatchingHtml = renderToStaticMarkup(
      <QueuedPromptsDock
        items={[
          { ...sampleQueue[0], state: "dispatching" },
          sampleQueue[1],
        ]}
        paused={false}
        isActiveTurn={true}
        busyIds={new Set(["q-2"])}
        onInsert={() => {}}
        onCancel={() => {}}
      />
    );
    expect(dispatchingHtml).toContain('data-testid="queued-prompt-dispatching-q-1"');
    expect(dispatchingHtml).toContain('<span class="sr-only sm:not-sr-only">Sending...</span>');
    expect(dispatchingHtml).toContain("px-1.5 sm:px-2");
    // Both q-1 (dispatching) and q-2 (in busyIds) have Insert & Cancel disabled -> 4 disabled buttons.
    expect((dispatchingHtml.match(/disabled=""/g) ?? []).length).toBe(4);

    const readonlyHtml = renderToStaticMarkup(
      <QueuedPromptsDock
        items={[sampleQueue[0]]}
        paused={false}
        isActiveTurn={true}
        disabled={true}
        disabledReason="Machine is in read-only mode"
        onInsert={() => {}}
        onCancel={() => {}}
      />
    );
    expect((readonlyHtml.match(/disabled=""/g) ?? []).length).toBe(2);
    expect(readonlyHtml).toContain("Machine is in read-only mode");
  });

  it("renders queue follow-up composer hint while busy on native sessions, and keeps Send on local_tmux", () => {
    const busyNativeHtml = renderToStaticMarkup(
      <SessionChatView
        client={mockClient}
        vault={mockVault}
        session={makeSession({ status: "running", control_mode: "native" })}
        pinnedSessions={[]}
        onBack={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onRequestUnlock={() => {}}
        onSessionChanged={() => {}}
      />
    );
    expect(busyNativeHtml).toContain(
      'placeholder="Queue a follow-up message... (Enter to queue · Shift+Enter for newline)"'
    );
    expect(busyNativeHtml).toContain('aria-label="Queue"');
    expect(busyNativeHtml).toContain('title="Queue message (auto-sends after current turn)"');
    expect(busyNativeHtml).toContain('<span class="hidden sm:inline">Queue</span>');
    expect(busyNativeHtml).toContain("w-11 sm:w-auto sm:px-3");
    expect(busyNativeHtml).toContain("h-11 w-8 sm:w-9");

    const busyTmuxHtml = renderToStaticMarkup(
      <SessionChatView
        client={mockClient}
        vault={mockVault}
        session={makeSession({ status: "running", control_mode: "local_tmux", pane_id: "%1" })}
        pinnedSessions={[]}
        onBack={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onRequestUnlock={() => {}}
        onSessionChanged={() => {}}
      />
    );
    expect(busyTmuxHtml).toContain('aria-label="Send"');
    expect(busyTmuxHtml).not.toContain("Queue a follow-up message...");
    expect(busyTmuxHtml).toContain("Enter to send · Shift+Enter for newline");

    const readonlyMachineHtml = renderToStaticMarkup(
      <SessionChatView
        client={mockClient}
        vault={mockVault}
        session={makeSession({ status: "running", control_mode: "native" })}
        machine={{
          machine_id: "m-1",
          name: "devbox",
          os: "linux",
          mode: "readonly",
          online: true,
          last_seen_at: Math.floor(Date.now() / 1000),
        }}
        pinnedSessions={[]}
        onBack={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onRequestUnlock={() => {}}
        onSessionChanged={() => {}}
      />
    );
    expect(readonlyMachineHtml).toContain('title="Machine is in read-only mode"');
    expect(readonlyMachineHtml).toContain("min-w-0");
  });
});

describe("SessionChatView composer textarea sizing and scrollbar containment", () => {
  it("hides vertical scrollbar until content exceeds max height and resets cleanly", () => {
    const style = { height: "", overflowY: "" } as CSSStyleDeclaration;
    const fakeEl = { style, scrollHeight: 39 };

    // Single-line / empty input: grows to content height with overflowY hidden.
    expect(syncComposerTextareaSize(fakeEl)).toEqual({ height: 39, overflowing: false });
    expect(style.height).toBe("39px");
    expect(style.overflowY).toBe("hidden");

    // Multi-line within 4-line cap: still no vertical scrollbar.
    fakeEl.scrollHeight = COMPOSER_TEXTAREA_MAX_HEIGHT;
    expect(syncComposerTextareaSize(fakeEl)).toEqual({
      height: COMPOSER_TEXTAREA_MAX_HEIGHT,
      overflowing: false,
    });
    expect(style.height).toBe(`${COMPOSER_TEXTAREA_MAX_HEIGHT}px`);
    expect(style.overflowY).toBe("hidden");

    // Wrapped content exceeding max height: clamps height and enables scroll.
    fakeEl.scrollHeight = 160;
    expect(syncComposerTextareaSize(fakeEl)).toEqual({
      height: COMPOSER_TEXTAREA_MAX_HEIGHT,
      overflowing: true,
    });
    expect(style.height).toBe(`${COMPOSER_TEXTAREA_MAX_HEIGHT}px`);
    expect(style.overflowY).toBe("auto");

    // Deleting back to single line hides scrollbar again.
    fakeEl.scrollHeight = 39;
    expect(syncComposerTextareaSize(fakeEl)).toEqual({ height: 39, overflowing: false });
    expect(style.height).toBe("39px");
    expect(style.overflowY).toBe("hidden");

    // Hidden element (scrollHeight === 0) preserves auto height instead of collapsing to 0px.
    fakeEl.scrollHeight = 0;
    expect(syncComposerTextareaSize(fakeEl)).toEqual({ height: 0, overflowing: false });
    expect(style.height).toBe("auto");
    expect(style.overflowY).toBe("hidden");
  });

  it("wraps borderless composer textarea in an overflow-hidden rounded container", () => {
    const html = renderToStaticMarkup(
      <SessionChatView
        client={mockClient}
        vault={mockVault}
        session={makeSession({ status: "idle", control_mode: "native" })}
        pinnedSessions={[]}
        onBack={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onRequestUnlock={() => {}}
        onSessionChanged={() => {}}
      />
    );
    expect(html).toContain(
      "flex-1 min-w-0 flex rounded-xl border border-line bg-input overflow-hidden focus-within:border-line-strong"
    );
    expect(html).toContain("border-0 bg-transparent");
    expect(html).toContain("overflow-y-hidden composer-textarea-scrollbar");
    expect(html).toContain("Enter to send · Shift+Enter for newline");
    expect(html).toContain('title="Send (Enter)"');
  });

  it("uses flex-parent h-full min-h-0 without h-dvh and respects hideAbortButton/hidePinButton when embedded", () => {
    const embeddedHtml = renderToStaticMarkup(
      <SessionChatView
        client={mockClient}
        vault={mockVault}
        session={makeSession({ status: "running", control_mode: "native" })}
        pinnedSessions={[]}
        embeddedInTab={true}
        hideAbortButton={true}
        hidePinButton={true}
        onBack={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onRequestUnlock={() => {}}
        onSessionChanged={() => {}}
      />
    );
    expect(embeddedHtml).toContain("flex flex-col h-full min-h-0 bg-canvas");
    expect(embeddedHtml).not.toContain("h-dvh");
    expect(embeddedHtml).not.toContain('data-testid="session-stop-button"');
    expect(embeddedHtml).not.toContain('aria-label="Pin session"');

    const standaloneRunningHtml = renderToStaticMarkup(
      <SessionChatView
        client={mockClient}
        vault={mockVault}
        session={makeSession({ status: "running", control_mode: "native" })}
        pinnedSessions={[]}
        embeddedInTab={false}
        onBack={() => {}}
        onSelectSession={() => {}}
        onTogglePin={() => {}}
        onRequestUnlock={() => {}}
        onSessionChanged={() => {}}
      />
    );
    expect(standaloneRunningHtml).toContain("flex flex-col h-full min-h-0 bg-canvas");
    expect(standaloneRunningHtml).not.toContain("h-dvh");
    expect(standaloneRunningHtml).toContain('data-testid="session-stop-button"');
  });

  it("reconcileChatBottomScrollState preserves sticky bottom during programmatic smooth scroll and unlocks upon reaching bottom or expiry", () => {
    const lockUntil = 10_000 + SMOOTH_SCROLL_LOCK_MS;

    // Mid-smooth-scroll: 700px from bottom while lock is active -> does NOT drop sticky bottom or pop Jump Latest.
    expect(
      reconcileChatBottomScrollState({
        scrollHeight: 11276,
        scrollTop: 9971,
        clientHeight: 605,
        nowMs: 10_200,
        programmaticBottomScrollUntil: lockUntil,
      })
    ).toEqual({
      nearBottom: false,
      nextLockUntil: lockUntil,
      nextIsNearBottom: null,
      nextShowJumpLatest: null,
    });

    // Arrives near bottom -> clears lock and confirms near-bottom sticky state.
    expect(
      reconcileChatBottomScrollState({
        scrollHeight: 11276,
        scrollTop: 10640,
        clientHeight: 605,
        nowMs: 10_350,
        programmaticBottomScrollUntil: lockUntil,
      })
    ).toEqual({
      nearBottom: true,
      nextLockUntil: 0,
      nextIsNearBottom: true,
      nextShowJumpLatest: false,
    });

    // After lock expires (or user manually interrupts with lock=0): far from bottom shows Jump Latest.
    expect(
      reconcileChatBottomScrollState({
        scrollHeight: 11276,
        scrollTop: 9971,
        clientHeight: 605,
        nowMs: lockUntil + 1,
        programmaticBottomScrollUntil: lockUntil,
      })
    ).toEqual({
      nearBottom: false,
      nextLockUntil: 0,
      nextIsNearBottom: false,
      nextShowJumpLatest: true,
    });
  });
});
