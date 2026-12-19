import {
  createAgySession,
  expect,
  loginAndUnlock,
  sendChatTurn,
  setMachineMode,
  test,
  waitForTurnIdle,
} from "../src/fixtures.js";

test.describe("Suite 4: Read-Only File Viewer, Secret Guards & Git Diff", () => {
  test("browses project files, rejects secret files, and displays real Git Diff after file edits", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    // Start a session in demo-repo so the workbench binds demo-repo as active project context.
    const seed = "FILES_DIFF_SEED [delay:20]";
    await createAgySession(page, qaEnv.repoDir, seed);
    await expect(page.getByText(`FAKE_ACP_REPLY: ${seed}`)).toBeVisible();
    await waitForTurnIdle(page);

    // Open the read-only File Tree sidebar and read hello.ts.
    const toggleFilesBtn = page.getByRole("button", { name: "Toggle File Tree sidebar" });
    await toggleFilesBtn.click();

    const helloBtn = page.getByRole("button", { name: "hello.ts", exact: true });
    await expect(helloBtn).toBeVisible();
    await helloBtn.click();
    await expect(page.getByText("export function greet")).toBeVisible();

    // Verify Read-Only File Viewer guard strictly blocks .env and secret.key over real Hub->Agent RPC.
    for (const secretRel of [".env", "secret.key"]) {
      const rpcResult = await page.evaluate(
        async ({ machineId, projectPath, relPath }) => {
          const resp = await fetch(`/api/machines/${encodeURIComponent(machineId)}/rpc`, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({
              action: "file_read",
              payload: { project_path: projectPath, rel_path: relPath },
            }),
          });
          const text = await resp.text();
          return { status: resp.status, text };
        },
        { machineId: qaEnv.machineId, projectPath: qaEnv.repoDir, relPath: secretRel },
      );

      expect(rpcResult.text).not.toContain("QA_SECRET_VALUE");
      expect(rpcResult.text).not.toContain("PRIVATE-QA-KEY-DO-NOT-READ");
      expect(rpcResult.text).toMatch(/ERR_SECRET_FILE|ERR_FORBIDDEN|denied|blocked|error/i);
    }

    // Switch back to our session tab and have fake-acp modify hello.ts and create a new file.
    await page.getByRole("tab", { name: new RegExp(seed.slice(0, 12)) }).first().click();
    const editPrompt =
      'Modify files [delay:20] [write-file:hello.ts:export function greet(name: string): string { return "QA_DIFF_UPDATED " + name; }\n] [write-file:qa-new.txt:QA_NEW_FILE_BODY\n]';
    await sendChatTurn(page, editPrompt);
    await expect(page.getByText(/Wrote files:.*hello\.ts/)).toBeVisible();
    await waitForTurnIdle(page);

    // Open Git Diff tab from session header / File Tree sidebar and verify real diff output appears.
    await page.getByRole("button", { name: "Open Git Diff tab" }).click();
    await expect(page.getByRole("tab", { name: /Diff/i }).first()).toBeVisible();
    await expect(page.getByText("hello.ts").first()).toBeVisible();
    await expect(page.getByText(/\+.*QA_DIFF_UPDATED/).first()).toBeVisible();
  });
});
