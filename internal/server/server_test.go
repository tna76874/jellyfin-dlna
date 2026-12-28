package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tna76874/jellyfin-dlna/internal/config"
	"github.com/tna76874/jellyfin-dlna/internal/fakejellyfin"
	"github.com/tna76874/jellyfin-dlna/internal/jellyfin"
	"github.com/tna76874/jellyfin-dlna/internal/server"
)

const uuid = "11111111-2222-4333-8444-555555555555"

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// env ist ein Proxy vor einem simulierten Jellyfin. Beim Testende wird
// geprüft, dass weder Antworten noch Logs Geheimnisse enthalten.
type env struct {
	t     *testing.T
	jf    *fakejellyfin.Server
	srv   *server.Server
	proxy *httptest.Server
	logs  *syncBuffer
	seen  *syncBuffer // Kopf und (gekürzter) Inhalt aller Antworten
}

func newEnv(t *testing.T, change ...func(*config.Config)) *env {
	t.Helper()
	e := &env{t: t, jf: fakejellyfin.New(), logs: &syncBuffer{}, seen: &syncBuffer{}}
	cfg := config.Default()
	cfg.JellyfinURL, cfg.Username, cfg.Password = e.jf.URL, fakejellyfin.User, fakejellyfin.Password
	for _, f := range change {
		f(&cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	log.Debug("Konfiguration", "cfg", cfg, "passwort", cfg.Password) // muss maskiert sein
	jf := jellyfin.New(jellyfin.Options{
		BaseURL: cfg.JellyfinURL, Username: cfg.Username, Password: string(cfg.Password), DeviceID: uuid, Version: "test", Log: log,
	})
	e.srv = server.New(cfg, uuid, "test", jf, log)
	st := e.srv.Streams()
	st.Backoff, st.MaxBackoff, st.StallTimeout, st.TranscodeStall = time.Millisecond, 10*time.Millisecond, 300*time.Millisecond, 600*time.Millisecond
	e.proxy = httptest.NewServer(e.srv.Handler())
	t.Cleanup(func() {
		e.proxy.Close()
		st.Wait()
		e.jf.Close()
		addr := strings.TrimPrefix(e.jf.URL, "http://")
		for _, secret := range []string{"tokentoken", fakejellyfin.Password} {
			if strings.Contains(e.logs.String(), secret) {
				t.Errorf("Log enthält %q", secret)
			}
		}
		for _, secret := range []string{"tokentoken", fakejellyfin.Password, fakejellyfin.User, addr} {
			if strings.Contains(e.seen.String(), secret) {
				t.Errorf("Antwort an den TV enthält %q", secret)
			}
		}
	})
	return e
}

func (e *env) do(method, path, body string, hdr ...string) *http.Response {
	e.t.Helper()
	req, err := http.NewRequest(method, e.proxy.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	for i := 0; i < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { resp.Body.Close() })
	fmt.Fprintln(e.seen, resp.Status, resp.Header)
	return resp
}

func (e *env) text(resp *http.Response) string {
	e.t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	fmt.Fprintln(e.seen, string(b))
	return string(b)
}

type didl struct {
	Entries []struct {
		XMLName  xml.Name
		ID       string `xml:"id,attr"`
		ParentID string `xml:"parentID,attr"`
		Title    string `xml:"title"`
		Class    string `xml:"class"`
		Art      string `xml:"albumArtURI"`
		Res      struct {
			URL      string `xml:",chardata"`
			Protocol string `xml:"protocolInfo,attr"`
			Size     string `xml:"size,attr"`
			Duration string `xml:"duration,attr"`
		} `xml:"res"`
	} `xml:",any"`
}

func (e *env) browse(id, flag string, start, count int) (didl, int, int) {
	e.t.Helper()
	resp := e.soap("cds", "Browse", fmt.Sprintf("<ObjectID>%s</ObjectID><BrowseFlag>%s</BrowseFlag><Filter>*</Filter><StartingIndex>%d</StartingIndex><RequestedCount>%d</RequestedCount><SortCriteria></SortCriteria>", id, flag, start, count))
	body := e.text(resp)
	if resp.StatusCode != 200 {
		e.t.Fatalf("Browse %s: %s", id, body)
	}
	var r struct {
		Result   string `xml:"Body>BrowseResponse>Result"`
		Returned int    `xml:"Body>BrowseResponse>NumberReturned"`
		Total    int    `xml:"Body>BrowseResponse>TotalMatches"`
	}
	if err := xml.Unmarshal([]byte(body), &r); err != nil {
		e.t.Fatal(err)
	}
	var d didl
	if err := xml.Unmarshal([]byte(r.Result), &d); err != nil {
		e.t.Fatalf("DIDL ungültig: %v\n%s", err, r.Result)
	}
	if len(d.Entries) != r.Returned {
		e.t.Fatalf("NumberReturned %d, Einträge %d", r.Returned, len(d.Entries))
	}
	return d, r.Returned, r.Total
}

func (e *env) soap(svc, action, args string) *http.Response {
	return e.do("POST", "/control/"+svc, `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:`+action+` xmlns:u="urn:x">`+args+`</u:`+action+`></s:Body></s:Envelope>`,
		"Content-Type", "text/xml", "SOAPAction", `"urn:x#`+action+`"`)
}

func hash(r io.Reader) string {
	h := sha256.New()
	_, _ = io.Copy(h, r)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func section(size, start, n int64) io.Reader {
	c := &fakejellyfin.Content{Size: size}
	_, _ = c.Seek(start, io.SeekStart)
	return io.LimitReader(c, n)
}

func wait(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("Zeit abgelaufen: " + what)
	}
}

func TestBrowseTree(t *testing.T) {
	e := newEnv(t)
	jf := e.jf
	jf.AddFolder("", 1, "CollectionFolder", "movies", "Filme")
	jf.AddFolder("", 2, "CollectionFolder", "tvshows", "Serien")
	jf.AddFolder("", 3, "CollectionFolder", "music", "Musik")
	const nasty = `Tür & Tor <"Größe"> 'ß'` + "\x01"
	jf.AddVideo(fakejellyfin.ID(1), 10, "Movie", nasty, "mkv", "h264", "ac3", 5000)
	jf.AddFolder(fakejellyfin.ID(2), 20, "Series", "", "Serie")
	jf.AddFolder(fakejellyfin.ID(20), 21, "Season", "", "Staffel 1")
	for _, n := range []int{10, 2, 1} {
		jf.AddVideo(fakejellyfin.ID(21), 100+n, "Episode", "Teil", "mov,mp4,m4a", "h264", "aac", 99)["IndexNumber"] = n
		jf.Items[fakejellyfin.ID(100+n)]["ParentIndexNumber"] = 1
	}

	root, _, total := e.browse("0", "BrowseDirectChildren", 0, 0)
	if total != 2 || root.Entries[0].Title != "Filme" || root.Entries[0].ParentID != "0" {
		t.Fatalf("Wurzel: %+v", root)
	}
	movies, _, _ := e.browse(root.Entries[0].ID, "BrowseDirectChildren", 0, 0)
	m := movies.Entries[0]
	if m.Title != strings.TrimSuffix(nasty, "\x01") {
		t.Errorf("Titel: %q", m.Title)
	}
	if want := e.proxy.URL + "/media/" + fakejellyfin.ID(10) + "/direct.mkv"; m.Res.URL != want {
		t.Errorf("URL %q", m.Res.URL)
	}
	if m.Res.Size != "5000" || m.Res.Duration != "1:00:00.000" || !strings.Contains(m.Res.Protocol, "DLNA.ORG_OP=01") {
		t.Errorf("res: %+v", m.Res)
	}
	resp := e.do("GET", strings.TrimPrefix(m.Art, e.proxy.URL), "")
	if e.text(resp) != "JPEG"+fakejellyfin.ID(10) || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Error("Cover falsch")
	}
	meta, _, _ := e.browse(m.ID, "BrowseMetadata", 0, 0)
	if meta.Entries[0].ID != m.ID || meta.Entries[0].ParentID != root.Entries[0].ID || meta.Entries[0].Res.URL != m.Res.URL {
		t.Errorf("Metadaten: %+v", meta)
	}

	series, _, _ := e.browse(root.Entries[1].ID, "BrowseDirectChildren", 0, 0)
	seasons, _, _ := e.browse(series.Entries[0].ID, "BrowseDirectChildren", 0, 0)
	eps, _, _ := e.browse(seasons.Entries[0].ID, "BrowseDirectChildren", 0, 0)
	var titles []string
	for _, x := range eps.Entries {
		titles = append(titles, x.Title)
	}
	if got := strings.Join(titles, "|"); got != "S01E01 - Teil|S01E02 - Teil|S01E10 - Teil" {
		t.Errorf("Folgen: %s", got)
	}
	if !strings.HasSuffix(eps.Entries[0].Res.URL, "/direct.mp4") {
		t.Errorf("Container: %s", eps.Entries[0].Res.URL)
	}
}

func TestBrowsePaging(t *testing.T) {
	e := newEnv(t)
	e.jf.AddFolder("", 1, "CollectionFolder", "movies", "Filme")
	for i := range 250 {
		e.jf.AddVideo(fakejellyfin.ID(1), 1000+i, "Movie", fmt.Sprintf("Film %03d", i), "mkv", "h264", "aac", 1)
	}
	lib := "m" + fakejellyfin.ID(1)
	for _, c := range []struct{ start, count, want int }{
		{0, 0, 250}, {0, 1, 1}, {0, 100, 100}, {95, 10, 10}, {99, 102, 102}, {200, 0, 50}, {240, 30, 10}, {249, 1, 1}, {250, 5, 0}, {9999, 0, 0}, {100, 100, 100},
	} {
		d, n, total := e.browse(lib, "BrowseDirectChildren", c.start, c.count)
		if n != c.want || total != 250 {
			t.Errorf("start %d count %d: %d Einträge von %d, erwartet %d", c.start, c.count, n, total, c.want)
		}
		for i, x := range d.Entries {
			if x.Title != fmt.Sprintf("Film %03d", c.start+i) {
				t.Fatalf("start %d: Eintrag %d ist %q", c.start, i, x.Title)
			}
		}
	}
	if n := len(e.jf.Log("/Items")); n != 4 { // drei Seiten und eine hinter dem Ende
		t.Errorf("%d Anfragen an Jellyfin, erwartet 4", n)
	}
}

func TestStaleCacheWhenDown(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.CacheTTL = 0 })
	e.jf.AddFolder("", 1, "CollectionFolder", "movies", "Filme")
	e.browse("0", "BrowseDirectChildren", 0, 0)
	e.jf.Set(func() { e.jf.Down = true })
	if d, _, _ := e.browse("0", "BrowseDirectChildren", 0, 0); len(d.Entries) != 1 {
		t.Error("alter Stand fehlt")
	}
	resp := e.soap("cds", "Browse", "<ObjectID>m"+fakejellyfin.ID(1)+"</ObjectID><BrowseFlag>BrowseDirectChildren</BrowseFlag>")
	if body := e.text(resp); resp.StatusCode != 500 || !strings.Contains(body, "<errorCode>501<") {
		t.Errorf("ohne Cache: %d %s", resp.StatusCode, body)
	}
}

