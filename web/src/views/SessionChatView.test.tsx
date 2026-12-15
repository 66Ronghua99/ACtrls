import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { ACtrlsClient, SessionSummary, VaultKeyManager } from "@actrls/protocol";
import { OptimisticUserMessageBubble, SessionChatView } from "./SessionChatView.js";
import { SessionAlertBanners } from "../components/SessionAlertBanners.js";

const mockClient = {
  rpc: async () => ({ type: "rpc_response", payload: {} }),
  subscribeEvent: () => () => {},
} as unknown as ACtrlsClient;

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
    project_name: "ACtrls",
    project_path: "/tmp/ACtrls",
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

  it("renders amber silence-stall warning at >=60s and escalates to rose critical at >=180s with Stop action", () => {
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
    expect(warnHtml).toContain("border-amber-500/35");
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
    expect(criticalHtml).toContain("border-rose-500/40");
    expect(criticalHtml).toContain("Stop");
  });

  it("renders amber retrying warning bar with Stop button when liveActivity phase is retrying", () => {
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
    expect(html).toContain("border-amber-500/35");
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
        projectPath="/tmp/ACtrls"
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
        projectPath="/tmp/ACtrls"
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
