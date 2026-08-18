# recordaisys — 架构规格

agent 对话记录与上下文召回系统。核心场景：agent（或人）拿到某个 git 仓库的某个版本后，反查"产生它的历史对话"，理解决策上下文。

## 总览

- 单二进制 `recall`（Go 1.26+，纯 Go，无 CGO），既是服务端也是 CLI。
- 存储：SQLite（WAL 模式，`modernc.org/sqlite` 驱动），FTS5 trigram 全文索引（中文可用；查询短于 3 个 rune 时自动降级为 LIKE 子串匹配——trigram 固有索引下限，2 字中文词是常见场景，单用户数据量下 LIKE 性能足够）。
- Web UI：无构建步骤的原生 HTML/JS 静态页，`embed` 进二进制。
- 部署：单 Docker 容器 + volume；公网由 Caddy 反代签 TLS（提供示例 Caddyfile，TLS 不在应用内做）。
- 只记录文本与 git 链接/版本；代码本体永远在 git，本系统不存产物。

## 仓库布局

```
assets.go                    # go:embed 三份适配器文件（adapters/ 是唯一真源；embed 不能跨 ..，故置于仓库根）
cmd/recall/                  # 入口：子命令 serve / ingest / search / projects / context / get / link / collect / token / user / hook-prep / install / uninstall / doctor / status / prune / backup / completion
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
Dockerfile                   # 多阶段：golang:1.26-alpine 构建 → alpine 运行（非 root uid 1000，含 HEALTHCHECK）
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
          task,                          -- 任务标签（user 命名空间自由 key，默认 ''）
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

**已知取舍**：连接池 `SetMaxOpenConns(1)` 使读写全串行（单用户自托管下简单可靠，
无 SQLITE_BUSY）。WAL 下本可读多写一，数据量到几十万消息前不打算动；届时再开
读连接池并保持单写连接。

## Schema 迁移

`meta` 表记 `schema_version`；`migrate()` 先跑 v1 基线（`CREATE TABLE IF NOT EXISTS`
全套，幂等），再按版本号依次应用增量迁移：每步先跑该版本的 SQL，再跑该版本的
Go 迁移（`goMigrations` 表，SQL 表达不了的行级逻辑），成功后写回版本号。无版本
记录的存量 DB 视为 v1（其表结构与基线一致，重跑基线无害）。版本高于二进制的
DB 拒绝打开。迁移历史：v2 `sessions` 加 `task TEXT NOT NULL DEFAULT ''` 列 +
`(user_id, task)` 索引；v3 `api_tokens` 加 `read_only INTEGER NOT NULL DEFAULT 0`
列（只读 token）；v4（首个 Go 迁移）把存量 `sessions.repo_url` /
`git_links.repo_url` 归一化为 `gitlink.NormalizeRepoURL` 形式（撞
UNIQUE(session_id, repo_url, commit_hash) 键的重复行按插入语义保留先来者），
使项目分组与 repo 过滤一致。当前 head 为 v4。

## 跨 agent 任务关联（task 标签）

一个逻辑任务横跨多个 session（换 agent 接力、opencode subagent、resume 新
session id、跨机器同任务）时，用同一 `task` 标签归组：

- 采集侧来源优先级：`--task` flag > `RECALL_TASK_ID` env > state.json 已存值；
  解析结果写回 state.json，后续增量上报在 env 消失后保持原标签（防漂移）。
- 机制是 env 继承：hook/插件是 agent 子进程，agent 是 shell 子进程，用户
  `export RECALL_TASK_ID=xxx` 后启动的所有 agent 自动带同一 key，agent 之间
  无需互相认识（skill 适配器在 SKILL.md 里照做）。
- ingest JSON 的 `"task"` 字段沿用空值不覆盖 upsert（同 title 的 COALESCE
  模式：空不覆盖、非空更新）。
- 查询：`GET /api/v1/sessions?task=`、`recall search --task`、Web UI 列表
  task 过滤 + 会话行 task 徽标（链接到同任务视图，`×N` 显示组内会话数，
  由列表行 `task_count` 提供）+ 详情页"同任务的其他会话"（复用列表 API）。
- 手动侧：详情页「任务分组」卡片可编辑当前会话的标签
  （`POST /sessions/{id}/task`，空串清除——与 ingest 的空不覆盖语义不同），
  或输入另一个会话 ID 把它并入当前组（只有一方有标签时另一方加入，都无则需
  先设标签）；整组重命名走 `POST /api/v1/tasks/rename {from,to}`（`to` 空串
  = 解散该组，清除全部成员标签；入口在列表 task 徽标旁的 ✎ 与详情页
  「重命名整组」按钮）。
- 合并时间线：`GET /api/v1/tasks/{label}/transcript` 返回组内会话（按
  started_at 升序，带 message_count）与全部消息按 created_at 交错的聚合
  时间线（取最近 limit 条、正序返回，默认 2000、上限 5000；每条标注来源
  `session_id`/`agent`/`session_title`）；Web UI `/task?label=` 页渲染该交错
  消息流——每条标注来源会话（点击跳该会话详情锚点）、会话切换处（不同会话
  且间隔 >30 分钟）插分隔行、支持关键词过滤与隐藏工具消息（入口：详情页
  「任务分组」卡片与列表页 task 过滤激活时的 chip 行）。

## 摄取协议（增量、幂等）

`POST /api/v1/ingest`，`Authorization: Bearer <api_token>`：

```json
{
  "agent": "kimi-code",
  "external_session_id": "sess_xxx",
  "cwd": "/home/u/proj",
  "title": "…",
  "task": "payment-refactor",
  "started_at": "…",
  "final": false,
  "repo_url": "git@github.com:u/r.git",
  "head_commit": "abc123",
  "project": "github.com/u/mono",
  "new_commits": [{"repo_url":"…","commit_hash":"…"}],
  "messages": [{"seq": 1, "external_message_id": "…", "role": "user",
                "content": "…", "tool_name": null, "created_at": "…"}]
}
```

- 服务端按 `(user, agent, external_session_id)` upsert 会话；消息幂等键仍为
  `(session_id, seq)`，但冲突时按序解析：带 `external_message_id` 的消息先按 id
  定位已有行并更新（role/content/tool_name，seq 不动——opencode tool part 从
  input 迁移到 output 即此路径）；id 定位不到且 seq 槽位被占（位置型 seq 漂移，
  如先前为空的 part 变非空）时追加到会话尾部而非丢弃；无 `external_message_id`
  时退化为内容比对兜底——内容相同视为重复上报，内容不同保留存量行、以响应中的
  `messages_conflicted` 计数显性暴露漂移。不删除任何已有数据。响应含
  `messages_inserted / messages_updated / messages_conflicted` 三个计数。
- 采集端（CLI）在 `~/.recall/state.json` 记录每会话已上传游标，只发增量；
  collect 失败（含转录扫描出错，如超 16MB 的超长行）时不推进 cursor、不清理
  zcode 暂存副本，并把错误写入该会话的 `last_error` 字段（下次成功后清空）。
- `final: true` 仅作收尾标记；opencode/zcode 无会话结束事件，`final` 允许永远不来。
- `new_commits` 自动写入 `git_links`（`created_by='auto'`）。

## 查询 / 调取 API

- `POST /api/auth/login` `{username,password}` → session cookie（Web UI 用）；API 一律 Bearer token。
- `POST /api/auth/logout`（清 cookie）、`GET /api/auth/me`（当前用户，Web UI 路由用）。
- `GET  /api/v1/sessions?repo=&commit=&agent=&task=&q=&from=&to=&sort=&order=&limit=&offset=` — commit 支持前缀匹配；`repo` 先归一化再匹配 `sessions.repo_url` 或 `git_links.repo_url`；`q` 走 FTS（短于 3 rune 降级 LIKE 子串，命中语义含 ASCII 大小写不敏感），且每行附带至多 3 条命中片段（`snippets:[{seq,text}]`——FTS 路径用 FTS5 `snippet()` 生成，LIKE 路径在 Go 侧围绕首个命中截取；命中词均以 `\x01`/`\x02` 控制符包裹——前端先整体 HTML 转义再替换为高亮标签，内容无法注入 markup，`seq` 供详情页 `#m<seq>` 锚点跳转）；from/to 过滤 started_at；`sort` 取 `updated_at`（默认）或 `started_at`、`order` 取 `desc`（默认）或 `asc`（非法值回退默认）；列表行带 `message_count`、`latest_commit`（该会话最近一条非空 commit_hash 的 git_links 记录；项目归属型空 hash 关联不算）、`task_count`（同 task 标签的会话数，无标签为 0）与 `linked_repos`（git_links 里的全部 repo，排序去重——主 repo_url 为空的会话也能在列表行显示项目归属）；列表按所选键倒序/正序。
- `GET  /api/v1/sessions/{id}` — 完整转录（含 messages + git_links）；支持 `from_seq`（排他上界，"加载更早"）与 `limit`（1-5000）分段——无参数时默认全量返回保持兼容；session 对象带 `message_count`。
- `GET  /api/v1/sessions/{id}/links` — 仅返回该会话的 git_links（关联增删后轻量刷新，不重拉转录）。
- `DELETE /api/v1/sessions/{id}` — 删除会话（属主隔离），级联删除 messages/git_links（FTS 触发器同步）。
- `POST /api/v1/prune {before: RFC3339}` — 删除该用户 updated_at 早于 before 的会话（级联同上），返回 `{sessions_deleted}`。
- `GET  /api/v1/projects` — 项目维度视图：按 repo_url 归组（归一化后的单一规范形自然聚合），每项含 `repo_url`、`session_count`（归属 = 主字段或 git_links 命中，去重计数）、`last_activity`（成员会话最大 updated_at），按 last_activity 倒序；空 repo 不列入。
- `POST /api/v1/sessions/{id}/task {task}` — 手动设置/清除（空串）任务标签，即 Web UI
  「关联会话」的底层操作：把多个会话并入同一 task 组（属主隔离，写端点）。
