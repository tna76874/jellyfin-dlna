// Package jellyfin ist ein kleiner Client für die benötigten Endpunkte der
// Jellyfin-HTTP-API (geprüft gegen die OpenAPI-Beschreibungen 10.10.7,
// 10.11.0 und 12.4).
package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	clientName = "jellyfin-dlna"
	deviceName = "DLNA-Proxy"

	apiTimeout      = 45 * time.Second
	maxJSON         = 32 << 20
	loginPauseFirst = 5 * time.Minute
	loginPauseMax   = 6 * time.Hour
)

// ErrCredentials bedeutet: Jellyfin hat die Zugangsdaten abgelehnt.
var ErrCredentials = errors.New("Jellyfin hat die Zugangsdaten abgelehnt")

// StatusError ist eine unerwartete HTTP-Antwort von Jellyfin.
type StatusError struct {
	Op   string
	Code int
}

func (e *StatusError) Error() string { return fmt.Sprintf("Jellyfin: %s: HTTP %d", e.Op, e.Code) }

// IsNotFound meldet, ob ein Element nicht (mehr) existiert.
func IsNotFound(err error) bool {
	var s *StatusError
	return errors.As(err, &s) && s.Code == http.StatusNotFound
}

// Options konfiguriert den Client.
type Options struct {
	BaseURL  string
	Username string
	Password string
	APIKey   string
	UserID   string
	DeviceID string
	Version  string
	Log      *slog.Logger
	// HeaderTimeout begrenzt das Warten auf Antwort-Header bei Streams.
	HeaderTimeout time.Duration
}

// Client ist für parallele Nutzung geeignet.
type Client struct {
	o      Options
	api    *http.Client
	stream *http.Client
	sem    chan struct{}

	loginMu    sync.Mutex // höchstens eine Anmeldung gleichzeitig
	loginPause time.Duration
	loginNext  time.Time

	mu     sync.Mutex
	token  string
	userID string
}

// New erzeugt einen Client. Es wird noch keine Verbindung aufgebaut.
func New(o Options) *Client {
	if o.HeaderTimeout == 0 {
		o.HeaderTimeout = 60 * time.Second
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	dial := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 15 * time.Second}).DialContext
	c := &Client{
		o: o,
		api: &http.Client{Transport: &http.Transport{
			DialContext: dial, TLSHandshakeTimeout: 10 * time.Second,
			MaxIdleConnsPerHost: 4, IdleConnTimeout: 60 * time.Second,
		}},
		stream: &http.Client{Transport: &http.Transport{
			DialContext: dial, TLSHandshakeTimeout: 10 * time.Second,
			ResponseHeaderTimeout: o.HeaderTimeout, DisableCompression: true,
			MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second,
			ReadBufferSize: 32 << 10,
		}},
		sem:    make(chan struct{}, 4),
		userID: normalizeID(o.UserID),
	}
	c.token = o.APIKey
	return c
}

func normalizeID(id string) string { return strings.ToLower(strings.ReplaceAll(id, "-", "")) }

// loginHeader baut den Header für die Anmeldung. Jellyfin dekodiert die
// Werte URL-kodiert.
func (c *Client) loginHeader() string {
	return fmt.Sprintf(`MediaBrowser Client="%s", Device="%s", DeviceId="%s", Version="%s"`,
		clientName, deviceName, url.QueryEscape(c.o.DeviceID), url.QueryEscape(c.o.Version))
}

func (c *Client) credentials() (token, userID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token, c.userID
}

