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

## 失败约束

- 上传失败时**最多重试一次**；仍失败则放弃并继续原任务，
  不得阻塞或反复重试。
- 上传是旁路动作：任何情况下不得因为它改变任务本身的执行。