func TestSOAPFaultsAndServices(t *testing.T) {
	e := newEnv(t)
	e.jf.AddFolder("", 1, "CollectionFolder", "movies", "Filme")
	for _, c := range []struct {
		svc, action, args string
		status            int
		contains          string
	}{
		{"cds", "Quatsch", "", 500, "<errorCode>401<"},
		{"cds", "Browse", "<ObjectID>../x</ObjectID><BrowseFlag>BrowseMetadata</BrowseFlag>", 500, "<errorCode>701<"},
		{"cds", "Browse", "<ObjectID>v" + fakejellyfin.ID(99) + "</ObjectID><BrowseFlag>BrowseMetadata</BrowseFlag>", 500, "<errorCode>701<"},
		{"cds", "Browse", "<ObjectID>0</ObjectID><BrowseFlag>Falsch</BrowseFlag>", 500, "<errorCode>402<"},
		{"cds", "Browse", "<ObjectID>0</ObjectID><BrowseFlag>BrowseDirectChildren</BrowseFlag><StartingIndex>-1</StartingIndex>", 500, "<errorCode>402<"},
		{"cds", "Browse", "<ObjectID>0</ObjectID><BrowseFlag>BrowseDirectChildren</BrowseFlag><RequestedCount>4294967295</RequestedCount>", 200, "<TotalMatches>1<"},
		{"cds", "Browse", "<ObjectID>0</ObjectID><BrowseFlag>BrowseMetadata</BrowseFlag>", 200, "parentID=&quot;-1&quot;"},
		{"cds", "GetSystemUpdateID", "", 200, "<Id>"},
		{"cds", "GetSearchCapabilities", "", 200, "<SearchCaps></SearchCaps>"},
		{"cds", "GetSortCapabilities", "", 200, "<SortCaps></SortCaps>"},
		{"cms", "GetProtocolInfo", "", 200, "http-get:*:video/mp4:*"},
		{"cms", "GetCurrentConnectionIDs", "", 200, "<ConnectionIDs>0<"},
		{"cms", "GetCurrentConnectionInfo", "<ConnectionID>0</ConnectionID>", 200, "<Direction>Output<"},
		{"cms", "GetCurrentConnectionInfo", "<ConnectionID>7</ConnectionID>", 500, "<errorCode>706<"},
	} {
		resp := e.soap(c.svc, c.action, c.args)
		body := e.text(resp)
		if resp.StatusCode != c.status || !strings.Contains(body, c.contains) {
			t.Errorf("%s %s: %d %s", c.action, c.args, resp.StatusCode, body)
		}
		if err := xml.Unmarshal([]byte(body), new(struct{})); err != nil {
			t.Errorf("%s: ungültiges XML: %v", c.action, err)
		}
	}
	if resp := e.do("POST", "/control/cds", "kein xml"); resp.StatusCode != 500 {
		t.Errorf("kaputtes SOAP: %d", resp.StatusCode)
	}
	for _, p := range []string{"/device.xml", "/cds.xml", "/cms.xml"} {
		resp := e.do("GET", p, "")
		if err := xml.Unmarshal([]byte(e.text(resp)), new(struct{})); err != nil || resp.StatusCode != 200 {
			t.Errorf("%s: %d %v", p, resp.StatusCode, err)
		}
	}
	resp := e.do("SUBSCRIBE", "/event/cds", "", "Callback", "<http://1.2.3.4/>", "NT", "upnp:event")
	sid := resp.Header.Get("Sid")
	if resp.StatusCode != 200 || !strings.HasPrefix(sid, "uuid:") {
		t.Errorf("SUBSCRIBE: %d %q", resp.StatusCode, sid)
	}
	if r := e.do("SUBSCRIBE", "/event/cds", "", "SID", sid); r.StatusCode != 200 || r.Header.Get("Sid") != sid {
		t.Error("Verlängerung scheitert")
	}
	if r := e.do("UNSUBSCRIBE", "/event/cds", "", "SID", sid); r.StatusCode != 200 {
		t.Error("UNSUBSCRIBE scheitert")
	}
	if r := e.do("GET", "/healthz", ""); r.StatusCode != 200 {
		t.Error("healthz")
	}
}

