# recordaisys — 架构规格

agent 对话记录与上下文召回系统。核心场景：agent（或人）拿到某个 git 仓库的某个版本后，反查"产生它的历史对话"，理解决策上下文。

## 总览

- 单二进制 `recall`（Go 1.26+，纯 Go，无 CGO），既是服务端也是 CLI。
- 存储：SQLite（WAL 模式，`modernc.org/sqlite` 驱动），FTS5 trigram 全文索引（中文可用；查询短于 3 字符不命中，trigram 固有）。
- Web UI：无构建步骤的原生 HTML/JS 静态页，`embed` 进二进制。
- 部署：单 Docker 容器 + volume；公网由 Caddy 反代签 TLS（提供示例 Caddyfile，TLS 不在应用内做）。
- 只记录文本与 git 链接/版本；代码本体永远在 git，本系统不存产物。

## 仓库布局

```
assets.go                    # go:embed 三份适配器文件（adapters/ 是唯一真源；embed 不能跨 ..，故置于仓库根）
cmd/recall/                  # 入口：子命令 serve / ingest / search / get / link / collect / token / user / hook-prep / install / uninstall / doctor
internal/server/             # HTTP API、Web UI 托管、/install.sh 与 /dl/recall 分发
internal/store/              # SQLite schema、查询、FTS
internal/auth/               # 密码登录(bcrypt)、session cookie、API token
internal/client/             # 服务端 API 的 CLI 侧 HTTP client
internal/config/             # ~/.recall/config.toml 与 state.json 读写
internal/collect/            # 各 agent 本地会话格式解析（JSONL 事件流）
internal/gitlink/            # repo 检测与 commit 关联
internal/agents/             # agent 探测/路径解析/接入块安装卸载（install/uninstall/doctor 的核心）
web/                         # 静态 UI（embed）
adapters/
  kimi-code/recall-hook.sh   # SessionEnd hook：stdin JSON → recall collect --hook-json --final
  opencode/recall.js         # session.idle 插件：经 SDK client 拉全量后管道给 recall ingest
  zcode/recall-hook.sh       # Stop hook：先 recall hook-prep 暂存 transcript 再后台上传
  skill/recall-upload/SKILL.md   # 无 hook 的 agent 用：命令 agent 调用 recall collect/ingest
  README.md                  # 适配器安装说明（手动步骤参考）
deploy/fnos/                 # 飞牛 fnOS 预构建部署包
Dockerfile                   # 多阶段：golang:1.26-alpine 构建 → distroless/static 运行
docker-compose.yml           # 单服务 + named volume
Caddyfile.example
docs/ARCHITECTURE.md
```

## 数据模型

```sql
users(id, username UNIQUE, password_bcrypt, is_admin, created_at)
api_tokens(id, user_id, name, token_hash UNIQUE, created_at, last_used_at)
sessions(id, user_id, agent,            -- 'kimi-code'|'opencode'|'zcode'|'manual'|...
         external_session_id,           -- agent 原生 session id
         title, cwd, repo_url,          -- 冗余常用过滤字段
         started_at, updated_at, is_final,
         UNIQUE(user_id, agent, external_session_id))
messages(id, session_id, seq,             -- 会话内序号，幂等键之一
          external_message_id,           -- agent 原生消息 id（可空）
          role,                          -- 'user'|'assistant'|'tool_call'|'tool_result'|'system'
          content,                       -- 原文
          tool_name,                     -- 工具调用时填
          created_at,
          UNIQUE(session_id, seq))       -- 由采集端提供的稳定序号（JSONL 行号或消息序号）
git_links(id, session_id, repo_url, commit_hash, note, created_by,  -- 'auto'|'manual'
          created_at, UNIQUE(session_id, repo_url, commit_hash))
-- FTS5(trigram) 虚表 messages_fts(content) 覆盖 messages.content
```

消息逐字转录：用户消息、assistant 回复、工具调用（含参数与结果）全部原文入库。

## 摄取协议（增量、幂等）

`POST /api/v1/ingest`，`Authorization: Bearer <api_token>`：

```json
{
  "agent": "kimi-code",
  "external_session_id": "sess_xxx",
  "cwd": "/home/u/proj",
  "title": "…",
  "started_at": "…",
  "final": false,
  "repo_url": "git@github.com:u/r.git",
  "head_commit": "abc123",
  "new_commits": [{"repo_url":"…","commit_hash":"…"}],
  "messages": [{"seq": 1, "external_message_id": "…", "role": "user",
                "content": "…", "tool_name": null, "created_at": "…"}]
}
```

- 服务端按 `(user, agent, external_session_id)` upsert 会话；消息按 `(session_id, seq)` 去重，重复上报安全。
- 采集端（CLI）在 `~/.recall/state.json` 记录每会话已上传游标，只发增量。
- `final: true` 仅作收尾标记；opencode/zcode 无会话结束事件，`final` 允许永远不来。
- `new_commits` 自动写入 `git_links`（`created_by='auto'`）。

## 查询 / 调取 API

- `POST /api/auth/login` `{username,password}` → session cookie（Web UI 用）；API 一律 Bearer token。
- `POST /api/auth/logout`（清 cookie）、`GET /api/auth/me`（当前用户，Web UI 路由用）。
- `GET  /api/v1/sessions?repo=&commit=&agent=&q=&from=&to=&limit=&offset=` — commit 支持前缀匹配；`q` 走 FTS；from/to 过滤 started_at，列表按 updated_at 倒序。
- `GET  /api/v1/sessions/{id}` — 完整转录（含 messages + git_links）。
- `POST /api/v1/sessions/{id}/links` / `DELETE /api/v1/links/{id}` — 手动关联管理。
- 管理：`POST /api/v1/users` + `GET /api/v1/users`（仅 admin）、`POST /api/v1/tokens`、`GET /api/v1/tokens`、`DELETE /api/v1/tokens/{id}`。

