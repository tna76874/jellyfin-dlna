// Package server verbindet UPnP, Bibliothek und Streaming zu einem
// HTTP-Server für das LAN.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/tna76874/jellyfin-dlna/internal/config"
	"github.com/tna76874/jellyfin-dlna/internal/jellyfin"
	"github.com/tna76874/jellyfin-dlna/internal/library"
	"github.com/tna76874/jellyfin-dlna/internal/stream"
	"github.com/tna76874/jellyfin-dlna/internal/upnp"
)

const (
	browseTimeout = 60 * time.Second
	maxCover      = 1 << 20
	coverCache    = 8 << 20
)

// Server beantwortet alle Anfragen des TVs.
type Server struct {
	cfg      config.Config
	uuid     string
	version  string
	log      *slog.Logger
	jf       *jellyfin.Client
	lib      *library.Library
	covers   *library.Cache
	streams  *stream.Streamer
	profile  stream.Profile
	updateID string
	started  time.Time
	state    atomic.Value // string: Zustand der Jellyfin-Verbindung
}

// New verdrahtet die Bestandteile.
func New(cfg config.Config, uuid, version string, jf *jellyfin.Client, log *slog.Logger) *Server {
	s := &Server{
		cfg: cfg, uuid: uuid, version: version, log: log, jf: jf,
		lib:     library.New(jf, cfg.FriendlyName, time.Duration(cfg.CacheTTL), cfg.CacheMaxItems),
		covers:  library.NewCache(24*time.Hour, coverCache),
		streams: stream.New(jf, stream.NewPool(int64(cfg.BufferMB)<<20, stream.MemTotal()), log),
		profile: stream.ProfileFrom(cfg),
		started: time.Now(),
	}
	s.covers.Final = jellyfin.IsNotFound
	// Nach einem Neustart ein neuer Wert, damit TVs ihren Cache verwerfen.
	s.updateID = strconv.FormatInt(s.started.Unix()%math.MaxInt32, 10)
	s.state.Store("connecting")
	return s
}

// Banner ist der SERVER-Header.
func (s *Server) Banner() string { return "Linux/1.0 UPnP/1.0 DLNADOC/1.50 jellyfin-dlna/" + s.version }

// Streams gibt Zugriff auf laufende Streams.
func (s *Server) Streams() *stream.Streamer { return s.streams }

// Handler liefert den fertigen HTTP-Handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { writeXML(w, http.StatusOK, body) }
	}
	mux.HandleFunc("GET /device.xml", static(upnp.DeviceXML(s.cfg.FriendlyName, s.uuid, s.version)))
	mux.HandleFunc("GET /cds.xml", static(upnp.ContentDirectoryXML))
	mux.HandleFunc("GET /cms.xml", static(upnp.ConnectionManagerXML))
	mux.HandleFunc("POST /control/cds", s.control(upnp.ServiceCDS, s.contentDirectory))
	mux.HandleFunc("POST /control/cms", s.control(upnp.ServiceCMS, s.connectionManager))
	mux.HandleFunc("SUBSCRIBE /event/{service}", s.subscribe)
	mux.HandleFunc("UNSUBSCRIBE /event/{service}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /media/{id}/{file}", s.media)
	mux.HandleFunc("GET /art/{id}/{file}", s.art)
	mux.HandleFunc("GET /healthz", s.healthz)
	return s.guard(mux)
}

// guard lässt nur private Adressen zu und protokolliert im Debug-Modus.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ap, err := netip.ParseAddrPort(r.RemoteAddr)
		ip := ap.Addr().Unmap()
		if err != nil || !(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
			s.log.Warn("Anfrage von fremder Adresse abgelehnt", "von", r.RemoteAddr)
			http.Error(w, "verboten", http.StatusForbidden)
			return
		}
		w.Header().Set("Server", s.Banner())
		if s.log.Enabled(r.Context(), slog.LevelDebug) && r.URL.Path != "/healthz" {
			s.log.Debug("Anfrage", "methode", r.Method, "pfad", r.URL.Path, "von", r.RemoteAddr,
				"user_agent", r.UserAgent(), "header", r.Header)
		}
		next.ServeHTTP(w, r)
	})
}

func writeXML(w http.ResponseWriter, code int, body string) {
	h := w.Header()
	h.Set("Content-Type", `text/xml; charset="utf-8"`)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h["EXT"] = []string{""}
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body))
}

type fault int

func (f fault) Error() string { return "UPnP-Fehler " + strconv.Itoa(int(f)) }