- `POST /api/v1/tasks/rename {from,to}` — 整组重命名任务标签：把该用户全部
  `task=from` 的会话改为 `to`（`to` 空串 = 解散该组），返回 `{updated}`（from
  不存在时 200 + updated:0，不报错；写端点）。
- `GET  /api/v1/tasks/{label}/transcript?limit=` — 任务组合并时间线：组内会话
  （started_at 升序，带 `message_count`）+ 全部消息按 created_at 交错聚合，取
  最近 limit 条、正序返回（默认 2000、上限 5000）；每条 entry 含
  `session_id/agent/session_title/seq/role/content/tool_name/created_at`（读
  端点；label 经 PathUnescape，空格/斜杠等字符可用）。
- `POST /api/v1/sessions/{id}/title {title}` — 会话重命名（`title` 空串允许，列表
  显示兜底"(无标题)"），返回更新后的会话（属主隔离，写端点）。
- `POST /api/v1/sessions/{id}/links` / `DELETE /api/v1/links/{id}` — 手动关联管理。
  `commit_hash` 可省略：空 hash 表示「会话归属该项目」（从未提交过 git 的子进程工作），
  计入项目归组与 repo 过滤，但不产生 `latest_commit`、不匹配 commit 过滤。
- 管理：`POST /api/v1/users` + `GET /api/v1/users`（仅 admin）、`POST /api/v1/tokens`、`GET /api/v1/tokens`、`DELETE /api/v1/tokens/{id}`。

