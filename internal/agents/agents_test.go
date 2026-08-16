package agents

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"recordaisys" // package assets
)

// testEnv points every agent root and HOME at temp dirs.
func testEnv(t *testing.T) (home, kimi, zcode, oc string) {
	t.Helper()
	base := t.TempDir()
	home = filepath.Join(base, "home")
	kimi = filepath.Join(base, "kimi")
	zcode = filepath.Join(base, "zcode")
	oc = filepath.Join(base, "oc")
	for _, d := range []string{home, kimi, zcode, oc} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("KIMI_CODE_HOME", kimi)
	t.Setenv("ZCODE_HOME", zcode)
	t.Setenv("OPENCODE_HOME", oc)
	// PATH without the staging dir so detection logic is deterministic;
	// opencode detection must rely on the dir, not a binary.
	t.Setenv("PATH", "/usr/bin:/bin")
	return
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDetect(t *testing.T) {
	home, kimi, zcode, oc := testEnv(t)
	_ = home

	if !DetectKimi() {
		t.Error("kimi root exists but not detected")
	}
	if !DetectZcode() {
		t.Error("zcode root exists but not detected")
	}
	if !DetectOpencode() {
		t.Error("opencode root exists but not detected")
	}

	// Remove roots and verify detection flips.
	os.RemoveAll(kimi)
	os.RemoveAll(zcode)
	os.RemoveAll(oc)
	if DetectKimi() {
		t.Error("kimi removed but still detected")
	}
	if DetectZcode() {
		t.Error("zcode removed but still detected")
	}
	if DetectOpencode() {
		t.Error("opencode removed but still detected")
	}
}

func TestInstallKimiFirstIdempotentUninstall(t *testing.T) {
	_, kimi, _, _ := testEnv(t)

	// Pre-existing unrelated config content.
	original := "model = \"kimi-large\"\n\n[[hooks]]\nevent = \"Other\"\ncommand = \"/usr/bin/other\"\n"
	writeFile(t, KimiConfigPath(), original)

	if st, err := InstallKimi(); err != nil || st != StatusInstalled {
		t.Fatalf("first install: %v %v", st, err)
	}
	cfg := readFile(t, KimiConfigPath())
	if !strings.HasPrefix(cfg, original) {
		t.Errorf("original content not preserved:\n%s", cfg)
	}
	if !strings.Contains(cfg, "# >>> recordaisys") || !strings.Contains(cfg, "# <<< recordaisys") {
		t.Errorf("markers missing:\n%s", cfg)
	}
	if !strings.Contains(cfg, `"`+KimiHookPath()+`"`) {
		t.Errorf("command path missing:\n%s", cfg)
	}
	if got := readFile(t, KimiHookPath()); got != string(assets.KimiHook) {
		t.Errorf("released hook content differs from embedded")
	}
	if fi, err := os.Stat(KimiHookPath()); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("hook mode: %v %v", fi, err)
	}
	// Backup created for the pre-existing config.
	m, _ := filepath.Glob(KimiConfigPath() + ".bak.*")
	if len(m) != 1 {
		t.Errorf("expected 1 backup, got %v", m)
	}

	// Second install: idempotent, no new backup, content unchanged.
	if st, err := InstallKimi(); err != nil || st != StatusAlready {
		t.Fatalf("second install: %v %v", st, err)
	}
	m, _ = filepath.Glob(KimiConfigPath() + ".bak.*")
	if len(m) != 1 {
		t.Errorf("idempotent install added backups: %v", m)
	}
	if cfg2 := readFile(t, KimiConfigPath()); cfg2 != cfg {
		t.Errorf("config changed on re-install")
	}

	// Uninstall restores the original bytes.
	removed, err := UninstallKimi()
	if err != nil || !removed {
		t.Fatalf("uninstall: %v %v", removed, err)
	}
	if got := readFile(t, KimiConfigPath()); got != original {
		t.Errorf("uninstall did not restore original:\n%q\nwant\n%q", got, original)
	}
	if _, err := os.Stat(KimiHookPath()); !os.IsNotExist(err) {
		t.Errorf("hook script not removed")
	}
	// Idempotent uninstall.
	if removed, err := UninstallKimi(); err != nil || removed {
		t.Errorf("second uninstall: %v %v", removed, err)
	}
	_ = kimi
}

