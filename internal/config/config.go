// Package config lädt die JSON-Konfiguration und überschreibt sie mit
// Umgebungsvariablen (JFDLNA_<FELDNAME>).
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultPath wird verwendet, wenn kein -config angegeben ist.
	DefaultPath = "/etc/jellyfin-dlna/config.json"
	// EnvPrefix steht vor jedem großgeschriebenen JSON-Feldnamen.
	EnvPrefix = "JFDLNA_"

	ModeDirect    = "direct"
	ModeTranscode = "transcode"
	ModeAuto      = "auto"
)

// Secret verhindert, dass Zugangsdaten versehentlich formatiert oder geloggt
// werden.
type Secret string

func (s Secret) String() string {
	if s == "" {
		return ""
	}
	return "***"
}

func (s Secret) GoString() string     { return s.String() }
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }

// Duration liest und schreibt Werte wie "5m".
type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New(`Dauer muss ein Text wie "5m" sein`)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("ungültige Dauer %q", s)
	}
	*d = Duration(v)
	return nil
}

// Config enthält alle Einstellungen.
type Config struct {
	JellyfinURL string `json:"jellyfin_url"`
	Username    string `json:"username"`
	Password    Secret `json:"password"`
	APIKey      Secret `json:"api_key"`
	UserID      string `json:"user_id"`

	Interface    string `json:"interface"`
	HTTPPort     int    `json:"http_port"`
	FriendlyName string `json:"friendly_name"`
	StateDir     string `json:"state_dir"`

	Mode                string   `json:"mode"`
	MaxBitrateKbps      int      `json:"max_bitrate_kbps"`
	BufferMB            int      `json:"buffer_mb"`
	MaxHeight           int      `json:"max_height"`
	TranscodeAudioCodec string   `json:"transcode_audio_codec"`
	AllowedContainers   []string `json:"allowed_containers"`
	AllowedVideoCodecs  []string `json:"allowed_video_codecs"`
	AllowedAudioCodecs  []string `json:"allowed_audio_codecs"`

	CacheTTL      Duration `json:"cache_ttl"`
	CacheMaxItems int      `json:"cache_max_items"`
	LogLevel      string   `json:"log_level"`
}

// Default liefert die Standardwerte.
func Default() Config {
	return Config{
		JellyfinURL:         "http://127.0.0.1:8096",
		HTTPPort:            8097,
		FriendlyName:        "Jellyfin",
		StateDir:            "/var/lib/jellyfin-dlna",
		Mode:                ModeAuto,
		MaxBitrateKbps:      10000,
		BufferMB:            32,
		MaxHeight:           1080,
		TranscodeAudioCodec: "aac",
		AllowedContainers:   []string{"mkv", "mp4", "ts"},
		AllowedVideoCodecs:  []string{"h264", "hevc"},
		AllowedAudioCodecs:  []string{"aac", "ac3", "eac3", "mp3"},
		CacheTTL:            Duration(5 * time.Minute),
		CacheMaxItems:       10000,
		LogLevel:            "info",
	}
}

// Read liest Datei und Umgebung, ohne die Werte zu prüfen. Fehlt die Datei am
// Standardpfad (path == ""), genügen Umgebungsvariablen.
func Read(path string) (Config, error) {
	c, err := ReadFile(path)
	if err != nil {
		return c, err
	}
	return c, ApplyEnv(&c)
}

// ReadFile liest nur die Datei, ohne Umgebungsvariablen.
func ReadFile(path string) (Config, error) {
	c := Default()
	explicit := path != ""
	if !explicit {
		path = DefaultPath
	}
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			return c, fmt.Errorf("Konfiguration %s: %w", path, describeJSON(b, err))
		}
	case errors.Is(err, fs.ErrNotExist) && !explicit:
	default:
		return c, fmt.Errorf("Konfiguration nicht lesbar: %w", err)
	}
	return c, nil
}

// Load liest und prüft die Konfiguration.
func Load(path string) (Config, error) {
	c, err := Read(path)
	if err != nil {
		return c, err
	}
	return c, c.Validate()
}

func describeJSON(b []byte, err error) error {
	var syn *json.SyntaxError
	if errors.As(err, &syn) {
		line := 1 + bytes.Count(b[:min(int(syn.Offset), len(b))], []byte("\n"))
		return fmt.Errorf("Zeile %d: %w", line, err)
	}
	return err
}

// ApplyEnv überschreibt Felder aus JFDLNA_-Umgebungsvariablen.
func ApplyEnv(c *Config) error {
	for _, name := range Names() {
		env := EnvPrefix + strings.ToUpper(name)
		if s, ok := os.LookupEnv(env); ok {
			if err := c.Set(name, s); err != nil {
				return fmt.Errorf("%s: %w", env, err)
			}
		}
	}
	return nil
}

// Names liefert alle Einstellungen in der Reihenfolge der Datei.
func Names() []string {
	t := reflect.TypeFor[Config]()
	names := make([]string, t.NumField())
	for i := range names {
		names[i] = t.Field(i).Tag.Get("json")
	}
	return names
}

