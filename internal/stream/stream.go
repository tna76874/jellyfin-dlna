package stream

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tna76874/jellyfin-dlna/internal/jellyfin"
)

const (
	// So viel Fortschritt setzt den Zähler der Fehlversuche zurück.
	progressReset = 256 << 10
	// Ein pausierter TV darf lange blockieren, aber nicht ewig.
	clientWriteTimeout = 2 * time.Hour
)

// Streamer beantwortet Medienanfragen des TVs.
type Streamer struct {
	JF   *jellyfin.Client
	Log  *slog.Logger
	Pool *Pool

	StallTimeout   time.Duration // Stillstand der Verbindung zu Jellyfin
	TranscodeStall time.Duration // dasselbe bei Transcodes, ffmpeg braucht Anlaufzeit
	HeaderTimeout  time.Duration // Warten auf Antwort beim Fortsetzen
	StartAttempts  int           // Versuche, bevor der TV einen Fehler sieht
	MaxAttempts    int           // Versuche in Folge mitten im Stream
	Backoff        time.Duration // erste Wartezeit, verdoppelt sich bis MaxBackoff
	MaxBackoff     time.Duration

	active atomic.Int64
	stops  sync.WaitGroup
}

// New erzeugt einen Streamer mit Standardwerten.
func New(jf *jellyfin.Client, pool *Pool, log *slog.Logger) *Streamer {
	return &Streamer{
		JF: jf, Log: log, Pool: pool, StallTimeout: 10 * time.Second, TranscodeStall: time.Minute,
		HeaderTimeout: 20 * time.Second, StartAttempts: 3, MaxAttempts: 40,
		Backoff: 500 * time.Millisecond, MaxBackoff: 5 * time.Second,
	}
}

// Active liefert die Zahl laufender Streams.
func (s *Streamer) Active() int64 { return s.active.Load() }

// Wait wartet, bis beendete Transcodes bei Jellyfin abgemeldet sind.
func (s *Streamer) Wait() { s.stops.Wait() }

// setDLNA setzt Header mit exakter Schreibweise: Manche TVs vergleichen
// entgegen dem HTTP-Standard die Groß- und Kleinschreibung.
func setDLNA(w http.ResponseWriter, r Resource) {
	h := w.Header()
	h["contentFeatures.dlna.org"] = []string{r.Features()}
	h["transferMode.dlna.org"] = []string{"Streaming"}
	h.Set("Content-Type", r.Mime)
	h.Set("Cache-Control", "no-cache")
}

// retryable meldet, ob ein erneuter Versuch sinnvoll ist.
func retryable(code int) bool {
	return code >= 500 || code == http.StatusRequestTimeout || code == http.StatusTooManyRequests
}