func TestInstallKimiFreshConfig(t *testing.T) {
	testEnv(t)
	// kimi root exists but no config.toml yet: block is created, no backup.
	if st, err := InstallKimi(); err != nil || st != StatusInstalled {
		t.Fatalf("install: %v %v", st, err)
	}
	cfg := readFile(t, KimiConfigPath())
	if !strings.Contains(cfg, "[[hooks]]") {
		t.Errorf("no hooks block:\n%s", cfg)
	}
	m, _ := filepath.Glob(KimiConfigPath() + ".bak.*")
	if len(m) != 0 {
		t.Errorf("backup created for fresh config: %v", m)
	}
}

func TestInstallKimiMissingAgent(t *testing.T) {
	home, kimi, _, _ := testEnv(t)
	os.RemoveAll(kimi)
	_ = home
	if st, err := InstallKimi(); err != nil || st != StatusAgentMissing {
		t.Fatalf("missing agent: %v %v", st, err)
	}
	if _, err := os.Stat(KimiConfigPath()); !os.IsNotExist(err) {
		t.Errorf("config should not be created for missing agent")
	}
}

func TestInstallZcodeMergePreservesFields(t *testing.T) {
	_, _, zcode, _ := testEnv(t)
	_ = zcode

	original := `{"alpha": 1, "theme": {"dark": true, "font": 14}, "hooks": {"enabled": false, "events": {"Stop": [{"command": "/usr/bin/other", "timeout": 5}], "Start": [{"command": "/x"}]}}}`
	writeFile(t, ZcodeConfigPath(), original)

	if st, err := InstallZcode(); err != nil || st != StatusInstalled {
		t.Fatalf("first install: %v %v", st, err)
	}

	var m map[string]any
	if err := json.Unmarshal([]byte(readFile(t, ZcodeConfigPath())), &m); err != nil {
		t.Fatalf("invalid JSON after install: %v", err)
	}
	if m["alpha"] != float64(1) {
		t.Errorf("alpha lost: %v", m["alpha"])
	}
	theme, _ := m["theme"].(map[string]any)
	if theme["dark"] != true || theme["font"] != float64(14) {
		t.Errorf("theme lost: %v", theme)
	}
	hooks, _ := m["hooks"].(map[string]any)
	if hooks["enabled"] != true {
		t.Errorf("hooks.enabled not set true: %v", hooks["enabled"])
	}
	events, _ := hooks["events"].(map[string]any)
	stop, _ := events["Stop"].([]any)
	if len(stop) != 2 {
		t.Fatalf("Stop should have 2 entries, got %v", stop)
	}
	first, _ := stop[0].(map[string]any)
	if first["command"] != "/usr/bin/other" || first["timeout"] != float64(5) {
		t.Errorf("existing entry altered: %v", first)
	}
	second, _ := stop[1].(map[string]any)
	if second["command"] != ZcodeHookPath() {
		t.Errorf("our entry wrong: %v", second)
	}
	if _, ok := events["Start"]; !ok {
		t.Errorf("Start event lost")
	}
	if !ZcodeIntegrated() {
		t.Error("ZcodeIntegrated should be true")
	}

	// Idempotent: second install does not duplicate.
	if st, err := InstallZcode(); err != nil || st != StatusAlready {
		t.Fatalf("second install: %v %v", st, err)
	}
	var m2 map[string]any
	if err := json.Unmarshal([]byte(readFile(t, ZcodeConfigPath())), &m2); err != nil {
		t.Fatal(err)
	}
	stop2, _, _ := zcodeStop(t, m2)
	if len(stop2) != 2 {
		t.Errorf("Stop duplicated on re-install: %v", stop2)
	}

	// Uninstall removes only our entry.
	removed, err := UninstallZcode()
	if err != nil || !removed {
		t.Fatalf("uninstall: %v %v", removed, err)
	}
	var m3 map[string]any
	json.Unmarshal([]byte(readFile(t, ZcodeConfigPath())), &m3)
	stop3, events3, _ := zcodeStop(t, m3)
	if len(stop3) != 1 || stop3[0].(map[string]any)["command"] != "/usr/bin/other" {
		t.Errorf("uninstall altered other entries: %v", stop3)
	}
	if _, ok := events3["Start"]; !ok {
		t.Errorf("Start event lost on uninstall")
	}
	if ZcodeIntegrated() {
		t.Error("ZcodeIntegrated should be false after uninstall")
	}
	if _, err := os.Stat(ZcodeHookPath()); !os.IsNotExist(err) {
		t.Errorf("hook script not removed")
	}
}

