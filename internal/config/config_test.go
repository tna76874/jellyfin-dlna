package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, s string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFileAndEnv(t *testing.T) {
	p := write(t, `{"username":"u","password":"p","cache_ttl":"1m","http_port":1234}`)
	t.Setenv("JFDLNA_HTTP_PORT", "4321")
	t.Setenv("JFDLNA_PASSWORD", `a"b`)
	t.Setenv("JFDLNA_ALLOWED_CONTAINERS", "MKV, ts")
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPPort != 4321 || string(c.Password) != `a"b` || time.Duration(c.CacheTTL) != time.Minute || strings.Join(c.AllowedContainers, ",") != "mkv,ts" {
		t.Errorf("%+v", c)
	}
	if s := fmt.Sprintf("%v %+v %#v %s", c, c, c, c.Password); strings.Contains(s, `a"b`) || strings.Contains(s, `a\"b`) {
		t.Error("Passwort wird formatiert ausgegeben")
	}
}

func TestErrors(t *testing.T) {
	for in, want := range map[string]string{
		`{}`:                    "Zugangsdaten fehlen",
		`{"api_key":"k"}`:       "user_id",
		`{"usernam":"x"}`:       "usernam",
		"{\n\n\"username\": x}": "Zeile 3",
		`{"username":"u","jellyfin_url":"http://a:b@c"}`: "keine Zugangsdaten",
		`{"username":"u","mode":"x","http_port":0}`:      "mode muss",
		`{"username":"u","cache_ttl":5}`:                 "Dauer",
	} {
		if _, err := Load(write(t, in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", in, err)
		}
	}
	if _, err := Load("/gibt/es/nicht"); err == nil {
		t.Error("fehlende Datei akzeptiert")
	}
}

func TestExampleConfig(t *testing.T) {
	c, err := Load("../../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	d := Default()
	c.Username, c.Password, c.Interface = "", "", ""
	if fmt.Sprintf("%+v", c) != fmt.Sprintf("%+v", d) {
		t.Errorf("Beispiel weicht von den Standardwerten ab:\n%+v\n%+v", c, d)
	}
}