func TestForeignAddressRejected(t *testing.T) {
	e := newEnv(t)
	for addr, want := range map[string]int{"8.8.8.8:1": 403, "192.168.1.5:1": 200, "[::ffff:10.0.0.1]:1": 200, "kaputt": 403} {
		r := httptest.NewRequest("GET", "/device.xml", nil)
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		e.srv.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: %d", addr, w.Code)
		}
	}
}

func media(n int, file string) string { return "/media/" + fakejellyfin.ID(n) + "/" + file }

func addMovie(e *env, size int64) string {
	e.jf.AddVideo("x", 10, "Movie", "Film", "mkv", "h264", "ac3", size)
	return media(10, "direct.mkv")
}

func TestRanges(t *testing.T) {
	e := newEnv(t)
	const size = 100_000
	path := addMovie(e, size)
	for _, c := range []struct {
		rng        string
		status     int
		start, len int64
	}{
		{"", 200, 0, size},
		{"bytes=0-", 206, 0, size},
		{"bytes=0-0", 206, 0, 1},
		{"bytes=100-199", 206, 100, 100},
		{"bytes=99999-", 206, 99999, 1},
		{"bytes=99999-200000", 206, 99999, 1},
		{"bytes=-10", 206, size - 10, 10},
		{"bytes=-200000", 206, 0, size},
		{"bytes=100000-", 416, 0, 0},
		{"bytes=10-5", 200, 0, size},
		{"bytes=0-1,5-6", 200, 0, size},
		{"bytes=abc", 200, 0, size},
		{"bytes=+5-9", 200, 0, size},
		{"bytes=99999999999999999999-", 200, 0, size},
		{"items=0-1", 200, 0, size},
	} {
		for _, method := range []string{"GET", "HEAD"} {
			resp := e.do(method, path, "", "Range", c.rng)
			if resp.StatusCode != c.status {
				t.Errorf("%s %q: Status %d, erwartet %d", method, c.rng, resp.StatusCode, c.status)
				continue
			}
			h := resp.Header
			if h.Get("Accept-Ranges") != "bytes" {
				t.Errorf("%s %q: Accept-Ranges fehlt", method, c.rng)
			}
			if c.status == 416 {
				if h.Get("Content-Range") != "bytes */100000" {
					t.Errorf("416: Content-Range %q", h.Get("Content-Range"))
				}
				continue
			}
			if resp.ContentLength != c.len {
				t.Errorf("%s %q: Content-Length %d", method, c.rng, resp.ContentLength)
			}
			if want := fmt.Sprintf("bytes %d-%d/%d", c.start, c.start+c.len-1, size); c.status == 206 && h.Get("Content-Range") != want {
				t.Errorf("%s %q: Content-Range %q", method, c.rng, h.Get("Content-Range"))
			}
			if !strings.Contains(h.Get("ContentFeatures.dlna.org"), "DLNA.ORG_OP=01") || h.Get("TransferMode.dlna.org") != "Streaming" || h.Get("Content-Type") != "video/x-matroska" {
				t.Errorf("DLNA-Header: %v", h)
			}
			if method == "GET" && hash(resp.Body) != hash(section(size, c.start, c.len)) {
				t.Errorf("%q: Inhalt falsch", c.rng)
			}
		}
	}
}

