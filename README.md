# Hydra

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Self-hosted remote control plane and AI-native Bot orchestrator for your native CLI coding agents.**

Drive **`codex`**, **`agy`**, **`omp`**, and **`kimi-code`** running on your home workstation, laptop, or headless Linux servers—straight from your phone or browser—without giving up native CLI capabilities or uploading your code to a third-party cloud.

![Hydra Multi-CLI Desktop Workbench with Native Session Approval and Live Git Diff](docs/assets/workbench-native-cli.png)

---

## What Makes Hydra Different

### 1. Native CLI First — A Thin Adapter, Not a Walled Garden
Most remote coding tools force you into a proprietary desktop wrapper that breaks on headless servers or strips away your CLI's real features. Hydra takes the opposite approach:

- **100% Native CLI Runtime**: Connects directly to the official CLI protocols (**ACP** stdio JSON-RPC for `agy`, `omp`, `kimi-code`; **App-Server** stdio for `codex`). You keep your native models, slash commands, skills, permissions, and checkpoints—on macOS desktops and headless Linux servers alike.
- **Mobile & Desktop Workbench**: Stream clean Markdown responses anywhere (thinking traces and raw tool noise are stripped locally on your machine), respond to structured **tool approval & Q&A cards** in one tap, hot-swap **Model / Effort / Permission / Agent Mode** mid-session, inspect read-only **Files & Git Diff**, or **Takeover Native** from a local `tmux` session.
- **Zero Inbound Ports**: Each machine runs a lightweight `agent-server` daemon that dials outbound over WSS to your Hub—no public IP, VPN, or firewall holes required on your dev boxes.

### 2. AI-Native Workflows & Your Own Autonomous Bot Army
Stop wiring fragile pipelines or hand-editing boilerplate YAML. In Hydra, **everything revolves around natural conversation with your native CLI session**:

1. **Describe the Bot Army You Want**: Open any native session and say what you need—e.g. *"Set up parallel dev Bots on isolated worktrees, an independent read-only Codex reviewer, a serial feature-branch merger, and a release Bot that asks for my sign-off before touching `dev`."*
2. **Self-Configuring via Bundled Skills**: Synced automatically into your CLIs (`hydra-bot-init`, `hydra-dispatch`, `hydra-task-ops`), your agent queries the live engine schema (`hydra bot schema`), scaffolds `.hydra/` (`task-types.yaml`, `bot.yaml`, `SOUL.md`, `MEMORY.md`), validates the graph (`hydra bot validate`), and dispatches structured **Task Groups** for you.
3. **Highly Parallel, Worktree-Isolated Execution**: Every Bot runs in its own managed `git worktree` (`worktree`, `inherit_worktree`, `branch_worktree`) or scoped non-Git workspace (`direct`, `readonly`, `none`), so multiple Bots code, test, and review in parallel without colliding.
4. **Deterministic Guardrails & 1-Click Human Sign-Off**:
   - **Cross-bot resource locks** (`budget.locks`) serialize shared branches, deploys, or GPUs across different Bots automatically.
   - **Chain-aware fan-in** (`--depends-mode chain`) waits for an entire `dev -> review -> merge` subtree before triggering final integration.
   - **Verification gates** run your test/build suite (`go test -race ./...`, `pnpm test`, etc.) before a Bot can mark work complete.
   - **`Needs You` Inbox** surfaces 1-click **Ed25519 batch approvals** for Task Groups, final merges, and escalations—with offline push notifications via **`ntfy`**, **`bark`**, or **`webhook`**.

![Hydra Autonomous Bot Army, Parallel Worktree Task Groups, and 1-Click Ed25519 Approvals](docs/assets/bot-army-tasks.png)

> Built-in starter packs: `feature-branch-flow`, `dev-pr-flow`, `solo`, `cron-ops`, and `pr-ci-hardened`. See the [Bots & Typed Task Hub Guide](docs/bots-guide.md) for full details.

### 3. Zero-Trust by Design
- **Pure Relay Hub**: Your public Hub stores **zero** session transcripts, project names, or source files on disk—it handles auth and relays frames strictly in memory.
- **End-to-End Ed25519 Verification**: Every write action (prompts, approvals, Bot trust, task group sign-offs) is signed in your browser with a non-extractable Web Crypto Vault key and independently verified locally by `agent-server`'s `ControlGuard` (replay nonces, clock skew checks, path/CLI allowlists, local audit log, emergency `readonly` kill switch, and **zero generic shell RPC**).
- **Tamper-Evident Bot Trust**: `agent-server` locks every Bot to a SHA-256 fingerprint of its `bot.yaml`, `SOUL.md`, and Task Types—any edit requires explicit Owner Ed25519 re-trust.
- **1-Click OTA Fleet Updates**: Upgrade your Hub and connected machines directly from Web Settings with SHA-256 verification and automatic health-checked rollback.

