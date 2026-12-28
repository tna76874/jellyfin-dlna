package server

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// NewUUID erzeugt eine zufällige UUID (Version 4).
func NewUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// LoadUUID liest die Geräte-UUID oder legt sie an. Eine beschädigte Datei
// (z. B. nach Stromausfall) wird ersetzt. Kann nicht gespeichert werden,
// liefert die Funktion trotzdem eine benutzbare UUID samt Fehler.
func LoadUUID(dir string) (string, error) {
	path := filepath.Join(dir, "uuid")
	if b, err := os.ReadFile(path); err == nil {
		if u := strings.TrimSpace(string(b)); uuidRe.MatchString(u) {
			return u, nil
		}
	}
	u := NewUUID()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return u, err
	}
	return u, writeSync(dir, path, u+"\n")
}

func writeSync(dir, path, data string) error {
	f, err := os.CreateTemp(dir, ".uuid-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
