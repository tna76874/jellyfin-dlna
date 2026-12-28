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
	bufferSize = 64 << 10
	// So viel Fortschritt setzt den Zähler der Fehlversuche zurück.
	progressReset = 256 << 10
	// Ein pausierter TV darf lange blockieren, aber nicht ewig.
	clientWriteTimeout = 2 * time.Hour
)

// Streamer beantwortet Medienanfragen des TVs.
type Streamer struct {
	JF  *jellyfin.Client
	Log *slog.Logger

	StallTimeout  time.Duration // Stillstand der Verbindung zu Jellyfin
	StartAttempts int           // Versuche, bevor der TV einen Fehler sieht
	MaxAttempts   int           // Versuche in Folge mitten im Stream
	Backoff       time.Duration // erste Wartezeit, verdoppelt sich bis MaxBackoff
	MaxBackoff    time.Duration

	active atomic.Int64
	stops  sync.WaitGroup
}

// New erzeugt einen Streamer mit Standardwerten.
func New(jf *jellyfin.Client, log *slog.Logger) *Streamer {
	return &Streamer{
		JF: jf, Log: log, StallTimeout: 30 * time.Second, StartAttempts: 3, MaxAttempts: 10,
		Backoff: 500 * time.Millisecond, MaxBackoff: 15 * time.Second,
	}
}

// Active liefert die Zahl laufender Streams.
func (s *Streamer) Active() int64 { return s.active.Load() }

// Wait wartet, bis beendete Transcodes bei Jellyfin abgemeldet sind.
func (s *Streamer) Wait() { s.stops.Wait() }

var buffers = sync.Pool{New: func() any { b := make([]byte, bufferSize); return &b }}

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
	defer func() { up.Close() }()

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
	if total < 0 {
		// Ohne bekannte Größe ist keine Wiederaufnahme möglich.
		if _, readErr, writeErr := copyStream(w, up, -1); writeErr == nil && readErr != io.EOF {
			panic(http.ErrAbortHandler)
		}
		return
	}

	log.Info("Direktstream", "ab", pos, "bis", end, "größe", total)
	first := up.Header
	attempts, sinceReset := 0, int64(0)
	for {
		n, readErr, writeErr := copyStream(w, up, end-pos+1)
		pos += n
		if pos > end {
			return
		}
		if writeErr != nil || ctx.Err() != nil {
			log.Info("TV hat die Verbindung beendet", "bei", pos)
			return
		}
		if sinceReset += n; sinceReset >= progressReset {
			attempts, sinceReset = 0, 0
		}
		up.Close()
		log.Warn("Verbindung zu Jellyfin unterbrochen, setze fort", "bei", pos, "fehler", readErr)

		next, err := s.resume(ctx, id, res.SourceID, pos, end, total, first, &attempts)
		if err != nil {
			if ctx.Err() == nil {
				log.Error("Wiederaufnahme gescheitert", "bei", pos, "fehler", err)
				// Harter Abbruch: Der TV darf das nicht für das Dateiende halten.
				panic(http.ErrAbortHandler)
			}
			return
		}
		up = next
		log.Info("Stream fortgesetzt", "bei", pos)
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
		up, err := s.open(ctx, func(ctx context.Context) (*http.Response, error) {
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

// copyStream kopiert höchstens limit Bytes (-1 = alles) und trennt Lese- von
// Schreibfehlern. Alles vor limit gilt als Lesefehler, auch ein sauberes EOF.
func copyStream(w http.ResponseWriter, src io.Reader, limit int64) (n int64, readErr, writeErr error) {
	bp := buffers.Get().(*[]byte)
	defer buffers.Put(bp)
	rc := http.NewResponseController(w)
	var deadline time.Time
	for limit < 0 || n < limit {
		buf := *bp
		if limit >= 0 && limit-n < int64(len(buf)) {
			buf = buf[:limit-n]
		}
		m, err := src.Read(buf)
		if m > 0 {
			if now := time.Now(); deadline.Sub(now) < clientWriteTimeout-time.Minute {
				deadline = now.Add(clientWriteTimeout)
				_ = rc.SetWriteDeadline(deadline)
			}
			k, werr := w.Write(buf[:m])
			n += int64(k)
			if werr != nil {
				return n, nil, werr
			}
		}
		if err != nil {
			// Vor der Pause alles ausliefern, was schon da ist.
			return n, err, rc.Flush()
		}
	}
	return n, nil, nil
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
	defer up.Close()
	up.limit = max(up.limit, 2*s.StallTimeout) // ffmpeg braucht Anlaufzeit

	log.Info("Transcode gestartet")
	w.WriteHeader(http.StatusOK)
	n, readErr, writeErr := copyStream(w, up, -1)
	switch {
	case writeErr != nil || ctx.Err() != nil:
		log.Info("TV hat die Verbindung beendet", "gesendet", n)
	case readErr == io.EOF:
		log.Info("Transcode vollständig gesendet", "gesendet", n)
	default:
		log.Error("Transcode abgebrochen, Wiederaufnahme ist hier nicht möglich", "gesendet", n, "fehler", readErr)
		panic(http.ErrAbortHandler)
	}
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