type actionFunc func(context.Context, *http.Request, upnp.Action) ([]upnp.Arg, error)

func (s *Server) control(service string, f actionFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(15 * time.Second))
		a, err := upnp.ParseAction(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			s.log.Debug("ungültiger SOAP-Aufruf", "fehler", err)
			writeXML(w, http.StatusInternalServerError, upnp.Fault(upnp.ErrInvalidArgs))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), browseTimeout)
		defer cancel()
		s.log.Debug("SOAP-Aufruf", "aktion", a.Name, "argumente", a.Args)
		out, err := f(ctx, r, a)
		if err != nil {
			code := upnp.ErrActionFailed
			var ft fault
			switch {
			case errors.As(err, &ft):
				code = int(ft)
			case errors.Is(err, library.ErrNoObject):
				code = upnp.ErrNoSuchObject
			case r.Context().Err() == nil:
				s.log.Warn("Aufruf fehlgeschlagen", "aktion", a.Name, "fehler", err)
			}
			writeXML(w, http.StatusInternalServerError, upnp.Fault(code))
			return
		}
		writeXML(w, http.StatusOK, upnp.Response(service, a.Name, out))
	}
}

func (s *Server) contentDirectory(ctx context.Context, r *http.Request, a upnp.Action) ([]upnp.Arg, error) {
	switch a.Name {
	case "GetSystemUpdateID":
		return []upnp.Arg{{Name: "Id", Value: s.updateID}}, nil
	case "GetSearchCapabilities":
		return []upnp.Arg{{Name: "SearchCaps"}}, nil
	case "GetSortCapabilities":
		return []upnp.Arg{{Name: "SortCaps"}}, nil
	case "Browse":
	default:
		return nil, fault(upnp.ErrInvalidAction)
	}

	id := a.Args["ObjectID"]
	if id == "" {
		id = a.Args["ContainerID"] // ältere Geräte
	}
	var nodes []library.Node
	total := 1
	switch a.Args["BrowseFlag"] {
	case "BrowseMetadata":
		n, err := s.lib.Metadata(ctx, id)
		if err != nil {
			return nil, err
		}
		nodes = []library.Node{n}
	case "BrowseDirectChildren":
		start, err1 := parseUI4(a.Args["StartingIndex"])
		count, err2 := parseUI4(a.Args["RequestedCount"])
		if err1 != nil || err2 != nil {
			return nil, fault(upnp.ErrInvalidArgs)
		}
		var err error
		if nodes, total, err = s.lib.Children(ctx, id, start, count); err != nil {
			return nil, err
		}
	default:
		return nil, fault(upnp.ErrInvalidArgs)
	}
	return []upnp.Arg{
		{Name: "Result", Value: upnp.DIDL(nodes, s.base(r), s.profile)},
		{Name: "NumberReturned", Value: strconv.Itoa(len(nodes))},
		{Name: "TotalMatches", Value: strconv.Itoa(total)},
		{Name: "UpdateID", Value: s.updateID},
	}, nil
}

// base ist die Adresse, auf der die Anfrage ankam: immer die LAN-IP, da der
// Server nur dort lauscht. Der Host-Header wird bewusst nicht benutzt.
func (s *Server) base(r *http.Request) string {
	return "http://" + r.Context().Value(http.LocalAddrContextKey).(net.Addr).String()
}

// parseUI4 liest eine UPnP-Zahl. Werte über int32 kappen, sonst laufen sie
// auf 32-Bit-Systemen über.
func parseUI4(v string) (int, error) {
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(v, 10, 32)
	return int(min(n, math.MaxInt32/2)), err
}

func (s *Server) connectionManager(_ context.Context, _ *http.Request, a upnp.Action) ([]upnp.Arg, error) {
	switch a.Name {
	case "GetProtocolInfo":
		return []upnp.Arg{{Name: "Source", Value: upnp.SourceProtocolInfo}, {Name: "Sink"}}, nil
	case "GetCurrentConnectionIDs":
		return []upnp.Arg{{Name: "ConnectionIDs", Value: "0"}}, nil
	case "GetCurrentConnectionInfo":
		if a.Args["ConnectionID"] != "0" {
			return nil, fault(upnp.ErrNoConnection)
		}
		return []upnp.Arg{
			{Name: "RcsID", Value: "-1"}, {Name: "AVTransportID", Value: "-1"}, {Name: "ProtocolInfo"},
			{Name: "PeerConnectionManager"}, {Name: "PeerConnectionID", Value: "-1"},
			{Name: "Direction", Value: "Output"}, {Name: "Status", Value: "OK"},
		}, nil
	}
	return nil, fault(upnp.ErrInvalidAction)
}