func TestLargeFile(t *testing.T) {
	e := newEnv(t)
	const size = int64(5)<<30 + 12345
	path := addMovie(e, size)
	for _, c := range []struct{ start, end int64 }{{1<<32 - 10, 1<<32 + 70000}, {1<<31 - 5, 1<<31 + 5}, {size - 1000, size - 1}} {
		e.jf.Set(func() { e.jf.CutAfter = []int64{3} }) // auch die Wiederaufnahme jenseits von 4 GB
		resp := e.do("GET", path, "", "Range", fmt.Sprintf("bytes=%d-%d", c.start, c.end))
		if want := fmt.Sprintf("bytes %d-%d/%d", c.start, c.end, size); resp.Header.Get("Content-Range") != want {
			t.Errorf("Content-Range %q, erwartet %q", resp.Header.Get("Content-Range"), want)
		}
		if hash(resp.Body) != hash(section(size, c.start, c.end-c.start+1)) {
			t.Errorf("Inhalt ab %d falsch", c.start)
		}
	}
	if resp := e.do("HEAD", path, ""); resp.ContentLength != size {
		t.Errorf("Content-Length %d", resp.ContentLength)
	}
}

func TestResume(t *testing.T) {
	const size = 3_000_000
	t.Run("mehrere Abbrüche", func(t *testing.T) {
		e := newEnv(t)
		path := addMovie(e, size)
		e.jf.Set(func() { e.jf.CutAfter = []int64{1_000_003, 0, 0, 700_001, 17}; e.jf.ETag = `"a"` })
		resp := e.do("GET", path, "")
		if hash(resp.Body) != hash(section(size, 0, size)) {
			t.Fatal("Inhalt nach Wiederaufnahme falsch")
		}
		reqs := e.jf.Log("/stream")
		if len(reqs) != 6 || reqs[1].Range != "bytes=1000003-2999999" {
			t.Errorf("Anfragen: %+v", reqs)
		}
	})
	t.Run("Stillstand", func(t *testing.T) {
		e := newEnv(t)
		path := addMovie(e, size)
		e.jf.Set(func() { e.jf.StallAfter = 500_000 })
		if hash(e.do("GET", path, "").Body) != hash(section(size, 0, size)) {
			t.Fatal("Inhalt nach Stillstand falsch")
		}
	})
	t.Run("Token läuft mitten im Stream ab", func(t *testing.T) {
		e := newEnv(t)
		path := addMovie(e, size)
		e.jf.Set(func() { e.jf.StallAfter = 500_000 })
		resp := e.do("GET", path, "")
		e.jf.Expire()
		if hash(resp.Body) != hash(section(size, 0, size)) {
			t.Fatal("Inhalt falsch")
		}
	})
	t.Run("aufgeben", func(t *testing.T) {
		e := newEnv(t)
		path := addMovie(e, size)
		e.jf.Set(func() { e.jf.CutAfter = make([]int64, 100); e.jf.CutAfter[0] = 1000 })
		if n, err := io.Copy(io.Discard, e.do("GET", path, "").Body); err == nil || n != 1000 {
			t.Errorf("%d Bytes, Fehler %v", n, err)
		}
		if n := len(e.jf.Log("/stream")); n != 41 {
			t.Errorf("%d Anfragen, erwartet 1 + 40 Versuche", n)
		}
	})
	for name, change := range map[string]func(*fakejellyfin.Server){
		"Größe geändert": func(s *fakejellyfin.Server) { s.Sizes[fakejellyfin.ID(10)] = size + 1 },
		"ETag geändert":  func(s *fakejellyfin.Server) { s.ETag = `"neu"` },
		"Datum geändert": func(s *fakejellyfin.Server) { s.Modified = s.Modified.Add(time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			path := addMovie(e, size)
			e.jf.Set(func() { e.jf.StallAfter = 1000; e.jf.ETag = `"alt"` })
			resp := e.do("GET", path, "")
			e.jf.Set(func() { change(e.jf) })
			if n, err := io.Copy(io.Discard, resp.Body); err == nil || n != 1000 {
				t.Errorf("fremde Datei angehängt: %d Bytes, Fehler %v", n, err)
			}
		})
	}
}

