package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tna76874/jellyfin-dlna/internal/config"
)

func TestSet(t *testing.T) {
	t.Setenv("PATH", "") // kein systemctl
	t.Setenv("JFDLNA_PASSWORD", "nur-umgebung")
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"username":"u","password":"a&b"}`), 0o640); err != nil {
		t.Fatal(err)
	}
	set := func(a ...string) error { return cmdSet(context.Background(), append([]string{"-config", p}, a...)) }
	for _, a := range [][]string{{"buffer_mb", "64"}, {"allowed_containers", "mkv,ts"}, {"friendly_name", "Mein <TV>"}, {"cache_ttl", "2m"}, {}, {"buffer_mb"}} {
		if err := set(a...); err != nil {
			t.Fatalf("%v: %v", a, err)
		}
	}
	before, _ := os.ReadFile(p)
	for _, c := range []struct {
		want string
		args []string
	}{
		{"ohne Einheit", []string{"buffer_mb", "64MB"}},
		{"zwischen 0 und 1024", []string{"buffer_mb", "9999"}},
		{"buffer_mb", []string{"bufer", "1"}},
		{"mode muss", []string{"mode", "turbo"}},
		{"Anführungszeichen", []string{"friendly_name", "Mein", "TV"}},
	} {
		if err := set(c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.args, err)
		}
	}
	after, _ := os.ReadFile(p)
	if string(before) != string(after) {
		t.Error("ungültige Eingabe hat die Datei verändert")
	}
	c, err := config.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.BufferMB != 64 || string(c.Password) != "a&b" || c.FriendlyName != "Mein <TV>" || len(c.AllowedContainers) != 2 {
		t.Errorf("%+v", c)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
		t.Errorf("Rechte %v", st.Mode())
	}
}
