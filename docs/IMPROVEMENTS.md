# recordaisys — 改进点记录

2026-08-16 评审记录（两轮：功能/UX 评审 + 全量代码走读二次评审）。
按主题分组，标注优先级与落点；落地时从 P0 开始。
本文档只记录结论与理由，详细设计随实现回到 ARCHITECTURE.md。
项编号全文连续；未标注"原 N"的条目为二次评审新增。

## 一、数据完整性与静默丢失（P0，二次评审新增）

> 系统的核心承诺是"逐字转录、可反查"。以下通路都会在无人察觉时丢数据，
> 全部前置处理。

1. **（已落地）ReadMessages 吞掉 scanner 错误 → 转录静默截断（P0）**
   `collect.go` ReadMessages：`bufio.Scanner` 单行上限设了 16MB，
   超限（ErrTooLong）或 IO 错误会使 `Scan()` 提前返回 false，而
   `sc.Err()` 从未检查——错误行之后的内容全部读不到，且本次仍算
   "成功"上传、cursor 前进。超长 tool_result（大文件 cat、base64）
   是常见触发场景；zcode 场景下 hook-prep 暂存副本还会在这次
   "成功"上传后被 cleanupStaged 删掉，尾部数据永久丢失。
   修复：检查 `sc.Err()`，失败时不推进 cursor、暂存文件不清理，
   并记录 `last_error`（联动 30）。
2. **（已落地）opencode 位置型 seq + 服务端 DO NOTHING → 内容变更静默丢弃（P0）**
   `recall.js` toIngestMessages 按 part 循环位置分配 seq，配合服务端
   `ON CONFLICT(session_id, seq) DO NOTHING` 有两个必现丢数据路径：
   a) tool part 从 `input`（tool_call）迁移到 `output`（tool_result）
   时 seq 不变、内容不同，二次上报被静默丢弃，库里留下过时 tool_call；
   b) 先前为 null 的 part（pending 工具）后来变非空会**中插一条消息，
   后续所有 seq 错位，全部新内容被静默丢弃**。且 `lastUploadedCount`
   以 part 总数为跳过依据，part 数不变的状态迁移永远不会重发。
   schema 里专为此设计的 `external_message_id` 目前无人填充。
   修复：插件填稳定 part id；服务端对 seq 冲突按 external_message_id /
   内容 hash 兜底（与 7 同根因，但这里是已知必现实例，故提为 P0）。
3. **（已落地）hook 脚本依赖 PATH，GUI 环境下静默失效（P0）**
   kimi/zcode hook 第一行 `command -v recall || exit 0`：GUI 启动的
   agent（非登录 shell）PATH 常与登录 shell 不同，找不到 recall 即
   静默退出，数据悄悄缺。doctor 检查的是当前 shell 的 PATH，测不出
   这个缺口。修复：hook 内 fallback 到绝对路径
   `$HOME/.local/bin/recall`；doctor 可提示此风险。
4. **（已落地）hook-prep 暂存文件失败路径泄漏（P2 小项，同主题顺带）**
   `cleanupStaged` 只在上传成功后调用；上传失败时 `~/.recall/tmp`
   持续累积。修复：按 mtime 做简单 GC（如保留 7 天）。

## 二、跨 agent 任务关联（P0，核心诉求）

问题：一个逻辑任务横跨多个 session 时（换 agent 接力、opencode subagent
独立 session、resume 产生新 session id、跨机器同任务），库里彼此孤立，
只能靠 repo/commit 间接碰上。kimi-code 的 subagent 已经由
`agents/*/wire.jsonl` 合并进同一 session，断点在跨 session。

- **方案 A（推荐主线）：task 标签**（已落地，2026-08-17）
  - `sessions` 加列 `task TEXT NOT NULL DEFAULT ''`（user 命名空间下自由 key）；
    ingest JSON 加 `"task"` 字段；upsert 沿用"空值不覆盖"语义
    （同 `sessions.go` title 的 COALESCE 模式）。
  - 采集侧来源优先级：`--task` flag > `RECALL_TASK_ID` env > state.json 已存值
    （state 里记录，防止后续增量上报时 env 变化导致标签漂移）。
  - 关键机制：env 继承。hook/插件是 agent 子进程，agent 是 shell 子进程；
    用户 `export RECALL_TASK_ID=xxx` 后启动的所有 agent 自动带同一 key，
    agent 之间无需互相认识。skill 适配器在 SKILL.md 里照做。
  - 查询：`GET /api/v1/sessions?task=`、`recall search --task`、
    Web UI 分组 + 详情页"同任务的其他会话"。索引 `(user_id, task)`。