// subscribe bestätigt Abos, ohne Ereignisse zu senden. Das genügt TVs.
func (s *Server) subscribe(w http.ResponseWriter, r *http.Request) {
	sid := r.Header.Get("Sid")
	if sid == "" {
		if r.Header.Get("Callback") == "" || r.Header.Get("Nt") != "upnp:event" {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		sid = "uuid:" + NewUUID()
	} else if !sidRe.MatchString(sid) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	h := w.Header()
	h["SID"] = []string{sid}
	h["TIMEOUT"] = []string{"Second-1800"}
	h.Set("Content-Length", "0")
	w.WriteHeader(http.StatusOK)
}

var (
	idRe  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	artRe = regexp.MustCompile(`^([0-9a-zA-Z]{1,64})\.jpg$`)
	sidRe = regexp.MustCompile(`^uuid:[0-9a-f-]{36}$`)
)

func (s *Server) media(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), browseTimeout)
	it, err := s.lib.Item(ctx, id)
	cancel()
	if errors.Is(err, library.ErrNoObject) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		if r.Context().Err() == nil {
			s.log.Warn("Metadaten nicht verfügbar", "id", id, "fehler", err)
			http.Error(w, "Quelle nicht erreichbar", http.StatusBadGateway)
		}
		return
	}
	// Nur die Variante ausliefern, die auch im Verzeichnis steht.
	res := s.profile.Resource(it)
	if r.PathValue("file") != res.File {
		http.NotFound(w, r)
		return
	}
	if res.Transcode {
		s.streams.Transcode(w, r, id, res, s.profile)
	} else {
		s.streams.Direct(w, r, id, res)
	}
}

func (s *Server) art(w http.ResponseWriter, r *http.Request) {
	id, m := r.PathValue("id"), artRe.FindStringSubmatch(r.PathValue("file"))
	if !idRe.MatchString(id) || m == nil {
		http.NotFound(w, r)
		return
	}
	v, err := s.covers.Get(r.Context(), id+m[1], func(ctx context.Context) (any, int, error) {
		b, err := s.jf.Image(ctx, id, m[1], maxCover)
		return b, len(b), err
	})
	if err != nil {
		s.log.Debug("Cover nicht verfügbar", "id", id, "fehler", err)
		http.NotFound(w, r)
		return
	}
	b := v.([]byte)
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("Content-Length", strconv.Itoa(len(b)))
	h.Set("Cache-Control", "max-age=86400")
	h["contentFeatures.dlna.org"] = []string{"DLNA.ORG_PN=JPEG_SM;DLNA.ORG_OP=00;DLNA.ORG_CI=1;DLNA.ORG_FLAGS=00F00000000000000000000000000000"}
	h["transferMode.dlna.org"] = []string{"Interactive"}
	_, _ = w.Write(b)
}

// Health ist die Antwort von /healthz.
type Health struct {
	Status        string `json:"status"`
	Version       string `json:"version"`
	Jellyfin      string `json:"jellyfin"`
	ActiveStreams int64  `json:"active_streams"`
	UptimeSeconds int64  `json:"uptime_seconds"`
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(Health{
		Status: "ok", Version: s.version, Jellyfin: s.state.Load().(string),
		ActiveStreams: s.streams.Active(), UptimeSeconds: int64(time.Since(s.started).Seconds()),
	})
}

// Monitor prüft regelmäßig die Verbindung zu Jellyfin und meldet Wechsel.
func (s *Server) Monitor(ctx context.Context, report func(string)) {
	wait := 2 * time.Second
	for {
		version, err := s.jf.Ping(ctx)
		if ctx.Err() != nil {
			return
		}
		state := "ok"
		switch {
		case errors.Is(err, jellyfin.ErrCredentials):
			state = "login_failed"
		case err != nil:
			state = "unreachable"
		}
		if prev := s.state.Swap(state); prev != state {
			if err != nil {
				s.log.Warn("Jellyfin nicht nutzbar, versuche es weiter", "zustand", state, "fehler", err)
			} else {
				s.log.Info("Jellyfin verbunden", "version", version)
			}
			report(fmt.Sprintf("Jellyfin: %s", state))
		}
		if err == nil {
			wait = time.Minute
		} else if wait = wait * 2; wait > time.Minute {
			wait = 30 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