// ensureLogin meldet an, falls es kein Token gibt oder das aktuelle Token
// stale ist (also gerade mit 401 abgelehnt wurde).
func (c *Client) ensureLogin(ctx context.Context, stale string) (string, string, error) {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	if t, u := c.credentials(); t != "" && t != stale {
		return t, u, nil
	}
	if c.o.APIKey != "" {
		return "", "", ErrCredentials
	}
	// Jellyfin sperrt Benutzer nach wenigen Fehlversuchen. Deshalb nach
	// einer Ablehnung lange warten statt bei jeder TV-Anfrage neu anmelden.
	if time.Now().Before(c.loginNext) {
		return "", "", ErrCredentials
	}
	t, u, err := c.login(ctx)
	if errors.Is(err, ErrCredentials) {
		c.loginPause = min(max(c.loginPause*2, loginPauseFirst), loginPauseMax)
		c.loginNext = time.Now().Add(c.loginPause)
		c.o.Log.Error("Anmeldung abgelehnt, bitte Benutzername und Passwort prüfen", "nächster_versuch_in", c.loginPause.String())
	}
	if err != nil {
		return "", "", err
	}
	c.loginPause = 0
	c.mu.Lock()
	c.token, c.userID = t, u
	c.mu.Unlock()
	c.o.Log.Info("bei Jellyfin angemeldet")
	return t, u, nil
}

func (c *Client) login(ctx context.Context) (token, userID string, err error) {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	body, err := json.Marshal(map[string]string{"Username": c.o.Username, "Pw": c.o.Password})
	if err != nil {
		return "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.o.BaseURL+"/Users/AuthenticateByName", bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", c.loginHeader())
	resp, err := c.api.Do(req)
	if err != nil {
		return "", "", err
	}
	defer drain(resp.Body)
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusBadRequest:
		return "", "", ErrCredentials
	default:
		return "", "", &StatusError{"Anmeldung", resp.StatusCode}
	}
	var r struct {
		AccessToken string
		User        struct{ Id string }
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(&r); err != nil {
		return "", "", fmt.Errorf("Anmeldung: %w", err)
	}
	if r.AccessToken == "" || r.User.Id == "" {
		return "", "", errors.New("Anmeldung: unvollständige Antwort")
	}
	return r.AccessToken, normalizeID(r.User.Id), nil
}

func drain(b io.ReadCloser) {
	_, _ = io.CopyN(io.Discard, b, 4<<10)
	b.Close()
}

// do sendet eine angemeldete Anfrage und meldet bei 401 genau einmal neu an.
// build erhält die Benutzer-ID, da sie erst nach der Anmeldung bekannt ist.
func (c *Client) do(ctx context.Context, hc *http.Client, build func(userID string) (*http.Request, error)) (*http.Response, error) {
	token, user, err := c.ensureLogin(ctx, "")
	if err != nil {
		return nil, err
	}
	for try := 0; ; try++ {
		req, err := build(user)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", `MediaBrowser Token="`+token+`"`)
		resp, err := hc.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusUnauthorized {
			return resp, nil
		}
		drain(resp.Body)
		if try > 0 {
			return nil, ErrCredentials
		}
		c.o.Log.Info("Sitzung abgelaufen, melde neu an")
		if token, user, err = c.ensureLogin(ctx, token); err != nil {
			return nil, err
		}
	}
}

func (c *Client) getJSON(ctx context.Context, op, path string, q url.Values, out any) error {
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	resp, err := c.do(ctx, c.api, func(user string) (*http.Request, error) {
		if q == nil {
			q = url.Values{}
		}
		q.Set("userId", user)
		return http.NewRequestWithContext(ctx, http.MethodGet, c.o.BaseURL+path+"?"+q.Encode(), nil)
	})
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer drain(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return &StatusError{op, resp.StatusCode}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(out); err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	return nil
}

// Ping prüft Erreichbarkeit und Anmeldung und liefert die Serverversion.
func (c *Client) Ping(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.o.BaseURL+"/System/Info/Public", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.api.Do(req)
	if err != nil {
		return "", err
	}
	defer drain(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", &StatusError{"Serverinfo", resp.StatusCode}
	}
	var info struct{ Version string }
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return "", fmt.Errorf("Serverinfo: %w", err)
	}
	_, _, err = c.ensureLogin(ctx, "")
	return info.Version, err
}

// Stream öffnet die Originaldatei. rng ist ein Range-Header oder leer.
func (c *Client) Stream(ctx context.Context, method, id, sourceID, rng string) (*http.Response, error) {
	q := url.Values{"static": {"true"}}
	if sourceID != "" {
		q.Set("mediaSourceId", sourceID)
	}
	return c.do(ctx, c.stream, func(string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, method, c.o.BaseURL+"/Videos/"+url.PathEscape(id)+"/stream?"+q.Encode(), nil)
		if err == nil && rng != "" {
			req.Header.Set("Range", rng)
		}
		return req, err
	})
}

