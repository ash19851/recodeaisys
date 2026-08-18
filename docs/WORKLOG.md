# WORKLOG

## 2026-08-18 /dl/recall 500 修复 + ingest enrichment（.recall.toml 项目标记）

**状态：完成并验收**（go build + go test ./... 全绿）。kimi-code 实施。

- 线上 `/dl/recall` 500 根因：fnOS 网页上传丢权限位 → 镜像内二进制 mode 0111
  （只执行不可读），进程能启动（+x 足够）但读 `/proc/self/exe` 失败。修复：
  `deploy/fnos/Dockerfile` 改 `RUN chmod 0755` 强制权限；服务端启动时捕获
  自身 exe fd（此后替换/删除磁盘二进制不影响下载），失败回退 `os.Executable()`
  并按请求惰性重试，响应改走 `http.ServeContent`（支持 Range）。
- ingest enrichment（IMPROVEMENTS 第 39 项）：`recall ingest` 入库前由 CLI 统一补
  空字段（`collect.EnrichPayload`）——task 取 `RECALL_TASK_ID`、repo_url 为空跑
  `gitlink.Detect`、再从 cwd 向上找 `.recall.toml`（`project = "host/o/r"`）。
  解决 herdr 编排工作流中 opencode（执行方，不允许提交代码）会话无项目归属的
  问题。ingest JSON 新增 `project` 字段；服务端 repo_url 为空时用 project 回填，
  不同则写空 `commit_hash` 的 git_links 归属行（Ingest 放宽空 hash 限制）。
  `collect.Run`（kimi/zcode hook 路径）同样带 marker 探测。
- 前一条目的 fnOS 上传待办已完成：新二进制（含 chmod 0755 兜底）已上传并
  `--no-cache` 重建，`/dl/recall` 恢复 200，开发机一键安装链路验证通过。

## 2026-08-17（晚四）交互/管理/关系三批改进（opencode 实施，kimi-code 验收）

**状态：全部完成并逐批验收**（每批：build + 全量测试 + diff 走读 + 真实 server 冒烟）。

- **A 批**：首页当前过滤 chips（单项 ×/清空全部）；task 整组重命名
  `POST /api/v1/tasks/rename`（空 to=解散；首页徽标 ✎ 与详情页按钮两入口）；
  会话标题行内编辑 `POST /sessions/{id}/title`（h2 旁 ✎）；列表删除后空页自动回退一页。
- **B 批**：任务组合并时间线——store `ListTaskTranscript`（跨会话按 created_at 交错，
  取最新 N 条正序）+ `GET /api/v1/tasks/{label}/transcript` + 新页面 `/task`
  （组成员行、会话来源标签、切换分隔行、关键词过滤/隐藏工具消息复用详情页模式），
  入口在详情页任务卡与首页 task 过滤 chip 行。
- **C 批**（纯前端）：agent 徽标配色（kimi 蓝/opencode 绿/zcode 紫/manual 琥珀）；
  列表日期分组 sticky 组头（今天/昨天/M月d日）；项目页 owner/repo 显示名；
  首页空状态接入引导卡（复用一键部署命令）。
- 测试：store/server 各批次均补用例并全绿；ARCHITECTURE.md 逐批同步。
- `deploy/fnos/recall` 已重建（21:54，含全部三批）。未提交 git。

## 2026-08-17（晚三）首页关系展示补齐 + 列表页删除

**状态：完成并验收**（全量测试绿 + 真实 server 冒烟：无主 repo 会话列表行带 linked_repos）。

- 列表行带 `linked_repos`（git_links 的全部 repo）：首页行把所有关联项目都渲染为
  时间线链接——免 commit 关联的会话主 repo_url 为空也能在首页看到归属（前一轮只
  链接化主字段，这类会话在首页仍无关系展示，本轮补齐）。
- 首页每行加「删除」按钮（confirm 后 DELETE 并原地刷新），管理入口覆盖列表页，
  不再只在详情页。
- store 新增 fillLinkedRepos（按 fillSnippets 的随行补数模式）；测试
  TestListSessionsLinkedRepos。`deploy/fnos/recall` 已重建（20:44）。

## 2026-08-17（晚二）会话管理 + 关联关系可见性