- **方案 B（手动逃生口，可后置）**：`session_links(session_id,
  related_session_id, kind, created_by)`，kind ∈ manual/handoff/subagent/
  resumed。适合事后手动补关联（`recall link-session A B`）、opencode
  subagent 已知 parent id 时自动建边。采集时通常不知道对方 id，不能当自动机制。
- **方案 C（演进路径，现在不做）**：tasks 实体表（任务级标题/状态/聚合时间线）。
  A 的 key 可无痛迁为外键，等确实需要任务级元数据再做。

前置：schema 迁移机制。当前 `migrate()` 只有 `CREATE TABLE IF NOT EXISTS`，
没有列级迁移能力。用已有 `meta` 表记 `schema_version`，做版本化迁移
（第一步即 `ALTER TABLE sessions ADD COLUMN task`）。

## 三、数据正确性与召回率（P0/P1）

5. **（已落地）repo_url 归一化（P0）**：`git remote get-url origin` 原文入库，
   `git@github.com:u/r.git` / `https://github.com/u/r.git` / 带不带 `.git`
   是三个值，exact-match 的 repo 过滤与跨机器 commit 关联都会漏。
   采集侧归一：scp 语法转 host/path、去 `.git`、去尾斜杠、host 小写。
6. **（已落地）repo 过滤同时查 git_links（P0）**：`SessionFilter.Repo` 只匹配
   `sessions.repo_url` 主字段，多仓库 session 漏召回。改为
   `s.repo_url = ? OR EXISTS(SELECT 1 FROM git_links gl
   WHERE gl.session_id = s.id AND gl.repo_url = ?)`。
7. **（已落地）seq/cursor 漂移防护（P1）**：seq 是拼接行号，`ON CONFLICT DO NOTHING`
   静默跳过。agent 升级压缩/重写 wire 历史后行号复用但内容不同，新内容被
   静默丢弃。缓解：doctor 增加"本地行数 < 已上传 cursor"漂移检测；更彻底
   是上报带 external_message_id 去重兜底，或服务端对 seq 冲突校验内容 hash。
   （与 2 同根因；2 是 opencode 已知必现实例，先修。）
8. **（已落地）FTS 短查询降级（P1）**：trigram 固有缺陷，中文 2 字词常见。query 短于
   3 个 rune 时降级为 LIKE 子串匹配（单用户数据量性能足够），消除
   "明明有却搜不到"。改动集中在 `sessions.go` 的 Query 分支一处。

## 四、安全加固（P1/P2，二次评审新增）

9. **（已落地）serve 超时不全（P1）**：只有 `ReadHeaderTimeout`，公网下慢速读写
   可挂住连接。补 `IdleTimeout` / `WriteTimeout`；`ReadTimeout` 需权衡
   32MB ingest 大 body（可只设 Idle + Write）。
10. **（已落地）requestBase fallback 绕过注入校验（P1 小改）**：主路径校验了
    引号/空白，`dist.go` 里 fallback `"http://"+r.Host` 未校验，而 Host
    是请求方可控的。统一走同一校验函数。
11. **（已落地）promptPassword 明文回显（P2）**：`user add` 交互输密明文回显，
    `--password` 会进 shell history。用 `golang.org/x/term` 掩码读入。
12. **（已落地）UI 安全响应头（P1 小改）**：加 `Content-Security-Policy:
    default-src 'self'`、`X-Content-Type-Options: nosniff`、
    `X-Frame-Options: DENY` 一个中间件。app.js 的 esc 目前正确，
    这是纵深防御。
13. **（已落地）小项（P2）**：login 加速率限制（公网部署时，内存 bucket 即可）；
    ingest 校验 `seq >= 1`（当前无下界校验）；CSRF 可选加"自定义头
    必须存在"要求（现依赖 SameSite=Lax，基本够用）。

## 五、功能与运维（P1/P2）

14. **（已落地）`recall context --commit C`（P1，原 5）**：面向核心场景的一条命令——输出紧凑
    markdown（裁剪冗长 tool_result、按 session 分节），可直接粘贴进 agent
    prompt；同时作为未来 MCP server 的输出格式原型。
