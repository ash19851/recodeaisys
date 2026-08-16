package config

import (
	"os"
	"path/filepath"
	"testing"
)

func withHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("RECALL_HOME", dir)
	return dir
}

func TestConfigRoundtrip(t *testing.T) {
	dir := withHome(t)
	os.WriteFile(filepath.Join(dir, "config.toml"), []byte(
		"# comment\nserver = \"http://localhost:8080\"\ntoken='rk_abc'\n\nbogus line\n"), 0o600)

	c, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.Server != "http://localhost:8080" || c.Token != "rk_abc" {
		t.Fatalf("config = %+v", c)
	}

	if err := SaveConfig(&Config{Server: "http://x:9", Token: "rk_2"}); err != nil {
		t.Fatal(err)
	}
	c2, err := LoadConfig()
	if err != nil || c2.Server != "http://x:9" || c2.Token != "rk_2" {
		t.Fatalf("after save: %+v err=%v", c2, err)
	}
}

func TestConfigMissing(t *testing.T) {
	withHome(t)
	c, err := LoadConfig()
	if err != nil || c.Server != "" || c.Token != "" {
		t.Fatalf("missing config: %+v err=%v", c, err)
	}
}

func TestStateRoundtrip(t *testing.T) {
	withHome(t)
	s, err := LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if s.Get("kimi-code/s1") != (SessionState{}) {
		t.Fatal("fresh state should be empty")
	}
	s.Set("kimi-code/s1", SessionState{Cursor: 6, Head: "abc"})
	s.Set("zcode/z1", SessionState{Cursor: 2, FinalSent: true})
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	s2, err := LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if got := s2.Get("kimi-code/s1"); got.Cursor != 6 || got.Head != "abc" || got.FinalSent {
		t.Errorf("kimi state = %+v", got)
	}
	if got := s2.Get("zcode/z1"); got.Cursor != 2 || !got.FinalSent || got.Head != "" {
		t.Errorf("zcode state = %+v", got)
	}
	if got := s2.Get("missing/x"); got != (SessionState{}) {
		t.Errorf("unknown key = %+v", got)
	}
}

func TestStateMissing(t *testing.T) {
	withHome(t)
	s, err := LoadState()
	if err != nil || s.Sessions == nil {
		t.Fatalf("missing state: %+v err=%v", s, err)
	}
}