## CLI

```
recall serve --addr :8080 --db /data/recall.db
recall user add <name> --admin          # 服务端本地管理（直连 DB；输密掩码读入）
recall token create --user <name> [--read-only]
                                        # 生成上报 token（直连 DB）；--read-only 只可查询不可写
recall collect <agent> [--session-id S] [--cwd D] [--transcript-path P] [--task T] [--final] [--hook-json]
                                        # 解析本地会话 → 增量上传（适配器都调它）
                                        # task 来源：--task > RECALL_TASK_ID > state.json
recall ingest                           # stdin 读完整 ingest JSON 直接 POST（opencode 插件用）
recall hook-prep                        # stdin→stdout：把 hook transcript 暂存到 ~/.recall/tmp
recall search --repo R [--commit C] [--agent A] [--task T] [--q 关键词] [--sort updated_at|started_at] [--order desc|asc] [--limit N] [--offset N] [--json]
                                        # 命中片段（#seq + 摘录，标记渲染为「」）
recall projects [--json]              # 项目列表（repo、会话数、最近活动；与 Web 同一 API）
recall get <session-id> [--role user,assistant] [--no-tools] [--json]
                                        # 输出完整转录；--role/--no-tools 过滤后仍带 #seq
recall context --commit C [--repo R] [--json]
                                        # 导出关联到 commit C（前缀匹配，可加 repo 收窄）的
                                        # 全部会话为紧凑 markdown，可直接粘进 agent prompt；
                                        # 每会话一节（id/agent/task/时间/repo+commit），
                                        # 消息按 seq 带 role 标注，超长 tool_result 截中部
                                        # （>2000 rune 保头尾、标注省略量；该格式即未来
                                        # MCP server 的输出原型）
recall link <session-id> <repo> <commit> [--note …]
recall install [--server URL] [--token T] [--yes]
                                       # 一键接入：验证 token、写 config、释放 hook/插件并接入 agent
recall uninstall [--purge]              # 按标记/路径精确移除接入；--purge 才删 config.toml
recall doctor                           # 体检：config/server/token/agent 接入/PATH/state 概览
recall status [--json]                  # 本地概览：已接入 agent + 各会话上传进度
                                        # （cursor、kimi 本地行数、final_sent、最近成功时间、
                                        #  last_error 醒目标注；纯本地，不连服务端）
recall prune --before DATE              # 删除早于 DATE（RFC3339）未再更新的会话（走 prune API）
recall backup [--db PATH] [--out PATH]  # WAL 安全快照（VACUUM INTO，直连 DB 模式）
recall completion bash|zsh              # 输出 shell 补全脚本（子命令与常用 flag）
```

