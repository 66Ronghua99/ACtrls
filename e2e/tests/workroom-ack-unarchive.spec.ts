import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { expect, loginAndUnlock, setMachineMode, test } from "../src/fixtures.js";
import type { QAEnvHandle } from "../src/qa-env.js";
import type { Page } from "@playwright/test";

interface WorkroomDBRow {
  id: string;
  title: string;
  status: string;
  pause_reason: string;
  autonomous_turns_since_owner: number;
  needs_owner_attention: number;
  archived_at: number;
  workspaces_json: string;
}

function queryWorkroomRow(qaEnv: QAEnvHandle, title: string): WorkroomDBRow {
  const dbPath = path.join(qaEnv.agentConfigDir, "coworkers.db");
  const safeTitle = title.replace(/'/g, "''");
  const sql = `SELECT id, title, status, pause_reason, autonomous_turns_since_owner, needs_owner_attention, archived_at, workspaces_json FROM workrooms WHERE title = '${safeTitle}' ORDER BY created_at DESC LIMIT 1;`;
  const res = spawnSync("sqlite3", ["-json", dbPath, sql], { encoding: "utf8" });
  if (res.error) {
    throw new Error(`sqlite3 spawn failed: ${res.error.message}`);
  }
  if (res.status !== 0) {
    throw new Error(`sqlite3 exited ${res.status}: ${res.stderr}`);
  }
  const rows = JSON.parse(res.stdout.trim() || "[]") as WorkroomDBRow[];
  const row = rows[0];
  if (!row) {
    throw new Error(`No workroom found in coworkers.db with title=${JSON.stringify(title)}`);
  }
  return row;
}

async function openCoworkersView(page: Page): Promise<void> {
  const navBtn = page.getByRole("button", { name: /Coworkers/i }).first();
  await expect(navBtn).toBeVisible();
  await navBtn.click();
  await expect(page.getByTestId("coworkers-view")).toBeVisible();
}

async function recruitCoworker(
  page: Page,
  opts: { id: string; name: string; title: string },
): Promise<void> {
  await page.getByTestId("coworkers-tab-roster").click();
  if (await page.getByTestId(`coworker-card-${opts.id}`).isVisible().catch(() => false)) {
    return;
  }
  await page.getByTestId("btn-recruit-coworker").click();
  const dialog = page.getByRole("dialog", { name: "Recruit Coworker" });
  await expect(dialog).toBeVisible();

  await dialog.getByRole("button", { name: "Custom Form" }).click();
  await dialog.getByLabel("Name", { exact: true }).fill(opts.name);
  await dialog.getByLabel("Slug ID", { exact: true }).fill(opts.id);
  await dialog.getByLabel("Title", { exact: true }).fill(opts.title);
  await dialog.getByRole("combobox", { name: "Runtime CLI" }).selectOption("agy");
  await dialog
    .getByRole("textbox", { name: "SOUL.md content" })
    .fill(`# ${opts.name}\nRespond concisely.`);
  await dialog.getByRole("button", { name: "Save Coworker" }).click();
  await expect(dialog).toBeHidden();

  const closeProfileBtn = page.getByRole("button", { name: "Close coworker drawer" });
  await expect(closeProfileBtn).toBeVisible();
  await closeProfileBtn.click();
  await expect(closeProfileBtn).toBeHidden();
  await expect(page.getByTestId(`coworker-card-${opts.id}`)).toBeVisible();
}

async function createWorktreeWorkroom(
  page: Page,
  opts: { title: string; goal: string; leadId: string; memberIds: string[] },
): Promise<void> {
  await page.getByTestId("coworkers-tab-workrooms").click();
  await page.getByTestId("btn-new-workroom").click();
  const roomModal = page.getByRole("dialog", { name: "New Workroom" });
  await expect(roomModal).toBeVisible();

  await roomModal.getByLabel("Workroom Title").fill(opts.title);
  await roomModal.getByLabel(/Goal/i).fill(opts.goal);

  for (const id of [opts.leadId, ...opts.memberIds]) {
    await roomModal.getByTestId(`workroom-member-option-${id}`).getByRole("button").first().click();
  }

  const leadBtn = roomModal
    .getByTestId(`workroom-member-option-${opts.leadId}`)
    .getByRole("button", { name: /Lead/i });
  if (await leadBtn.isVisible().catch(() => false)) {
    const txt = ((await leadBtn.textContent()) ?? "").trim();
    if (txt === "Set Lead") {
      await leadBtn.click();
    }
  }

  await roomModal.getByRole("button", { name: "Mount Directory" }).click();
  await expect(roomModal.getByRole("button", { name: /demo-repo/ })).toBeVisible();
  await roomModal.getByRole("button", { name: "Select", exact: true }).first().click();
  const wsCard = roomModal.locator('[data-testid^="workspace-mount-"]').first();
  await expect(wsCard).toBeVisible();
  await wsCard.getByLabel("Isolate in Git Worktree").check();

  await roomModal.getByRole("button", { name: "Create Workroom" }).click();
  await expect(roomModal).toBeHidden();
  await expect(page.getByLabel("Workroom message input")).toBeVisible();
}

async function sendFeedMessage(page: Page, text: string): Promise<void> {
  const input = page.getByLabel("Workroom message input");
  await expect(input).toBeVisible();
  await input.fill(text);
  const sendBtn = page.getByRole("button", { name: "Send", exact: true });
  await expect(sendBtn).toBeEnabled();
  await sendBtn.click();
  await expect(input).toHaveValue("");
}

test.describe("Issue #74: Workroom Acknowledge Attention & Unarchive Restore", () => {
  test("Acknowledge dismisses attention without resetting turn fuse or waking idle coworkers, and Archive -> Unarchive -> Continue restores paused state, 0600 UDS token, and live collaboration", async ({
    page,
    qaEnv,
  }) => {
    test.setTimeout(120_000);

    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");
    await openCoworkersView(page);

    await recruitCoworker(page, { id: "ack-lead", name: "Ack Lead", title: "Room Lead" });
    await recruitCoworker(page, { id: "ack-dev", name: "Ack Dev", title: "Engineer" });

    const roomTitle = "Ack & Unarchive E2E Room";
    await createWorktreeWorkroom(page, {
      title: roomTitle,
      goal: "Verify Acknowledge without fuse reset and Archive -> Unarchive -> Continue.",
      leadId: "ack-lead",
      memberIds: ["ack-dev"],
    });

    const rightRail = page.getByTestId("workrooms-right-rail");
    await expect(rightRail.getByTestId("lead-badge-ack-lead")).toBeVisible();
    await expect(rightRail.getByTestId("rail-member-ack-dev")).toBeVisible();

    // Capture baseline Needs Boss count so the test stays deterministic when sharing a QA worker
    // with earlier Workroom specs (e.g. composer-keyboard.spec.ts).
    const needsBossBadge = page.getByTestId("coworkers-subview-needs-boss-badge");
    const baselineNeedsBoss = (await needsBossBadge.isVisible().catch(() => false))
      ? Number.parseInt(((await needsBossBadge.textContent()) ?? "0").trim(), 10)
      : 0;

    // 1. Trigger a coworker-to-coworker handoff (advances autonomous_turns_since_owner >= 1)
    //    followed by an @owner escalation that raises Needs Boss Attention while status stays active.
    await page.getByRole("button", { name: "@ack-lead", exact: true }).click();
    const devInstruction =
      "Dev audit ready [cw-send:@owner|escalation:BOSS_DECISION_NEEDED_74] [cw-idle]";
    const devB64 = Buffer.from(devInstruction, "utf8").toString("base64");
    await sendFeedMessage(
      page,
      `Kick off #74 check [cw-send-b64:@ack-dev|handoff:${devB64}] [cw-idle]`,
    );

    const escalationMsg = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Ack Dev" })
      .filter({ hasText: "BOSS_DECISION_NEEDED_74" });
    await expect(escalationMsg.first()).toBeVisible({ timeout: 25_000 });
    await expect(rightRail.getByTestId("rail-member-ack-lead")).toContainText("idle", {
      timeout: 20_000,
    });
    await expect(rightRail.getByTestId("rail-member-ack-dev")).toContainText("idle", {
      timeout: 20_000,
    });

    // 2. Verify active-room attention banner: Acknowledge + Archive visible, Continue HIDDEN,
    //    Needs Boss badge incremented by 1, and DB autonomous_turns_since_owner >= 1.
    const actionBanner = page.getByTestId("workroom-action-banner");
    await expect(actionBanner).toBeVisible();
    await expect(actionBanner).toContainText("Needs Boss Attention");
    await expect(page.getByTestId("workroom-acknowledge-btn")).toBeVisible();
    await expect(page.getByTestId("workroom-archive-btn")).toBeVisible();
    await expect(page.getByTestId("workroom-continue-btn")).toBeHidden();
    await expect(needsBossBadge).toHaveText(String(baselineNeedsBoss + 1));

    const rowBeforeAck = queryWorkroomRow(qaEnv, roomTitle);
    expect(rowBeforeAck.status).toBe("active");
    expect(rowBeforeAck.needs_owner_attention).toBe(1);
    expect(rowBeforeAck.autonomous_turns_since_owner).toBeGreaterThanOrEqual(1);
    const turnsBeforeAck = rowBeforeAck.autonomous_turns_since_owner;
    const msgCountBeforeAck = await page
      .locator('article[data-testid^="workroom-message-"]')
      .count();

    // 3. Click Acknowledge: banner vanishes and Needs Boss badge decrements back to baseline,
    //    status remains active, autonomous_turns_since_owner is preserved verbatim,
    //    and idle members are NOT woken.
    await page.getByTestId("workroom-acknowledge-btn").click();
    await expect(actionBanner).toBeHidden();
    if (baselineNeedsBoss === 0) {
      await expect(needsBossBadge).toBeHidden();
    } else {
      await expect(needsBossBadge).toHaveText(String(baselineNeedsBoss));
    }
    await expect(page.getByLabel("Workroom message input")).toBeEnabled();

    const rowAfterAck = queryWorkroomRow(qaEnv, roomTitle);
    expect(rowAfterAck.status).toBe("active");
    expect(rowAfterAck.needs_owner_attention).toBe(0);
    expect(rowAfterAck.autonomous_turns_since_owner).toBe(turnsBeforeAck);

    await expect(rightRail.getByTestId("rail-member-ack-lead")).toContainText("idle");
    await expect(rightRail.getByTestId("rail-member-ack-dev")).toContainText("idle");
    expect(await page.locator('article[data-testid^="workroom-message-"]').count()).toBe(
      msgCountBeforeAck,
    );

    // Reload and confirm Acknowledge state persists cleanly.
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(
      page.getByRole("button", { name: /^(Unlocked|Signing Key Unlocked)$/i }),
    ).toBeVisible();
    await openCoworkersView(page);
    await page.getByRole("button", { name: new RegExp(roomTitle, "i") }).first().click();
    await expect(page.getByText("BOSS_DECISION_NEEDED_74").first()).toBeVisible({
      timeout: 20_000,
    });
    await expect(page.getByTestId("workroom-action-banner")).toBeHidden();
    if (baselineNeedsBoss === 0) {
      await expect(needsBossBadge).toBeHidden();
    } else {
      await expect(needsBossBadge).toHaveText(String(baselineNeedsBoss));
    }

    // 4. Archive -> verify archived banner, header Unarchive button, disabled composer, and .tok cleanup.
    const tokenFile = path.join(qaEnv.agentConfigDir, "workrooms", "_tokens", `${rowBeforeAck.id}.tok`);
    expect(fs.existsSync(tokenFile)).toBe(true);

    await page.getByTitle("Archive workroom").click();
    const archivedBanner = page.getByTestId("workroom-archived-banner");
    await expect(archivedBanner).toBeVisible();
    await expect(page.getByTestId("workroom-unarchive-btn")).toBeVisible();
    await expect(page.getByTestId("header-unarchive-btn")).toBeVisible();
    await expect(page.getByLabel("Workroom message input")).toBeDisabled();

    await expect.poll(() => fs.existsSync(tokenFile)).toBe(false);
    const rowArchived = queryWorkroomRow(qaEnv, roomTitle);
    expect(rowArchived.status).toBe("archived");
    expect(rowArchived.archived_at).toBeGreaterThan(0);

    // 5. Unarchive via top banner -> restores in PAUSED state (NOT active), does NOT wake members,
    //    recreates 0600 UDS token file, preserves turn counter, and exposes Continue button.
    await page.getByTestId("workroom-unarchive-btn").click();
    await expect(archivedBanner).toBeHidden();
    await expect(page.getByTestId("header-unarchive-btn")).toBeHidden();
    await expect(actionBanner).toBeVisible();
    await expect(actionBanner).toContainText("Workroom Paused");
    await expect(page.getByTestId("workroom-continue-btn")).toBeVisible();
    await expect(page.getByTestId("workroom-acknowledge-btn")).toBeHidden();

    await expect.poll(() => fs.existsSync(tokenFile)).toBe(true);
    expect(fs.statSync(tokenFile).mode & 0o777).toBe(0o600);

    const rowUnarchived = queryWorkroomRow(qaEnv, roomTitle);
    expect(rowUnarchived.status).toBe("paused");
    expect(rowUnarchived.pause_reason).toBe("owner_paused");
    expect(rowUnarchived.needs_owner_attention).toBe(0);
    expect(rowUnarchived.archived_at).toBe(0);
    expect(rowUnarchived.autonomous_turns_since_owner).toBe(turnsBeforeAck);

    await expect(rightRail.getByTestId("rail-member-ack-lead")).toContainText("idle");
    await expect(rightRail.getByTestId("rail-member-ack-dev")).toContainText("idle");

    // 6. Re-archive from paused banner and verify header-unarchive-btn works identically.
    await page.getByTestId("workroom-archive-btn").click();
    await expect(archivedBanner).toBeVisible();
    await expect(page.getByTestId("header-unarchive-btn")).toBeVisible();
    await page.getByTestId("header-unarchive-btn").click();
    await expect(archivedBanner).toBeHidden();
    await expect(page.getByTestId("workroom-continue-btn")).toBeVisible();

    // 7. Click Continue -> returns to active, and live coworker UDS send using restored token succeeds!
    await page.getByTestId("workroom-continue-btn").click();
    await expect(actionBanner).toBeHidden();
    await expect(page.getByLabel("Workroom message input")).toBeEnabled();

    await sendFeedMessage(
      page,
      "@ack-lead verify restored room [cw-send:@owner:UNARCHIVE_CONTINUE_LIVE_OK] [cw-idle]",
    );
    const liveReply = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Ack Lead" })
      .filter({ hasText: "UNARCHIVE_CONTINUE_LIVE_OK" });
    await expect(liveReply.first()).toBeVisible({ timeout: 25_000 });
    await expect(rightRail.getByTestId("rail-member-ack-lead")).toContainText("idle", {
      timeout: 20_000,
    });
  });

  test("Unarchive fails closed with in-place banner error when a managed Git worktree directory is missing", async ({
    page,
    qaEnv,
  }) => {
    test.setTimeout(90_000);

    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");
    await openCoworkersView(page);

    await recruitCoworker(page, { id: "wt-guard", name: "WT Guard", title: "Worktree Guard" });

    const roomTitle = "Missing Worktree Fail-Closed Room";
    await createWorktreeWorkroom(page, {
      title: roomTitle,
      goal: "Verify Unarchive refuses to restore when managed worktree was removed.",
      leadId: "wt-guard",
      memberIds: [],
    });

    const rowCreated = queryWorkroomRow(qaEnv, roomTitle);
    const mounts = JSON.parse(rowCreated.workspaces_json) as Array<{
      git_worktree?: { worktree_path?: string };
    }>;
    const worktreePath = mounts[0]?.git_worktree?.worktree_path ?? "";
    expect(worktreePath).toBeTruthy();
    expect(fs.existsSync(worktreePath)).toBe(true);

    // Archive the room first.
    await page.getByTitle("Archive workroom").click();
    await expect(page.getByTestId("workroom-archived-banner")).toBeVisible();

    const tokenFile = path.join(qaEnv.agentConfigDir, "workrooms", "_tokens", `${rowCreated.id}.tok`);
    await expect.poll(() => fs.existsSync(tokenFile)).toBe(false);

    // Remove the managed Git worktree directory on disk to simulate pruned/deleted worktree.
    fs.rmSync(worktreePath, { recursive: true, force: true });
    expect(fs.existsSync(worktreePath)).toBe(false);

    // Click Unarchive: must fail closed, display workroom-banner-error, keep archived status,
    // and never recreate either the worktree or the UDS token file.
    await page.getByTestId("workroom-unarchive-btn").click();
    const bannerErr = page.getByTestId("workroom-banner-error");
    await expect(bannerErr).toBeVisible({ timeout: 15_000 });
    await expect(bannerErr).toContainText(/worktree|missing|cannot unarchive|conflict/i);

    await expect(page.getByTestId("workroom-archived-banner")).toBeVisible();
    expect(fs.existsSync(worktreePath)).toBe(false);
    expect(fs.existsSync(tokenFile)).toBe(false);

    const rowAfterFailedUnarchive = queryWorkroomRow(qaEnv, roomTitle);
    expect(rowAfterFailedUnarchive.status).toBe("archived");
  });
});
