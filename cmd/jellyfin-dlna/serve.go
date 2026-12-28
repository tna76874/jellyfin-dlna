package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/tna76874/jellyfin-dlna/internal/config"
	"github.com/tna76874/jellyfin-dlna/internal/jellyfin"
	"github.com/tna76874/jellyfin-dlna/internal/netif"
	"github.com/tna76874/jellyfin-dlna/internal/sdnotify"
	"github.com/tna76874/jellyfin-dlna/internal/server"
	"github.com/tna76874/jellyfin-dlna/internal/ssdp"
)

const (
	retryDelay   = 5 * time.Second
	shutdownWait = 8 * time.Second
	baseMemory   = 64 << 20 // ohne Vorauslese-Puffer
)

func cmdServe(ctx context.Context, args []string) error {
	fs, path := flags("serve")
	if err := parse(fs, args); err != nil {
		return err
	}
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	return serve(ctx, cfg, os.Stdout)
}

// serve läuft, bis ctx endet. Fehlendes Netzwerk oder ein nicht erreichbares
// Jellyfin beenden den Dienst nicht.
func serve(ctx context.Context, cfg config.Config, out io.Writer) error {
	level, err := cfg.Level()
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: level}))
	uuid, err := server.LoadUUID(cfg.StateDir)
	if err != nil {
		log.Warn("UUID nicht speicherbar, der TV sieht nach jedem Neustart ein neues Gerät", "fehler", err)
	}
	log.Info("Start", "version", version, "modus", cfg.Mode, "max_bitrate_kbps", cfg.MaxBitrateKbps)

	jf := jellyfin.New(jellyfin.Options{
		BaseURL: cfg.JellyfinURL, Username: cfg.Username, Password: string(cfg.Password),
		APIKey: string(cfg.APIKey), UserID: cfg.UserID, DeviceID: uuid, Version: version, Log: log,
	})
	srv := server.New(cfg, uuid, version, jf, log)
	handler := srv.Handler()
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(baseMemory + srv.Streams().Pool.Budget())
	}
	log.Info("Puffer je Stream: " + describeBuffer(cfg))

	var healthURL atomic.Value
	healthURL.Store("")
	go watchdog(ctx, &healthURL, log)
	go srv.Monitor(ctx, func(s string) { sdnotify.Send("STATUS=" + s) })
	sdnotify.Send("READY=1")

	waiting := false
	for ctx.Err() == nil {
		lan, err := netif.Find(cfg.Interface)
		if err != nil {
			if !waiting {
				log.Warn("warte auf Netzwerk", "grund", err)
				waiting = true
			}
			sleep(ctx, retryDelay)
			continue
		}
		waiting = false
		if err := session(ctx, cfg, lan, uuid, srv, handler, &healthURL, log); err != nil {
			log.Error("Dienst im LAN unterbrochen, neuer Versuch folgt", "fehler", err)
			sleep(ctx, retryDelay)
		}
	}

	sdnotify.Send("STOPPING=1")
	done := make(chan struct{})
	go func() { srv.Streams().Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(shutdownWait):
	}
	log.Info("beendet")
	return nil
}

// session bedient das LAN, bis ctx endet oder sich die LAN-Adresse ändert.
func session(parent context.Context, cfg config.Config, lan netif.LAN, uuid string, srv *server.Server, handler http.Handler, healthURL *atomic.Value, log *slog.Logger) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	addr := net.JoinHostPort(lan.Addr().String(), strconv.Itoa(cfg.HTTPPort))
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	hs := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    32 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelDebug),
	}
	httpErr := make(chan error, 1)
	go func() { httpErr <- hs.Serve(ln) }()
	healthURL.Store("http://" + addr + "/healthz")
	defer healthURL.Store("")
	log.Info("bereit im LAN", "interface", lan.Interface.Name, "adresse", "http://"+addr, "name", cfg.FriendlyName)

	ssdpDone := make(chan struct{})
	go func() {
		defer close(ssdpDone)
		s := &ssdp.Server{LAN: lan, UUID: uuid, Location: "http://" + addr + "/device.xml", Banner: srv.Banner(), Log: log}
		for ctx.Err() == nil {
			if err := s.Run(ctx); err != nil {
				log.Warn("SSDP unterbrochen, neuer Versuch folgt", "fehler", err)
				sleep(ctx, retryDelay)
			}
		}
	}()

	err = watchLAN(ctx, cfg.Interface, lan, httpErr, log)
	cancel() // beendet laufende Streams und sendet byebye
	<-ssdpDone
	sctx, scancel := context.WithTimeout(context.Background(), shutdownWait)
	defer scancel()
	if hs.Shutdown(sctx) != nil {
		hs.Close()
	}
	return err
}

func watchLAN(ctx context.Context, name string, lan netif.LAN, httpErr <-chan error, log *slog.Logger) error {
	t := time.NewTicker(retryDelay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-httpErr:
			return err
		case <-t.C:
			// Ein kurzer Ausfall ändert nichts: Erst eine andere Adresse
			// erzwingt den Neuaufbau.
			if now, err := netif.Find(name); err == nil && !now.Equal(lan) {
				log.Info("LAN-Adresse hat sich geändert", "alt", lan.Addr().String(), "neu", now.Addr().String())
				return nil
			}
		}
	}
}

// watchdog meldet systemd nur dann Leben, wenn der HTTP-Server antwortet.
func watchdog(ctx context.Context, healthURL *atomic.Value, log *slog.Logger) {
	every := sdnotify.WatchdogInterval()
	if every == 0 {
		return
	}
	for ctx.Err() == nil {
		if _, err := health(ctx, healthURL.Load().(string)); err != nil {
			log.Error("Selbsttest fehlgeschlagen", "fehler", err)
		} else {
			sdnotify.Send("WATCHDOG=1")
		}
		sleep(ctx, every)
	}
}

var healthClient = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}

// health fragt /healthz ab. Ohne Adresse (kein Netzwerk) gilt der Dienst als
// gesund, denn er wartet absichtlich.
func health(ctx context.Context, url string) (server.Health, error) {
	var h server.Health
	if url == "" {
		return h, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return h, err
	}
	resp, err := healthClient.Do(req)
	if err != nil {
		return h, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return h, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return h, decodeHealth(resp.Body, &h)
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
