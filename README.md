# ACtrls

**ACtrls** 是一个开源、自托管的 CLI Coding Agent 远程控制平面，用于在浏览器（桌面端多标签工作台 / 移动端）中统一管理分布在不同开发机（macOS / Linux）和无头服务器上的命令行编程助手会话，当前原生支持 **`codex`**、**`agy`**、**`omp`**、**`kimi-code`**。

---

## 为什么做 ACtrls（项目动机）

在日常使用 CLI Coding Agent 进行多项目并行开发时，经常会遇到几个现实痛点：

1. **多机碎片化**：工作分散在 Mac 桌面机、公司开发机、远程 Linux GPU/构建服务器之间，离开工位后只能靠手机 SSH + tmux 硬看滚动日志，体验极差。
2. **审批与交互阻塞**：Agent 跑到一半需要审批一条命令或回答一个澄清问题，如果人不在电脑前，整个任务就会一直卡住。
3. **不愿交出隐私与权限**：把本地代码、对话记录上传给第三方云平台存在数据泄露风险；而直接暴露远程任意 Shell 接口又会极大扩大攻击面。

ACtrls 的核心设计目标是：**既能像原生 IDE / 聊天客户端一样随时随地远程指挥多个 CLI Agent，又严格守住零云端落盘与端到端独立验签的安全边界**。

---

## 它能做什么

- **多机统一控制台**：一台轻量公网中继 **Hub** 连接多台内网/本地机器上的 **`agent-server`**（由本机主动出站建立 WSS 隧道，开发机无需公网 IP 或开放端口）。
- **原生交互式运行时（ACP & Codex App-Server）**：
  - 实时流式输出助手回复，并在本机剥离思考链与工具原始输出（Content-Only Sync）。
  - 在页面内直接渲染结构化的**工具审批卡片**与**交互式提问卡片**，手机上点一下即可放行或回答。
  - **会话内零重启热切换**模型（Model）、思考强度（Effort）、权限模式（`default` / `full-access`）与 Agent Mode。
- **兼容本地 `tmux` 与一键原生接管**：自动发现你在本地终端里已经在跑的会话；支持查看 `tmux` 尾部输出与发送快捷键，或一键 **Takeover Native** 切换为原生交互接管。
- **只读代码浏览与 Git Diff**：在手机/浏览器中安全查看项目文件树、高亮代码和当前 Git Diff（强制解析符号链接、拦截 `.env*`/`*.key`/`*.pem` 等敏感文件、限制 1 MB、拒绝二进制文件，且绝不暴露通用 Shell RPC）。
- **智能未读与离线推送**：结合桌面键鼠活跃度与 `tmux` 附着状态判断你是否在电脑前；真正离开工位或开启 Watch 时，通过 **`ntfy`**、**`bark`** 或自定义 **`webhook`** 推送完成/等待确认通知。
- **双端体验与安全纵深**：
  - 桌面端提供多标签工作台、右侧文件树与 Diff 标签；移动端针对单手阅读与快速审批优化。
  - **Pure Relay Hub**：Hub 磁盘**零持久化**会话记录、项目名与文件内容，仅做认证与内存实时转发。
  - **独立 Ed25519 写命令验签**：所有写操作（发指令、新建会话、中止、审批、改配置等）均由浏览器侧 Vault 密钥签名，并由本机 `agent-server` 的 `ControlGuard` 独立校验签名、时间戳偏移、防重放 Nonce 与本地目录/CLI 白名单。

---

## 一句话让 Agent 帮你本地部署（直接复制）

如果你平时就是用 Coding Agent（如 `agy`、`codex`、`claude`、`omp`、`kimi-code`）来部署软件，可以直接复制下面这段文本发给你的 Agent：