CLI 配置：`~/.recall/config.toml`（server url、token，极简自写解析）；上传游标在
`~/.recall/state.json`（每 agent+session 的 cursor / 上次 HEAD / final_sent /
last_error）。hook 脚本定位 `recall` 二进制时 PATH 之外回退到
`$HOME/.local/bin/recall`（GUI 启动的 agent 常缺登录 shell 的 PATH）。
`collect` 的解析逻辑全部在 Go 内：
- `kimi-code`：在 `~/.kimi-code/sessions/` 下按目录名定位 `<id>/agents/*/wire.jsonl`
  （workDirKey 规则未公开，故全树搜索 session id 目录，多命中取最新 mtime），解析 JSONL 事件流。
- `opencode`：适配器插件直接经 SDK client 取消息，组装 ingest JSON 经 stdin 调
  `recall ingest`（CLI 不解析 opencode 存储）。每条消息填稳定的 part id 作
  `external_message_id`；跳过重发以映射结果（内容级）为签名，tool part 的状态
  迁移（pending→input→output）必然触发重发。
- `zcode`：hook 先用 `recall hook-prep` 把临时 `transcript_path` 同步暂存到
  `~/.recall/tmp`（hook 返回后原文件即被清理），再后台 `collect zcode` 读暂存副本，
  上传成功后自动清理；`hook-prep` 每次顺带按 mtime GC 超过 7 天的暂存副本
  （上传失败时副本保留供重试，靠 GC 兜底回收）。
- kimi/zcode hook 在上传前粗查 `state.json` 的 `last_error` 非空时向 stderr 打一行
  提醒（建议 `recall doctor`）；grep 级实现，失败不阻断上传。

## Git 自动关联

`collect`/`ingest` 执行时：在 `cwd` 下 `git remote get-url origin` 得 repo_url；用 state 里记录的上次 HEAD 与当前 HEAD 求 `git rev-list old..new`，作为 `new_commits` 上报；首次无上次 HEAD 时只报 `head_commit`。拿不到 git 信息静默跳过（允许手动补关联）。

**ingest enrichment**：`recall ingest` 的发送方（opencode 插件、手工 JSON）只带
`cwd`、自身不做 git 探测，入库前由 CLI 统一补空字段（`collect.EnrichPayload`，
显式提供的字段一律不覆盖）：`task` 取 `RECALL_TASK_ID` env；`repo_url` 为空时跑
`gitlink.Detect`（lastHead 取 state.json，opencode 路径由此也能上报 commit 区间）；
再从 `cwd` 向上找 `.recall.toml` 标记文件（`project = "host/owner/repo"`，沿用
归一化 repo 命名空间，可提交进 git 跨机器/worktree 共享）——git 无结果时它是
项目归属兜底，与探测到的 repo 不同时它是跨仓库逻辑项目的归属。`collect.Run`
同样带 marker 探测。服务端语义：`repo_url` 为空时用 `project` 回填；`project`
与 repo 不同则额外写一条空 `commit_hash` 的 `git_links` 归属行
（`created_by='auto'`，分组/过滤语义同手动 project-only link）。

