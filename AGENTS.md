# AGENTS.md — Contributor & Coding Agent Guide for Hydra

Hydra is an open-source, self-hosted remote control plane for managing CLI coding agent sessions (`agy`, `omp`, `kimi-code`, `codex`) across multiple development machines and headless Linux servers.

## 1. Architecture Overview

Hydra consists of three decoupled parts in one monorepo:

- **`cmd/hub` & `internal/hub` (Go)**: Single-binary public **Pure Relay Hub** (exposing only HTTPS/WSS on port `443`). Handles single-owner authentication (Password + TOTP, recovery codes, device revocation), per-machine Ed25519 challenge-response enrollment, streaming fan-out over outbound machine WSS tunnels, and pluggable offline push notifications (`ntfy`, `bark`, `webhook`). **Zero session transcripts, project names, or file contents are persisted on Hub disk.**
- **`cmd/agent-server`, `cmd/hydra` & `internal/agent` (Go)**: Lightweight per-machine daemon connecting outbound to the Hub plus the local `hydra` Typed Task Hub CLI. Implements `ControlGuard` (independent Ed25519 write-signature verification, replay protection, read-only kill switch, CLI/path allowlists, local audit log), native interactive `runtime` drivers (ACP stdio JSON-RPC for `agy`/`omp`/`kimi-code` and `codex app-server --stdio`), pluggable `AgentAdapter` plugins, `TmuxBridge`, server-aware idle/unread detection (`~/.hydra/state.db`), and read-only Project File Tree + Git Diff services.
- **`packages/protocol-ts` & `web/` (TypeScript + React + Tailwind)**: Shared wire protocol / Web Crypto signing package (`@hydra/protocol`, designed for reuse by a future React Native Android client) and a responsive Web UI embedded into the Hub binary via `go:embed`.

## 2. Hard Security & Design Invariants

Never violate these invariants when adding features or fixing bugs:

1. **Pure Relay Hub**: Never persist session lists, Markdown transcripts, project names, or file contents in Hub storage. Transient notification summaries must stay strictly in memory and be discarded after dispatch.
2. **Independent Write-Command Verification**: All control-plane write RPCs (`send_prompt`, `create_session`, `abort_session`, `set_session_config`, `respond_interaction`, `takeover_native`, `tmux_send_keys`, `set_machine_mode`) MUST be signed by the Owner's Ed25519 key on the client and verified locally by `agent-server`'s `ControlGuard` (including timestamp skew and replay nonce checks). Hub authentication alone is never sufficient to execute writes.
3. **Read-Only File Viewer Guards**: File browsing and reading (`internal/agent/files`) must remain strictly read-only, resolve symlinks (`filepath.EvalSymlinks`) before checking project + workspace allowlists, block secret filenames (`.env*`, `*.pem`, `*.key`, `id_rsa*`, etc.), enforce the 1 MiB text cap and 10 MiB cap for allowlisted magic-byte-verified safe previewable media, and reject non-allowlisted binary files.
4. **Content-Only Sync**: `AgentAdapter` implementations must strip `reasoning`, `tool_use`, `tool_result`, and system messages locally on `agent-server`. `last_content_seq` increments only on genuinely new, non-empty assistant Markdown `content`.
5. **No Generic Shell RPC**: Never expose an arbitrary command-execution endpoint on `agent-server`.
6. **Client Key Hygiene**: On Web, store trusted signing keys only as non-extractable (`extractable: false`) Web Crypto `CryptoKey` objects in IndexedDB—never in `localStorage`. Temporary sessions must keep keys strictly in RAM.

## 3. Repository & Open-Source Git Hygiene

This repository is maintained as a public open-source project from day one:

- **Tracked Docs**: `AGENTS.md`, `README.md`, `LICENSE`, and public user/developer docs belong in git.
- **Strictly Local / Ignored Files (NEVER stage, commit, or push)**:
  - `PROGRESS.md`, `MEMORY.md`, `NEXT_STEP.md`
  - `docs/superpowers/`, `docs/plans/`, `docs/specs/`, `artifacts/`
  - Local secrets, `.env*`, `*.key`, `*.pem`, `*.db`, `config.local.yaml`, `.hydra/`
- **No Unrequested Commits/Pushes**: In interactive sessions, agents must never run `git commit`, `git push`, `git reset --hard`, or rewrite git history unless explicitly instructed by a maintainer. **Autonomous Hydra Bot exception**: trusted Hydra Bots executing under `.hydra/bots/<id>/SOUL.md` ARE pre-authorized to run local `git commit` on their assigned isolated task worktree branch (or local non-`main` integration merges explicitly required by `SOUL.md`, such as `merge-bot` merging into `dev`) without asking for confirmation; they must still never run `git push`, `git reset --hard`, rewrite history, touch `main` directly, or stage/commit ignored/secret files.
- **Autonomous Bot Escalation Protocol**: When running as an autonomous Hydra Bot, NEVER invoke CLI built-in interactive question tools (`ask_question`, `ask_user_question`, `requestUserInput`, etc.)—those block silently inside the private runtime session and do not surface in the Hydra Task panel (`Needs You`). Whenever Owner clarification or approval is genuinely required, call `hydra task ask` and stop the turn immediately.
- **Clean Boundaries**: Keep files focused and small. Do not introduce dead wrappers, compatibility shims, commented-out code, or unrequested abstractions.

## 4. Development & Verification Commands

Run the narrowest relevant verification suite after every change, and the full suite before finishing a task:

