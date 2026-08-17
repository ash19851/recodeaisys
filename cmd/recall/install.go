package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"recordaisys/internal/agents"
	"recordaisys/internal/client"
	"recordaisys/internal/collect"
	"recordaisys/internal/config"
)

// ---- recall install ----

func cmdInstall(args []string) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	server := fs.String("server", "", "recall server base URL")
	token := fs.String("token", "", "API token (rk_...)")
	yes := fs.Bool("yes", false, "non-interactive: never prompt")
	if err := parseReordered(fs, args); err != nil {
		return err
	}

	r := bufio.NewReader(os.Stdin)
	prompt := func(label string) string {
		fmt.Print(label + ": ")
		line, _ := r.ReadString('\n')
		return strings.TrimSpace(line)
	}
	if *server == "" {
		if *yes {
			return fmt.Errorf("--server is required with --yes")
		}
		*server = prompt("server URL（如 http://192.168.1.10:8080）")
	}
	if *token == "" {
		if *yes {
			return fmt.Errorf("--token is required with --yes")
		}
		*token = prompt("token（rk_...，向管理员索取）")
	}
	if *server == "" || *token == "" {
		return fmt.Errorf("server and token are required")
	}

	cl := client.New(*server, *token)
	me, err := cl.Me(context.Background())
	if err != nil {
		var se *client.StatusError
		if errors.As(err, &se) && (se.Code == 401 || se.Code == 403) {
			return fmt.Errorf("token 无效（%s 返回 %d），请向管理员确认 token", *server, se.Code)
		}
		return fmt.Errorf("无法连接 %s: %w", *server, err)
	}
	fmt.Printf("token 验证通过（用户 %s）\n", me.Username)

	if err := config.SaveConfig(&config.Config{Server: *server, Token: *token}); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	fmt.Printf("已写入 %s\n", config.FileConfig())

	type res struct {
		name   string
		status agents.Status
		err    error
	}
	var results []res
	for _, step := range []struct {
		name string
		fn   func() (agents.Status, error)
	}{
		{"kimi-code", agents.InstallKimi},
		{"zcode", agents.InstallZcode},
		{"opencode", agents.InstallOpencode},
	} {
		st, err := step.fn()
		results = append(results, res{step.name, st, err})
	}
	for _, r := range results {
		switch {
		case r.err != nil:
			fmt.Printf("  %-10s 失败: %v\n", r.name+":", r.err)
		default:
			fmt.Printf("  %-10s %s\n", r.name+":", r.status)
		}
	}
	if !agents.StagingInPath() {
		fmt.Printf("警告: %s 不在 PATH 中，agent 的 hook 可能找不到 recall；请将其加入 PATH 后重新登录\n", agents.StagingBinDir())
	}
	fmt.Println("诊断: recall doctor")
	return nil
}

// ---- recall uninstall ----

func cmdUninstall(args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	purge := fs.Bool("purge", false, "also delete ~/.recall/config.toml")
	if err := parseReordered(fs, args); err != nil {
		return err
	}
	return runUninstall(os.Stdout, *purge)
}

func runUninstall(w io.Writer, purge bool) error {
	for _, step := range []struct {
		name string
		fn   func() (bool, error)
	}{
		{"kimi-code", agents.UninstallKimi},
		{"zcode", agents.UninstallZcode},
		{"opencode", agents.UninstallOpencode},
	} {
		removed, err := step.fn()
		switch {
		case err != nil:
			fmt.Fprintf(w, "  %-10s 失败: %v\n", step.name+":", err)
		case removed:
			fmt.Fprintf(w, "  %-10s 已移除接入\n", step.name+":")
		default:
			fmt.Fprintf(w, "  %-10s 未接入，跳过\n", step.name+":")
		}
	}
	if purge {
		if err := os.Remove(config.FileConfig()); err != nil && !os.IsNotExist(err) {
			return err
		}
		fmt.Fprintf(w, "已删除 %s（--purge）\n", config.FileConfig())
	} else {
		fmt.Fprintf(w, "保留 %s（如需一并删除：recall uninstall --purge）\n", config.FileConfig())
	}
	fmt.Fprintln(w, "二进制本体未删除：rm ~/.local/bin/recall")
	return nil
}

// ---- recall doctor ----

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	if err := parseReordered(fs, args); err != nil {
		return err
	}
	if fails := runDoctor(os.Stdout); fails > 0 {
		return fmt.Errorf("doctor: %d 项 FAIL", fails)
	}
	return nil
}

