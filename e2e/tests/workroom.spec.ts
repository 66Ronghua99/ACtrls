import fs from "node:fs";
import path from "node:path";
import { expect, loginAndUnlock, setMachineMode, test } from "../src/fixtures.js";
import type { Page } from "@playwright/test";

async function openCoworkersView(page: Page): Promise<void> {
  const navBtn = page.getByRole("button", { name: /^Coworkers/i }).first();
  await expect(navBtn).toBeVisible();
  await navBtn.click();
  await expect(page.getByTestId("coworkers-view")).toBeVisible();
}

async function recruitCustomCoworker(
  page: Page,
  opts: { id: string; name: string; title: string; soul: string; permission?: string },
): Promise<void> {
  await page.getByTestId("coworkers-tab-roster").click();
  await page.getByTestId("btn-recruit-coworker").click();
  const dialog = page.getByRole("dialog", { name: "Recruit Coworker" });
  await expect(dialog).toBeVisible();

  await dialog.getByRole("button", { name: "Custom Form" }).click();
  await dialog.getByLabel("Name", { exact: true }).fill(opts.name);
  await dialog.getByLabel("Slug ID", { exact: true }).fill(opts.id);
  await dialog.getByLabel("Title", { exact: true }).fill(opts.title);
  await dialog.getByRole("combobox", { name: "Runtime CLI" }).selectOption("agy");
  await dialog
    .getByRole("combobox", { name: "CLI Permission" })
    .selectOption(opts.permission ?? "workspace-write");
  await dialog.getByRole("textbox", { name: "SOUL.md content" }).fill(opts.soul);

  await dialog.getByRole("button", { name: "Save Coworker" }).click();
  await expect(dialog).toBeHidden();

  // Close profile drawer if auto-opened after creation.
  const closeProfileBtn = page.getByRole("button", { name: "Close coworker drawer" });
  await expect(closeProfileBtn).toBeVisible();
  await closeProfileBtn.click();
  await expect(closeProfileBtn).toBeHidden();
  await expect(page.getByTestId(`coworker-card-${opts.id}`)).toBeVisible();
}

async function sendFeedMessage(page: Page, text: string): Promise<void> {
  const input = page.getByLabel("Workroom message input");
  await expect(input).toBeVisible();
  await input.fill(text);
  const sendBtn = page.getByRole("button", { name: "Send", exact: true });
  await expect(sendBtn).toBeEnabled();
  await sendBtn.click();
}