## CLI

```
recall serve --addr :8080 --db /data/recall.db
recall user add <name> --admin          # 服务端本地管理（直连 DB）
recall token create --user <name>       # 生成上报 token（直连 DB）
recall collect <agent> [--session-id S] [--cwd D] [--transcript-path P] [--final] [--hook-json]
                                       # 解析本地会话 → 增量上传（适配器都调它）
recall ingest                           # stdin 读完整 ingest JSON 直接 POST（opencode 插件用）
recall hook-prep                        # stdin→stdout：把 hook transcript 暂存到 ~/.recall/tmp
recall search --repo R [--commit C] [--agent A] [--q 关键词] [--json]
recall get <session-id> [--json]        # 输出完整转录
recall link <session-id> <repo> <commit> [--note …]
recall install [--server URL] [--token T] [--yes]
                                       # 一键接入：验证 token、写 config、释放 hook/插件并接入 agent
recall uninstall [--purge]              # 按标记/路径精确移除接入；--purge 才删 config.toml
recall doctor                           # 体检：config/server/token/agent 接入/PATH/state 概览
```

CLI 配置：`~/.recall/config.toml`（server url、token，极简自写解析）；上传游标在
`~/.recall/state.json`（每 agent+session 的 cursor / 上次 HEAD / final_sent）。
`collect` 的解析逻辑全部在 Go 内：
- `kimi-code`：在 `~/.kimi-code/sessions/` 下按目录名定位 `<id>/agents/*/wire.jsonl`
  （workDirKey 规则未公开，故全树搜索 session id 目录，多命中取最新 mtime），解析 JSONL 事件流。
- `opencode`：适配器插件直接经 SDK client 取消息，组装 ingest JSON 经 stdin 调
  `recall ingest`（CLI 不解析 opencode 存储）。
- `zcode`：hook 先用 `recall hook-prep` 把临时 `transcript_path` 同步暂存到
  `~/.recall/tmp`（hook 返回后原文件即被清理），再后台 `collect zcode` 读暂存副本，
  上传完自动清理。

## Git 自动关联

`collect`/`ingest` 执行时：在 `cwd` 下 `git remote get-url origin` 得 repo_url；用 state 里记录的上次 HEAD 与当前 HEAD 求 `git rev-list old..new`，作为 `new_commits` 上报；首次无上次 HEAD 时只报 `head_commit`。拿不到 git 信息静默跳过（允许手动补关联）。

## 多用户与安全

邀请制：仅 admin 可建用户；数据按 user_id 完全隔离；密码 bcrypt；API token 只存 hash；公网 TLS 交给 Caddy。

## 一键接入与分发（M6）

- `GET /install.sh`（不鉴权）：返回 bash 安装脚本；服务端地址按请求推导
  （`X-Forwarded-Proto`/`X-Forwarded-Host`，默认 `http://<Host>`）。
  脚本校验 Linux/x86_64，`curl` 下载 `/dl/recall` 到 `~/.local/bin`，
  再 `exec recall install --server <推导URL> --token <参数> --yes`；缺 `--token` 非零退出。
- `GET /dl/recall`（不鉴权）：流式返回 `/proc/self/exe`（即服务端二进制本身），读不到时 500。
- 三份适配器文件（kimi/zcode hook、opencode 插件）由仓库根 `assets.go` 的
  `go:embed` 打进二进制，`install` 释放到 `~/.local/bin`（0755）与
  `~/.config/opencode/plugins/`；adapters/ 是唯一真源，不存在第二份逻辑。
- `recall install` 的边界（已拍板）：允许自动改 agent 用户级配置，但必须
  备份（`<file>.bak.<时间戳>`）+ 幂等（kimi 用 `# >>> recordaisys` 标记块、
  zcode 以 command 路径为幂等键做 map 级合并不丢字段、opencode 按文件内容比对）+
  可精确卸载（`recall uninstall` 按标记/路径移除，保留其余内容）；
  二进制与安装脚本下载不鉴权；install/doctor/uninstall 一次做全。
- agent 目录解析集中在 `internal/agents`，支持 `KIMI_CODE_HOME`、`ZCODE_HOME`、
  `OPENCODE_HOME`（以及 HOME/XDG_CONFIG_HOME）覆盖。
- `doctor` 每项输出 OK/WARN/FAIL，存在 FAIL 时退出码非零；
  `state.json` 各会话记录 `updated_at`（最后成功上传时间），用于发现 agent 升级导致的协议漂移。

## Web UI（第一版范围）

登录页；会话列表（全文搜索框 + agent/repo/时间过滤）；会话详情（完整转录渲染 + git 关联展示/增删）；token 管理页；admin 用户管理页。

## 路线图（本版不做）

MCP server（包 REST API）、网页版 agent 采集、共享空间、branch/tag 检索键、开放注册。

## 里程碑

- **M1** 服务端核心：schema、auth、ingest、查询 API、单测
- **M2** CLI：serve/search/get/link/collect + 配置
- **M3** Web UI
- **M4** 适配器：kimi-code hook、opencode 插件、zcode hook、skill
- **M5** Dockerfile、compose、Caddyfile 示例、README
