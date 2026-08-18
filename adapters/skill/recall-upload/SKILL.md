---
name: recall-upload
description: 在任务节点完成后用 recall 上传当前会话记录，供后续按 repo/commit/关键词反查决策上下文
---

# recall-upload：上传会话记录

把当前会话的对话记录上传到 recall 服务端，使其可被
`recall search` / `recall get` 按 repo、commit、关键词反查。

## 前置条件（缺一不可，否则跳过本技能）

1. `recall` 二进制已安装并在 PATH 中（`command -v recall` 成功）。
2. `~/.recall/config.toml` 已配置服务端与 token：

   ```toml
   server = "https://recall.example.com"
   token = "rk_..."
   ```

## 何时上传

在每个**任务节点完成后**（一次有意义的修改、一次调试结论、
会话即将结束），运行一次上传。不需要每条消息后都上传——
recall 按会话增量合并，重复内容不会重复入库。

## 怎么上传

- 若你的运行环境有本地会话文件且 agent 受支持（kimi-code / zcode）：

  ```bash
  recall collect <agent> --session-id <你的会话id> --cwd <项目目录>
  ```

- 其余情况（你能枚举出自己的消息序列）：手工组装 ingest JSON，
  经 stdin 交给 recall：

  ```bash
  recall ingest <<'EOF'
  {
    "agent": "manual",
    "external_session_id": "<本会话稳定id>",
    "cwd": "<项目目录>",
    "messages": [
      {"seq": 1, "role": "user", "content": "..."},
      {"seq": 2, "role": "assistant", "content": "..."},
      {"seq": 3, "role": "tool_call", "tool_name": "bash", "content": "..."},
      {"seq": 4, "role": "tool_result", "content": "..."}
    ]
  }
  EOF
  ```

  要点：`seq` 用稳定递增序号（重复上报幂等）；消息逐字转录，
  工具调用与结果也一并入库；`cwd` 给定时服务端会自动关联
  该目录的 git repo 与新 commit。

## 任务标签（RECALL_TASK_ID）

一个逻辑任务常横跨多个会话（换 agent 接力、subagent、resume、跨机器）。
打上同一任务标签后，这些会话在服务端归为一组，可按标签过滤、
在详情页看到"同任务的其他会话"。

机制是**环境变量继承**：你（用户）在 shell 里 export 后启动的所有
agent/hook/子进程自动带上同一标签，agent 之间无需互相认识：

```bash
export RECALL_TASK_ID="payment-refactor-0817"
# 之后启动的所有 agent 会话都会带上这个标签，直到 unset 或换新值
```

- `recall collect` / `recall ingest` 会自动读取该变量并随上报携带
  （也可用 `--task` 显式指定，优先级 `--task` > 环境变量 > 已存值）。
- 首次上报后标签记录在 `~/.recall/state.json`，后续增量上报即使
  环境变量不在了也保持原标签，不会漂移。
- 上面的 ingest JSON 手工组装路径同样支持：加 `"task": "..."` 字段，
  或依赖环境变量由 `recall ingest` 自动附加。
- 换任务时 `unset RECALL_TASK_ID` 或 export 新值再启动新会话即可；
  已结束的会话标签不变。

## 项目标记（.recall.toml）

会话的项目归属默认来自 `cwd` 的 git origin；`recall collect` /
`recall ingest` 都会自动从 `cwd` 向上查找 `.recall.toml` 并携带其中的
`project` 值（归一化 repo 命名空间 `host/owner/repo`）。两种情况下你应
在项目根目录创建它（若不存在）：

- 工作目录不是 git 仓库或没有 origin（scratch 目录、未推送的新项目）——
  标记是项目归属的唯一来源；
- 多个仓库同属一个逻辑项目——各仓库里都指向同一个 `project` 值。

```toml
# .recall.toml（可提交进 git，跨机器/worktree 共享）
project = "github.com/owner/repo"
```

取值优先用该项目主仓库的归一化 git URL；没有主仓库时约定一个稳定唯一的
`host/owner/name` 形式标识，不要随意起名（每次会话起新名会把项目打散）。

## 失败约束

- 上传失败时**最多重试一次**；仍失败则放弃并继续原任务，
  不得阻塞或反复重试。
- 上传是旁路动作：任何情况下不得因为它改变任务本身的执行。