```bash
# Go backend (Hub + Agent Server + Hydra CLI)
go test -race ./...
go vet ./...

# TypeScript protocol package & Web frontend
pnpm --dir packages/protocol-ts test
pnpm --dir web test
pnpm --dir web build
```

## 5. Mandatory Kimi Code CLI Review Workflow

Because Hydra is a security-sensitive, long-lived open-source codebase, **every non-trivial change, completed task, security-boundary edit, or PR candidate MUST be reviewed using Kimi Code CLI (`kimi`)** before being marked done.

### Required Review Commands

```bash
# Review all staged, unstaged, and untracked changes in the working tree
kimi -p "Review all uncommitted git changes (git diff and untracked files) for correctness, security, concurrency, and resource leaks. Do not modify any files."

# Review changes on a feature branch against main
kimi -p "Review git diff main...HEAD for correctness, security, concurrency, and resource leaks. Do not modify any files."

# Review a specific commit
kimi -p "Review git show <SHA> for correctness, security, concurrency, and resource leaks. Do not modify any files."
```

### Targeted Security / Domain Review Prompts

When modifying auth, cryptography, `ControlGuard`, `TmuxBridge`, `files`, `runtime`, or `AgentAdapter` parsers, pass a focused security review prompt:

```bash
kimi -p "Review all uncommitted git changes for auth bypass, Ed25519 canonicalization/replay flaws, path traversal or symlink escape, base64/MIME spoofing, race conditions, and resource leaks. Do not modify any files."
```

### Review Gate Policy

1. Run local tests (`go test -race ./...` / `pnpm test`) **first** so Kimi reviews working code.
2. Run `kimi -p ...` on the uncommitted diff (or branch diff against `main`).
3. Fix every blocking/high-severity finding (correctness, security, concurrency, contract mismatch) directly at the root cause.
4. Re-run tests and re-run `kimi` review until no blocking issues remain.
5. Do not silence warnings or bypass review findings without documenting a concrete technical justification.

## 6. Remote Self-Hosting & Safe Hot-Update Workflow (`agent-server`)

Coding agents frequently develop and debug Hydra remotely from inside a Hydra ACP / Codex session. Because native runtime CLIs (`agy acp`, `omp acp`, `kimi acp`, `codex app-server --stdio`) run as child process groups of `agent-server`, **never directly kill or synchronously restart `agent-server` from inside a remote session**—shutting down `agent-server` runs `rtMgr.Shutdown()`, which terminates its child ACP process group and will disconnect the machine before a naive shell restart command can launch the new binary.

### Installing the Persistent OS Service

Always run `agent-server` under an OS service manager so crash recovery and restarts happen outside the ACP process tree:

```bash
# macOS (~/Library/LaunchAgents/com.hydra.agent.plist, KeepAlive=true)
# Linux (~/.config/systemd/user/hydra-agent.service, Restart=always)
./scripts/install-agent-service.sh
```

- The installer captures the login shell's full `PATH` so `launchd` / `systemd` can locate `agy`, `codex`, `omp`, `kimi`, `tmux`, and `go`.
- Use `--no-start` when migrating from a manually started `agent-server` that is your current parent process, then hand over with `./scripts/update-agent.sh`.

### Safe Hot-Update & Detached Restart

After modifying Go code and passing `go test -race ./...`, rebuild and restart `agent-server` **only** via:

```bash
# Builds to a temp file, smoke-tests `serve -h`, backs up `.bak`, atomically swaps
# bin/agent-server, and schedules an independent OS-managed delayed restart.
./scripts/update-agent.sh

# Optional flags:
#   --delay <sec>   Wait before restarting so the current ACP turn can finish replying (default: 3)
#   --no-build      Restart using the existing bin/agent-server binary
#   --install       Auto-install the launchd/systemd unit if missing
```

Key safety guarantees of `scripts/update-agent.sh`:

1. **Atomic binary replacement**: Never overwrite a running binary in-place; build to `bin/agent-server.new.<pid>`, verify `serve -h`, save `bin/agent-server.bak`, then `mv -f`.
2. **Process-group isolation**: On macOS, restart runs via a transient PID-1 `launchd` job (`gui/<uid>/com.hydra.agent.restart`) calling `launchctl kickstart -k`; on Linux, via `systemd-run --user` (or `setsid`). Stopping the old `agent-server` never kills the updater.
3. **Health check & auto-rollback**: After restart, the detached updater checks that the new PID remains stably alive across consecutive checks; if startup fails, it atomically restores `bin/agent-server.bak` and restarts the previous binary automatically.
4. **Logs**: Inspect `~/.hydra/logs/update-agent.log` and `~/.hydra/logs/agent-server.log` (or `journalctl --user -u hydra-agent` on Linux) after reconnecting.

## 7. Contributing a New CLI Adapter

To add support for a new coding agent CLI:

1. Create a dedicated package under `internal/agent/adapters/<cli-name>/` implementing `AgentAdapter`.
2. Add golden-file fixture tests proving:
   - `reasoning`, `tool_use`, and `tool_result` blocks are stripped cleanly.
   - `last_content_seq` does not advance when no new assistant `content` is written.
   - Corrupt/truncated transcript lines degrade only that session without crashing the daemon.
3. Register the adapter behind `config.yaml` explicit allowlist opt-in.
4. Run `go test -race ./internal/agent/adapters/...` and a `kimi -p` review on uncommitted changes.
