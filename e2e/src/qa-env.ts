import { spawn, spawnSync, type ChildProcess } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import YAML from "yaml";
import { generateTOTP } from "./totp.js";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
export const REPO_ROOT = path.resolve(__dirname, "../..");

export type QAMode = "fake" | "live-agy";

export interface QAEnvOptions {
  mode?: QAMode;
  skipBuild?: boolean;
  keepDir?: boolean;
  machineName?: string;
  agyBinary?: string;
  runId?: string;
}

export interface QAEnvMetadata {
  runId: string;
  mode: QAMode;
  qaDir: string;
  hubUrl: string;
  password: string;
  vaultPassphrase: string;
  totpSecret: string;
  ownerFingerprint: string;
  machineId: string;
  machineName: string;
  workspaceRoot: string;
  repoDir: string;
  remoteDir: string;
  agentConfigDir: string;
  agyBrainDir: string;
  liveAgyAppDataDir?: string;
  hydraBin: string;
  controlSockPath: string;
  hubLogPath: string;
  agentLogPath: string;
  hubPid: number;
  agentPid: number;
  artifactsDir: string;
}

export interface QAEnvHandle extends QAEnvMetadata {
  hubProc: ChildProcess;
  agentProc: ChildProcess;
}

function getFreePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on("error", reject);
    srv.listen(0, "127.0.0.1", () => {
      const addr = srv.address();
      if (!addr || typeof addr === "string") {
        srv.close(() => reject(new Error("failed to allocate free loopback port")));
        return;
      }
      const { port } = addr;
      srv.close((err) => (err ? reject(err) : resolve(port)));
    });
  });
}

function runChecked(
  cmd: string,
  args: string[],
  opts: { cwd?: string; env?: NodeJS.ProcessEnv; label?: string } = {},
): string {
  const res = spawnSync(cmd, args, {
    cwd: opts.cwd ?? REPO_ROOT,
    env: opts.env ?? process.env,
    encoding: "utf8",
    maxBuffer: 16 * 1024 * 1024,
  });
  if (res.error) {
    throw new Error(`${opts.label ?? cmd} spawn failed: ${res.error.message}`);
  }
  if (res.status !== 0) {
    const out = [res.stdout, res.stderr].filter(Boolean).join("\n").trim();
    throw new Error(`${opts.label ?? cmd} exited with code ${res.status}:\n${out}`);
  }
  return res.stdout ?? "";
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function waitForHTTP(url: string, timeoutMs: number): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  let lastErr = "";
  while (Date.now() < deadline) {
    try {
      const resp = await fetch(url);
      if (resp.ok) {
        return;
      }
      lastErr = `HTTP ${resp.status}`;
    } catch (err) {
      lastErr = err instanceof Error ? err.message : String(err);
    }
    await sleep(150);
  }
  throw new Error(`Timed out waiting for ${url} (${lastErr})`);
}

function extractCookies(resp: Response): string {
  const setCookies =
    typeof resp.headers.getSetCookie === "function"
      ? resp.headers.getSetCookie()
      : (resp.headers.get("set-cookie")?.split(/,(?=[^;]+=)/) ?? []);
  return setCookies
    .map((c) => c.split(";")[0]?.trim())
    .filter(Boolean)
    .join("; ");
}

async function hubLogin(hubUrl: string, password: string, totpSecret: string): Promise<string> {
  const resp = await fetch(`${hubUrl}/api/auth/login`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      password,
      totp_code: generateTOTP(totpSecret),
      device_label: "qa-harness",
    }),
  });
  if (!resp.ok) {
    const body = await resp.text();
    throw new Error(`QA hub login failed (${resp.status}): ${body}`);
  }
  const cookie = extractCookies(resp);
  if (!cookie) {
    throw new Error("QA hub login returned no auth cookies");
  }
  return cookie;
}

