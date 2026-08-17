# recordaisys

agent 对话记录与上下文召回系统。

核心场景：agent（或人）拿到某个 git 仓库的某个版本后，反查
"**产生它的历史对话**"，理解决策上下文。对话逐字转录（用户消息、
assistant 回复、工具调用与结果全部原文入库），并与 git repo/commit
自动关联——拿到一个 commit，就能找回当时的完整对话。

- 单二进制 `recall`（Go，纯静态，无 CGO），既是服务端也是 CLI
- 存储：SQLite（WAL），FTS5 trigram 全文索引（中文可搜）
- Web UI：无构建步骤的原生 HTML/JS，`go:embed` 进二进制
- 部署：单 Docker 容器 + volume；公网 TLS 交给 Caddy 反代

## 架构

```
┌─────────────── 采集侧（agent 所在机器）───────────────┐
│ kimi-code ─SessionEnd hook─┐                          │
│ zcode ─Stop hook───────────┤→ recall collect/ingest   │
│ opencode ─session.idle 插件┤   (增量、幂等,           │
│ 无 hook 的 agent ─skill────┘    ~/.recall/state.json)  │
└────────────────────────┬──────────────────────────────┘
                         │ POST /api/v1/ingest (Bearer token)
┌────────────────────────▼──────────────────────────────┐
│ recall serve (单二进制)                                │
│  ├─ internal/auth    bcrypt / session cookie / token   │
│  ├─ internal/server  HTTP API + Web UI (embed)         │
│  ├─ internal/store   SQLite + FTS5 trigram             │
│  └─ 数据按 user_id 完全隔离（邀请制，仅 admin 建号）    │
└────────────────────────┬──────────────────────────────┘
                          ▲ GET /api/v1/sessions?repo=&commit=&q=
┌────────────────────────┴──────────────────────────────┐
│ 反查：recall search / recall get / Web UI / 未来 MCP   │
└───────────────────────────────────────────────────────┘
```

## 快速开始

> 部署到飞牛 fnOS（预构建包，NAS 上无需编译）：见 [deploy/fnos/README.md](deploy/fnos/README.md)。

### 1. 启动服务端

```bash
docker compose up -d          # 监听 :8080，数据在 named volume
```

容器以非 root 用户（uid 1000）运行。首次启动前如遇数据卷权限报错，
对挂载目录执行一次 `chown -R 1000:1000 <数据目录>`（named volume 通常
无需处理；fnOS 的 bind mount `./data` 需要）。

本地裸跑也可以：`recall serve --addr :8080 --db recall.db`。

### 备份

SQLite 在 WAL 模式下**不要直接拷贝 .db 文件**（可能与 WAL 不一致）。用：

```bash
recall backup --db /data/recall.db --out /backup/recall-$(date +%F).db   # VACUUM INTO 快照
# 或服务器上有 sqlite3 时：sqlite3 /data/recall.db ".backup /backup/recall.db"
```

### 数据保留（prune）

```bash
recall prune --before 2026-01-01T00:00:00Z    # 删除 2026-01-01 前未再更新的会话（含消息/关联）
```

### shell 补全

```bash
recall completion bash > ~/.local/share/bash-completion/completions/recall   # bash
recall completion zsh  > ~/.zfunc/_recall                                    # zsh（fpath 加入 ~/.zfunc 后 compinit）
```

### 2. 建号与发 token（容器内执行，注意 `--db` 指向数据卷）

```bash
docker compose exec recall recall user add <你的用户名> --admin --db /data/recall.db   # 首个账号加 --admin
docker compose exec recall recall token create --user <你的用户名> --db /data/recall.db
# rk_... 只显示一次，立即保存
```

### 3. 采集侧一键接入

在 agent 所在机器（Linux/x86_64）执行一条命令（token 来自上一步）：

```bash
curl -sL http://<server>:8080/install.sh | sh -s -- --token rk_...
recall doctor    # 验证：应全为 OK
```

该命令自动完成：下载 recall 二进制到 `~/.local/bin`、写 `~/.recall/config.toml`、
校验 token、探测并接入本机已装的 agent（kimi-code hook / zcode hook /
opencode 插件）。已有配置会先备份，重复执行幂等；
`recall uninstall [--purge]` 可精确移除。