test.describe("Workroom End-to-End Audit & Regression Suite", () => {
  test("covers AI draft async completion/failure, Git worktree isolation, multi-member handoff with backticks & @lead, @mention routing, busy queue drain, hung turn abort recovery, member interaction, and reload recovery", async ({
    page,
    qaEnv,
  }) => {
    test.setTimeout(150_000);

    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");
    await openCoworkersView(page);

    // 1. Recruit 3 agy coworkers (professor as Lead, danny, sunny).
    await recruitCustomCoworker(page, {
      id: "professor",
      name: "Professor",
      title: "Room Lead",
      soul: "# Professor\nCoordinate teammates and synthesize deliverables.",
    });
    await recruitCustomCoworker(page, {
      id: "danny",
      name: "Danny",
      title: "Backend Engineer",
      soul: "# Danny\nImplement and verify backend changes.",
    });
    await recruitCustomCoworker(page, {
      id: "sunny",
      name: "Sunny",
      title: "QA Reviewer",
      soul: "# Sunny\nAudit edge cases and report concisely.",
      permission: "default",
    });

    // 2. AI Draft Coworker — async completion callback + toast + roster card.
    await page.getByTestId("btn-recruit-coworker").click();
    let recruitDialog = page.getByRole("dialog", { name: "Recruit Coworker" });
    await expect(recruitDialog).toBeVisible();
    await recruitDialog.getByLabel("Draft CLI").selectOption("agy");
    await recruitDialog
      .getByLabel("AI draft prompt")
      .fill("Draft a QA specialist [draft-ok:aria:Aria Auditor] [delay:80]");
    await recruitDialog.getByRole("button", { name: "Generate in Background" }).click();
    await expect(recruitDialog).toBeHidden();

    const completedToast = page.getByTestId("coworker-draft-completed-toast");
    await expect(completedToast).toBeVisible({ timeout: 25_000 });
    await expect(completedToast).toContainText("Aria Auditor");
    await expect(page.getByTestId("coworker-card-aria")).toBeVisible();

    // 3. AI Draft Coworker — deterministic failure card & dismiss.
    await page.getByTestId("btn-recruit-coworker").click();
    recruitDialog = page.getByRole("dialog", { name: "Recruit Coworker" });
    await expect(recruitDialog).toBeVisible();
    await recruitDialog.getByLabel("Draft CLI").selectOption("agy");
    await recruitDialog
      .getByLabel("AI draft prompt")
      .fill("Trigger invalid JSON draft failure [draft-fail] [delay:40]");
    await recruitDialog.getByRole("button", { name: "Generate in Background" }).click();
    await expect(recruitDialog).toBeHidden();

    const draftJobsGrid = page.getByTestId("coworker-draft-jobs");
    await expect(draftJobsGrid).toBeVisible({ timeout: 20_000 });
    await expect(draftJobsGrid).toContainText("Generation Failed");
    await expect(draftJobsGrid).toContainText(/parse AI draft JSON|invalid/i);
    await draftJobsGrid.getByRole("button", { name: "Dismiss" }).click();
    await expect(draftJobsGrid).toBeHidden();

    // 4. Create a 3-member Workroom with Git Worktree isolation on demo-repo.
    await page.getByTestId("coworkers-tab-workrooms").click();
    await page.getByTestId("btn-new-workroom").click();
    const roomModal = page.getByRole("dialog", { name: "New Workroom" });
    await expect(roomModal).toBeVisible();

    await roomModal.getByLabel("Workroom Title").fill("QA Audit Room");
    await roomModal
      .getByLabel(/Goal/i)
      .fill("Verify multi-agent handoff, shell safety, and stall recovery.");

    await roomModal.getByTestId("workroom-member-option-professor").getByRole("button").first().click();
    await roomModal.getByTestId("workroom-member-option-danny").getByRole("button").first().click();
    await roomModal.getByTestId("workroom-member-option-sunny").getByRole("button").first().click();

    // Ensure professor is Lead.
    const profLeadBtn = roomModal
      .getByTestId("workroom-member-option-professor")
      .getByRole("button", { name: /Lead/i });
    if (await profLeadBtn.isVisible().catch(() => false)) {
      const txt = ((await profLeadBtn.textContent()) ?? "").trim();
      if (txt === "Set Lead") {
        await profLeadBtn.click();
      }
    }

    // Mount demo-repo with Git Worktree isolation enabled.
    await roomModal.getByRole("button", { name: "Mount Directory" }).click();
    await expect(roomModal.getByRole("button", { name: /demo-repo/ })).toBeVisible();
    await roomModal.getByRole("button", { name: "Select", exact: true }).first().click();

    const wsCard = roomModal.locator('[data-testid^="workspace-mount-"]').first();
    await expect(wsCard).toBeVisible();
    await wsCard.getByLabel("Isolate in Git Worktree").check();

    await roomModal.getByRole("button", { name: "Create Workroom" }).click();
    await expect(roomModal).toBeHidden();

    // Verify Workroom renders with 3 members, Lead badge, and worktree branch.
    const rightRail = page.getByTestId("workrooms-right-rail");
    await expect(rightRail).toBeVisible();
    await expect(rightRail.getByTestId("lead-badge-professor")).toBeVisible();
    await expect(rightRail.getByTestId("rail-member-danny")).toBeVisible();
    await expect(rightRail.getByTestId("rail-member-sunny")).toBeVisible();
    await expect(rightRail).toContainText(/coworker\/rm-/);

    // 5. Multi-member handoff + resolved absolute hydra binary (minimal PATH) + shell-safe
    //    heredoc with backticks/$HOME/$(cmd) + @lead resolution + Git worktree isolation!
    // Click @professor pill explicitly so the prompt targets Professor even though its
    // fake-acp directive mentions @danny as the downstream handoff target.
    await page.getByRole("button", { name: "@professor", exact: true }).click();
    const trickyMarkdown =
      "Audit `internal/agent/coworker/dispatcher.go` with `$HOME` and `$(echo SHOULD_NOT_EXEC)` — handoff to danny: [cw-send:@lead|handoff:DANNY_HANDOFF_TO_AT_LEAD_OK] [cw-idle]";
    const trickyB64 = Buffer.from(trickyMarkdown, "utf8").toString("base64");

    await sendFeedMessage(
      page,
      `Kick off audit [write-file:workroom-only.txt:isolated-worktree-payload] [cw-send-b64:@danny|handoff:${trickyB64}]`,
    );

    // Verify Professor sent tricky Markdown verbatim to Danny (no shell expansion!)
    // and Danny responded via `--to @lead` -> resolved to `@professor`!
    const professorToDannyMsg = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Professor" })
      .filter({ hasText: "@danny" })
      .filter({ hasText: "internal/agent/coworker/dispatcher.go" });
    await expect(professorToDannyMsg.first()).toBeVisible({ timeout: 25_000 });
    await expect(professorToDannyMsg.first()).toContainText("$HOME");
    await expect(professorToDannyMsg.first()).toContainText("$(echo SHOULD_NOT_EXEC)");

    const dannyToLeadMsg = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Danny" })
      .filter({ hasText: "@professor" })
      .filter({ hasText: "DANNY_HANDOFF_TO_AT_LEAD_OK" });
    await expect(dannyToLeadMsg.first()).toBeVisible({ timeout: 25_000 });

    // Wait for professor to finish processing Danny's handoff (auto-nudge / fallback or idle).
    await expect(rightRail.getByTestId("rail-member-danny")).toContainText("idle", {
      timeout: 20_000,
    });
    await expect(rightRail.getByTestId("rail-member-professor")).toContainText("idle", {
      timeout: 25_000,
    });

    // Verify Git worktree isolation: main repoDir MUST NOT contain workroom-only.txt!
    expect(fs.existsSync(path.join(qaEnv.repoDir, "workroom-only.txt"))).toBe(false);

    // Verify Browse Files opens the isolated worktree and sees workroom-only.txt.
    await rightRail.getByRole("button", { name: "Browse Files" }).click();
    await expect(page.getByText("workroom-only.txt").first()).toBeVisible({ timeout: 15_000 });

    // Capture screenshot of multi-member handoff + isolated worktree file browser.
    const shotHandoff = path.join(qaEnv.artifactsDir, "workroom-handoff-and-isolation.png");
    fs.mkdirSync(qaEnv.artifactsDir, { recursive: true });
    await page.screenshot({ path: shotHandoff, fullPage: true });

    // Close right file sidebar if opened.
    const closeSidebarBtn = page.getByRole("button", { name: /Close files|Close panel|Close/i }).first();
    if (await closeSidebarBtn.isVisible().catch(() => false)) {
      await closeSidebarBtn.click().catch(() => {});
    }

    // 6. Feed @mention routing: type `@sunny ...` without clicking any To: pill!
    const feedInput = page.getByLabel("Workroom message input");
    await feedInput.fill("@sunny report status [cw-send:@owner:SUNNY_DIRECT_MENTION_OK]");
    await expect(page.getByTestId("composer-mention-sync-hint")).toBeVisible();
    await page.getByRole("button", { name: "Send", exact: true }).click();

    const sunnyReply = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Sunny" })
      .filter({ hasText: "@owner" })
      .filter({ hasText: "SUNNY_DIRECT_MENTION_OK" });
    await expect(sunnyReply.first()).toBeVisible({ timeout: 20_000 });
    await expect(rightRail.getByTestId("rail-member-sunny")).toContainText("idle", {
      timeout: 20_000,
    });

    // 7. Running member queue visibility + automatic drain upon turn completion!
    await sendFeedMessage(page, "@professor start long work [delay:1500] [cw-idle]");
    await expect(rightRail.getByTestId("rail-member-professor")).toContainText("running", {
      timeout: 15_000,
    });

    // Composer hides busy queue hint when draft is empty, then shows it once composing a follow-up to running @professor.
    await expect(page.getByTestId("composer-busy-queue-hint")).toBeHidden();
    await feedInput.fill("@professor follow-up while busy [cw-send:@owner:DRAINED_AFTER_BUSY_OK]");
    await expect(page.getByTestId("composer-busy-queue-hint")).toBeVisible();
    await page.getByRole("button", { name: "Send", exact: true }).click();
    await expect(page.getByTestId("composer-busy-queue-hint")).toBeHidden();

    // Verify queued status pill in Feed and queued count badge in Right Rail while running!
    await expect(rightRail.getByTestId("member-unread-badge-professor")).toContainText(/1 queued/i);
    await expect(page.getByText(/Queued · @professor running/i).first()).toBeVisible();

    // Capture screenshot showing live Queued delivery visibility + unread badge!
    const shotQueued = path.join(qaEnv.artifactsDir, "workroom-busy-queue-visibility.png");
    await page.screenshot({ path: shotQueued, fullPage: true });

    // Once the delayed turn completes, the queued follow-up must automatically drain!
    const drainedReply = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Professor" })
      .filter({ hasText: "@owner" })
      .filter({ hasText: "DRAINED_AFTER_BUSY_OK" });
    await expect(drainedReply.first()).toBeVisible({ timeout: 25_000 });
    await expect(rightRail.getByTestId("member-unread-badge-professor")).toBeHidden({
      timeout: 15_000,
    });
    await expect(rightRail.getByTestId("rail-member-professor")).toContainText("idle", {
      timeout: 20_000,
    });

    // 8. Hung ACP turn ([hang-ignore-cancel]) + Manual Abort + Wedged Session Reset + Unread Drain!
    await sendFeedMessage(page, "@professor simulate hung background command [hang-ignore-cancel]");
    await expect(rightRail.getByTestId("rail-member-professor")).toContainText("running", {
      timeout: 15_000,
    });

    // Send a queued message while professor is wedged/hung.
    await sendFeedMessage(
      page,
      "@professor queued during hang [cw-send:@owner:RECOVERED_AND_DRAINED_AFTER_ABORT]",
    );
    await expect(rightRail.getByTestId("member-unread-badge-professor")).toContainText(/1 queued/i);

    // Click Abort on professor in Right Rail: must force-reset wedged session and drain queued message!
    const profCard = rightRail.getByTestId("rail-member-professor");
    await profCard.getByRole("button", { name: "Abort" }).click();

    const abortRecoveredReply = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Professor" })
      .filter({ hasText: "@owner" })
      .filter({ hasText: "RECOVERED_AND_DRAINED_AFTER_ABORT" });
    await expect(abortRecoveredReply.first()).toBeVisible({ timeout: 25_000 });
    await expect(rightRail.getByTestId("member-unread-badge-professor")).toBeHidden({
      timeout: 15_000,
    });
    await expect(rightRail.getByTestId("rail-member-professor")).toContainText("idle", {
      timeout: 20_000,
    });

    // 9. Member Interaction ([need-approval]) inside Workroom Member Live View!
    // Sunny uses `default` CLI permission so tool approval pauses in `waiting_input` for Owner decision.
    await sendFeedMessage(page, "@sunny run guarded tool [need-approval]");
    await expect(rightRail.getByTestId("rail-member-sunny")).toContainText("waiting_input", {
      timeout: 20_000,
    });

    // Open Sunny's Live View and approve the pending interaction.
    await rightRail.getByTestId("rail-member-sunny").getByRole("button").first().click();
    await expect(page.getByTestId("coworkers-member-view")).toBeVisible();
    await expect(page.getByText("Run QA verification command")).toBeVisible({ timeout: 15_000 });

    const shotInteraction = path.join(qaEnv.artifactsDir, "workroom-member-interaction.png");
    await page.screenshot({ path: shotInteraction, fullPage: true });

    await page.getByRole("button", { name: /Allow once/i }).click();
    await expect(page.getByText(/APPROVAL_RESULT:.*allow_once/)).toBeVisible({ timeout: 20_000 });
    await expect(rightRail.getByTestId("rail-member-sunny")).toContainText("idle", {
      timeout: 20_000,
    });

    // Switch back to Room Feed.
    await page.getByTestId("perspective-tab-feed").click();

    // 10. Reload recovery: reload page, navigate back to Coworkers, verify full state persisted!
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(
      page.getByRole("button", { name: /^(Unlocked|Signing Key Unlocked)$/i }),
    ).toBeVisible();

    await openCoworkersView(page);
    await expect(page.getByText("QA Audit Room").first()).toBeVisible({ timeout: 20_000 });
    await expect(page.getByText("RECOVERED_AND_DRAINED_AFTER_ABORT").first()).toBeVisible({
      timeout: 20_000,
    });
    await expect(page.getByText("SUNNY_DIRECT_MENTION_OK").first()).toBeVisible();

    const shotReloaded = path.join(qaEnv.artifactsDir, "workroom-reloaded-state.png");
    await page.screenshot({ path: shotReloaded, fullPage: true });
  });
});
