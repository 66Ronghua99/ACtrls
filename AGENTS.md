# AGENTS.md — Contributor & Coding Agent Guide for ACtrls

ACtrls is an open-source, self-hosted remote control plane for managing CLI coding agent sessions (`agy`, `omp`, `kimi-code`, `codex`) across multiple development machines and headless Linux servers.

## 1. Architecture Overview

ACtrls consists of three decoupled parts in one monorepo:

- **`cmd/hub` & `internal/hub` (Go)**: Single-binary public **Pure Relay Hub** (exposing only HTTPS/WSS on port `443`). Handles single-owner authentication (Passkey/WebAuthn, Password + TOTP, recovery codes), per-machine Ed25519 challenge-response enrollment, streaming fan-out over outbound machine WSS tunnels, and pluggable offline push notifications. **Zero session transcripts, project names, or file contents are persisted on Hub disk.**
- **`cmd/agent-server` & `internal/agent` (Go)**: Lightweight per-machine daemon connecting outbound to the Hub. Implements `ControlGuard` (independent Ed25519 write-signature verification, replay protection, read-only kill switch, CLI/path allowlists, local audit log), pluggable `AgentAdapter` plugins, `TmuxBridge`, server-aware idle/unread detection (`~/.actrl/state.db`), and read-only Project File Tree + Git Diff services.
- **`packages/protocol-ts` & `web/` (TypeScript + React + Tailwind)**: Shared wire protocol / Web Crypto signing package (designed for reuse by a future React Native Android client) and a responsive Web UI embedded into the Hub binary via `go:embed`.

## 2. Hard Security & Design Invariants

Never violate these invariants when adding features or fixing bugs:

1. **Pure Relay Hub**: Never persist session lists, Markdown transcripts, project names, or file contents in Hub storage. Transient notification summaries must stay strictly in memory and be discarded after dispatch.
2. **Independent Write-Command Verification**: All control-plane write RPCs (`send_prompt`, `create_session`, `abort_session`, `tmux_send_keys`, `set_machine_mode`) MUST be signed by the Owner's Ed25519 key on the client and verified locally by `agent-server`'s `ControlGuard` (including timestamp skew and replay nonce checks). Hub authentication alone is never sufficient to execute writes.
3. **Read-Only File Viewer Guards**: File browsing and reading (`internal/agent/files`) must remain strictly read-only, resolve symlinks (`filepath.EvalSymlinks`) before checking project + workspace allowlists, block secret filenames (`.env*`, `*.pem`, `*.key`, `id_rsa*`, etc.), enforce the 1 MB size cap, and reject binary files.
4. **Content-Only Sync**: `AgentAdapter` implementations must strip `reasoning`, `tool_use`, `tool_result`, and system messages locally on `agent-server`. `last_content_seq` increments only on genuinely new, non-empty assistant Markdown `content`.
5. **No Generic Shell RPC**: Never expose an arbitrary command-execution endpoint on `agent-server`.
6. **Client Key Hygiene**: On Web, store trusted signing keys only as non-extractable (`extractable: false`) Web Crypto `CryptoKey` objects in IndexedDB—never in `localStorage`. Temporary sessions must keep keys strictly in RAM.

## 3. Repository & Open-Source Git Hygiene

This repository is maintained as a public open-source project from day one:

- **Tracked Docs**: `AGENTS.md`, `README.md`, `LICENSE`, and public user/developer docs belong in git.
- **Strictly Local / Ignored Files (NEVER stage, commit, or push)**:
  - `PROGRESS.md`, `MEMORY.md`, `NEXT_STEP.md`
  - `docs/superpowers/`, `docs/plans/`, `docs/specs/`, `artifacts/`
  - Local secrets, `.env*`, `*.key`, `*.pem`, `*.db`, `config.local.yaml`
- **No Unrequested Commits/Pushes**: Agents must never run `git commit`, `git push`, `git reset --hard`, or rewrite git history unless explicitly instructed by a maintainer.
- **Clean Boundaries**: Keep files focused and small. Do not introduce dead wrappers, compatibility shims, commented-out code, or unrequested abstractions.

## 4. Development & Verification Commands

Run the narrowest relevant verification suite after every change, and the full suite before finishing a task:

```bash
# Go backend (Hub + Agent Server)
go test -race ./...
go vet ./...

# TypeScript protocol package & Web frontend
pnpm --dir packages/protocol-ts test
pnpm --dir web test
pnpm --dir web build
```

## 5. Mandatory Codex CLI Review Workflow

Because ACtrls is a security-sensitive, long-lived open-source codebase, **every non-trivial change, completed task, security-boundary edit, or PR candidate MUST be reviewed using `codex review`** before being marked done.

### Required Review Commands

```bash
# Review all staged, unstaged, and untracked changes in the working tree
codex review --uncommitted

# Review changes on a feature branch against main
codex review --base main

# Review a specific commit
codex review --commit <SHA>
```

### Targeted Security / Domain Review Prompts

When modifying auth, cryptography, `ControlGuard`, `TmuxBridge`, `files`, or `AgentAdapter` parsers, pass a focused prompt via stdin or argument:

```bash
codex review --uncommitted \
  "Review for auth bypass, Ed25519 canonicalization/replay flaws, path traversal or symlink escape, race conditions, and resource leaks."
```

### Review Gate Policy

1. Run local tests (`go test -race ./...` / `pnpm test`) **first** so Codex reviews working code.
2. Run `codex review --uncommitted` (or `--base main`).
3. Fix every blocking/high-severity finding (correctness, security, concurrency, contract mismatch) directly at the root cause.
4. Re-run tests and re-run `codex review` until no blocking issues remain.
5. Do not silence warnings or bypass review findings without documenting a concrete technical justification.

## 6. Contributing a New CLI Adapter

To add support for a new coding agent CLI:

1. Create a dedicated package under `internal/agent/adapters/<cli-name>/` implementing `AgentAdapter`.
2. Add golden-file fixture tests proving:
   - `reasoning`, `tool_use`, and `tool_result` blocks are stripped cleanly.
   - `last_content_seq` does not advance when no new assistant `content` is written.
   - Corrupt/truncated transcript lines degrade only that session without crashing the daemon.
3. Register the adapter behind `config.yaml` explicit allowlist opt-in.
4. Run `go test -race ./internal/agent/adapters/...` and `codex review --uncommitted`.