手动步骤（备选，`install.sh` 不可用时）：

<details>
<summary>展开手动安装</summary>

1. 安装 `recall` 二进制到 PATH（`go build ./cmd/recall` 或从服务器 `/dl/recall` 下载）。
2. 写 `~/.recall/config.toml`：

   ```toml
   server = "https://recall.example.com"     # 内网可 http://host:8080
   token = "rk_..."
   ```

3. 按 [adapters/README.md](adapters/README.md) 手动安装对应 agent 的 hook/插件。

</details>

`~/.local/bin` 不在 PATH 时 `install`/`doctor` 会警告，请将其加入 PATH 后重新登录。
公网部署时把 `http://<server>:8080` 换成反代域名（TLS 由 Caddy 负责，
`install.sh` 会依据 `X-Forwarded-*` 头自动推导地址）。

## CLI 参考

```
recall serve [--addr :8080] [--db recall.db]      # 服务端
recall user add <name> [--admin] [--password PW] [--db PATH]   # 本地建号（直连 DB）
recall token create --user <name> [--name LABEL]  # 本地发 token（直连 DB）

recall search [--repo R] [--commit C] [--agent A] [--q PHRASE] [--json]
recall get <session-id> [--json]                  # 完整转录
recall link <session-id> <repo> <commit> [--note N]

recall collect kimi-code --session-id S [--cwd D] [--final]
recall collect zcode --session-id S --transcript-path P [--cwd D]
recall collect <agent> ... --hook-json            # 从 stdin 读 agent hook JSON
recall ingest                                     # stdin 读完整 ingest JSON 直接上报
recall hook-prep                                  # 暂存 hook transcript 到 ~/.recall/tmp

recall install [--server URL] [--token T] [--yes] # 一键接入：配置 + agent hooks/插件
recall uninstall [--purge]                        # 精确移除接入（--purge 连 config.toml 一起删）
recall doctor                                     # 体检：config/server/token/agent 接入/PATH
```

`search/get/link/collect/ingest` 走服务端 API（需 config.toml）；
`user/token` 直连数据库，应在服务器上执行。
`~/.recall/state.json` 记录每会话上传游标与上次 HEAD。

## API 摘要

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/auth/login` | `{username,password}` → session cookie |
| POST | `/api/auth/logout` | 清 cookie |
| GET | `/api/auth/me` | 当前用户 |
| POST | `/api/v1/ingest` | Bearer；增量幂等上报（含 new_commits 自动落 git_links） |
| GET | `/api/v1/sessions` | `repo/commit(前缀)/agent/q(FTS)/from/to/limit/offset` |
| GET | `/api/v1/sessions/{id}` | 完整转录（messages + git_links） |
| POST | `/api/v1/sessions/{id}/links` / DELETE `/api/v1/links/{id}` | 手动关联管理 |
| POST/GET | `/api/v1/users`（admin） | 建号 / 用户列表 |
| POST/GET/DELETE | `/api/v1/tokens(/{id})` | token 管理 |
| GET | `/install.sh`、`/dl/recall` | 一键接入分发（不鉴权，`install.sh` 按 `X-Forwarded-*` 推导地址） |

Web UI 在 `/`（未登录跳 `/login`）。全部数据按 user_id 隔离。

## 本地开发

- Go 1.26+（纯 Go，无 CGO；SQLite 驱动 `modernc.org/sqlite`）
- `go build ./...`
- `go test ./... -count=1`
- Web UI 为 `web/` 下的原生 HTML/JS，`go:embed` 打包，无构建步骤

## 已知限制

- **FTS 为 trigram 索引**：查询短于 3 个字符（如 2 个汉字）不会命中。
- **opencode / zcode 无会话结束事件**：采集为回合级增量，
  `final` 标记可能永远不来（设计上允许）。
- kimi-code 的 `workDirKey` 规则未公开，CLI 在 `sessions/` 下按
  session id 目录名搜索定位（多命中取最新修改时间）。
- **MCP server 在路线图**，当前反查走 REST API / CLI / Web UI。
- 开放注册、共享空间、branch/tag 检索键均不在本版范围。