async function mintPairingToken(
  hubUrl: string,
  cookie: string,
): Promise<{ token: string; ownerFingerprint: string }> {
  const resp = await fetch(`${hubUrl}/api/machines/pairing-token`, {
    method: "POST",
    headers: { Cookie: cookie },
  });
  if (!resp.ok) {
    const body = await resp.text();
    throw new Error(`Mint pairing token failed (${resp.status}): ${body}`);
  }
  const data = (await resp.json()) as { token?: string; owner_fingerprint?: string };
  if (!data.token || !data.owner_fingerprint) {
    throw new Error(`Unexpected pairing-token payload: ${JSON.stringify(data)}`);
  }
  return { token: data.token, ownerFingerprint: data.owner_fingerprint };
}

async function waitForMachineOnline(
  hubUrl: string,
  cookie: string,
  machineId: string,
  timeoutMs: number,
): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  let lastSnapshot = "";
  while (Date.now() < deadline) {
    try {
      const resp = await fetch(`${hubUrl}/api/machines`, {
        headers: { Cookie: cookie },
      });
      if (resp.ok) {
        const data = (await resp.json()) as {
          machines?: Array<{ machine_id?: string; id?: string; online?: boolean }>;
        };
        const found = data.machines?.find((m) => (m.machine_id ?? m.id) === machineId);
        if (found?.online) {
          return;
        }
        lastSnapshot = JSON.stringify(data.machines ?? []);
      } else {
        lastSnapshot = `HTTP ${resp.status}`;
      }
    } catch (err) {
      lastSnapshot = err instanceof Error ? err.message : String(err);
    }
    await sleep(200);
  }
  throw new Error(`Timed out waiting for machine ${machineId} to connect (last: ${lastSnapshot})`);
}

function initDisposableGitRepo(repoDir: string, remoteDir: string): void {
  fs.mkdirSync(repoDir, { recursive: true });
  fs.mkdirSync(remoteDir, { recursive: true });
  runChecked("git", ["init", "--bare", remoteDir], { label: "git init --bare" });
  runChecked("git", ["init", "-b", "main", repoDir], { label: "git init demo-repo" });
  runChecked("git", ["config", "user.name", "Hydra QA"], { cwd: repoDir });
  runChecked("git", ["config", "user.email", "qa@hydra.local"], { cwd: repoDir });

  fs.writeFileSync(
    path.join(repoDir, "README.md"),
    "# Hydra QA Demo Repo\n\nDisposable workspace for isolated end-to-end tests.\n",
  );
  fs.writeFileSync(
    path.join(repoDir, "hello.ts"),
    'export function greet(name: string): string {\n  return `Hello, ${name}!`;\n}\n',
  );
  fs.writeFileSync(path.join(repoDir, ".gitignore"), ".env\n*.key\n");

  runChecked("git", ["add", "."], { cwd: repoDir });
  runChecked("git", ["commit", "-m", "Initial QA fixture commit"], { cwd: repoDir });
  runChecked("git", ["remote", "add", "origin", remoteDir], { cwd: repoDir });
  runChecked("git", ["push", "-u", "origin", "main"], { cwd: repoDir });

  // Untracked secret fixtures for read-only file guard tests.
  fs.writeFileSync(path.join(repoDir, ".env"), "QA_SECRET_VALUE=must-never-be-read\n");
  fs.writeFileSync(path.join(repoDir, "secret.key"), "PRIVATE-QA-KEY-DO-NOT-READ\n");
}

function resolveLiveAgyBinary(override?: string): string {
  if (override && override.trim() !== "") {
    return override.trim();
  }
  const found = spawnSync("which", ["agy"], { encoding: "utf8" });
  if (found.status === 0 && found.stdout.trim() !== "") {
    return found.stdout.trim();
  }
  throw new Error("live-agy mode requires `agy` in PATH (or pass --agy-binary)");
}