// runDoctor prints a health report and returns the number of FAIL items.
func runDoctor(w io.Writer) int {
	fails := 0
	level := func(lv, msg string) {
		fmt.Fprintf(w, "[%-4s] %s\n", lv, msg)
		if lv == "FAIL" {
			fails++
		}
	}

	cfg, err := config.LoadConfig()
	switch {
	case err != nil:
		level("FAIL", "config.toml 读取失败: "+err.Error())
	case cfg.Server == "" || cfg.Token == "":
		level("FAIL", fmt.Sprintf("config.toml 字段不完整（server/token），运行 recall install：%s", config.FileConfig()))
	default:
		level("OK", fmt.Sprintf("config.toml 完整（server=%s）", cfg.Server))
	}

	if cfg != nil && cfg.Server != "" && cfg.Token != "" {
		me, err := client.New(cfg.Server, cfg.Token).Me(context.Background())
		var se *client.StatusError
		switch {
		case err == nil:
			level("OK", fmt.Sprintf("server 可达，token 有效（用户 %s）", me.Username))
		case errors.As(err, &se) && (se.Code == 401 || se.Code == 403):
			level("FAIL", "server 可达但 token 无效或已撤销（recall token 重新生成后 recall install）")
		default:
			level("FAIL", "server 不可达: "+err.Error())
		}
	}

	// Agent wiring.
	if agents.DetectKimi() {
		if agents.KimiIntegrated() {
			level("OK", fmt.Sprintf("kimi-code 接入块在位（%s）", agents.KimiConfigPath()))
			checkFile(w, &fails, agents.KimiHookPath(), "kimi-code")
		} else {
			level("WARN", fmt.Sprintf("kimi-code 已安装但接入块缺失（recall install）：%s", agents.KimiConfigPath()))
		}
	} else {
		fmt.Fprintln(w, "[--  ] kimi-code 未安装，跳过")
	}
	if agents.DetectZcode() {
		if agents.ZcodeIntegrated() {
			level("OK", fmt.Sprintf("zcode 接入条目在位（%s）", agents.ZcodeConfigPath()))
			checkFile(w, &fails, agents.ZcodeHookPath(), "zcode")
		} else {
			level("WARN", fmt.Sprintf("zcode 已安装但接入条目缺失（recall install）：%s", agents.ZcodeConfigPath()))
		}
	} else {
		fmt.Fprintln(w, "[--  ] zcode 未安装，跳过")
	}
	if agents.DetectOpencode() {
		present, current := agents.OpencodePluginState()
		switch {
		case !present:
			level("WARN", fmt.Sprintf("opencode 已安装但插件缺失（recall install）：%s", agents.OpencodePluginsDir()))
		case !current:
			level("WARN", "opencode 插件版本与 recall 不一致（recall install 可更新）")
		default:
			level("OK", fmt.Sprintf("opencode 插件在位（%s）", agents.OpencodePluginsDir()))
		}
	} else {
		fmt.Fprintln(w, "[--  ] opencode 未安装，跳过")
	}

	if agents.StagingInPath() {
		level("OK", fmt.Sprintf("%s 在 PATH 中", agents.StagingBinDir()))
	} else {
		level("WARN", fmt.Sprintf("%s 不在 PATH 中，hook 可能找不到 recall", agents.StagingBinDir()))
	}

	// Upload recency per session (protocol-drift radar).
	state, err := config.LoadState()
	if err == nil && len(state.Sessions) > 0 {
		fmt.Fprintln(w, "上传游标（state.json）:")
		keys := make([]string, 0, len(state.Sessions))
		for k := range state.Sessions {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			st := state.Get(k)
			when := "无记录（旧版本 state 或仅失败尝试）"
			if st.UpdatedAt != "" {
				when = st.UpdatedAt
				if t, err := time.Parse(time.RFC3339, st.UpdatedAt); err == nil {
					d := time.Since(t)
					when = t.Local().Format("2006-01-02 15:04") + fmt.Sprintf("（%s 前）", humanDur(d))
				}
			}
			fmt.Fprintf(w, "  %-40s cursor=%-6d 最后上传: %s\n", k, st.Cursor, when)

			// Recorded upload failure (item 30, doctor half): data is
			// missing server-side until a retry succeeds → FAIL.
			if st.LastError != "" {
				level("FAIL", fmt.Sprintf("上传失败待重试: %s（%s）", k, st.LastError))
			}
			// Cursor drift (item 7): the local transcript shrank below the
			// uploaded cursor — the agent rewrote/compacted its history, so
			// incremental uploads are desynced. Only kimi-code keeps a
			// locally addressable transcript; missing files (zcode staged
			// copies are deleted after upload, opencode storage is not read
			// by the CLI) are not drift.
			if agent, sessionID, ok := splitStateKey(k); ok && agent == "kimi-code" && st.Cursor > 0 {
				if files, err := collect.FindKimiSessionFiles(kimiSessionsRoot(), sessionID); err == nil {
					if local := countTranscriptLines(files); local < int(st.Cursor) {
						level("WARN", fmt.Sprintf(
							"游标漂移: %s 本地 %d 行 < 已上传 cursor %d（agent 可能重写/压缩了历史，增量上传已错位）",
							k, local, st.Cursor))
					}
				}
			}
		}
	}
	return fails
}

// splitStateKey splits "agent/external_session_id" on the first slash.
func splitStateKey(key string) (agent, sessionID string, ok bool) {
	agent, sessionID, ok = strings.Cut(key, "/")
	return agent, sessionID, ok && agent != "" && sessionID != ""
}

// countTranscriptLines counts lines the way ReadMessages numbers them (the
// scan loop, including a final unterminated line) without parsing or a
// per-line size cap, so doctor never trips over huge tool results.
func countTranscriptLines(files []string) int {
	total := 0
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		r := bufio.NewReader(f)
		for {
			s, err := r.ReadString('\n')
			if len(s) > 0 {
				total++
			}
			if err != nil {
				break
			}
		}
		f.Close()
	}
	return total
}

func checkFile(w io.Writer, fails *int, path, agent string) {
	if _, err := os.Stat(path); err != nil {
		fmt.Fprintf(w, "[WARN] %s hook 脚本缺失: %s（recall install 修复）\n", agent, path)
	} else {
		fmt.Fprintf(w, "[OK  ] %s hook 脚本在位: %s\n", agent, path)
	}
}

func humanDur(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1分钟"
	case d < time.Hour:
		return fmt.Sprintf("%d分钟", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%.1f小时", d.Hours())
	default:
		return fmt.Sprintf("%d天", int(d.Hours()/24))
	}
}