15. **（已落地）retention/prune（P2，原 6）**：verbatim 转录（尤其 tool_result）增长快，FTS
    同步膨胀。提供 `recall prune --before DATE` 与删除 session API；README 补
    备份方法（WAL 下用 `sqlite3 .backup` / `VACUUM INTO` 而非直接拷文件），
    可封装 `recall backup` 子命令。
16. **（已落地）graceful shutdown（P1 小改，新增）**：`serve` 收到 SIGTERM 直接退出，
    Docker stop 会打断在途 ingest。`signal.NotifyContext` + `srv.Shutdown`。
17. **（已落地）`/healthz` 健康检查（P1 小改，新增）**：不鉴权、查 DB 连通即可；
    Dockerfile `HEALTHCHECK` + compose `healthcheck`，fnOS 上好监控。
18. **（已落地）服务端零日志（P1，新增）**：panic recovery 吞掉后无痕迹（`server.go`
    Handler），ingest 被拒（invalid role 等）也无记录。至少 `log.Printf`
    级别的请求/拒绝日志——这也是排查"采集侧数据缺失"的必要工具。
19. **（已落地）容器以 root 运行（P2，新增）**：alpine 运行 stage 加 `USER`，
    volume 属主在部署文档说明一次。
20. **（已落地）只读 token（P2，自原 7 拆出）**：反查侧专用，限制只能调
    search/get，泄露时不能写库。

## 六、使用与人性化交互（P1，首轮评审）

### Web UI

21. **（已落地）搜索命中片段与高亮（最大单项，原 8）**：现在 `q` 搜完只得到 session 列表，
    要点进去从头翻才知道命中在哪。列表行直接展示每个 session 的 2-3 条命中
    消息片段（FTS5 `snippet()`），命中词高亮，点击直达详情页对应消息锚点
    （消息加 `#m<seq>` 锚点）。这是"反查"场景最核心的体验缺口。
22. **（已落地）URL 状态同步（原 9）**：过滤条件（q/agent/repo/commit/from/to/offset）写进
    URL querystring，可刷新、可收藏、可分享（同账号）；详情页"返回列表"
    当前硬编码 `href="/"`，返回后过滤与页码全丢，一并解决。
23. **（已落地）详情页可用性（原 10）**：消息内关键词过滤/高亮、role 过滤（一键隐藏 tool
    noise）；长会话分批渲染（几千条消息一次性 innerHTML 会卡，联动 34 的
    API 分段）；"复制为 markdown"按钮（与 `recall context` 同格式）。
24. **（已落地）状态与时间的拟人化（原 11）**：列表/详情用相对时间（"3 小时前"）+ 绝对时间
    title 悬浮；`is_final=false` 的会话按 updated_at 分档显示
    "进行中"（24h 内）/"停滞"，进行中的行定时自动刷新。现在所有未 final
    的会话视觉上无区别，看不出死活。
25. **（已落地）列表行信息增强（原 12）**：显示消息数与最近关联 commit 短 hash（ListSessions
    加 COUNT/子查询字段），title（首条 user 消息截断 80 字）信息量低时
    有补充依据。
26. **（已落地）手动添加 git 关联的便利性（原 13）**：详情页 repo_url 预填 session 主 repo；
    commit 输入框接受 GitHub commit URL 自动解析 hash。顺带补
    `GET /api/v1/sessions/{id}/links`——现在 renderLinks 刷新一次关联
    要重拉整个 session（含全部 messages）。
38. **项目维度会话时间线（P1，2026-08-16 新增需求；已落地）**：会话历史按 git 项目
    （repo_url）汇总，项目内按时间排序，时间线上标注各会话关联的 commit——
    核心场景"这个仓库/这个版本由哪些对话产生"的自然浏览视角。
    - API：`GET /api/v1/projects` 返回项目列表（repo_url、session 数、
      最近活动时间；归属统计同时计入 git_links，同 6 的归属语义）；项目内
      时间线复用 `GET /sessions?repo=`，加 `sort=started_at` 排序参数，
      不新建端点。
    - Web UI：新增"项目"视图：项目列表 → 项目内会话时间线（按时间排序，
      行内带最近关联 commit 短 hash，联动 25），点击进详情。
    - CLI：`recall projects` 列出项目（小项，与 Web 同一 API）。
    - 依赖：分组键必须是归一化后的 repo_url，**先于本项落 5**（否则同一
      项目裂成多组）；多仓库 session 归属依赖 6。排期紧随 5/6。
    - 落地说明：列表行 commit 短 hash 已随本项实现（`latest_commit` 字段，
      最近一条 git_links）；消息数展示仍留给 25。
