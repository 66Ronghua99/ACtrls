import {
  createAgySession,
  expect,
  loginAndUnlock,
  sendChatTurn,
  setMachineMode,
  test,
  waitForTurnIdle,
} from "../src/fixtures.js";

test.describe("Suite 3: Async State Machine, Error Visibility, Interactions & Reconnect", () => {
  test("surfaces visible error banner on mid-stream RPC error without getting stuck and recovers on next turn", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    const seed = "ASYNC_ERR_SEED [delay:20]";
    await createAgySession(page, qaEnv.repoDir, seed);
    await expect(page.getByText(`FAKE_ACP_REPLY: ${seed}`)).toBeVisible();
    await waitForTurnIdle(page);

    // Trigger simulated mid-stream JSON-RPC error.
    await sendChatTurn(page, "[delay:60] [rpc-error:simulated upstream EOF failure]");

    const banner = page.getByTestId("session-error-banner");
    await expect(banner).toBeVisible();
    await expect(banner).toContainText(/simulated upstream EOF failure|Agent interrupted/i);

    // Session must not be stuck in running state.
    await waitForTurnIdle(page);

    // Previous completed markdown must still be visible (not wiped by error).
    await expect(page.getByText(`FAKE_ACP_REPLY: ${seed}`)).toBeVisible();

    // Subsequent turn must succeed and clear/recover cleanly.
    const followUp = "ASYNC_ERR_RECOVERY_OK [delay:20]";
    await sendChatTurn(page, followUp);
    await expect(page.getByText(`FAKE_ACP_REPLY: ${followUp}`)).toBeVisible();
    await waitForTurnIdle(page);
  });

  test("surfaces visible error on unexpected CLI process crash (EOF) and auto-respawns on next turn", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    const seed = "CRASH_EOF_SEED [delay:20]";
    await createAgySession(page, qaEnv.repoDir, seed);
    await expect(page.getByText(`FAKE_ACP_REPLY: ${seed}`)).toBeVisible();
    await waitForTurnIdle(page);

    // Crash fake-acp mid-stream (exit code 1 after emitting partial chunk).
    await sendChatTurn(page, "[crash-eof]");

    const banner = page.getByTestId("session-error-banner");
    await expect(banner).toBeVisible();
    await expect(banner).toContainText(/process exited|Agent interrupted|EOF/i);
    await waitForTurnIdle(page);

    // Next turn must transparently respawn the ACP driver and succeed.
    const afterCrash = "AFTER_CRASH_RESPAWN_OK [delay:20]";
    await sendChatTurn(page, afterCrash);
    await expect(page.getByText(`FAKE_ACP_REPLY: ${afterCrash}`)).toBeVisible();
    await waitForTurnIdle(page);
  });

  test("aborts an in-flight delayed turn cleanly and accepts the next prompt", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    const seed = "ABORT_SEED [delay:20]";
    await createAgySession(page, qaEnv.repoDir, seed);
    await expect(page.getByText(`FAKE_ACP_REPLY: ${seed}`)).toBeVisible();
    await waitForTurnIdle(page);

    // Send a long-running delayed turn and abort it mid-flight via the Stop button.
    await sendChatTurn(page, "LONG_TURN_TO_ABORT [delay:15000]");
    const stopBtn = page.getByRole("button", { name: /^(Stop|Abort)$/i });
    await expect(stopBtn).toBeVisible();
    await stopBtn.click();

    await waitForTurnIdle(page);

    // Verify follow-up turn works after abort.
    const postAbort = "POST_ABORT_OK [delay:20]";
    await sendChatTurn(page, postAbort);
    await expect(page.getByText(`FAKE_ACP_REPLY: ${postAbort}`)).toBeVisible();
    await waitForTurnIdle(page);
  });

  test("renders permission interaction card and completes turn after signed approval", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    const seed = "PERM_SEED [delay:20]";
    await createAgySession(page, qaEnv.repoDir, seed);
    await expect(page.getByText(`FAKE_ACP_REPLY: ${seed}`)).toBeVisible();
    await waitForTurnIdle(page);

    await sendChatTurn(page, "[need-approval]");

    // Wait for permission card and click "Allow once" (signed respond_interaction RPC).
    await expect(page.getByText("Run QA verification command")).toBeVisible();
    await page.getByRole("button", { name: /Allow once/i }).click();

    await expect(page.getByText(/APPROVAL_RESULT:.*allow_once/)).toBeVisible();
    await waitForTurnIdle(page);
  });

  test("recovers WebSocket connectivity after temporary browser offline interruption", async ({
    page,
    context,
    qaEnv,
    errorGuard,
  }) => {
    // Browser emits network/WS disconnect console errors during simulated offline period.
    errorGuard.allowConsoleError(/WebSocket|ERR_INTERNET_DISCONNECTED|Failed to fetch|network/i);

    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    const seed = "RECONNECT_SEED [delay:20]";
    await createAgySession(page, qaEnv.repoDir, seed);
    await expect(page.getByText(`FAKE_ACP_REPLY: ${seed}`)).toBeVisible();
    await waitForTurnIdle(page);

    // Simulate transient network drop and restore.
    await context.setOffline(true);
    await page.waitForTimeout(1500);
    await context.setOffline(false);

    // Wait for reconnect and send a fresh turn over the restored tunnel.
    const afterReconnect = "AFTER_RECONNECT_OK [delay:20]";
    await expect(async () => {
      await sendChatTurn(page, afterReconnect);
      await expect(page.getByText(`FAKE_ACP_REPLY: ${afterReconnect}`)).toBeVisible({
        timeout: 10_000,
      });
    }).toPass({ timeout: 30_000, intervals: [1000, 2000] });
    await waitForTurnIdle(page);
  });
});