function writeLiveAgyWrapper(binDir: string, realAgyBin: string, appDataName: string): string {
  const wrapperPath = path.join(binDir, "live-agy-wrapper");
  const script = [
    "#!/usr/bin/env bash",
    "set -euo pipefail",
    `REAL_AGY=${JSON.stringify(realAgyBin)}`,
    `APP_DATA_DIR=${JSON.stringify(appDataName)}`,
    'if [[ "${1:-}" == "acp" ]]; then',
    "  shift",
    '  for arg in "$@"; do',
    '    if [[ "$arg" == "--app-data-dir" || "$arg" == --app-data-dir=* ]]; then',
    '      exec "${REAL_AGY}" acp "$@"',
    "    fi",
    "  done",
    '  exec "${REAL_AGY}" acp --app-data-dir "${APP_DATA_DIR}" "$@"',
    "fi",
    'exec "${REAL_AGY}" "$@"',
    "",
  ].join("\n");
  fs.writeFileSync(wrapperPath, script, { mode: 0o755 });
  return wrapperPath;
}

function buildBinaries(binDir: string, skipBuild: boolean): void {
  fs.mkdirSync(binDir, { recursive: true });
  if (!skipBuild) {
    runChecked("pnpm", ["--dir", "web", "build"], { label: "pnpm --dir web build" });
  }
  const targets: Array<[string, string]> = [
    ["hub", "./cmd/hub"],
    ["agent-server", "./cmd/agent-server"],
    ["hydra", "./cmd/hydra"],
    ["fake-acp", "./cmd/fake-acp"],
  ];
  for (const [name, pkg] of targets) {
    runChecked("go", ["build", "-o", path.join(binDir, name), pkg], {
      label: `go build ${pkg}`,
    });
  }
}

function spawnLogged(
  cmd: string,
  args: string[],
  logPath: string,
  env: NodeJS.ProcessEnv,
): ChildProcess {
  fs.mkdirSync(path.dirname(logPath), { recursive: true });
  const fd = fs.openSync(logPath, "a");
  const child = spawn(cmd, args, {
    cwd: REPO_ROOT,
    env,
    detached: true,
    stdio: ["ignore", fd, fd],
  });
  fs.closeSync(fd);
  return child;
}