func TestInstallZcodeFreshAndOnlyOurs(t *testing.T) {
	testEnv(t)
	// No config.json at all: created with our entry only.
	if st, err := InstallZcode(); err != nil || st != StatusInstalled {
		t.Fatalf("install: %v %v", st, err)
	}
	if !ZcodeIntegrated() {
		t.Fatal("not integrated after fresh install")
	}
	// Uninstall prunes empty containers down to {}.
	if removed, err := UninstallZcode(); err != nil || !removed {
		t.Fatalf("uninstall: %v %v", removed, err)
	}
	content := strings.TrimSpace(readFile(t, ZcodeConfigPath()))
	if content != "{}" {
		t.Errorf("expected {} after pruning only-ours config, got %s", content)
	}
}

func TestInstallOpencode(t *testing.T) {
	_, _, _, oc := testEnv(t)
	_ = oc

	if st, err := InstallOpencode(); err != nil || st != StatusInstalled {
		t.Fatalf("first install: %v %v", st, err)
	}
	dst := filepath.Join(OpencodePluginsDir(), OpencodePluginName)
	if got := readFile(t, dst); got != string(assets.OpencodePlugin) {
		t.Errorf("plugin content differs from embedded")
	}
	present, current := OpencodePluginState()
	if !present || !current {
		t.Errorf("state: %v %v", present, current)
	}

	// Idempotent.
	if st, err := InstallOpencode(); err != nil || st != StatusAlready {
		t.Fatalf("second install: %v %v", st, err)
	}

	// Stale content triggers refresh with backup.
	writeFile(t, dst, "// old version\n")
	if st, err := InstallOpencode(); err != nil || st != StatusInstalled {
		t.Fatalf("refresh install: %v %v", st, err)
	}
	if got := readFile(t, dst); got != string(assets.OpencodePlugin) {
		t.Errorf("stale plugin not refreshed")
	}
	m, _ := filepath.Glob(dst + ".bak.*")
	if len(m) != 1 {
		t.Errorf("expected backup of stale plugin: %v", m)
	}

	// Uninstall.
	if removed, err := UninstallOpencode(); err != nil || !removed {
		t.Fatalf("uninstall: %v %v", removed, err)
	}
	present, _ = OpencodePluginState()
	if present {
		t.Errorf("plugin still present after uninstall")
	}
	if removed, err := UninstallOpencode(); err != nil || removed {
		t.Errorf("second uninstall: %v %v", removed, err)
	}
}

func zcodeStop(t *testing.T, root map[string]any) (stop []any, events, hooks map[string]any) {
	t.Helper()
	var ok bool
	hooks, ok = root["hooks"].(map[string]any)
	if !ok {
		t.Fatal("hooks missing")
	}
	events, ok = hooks["events"].(map[string]any)
	if !ok {
		t.Fatal("events missing")
	}
	stop, _ = events["Stop"].([]any)
	return
}

func TestStagingInPath(t *testing.T) {
	home, _, _, _ := testEnv(t)
	t.Setenv("PATH", "/usr/bin:/bin")
	if StagingInPath() {
		t.Error("staging dir not on PATH, should be false")
	}
	t.Setenv("PATH", "/usr/bin:"+filepath.Join(home, ".local", "bin"))
	if !StagingInPath() {
		t.Error("staging dir on PATH, should be true")
	}
}