---

## Quick Start

Hydra supports both **100% local single-machine use** (no VPS, domain, or HTTPS proxy required—browsers treat `http://127.0.0.1` and `http://localhost` as a Secure Context for Ed25519 Vault signing) and **remote self-hosted deployment** across multiple machines.

---

### Option A — Local-Only Setup (Single Mac or Linux Machine)

Want to try Hydra or run autonomous Bot teams strictly on your own laptop/workstation without a server? Paste this prompt into your local coding agent (`codex`, `agy`, `omp`, or `kimi-code`) to set up both the local Hub (`http://127.0.0.1:8080`) and `agent-server` + `hydra` in one go:

```text
Please set up Hydra for local-only use on this machine (repo: https://github.com/66Ronghua99/Hydra.git), running both Hub and agent-server locally on http://127.0.0.1:8080 (no VPS, domain, or Caddy needed).
1. Ask me for: (a) the allowed project root directories (allowed_roots), (b) whether to download prebuilt release binaries (hydra-hub-<os>-<arch>.tar.gz + hydra-agent-<os>-<arch>.tar.gz) or build from source, and (c) whether to configure boot-time auto-start for agent-server.
2. Detect my OS/arch (macOS/Linux; note WSL2 is required on Windows) and installed coding CLIs (codex, agy, omp, kimi).
3. Clone the repo (if not already present) and install `hub`, `agent-server`, and `hydra` (with SHA-256 verification from GitHub Releases, or by building from source if requested), ensuring `hydra` is in PATH (e.g. ~/.local/bin/hydra).
4. Guide me to run `./scripts/init-hub.sh` interactively so I can set my Owner login password and Vault passphrase myself (never ask me to paste passwords into chat), and remind me to save the TOTP Secret, Owner Public Key Fingerprint, and 8 Recovery Codes.
5. Start the local Hub with `./scripts/start-hub-dev.sh` (listens on 127.0.0.1:8080 with --secure-cookies=false) and verify `http://127.0.0.1:8080/healthz` responds.
6. Ask me to open http://127.0.0.1:8080 in my browser, sign in, generate a one-time Pairing Token in Settings -> Machines, and provide the Pairing Token and Owner Public Key Fingerprint.
7. Run `agent-server enroll --hub http://127.0.0.1:8080 --token <TOKEN> --owner-pubkey <FINGERPRINT> --name local --allowed-roots <ROOTS>`, then run `agent-server skills sync`.
8. Start `agent-server` (via `./scripts/install-agent-service.sh` if I want auto-start, or `agent-server serve` otherwise) and verify this machine appears online in the local Hub.
9. Never print, log, or commit ~/.hydra/machine.key or any sensitive credentials.
```

<details>
<summary><strong>Manual Local-Only Setup Steps</strong></summary>

1. Download `hydra-hub-<os>-<arch>.tar.gz` and `hydra-agent-<os>-<arch>.tar.gz` from GitHub Releases into `bin/` (or build from source—see *Building from Source* below).
2. Initialize and start the local Hub (listens on `127.0.0.1:8080`, no Caddy needed):
   ```bash
   ./scripts/init-hub.sh
   ./scripts/start-hub-dev.sh
   ```
3. Open `http://127.0.0.1:8080` (or `http://localhost:8080`), sign in with your password + TOTP, and generate a one-time **Pairing Token** in **Settings -> Machines**.
4. Enroll and start `agent-server` on the same machine:
   ```bash
   ./bin/agent-server enroll \
     --hub http://127.0.0.1:8080 \
     --token <PAIRING_TOKEN> \
     --owner-pubkey <OWNER_PUBKEY_FINGERPRINT> \
     --name local \
     --allowed-roots /path/to/your/projects

   ./bin/agent-server skills sync
   ./bin/agent-server serve
   # Or install as a persistent background service:
   # ./scripts/install-agent-service.sh
   ```

</details>

---

### Option B — Remote Deployment (VPS + Multiple Machines)

#### Step 1 — Deploy the Hub on Your Server (One-Line Install)