**状态：完成，kimi-code 全程实施并验收**（build + test 全绿 + 真实 server 冒烟通过）。

- 管理：详情页头部加「删除会话」（API 本就有 DELETE，补 UI）；新增
  `POST /api/v1/sessions/{id}/task` 手动设置/清除任务标签（空串清除，属主隔离）。
- 关联：详情页「任务分组」卡片——编辑 task 标签、输入会话 ID 把另一会话并入同组
  （只有一方有标签时另一方加入；都无则提示先设标签）；同任务会话列表保留。
- 关系可见：首页会话行 task 徽标变链接（跳同任务视图）并显示组规模 `×N`
  （列表 API 新增 `task_count`）；repo 变链接直达项目时间线；详情页头部徽标同样链接化。
- 免 commit 关联项目：`POST /sessions/{id}/links` 的 commit_hash 改为可选，空 hash
  =「仅归入项目」（计入 projects/repo 过滤，不产生 latest_commit、不匹配 commit 过滤）；
  详情页表单同步放宽，列表行显示「仅项目关联」徽标。
- 测试：store +3（SetSessionTask/TaskCount/ProjectOnlyLink），server +2
  （SetTaskEndpoint、ManualLinkLifecycle 按新契约更新 + 只读 token 矩阵补 task）。
- ARCHITECTURE.md 已同步。`deploy/fnos/recall` 已重建（20:21，含本轮全部改动）。
- 未提交 git。部署后旧数据无需额外操作（v4 迁移上一轮已备好）。

## 2026-08-17（晚）token 页部署命令 + 项目内会话为空修复

**状态：完成，已验收，待部署。** opencode（herdr `w6:p3`，agent 名 `coder`）实施，
kimi-code 验收：go build + go test -count=1 ./... 全绿 + diff 走读通过。

- token 页新增一键部署命令卡片（`location.origin` 推导 base，创建 token 后自动填入明文）。
- 项目内会话为空的根因：repo URL 归一化是 e9b6fab 才引入的，存量 DB 里是原始写法，
  ListProjects 按原始值分组（项目可见）而 repo 过滤先归一化（匹配不上）。修复为
  schema v4（首个 Go 迁移）：回填归一化 sessions/git_links.repo_url，git_links 撞键
  按先来者去重，幂等。详见 ARCHITECTURE.md「Schema 迁移」。
- `deploy/fnos/recall` 已重新构建（19:40，含本次修复）。上传 NAS 覆盖并重建 Compose
  即可；迁移在 Open 时自动执行，幂等无风险。
- 改动未提交（git 操作留给人）。上一条目的「schema 现 v3」为当时记录，现 head 为 v4。

## 2026-08-17 IMPROVEMENTS 全量落地

**状态：全部完成，可休息。** 38/38 项落地并逐批验收，已提交打包。

### 提交

- `e9b6fab` 落地 IMPROVEMENTS.md 全部 38 项改进（57 文件，+5483/-265）
- `de266a5` fix(web): fmtTime 误用形参 n（项目页 "n is not defined" 回归修复）

### 实施方式

herdr 窗格 `w6:p5` 的 opencode（GLM-5.3，agent 名 `coder`）分 8 批编码，
kimi-code 做架构设计与逐批验收（go build + go test -count=1 ./... + diff 走读）。
schema 现 v3（v2 sessions.task、v3 api_tokens.read_only）。
IMPROVEMENTS.md 全项已标「已落地」，ARCHITECTURE.md 已同步。

### 待办（回来后）

- [ ] 把 `deploy/fnos/recall`（14:26 构建，含 fmtTime 修复）上传 NAS 覆盖，
      重建 Compose 项目。数据零丢失（迁移只加列），data 目录已 chown 过则无需再动。
- [ ] （可选）本 WORKLOG 未提交，需要时 `git add docs/WORKLOG.md && git commit`。

### 环境备忘

- Go 工具链：`.tools/go/bin`（不在 PATH，见 AGENTS.md）
- opencode 窗格仍开着（idle，无消耗），不需要可直接关掉
- 本机无 docker，镜像级验证未做；fnOS 部署按 `deploy/fnos/README.md`
