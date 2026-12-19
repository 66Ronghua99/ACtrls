import {
  createAgySession,
  expect,
  loginAndUnlock,
  sendChatTurn,
  setMachineMode,
  test,
  waitForTurnIdle,
} from "../src/fixtures.js";

test.describe("Suite 1: Auth, Vault Signing & ControlGuard Security", () => {
  test("persists login session and IndexedDB signing key across browser reload", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);
    await expect(page.getByText(qaEnv.machineName).first()).toBeVisible();

    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(
      page.getByRole("button", { name: /^(Unlocked|Signing Key Unlocked)$/i }),
    ).toBeVisible();
    await expect(page.getByText(qaEnv.machineName).first()).toBeVisible();
  });

  test("enforces Read-Only mode via ControlGuard and restores write capability in Control mode", async ({
    page,
    qaEnv,
    errorGuard,
  }) => {
    // Switching to read-only intentionally triggers a rejected write attempt if RPC returns 4xx.
    errorGuard.allowConsoleError(/403|ERR_READ_ONLY|read-only/i);

    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    const seedPrompt = "AUTH_GUARD_SEED [delay:20]";
    await createAgySession(page, qaEnv.repoDir, seedPrompt);
    await expect(page.getByText(`FAKE_ACP_REPLY: ${seedPrompt}`)).toBeVisible();
    await waitForTurnIdle(page);

    try {
      await setMachineMode(page, "readonly");

      // In Read-Only mode, sending a new session or prompt must be blocked.
      const newSessionBtn = page.getByRole("button", { name: "New Session" });
      if (await newSessionBtn.isVisible().catch(() => false)) {
        const disabled = await newSessionBtn.isDisabled();
        if (!disabled) {
          await newSessionBtn.click();
          const dialog = page.getByRole("dialog", { name: "New Session" });
          if (await dialog.isVisible().catch(() => false)) {
            await dialog.getByLabel("CLI Agent").selectOption("agy");
            await dialog.locator("#hydra-project-path-input").fill(qaEnv.repoDir);
            await dialog.locator("textarea").fill("MUST_BE_BLOCKED_IN_READONLY");
            await dialog.getByRole("button", { name: "Create Session" }).click();
            await expect(dialog.getByText(/read[- ]?only|ERR_READ_ONLY/i)).toBeVisible();
            await dialog.getByRole("button", { name: "Close" }).click();
          }
        }
      }

      // Composer in read-only mode must either be disabled or reject the write without producing a reply.
      const blockedPrompt = "READONLY_BLOCKED_PROMPT";
      const composer = page.locator("textarea").last();
      const sendBtn = page.locator('button[aria-label*="Send"], button[aria-label*="Queue"]').last();
      if (await composer.isEnabled().catch(() => false)) {
        await composer.fill(blockedPrompt);
        if (await sendBtn.isEnabled().catch(() => false)) {
          await sendBtn.click();
          await expect(page.getByText(/read[- ]?only|ERR_READ_ONLY/i).first()).toBeVisible();
        }
      } else {
        await expect(composer).toBeDisabled();
      }
      await expect(page.getByText(`FAKE_ACP_REPLY: ${blockedPrompt}`)).toHaveCount(0);

      // Restore Control mode and verify writes work again immediately.
      await setMachineMode(page, "control");
      const resumedPrompt = "CONTROL_RESTORED_PROMPT [delay:20]";
      await sendChatTurn(page, resumedPrompt);
      await expect(page.getByText(`FAKE_ACP_REPLY: ${resumedPrompt}`)).toBeVisible();
      await waitForTurnIdle(page);
    } finally {
      await setMachineMode(page, "control").catch(() => {});
    }
  });
});