```text
请帮我在当前环境部署 ACtrls（仓库地址：https://github.com/66Ronghua99/ACtrls.git，如果当前已在仓库目录内则直接使用）。先向我确认本次要部署的角色：仅部署本机 agent-server、仅部署公网 Hub、还是两者一起部署。然后严格按照仓库 README.md 和 scripts/ 中的脚本完成操作：1) 检查 Go、Node.js/pnpm 及本机已安装的 CLI Agent（codex/agy/omp/kimi）；2) 编译对应二进制（部署 Hub 时先执行 pnpm install && pnpm --dir web build 再 go build -o bin/hub ./cmd/hub；部署 agent-server 时执行 go build -o bin/agent-server ./cmd/agent-server）；3) 若部署 Hub，引导我通过 ./scripts/init-hub.sh 安全初始化并提醒我离线保存 TOTP 密钥、Owner 公钥指纹与恢复码，再按我的域名或本地开发需求配置 Caddy/启动服务；4) 若部署 agent-server，向我索取 Hub URL、一次性配对 Token、Owner 公钥指纹和允许访问的 allowed_roots，完成 agent-server enroll 后执行 ./scripts/install-agent-service.sh 配置 macOS launchd 或 Linux systemd --user 开机常驻自启，并确认已成功连上 Hub；全程严禁打印或提交 ~/.actrl/machine.key、hub.db 等敏感凭据。
```

---

## 使用前准备（Prerequisites）

在开始部署前，请确认准备好以下环境与信息：

| 项目 | 说明 |
| --- | --- |
| **Go** | `1.26+`（用于编译 `cmd/hub` 与 `cmd/agent-server`） |
| **Node.js & pnpm** | 仅编译 Hub 内置 Web UI 时需要（构建产物会自动打包进 `bin/hub`） |
| **Hub 宿主与域名** | 生产环境需要一台公网服务器 + 域名（HTTPS/WSS，推荐 Caddy 自动签发证书）；纯本机/SSH 隧道体验可用 dev 模式 |
| **已登录的 CLI Agent** | 开发机上至少安装并登录了一个支持的 CLI：`codex`、`agy`、`omp` 或 `kimi`（`kimi-code`） |
| **验证器 App（TOTP）** | 如 1Password / Google Authenticator / Bitwarden，用于绑定 Hub 登录二次验证 |
| **可选工具** | `tmux`（用于关联本地终端会话）、`ntfy` / `bark` / Webhook（用于离线通知） |

---

## 架构速览

```text
Browser (Desktop Workbench / Mobile Web UI)
   │  HTTPS + WSS (登录态 Cookie + 浏览器侧 Ed25519 写命令签名)
   ▼
ACtrls Hub (cmd/hub, 单二进制内置 Web UI, 零持久化对话/代码)
   ▲  Outbound WSS Tunnel (每台机器独立 Ed25519 挑战认证)
   │
agent-server (cmd/agent-server, macOS launchd / Linux systemd --user 常驻)
   ├── ControlGuard (独立验签 / 防重放 / 只读熔断 / 目录白名单 / 审计日志)
   ├── Native Runtime (ACP: agy/omp/kimi-code; App-Server: codex)
   ├── Session Watcher + TmuxBridge + State DB (~/.actrl/state.db)
   └── Read-Only Project Files & Git Diff Service
```

---

## 手动编译与配置指南

### 1. 克隆并编译

```bash
git clone https://github.com/66Ronghua99/ACtrls.git
cd ACtrls

# 1) 编译 Web UI（产物写入 internal/hub/webui/dist/ 并通过 go:embed 打入 Hub）
pnpm install
pnpm --dir web build

# 2) 编译 Hub 与 agent-server
mkdir -p bin
go build -o bin/hub ./cmd/hub
go build -o bin/agent-server ./cmd/agent-server
```

> 如果你的开发机只需要运行 `agent-server`（Hub 在另一台服务器上），开发机只需安装 Go 并执行 `go build -o bin/agent-server ./cmd/agent-server`，无需安装 Node.js/pnpm。

---

### 2. 初始化并启动 Hub

#### 2.1 初始化 Owner 账户与密钥指纹

```bash
./scripts/init-hub.sh
```

