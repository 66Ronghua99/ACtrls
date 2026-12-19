import { expect, loginAndUnlock, test } from "../src/fixtures.js";

test.describe("Milestone 1 QA Smoke (Full Stack)", () => {
  test("logs in with TOTP, unlocks Ed25519 vault, streams fake-acp session, enforces content-only sync, and restores after reload", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);

    // Verify our isolated QA machine appears online in the UI.
    await expect(page.getByText(qaEnv.machineName).first()).toBeVisible();

    // Create a new agy session targeting the disposable QA workspace repo.
    await page.getByRole("button", { name: "New Session" }).click();
    const dialog = page.getByRole("dialog", { name: "New Session" });
    await expect(dialog).toBeVisible();

    await dialog.getByLabel("CLI Agent").selectOption("agy");
    await dialog.locator("#hydra-project-path-input").fill(qaEnv.repoDir);

    const firstPrompt = "SMOKE_TURN_ONE [delay:30]";
    await dialog.locator("textarea").fill(firstPrompt);
    await dialog.getByRole("button", { name: "Create Session" }).click();
    await expect(dialog).toBeHidden();

    // Verify streamed assistant response renders.
    await expect(page.getByText(`FAKE_ACP_REPLY: ${firstPrompt}`)).toBeVisible();

    // Verify Content-Only Sync: hidden thought/system/tool outputs must NEVER appear in the DOM.
    const bodyText = await page.locator("body").innerText();
    expect(bodyText).not.toContain("FAKE_INTERNAL_THOUGHT_MUST_NOT_LEAK");
    expect(bodyText).not.toContain("FAKE_SYSTEM_MESSAGE_MUST_NOT_LEAK");
    expect(bodyText).not.toContain("FAKE_TOOL_STDOUT_MUST_NOT_LEAK");

    // Send a second turn directly from the chat composer to verify signed send_prompt RPC.
    const secondPrompt = "SMOKE_TURN_TWO [delay:20]";
    const composer = page.locator("textarea").last();
    await expect(composer).toBeVisible();
    await composer.fill(secondPrompt);
    await composer.press("Meta+Enter");

    // Fallback in case the composer uses Enter-to-send or button submit.
    const sendButton = page.locator('button[aria-label*="Send"], button[aria-label*="Queue"]').last();
    if (await sendButton.isEnabled().catch(() => false)) {
      await sendButton.click();
    }

    await expect(page.getByText(`FAKE_ACP_REPLY: ${secondPrompt}`)).toBeVisible();
    // Wait for turn 2 to settle back to idle before reloading so transcript flush completes.
    await expect(page.getByRole("button", { name: /^(Stop|Abort)$/i })).toBeHidden();

    // Reload browser page and verify persisted auth, IndexedDB signing key, and transcript recovery.
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(
      page.getByRole("button", { name: /^(Unlocked|Signing Key Unlocked)$/i }),
    ).toBeVisible();

    // Open the persisted session from the Workspace sidebar.
    const expandBtn = page.getByRole("button", { name: "Expand demo-repo" });
    if (await expandBtn.isVisible().catch(() => false)) {
      await expandBtn.click();
    }
    await page.getByText(firstPrompt).first().click();

    await expect(page.getByText(`FAKE_ACP_REPLY: ${firstPrompt}`)).toBeVisible();
    await expect(page.getByText(`FAKE_ACP_REPLY: ${secondPrompt}`)).toBeVisible();

    const reloadedBody = await page.locator("body").innerText();
    expect(reloadedBody).not.toContain("FAKE_INTERNAL_THOUGHT_MUST_NOT_LEAK");
  });
});
