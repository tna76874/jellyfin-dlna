package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/tna76874/jellyfin-dlna/internal/config"
	"github.com/tna76874/jellyfin-dlna/internal/netif"
	"github.com/tna76874/jellyfin-dlna/internal/server"
	"github.com/tna76874/jellyfin-dlna/internal/update"
)

const (
	unit       = "jellyfin-dlna.service"
	probation  = 20 * time.Second
	systemctlT = 2 * time.Minute
)

func decodeHealth(r io.Reader, h *server.Health) error {
	return json.NewDecoder(io.LimitReader(r, 64<<10)).Decode(h)
}

func cmdUpdate(ctx context.Context, args []string) error {
	fs, path := flags("update")
	check := fs.Bool("check", false, "nur prüfen, ob es eine neue Version gibt")
	auto := fs.Bool("auto", false, "für den Timer: laufende Streams und gesperrte Versionen beachten")
	force := fs.Bool("force", false, "auch gleiche oder ältere Version installieren")
	tag := fs.String("version", "", "bestimmte Version installieren, z. B. v1.2.3")
	noRestart := fs.Bool("no-restart", false, "Dienst danach nicht neu starten")
	if err := parse(fs, args); err != nil {
		return err
	}
	u, err := update.New(version)
	if err != nil {
		return err
	}
	rel, err := u.Find(ctx, *tag)
	if err != nil {
		return err
	}
	newer := u.Newer(rel.Tag)
	fmt.Printf("Installiert: %s, verfügbar: %s\n", version, rel.Tag)
	if *check {
		if newer {
			fmt.Println("Update verfügbar: sudo jellyfin-dlna update")
		}
		return nil
	}
	if !newer && !*force && (*tag == "" || rel.Tag == version) {
		if version == "dev" {
			fmt.Println("Entwicklungsversion, Update nur mit -force.")
		} else {
			fmt.Println("Bereits aktuell.")
		}
		return nil
	}
	if *auto {
		if u.Skipped(rel.Tag) {
			fmt.Println("Diese Version ist hier schon einmal gescheitert und wird übersprungen.")
			return nil
		}
		if h, err := health(ctx, serviceURL(*path)); err == nil && h.ActiveStreams > 0 {
			fmt.Println("Es läuft gerade ein Stream, Update wird verschoben.")
			return nil
		}
	}
	running := !*noRestart && systemctl(ctx, "is-active", "--quiet", unit) == nil
	if err := u.Apply(ctx, rel); err != nil {
		return err
	}
	fmt.Println("Installiert:", rel.Tag)
	if !running {
		fmt.Println("Der Dienst wurde nicht neu gestartet.")
		return nil
	}
	if err := restartAndWatch(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "Neue Version läuft nicht:", err)
		if rerr := u.Rollback(rel.Tag); rerr != nil {
			return fmt.Errorf("Rücknahme gescheitert: %w", rerr)
		}
		// Eigener Kontext: Die Rücknahme muss auch nach Strg+C fertig werden.
		if rerr := systemctl(context.WithoutCancel(ctx), "restart", unit); rerr != nil {
			return fmt.Errorf("vorige Version wiederhergestellt, Neustart gescheitert: %w", rerr)
		}
		return errors.New("Update zurückgenommen, vorige Version läuft wieder")
	}
	fmt.Println("Dienst läuft mit der neuen Version.")
	return nil
}

func systemctl(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, systemctlT)
	defer cancel()
	return exec.CommandContext(ctx, "systemctl", args...).Run()
}

func mainPID(ctx context.Context) string {
	out, _ := exec.CommandContext(ctx, "systemctl", "show", "--property=MainPID", "--value", unit).Output()
	return strings.TrimSpace(string(out))
}

// restartAndWatch startet den Dienst neu. Er muss danach eine Weile ohne
// Absturz (gleiche Prozess-ID) laufen.
func restartAndWatch(ctx context.Context) error {
	if err := systemctl(ctx, "restart", unit); err != nil {
		return fmt.Errorf("Neustart: %w", err)
	}
	pid := mainPID(ctx)
	sleep(ctx, probation)
	if err := systemctl(ctx, "is-active", "--quiet", unit); err != nil {
		return errors.New("Dienst ist nicht aktiv")
	}
	if now := mainPID(ctx); now != pid || pid == "" || pid == "0" {
		return errors.New("Dienst ist abgestürzt")
	}
	return nil
}

// serviceURL ermittelt /healthz des laufenden Dienstes, soweit möglich.
func serviceURL(path string) string {
	cfg, err := config.Read(path)
	if err != nil {
		return ""
	}
	lan, err := netif.Find(cfg.Interface)
	if err != nil {
		return ""
	}
	return "http://" + net.JoinHostPort(lan.Addr().String(), strconv.Itoa(cfg.HTTPPort)) + "/healthz"
}