脚本会交互式要求输入两个口令（建议不同）：
- **Owner login password**：Web 登录密码。
- **Vault passphrase**：用于浏览器端派生 Ed25519 写命令签名私钥（Hub 仅保存对应的公钥与随机盐，从不保存私钥）。

初始化完成后终端会**一次性打印**：
- `TOTP Secret`：添加到你的手机验证器 App；
- `Owner Public Key Fingerprint`：后续每台开发机 `enroll` 时用于防 MITM 校验；
- `8 个 Recovery Codes`：请离线妥善保存。

#### 2.2 启动 Hub

- **生产模式（推荐：Caddy 自动 HTTPS/WSS + `systemd`）**

```bash
# 1) 配置 Caddy 反向代理（自动 HTTPS、WSS 与 NDJSON 流式透传）
./scripts/setup-caddy.sh hub.example.com

# 2) 启动 Hub（默认监听 127.0.0.1:8080，由 Caddy 承接 443）
./scripts/start-hub-prod.sh hub.example.com
```

如希望 Linux 服务器开机自启 Hub，可参考 [scripts/actrls-hub.service.example](scripts/actrls-hub.service.example) 安装为 `systemd` 服务。

- **本地开发 / SSH 隧道体验模式**

```bash
./scripts/start-hub-dev.sh
```

> 浏览器 Web Crypto API（Ed25519 签名密钥派生与存储）要求在 **Secure Context**（`https://` 或 `http://localhost` / `http://127.0.0.1`）下运行；远程非 HTTPS 测试请通过 `ssh -N -L 8080:127.0.0.1:8080 user@hub-host` 转发到本地访问。

---

### 3. 接入开发机（Enroll `agent-server`）

1. 在浏览器打开 Hub 并使用 **密码 + 6 位 TOTP 验证码** 登录；
2. 在页面中生成一个新的**一次性配对 Token（Pairing Token）**，并复制 Hub 显示的 **Owner Public Key Fingerprint**；
3. 在需要被管理的 macOS / Linux 开发机上执行注册：

```bash
./bin/agent-server enroll \
  --hub https://hub.example.com \
  --token <PAIRING_TOKEN> \
  --owner-pubkey <OWNER_PUBKEY_FINGERPRINT> \
  --name my-dev-machine \
  --allowed-roots "$HOME/codes,$HOME/projects"
```

注册成功后，配置与机器私钥会保存在 `~/.actrl/`：
- `~/.actrl/config.yaml`：机器 ID、Hub 地址、允许访问的项目根目录白名单（`allowed_roots`）、启用的 CLI 列表（`enabled_clis`）以及每个 CLI 的策略（`cli_policies`）；
- `~/.actrl/machine.key`：本机 Ed25519 私钥（`0600` 权限，切勿泄露）；
- `~/.actrl/state.db`：本地已读进度、Watch/Pin 状态与会话配置缓存；
- `~/.actrl/audit.jsonl`：所有写操作与审批动作的本地审计日志。

`~/.actrl/config.yaml` 常见策略示例：

```yaml
mode: control # control | readonly（只读熔断开关）
allowed_roots:
  - /Users/alice/codes
enabled_clis:
  - codex
  - agy
  - omp
  - kimi-code
cli_policies:
  codex:
    default_permission: workspace-write
    allow_full_access: true
  agy:
    default_permission: default
    allow_full_access: true
  omp:
    default_permission: workspace-write
    allow_full_access: true
  kimi-code:
    default_permission: workspace-write
    allow_full_access: true
idle_threshold_sec: 120
grace_window_sec: 25
runtime_idle_evict_sec: 1800
```

---

### 4. 配置系统常驻托管与安全热更新（推荐必配）

不要直接在前台终端或手动后台进程里跑 `agent-server serve`——如果你在远程会话里重启它，作为子进程的 ACP / Codex 会连带退出，导致机器失联。

使用仓库自带脚本配置操作系统级托管（支持 **macOS `launchd`** 与 **Linux `systemd --user`**）：

