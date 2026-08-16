// Package agents detects locally installed coding agents (kimi-code,
// zcode, opencode) and manages their recordaisys integration: releasing
// hook/plugin files, editing agent user-level configs (with backup,
// idempotency and precise uninstall), and verifying the wiring.
package agents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"recordaisys" // package assets, embeds adapters/
)

// Status is the outcome of one agent integration step.
type Status int

const (
	StatusInstalled    Status = iota // wiring written now
	StatusAlready                    // wiring already present, nothing changed
	StatusAgentMissing               // agent not detected, skipped
)

func (s Status) String() string {
	switch s {
	case StatusInstalled:
		return "已安装"
	case StatusAlready:
		return "已存在，跳过"
	default:
		return "未安装，跳过"
	}
}

// File names of released artifacts.
const (
	KimiHookName       = "recall-kimi-hook.sh"
	ZcodeHookName      = "recall-zcode-hook.sh"
	OpencodePluginName = "recall.js"
)

func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

// StagingBinDir is where install releases hook scripts (and install.sh
// downloads the recall binary itself): ~/.local/bin.
func StagingBinDir() string { return filepath.Join(homeDir(), ".local", "bin") }

// KimiRoot returns the kimi-code home ($KIMI_CODE_HOME or ~/.kimi-code).
func KimiRoot() string {
	if d := os.Getenv("KIMI_CODE_HOME"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".kimi-code")
}

// KimiConfigPath returns kimi-code's user-level config.toml.
func KimiConfigPath() string { return filepath.Join(KimiRoot(), "config.toml") }

// ZcodeRoot returns the zcode home ($ZCODE_HOME or ~/.zcode).
func ZcodeRoot() string {
	if d := os.Getenv("ZCODE_HOME"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".zcode")
}

// ZcodeConfigPath returns zcode's user-level config.json.
func ZcodeConfigPath() string { return filepath.Join(ZcodeRoot(), "cli", "config.json") }

// OpencodeRoot returns the opencode config root ($OPENCODE_HOME or
// $XDG_CONFIG_HOME/opencode, default ~/.config/opencode).
func OpencodeRoot() string {
	if d := os.Getenv("OPENCODE_HOME"); d != "" {
		return d
	}
	if base, err := os.UserConfigDir(); err == nil {
		return filepath.Join(base, "opencode")
	}
	return filepath.Join(homeDir(), ".config", "opencode")
}

// OpencodePluginsDir returns opencode's plugin directory.
func OpencodePluginsDir() string { return filepath.Join(OpencodeRoot(), "plugins") }

// KimiHookPath / ZcodeHookPath are the released hook script locations.
func KimiHookPath() string  { return filepath.Join(StagingBinDir(), KimiHookName) }
func ZcodeHookPath() string { return filepath.Join(StagingBinDir(), ZcodeHookName) }

// DetectKimi reports whether kimi-code appears installed.
func DetectKimi() bool { _, err := os.Stat(KimiRoot()); return err == nil }

// DetectZcode reports whether zcode appears installed.
func DetectZcode() bool { _, err := os.Stat(ZcodeRoot()); return err == nil }

// DetectOpencode reports whether opencode appears installed (config dir or
// binary on PATH).
func DetectOpencode() bool {
	if _, err := os.Stat(OpencodeRoot()); err == nil {
		return true
	}
	_, err := exec.LookPath("opencode")
	return err == nil
}

// backup copies path to path.bak.<timestamp> (no-op when absent).
func backup(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return os.WriteFile(path+".bak."+time.Now().Format("20060102-150405"), data, 0o600)
}

// releaseFile writes content to path unless identical content is already
// there. Existing differing files are backed up first. Returns whether the
// file was written.
func releaseFile(path string, content []byte, mode os.FileMode) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, content) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if _, err := os.Stat(path); err == nil {
		if err := backup(path); err != nil {
			return false, err
		}
	}
	if err := os.WriteFile(path, content, mode); err != nil {
		return false, err
	}
	return true, nil
}

// ---- kimi-code (TOML append between markers) ----

const (
	kimiBegin = "# >>> recordaisys"
	kimiEnd   = "# <<< recordaisys"
)

func hasKimiBlock(content string) bool { return strings.Contains(content, kimiBegin) }

