package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"recordaisys/internal/agents"
	"recordaisys/internal/config"
)

// installEnv isolates HOME/RECALL_HOME and all agent roots in temp dirs.
func installEnv(t *testing.T) (base, home string) {
	t.Helper()
	base = t.TempDir()
	home = filepath.Join(base, "home")
	for _, d := range []string{
		home,
		filepath.Join(base, "kimi"),
		filepath.Join(base, "zcode"),
		filepath.Join(base, "oc"),
	} {
		os.MkdirAll(d, 0o755)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("RECALL_HOME", filepath.Join(home, ".recall"))
	t.Setenv("KIMI_CODE_HOME", filepath.Join(base, "kimi"))
	t.Setenv("ZCODE_HOME", filepath.Join(base, "zcode"))
	t.Setenv("OPENCODE_HOME", filepath.Join(base, "oc"))
	t.Setenv("PATH", "/usr/bin:/bin")
	return base, home
}

func meServer(t *testing.T, user string, code int) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/auth/me" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer rk_good" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		w.Write([]byte(fmt.Sprintf(`{"id":1,"username":%q,"is_admin":false}`, user)))
	}))
	t.Cleanup(ts.Close)
	_ = code
	return ts
}

func TestCmdInstallFullFlow(t *testing.T) {
	base, home := installEnv(t)
	ts := meServer(t, "alice", 0)

	// Pre-existing agent configs with unrelated content.
	kimiCfg := filepath.Join(base, "kimi", "config.toml")
	os.WriteFile(kimiCfg, []byte("model = \"k\"\n"), 0o644)
	zcfg := filepath.Join(base, "zcode", "cli", "config.json")
	os.MkdirAll(filepath.Dir(zcfg), 0o755)
	os.WriteFile(zcfg, []byte(`{"alpha":1}`), 0o644)

	if err := cmdInstall([]string{"--server", ts.URL, "--token", "rk_good", "--yes"}); err != nil {
		t.Fatal(err)
	}

	// config.toml written with the given values.
	cfg, err := config.LoadConfig()
	if err != nil || cfg.Server != ts.URL || cfg.Token != "rk_good" {
		t.Fatalf("config: %+v err=%v", cfg, err)
	}

	// All three agents wired.
	if !agents.KimiIntegrated() {
		t.Error("kimi not integrated")
	}
	if !agents.ZcodeIntegrated() {
		t.Error("zcode not integrated")
	}
	if p, _ := agents.OpencodePluginState(); !p {
		t.Error("opencode plugin missing")
	}
	// Original zcode field preserved.
	b, _ := os.ReadFile(zcfg)
	var m map[string]any
	json.Unmarshal(b, &m)
	if m["alpha"] != float64(1) {
		t.Errorf("alpha lost: %v", m)
	}

	// Idempotent second install: no new backups anywhere.
	if err := cmdInstall([]string{"--server", ts.URL, "--token", "rk_good", "--yes"}); err != nil {
		t.Fatal(err)
	}
	n := countBackups(t, base)
	if n != 2 { // one each for pre-existing kimi toml and zcode json
		t.Errorf("backups after 2 installs = %d, want 2", n)
	}

	// Uninstall (no purge): wiring gone, config.toml kept.
	var out strings.Builder
	if err := runUninstall(&out, false); err != nil {
		t.Fatal(err)
	}
	if agents.KimiIntegrated() || agents.ZcodeIntegrated() {
		t.Error("wiring still present after uninstall")
	}
	if p, _ := agents.OpencodePluginState(); p {
		t.Error("plugin still present after uninstall")
	}
	if got, _ := os.ReadFile(kimiCfg); string(got) != "model = \"k\"\n" {
		t.Errorf("kimi config not restored: %q", got)
	}
	b, _ = os.ReadFile(zcfg)
	var m2 map[string]any
	json.Unmarshal(b, &m2)
	if m2["alpha"] != float64(1) {
		t.Errorf("alpha lost after uninstall: %v", m2)
	}
	if _, ok := m2["hooks"]; ok {
		t.Errorf("our hooks section survived uninstall: %v", m2)
	}
	if _, err := os.Stat(config.FileConfig()); err != nil {
		t.Errorf("config.toml should survive plain uninstall: %v", err)
	}

	// Purge uninstall removes config.toml.
	if err := runUninstall(&out, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(config.FileConfig()); !os.IsNotExist(err) {
		t.Errorf("config.toml should be gone after --purge: %v", err)
	}
	_ = home
}

func countBackups(t *testing.T, root string) int {
	t.Helper()
	n := 0
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(filepath.Base(p), ".bak.") {
			n++
		}
		return nil
	})
	return n
}