// Während Jellyfin weg ist, muss der TV weiter Daten aus dem Puffer bekommen.
func TestBufferBridgesOutage(t *testing.T) {
	const size, cut = 40 << 20, 24 << 20
	e := newEnv(t)
	st := e.srv.Streams()
	st.Backoff, st.MaxBackoff, st.MaxAttempts = 20*time.Millisecond, 20*time.Millisecond, 1000
	path := addMovie(e, size)
	e.jf.Set(func() { e.jf.CutAfter = []int64{cut} })
	resp := e.do("GET", path, "")
	h := sha256.New()
	if _, err := io.CopyN(h, resp.Body, 1000); err != nil {
		t.Fatal(err)
	}
	// Der TV liest nicht, trotzdem lädt der Proxy bis zum Abbruch voraus.
	wait(t, "Puffer füllt sich nicht", e.jf.Ended)
	e.jf.Set(func() { e.jf.Down = true })
	if _, err := io.CopyN(h, resp.Body, cut-1000); err != nil {
		t.Fatalf("während des Ausfalls: %v", err)
	}
	e.jf.Set(func() { e.jf.Down = false })
	if _, err := io.Copy(h, resp.Body); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != hash(section(size, 0, size)) {
		t.Error("Inhalt falsch")
	}
}

// Auch ohne Puffer und mit mehr Streams, als das Budget hergibt, läuft alles.
func TestSmallBufferManyStreams(t *testing.T) {
	const size = 5_000_000
	e := newEnv(t, func(c *config.Config) { c.BufferMB = 0 })
	path := addMovie(e, size)
	paused := e.do("GET", path, "") // hält Speicher, liest aber nie
	want := hash(section(size, 0, size))
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			resp, err := http.Get(e.proxy.URL + path)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			if hash(resp.Body) != want {
				t.Error("Inhalt falsch")
			}
		})
	}
	wg.Wait()
	paused.Body.Close()
}