// InstallKimi releases the hook script and appends a marker-delimited
// [[hooks]] block to kimi-code's config.toml.
func InstallKimi() (Status, error) {
	if !DetectKimi() {
		return StatusAgentMissing, nil
	}
	hook := KimiHookPath()
	if _, err := releaseFile(hook, assets.KimiHook, 0o755); err != nil {
		return StatusAgentMissing, fmt.Errorf("release kimi hook: %w", err)
	}
	cfg := KimiConfigPath()
	data, _ := os.ReadFile(cfg)
	content := string(data)
	if hasKimiBlock(content) {
		return StatusAlready, nil
	}
	if err := backup(cfg); err != nil {
		return StatusAgentMissing, err
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	content += fmt.Sprintf("\n%s\n# auto-managed by recall; run `recall uninstall` to remove\n[[hooks]]\nevent = \"SessionEnd\"\nmatcher = \"exit|archive\"\ncommand = %q\ntimeout = 10\n%s\n", kimiBegin, hook, kimiEnd)
	if err := os.MkdirAll(KimiRoot(), 0o755); err != nil {
		return StatusAgentMissing, err
	}
	if err := os.WriteFile(cfg, []byte(content), 0o644); err != nil {
		return StatusAgentMissing, err
	}
	return StatusInstalled, nil
}

// UninstallKimi removes the marker block (restoring the original content)
// and the released hook script. Reports whether the config was changed.
func UninstallKimi() (bool, error) {
	_ = os.Remove(KimiHookPath())
	cfg := KimiConfigPath()
	data, err := os.ReadFile(cfg)
	if err != nil {
		return false, nil
	}
	content := string(data)
	if !hasKimiBlock(content) {
		return false, nil
	}
	if err := backup(cfg); err != nil {
		return false, err
	}
	var out []string
	inBlock := false
	for _, l := range strings.Split(content, "\n") {
		t := strings.TrimSpace(l)
		if t == kimiBegin {
			// Also drop the blank separator line added before the block.
			if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
				out = out[:len(out)-1]
			}
			inBlock = true
			continue
		}
		if t == kimiEnd {
			inBlock = false
			continue
		}
		if !inBlock {
			out = append(out, l)
		}
	}
	if err := os.WriteFile(cfg, []byte(strings.Join(out, "\n")), 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// KimiIntegrated reports whether the marker block is present.
func KimiIntegrated() bool {
	data, _ := os.ReadFile(KimiConfigPath())
	return hasKimiBlock(string(data))
}

// ---- zcode (JSON map-level merge) ----

// loadJSONMap reads a JSON object; missing files yield an empty map.
func loadJSONMap(path string) (map[string]any, bool, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return map[string]any{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, true, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, true, fmt.Errorf("parse %s: %w", path, err)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, true, nil
}

// submap returns parent[key] as an object, creating and storing it when
// missing or of another type.
func submap(parent map[string]any, key string) map[string]any {
	if m, ok := parent[key].(map[string]any); ok {
		return m
	}
	m := map[string]any{}
	parent[key] = m
	return m
}

// InstallZcode releases the hook script and merges our Stop-hook entry into
// zcode's config.json (hooks.enabled=true, command appended to
// hooks.events.Stop). Idempotency key: the command path. Other fields are
// preserved via map-level merge.
func InstallZcode() (Status, error) {
	if !DetectZcode() {
		return StatusAgentMissing, nil
	}
	hook := ZcodeHookPath()
	if _, err := releaseFile(hook, assets.ZcodeHook, 0o755); err != nil {
		return StatusAgentMissing, fmt.Errorf("release zcode hook: %w", err)
	}
	cfg := ZcodeConfigPath()
	root, existed, err := loadJSONMap(cfg)
	if err != nil {
		return StatusAgentMissing, err
	}
	hooks := submap(root, "hooks")
	events := submap(hooks, "events")
	stop, _ := events["Stop"].([]any)
	for _, e := range stop {
		if m, ok := e.(map[string]any); ok {
			if c, _ := m["command"].(string); c == hook {
				return StatusAlready, nil
			}
		}
	}
	if existed {
		if err := backup(cfg); err != nil {
			return StatusAgentMissing, err
		}
	}
	hooks["enabled"] = true
	events["Stop"] = append(stop, map[string]any{"command": hook})
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		return StatusAgentMissing, err
	}
	if err := writeJSON(cfg, root); err != nil {
		return StatusAgentMissing, err
	}
	return StatusInstalled, nil
}

func writeJSON(path string, m map[string]any) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// UninstallZcode removes our entry from hooks.events.Stop (pruning empty
// containers) and the released hook script.
func UninstallZcode() (bool, error) {
	_ = os.Remove(ZcodeHookPath())
	cfg := ZcodeConfigPath()
	root, _, err := loadJSONMap(cfg)
	if err != nil {
		return false, err
	}
	hooks, ok := root["hooks"].(map[string]any)
	if !ok {
		return false, nil
	}
	events, ok := hooks["events"].(map[string]any)
	if !ok {
		return false, nil
	}
	stop, ok := events["Stop"].([]any)
	if !ok {
		return false, nil
	}
	hook := ZcodeHookPath()
	var kept []any
	for _, e := range stop {
		if m, ok := e.(map[string]any); ok {
			if c, _ := m["command"].(string); c == hook {
				continue
			}
		}
		kept = append(kept, e)
	}
	if len(kept) == len(stop) {
		return false, nil // nothing of ours
	}
	if err := backup(cfg); err != nil {
		return false, err
	}
	if len(kept) == 0 {
		delete(events, "Stop")
		if len(events) == 0 {
			delete(hooks, "events")
		}
		// hooks holding nothing but our enabled flag → drop it entirely
		// (restores configs whose hooks section we created ourselves).
		if len(hooks) == 1 {
			if _, ok := hooks["enabled"]; ok {
				delete(root, "hooks")
			}
		}
		if len(hooks) == 0 {
			delete(root, "hooks")
		}
	} else {
		events["Stop"] = kept
	}
	if err := writeJSON(cfg, root); err != nil {
		return false, err
	}
	return true, nil
}

// ZcodeIntegrated reports whether our Stop entry is present.
func ZcodeIntegrated() bool {
	root, _, err := loadJSONMap(ZcodeConfigPath())
	if err != nil {
		return false
	}
	hooks, ok := root["hooks"].(map[string]any)
	if !ok {
		return false
	}
	events, ok := hooks["events"].(map[string]any)
	if !ok {
		return false
	}
	stop, _ := events["Stop"].([]any)
	for _, e := range stop {
		if m, ok := e.(map[string]any); ok {
			if c, _ := m["command"].(string); c == ZcodeHookPath() {
				return true
			}
		}
	}
	return false
}

// ---- opencode (plugin file release) ----

// InstallOpencode releases recall.js into the opencode plugins dir.
func InstallOpencode() (Status, error) {
	if !DetectOpencode() {
		return StatusAgentMissing, nil
	}
	dst := filepath.Join(OpencodePluginsDir(), OpencodePluginName)
	written, err := releaseFile(dst, assets.OpencodePlugin, 0o644)
	if err != nil {
		return StatusAgentMissing, fmt.Errorf("release opencode plugin: %w", err)
	}
	if written {
		return StatusInstalled, nil
	}
	return StatusAlready, nil
}

// UninstallOpencode removes the released plugin file.
func UninstallOpencode() (bool, error) {
	dst := filepath.Join(OpencodePluginsDir(), OpencodePluginName)
	if _, err := os.Stat(dst); err != nil {
		return false, nil
	}
	if err := os.Remove(dst); err != nil {
		return false, err
	}
	return true, nil
}

// OpencodePluginState reports whether the plugin file exists and whether it
// matches the embedded current version.
func OpencodePluginState() (present, current bool) {
	dst := filepath.Join(OpencodePluginsDir(), OpencodePluginName)
	data, err := os.ReadFile(dst)
	if err != nil {
		return false, false
	}
	return true, bytes.Equal(data, assets.OpencodePlugin)
}

// ---- environment checks ----

// StagingInPath reports whether the staging bin dir is on PATH.
func StagingInPath() bool {
	want, err := filepath.Abs(StagingBinDir())
	if err != nil {
		return false
	}
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if d == "" {
			continue
		}
		abs, err := filepath.Abs(d)
		if err == nil && abs == want {
			return true
		}
	}
	return false
}
