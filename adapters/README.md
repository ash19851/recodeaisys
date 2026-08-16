# recordaisys 采集适配器

三家 agent 的会话采集接入 + 一个通用 skill。所有方式最终都走
`recall` CLI 上传（增量、幂等），失败均静默、绝不影响 agent 主流程。

> **推荐：`recall install` 已自动化以下全部步骤。**
> 在 agent 机器上执行
> `curl -sL http://<server>:8080/install.sh | sh -s -- --token rk_...`
> 即可完成：下载二进制、写 `~/.recall/config.toml`、按本文件第 1-3 节
> 释放脚本并写入各 agent 的用户级配置（改前自动备份，幂等，可
> `recall uninstall` 精确移除）。以下手动步骤仅作参考与排障用。

## 0. 公共准备：安装 recall 并配置 token

在服务端（recall 服务器所在机器）：

```bash
recall user add <你的用户名> --admin --db /data/recall.db   # 首个账号加 --admin
recall token create --user <你的用户名> --db /data/recall.db
# 打印出的 rk_... 只显示一次，立即保存
```

在使用采集的机器上：

1. 把 `recall` 二进制放进 PATH（`command -v recall` 应成功）。
2. 写 `~/.recall/config.toml`：

   ```toml
   server = "https://recall.example.com"   # 或 http://127.0.0.1:8080
   token = "rk_..."
   ```

3. 验证：`recall search`（能连上即返回结果或 "no sessions found"）。

> 两个 hook 脚本均支持 `RECALL_BIN` 环境变量覆盖 recall 路径。

---

## 1. kimi-code（SessionEnd hook）

hook 在会话结束时触发一次，CLI 从 `~/.kimi-code/sessions/` 定位该会话的
`agents/*/wire.jsonl` 并以 `--final` 上传。

```bash
chmod +x adapters/kimi-code/recall-hook.sh
mkdir -p ~/.local/bin
cp adapters/kimi-code/recall-hook.sh ~/.local/bin/recall-kimi-hook.sh
```

`~/.kimi-code/config.toml` 增加（与已有内容合并）：

```toml
[[hooks]]
event = "SessionEnd"
matcher = "exit|archive"
command = "~/.local/bin/recall-kimi-hook.sh"
timeout = 10
```

kimi-code 会把含 `session_id`、`cwd` 的 JSON 经 stdin 传给脚本；
脚本后台调用 `recall collect kimi-code --hook-json --final`。

---

## 2. zcode（Stop hook，仅用户级）

注意：zcode 的项目级 hooks 不会执行，只能装用户级。
`~/.zcode/cli/config.json` 增加（与已有内容合并）：

```json
{
  "hooks": {
    "enabled": true,
    "events": {
      "Stop": [
        { "command": "~/.local/bin/recall-zcode-hook.sh" }
      ]
    }
  }
}
```

安装脚本：

```bash
chmod +x adapters/zcode/recall-hook.sh
cp adapters/zcode/recall-hook.sh ~/.local/bin/recall-zcode-hook.sh
```

stdin JSON 含 `session_id`、`cwd`、`transcript_path`。transcript 是
**临时文件，hook 返回后即被清理**，因此脚本先同步执行
`recall hook-prep` 把它拷到 `~/.recall/tmp/`，再后台
`recall collect zcode --hook-json`（上传完成后自动清理拷贝）。
Stop 每轮触发，不传 `--final`。

---

## 3. opencode（session.idle 插件）

```bash
mkdir -p ~/.config/opencode/plugins
cp adapters/opencode/recall.js ~/.config/opencode/plugins/recall.js
# 重启 opencode 生效
```

插件在 `session.idle` 时经 SDK client 拉取会话全量消息，映射为
ingest JSON（`agent="opencode"`，seq=消息序号保证幂等），管道给
`recall ingest`。消息数未变化时跳步，避免空闲期反复上报。
不设 `final`（opencode 无会话结束事件，属预期）。

---

## 4. 无 hook 的 agent：skill

复制 `adapters/skill/recall-upload/` 到 agent 的 skills 目录，
让命令 agent 在任务节点后按 SKILL.md 的指引调用
`recall collect` / `recall ingest`。约束：失败最多重试一次。

---

## 故障排查

- `~/.recall/state.json` 记录每会话上传游标与上次 HEAD；删掉对应条目
  即全量重传（服务端按 seq 幂等，安全）。
- hook 是否执行：手动模拟
  `echo '{"session_id":"test","cwd":"/tmp"}' | ~/.local/bin/recall-kimi-hook.sh`，
  然后到服务端 `recall search --agent kimi-code` 查看。
- `~/.recall/tmp/` 是 zcode transcript 的暂存目录，正常情况上传后自动清空。