**repo_url 归一化**：同一 repo 的不同拼写（scp `git@host:o/r.git`、`https://`、
`ssh://git@…`、带/不带 `.git`、尾斜杠、host 大小写）统一折叠为
`host/owner/repo`（host 小写，路径大小写保持）。归一化在三层生效：
采集侧（`gitlink.Detect` 与 `collect.Run`，上报前）、服务端写路径
（ingest 的 repo_url/new_commits、`POST /links` 手动关联）、查询侧
（`?repo=` 过滤输入先归一化再匹配）。归一化存量数据不回填——旧行保持
原样，仅匹配能归一化出同一字面串的过滤器（见 `gitlink.NormalizeRepoURL`
注释）。repo 过滤同时匹配 `sessions.repo_url` 与 `git_links.repo_url`
（多仓库 session、仅手动关联的 repo 也能召回）。

## 多用户与安全

邀请制：仅 admin 可建用户；数据按 user_id 完全隔离；密码 bcrypt；API token 只存 hash；公网 TLS 交给 Caddy。

- **只读 token**（v3）：`api_tokens.read_only` 标记；`recall token create --read-only` 或
  token API 传 `read_only` 创建。鉴权矩阵：只读 token 可用全部 GET 查询端点
  （sessions/session 详情/links 列表/projects/healthz），一切写端点（ingest、
  POST/DELETE links、DELETE session、prune、users/tokens 管理）经 `RequireWrite`
  中间件返回 403——泄露时不能写库。Web session cookie 不受影响。
- **token touch 节流**：`last_used_at` 距上次 <60s 不再 UPDATE（谓词写进 SQL，
  并发竞争最坏多一次幂等更新），消除高频 ingest 的写放大。

- 登录速率限制：内存固定窗口每 IP 每分钟 10 次（429），仅 slowing 暴力破解，重启即清零。
- CSRF 现状：session cookie 为 `SameSite=Lax`，跨站 POST 不带 cookie，当前 API 面（无 HTML form）下视为足够；如未来加表单需补 CSRF token。
- 安全响应头：所有响应（UI + API）带 `Content-Security-Policy: default-src 'self'`、`X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`（纵深防御，配合前端转义）。
- `install.sh` 的 base URL 推导：proxy 头与 `r.Host` fallback 走同一校验（proto 仅 http/https、host 拒引号/空白），防 shell 注入。
- ingest 校验 message `seq >= 1` 与 role 白名单，被拒请求记日志（agent/session/user/原因，不记消息内容）。
- 服务端日志（log.Printf 级）：panic recovery 记 stack；登录成功/失败/限流；ingest 拒绝原因。不记录消息内容本体。
- `user add` 交互输密用 `golang.org/x/term` 掩码读入；`--password` flag 有 shell history 风险（usage 有提示）。

## serve 运维

- 超时：`ReadHeaderTimeout` 10s；不设 `ReadTimeout`（32MB ingest 大 body 在慢上行链路合法地需要数分钟，不能被误杀）；`IdleTimeout` 120s、`WriteTimeout` 10m 阻止慢速挂连接。
- graceful shutdown：`signal.NotifyContext`（SIGINT/SIGTERM）+ `srv.Shutdown`（30s 缓冲），`docker stop` 不打断在途 ingest。
- `GET /healthz` 不鉴权，查 DB 连通（Ping）；Dockerfile `HEALTHCHECK` 与两份 docker-compose `healthcheck` 均打它。
- 容器以非 root（uid 1000）运行；bind mount 数据卷需 `chown -R 1000:1000`（README 与 deploy/fnos 说明）。

## 一键接入与分发（M6）

- `GET /install.sh`（不鉴权）：返回 bash 安装脚本；服务端地址按请求推导
  （`X-Forwarded-Proto`/`X-Forwarded-Host`，默认 `http://<Host>`）。
  脚本校验 Linux/x86_64，`curl` 下载 `/dl/recall` 到 `~/.local/bin`，
  再 `exec recall install --server <推导URL> --token <参数> --yes`；缺 `--token` 非零退出。
