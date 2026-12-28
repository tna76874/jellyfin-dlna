// Package update aktualisiert das Binary aus den GitHub-Releases.
//
// Sicherheit: Alle Abrufe laufen über HTTPS, die Datei wird gegen die
// SHA256SUMS des Releases geprüft, probeweise gestartet und erst dann atomar
// ausgetauscht. Die vorige Version bleibt als "<binary>.old" erhalten.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

const (
	// Repo ist die Quelle der Releases.
	Repo = "tna76874/jellyfin-dlna"
	// DefaultAPI ist die GitHub-API.
	DefaultAPI = "https://api.github.com"
	sumsFile   = "SHA256SUMS"
	maxBinary  = 100 << 20
)

// Updater führt Updates für das Binary Exe durch.
type Updater struct {
	API     string
	HTTP    *http.Client
	Exe     string
	Asset   string
	Current string
}

// Release ist eine veröffentlichte Version.
type Release struct {
	Tag    string `json:"tag_name"`
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

// New bereitet ein Update des laufenden Binarys vor.
func New(current string) (*Updater, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return nil, err
	}
	return &Updater{
		API: DefaultAPI, Exe: exe, Asset: AssetName(), Current: current,
		HTTP: &http.Client{
			Timeout: 15 * time.Minute, // langsame Leitungen
			CheckRedirect: func(r *http.Request, via []*http.Request) error {
				if r.URL.Scheme != "https" {
					return errors.New("Weiterleitung ohne HTTPS abgelehnt")
				}
				if len(via) > 5 {
					return errors.New("zu viele Weiterleitungen")
				}
				return nil
			},
		},
	}, nil
}

// AssetName ist der Dateiname des passenden Release-Binarys. Die
// ARM-Variante stammt aus den Build-Angaben des laufenden Binarys.
func AssetName() string {
	arch := runtime.GOARCH
	if arch == "arm" {
		arch = "armv6" // läuft auf jedem Pi
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, s := range bi.Settings {
				if s.Key == "GOARM" && strings.HasPrefix(s.Value, "7") {
					arch = "armv7"
				}
			}
		}
	}
	return "jellyfin-dlna_" + runtime.GOOS + "_" + arch
}

func (u *Updater) get(ctx context.Context, url string) (*http.Response, error) {
	var last error
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "jellyfin-dlna-updater")
		resp, err := u.HTTP.Do(req)
		if err != nil {
			last = err
			continue
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		resp.Body.Close()
		last = fmt.Errorf("HTTP %d von GitHub", resp.StatusCode)
		if resp.StatusCode == http.StatusNotFound {
			return nil, errors.New("kein passendes Release gefunden")
		}
		if resp.StatusCode < 500 {
			return nil, last
		}
	}
	return nil, last
}

// Find liefert das angegebene Release, ohne tag das neueste.
func (u *Updater) Find(ctx context.Context, tag string) (Release, error) {
	path := "/releases/latest"
	if tag != "" {
		if _, ok := parseVersion(tag); !ok {
			return Release{}, fmt.Errorf("ungültige Version %q, erwartet z. B. v1.2.3", tag)
		}
		path = "/releases/tags/v" + strings.TrimPrefix(tag, "v")
	}
	var r Release
	resp, err := u.get(ctx, u.API+"/repos/"+Repo+path)
	if err != nil {
		return r, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r); err != nil {
		return r, fmt.Errorf("Antwort von GitHub: %w", err)
	}
	if _, ok := parseVersion(r.Tag); !ok {
		return r, fmt.Errorf("Release mit unerwarteter Version %q", r.Tag)
	}
	return r, nil
}

// Newer meldet, ob tag neuer als die laufende Version ist.
// Entwicklungsversionen gelten nie als veraltet.
func (u *Updater) Newer(tag string) bool {
	a, ok1 := parseVersion(u.Current)
	b, ok2 := parseVersion(tag)
	if !ok1 || !ok2 {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return b[i] > a[i]
		}
	}
	return false
}

func parseVersion(s string) (v [3]int, ok bool) {
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func (r Release) url(name string) (string, error) {
	for _, a := range r.Assets {
		if a.Name == name {
			return a.URL, nil
		}
	}
	return "", fmt.Errorf("Release %s enthält keine Datei %s", r.Tag, name)
}

func (u *Updater) checksum(ctx context.Context, r Release) (string, error) {
	url, err := r.url(sumsFile)
	if err != nil {
		return "", err
	}
	resp, err := u.get(ctx, url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == u.Asset && len(f[0]) == 64 {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("keine Prüfsumme für %s", u.Asset)
}

// Apply lädt, prüft und installiert das Release.
func (u *Updater) Apply(ctx context.Context, r Release) error {
	url, err := r.url(u.Asset)
	if err != nil {
		return err
	}
	want, err := u.checksum(ctx, r)
	if err != nil {
		return err
	}
	dir := filepath.Dir(u.Exe)
	f, err := os.CreateTemp(dir, ".jellyfin-dlna-*")
	if errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("keine Schreibrechte in %s, bitte mit sudo starten", dir)
	}
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = u.download(ctx, url, want, f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(f.Name(), 0o755); err != nil {
		return err
	}
	// Startet das Binary auf diesem System und ist es die richtige Version?
	tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(tctx, f.Name(), "version").Output()
	if err != nil {
		return fmt.Errorf("neues Binary startet nicht: %w", err)
	}
	if !strings.Contains(string(out), r.Tag) {
		return fmt.Errorf("neues Binary meldet nicht Version %s", r.Tag)
	}
	if err := u.backup(); err != nil {
		return fmt.Errorf("Sicherung der alten Version: %w", err)
	}
	if err := os.Rename(f.Name(), u.Exe); err != nil {
		return err
	}
	return syncDir(dir)
}

func (u *Updater) download(ctx context.Context, url, want string, f *os.File) error {
	resp, err := u.get(ctx, url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxBinary+1))
	if err != nil {
		return fmt.Errorf("Download: %w", err)
	}
	if n > maxBinary {
		return errors.New("Download ist zu groß")
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return errors.New("Prüfsumme stimmt nicht, Update abgebrochen")
	}
	return f.Sync()
}

func (u *Updater) old() string  { return u.Exe + ".old" }
func (u *Updater) skip() string { return u.Exe + ".skip" }

// backup hält die laufende Version per Hardlink fest. So existiert zu jedem
// Zeitpunkt ein vollständiges Binary unter dem richtigen Namen.
func (u *Updater) backup() error {
	if err := os.Remove(u.old()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Link(u.Exe, u.old())
}

// Rollback stellt die vorige Version wieder her und merkt sich die
// fehlerhafte, damit automatische Updates sie nicht erneut installieren.
func (u *Updater) Rollback(badTag string) error {
	if err := os.Rename(u.old(), u.Exe); err != nil {
		return err
	}
	return errors.Join(os.WriteFile(u.skip(), []byte(badTag+"\n"), 0o644), syncDir(filepath.Dir(u.Exe)))
}

// Skipped meldet, ob tag nach einem Rollback gesperrt ist.
func (u *Updater) Skipped(tag string) bool {
	b, err := os.ReadFile(u.skip())
	return err == nil && strings.TrimSpace(string(b)) == tag
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
