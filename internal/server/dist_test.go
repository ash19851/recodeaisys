package server

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func runBashCheck(t *testing.T, path string) (string, error) {
	t.Helper()
	out, err := exec.Command("bash", "-n", path).CombinedOutput()
	return string(out), err
}

func lookPath(name string) (string, error) { return exec.LookPath(name) }

func TestInstallSh(t *testing.T) {
	e := newEnv(t)

	resp, body := get(t, e.ts.URL+"/install.sh", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "shellscript") {
		t.Errorf("content-type = %q", ct)
	}
	// Derived from request Host by default.
	if !strings.Contains(body, e.ts.URL) {
		t.Errorf("script missing default base URL %s:\n%s", e.ts.URL, body)
	}
	for _, want := range []string{"--token", "/dl/recall", `recall" install --server`, "uname -s", "uname -m"} {
		if !strings.Contains(body, want) {
			t.Errorf("script missing %q", want)
		}
	}
}

func TestInstallShForwardedHeaders(t *testing.T) {
	e := newEnv(t)
	req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/install.sh", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "recall.example.com")
	resp, err := e.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "https://recall.example.com") {
		t.Errorf("forwarded base URL missing:\n%s", body)
	}
}

func TestDownloadBinary(t *testing.T) {
	e := newEnv(t)
	resp, err := e.ts.Client().Get(e.ts.URL + "/dl/recall")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, `filename="recall"`) {
		t.Errorf("content-disposition = %q", cd)
	}
	got, _ := io.ReadAll(resp.Body)

	self, err := os.Open("/proc/self/exe")
	if err != nil {
		t.Skip("/proc/self/exe unavailable")
	}
	defer self.Close()
	want, _ := io.ReadAll(self)
	if !bytes.Equal(got, want) {
		t.Errorf("downloaded bytes differ from running binary (got %d bytes, want %d)", len(got), len(want))
	}
	// ELF magic as a sanity check even if sizes match oddly.
	if len(got) < 4 || got[0] != 0x7f || got[1] != 'E' {
		t.Errorf("not an ELF payload")
	}
}

func TestInstallScriptBashSyntax(t *testing.T) {
	if _, err := lookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	for _, base := range []string{
		"http://127.0.0.1:8080",
		"https://recall.example.com",
		"http://[::1]:9000",
	} {
		script := InstallScript(base)
		f, err := os.CreateTemp("", "install-*.sh")
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(script)
		f.Close()
		defer os.Remove(f.Name())
		if out, err := runBashCheck(t, f.Name()); err != nil {
			t.Errorf("bash -n failed for %s: %v: %s", base, err, out)
		}
	}
}
