import fs from "node:fs";
import path from "node:path";
import {
  REPO_ROOT,
  archiveQAArtifacts,
  isPidAlive,
  startQAEnv,
  stopQAEnv,
  type QAEnvMetadata,
  type QAMode,
} from "./qa-env.js";
import { generateTOTP } from "./totp.js";

const ACTIVE_ENV_FILE = path.join(REPO_ROOT, "artifacts", "qa", ".active-env.json");

function parseArgs(argv: string[]) {
  const cmd = argv[0] ?? "status";
  let mode: QAMode = "fake";
  let skipBuild = false;
  let keepDir = false;
  let agyBinary: string | undefined;

  for (let i = 1; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--mode" && argv[i + 1]) {
      const m = argv[++i];
      if (m !== "fake" && m !== "live-agy") {
        throw new Error(`Invalid --mode ${m} (expected fake or live-agy)`);
      }
      mode = m;
    } else if (arg === "--skip-build") {
      skipBuild = true;
    } else if (arg === "--keep-dir") {
      keepDir = true;
    } else if (arg === "--agy-binary" && argv[i + 1]) {
      agyBinary = argv[++i];
    } else {
      throw new Error(`Unknown argument: ${arg}`);
    }
  }
  return { cmd, mode, skipBuild, keepDir, agyBinary };
}

function readActiveMeta(): QAEnvMetadata | null {
  if (!fs.existsSync(ACTIVE_ENV_FILE)) return null;
  try {
    return JSON.parse(fs.readFileSync(ACTIVE_ENV_FILE, "utf8")) as QAEnvMetadata;
  } catch {
    return null;
  }
}

async function main() {
  const { cmd, mode, skipBuild, keepDir, agyBinary } = parseArgs(process.argv.slice(2));

  if (cmd === "up") {
    const existing = readActiveMeta();
    if (existing && (isPidAlive(existing.hubPid) || isPidAlive(existing.agentPid))) {
      throw new Error(
        `A QA environment (${existing.runId}) is already running at ${existing.hubUrl}. Run 'pnpm --dir e2e env:down' first.`,
      );
    }
    const handle = await startQAEnv({ mode, skipBuild, keepDir, agyBinary });
    const meta: QAEnvMetadata = {
      runId: handle.runId,
      mode: handle.mode,
      qaDir: handle.qaDir,
      hubUrl: handle.hubUrl,
      password: handle.password,
      vaultPassphrase: handle.vaultPassphrase,
      totpSecret: handle.totpSecret,
      ownerFingerprint: handle.ownerFingerprint,
      machineId: handle.machineId,
      machineName: handle.machineName,
      workspaceRoot: handle.workspaceRoot,
      repoDir: handle.repoDir,
      remoteDir: handle.remoteDir,
      agentConfigDir: handle.agentConfigDir,
      agyBrainDir: handle.agyBrainDir,
      liveAgyAppDataDir: handle.liveAgyAppDataDir,
      hydraBin: handle.hydraBin,
      controlSockPath: handle.controlSockPath,
      hubLogPath: handle.hubLogPath,
      agentLogPath: handle.agentLogPath,
      hubPid: handle.hubPid,
      agentPid: handle.agentPid,
      artifactsDir: handle.artifactsDir,
    };
    fs.mkdirSync(path.dirname(ACTIVE_ENV_FILE), { recursive: true });
    fs.writeFileSync(ACTIVE_ENV_FILE, JSON.stringify(meta, null, 2));

    // Unref child processes so CLI exits cleanly while detached QA processes keep running.
    handle.hubProc.unref();
    handle.agentProc.unref();

    console.log(
      JSON.stringify(
        {
          status: "up",
          runId: meta.runId,
          mode: meta.mode,
          hubUrl: meta.hubUrl,
          machineId: meta.machineId,
          machineName: meta.machineName,
          repoDir: meta.repoDir,
          hubPid: meta.hubPid,
          agentPid: meta.agentPid,
          currentTotp: generateTOTP(meta.totpSecret),
          activeEnvFile: ACTIVE_ENV_FILE,
        },
        null,
        2,
      ),
    );
    return;
  }

  if (cmd === "status") {
    const meta = readActiveMeta();
    if (!meta) {
      console.log(JSON.stringify({ status: "down" }, null, 2));
      return;
    }
    console.log(
      JSON.stringify(
        {
          status: isPidAlive(meta.hubPid) && isPidAlive(meta.agentPid) ? "up" : "degraded",
          runId: meta.runId,
          mode: meta.mode,
          hubUrl: meta.hubUrl,
          machineId: meta.machineId,
          hubAlive: isPidAlive(meta.hubPid),
          agentAlive: isPidAlive(meta.agentPid),
          currentTotp: generateTOTP(meta.totpSecret),
        },
        null,
        2,
      ),
    );
    return;
  }

  if (cmd === "down") {
    const meta = readActiveMeta();
    if (!meta) {
      console.log("No active QA environment found.");
      return;
    }
    const archived = archiveQAArtifacts(meta, {
      status: "stopped",
      summary: "Stopped via `pnpm --dir e2e env:down`.",
    });
    await stopQAEnv(meta, { keepDir });
    fs.rmSync(ACTIVE_ENV_FILE, { force: true });
    console.log(`Stopped QA environment ${meta.runId}. Archived logs to ${archived}`);
    return;
  }

  throw new Error(`Unknown command: ${cmd} (expected up, status, or down)`);
}

main().catch((err) => {
  console.error(err instanceof Error ? err.message : String(err));
  process.exit(1);
});
