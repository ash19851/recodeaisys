# AGENTS.md

## 构建与测试

- Go 工具链不在 PATH，先执行：`export PATH="$PWD/.tools/go/bin:$PATH"`
- 构建：`go build ./...`
- 全量测试：`go test ./...`；单包：`go test ./internal/store -run TestXxx -v`
- 技术约束：纯 Go 无 CGO 单二进制；Web UI 无构建步骤（原生 HTML/JS，`embed` 进二进制）。

## 文档

- 架构规格：`docs/ARCHITECTURE.md`（实现落地后同步更新）
- 改进计划：`docs/IMPROVEMENTS.md`（项编号全文连续，任务按编号引用）

## 约定

- 完成编码任务后必须 `go build ./...` 与 `go test ./...` 全绿才算完成。
- 不执行任何 git 提交/推送操作。
