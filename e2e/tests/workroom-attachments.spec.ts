import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { expect, loginAndUnlock, setMachineMode, test } from "../src/fixtures.js";
import type { QAEnvHandle } from "../src/qa-env.js";
import type { Page } from "@playwright/test";

// Valid 1x1 transparent PNG (68 bytes, magic bytes 89 50 4E 47 0D 0A 1A 0A).
const TINY_PNG_BASE64 =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z8DwHwAFAAH/iZk9HQAAAABJRU5ErkJggg==";
const TINY_PNG_BYTES = Buffer.from(TINY_PNG_BASE64, "base64");

interface WorkroomMessageRow {
  id: number;
  room_id: string;
  sender_type: string;
  sender_id: string;
  body_md: string;
  attachments_json: string;
}

function queryWorkroomID(qaEnv: QAEnvHandle, title: string): string {
  const dbPath = path.join(qaEnv.agentConfigDir, "coworkers.db");
  const safeTitle = title.replace(/'/g, "''");
  const sql = `SELECT id FROM workrooms WHERE title = '${safeTitle}' ORDER BY created_at DESC LIMIT 1;`;
  const res = spawnSync("sqlite3", ["-json", dbPath, sql], { encoding: "utf8" });
  if (res.error) throw new Error(`sqlite3 spawn failed: ${res.error.message}`);
  if (res.status !== 0) throw new Error(`sqlite3 exited ${res.status}: ${res.stderr}`);
  const rows = JSON.parse(res.stdout.trim() || "[]") as Array<{ id: string }>;
  const id = rows[0]?.id;
  if (!id) throw new Error(`Workroom not found for title=${JSON.stringify(title)}`);
  return id;
}

function queryWorkroomMessages(qaEnv: QAEnvHandle, roomID: string): WorkroomMessageRow[] {
  const dbPath = path.join(qaEnv.agentConfigDir, "coworkers.db");
  const safeRoom = roomID.replace(/'/g, "''");
  const sql = `SELECT id, room_id, sender_type, sender_id, body_md, attachments_json FROM workroom_messages WHERE room_id = '${safeRoom}' ORDER BY id ASC;`;
  const res = spawnSync("sqlite3", ["-json", dbPath, sql], { encoding: "utf8" });
  if (res.error) throw new Error(`sqlite3 spawn failed: ${res.error.message}`);
  if (res.status !== 0) throw new Error(`sqlite3 exited ${res.status}: ${res.stderr}`);
  return JSON.parse(res.stdout.trim() || "[]") as WorkroomMessageRow[];
}

async function openCoworkersView(page: Page): Promise<void> {
  const navBtn = page.getByRole("button", { name: /Coworkers/i }).first();
  await expect(navBtn).toBeVisible();
  await navBtn.click();
  await expect(page.getByTestId("coworkers-view")).toBeVisible();
}

async function recruitCoworker(
  page: Page,
  opts: { id: string; name: string; title: string; soul: string },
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
  await dialog.getByRole("textbox", { name: "SOUL.md content" }).fill(opts.soul);
  await dialog.getByRole("button", { name: "Save Coworker" }).click();
  await expect(dialog).toBeHidden();

  const closeProfileBtn = page.getByRole("button", { name: "Close coworker drawer" });
  await expect(closeProfileBtn).toBeVisible();
  await closeProfileBtn.click();
  await expect(closeProfileBtn).toBeHidden();
  await expect(page.getByTestId(`coworker-card-${opts.id}`)).toBeVisible();
}

async function createMountedWorkroom(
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
  await expect(roomModal.locator('[data-testid^="workspace-mount-"]').first()).toBeVisible();

  await roomModal.getByRole("button", { name: "Create Workroom" }).click();
  await expect(roomModal).toBeHidden();
  await expect(page.getByLabel("Workroom message input")).toBeVisible();
}

test.describe("Workroom Image & @file Attachments End-to-End", () => {
  test("delivers PNG + @file from Room Feed and Member Live View with zero SQLite base64 persistence, reload durability, @member non-conflict, and .env security block", async ({
    page,
    qaEnv,
  }) => {
    test.setTimeout(150_000);

    // Seed a real project file and a secret .env file in the mounted demo-repo,
    // and clean them up in finally so subsequent specs in the shared QA worker stay clean.
    const helloFilePath = path.join(qaEnv.repoDir, "hello-att.ts");
    const envFilePath = path.join(qaEnv.repoDir, ".env");
    fs.writeFileSync(
      helloFilePath,
      'export const greeting = "HYDRA_ATT_FILE_CONTENT_OK";\n',
      "utf8",
    );
    fs.writeFileSync(envFilePath, "SECRET_TOKEN=hydra_e2e_do_not_leak\n", "utf8");
    try {

    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");
    await openCoworkersView(page);

    await recruitCoworker(page, {
      id: "att-lead",
      name: "Lead Dev",
      title: "Room Lead",
      soul: "# Lead Dev\nInspect attached images and files accurately.",
    });
    await recruitCoworker(page, {
      id: "att-sunny",
      name: "Sunny Att",
      title: "QA Reviewer",
      soul: "# Sunny Att\nReply concisely when mentioned.",
    });

    const roomTitle = "Attachments E2E Room";
    await createMountedWorkroom(page, {
      title: roomTitle,
      goal: "Verify Room Feed and Member Live View image + @file attachments end-to-end.",
      leadId: "att-lead",
      memberIds: ["att-sunny"],
    });

    const roomID = queryWorkroomID(qaEnv, roomTitle);
    const rightRail = page.getByTestId("workrooms-right-rail");
    await expect(rightRail.getByTestId("rail-member-att-lead")).toBeVisible();

    // =========================================================================
    // CASE A: Room Feed real PNG + @file picker + viewer + fake-acp + SQLite + reload
    // =========================================================================
    await page.getByTestId("feed-image-input").setInputFiles({
      name: "probe.png",
      mimeType: "image/png",
      buffer: TINY_PNG_BYTES,
    });
    await expect(page.getByText("probe.png").first()).toBeVisible();

    // Open Feed @file picker, confirm secret .env is hidden, then pick hello-att.ts.
    await page.getByTestId("feed-attach-file-btn").click();
    const picker = page.getByTestId("feed-file-picker-popover");
    await expect(picker).toBeVisible();
    const pickerInput = page.getByTestId("feed-file-picker-input");
    await pickerInput.fill(".env");
    await expect(picker).toContainText("No matching project files found.", { timeout: 10_000 });
    await expect(picker.getByTestId("feed-file-option-.env")).toHaveCount(0);

    await pickerInput.fill("hello-att.ts");
    const helloOpt = picker.getByTestId("feed-file-option-hello-att.ts");
    await expect(helloOpt).toBeVisible({ timeout: 10_000 });
    await helloOpt.click();
    await expect(picker).toBeHidden();
    await expect(page.getByText("@hello-att.ts").first()).toBeVisible();

    // Send Feed message with fake-acp echo directive for received attachments.
    const feedInput = page.getByLabel("Workroom message input");
    await feedInput.fill(
      "Inspect screenshot & source [cw-send:@owner:FEED_ATT_ACK {{RECV_ATTACHMENTS}}] [cw-idle]",
    );
    await page.getByRole("button", { name: "Send", exact: true }).click();
    await expect(feedInput).toHaveValue("");

    // Assert Feed message card renders lightweight image & clickable @file chips.
    const ownerFeedCard = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Inspect screenshot & source" })
      .first();
    await expect(ownerFeedCard).toBeVisible({ timeout: 15_000 });
    const imgChip = ownerFeedCard.locator('[data-testid^="workroom-msg-image-"]').first();
    const fileChip = ownerFeedCard.locator('[data-testid^="workroom-msg-file-"]').first();
    await expect(imgChip).toContainText("probe.png");
    await expect(imgChip).toContainText(`${TINY_PNG_BYTES.length} B`);
    await expect(fileChip).toContainText("@hello-att.ts");

    // Click @hello-att.ts chip and assert real file viewer opens with file content.
    await fileChip.click();
    await expect(page.getByText("HYDRA_ATT_FILE_CONTENT_OK").first()).toBeVisible({
      timeout: 15_000,
    });
    // Close the opened file viewer tab or modal if a close button is present.
    const closeViewerTab = page
      .getByRole("button", { name: /Close tab hello-att\.ts|Close file viewer/i })
      .first();
    if (await closeViewerTab.isVisible().catch(() => false)) {
      await closeViewerTab.click();
    }

    // Assert fake-acp actually received 1 decoded PNG image + 1 embedded hello-att.ts file!
    const feedReply = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Lead Dev" })
      .filter({ hasText: "@owner" })
      .filter({ hasText: "FEED_ATT_ACK" })
      .first();
    await expect(feedReply).toBeVisible({ timeout: 25_000 });
    await expect(feedReply).toContainText(
      `images=1(image/png:${TINY_PNG_BYTES.length}B)`,
    );
    await expect(feedReply).toContainText("files=1(embedded:hello-att.ts)");

    await expect(rightRail.getByTestId("rail-member-att-lead")).toContainText("idle", {
      timeout: 20_000,
    });

    // Direct SQLite verification: lightweight metadata stored, ZERO data_base64 persisted!
    const rowsAfterFeed = queryWorkroomMessages(qaEnv, roomID);
    const feedOwnerRow = rowsAfterFeed.find((r) =>
      r.body_md.includes("Inspect screenshot & source"),
    );
    expect(feedOwnerRow, "Expected Feed owner message in coworkers.db").toBeTruthy();
    expect(feedOwnerRow!.attachments_json).toContain(`"size_bytes":${TINY_PNG_BYTES.length}`);
    expect(feedOwnerRow!.attachments_json).toContain('"name":"probe.png"');
    expect(feedOwnerRow!.attachments_json).toContain('"path":"hello-att.ts"');
    expect(feedOwnerRow!.attachments_json).not.toContain("data_base64");
    expect(feedOwnerRow!.attachments_json).not.toContain(TINY_PNG_BASE64.slice(0, 24));

    // Reload persistence check: lightweight attachment chips survive full reload cleanly.
    await page.reload({ waitUntil: "domcontentloaded" });
    await openCoworkersView(page);
    await page.getByText(roomTitle).first().click();
    const reloadedOwnerCard = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Inspect screenshot & source" })
      .first();
    await expect(reloadedOwnerCard).toBeVisible({ timeout: 15_000 });
    await expect(
      reloadedOwnerCard.locator('[data-testid^="workroom-msg-image-"]').first(),
    ).toContainText("probe.png");
    await expect(
      reloadedOwnerCard.locator('[data-testid^="workroom-msg-file-"]').first(),
    ).toContainText("@hello-att.ts");

    // =========================================================================
    // CASE B: Member Live View pure-image (empty body) + mixed image/file send
    // =========================================================================
    await page.getByTestId("perspective-tab-member").click();
    const memberView = page.getByTestId("coworkers-member-view");
    await expect(memberView).toBeVisible();

    // B1: Pure-image send with empty textarea from Member Live View.
    const memberImageInput = memberView.locator('input[type="file"]');
    await memberImageInput.setInputFiles({
      name: "pure-member.png",
      mimeType: "image/png",
      buffer: TINY_PNG_BYTES,
    });
    await expect(memberView.getByText("pure-member.png").first()).toBeVisible();
    const memberTextarea = memberView.locator("textarea").last();
    await expect(memberTextarea).toHaveValue("");
    const memberSendBtn = memberView
      .locator('button[aria-label*="Send"], button[aria-label*="Queue"]')
      .last();
    await expect(memberSendBtn).toBeEnabled();
    await memberSendBtn.click();

    // Verify member session transcript receives the pure-image turn and echoes real decoded PNG bytes.
    await expect(
      memberView.getByText(`Attachments: images=1(image/png:${TINY_PNG_BYTES.length}B)`).first(),
    ).toBeVisible({ timeout: 25_000 });
    await expect(rightRail.getByTestId("rail-member-att-lead")).toContainText("idle", {
      timeout: 20_000,
    });

    // Switch back to Room Feed and verify the pure-image message is synced to Feed.
    await page.getByTestId("perspective-tab-feed").click();
    const pureImgFeedChip = page
      .locator('[data-testid^="workroom-msg-image-"]')
      .filter({ hasText: "pure-member.png" })
      .first();
    await expect(pureImgFeedChip).toBeVisible({ timeout: 15_000 });
    await expect(pureImgFeedChip).toContainText(`${TINY_PNG_BYTES.length} B`);

    // B2: Mixed text + PNG + @hello-att.ts from Member Live View.
    await page.getByTestId("perspective-tab-member").click();
    await expect(memberView).toBeVisible();

    await memberView.locator('input[type="file"]').setInputFiles({
      name: "member-mixed.png",
      mimeType: "image/png",
      buffer: TINY_PNG_BYTES,
    });
    await expect(memberView.getByText("member-mixed.png").first()).toBeVisible();

    await memberView.getByRole("button", { name: "Attach project file" }).click();
    const mentionOption = memberView
      .getByRole("option")
      .filter({ hasText: "hello-att.ts" })
      .first();
    await expect(mentionOption).toBeVisible({ timeout: 10_000 });
    await mentionOption.click();
    await expect(memberView.getByText("hello-att.ts").first()).toBeVisible();

    const memberTextarea2 = memberView.locator("textarea").last();
    await memberTextarea2.fill(
      "Member mixed probe [cw-send:@owner:MEMBER_MIXED_ACK {{RECV_ATTACHMENTS}}] [cw-idle]",
    );
    const memberSendBtn2 = memberView
      .locator('button[aria-label*="Send"], button[aria-label*="Queue"]')
      .last();
    await expect(memberSendBtn2).toBeEnabled();
    await memberSendBtn2.click();
    await expect(memberTextarea2).toHaveValue("");

    await expect(rightRail.getByTestId("rail-member-att-lead")).toContainText("idle", {
      timeout: 25_000,
    });

    // Switch back to Room Feed and verify both the owner card and fake-acp's mixed attachment receipt.
    await page.getByTestId("perspective-tab-feed").click();
    const memberMixedReply = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Lead Dev" })
      .filter({ hasText: "@owner" })
      .filter({ hasText: "MEMBER_MIXED_ACK" })
      .first();
    await expect(memberMixedReply).toBeVisible({ timeout: 25_000 });
    await expect(memberMixedReply).toContainText(
      `images=1(image/png:${TINY_PNG_BYTES.length}B)`,
    );
    await expect(memberMixedReply).toContainText("files=1(embedded:hello-att.ts)");

    const memberMixedOwnerCard = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Member mixed probe" })
      .first();
    await expect(memberMixedOwnerCard).toBeVisible();
    await expect(
      memberMixedOwnerCard.locator('[data-testid^="workroom-msg-image-"]').first(),
    ).toContainText("member-mixed.png");
    await expect(
      memberMixedOwnerCard.locator('[data-testid^="workroom-msg-file-"]').first(),
    ).toContainText("@hello-att.ts");

    // =========================================================================
    // CASE C: @member routing non-conflict + direct signed .env security block
    // =========================================================================
    const feedInputC = page.getByLabel("Workroom message input");
    await feedInputC.fill(
      "@att-sunny ping without conflict [cw-send:@owner:SUNNY_MENTION_NO_CONFLICT] [cw-idle]",
    );
    await expect(page.getByTestId("composer-mention-sync-hint")).toBeVisible();
    await expect(page.getByTestId("feed-file-picker-popover")).toHaveCount(0);
    await page.getByRole("button", { name: "Send", exact: true }).click();

    const sunnyReply = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "Sunny Att" })
      .filter({ hasText: "@owner" })
      .filter({ hasText: "SUNNY_MENTION_NO_CONFLICT" })
      .first();
    await expect(sunnyReply).toBeVisible({ timeout: 25_000 });
    await expect(rightRail.getByTestId("rail-member-att-sunny")).toContainText("idle", {
      timeout: 20_000,
    });

    // Directly send a validly signed post_workroom_message RPC attaching secret ".env"
    // to prove backend ControlGuard + promptinput blocks secret files even bypassing the UI.
    const secretRpcResult = await page.evaluate(
      async ({ machineId, roomId }) => {
        const db = await new Promise<IDBDatabase>((resolve, reject) => {
          const req = indexedDB.open("hydra_vault_v1", 1);
          req.onsuccess = () => resolve(req.result);
          req.onerror = () => reject(req.error ?? new Error("open vault db failed"));
        });
        const key = await new Promise<CryptoKey | undefined>((resolve, reject) => {
          const tx = db.transaction("keys", "readonly");
          const req = tx.objectStore("keys").get("owner_signing_key");
          req.onsuccess = () => resolve(req.result as CryptoKey | undefined);
          req.onerror = () => reject(req.error ?? new Error("read signing key failed"));
        });
        db.close();
        if (!key) {
          throw new Error("Expected unlocked non-extractable signing key in hydra_vault_v1");
        }

        const reqId = `e2e-env-${Date.now()}`;
        const nonce = `nonce-${Date.now()}-${Math.random().toString(16).slice(2)}`;
        const issuedAt = Math.floor(Date.now() / 1000);
        const payload = {
          attachments: [{ path: ".env", type: "project_file" }],
          body_md: "Attempt secret env attach",
          recipients: ["att-lead"],
          room_id: roomId,
        };
        const canonical =
          `{"action":"post_workroom_message"` +
          `,"issued_at":${issuedAt}` +
          `,"machine_id":${JSON.stringify(machineId)}` +
          `,"nonce":${JSON.stringify(nonce)}` +
          `,"payload":${JSON.stringify(payload)}` +
          `,"req_id":${JSON.stringify(reqId)}}`;

        const sigBuf = await crypto.subtle.sign(
          "Ed25519",
          key,
          new TextEncoder().encode(canonical),
        );
        const sigBytes = new Uint8Array(sigBuf);
        let bin = "";
        for (let i = 0; i < sigBytes.length; i++) {
          bin += String.fromCharCode(sigBytes[i]!);
        }
        const ownerSig = btoa(bin);

        const resp = await fetch(`/api/machines/${encodeURIComponent(machineId)}/rpc`, {
          method: "POST",
          credentials: "include",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            action: "post_workroom_message",
            payload: {
              req_id: reqId,
              machine_id: machineId,
              action: "post_workroom_message",
              nonce,
              issued_at: issuedAt,
              payload,
              owner_sig: ownerSig,
            },
          }),
        });
        return { status: resp.status, body: await resp.json() };
      },
      { machineId: qaEnv.machineId, roomId: roomID },
    );

    expect(secretRpcResult.body?.error?.code).toBe("ERR_PATH_FORBIDDEN");

    // Final SQLite invariant audit across ALL rows in this workroom:
    // 1. ZERO rows contain "data_base64" or raw PNG base64;
    // 2. ZERO rows persisted the rejected ".env" attempt or "SECRET_TOKEN".
    const allRows = queryWorkroomMessages(qaEnv, roomID);
    expect(allRows.length).toBeGreaterThanOrEqual(5);
    for (const row of allRows) {
      expect(row.attachments_json).not.toContain("data_base64");
      expect(row.attachments_json).not.toContain(TINY_PNG_BASE64.slice(0, 24));
      expect(row.attachments_json).not.toContain(".env");
      expect(row.body_md).not.toContain("Attempt secret env attach");
      expect(row.body_md).not.toContain("SECRET_TOKEN");
    }
    } finally {
      fs.rmSync(helloFilePath, { force: true });
      fs.rmSync(envFilePath, { force: true });
    }
  });
});