func (s *Streamer) sleep(ctx context.Context, attempt int) error {
	d := s.MaxBackoff
	if attempt < 10 {
		d = min(s.Backoff<<attempt, s.MaxBackoff)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// upstream ist eine Verbindung zu Jellyfin mit Stillstandserkennung.
type upstream struct {
	*http.Response
	cancel context.CancelFunc
	stall  *time.Timer
	limit  time.Duration
}

func (u *upstream) Read(p []byte) (int, error) {
	// Die Uhr läuft nur beim Lesen. Pausiert der TV, ist das kein Stillstand.
	u.stall.Reset(u.limit)
	n, err := u.Body.Read(p)
	if !u.stall.Stop() && err != nil {
		err = errors.New("Stillstand der Verbindung zu Jellyfin")
	}
	return n, err
}

func (u *upstream) Close() {
	u.stall.Stop()
	u.cancel()
	u.Body.Close()
}

func (s *Streamer) open(ctx context.Context, f func(context.Context) (*http.Response, error)) (*upstream, error) {
	ctx, cancel := context.WithCancel(ctx)
	resp, err := f(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	t := time.AfterFunc(time.Hour, cancel)
	t.Stop()
	return &upstream{Response: resp, cancel: cancel, stall: t, limit: s.StallTimeout}, nil
}

// openWithin bricht ab, wenn nach limit noch keine Antwort-Header da sind.
func (s *Streamer) openWithin(ctx context.Context, limit time.Duration, f func(context.Context) (*http.Response, error)) (*upstream, error) {
	ctx, cancel := context.WithCancel(ctx)
	t := time.AfterFunc(limit, cancel)
	up, err := s.open(ctx, f)
	if !t.Stop() && err == nil {
		up.Close()
		err = context.DeadlineExceeded
	}
	if err != nil {
		cancel()
		return nil, err
	}
	inner := up.cancel
	up.cancel = func() { inner(); cancel() }
	return up, nil
}

// Direct reicht die Originaldatei durch.
func (s *Streamer) Direct(w http.ResponseWriter, r *http.Request, id string, res Resource) {
	s.active.Add(1)
	defer s.active.Add(-1)
	ctx := r.Context()
	log := s.Log.With("id", id, "tv", r.RemoteAddr)

	// Zeitbasierte Suche ist nicht angekündigt. Ab 0 ist sie harmlos.
	if t := r.Header.Get("TimeSeekRange.dlna.org"); t != "" && r.Header.Get("Range") == "" && !startsAtZero(t) {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	want := ""
	// If-Range ohne passenden Validator: ganze Datei liefern (RFC 9110).
	if br, ok := parseRange(r.Header.Get("Range")); ok && r.Header.Get("If-Range") == "" {
		want = br.header()
	}

	up, err := s.start(ctx, r.Method, id, res.SourceID, want)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("Stream nicht startbar", "fehler", err)
			w.Header().Set("Retry-After", "5")
			http.Error(w, "Quelle nicht erreichbar", http.StatusBadGateway)
		}
		return
	}
	handedOver := false
	defer func() {
		if !handedOver {
			up.Close()
		}
	}()

	h := w.Header()
	switch up.StatusCode {
	case http.StatusOK, http.StatusPartialContent:
	case http.StatusRequestedRangeNotSatisfiable:
		if cr := up.Header.Get("Content-Range"); strings.HasPrefix(cr, "bytes */") {
			h.Set("Content-Range", cr)
		}
		h.Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	case http.StatusNotFound:
		http.NotFound(w, r)
		return
	default:
		log.Warn("unerwartete Antwort von Jellyfin", "status", up.StatusCode)
		http.Error(w, "Quelle nicht verfügbar", http.StatusBadGateway)
		return
	}

	pos, end, total := int64(0), up.ContentLength-1, up.ContentLength
	if up.StatusCode == http.StatusPartialContent {
		if pos, end, total, err = parseContentRange(up.Header.Get("Content-Range")); err != nil {
			log.Warn("Antwort von Jellyfin unbrauchbar", "fehler", err)
			http.Error(w, "Quelle nicht verfügbar", http.StatusBadGateway)
			return
		}
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", pos, end, total))
	}
	setDLNA(w, res)
	if total >= 0 {
		h.Set("Content-Length", strconv.FormatInt(end-pos+1, 10))
		h.Set("Accept-Ranges", "bytes")
	}
	if lm := up.Header.Get("Last-Modified"); lm != "" {
		h.Set("Last-Modified", lm)
	}
	w.WriteHeader(up.StatusCode)
	if r.Method == http.MethodHead {
		return
	}

	log.Info("Direktstream", "ab", pos, "bis", end, "größe", total)
	handedOver = true
	n, readErr, writeErr := s.pump(w, ctx, func(ctx context.Context, b *buffer) error {
		if total < 0 {
			// Ohne bekannte Größe ist keine Wiederaufnahme möglich.
			defer up.Close()
			_, err := fill(ctx, b, up, -1)
			return err
		}
		return s.fetch(ctx, b, up, id, res.SourceID, pos, end, total, log)
	})
	s.finish(log, "Direktstream", n, readErr, writeErr)
}

// finish protokolliert das Ende eines Streams. Bei Fehlern der Quelle bricht
// es die Verbindung hart ab: Der TV darf das nicht für das Dateiende halten.
func (s *Streamer) finish(log *slog.Logger, kind string, n int64, readErr, writeErr error) {
	switch {
	case writeErr != nil:
		log.Info("TV hat die Verbindung beendet", "art", kind, "gesendet", n)
	case readErr != nil:
		log.Error("Stream abgebrochen", "art", kind, "gesendet", n, "fehler", readErr)
		panic(http.ErrAbortHandler)
	default:
		log.Info("vollständig gesendet", "art", kind, "gesendet", n)
	}
}

// fetch füllt den Puffer mit den Bytes pos bis end und setzt nach Störungen
// fort, während der TV aus dem Puffer weiterspielt.
func (s *Streamer) fetch(ctx context.Context, b *buffer, up *upstream, id, source string, pos, end, total int64, log *slog.Logger) error {
	first := up.Header
	attempts, sinceReset := 0, int64(0)
	for {
		n, err := fill(ctx, b, up, end-pos+1)
		up.Close()
		pos += n
		if pos > end {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if sinceReset += n; sinceReset >= progressReset {
			attempts, sinceReset = 0, 0
		}
		log.Warn("Verbindung zu Jellyfin unterbrochen, setze fort", "bei", pos, "im_puffer_kb", b.buffered()>>10, "fehler", err)
		if up, err = s.resume(ctx, id, source, pos, end, total, first, &attempts); err != nil {
			return fmt.Errorf("Wiederaufnahme bei %d: %w", pos, err)
		}
		log.Info("Stream fortgesetzt", "bei", pos, "im_puffer_kb", b.buffered()>>10)
	}
}

func startsAtZero(npt string) bool {
	v, _, _ := strings.Cut(strings.TrimPrefix(strings.ReplaceAll(npt, " ", ""), "npt="), "-")
	return v != "" && strings.Trim(v, "0:.") == ""
}

// start öffnet den Stream und überbrückt kurze Störungen.
func (s *Streamer) start(ctx context.Context, method, id, source, rng string) (*upstream, error) {
	for attempt := 0; ; attempt++ {
		up, err := s.open(ctx, func(ctx context.Context) (*http.Response, error) {
			return s.JF.Stream(ctx, method, id, source, rng)
		})
		if err == nil && !retryable(up.StatusCode) {
			return up, nil
		}
		if err == nil {
			up.Close()
			err = fmt.Errorf("Jellyfin antwortet mit HTTP %d", up.StatusCode)
		}
		if errors.Is(err, jellyfin.ErrCredentials) || attempt+1 >= s.StartAttempts {
			return nil, err
		}
		if err := s.sleep(ctx, attempt); err != nil {
			return nil, err
		}
	}
}

// resume öffnet den Stream ab pos neu und prüft, dass es dieselbe Datei ist.
func (s *Streamer) resume(ctx context.Context, id, source string, pos, end, total int64, first http.Header, attempts *int) (*upstream, error) {
	var last error
	for *attempts < s.MaxAttempts {
		if err := s.sleep(ctx, *attempts); err != nil {
			return nil, err
		}
		*attempts++
		// Andere offene Verbindungen sind nach einer Störung meist auch tot.
		s.JF.CloseIdleStreams()
		up, err := s.openWithin(ctx, s.HeaderTimeout, func(ctx context.Context) (*http.Response, error) {
			return s.JF.Stream(ctx, http.MethodGet, id, source, byteRange{pos, end}.header())
		})
		if err != nil {
			if errors.Is(err, jellyfin.ErrCredentials) {
				return nil, err
			}
			last = err
			continue
		}
		if retryable(up.StatusCode) {
			up.Close()
			last = fmt.Errorf("Jellyfin antwortet mit HTTP %d", up.StatusCode)
			continue
		}
		if err := sameFile(up.Response, pos, end, total, first); err != nil {
			up.Close()
			return nil, err
		}
		return up, nil
	}
	return nil, fmt.Errorf("nach %d Versuchen aufgegeben: %w", s.MaxAttempts, last)
}

func sameFile(resp *http.Response, pos, end, total int64, first http.Header) error {
	if resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("Jellyfin antwortet auf Range mit HTTP %d", resp.StatusCode)
	}
	a, b, t, err := parseContentRange(resp.Header.Get("Content-Range"))
	if err != nil {
		return err
	}
	if a != pos || b != end || t != total {
		return errors.New("Dateigröße oder Bereich hat sich geändert")
	}
	for _, k := range []string{"ETag", "Last-Modified"} {
		if o, n := first.Get(k), resp.Header.Get(k); o != "" && n != "" && o != n {
			return fmt.Errorf("%s hat sich geändert", k)
		}
	}
	return nil
}

// fill liest höchstens limit Bytes (-1 = bis zum Ende) in den Puffer. Endet die
// Quelle vor limit, ist auch ein sauberes EOF ein Fehler.
func fill(ctx context.Context, b *buffer, src io.Reader, limit int64) (n int64, err error) {
	for limit < 0 || n < limit {
		p, err := b.reserve(ctx)
		if err != nil {
			return n, err
		}
		if limit >= 0 && limit-n < int64(len(p)) {
			p = p[:limit-n]
		}
		m, err := src.Read(p)
		b.commit(m)
		n += int64(m)
		if err == io.EOF && limit < 0 {
			return n, nil
		}
		if err != nil && n != limit {
			return n, err
		}
	}
	return n, nil
}

// pump lässt source den Puffer füllen und sendet ihn gleichzeitig an den TV.
// readErr ist der Fehler der Quelle, writeErr der des TVs.
func (s *Streamer) pump(w http.ResponseWriter, tv context.Context, source func(context.Context, *buffer) error) (n int64, readErr, writeErr error) {
	ctx, cancel := context.WithCancel(tv)
	b := newBuffer(s.Pool)
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.close(source(ctx, b))
	}()
	defer func() {
		cancel() // beendet die Anfrage an Jellyfin sofort
		<-done
		b.release()
	}()

	rc := http.NewResponseController(w)
	var deadline time.Time
	for {
		p, err := b.next(tv)
		if tv.Err() != nil {
			return n, nil, tv.Err()
		}
		if len(p) == 0 {
			return n, err, rc.Flush()
		}
		if now := time.Now(); deadline.Sub(now) < clientWriteTimeout-time.Minute {
			deadline = now.Add(clientWriteTimeout)
			_ = rc.SetWriteDeadline(deadline)
		}
		m, err := w.Write(p)
		n += int64(m)
		if err != nil {
			return n, nil, err
		}
		b.consume(m)
		// Vor einer möglichen Pause nichts im HTTP-Puffer liegen lassen.
		if b.buffered() == 0 {
			if err := rc.Flush(); err != nil {
				return n, nil, err
			}
		}
	}
}

// Transcode liefert einen MPEG-TS-Strom unbekannter Länge.
func (s *Streamer) Transcode(w http.ResponseWriter, r *http.Request, id string, res Resource, p Profile) {
	h := w.Header()
	setDLNA(w, res)
	h.Set("Accept-Ranges", "none")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK) // startet bewusst keinen Transcode
		return
	}
	s.active.Add(1)
	defer s.active.Add(-1)
	ctx := r.Context()
	log := s.Log.With("id", id, "tv", r.RemoteAddr)

	// Eigene Sitzung je Anfrage, damit ein Stopp nie einen anderen Stream trifft.
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	session := hex.EncodeToString(raw)
	s.stops.Add(1)
	defer func() {
		go func() {
			defer s.stops.Done()
			s.stopTranscode(session, log)
		}()
	}()

	up, err := s.open(ctx, func(ctx context.Context) (*http.Response, error) {
		return s.JF.Transcode(ctx, jellyfin.TranscodeOptions{
			ItemID: id, SourceID: res.SourceID, PlaySessionID: session,
			AudioCodec: p.TranscodeAudio, MaxBitrate: p.MaxBitrate, MaxHeight: p.MaxHeight,
		})
	})
	if err == nil && up.StatusCode != http.StatusOK {
		up.Close()
		err = fmt.Errorf("Jellyfin antwortet mit HTTP %d", up.StatusCode)
	}
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("Transcode nicht startbar", "fehler", err)
			http.Error(w, "Transcoding nicht verfügbar", http.StatusBadGateway)
		}
		return
	}
	up.limit = s.TranscodeStall

	log.Info("Transcode gestartet")
	w.WriteHeader(http.StatusOK)
	n, readErr, writeErr := s.pump(w, ctx, func(ctx context.Context, b *buffer) error {
		defer up.Close()
		_, err := fill(ctx, b, up, -1)
		return err
	})
	s.finish(log, "Transcode", n, readErr, writeErr)
}

func (s *Streamer) stopTranscode(session string, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for attempt := 0; ; attempt++ {
		err := s.JF.StopTranscode(ctx, session)
		if err == nil {
			return
		}
		if attempt >= 3 || s.sleep(ctx, attempt) != nil {
			log.Warn("Transcode konnte bei Jellyfin nicht beendet werden", "fehler", err)
			return
		}
	}
}
