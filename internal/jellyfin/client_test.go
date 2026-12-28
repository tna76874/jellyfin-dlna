package jellyfin_test

import (
	"context"
	"errors"
	"testing"

	"github.com/tna76874/jellyfin-dlna/internal/fakejellyfin"
	"github.com/tna76874/jellyfin-dlna/internal/jellyfin"
)

func client(f *fakejellyfin.Server, password string) *jellyfin.Client {
	return jellyfin.New(jellyfin.Options{BaseURL: f.URL, Username: fakejellyfin.User, Password: password, DeviceID: "dev ice", Version: "1"})
}

func TestReloginOnceAfter401(t *testing.T) {
	f := fakejellyfin.New()
	defer f.Close()
	c := client(f, fakejellyfin.Password)
	for range 2 {
		if _, err := c.Views(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if f.Logins != 1 {
		t.Errorf("%d Anmeldungen, erwartet 1", f.Logins)
	}
	if got := f.Log("/UserViews")[0]; got.Auth != `MediaBrowser Token="tokentoken1"` || got.Query != "userId="+fakejellyfin.UserID {
		t.Errorf("Anfrage: %+v", got)
	}
	f.Expire()
	if _, err := c.Views(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.Logins != 2 {
		t.Errorf("%d Anmeldungen, erwartet 2", f.Logins)
	}
}

// Jellyfin sperrt Konten nach wenigen Fehlversuchen.
func TestWrongPasswordIsNotHammered(t *testing.T) {
	f := fakejellyfin.New()
	defer f.Close()
	c := client(f, "falsch")
	for range 10 {
		if _, err := c.Views(context.Background()); !errors.Is(err, jellyfin.ErrCredentials) {
			t.Fatalf("Fehler: %v", err)
		}
	}
	if f.Logins != 1 {
		t.Errorf("%d Anmeldeversuche, erwartet 1", f.Logins)
	}
}

func TestAPIKeyNeverLogsIn(t *testing.T) {
	f := fakejellyfin.New()
	defer f.Close()
	c := jellyfin.New(jellyfin.Options{BaseURL: f.URL, APIKey: "falsch", UserID: fakejellyfin.UserID})
	if _, err := c.Views(context.Background()); !errors.Is(err, jellyfin.ErrCredentials) {
		t.Fatalf("Fehler: %v", err)
	}
	if f.Logins != 0 || len(f.Log("/UserViews")) != 1 {
		t.Errorf("Anmeldungen %d, Anfragen %d", f.Logins, len(f.Log("/UserViews")))
	}
}