```bash
# 安装并启动系统托管服务（macOS: ~/Library/LaunchAgents/com.actrls.agent.plist；
# Linux: ~/.config/systemd/user/actrls-agent.service，自动捕获登录 Shell 的完整 PATH）
./scripts/install-agent-service.sh
```

后续你修改了 ACtrls 代码（哪怕是在 ACtrls 自己的远程会话里改代码！），直接运行热更新脚本：

```bash
./scripts/update-agent.sh
```

脚本会自动完成：
1. 编译到临时文件并执行 `serve -h` 冒烟校验（编译失败绝不动线上二进制）；
2. 备份旧版本为 `bin/agent-server.bak` 并原子 `mv -f` 替换 `bin/agent-server`；
3. 通过**独立于当前 ACP 进程组的系统调度器**（macOS 独立一次性 `launchd` 任务 / Linux `systemd-run --user`）延迟 3 秒重启服务，让当前会话先把结果完整回复出来；
4. 重启后连续校验新进程存活状态，若新版本启动异常则**自动回滚**到 `.bak` 并重新拉起，避免远程失联。

查看本机运行与更新日志：
- macOS：`~/.actrl/logs/agent-server.log`、`~/.actrl/logs/update-agent.log`
- Linux：`journalctl --user -u actrls-agent -f`、`~/.actrl/logs/update-agent.log`

---

## 日常使用方式

1. **登录与解锁签名密钥（Vault）**
   - 浏览器打开 Hub，使用密码 + TOTP 登录；
   - 首次执行写操作（发消息、新建会话、审批等）时会弹出 **Vault 解锁框**，输入初始化时设置的 `Vault passphrase`：
     - **受信任设备**：派生出的 Ed25519 私钥以 `extractable: false` 的 Web Crypto `CryptoKey` 存在 IndexedDB，后续无需反复输入口令；
     - **临时设备**：仅保存在当前页面内存中，关闭标签页即销毁。
2. **创建与管理会话**
   - 点击 **New Session** 选择目标机器、CLI Agent（`codex`/`agy`/`omp`/`kimi-code`）和项目目录（内置安全目录选择器），输入首条指令即可启动；
   - 输入框上方可直接切换**权限模式**（`default` / `full-access`）、**模型**、**思考深度**与 **Agent Mode**；
   - 当 Agent 请求执行命令或提出澄清问题时，输入框上方会固定展示审批/问答卡片，点击即可实时响应；
   - 需要中止当前任务时点击顶部 **Stop**。
3. **本地 `tmux` 协同与接管**
   - 如果某会话已在你本机 `tmux` 面板运行，顶部会显示 `tmux %<id>` 按钮，可查看最后 20 行终端输出并发送 `y`/`n`/`Enter`/`C-c`；
   - 如需切换为 ACtrls 原生流式交互与结构化审批，点击控制栏的 **Takeover Native** 即可持久化接管。
4. **代码浏览、Git Diff 与通知**
   - 点击会话顶部的 **Files** / **Diff** 可只读浏览项目文件与变更（桌面端支持多标签页与拖拽分栏）；
   - 点击 **Pin** 置顶高频会话，点击 **Watch** 为特定会话开启完成通知；可在设置中配置 `ntfy`、`bark` 或 `webhook` 推送渠道。
5. **紧急只读熔断开关**
   - 随时可以在本机终端或 Web 端将机器切换为只读模式（拒绝所有远程写操作，但保留浏览与监控）：
     ```bash
     ./bin/agent-server mode readonly   # 或 control 恢复控制
     ```

---

## 开发与测试

详见 [AGENTS.md](AGENTS.md) 中的架构约束、安全不变量与开发验证命令：

```bash
# Go 后端测试与静态检查
go test -race ./...
go vet ./...

# TypeScript 协议包与 Web 前端
pnpm --dir packages/protocol-ts test
pnpm --dir web test
pnpm --dir web build
```
