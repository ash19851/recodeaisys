package web

import (
	"io/fs"
	"strings"
	"testing"
)

func TestEmbeddedAssets(t *testing.T) {
	for _, name := range []string{
		"index.html", "login.html", "session.html", "tokens.html", "users.html", "projects.html", "task.html", "app.js", "style.css",
	} {
		b, err := fs.ReadFile(FS, name)
		if err != nil {
			t.Errorf("missing embedded asset %s: %v", name, err)
			continue
		}
		if len(b) == 0 {
			t.Errorf("embedded asset %s is empty", name)
		}
	}
}

func TestPagesReferenceApp(t *testing.T) {
	for _, name := range []string{"index.html", "login.html", "session.html", "tokens.html", "users.html", "projects.html", "task.html"} {
		b, err := fs.ReadFile(FS, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		s := string(b)
		if !strings.Contains(s, "/app.js") || !strings.Contains(s, "/style.css") {
			t.Errorf("%s does not reference app.js/style.css", name)
		}
		if !strings.Contains(s, `lang="zh-CN"`) {
			t.Errorf("%s missing zh-CN lang", name)
		}
	}
}