- `GET /dl/recall`（不鉴权）：流式返回服务端二进制本身。启动时打开
  `/proc/self/exe`（失败再退 `os.Executable()`）并保持 fd——inode 被 fd 钉住，
  启动后替换/删除磁盘上的二进制不影响下载；启动打开失败则记日志并按请求惰性重试，
  仍读不到才 500。响应走 `http.ServeContent`（支持 Range/断点续传）。
  注意：仅执行权限（如 mode 0111）的二进制能正常启动但下载必然 500——
  进程需要能**读**自己的 exe；fnOS Dockerfile 用 `RUN chmod 0755` 强制保证。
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
  漂移检测：kimi-code 会话本地 wire.jsonl 当前行数 < 已上传 cursor 时报 WARN
  （agent 重写/压缩了历史，增量上传已错位）；本地文件不存在不算漂移（可能已清理；
  zcode 暂存副本上传后即删、opencode 存储不由 CLI 读取，均跳过）。
  `last_error` 非空的会话报 FAIL（上传失败待重试，成功重试后自动清除）。
  seq/cursor 漂移的兜底修复（external_message_id 去重 + 内容校验）见摄取协议一节。

## Web UI（第一版范围）

登录页；会话列表（全文搜索框 + agent/task/repo/时间过滤 + 排序选择；全部过滤条件含
offset 双向同步进 URL querystring——刷新/收藏/分享不丢状态，详情页"返回列表"经
sessionStorage 恢复同一状态；列表行带 task 徽标、消息数、最近 commit 短 hash、
liveness 徽标——`is_final=false` 按 updated_at 分档 24h 内"进行中"/超期"停滞"；
时间列用相对时间 + title 悬浮绝对时间；过滤表单下常驻"当前过滤"chips——每个已设
条件一枚（点击 × 清除单项，尾部"清空全部"重置表单），无过滤时隐藏；`q` 命中时行下展示至多 3 条命中片段——命中词
高亮，点击直达详情页对应消息锚点 `#m<seq>`；屏幕上有"进行中"会话时每 60s 静默重拉
一次列表，不打断输入）；项目视图（`/projects`：repo 分组列表 → 点击进该项目的会话
时间线 `/?repo=X&sort=started_at&order=asc`）；会话详情（工具栏：消息内关键词过滤
——只显示命中消息并高亮（原始串切片 + 分段转义后拼固定 `<mark>`，注入安全）、
一键隐藏工具消息、"复制为 markdown"——格式与 `recall context` 单会话分节一致，
含 tool_result 超 2000 rune 截中部；长会话分批渲染：先渲染最近 500 条，顶部
"加载更早"按 `from_seq` 向前翻，深链锚点落在未加载区时自动补翻；完整转录渲染，
每条消息带 `id="m<seq>"` 锚点、滚动定位 + 闪烁提示；头部删除会话（级联，确认后
跳回列表），标题旁 ✎ 行内编辑重命名（Enter 保存 / Esc 取消，空标题允许）；「任务分组」卡片：编辑 task 标签、按会话 ID 把另一会话并入同组、
同任务会话列表；git 关联展示/增删——repo 输入框
预填会话主 repo、commit 可留空表示仅归入项目（行内显示「仅项目关联」徽标）、
  commit 输入框接受 GitHub commit URL 自动解析 hash、刷新只拉
  `/links` 轻端点；锚点 URL 可直接复制分享）；任务组合并时间线（`/task?label=`：
  组内全部消息按时间交错渲染，每条标注来源会话/agent——点击跳该会话详情锚点，
  会话切换处显示分隔行，工具栏支持关键词过滤与隐藏工具消息）；token 管理页（含一键部署命令卡片，
  创建 token 后自动填入明文）；admin 用户管理页。

## 路线图（本版不做）

MCP server（包 REST API）、网页版 agent 采集、共享空间、branch/tag 检索键、开放注册。

已评审待办的改进点（跨 agent 任务关联、检索与交互增强等）见 [IMPROVEMENTS.md](IMPROVEMENTS.md)。

## 里程碑

- **M1** 服务端核心：schema、auth、ingest、查询 API、单测
- **M2** CLI：serve/search/get/link/collect + 配置
- **M3** Web UI
- **M4** 适配器：kimi-code hook、opencode 插件、zcode hook、skill
- **M5** Dockerfile、compose、Caddyfile 示例、README
