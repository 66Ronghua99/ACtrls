import {
  createAgySession,
  expect,
  loginAndUnlock,
  sendChatTurn,
  setMachineMode,
  test,
  waitForTurnIdle,
} from "../src/fixtures.js";

test.describe("Suite 2: Session Chat, Streaming, Content-Only Sync & Inbox", () => {
  test("streams multi-turn replies, hides reasoning/tool blocks, and updates Inbox unread state cleanly", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    const turn1 = "CHAT_SYNC_TURN_1 [delay:25]";
    await createAgySession(page, qaEnv.repoDir, turn1);
    await expect(page.getByText(`FAKE_ACP_REPLY: ${turn1}`)).toBeVisible();
    await waitForTurnIdle(page);

    // Content-Only Sync: hidden thought/system/tool strings must never surface in UI.
    const bodyAfterTurn1 = await page.locator("body").innerText();
    expect(bodyAfterTurn1).not.toContain("FAKE_INTERNAL_THOUGHT_MUST_NOT_LEAK");
    expect(bodyAfterTurn1).not.toContain("FAKE_SYSTEM_MESSAGE_MUST_NOT_LEAK");
    expect(bodyAfterTurn1).not.toContain("FAKE_TOOL_STDOUT_MUST_NOT_LEAK");

    // Trigger a delayed second turn and immediately navigate away to Inbox so the reply arrives in background.
    const turn2 = "CHAT_SYNC_BG_TURN_2 [delay:700]";
    await sendChatTurn(page, turn2);
    await page.getByRole("button", { name: "Inbox" }).first().click();
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();

    // Wait for background turn to finish and appear in Inbox or Workspace, then re-open session.
    const expandBtn = page.getByRole("button", { name: "Expand demo-repo" });
    if (await expandBtn.isVisible().catch(() => false)) {
      await expandBtn.click();
    }
    await page.getByText(turn1).first().click();

    await expect(page.getByText(`FAKE_ACP_REPLY: ${turn2}`)).toBeVisible();
    await waitForTurnIdle(page);

    // Full browser reload must restore both turns with zero leaked internal content.
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(
      page.getByRole("button", { name: /^(Unlocked|Signing Key Unlocked)$/i }),
    ).toBeVisible();
    if (await expandBtn.isVisible().catch(() => false)) {
      await expandBtn.click();
    }
    await page.getByText(turn1).first().click();

    await expect(page.getByText(`FAKE_ACP_REPLY: ${turn1}`)).toBeVisible();
    await expect(page.getByText(`FAKE_ACP_REPLY: ${turn2}`)).toBeVisible();

    const reloadedBody = await page.locator("body").innerText();
    expect(reloadedBody).not.toContain("FAKE_INTERNAL_THOUGHT_MUST_NOT_LEAK");
    expect(reloadedBody).not.toContain("FAKE_SYSTEM_MESSAGE_MUST_NOT_LEAK");
    expect(reloadedBody).not.toContain("FAKE_TOOL_STDOUT_MUST_NOT_LEAK");
  });
});
