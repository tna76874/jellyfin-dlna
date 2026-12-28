package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/tna76874/jellyfin-dlna/internal/config"
	"github.com/tna76874/jellyfin-dlna/internal/stream"
)

// describeBuffer erklärt die Puffergröße in Sekunden statt nur in MB.
func describeBuffer(cfg config.Config) string {
	p := stream.NewPool(int64(cfg.BufferMB)<<20, stream.MemTotal())
	if cfg.BufferMB == 0 {
		return "aus (nur minimaler Zwischenspeicher)"
	}
	mb := p.PerStream() >> 20
	s := fmt.Sprintf("%d MB, überbrückt etwa %d s bei %d kbit/s", mb, p.PerStream()*8/int64(cfg.MaxBitrateKbps)/1000, cfg.MaxBitrateKbps)
	if mb < int64(cfg.BufferMB) {
		s += fmt.Sprintf(" (eingestellt sind %d MB, begrenzt wegen des Arbeitsspeichers)", cfg.BufferMB)
	}
	return s
}

func cmdSet(ctx context.Context, args []string) error {
	fs, path := flags("set")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Aufruf:\n  jellyfin-dlna set                 alle Einstellungen anzeigen\n  jellyfin-dlna set NAME WERT       ändern, prüfen, Dienst neu starten\n  jellyfin-dlna set password        fragt nach dem Passwort")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	file := *path
	if file == "" {
		file = config.DefaultPath
	}
	cfg, err := config.ReadFile(file)
	if errors.Is(err, os.ErrPermission) {
		return errors.New("keine Leserechte, bitte mit sudo starten")
	}
	if err != nil {
		return err
	}
	name, value := fs.Arg(0), fs.Arg(1)
	switch {
	case fs.NArg() == 0:
		for _, n := range config.Names() {
			v, _ := cfg.Get(n)
			fmt.Printf("%-24s %s\n", n, v)
		}
		return nil
	case fs.NArg() == 1 && cfg.IsSecret(name):
		if value, err = readSecret(name); err != nil {
			return err
		}
	case fs.NArg() == 1:
		v, err := cfg.Get(name)
		if err == nil {
			fmt.Println(v)
		}
		return err
	case fs.NArg() > 2:
		return errors.New("zu viele Angaben. Werte mit Leerzeichen in Anführungszeichen setzen, Listen mit Komma ohne Leerzeichen")
	}
	if err := cfg.Set(name, value); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("nicht gespeichert, die Konfiguration wäre ungültig:\n%w", err)
	}
	if err := replaceConfig(file, cfg); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return errors.New("keine Schreibrechte, bitte mit sudo starten")
		}
		return err
	}
	shown, _ := cfg.Get(name)
	fmt.Printf("Gespeichert: %s = %s\n", name, shown)
	if name == "buffer_mb" || name == "max_bitrate_kbps" {
		fmt.Println("Puffer je Stream:", describeBuffer(cfg))
	}
	if systemctl(ctx, "is-active", "--quiet", unit) != nil {
		fmt.Println("Gilt ab dem nächsten Start des Dienstes.")
		return nil
	}
	if err := systemctl(ctx, "restart", unit); err != nil {
		return fmt.Errorf("gespeichert, aber der Neustart scheiterte: %w", err)
	}
	fmt.Println("Dienst neu gestartet, die Änderung ist aktiv.")
	return nil
}

// readSecret liest ohne Anzeige, damit nichts in der Shell-Historie landet.
func readSecret(name string) (string, error) {
	fmt.Fprintf(os.Stderr, "%s (unsichtbar): ", name)
	stty := func(arg string) {
		c := exec.Command("stty", arg)
		c.Stdin = os.Stdin
		_ = c.Run() // ohne Terminal (Pipe) wirkungslos
	}
	stty("-echo")
	defer func() { stty("echo"); fmt.Fprintln(os.Stderr) }()
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if line = strings.TrimRight(line, "\r\n"); line == "" {
		return "", errors.New("nichts eingegeben, nichts geändert")
	}
	return line, nil
}

// replaceConfig tauscht die Datei atomar aus und behält Besitzer und Rechte.
func replaceConfig(path string, cfg config.Config) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".config-*") // Rechte 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = writeConfig(f, cfg)
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && err == nil {
		err = f.Chown(int(sys.Uid), int(sys.Gid))
	}
	if err == nil {
		err = f.Chmod(st.Mode().Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