func (c *Config) field(name string) (reflect.Value, error) {
	i := slices.Index(Names(), name)
	if i < 0 {
		return reflect.Value{}, fmt.Errorf("Einstellung %q gibt es nicht. Möglich sind: %s", name, strings.Join(Names(), ", "))
	}
	return reflect.ValueOf(c).Elem().Field(i), nil
}

// IsSecret meldet, ob der Wert nicht angezeigt werden darf.
func (c *Config) IsSecret(name string) bool {
	f, err := c.field(name)
	return err == nil && f.Type() == reflect.TypeFor[Secret]()
}

// Get liefert einen Wert als Text, Geheimnisse maskiert.
func (c *Config) Get(name string) (string, error) {
	f, err := c.field(name)
	if err != nil {
		return "", err
	}
	switch v := f.Interface().(type) {
	case []string:
		return strings.Join(v, ","), nil
	case Duration:
		return time.Duration(v).String(), nil
	default:
		return fmt.Sprint(v), nil
	}
}

// Set übernimmt einen Wert aus Text. Listen werden mit Komma getrennt.
func (c *Config) Set(name, value string) error {
	f, err := c.field(name)
	if err != nil {
		return err
	}
	switch p := f.Addr().Interface().(type) {
	case *Duration:
		d, err := time.ParseDuration(strings.TrimSpace(value))
		if err != nil {
			return errors.New("Dauer erwartet, z. B. 5m")
		}
		*p = Duration(d)
	case *[]string:
		*p = nil
		for _, e := range strings.Split(value, ",") {
			if e = strings.TrimSpace(e); e != "" {
				*p = append(*p, e)
			}
		}
	case *int:
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return errors.New("ganze Zahl ohne Einheit erwartet, z. B. 64")
		}
		*p = n
	default:
		f.SetString(value)
	}
	return nil
}

var userIDRe = regexp.MustCompile(`^[0-9a-fA-F-]{32,36}$`)

// Validate normalisiert die Werte und meldet alle Probleme auf einmal.
func (c *Config) Validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	c.JellyfinURL = strings.TrimRight(strings.TrimSpace(c.JellyfinURL), "/")
	u, err := url.Parse(c.JellyfinURL)
	switch {
	case c.JellyfinURL == "":
		bad("jellyfin_url fehlt")
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		bad("jellyfin_url muss mit http:// oder https:// beginnen und einen Host enthalten")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		bad("jellyfin_url darf keine Zugangsdaten oder Parameter enthalten")
	}

	switch {
	case c.APIKey != "":
		if !userIDRe.MatchString(c.UserID) {
			bad("api_key benötigt user_id (32 Hex-Zeichen)")
		}
	case c.Username == "":
		bad("Zugangsdaten fehlen: username und password oder api_key und user_id setzen")
	}
	if strings.ContainsAny(string(c.APIKey), "\"\r\n") {
		bad("api_key enthält ungültige Zeichen")
	}

	if c.HTTPPort < 1 || c.HTTPPort > 65535 {
		bad("http_port muss zwischen 1 und 65535 liegen")
	}
	if strings.TrimSpace(c.FriendlyName) == "" {
		bad("friendly_name darf nicht leer sein")
	}
	if c.StateDir == "" {
		bad("state_dir darf nicht leer sein")
	}

	c.Mode = strings.ToLower(c.Mode)
	switch c.Mode {
	case ModeDirect, ModeTranscode, ModeAuto:
	default:
		bad("mode muss direct, transcode oder auto sein")
	}
	if c.MaxBitrateKbps < 500 || c.MaxBitrateKbps > 1000000 {
		bad("max_bitrate_kbps muss zwischen 500 und 1000000 liegen")
	}
	if c.BufferMB < 0 || c.BufferMB > 1024 {
		bad("buffer_mb muss zwischen 0 und 1024 liegen")
	}
	if c.MaxHeight < 144 || c.MaxHeight > 4320 {
		bad("max_height muss zwischen 144 und 4320 liegen")
	}
	c.TranscodeAudioCodec = strings.ToLower(c.TranscodeAudioCodec)
	if c.TranscodeAudioCodec != "aac" && c.TranscodeAudioCodec != "ac3" {
		bad("transcode_audio_codec muss aac oder ac3 sein")
	}
	for _, l := range []*[]string{&c.AllowedContainers, &c.AllowedVideoCodecs, &c.AllowedAudioCodecs} {
		for i, s := range *l {
			(*l)[i] = strings.ToLower(strings.TrimSpace(s))
		}
	}
	if c.CacheTTL < 0 {
		bad("cache_ttl darf nicht negativ sein")
	}
	if c.CacheMaxItems < 100 {
		bad("cache_max_items muss mindestens 100 sein")
	}
	if _, err := c.Level(); err != nil {
		bad("log_level muss debug, info, warn oder error sein")
	}
	return errors.Join(errs...)
}

// Level übersetzt log_level.
func (c *Config) Level() (slog.Level, error) {
	var l slog.Level
	err := l.UnmarshalText([]byte(c.LogLevel))
	return l, err
}