func TestCmdInstallBadToken(t *testing.T) {
	_, _ = installEnv(t)
	ts := meServer(t, "", 0)

	err := cmdInstall([]string{"--server", ts.URL, "--token", "rk_bad", "--yes"})
	if err == nil || !strings.Contains(err.Error(), "无效") {
		t.Fatalf("err = %v, want token invalid", err)
	}
	// Nothing wired when the token is invalid.
	if agents.KimiIntegrated() || agents.ZcodeIntegrated() {
		t.Error("wiring must not happen with invalid token")
	}
	if _, err := os.Stat(config.FileConfig()); !os.IsNotExist(err) {
		t.Error("config.toml must not be written with invalid token")
	}
}

func TestCmdInstallServerUnreachable(t *testing.T) {
	_, _ = installEnv(t)
	err := cmdInstall([]string{"--server", "http://127.0.0.1:1", "--token", "rk_good", "--yes"})
	if err == nil || !strings.Contains(err.Error(), "无法连接") {
		t.Fatalf("err = %v, want unreachable", err)
	}
}

func TestCmdInstallYesRequiresFlags(t *testing.T) {
	_, _ = installEnv(t)
	if err := cmdInstall([]string{"--yes"}); err == nil {
		t.Fatal("--yes without server should fail")
	}
}

func TestRunDoctor(t *testing.T) {
	base, _ := installEnv(t)
	ts := meServer(t, "alice", 0)

	// FAIL: no config at all.
	var out strings.Builder
	if fails := runDoctor(&out); fails == 0 {
		t.Fatalf("expected FAILs with no config, output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "FAIL") {
		t.Errorf("missing FAIL line:\n%s", out.String())
	}

	// Full install then all-OK doctor.
	if err := cmdInstall([]string{"--server", ts.URL, "--token", "rk_good", "--yes"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if fails := runDoctor(&out); fails != 0 {
		t.Fatalf("expected 0 FAILs after install, got %d:\n%s", fails, out.String())
	}
	for _, want := range []string{"config.toml", "token 有效", "kimi-code 接入块在位", "zcode 接入条目在位", "opencode 插件在位"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("doctor output missing %q:\n%s", want, out.String())
		}
	}
	// PATH warning (staging dir not on PATH in this env).
	if !strings.Contains(out.String(), "不在 PATH") {
		t.Errorf("missing PATH warning:\n%s", out.String())
	}

	// State entries are listed.
	os.MkdirAll(filepath.Dir(config.FileConfig()), 0o700)
	st, _ := config.LoadState()
	st.Set("kimi-code/s1", config.SessionState{Cursor: 3, UpdatedAt: "2026-08-16T10:00:00Z"})
	st.Save()
	out.Reset()
	runDoctor(&out)
	if !strings.Contains(out.String(), "kimi-code/s1") || !strings.Contains(out.String(), "最后上传") {
		t.Errorf("state listing missing:\n%s", out.String())
	}

	// WARN branches: wiring removed while agent still present.
	runUninstall(&strings.Builder{}, false)
	out.Reset()
	fails := runDoctor(&out)
	if fails != 0 {
		t.Fatalf("WARNs must not count as FAILs: %d\n%s", fails, out.String())
	}
	if !strings.Contains(out.String(), "接入块缺失") || !strings.Contains(out.String(), "插件缺失") {
		t.Errorf("missing WARN lines:\n%s", out.String())
	}

	// FAIL branch: stale token (server up, token rejected).
	os.WriteFile(config.FileConfig(), []byte("server = \""+ts.URL+"\"\ntoken = \"rk_bad\"\n"), 0o600)
	out.Reset()
	if fails := runDoctor(&out); fails == 0 {
		t.Fatalf("invalid token must FAIL:\n%s", out.String())
	}
	_ = base
}

func TestDoctorExitCode(t *testing.T) {
	installEnv(t)
	// No config: cmdDoctor must return an error (non-zero exit).
	if err := cmdDoctor(nil); err == nil {
		t.Fatal("cmdDoctor should error when FAILs exist")
	}
}

// The me server helper above accepts only rk_good; this test uses the real
// client to prove the doctor's "server unreachable" branch.
func TestDoctorUnreachableServer(t *testing.T) {
	installEnv(t)
	os.MkdirAll(filepath.Dir(config.FileConfig()), 0o700)
	os.WriteFile(config.FileConfig(), []byte("server = \"http://127.0.0.1:1\"\ntoken = \"rk_x\"\n"), 0o600)
	var out strings.Builder
	if fails := runDoctor(&out); fails == 0 || !strings.Contains(out.String(), "不可达") {
		t.Fatalf("expected unreachable FAIL (fails=%d):\n%s", fails, out.String())
	}
	_, _ = context.Background, json.Marshal
}
