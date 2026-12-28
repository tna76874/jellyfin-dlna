package update

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const asset = "jellyfin-dlna_linux_test"

func script(version string) string { return "#!/bin/sh\necho jellyfin-dlna " + version + "\n" }

func setup(t *testing.T, bin, sumOf string) (*Updater, Release) {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("/repos/"+Repo+"/releases/latest", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v1.10.0", "assets": []map[string]string{
			{"name": asset, "browser_download_url": srv.URL + "/bin"}, {"name": sumsFile, "browser_download_url": srv.URL + "/sums"}}})
	})
	mux.HandleFunc("/bin", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, bin) })
	mux.HandleFunc("/sums", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "%064d  andere\n%x  %s\n", 0, sha256.Sum256([]byte(sumOf)), asset)
	})
	exe := filepath.Join(t.TempDir(), "jellyfin-dlna")
	if err := os.WriteFile(exe, []byte("alt"), 0o755); err != nil {
		t.Fatal(err)
	}
	u := &Updater{API: srv.URL, HTTP: srv.Client(), Exe: exe, Asset: asset, Current: "v1.9.0"}
	r, err := u.Find(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	return u, r
}

func content(t *testing.T, u *Updater) string {
	t.Helper()
	b, err := os.ReadFile(u.Exe)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestApplyAndRollback(t *testing.T) {
	good := script("v1.10.0")
	u, r := setup(t, good, good)
	if !u.Newer(r.Tag) {
		t.Error("v1.10.0 ist neuer als v1.9.0")
	}
	if err := u.Apply(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if content(t, u) != good {
		t.Error("nicht installiert")
	}
	if err := u.Rollback(r.Tag); err != nil {
		t.Fatal(err)
	}
	if content(t, u) != "alt" || !u.Skipped(r.Tag) || u.Skipped("v1.10.1") {
		t.Error("Rücknahme unvollständig")
	}
}

func TestApplyRejects(t *testing.T) {
	for name, c := range map[string]struct{ bin, sum, want string }{
		"Prüfsumme":       {script("v1.10.0"), "anderes", "Prüfsumme"},
		"falsche Version": {script("v1.9.9"), script("v1.9.9"), "Version"},
		"startet nicht":   {"#!/bin/sh\nexit 1\n", "#!/bin/sh\nexit 1\n", "startet nicht"},
	} {
		u, r := setup(t, c.bin, c.sum)
		if err := u.Apply(context.Background(), r); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if content(t, u) != "alt" {
			t.Errorf("%s: Binary verändert", name)
		}
		if left, _ := filepath.Glob(filepath.Join(filepath.Dir(u.Exe), ".*")); len(left) != 0 {
			t.Errorf("%s: Reste %v", name, left)
		}
	}
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		cur, tag string
		want     bool
	}{{"v1.2.3", "v1.2.4", true}, {"v1.2.3", "v1.2.3", false}, {"v2.0.0", "v1.9.9", false}, {"dev", "v1.0.0", false}, {"v1.0.0", "quatsch", false}} {
		if got := (&Updater{Current: c.cur}).Newer(c.tag); got != c.want {
			t.Errorf("%s -> %s: %v", c.cur, c.tag, got)
		}
	}
}