export function isPidAlive(pid: number): boolean {
  if (!Number.isInteger(pid) || pid <= 0) return false;
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

export async function killProcessGroup(pid: number, graceMs: number = 4000): Promise<void> {
  if (!Number.isInteger(pid) || pid <= 0) return;
  const signalGroup = (sig: NodeJS.Signals) => {
    try {
      process.kill(-pid, sig);
    } catch {
      try {
        process.kill(pid, sig);
      } catch {
        // Already exited.
      }
    }
  };
  signalGroup("SIGTERM");
  const deadline = Date.now() + graceMs;
  while (Date.now() < deadline) {
    if (!isPidAlive(pid)) {
      return;
    }
    await sleep(100);
  }
  signalGroup("SIGKILL");
}

function tailFile(filePath: string, maxBytes: number = 128 * 1024): string {
  try {
    const stat = fs.statSync(filePath);
    const start = Math.max(0, stat.size - maxBytes);
    const fd = fs.openSync(filePath, "r");
    try {
      const buf = Buffer.alloc(stat.size - start);
      fs.readSync(fd, buf, 0, buf.length, start);
      return buf.toString("utf8");
    } finally {
      fs.closeSync(fd);
    }
  } catch {
    return "";
  }
}

export function archiveQAArtifacts(
  meta: Pick<
    QAEnvMetadata,
    "runId" | "mode" | "hubUrl" | "machineId" | "machineName" | "hubLogPath" | "agentLogPath" | "artifactsDir"
  >,
  extra: { status?: string; summary?: string; files?: Array<{ name: string; srcPath: string }> } = {},
): string {
  fs.mkdirSync(meta.artifactsDir, { recursive: true });
  const logsOutDir = path.join(meta.artifactsDir, "logs");
  fs.mkdirSync(logsOutDir, { recursive: true });

  const hubTail = tailFile(meta.hubLogPath);
  if (hubTail) {
    fs.writeFileSync(path.join(logsOutDir, "hub.log"), hubTail);
  }
  const agentTail = tailFile(meta.agentLogPath);
  if (agentTail) {
    fs.writeFileSync(path.join(logsOutDir, "agent-server.log"), agentTail);
  }
  for (const f of extra.files ?? []) {
    if (fs.existsSync(f.srcPath)) {
      fs.copyFileSync(f.srcPath, path.join(meta.artifactsDir, f.name));
    }
  }

  const reportLines = [
    `# Hydra QA Run Report (${meta.runId})`,
    "",
    `- **Status**: ${extra.status ?? "completed"}`,
    `- **Mode**: \`${meta.mode}\``,
    `- **Hub URL**: \`${meta.hubUrl}\``,
    `- **Machine**: \`${meta.machineName}\` (\`${meta.machineId}\`)`,
    `- **Archived At**: ${new Date().toISOString()}`,
    "",
  ];
  if (extra.summary) {
    reportLines.push("## Summary", "", extra.summary, "");
  }
  fs.writeFileSync(path.join(meta.artifactsDir, "report.md"), reportLines.join("\n"));
  return meta.artifactsDir;
}

export async function startQAEnv(opts: QAEnvOptions = {}): Promise<QAEnvHandle> {
  const mode: QAMode = opts.mode ?? ((process.env.HYDRA_QA_MODE as QAMode) || "fake");
  const skipBuild = opts.skipBuild ?? process.env.HYDRA_QA_SKIP_BUILD === "1";
  const machineName = opts.machineName ?? (mode === "live-agy" ? "qa-mac-live" : "qa-mac");
  const runId =
    opts.runId ??
    `${new Date().toISOString().replace(/[:.]/g, "-")}-${crypto.randomBytes(3).toString("hex")}`;

  // Prefer /tmp on Unix so macOS Unix domain socket paths (e.g. runtime-broker-v1.sock)
  // stay well under the 104-byte sun_path limit (os.tmpdir() under /var/folders/... is too long).
  const tmpBase = process.platform === "win32" ? os.tmpdir() : "/tmp";
  const rawQaDir = fs.mkdtempSync(path.join(tmpBase, "hqa-"));
  const qaDir = fs.realpathSync(rawQaDir);
  const binDir = path.join(qaDir, "bin");
  const agentConfigDir = path.join(qaDir, "agent");
  const workspaceRoot = path.join(qaDir, "workspace");
  const repoDir = path.join(workspaceRoot, "demo-repo");
  const remoteDir = path.join(qaDir, "remotes", "demo-repo.git");
  const liveAgyAppDataName = mode === "live-agy" ? `hydra-qa-${runId}` : undefined;
  const liveAgyAppDataDir =
    liveAgyAppDataName !== undefined
      ? path.join(os.homedir(), ".gemini", liveAgyAppDataName)
      : undefined;
  const agyBrainDir =
    liveAgyAppDataDir !== undefined
      ? path.join(liveAgyAppDataDir, "brain")
      : path.join(qaDir, "agy-brain");
  const tmuxDir = path.join(qaDir, "tmux");
  const logsDir = path.join(qaDir, "logs");
  const hubDbPath = path.join(qaDir, "hub.db");
  const hubLogPath = path.join(logsDir, "hub.log");
  const agentLogPath = path.join(logsDir, "agent-server.log");
  const artifactsDir = path.join(REPO_ROOT, "artifacts", "qa", runId);

  fs.mkdirSync(tmuxDir, { recursive: true });
  fs.mkdirSync(logsDir, { recursive: true });
  fs.mkdirSync(agyBrainDir, { recursive: true });
  for (const emptySub of ["empty-codex", "empty-omp", "empty-kimi"]) {
    fs.mkdirSync(path.join(qaDir, emptySub), { recursive: true });
  }

  let hubProc: ChildProcess | undefined;
  let agentProc: ChildProcess | undefined;

  try {
    buildBinaries(binDir, skipBuild);
    initDisposableGitRepo(repoDir, remoteDir);

    const password = "qa-owner-password-1234";
    const vaultPassphrase = "qa-vault-passphrase-5678";

    const initOut = runChecked(
      path.join(binDir, "hub"),
      [
        "init",
        "--db",
        hubDbPath,
        "--password",
        password,
        "--vault-passphrase",
        vaultPassphrase,
      ],
      { label: "hub init" },
    );

    const totpMatch = initOut.match(/TOTP Secret \(add to authenticator app\):\s*([A-Z2-7]+)/i);
    const fpMatch = initOut.match(/Owner Public Key Fingerprint:\s*(\S+)/);
    if (!totpMatch?.[1] || !fpMatch?.[1]) {
      throw new Error(`Failed to parse hub init output:\n${initOut}`);
    }
    const totpSecret = totpMatch[1].trim();
    const ownerFingerprint = fpMatch[1].trim();

    const port = await getFreePort();
    const addr = `127.0.0.1:${port}`;
    const hubUrl = `http://${addr}`;

    hubProc = spawnLogged(
      path.join(binDir, "hub"),
      [
        "serve",
        "--db",
        hubDbPath,
        "--addr",
        addr,
        "--public-url",
        hubUrl,
        "--secure-cookies=false",
      ],
      hubLogPath,
      { ...process.env },
    );

    await waitForHTTP(`${hubUrl}/healthz`, 15_000);
    const cookie = await hubLogin(hubUrl, password, totpSecret);
    const pairing = await mintPairingToken(hubUrl, cookie);

    runChecked(
      path.join(binDir, "agent-server"),
      [
        "enroll",
        "--config-dir",
        agentConfigDir,
        "--hub",
        hubUrl,
        "--token",
        pairing.token,
        "--owner-pubkey",
        pairing.ownerFingerprint,
        "--name",
        machineName,
        "--allowed-roots",
        workspaceRoot,
      ],
      { label: "agent-server enroll" },
    );

    const configPath = path.join(agentConfigDir, "config.yaml");
    const cfgDoc = YAML.parse(fs.readFileSync(configPath, "utf8")) as Record<string, any>;
    const machineId = String(cfgDoc.machine_id ?? "").trim();
    if (!machineId) {
      throw new Error("Enrolled config.yaml missing machine_id");
    }

    const agyBinaryPath =
      mode === "live-agy" && liveAgyAppDataName
        ? writeLiveAgyWrapper(binDir, resolveLiveAgyBinary(opts.agyBinary), liveAgyAppDataName)
        : path.join(binDir, "fake-acp");

    cfgDoc.enabled_clis = ["agy"];
    cfgDoc.accounts = {
      enabled: false,
      default_keepalive: false,
    };
    cfgDoc.cli_policies = {
      agy: {
        default_permission: "default",
        allow_full_access: false,
        binary_path: agyBinaryPath,
      },
    };
    fs.writeFileSync(configPath, YAML.stringify(cfgDoc), { mode: 0o600 });

    // Seed an isolated Global task type + trusted QA bot so Task Hub E2E exercises
    // real bot scheduling, live WS events, and Needs You approval resolution.
    const qaTaskTypes = [
      "version: 1",
      "types:",
      "  qa.check:",
      '    description: "Deterministic QA verification task"',
      "    fields:",
      "      note:",
      "        type: string",
      '        default: ""',
      '        description: "Optional QA note"',
      "",
    ].join("\n");
    fs.writeFileSync(path.join(agentConfigDir, "task-types.yaml"), qaTaskTypes);

    const qaBotDir = path.join(agentConfigDir, "bots", "qa-worker-bot");
    fs.mkdirSync(qaBotDir, { recursive: true });
    const qaBotYaml = [
      "id: qa-worker-bot",
      'name: "QA Worker Bot"',
      'description: "Isolated QA bot for Task Hub E2E verification"',
      "enabled: true",
      'accepts: ["qa.check"]',
      "emits: []",
      "runtime:",
      '  cli: "agy"',
      "  timeout_sec: 120",
      "workspace:",
      '  mode: "none"',
      "permissions:",
      '  cli_permission: "default"',
      "  actions:",
      "    emit_tasks: false",
      "    network: false",
      "    notify_owner: true",
      "  approval:",
      "    on_start: true",
      "    on_complete: false",
      "budget:",
      "  max_concurrency: 2",
      "  max_retries: 0",
      "  max_hops: 3",
      "",
    ].join("\n");
    fs.writeFileSync(path.join(qaBotDir, "bot.yaml"), qaBotYaml);
    fs.writeFileSync(
      path.join(qaBotDir, "SOUL.md"),
      "# QA Worker Bot\n\nDeterministic QA verification bot.\n",
    );
    fs.writeFileSync(path.join(qaBotDir, "MEMORY.md"), "# QA Bot Memory\n");

    runChecked(
      path.join(binDir, "agent-server"),
      ["bot-trust", "--dir", agentConfigDir, "--bot", "qa-worker-bot"],
      { label: "agent-server bot-trust qa-worker-bot" },
    );

    const agentEnv: NodeJS.ProcessEnv = {
      ...process.env,
      PATH: `${binDir}:${process.env.PATH ?? ""}`,
      TMUX_TMPDIR: tmuxDir,
      HYDRA_AGY_BRAIN_DIR: agyBrainDir,
      HYDRA_ORCA_AGY_SESSIONS_DIR: "off",
      HYDRA_CODEX_SESSIONS_DIR: path.join(qaDir, "empty-codex"),
      HYDRA_OMP_SESSIONS_DIR: path.join(qaDir, "empty-omp"),
      HYDRA_KIMI_DIR: path.join(qaDir, "empty-kimi"),
    };

    agentProc = spawnLogged(
      path.join(binDir, "agent-server"),
      ["serve", "--config-dir", agentConfigDir],
      agentLogPath,
      agentEnv,
    );

    await waitForMachineOnline(hubUrl, cookie, machineId, 20_000);

    const metadata: QAEnvMetadata = {
      runId,
      mode,
      qaDir,
      hubUrl,
      password,
      vaultPassphrase,
      totpSecret,
      ownerFingerprint,
      machineId,
      machineName,
      workspaceRoot,
      repoDir,
      remoteDir,
      agentConfigDir,
      agyBrainDir,
      liveAgyAppDataDir,
      hydraBin: path.join(binDir, "hydra"),
      controlSockPath: path.join(agentConfigDir, "run", "control.sock"),
      hubLogPath,
      agentLogPath,
      hubPid: hubProc.pid ?? -1,
      agentPid: agentProc.pid ?? -1,
      artifactsDir,
    };
    fs.writeFileSync(path.join(qaDir, "qa-env.json"), JSON.stringify(metadata, null, 2));

    return {
      ...metadata,
      hubProc,
      agentProc,
    };
  } catch (err) {
    if (agentProc?.pid) await killProcessGroup(agentProc.pid).catch(() => {});
    if (hubProc?.pid) await killProcessGroup(hubProc.pid).catch(() => {});
    const hubTail = tailFile(hubLogPath, 4096);
    const agentTail = tailFile(agentLogPath, 4096);
    const details = [
      err instanceof Error ? err.message : String(err),
      hubTail ? `--- hub.log ---\n${hubTail}` : "",
      agentTail ? `--- agent-server.log ---\n${agentTail}` : "",
    ]
      .filter(Boolean)
      .join("\n");
    if (!(opts.keepDir || process.env.HYDRA_QA_KEEP_DIR === "1")) {
      fs.rmSync(qaDir, { recursive: true, force: true });
      if (liveAgyAppDataDir && fs.existsSync(liveAgyAppDataDir)) {
        fs.rmSync(liveAgyAppDataDir, { recursive: true, force: true });
      }
    }
    throw new Error(details);
  }
}

export async function stopQAEnv(
  handle: Pick<QAEnvMetadata, "qaDir" | "liveAgyAppDataDir" | "hubPid" | "agentPid">,
  opts: { keepDir?: boolean } = {},
): Promise<void> {
  await killProcessGroup(handle.agentPid);
  await killProcessGroup(handle.hubPid);
  const keep = opts.keepDir ?? process.env.HYDRA_QA_KEEP_DIR === "1";
  if (!keep && handle.qaDir && fs.existsSync(handle.qaDir)) {
    fs.rmSync(handle.qaDir, { recursive: true, force: true });
  }
  if (!keep && handle.liveAgyAppDataDir && fs.existsSync(handle.liveAgyAppDataDir)) {
    fs.rmSync(handle.liveAgyAppDataDir, { recursive: true, force: true });
  }
}