func TestStartRetriesAndFails(t *testing.T) {
	e := newEnv(t)
	path := addMovie(e, 1000)
	e.do("HEAD", path, "")
	e.jf.Set(func() { e.jf.Down = true })
	resp := e.do("GET", path, "")
	if e.text(resp); resp.StatusCode != 502 {
		t.Errorf("Status %d", resp.StatusCode)
	}
	for _, p := range []string{media(11, "direct.mkv"), media(10, "direct.mp4"), media(10, "transcode.ts"), "/media/../x/direct.mkv", "/media/abc/direct.mkv"} {
		e.jf.Set(func() { e.jf.Down = false })
		if resp := e.do("GET", p, ""); resp.StatusCode != 404 {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
}

func TestClientDisconnectStopsUpstream(t *testing.T) {
	e := newEnv(t)
	path := addMovie(e, 5<<30)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", e.proxy.URL+path, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.CopyN(io.Discard, resp.Body, 1<<20)
	cancel()
	wait(t, "Anfrage an Jellyfin läuft weiter", e.jf.Ended)
	time.Sleep(50 * time.Millisecond)
	if n := len(e.jf.Log("/stream")); n != 1 {
		t.Errorf("%d Anfragen, erwartet keine Wiederaufnahme", n)
	}
	if e.srv.Streams().Active() != 0 {
		t.Error("Stream gilt noch als aktiv")
	}
}

func transcodeEnv(t *testing.T) (*env, string) {
	e := newEnv(t, func(c *config.Config) { c.MaxBitrateKbps, c.MaxHeight = 4000, 720 })
	e.jf.AddVideo("x", 10, "Movie", "Film", "avi", "mpeg4", "dts", 1000)
	return e, media(10, "transcode.ts")
}

func TestTranscode(t *testing.T) {
	e, path := transcodeEnv(t)
	e.jf.TSChunks = 10
	resp := e.do("HEAD", path, "")
	if resp.StatusCode != 200 || resp.ContentLength != -1 || resp.Header.Get("Accept-Ranges") != "none" || !strings.Contains(resp.Header.Get("ContentFeatures.dlna.org"), "DLNA.ORG_OP=00;DLNA.ORG_CI=1") {
		t.Errorf("HEAD: %d %v", resp.StatusCode, resp.Header)
	}
	if len(e.jf.Log("/stream.ts")) != 0 {
		t.Error("HEAD hat einen Transcode gestartet")
	}
	resp = e.do("GET", path, "", "Range", "bytes=0-")
	b, err := io.ReadAll(resp.Body)
	if err != nil || len(b) != 37600 || b[0] != 0x47 || resp.StatusCode != 200 || resp.ContentLength != -1 {
		t.Errorf("GET: %d, %d Bytes, %v", resp.StatusCode, len(b), err)
	}
	q := e.jf.Log("/stream.ts")[0].Query
	for _, want := range []string{"videoCodec=h264", "audioCodec=aac", "maxHeight=720", "maxWidth=1280", "videoBitRate=3808000", "audioBitRate=192000"} {
		if !strings.Contains(q, want) {
			t.Errorf("%s fehlt in %s", want, q)
		}
	}
	e.srv.Streams().Wait()
	if len(e.jf.Log("ActiveEncodings")) != 1 {
		t.Error("Transcode nicht beendet")
	}
}

func TestTranscodeStopsOnDisconnect(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		t.Run(strconv.FormatBool(fallback), func(t *testing.T) {
			e, path := transcodeEnv(t)
			e.jf.NoEncodings = fallback
			resp := e.do("GET", path, "")
			_, _ = io.CopyN(io.Discard, resp.Body, 5000)
			resp.Body.Close()
			wait(t, "Transcode läuft weiter", e.jf.Cancelled)
			time.Sleep(20 * time.Millisecond)
			e.srv.Streams().Wait()
			_, session, _ := strings.Cut(e.jf.Log("/stream.ts")[0].Query, "playSessionId=")
			session, _, _ = strings.Cut(session, "&")
			del := e.jf.Log("ActiveEncodings")
			if len(del) != 1 || !strings.Contains(del[0].Query, session) || !strings.Contains(del[0].Query, uuid) {
				t.Errorf("DELETE: %+v", del)
			}
			stopped := e.jf.Log("/Sessions/Playing/Stopped")
			if fallback != (len(stopped) == 1) {
				t.Fatalf("Stopped: %+v", stopped)
			}
			if fallback && (!strings.Contains(stopped[0].Body, session) || strings.Contains(stopped[0].Body, "ItemId")) {
				t.Errorf("Stopped: %s", stopped[0].Body)
			}
		})
	}
}

func TestUUIDPersistence(t *testing.T) {
	dir := t.TempDir()
	a, err := server.LoadUUID(dir)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := server.LoadUUID(dir); a != b {
		t.Error("UUID nicht dauerhaft")
	}
}