// TranscodeOptions legt das Ziel eines Transcodes fest.
type TranscodeOptions struct {
	ItemID, SourceID, PlaySessionID string
	AudioCodec                      string
	MaxBitrate                      int64 // Bit/s für Bild und Ton zusammen
	MaxHeight                       int
}

// Transcode startet einen MPEG-TS-Transcode auf dem Jellyfin-Server.
func (c *Client) Transcode(ctx context.Context, t TranscodeOptions) (*http.Response, error) {
	audio, channels := int64(192_000), 2
	if t.AudioCodec == "ac3" {
		audio, channels = 384_000, 6
	}
	audio = min(audio, t.MaxBitrate/4)
	q := url.Values{
		"static":                      {"false"},
		"deviceId":                    {c.o.DeviceID},
		"playSessionId":               {t.PlaySessionID},
		"videoCodec":                  {"h264"},
		"audioCodec":                  {t.AudioCodec},
		"videoBitRate":                {strconv.FormatInt(t.MaxBitrate-audio, 10)},
		"audioBitRate":                {strconv.FormatInt(audio, 10)},
		"maxAudioChannels":            {strconv.Itoa(channels)},
		"transcodingMaxAudioChannels": {strconv.Itoa(channels)},
		"maxHeight":                   {strconv.Itoa(t.MaxHeight)},
		"maxWidth":                    {strconv.Itoa((t.MaxHeight*16/9 + 1) &^ 1)},
		"maxVideoBitDepth":            {"8"},
		"context":                     {"Streaming"},
	}
	if t.SourceID != "" {
		q.Set("mediaSourceId", t.SourceID)
	}
	return c.do(ctx, c.stream, func(string) (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, c.o.BaseURL+"/Videos/"+url.PathEscape(t.ItemID)+"/stream.ts?"+q.Encode(), nil)
	})
}

// StopTranscode beendet einen Transcode auf dem Server.
func (c *Client) StopTranscode(ctx context.Context, playSessionID string) error {
	q := url.Values{"deviceId": {c.o.DeviceID}, "playSessionId": {playSessionID}}
	resp, err := c.do(ctx, c.api, func(string) (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodDelete, c.o.BaseURL+"/Videos/ActiveEncodings?"+q.Encode(), nil)
	})
	if err != nil {
		return err
	}
	drain(resp.Body)
	if resp.StatusCode/100 == 2 {
		return nil
	}
	if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
		return &StatusError{"Transcode beenden", resp.StatusCode}
	}
	// ActiveEncodings steht nicht mehr in der OpenAPI-Beschreibung von 12.x.
	// Sollte es entfallen, beendet auch die Stopp-Meldung den Transcode.
	// Bewusst ohne ItemId: sonst würde der Film als gesehen markiert.
	body, err := json.Marshal(map[string]string{"PlaySessionId": playSessionID})
	if err != nil {
		return err
	}
	resp, err = c.do(ctx, c.api, func(string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.o.BaseURL+"/Sessions/Playing/Stopped", bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, err
	})
	if err != nil {
		return err
	}
	drain(resp.Body)
	if resp.StatusCode/100 != 2 {
		return &StatusError{"Transcode beenden", resp.StatusCode}
	}
	return nil
}

// Image lädt ein Cover als JPEG, höchstens limit Bytes groß.
func (c *Client) Image(ctx context.Context, id, tag string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	q := url.Values{"maxWidth": {"640"}, "maxHeight": {"480"}, "quality": {"85"}, "format": {"Jpg"}, "tag": {tag}}
	resp, err := c.do(ctx, c.api, func(string) (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, c.o.BaseURL+"/Items/"+url.PathEscape(id)+"/Images/Primary?"+q.Encode(), nil)
	})
	if err != nil {
		return nil, err
	}
	defer drain(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, &StatusError{"Cover", resp.StatusCode}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("Cover zu groß")
	}
	return b, nil
}

// CloseIdleStreams verwirft ungenutzte Verbindungen für Streams.
func (c *Client) CloseIdleStreams() { c.stream.CloseIdleConnections() }
