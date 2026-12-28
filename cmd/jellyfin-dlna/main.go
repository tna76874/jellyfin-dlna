// jellyfin-dlna macht einen entfernten Jellyfin-Server als DLNA-MediaServer
// im LAN sichtbar.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tna76874/jellyfin-dlna/internal/config"
	"github.com/tna76874/jellyfin-dlna/internal/jellyfin"
	"github.com/tna76874/jellyfin-dlna/internal/netif"
)

// version wird beim Bauen per -ldflags "-X main.version=v1.2.3" gesetzt.
var version = "dev"

const usage = `jellyfin-dlna %s

Aufruf: jellyfin-dlna <Befehl> [Optionen]

  serve        Dienst starten (Standard)
  check        Konfiguration, Netzwerk und Jellyfin-Anmeldung prüfen
  set          Einstellung anzeigen oder ändern, z. B. set buffer_mb 64
  update       aus den GitHub-Releases aktualisieren
  init-config  Konfiguration aus Umgebungsvariablen (JFDLNA_...) schreiben
  version      Version anzeigen

Optionen je Befehl: jellyfin-dlna <Befehl> -h
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	cmd, args := "serve", os.Args[1:]
	if len(args) > 0 && (args[0] == "" || args[0][0] != '-') {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = cmdServe(ctx, args)
	case "check":
		err = cmdCheck(ctx, args)
	case "set":
		err = cmdSet(ctx, args)
	case "update":
		err = cmdUpdate(ctx, args)
	case "init-config":
		err = cmdInitConfig(args)
	case "version":
		fmt.Println("jellyfin-dlna", version)
	case "help":
		fmt.Printf(usage, version)
	default:
		fmt.Fprintf(os.Stderr, usage, version)
		os.Exit(2)
	}
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Fehler:", err)
		stop()
		os.Exit(1)
	}
}

func flags(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	return fs, fs.String("config", "", "Pfad der Konfiguration (Standard "+config.DefaultPath+")")
}

func parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unerwartetes Argument %q", fs.Arg(0))
	}
	return nil
}

func cmdCheck(ctx context.Context, args []string) error {
	fs, path := flags("check")
	if err := parse(fs, args); err != nil {
		return err
	}
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	fmt.Println("Konfiguration: in Ordnung")
	lan, lanErr := netif.Find(cfg.Interface)
	if lanErr != nil {
		fmt.Println("Netzwerk:      FEHLER:", lanErr)
	} else {
		fmt.Printf("Netzwerk:      %s, http://%s:%d/device.xml\n", lan.Interface.Name, lan.Addr(), cfg.HTTPPort)
	}
	fmt.Println("Puffer:       ", describeBuffer(cfg))
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Eigene Geräte-ID: Jellyfin beendet sonst die Sitzung des laufenden Dienstes.
	jf := newClient(cfg, "jellyfin-dlna-check")
	v, err := jf.Ping(ctx)
	if err == nil {
		_, err = jf.Views(ctx)
	}
	if err != nil {
		fmt.Println("Jellyfin:      FEHLER:", err)
	} else {
		fmt.Println("Jellyfin:      verbunden, Version", v)
	}
	if err != nil || lanErr != nil {
		return errors.New("Prüfung nicht bestanden")
	}
	return nil
}

func newClient(cfg config.Config, deviceID string) *jellyfin.Client {
	return jellyfin.New(jellyfin.Options{
		BaseURL: cfg.JellyfinURL, Username: cfg.Username, Password: string(cfg.Password),
		APIKey: string(cfg.APIKey), UserID: cfg.UserID, DeviceID: deviceID, Version: version,
	})
}

func cmdInitConfig(args []string) error {
	fs := flag.NewFlagSet("init-config", flag.ContinueOnError)
	out := fs.String("output", "", "Zieldatei (Standard: Standardausgabe, enthält das Passwort)")
	if err := parse(fs, args); err != nil {
		return err
	}
	cfg := config.Default()
	if err := config.ApplyEnv(&cfg); err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	var w io.Writer = os.Stdout
	if *out != "" {
		// Vorhandene Konfiguration nie überschreiben.
		f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	return writeConfig(w, cfg)
}

func writeConfig(w io.Writer, cfg config.Config) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(cfg)
}