Run this on any Linux VPS (Ubuntu/Debian/RHEL/Fedora/Arch) with a domain pointed at it. The installer downloads the prebuilt Hub release tarball (`hydra-hub-<os>-<arch>.tar.gz`, with the Web UI embedded and SHA-256 checked—no Go or Node.js required on the server), initializes your Owner credentials & TOTP, automatically installs and configures **Caddy** for HTTPS/WSS, and registers a persistent **`systemd`** service ready for 1-click OTA updates:

```bash
curl -fsSL https://raw.githubusercontent.com/66Ronghua99/Hydra/main/scripts/install-hub.sh | bash -s -- --domain hub.example.com
```

> **Trying the latest `dev` channel or running without Caddy (e.g. behind your own HTTPS reverse proxy or SSH tunnel)?**
> ```bash
> curl -fsSL https://raw.githubusercontent.com/66Ronghua99/Hydra/dev/scripts/install-hub.sh | bash -s -- --channel dev --no-caddy
> ```
> *Note: Browser Web Crypto (Ed25519 Vault signing) requires a Secure Context (`https://` or `http://localhost` / `http://127.0.0.1` via SSH port forwarding).*

Save the **TOTP Secret**, **Owner Public Key Fingerprint**, and **8 Recovery Codes** printed once during setup, then open `https://hub.example.com`, sign in, and generate a one-time **Pairing Token** in **Settings -> Machines**.

---

#### Step 2 — Connect Any Dev Machine (Copy-Paste to Your Coding Agent)

Already using `codex`, `agy`, `omp`, or `kimi-code` on your Mac or Linux machine? Just paste this prompt into your agent—it will install `agent-server` + `hydra`, enroll your machine, sync the bundled Bot skills, and configure boot-time auto-start (`launchd` / `systemd --user`):

```text
Please install and connect Hydra agent-server on this machine (repo: https://github.com/66Ronghua99/Hydra.git).
1. Ask me for: (a) my Hub URL, (b) a one-time Pairing Token, (c) my Owner Public Key Fingerprint, (d) the allowed project root directories (allowed_roots), and (e) whether to download prebuilt release binaries (hydra-agent-<os>-<arch>.tar.gz containing agent-server + hydra) or build from source.
2. Detect my OS/arch and installed coding CLIs (codex, agy, omp, kimi).
3. Install both `agent-server` and `hydra` (from GitHub Releases with SHA-256 verification of `hydra-agent-<os>-<arch>.tar.gz`, or by building `./cmd/agent-server` and `./cmd/hydra` with Go if requested) and ensure `hydra` is in PATH (e.g. ~/.local/bin/hydra).
4. Run `agent-server enroll --hub <HUB_URL> --token <TOKEN> --owner-pubkey <FINGERPRINT> --name <HOSTNAME> --allowed-roots <ROOTS>`.
5. Run `agent-server skills sync` so my local coding CLIs get the bundled Hydra Bot/Workflow skills (hydra-bot-init, hydra-dispatch, hydra-task-ops).
6. Configure persistent auto-start on boot using `./scripts/install-agent-service.sh` (macOS LaunchAgent or Linux systemd --user with linger enabled) and verify the daemon is running and connected to the Hub.
7. Never print, log, or commit ~/.hydra/machine.key or any sensitive credentials.
```

Once connected, open your Hub in a desktop or mobile browser, start a native CLI session, and tell your agent:

> *"Set up a Bot army for this repository and dispatch my next feature in parallel worktrees."*

---

<details>
<summary><strong>Building from Source & Development Verification</strong></summary>

Requires **Go 1.26+** and **Node.js 22+ / pnpm 10+** (Node/pnpm is only needed when building the Hub Web UI).

```bash
git clone https://github.com/66Ronghua99/Hydra.git
cd Hydra

# Build Web UI (embedded into Hub via go:embed)
pnpm install
pnpm --dir web build

# Build Hub, Agent Server, and hydra CLI
mkdir -p bin
go build -o bin/hub ./cmd/hub
go build -o bin/agent-server ./cmd/agent-server
go build -o bin/hydra ./cmd/hydra

# Initialize & install Hub as a persistent OS service
./scripts/init-hub.sh
./scripts/setup-caddy.sh hub.example.com
./scripts/install-hub-service.sh --public-url https://hub.example.com --system
```

Run the test suites (see [AGENTS.md](AGENTS.md) for architecture invariants and contributor guidelines):

```bash
go test -race ./...
go vet ./...
pnpm --dir packages/protocol-ts test
pnpm --dir web test
pnpm --dir web build
```

</details>

---

## License

Released under the [MIT License](LICENSE).