39. **（已落地，2026-08-18）ingest enrichment 与 `.recall.toml` 项目标记**：
    编排工作流（如 kimi 经 herdr 调 opencode）中执行方 agent 不允许提交代码，
    且 opencode 插件走 `recall ingest` 只带 `cwd`、从不做 git 探测——会话完全
    没有项目归属。方案：CLI 在 ingest 前统一补空字段（`collect.EnrichPayload`）：
    task 取 `RECALL_TASK_ID`（顺带坐实 skill 文档既有的承诺）、`repo_url` 为空时
    跑 `gitlink.Detect`、再从 `cwd` 向上找 `.recall.toml`（`project = "host/o/r"`，
    复用归一化 repo 命名空间，可提交进 git 共享）——git 无结果时作归属兜底，
    与 repo 不同时作跨仓库逻辑项目归属（ingest JSON 新增 `project` 字段，
    服务端回填 repo_url 或写空 `commit_hash` 的 `git_links` 归属行）。
    显式字段不覆盖；服务端 schema 无迁移。

### CLI

27. **（已落地）`recall search` 命中片段 + 分页参数（原 14）**：输出每个 session 的命中 snippet
    （同 Web）；补 `--limit/--offset` flag（当前只能拿服务端默认 50 条，
    无翻页能力）。
28. **（已落地）`recall get` 过滤（原 15）**：`--role user,assistant` / `--no-tools`，输出直接
    适合喂 agent 或人读，不用在 tool noise 里翻。
29. **（已落地）shell 补全（P2，原 16）**：bash/zsh completion 脚本。

### 采集侧可观测性

30. **（已落地）失败显性化（原 17）**：hook 后台上传失败（zcode 先暂存后后台传）用户无感知，
    数据悄悄缺。collect 失败时把错误写入 state.json（`last_error` 字段），
    doctor 报 FAIL 并显示；hook 下次触发检测到 `last_error` 非空时向
    stderr 提醒一次。（1/3 的修复都依赖此机制兜底。）
31. **（已落地）`recall status`（原 18）**：一眼看到本机接入了哪些 agent、各 session 上传进度、
    最近成功上传时间。doctor 偏"体检对错"，status 偏"日常查看"；也可作为
    `doctor --verbose` 合并实现。

## 七、性能与规模（P2，知晓级，二次评审新增）

单用户自托管下多数不是当前瓶颈，记录取舍与低成本优化：

32. **（已落地）单连接全串行**：`SetMaxOpenConns(1)` 读写全串行，Web UI 大查询会阻塞
    ingest。WAL 下可读多写一；数据量到几十万消息前不必动，先在
    ARCHITECTURE.md 记为已知取舍。
33. **（已落地）TouchAPIToken 写放大**：每次认证请求都 UPDATE `last_used_at`，
    高频 ingest 时无谓写。节流到距上次 >60s 才 touch。
34. **（已落地）`GET /sessions/{id}` 全量返回**：messages 无分段无裁剪，长会话响应大。
    与 23（UI 分批渲染）联动做分段或字段裁剪。

## 八、工程质量与测试（P2，二次评审新增）

35. **（已落地）internal/auth 零测试**：session 签名/过期/tamper、token 认证路径是
    安全核心，值得补单测。
36. **（已落地）ParseLine fuzz**：输入是任意外部 JSONL，是 fuzz 的理想对象；
    用 testdata 现有语料做种子，长期防 agent 协议漂移回归。
37. **（已落地）isUniqueViolation 字符串匹配**：靠 `strings.Contains("UNIQUE
    constraint failed")` 判定，驱动升级即脆断。仅 users.go 一处使用，
    可改为 upsert 语义消除。

## 建议落地顺序（2026-08-16 二次评审修订）

> 2026-08-17：全部 38 项已按此顺序分八批落地并逐批验收（构建+全量测试绿），
> 各批次实现细节见 ARCHITECTURE.md 对应章节。

数据完整性（1-4，核心承诺）→ task 关联（二，含 schema_version 前置）→
repo_url 归一化 + repo 过滤修正（5/6）→ 项目维度会话时间线（38）→
安全与运维小改批次
（9-13、16-19，多数是一小时内的小改）→ 搜索命中片段（21）+
search/get 增强（27/28）→ seq 漂移防护（7，若 2 未顺带覆盖）→
FTS 降级（8）→ context 导出（14）→ 其余按序。
