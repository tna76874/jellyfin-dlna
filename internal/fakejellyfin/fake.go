// Package fakejellyfin simuliert für Tests die benutzten Jellyfin-Endpunkte.
package fakejellyfin

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	User     = "tv-benutzer"
	Password = "geheimes-Passwort-7391"
	UserID   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// ID erzeugt eine lesbare 32-stellige ID.
func ID(n int) string { return fmt.Sprintf("%032x", n) }

// Content ist eine virtuelle Datei: Der Inhalt hängt nur von der Position ab.
type Content struct {
	Size int64
	pos  int64
}

func (c *Content) Read(p []byte) (int, error) {
	if c.pos >= c.Size {
		return 0, io.EOF
	}
	n := int(min(int64(len(p)), c.Size-c.pos))
	var w [8]byte
	for i := 0; i < n; {
		off := c.pos + int64(i)
		binary.LittleEndian.PutUint64(w[:], uint64(off/8)*0x9E3779B97F4A7C15+1)
		i += copy(p[i:n], w[off%8:])
	}
	c.pos += int64(n)
	return n, nil
}

func (c *Content) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		off += c.pos
	case io.SeekEnd:
		off += c.Size
	}
	if off < 0 {
		return 0, errors.New("negative Position")
	}
	c.pos = off
	return off, nil
}

// Request ist eine aufgezeichnete Anfrage.
type Request struct {
	Method, Path, Query, Range, Auth, Body string
}

// Server ist der simulierte Jellyfin-Server.
type Server struct {
	*httptest.Server

	Mu       sync.Mutex
	Requests []Request
	Items    map[string]map[string]any   // Element je ID
	Children map[string][]map[string]any // Kinder je Eltern-ID
	Views    []map[string]any
	Sizes    map[string]int64
	Modified time.Time
	ETag     string

	Down        bool    // antwortet mit 503
	CutAfter    []int64 // je Videoanfrage: Verbindung nach n Bytes kappen
	StallAfter  int64   // einmalig nach n Bytes hängen bleiben
	NoEncodings bool    // DELETE ActiveEncodings antwortet mit 404
	TSChunks    int     // Länge des Transcodes, 0 = endlos

	Logins    int
	token     string
	Ended     chan struct{} // eine Meldung je beendeter Videoanfrage
	Cancelled chan struct{} // Client hat die Videoanfrage abgebrochen
}

// New startet den Server.
func New() *Server {
	s := &Server{
		Items: map[string]map[string]any{}, Children: map[string][]map[string]any{}, Sizes: map[string]int64{},
		Modified: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC),
		Ended:    make(chan struct{}, 1000), Cancelled: make(chan struct{}, 1000),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /System/Info/Public", func(w http.ResponseWriter, r *http.Request) { reply(w, map[string]any{"Version": "12.4.0"}) })
	mux.HandleFunc("POST /Users/AuthenticateByName", s.login)
	mux.HandleFunc("GET /UserViews", s.auth(func(w http.ResponseWriter, r *http.Request) { s.list(w, r, s.Views) }))
	mux.HandleFunc("GET /Items", s.auth(func(w http.ResponseWriter, r *http.Request) { s.list(w, r, s.Children[r.URL.Query().Get("parentId")]) }))
	mux.HandleFunc("GET /Items/{id}", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if it, ok := s.Items[r.PathValue("id")]; ok {
			reply(w, it)
			return
		}
		http.NotFound(w, r)
	}))
	mux.HandleFunc("GET /Shows/{id}/Seasons", s.auth(func(w http.ResponseWriter, r *http.Request) { s.list(w, r, s.Children[r.PathValue("id")]) }))
	mux.HandleFunc("GET /Shows/{id}/Episodes", s.auth(func(w http.ResponseWriter, r *http.Request) { s.list(w, r, s.Children[r.URL.Query().Get("seasonId")]) }))
	mux.HandleFunc("GET /Items/{id}/Images/Primary", s.auth(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("JPEG" + r.PathValue("id")))
	}))
	mux.HandleFunc("DELETE /Videos/ActiveEncodings", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if s.NoEncodings {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /Sessions/Playing/Stopped", s.auth(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	mux.HandleFunc("GET /Videos/{id}/stream", s.auth(s.video))
	mux.HandleFunc("GET /Videos/{id}/stream.ts", s.auth(s.transcode))
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.Mu.Lock()
		s.Requests = append(s.Requests, Request{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Range"), r.Header.Get("Authorization"), string(body)})
		down := s.Down
		s.Mu.Unlock()
		if down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		mux.ServeHTTP(w, r)
	}))
	return s
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct{ Username, Pw string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	s.Mu.Lock()
	defer s.Mu.Unlock()
	s.Logins++
	h := r.Header.Get("Authorization")
	for _, k := range []string{"Client=", "Device=", "DeviceId=", "Version="} {
		if !strings.Contains(h, k) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
	}
	if in.Username != User || in.Pw != Password {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	s.token = "tokentoken" + strconv.Itoa(s.Logins)
	reply(w, map[string]any{"AccessToken": s.token, "User": map[string]any{"Id": UserID}})
}

// Expire macht das aktuelle Token ungültig.
func (s *Server) Expire() {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	s.token = "abgelaufen"
}

// Set ändert den Zustand unter der Sperre.
func (s *Server) Set(f func()) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	f()
}

// Log liefert eine Kopie der aufgezeichneten Anfragen zu einem Pfadteil.
func (s *Server) Log(part string) []Request {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	var out []Request
	for _, r := range s.Requests {
		if strings.Contains(r.Path, part) {
			out = append(out, r)
		}
	}
	return out
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.Mu.Lock()
		ok := s.token != "" && r.Header.Get("Authorization") == `MediaBrowser Token="`+s.token+`"`
		s.Mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func (s *Server) list(w http.ResponseWriter, r *http.Request, items []map[string]any) {
	q := r.URL.Query()
	total := len(items)
	start, _ := strconv.Atoi(q.Get("startIndex"))
	items = items[min(start, total):]
	if l, err := strconv.Atoi(q.Get("limit")); err == nil && l < len(items) {
		items = items[:l]
	}
	reply(w, map[string]any{"Items": items, "TotalRecordCount": total, "StartIndex": start})
}

type cutter struct {
	http.ResponseWriter
	s     *Server
	r     *http.Request
	left  int64
	stall bool
}

func (c *cutter) Write(p []byte) (int, error) {
	if int64(len(p)) <= c.left {
		c.left -= int64(len(p))
		return c.ResponseWriter.Write(p)
	}
	_, _ = c.ResponseWriter.Write(p[:c.left])
	_ = http.NewResponseController(c.ResponseWriter).Flush()
	if c.stall {
		<-c.r.Context().Done()
	}
	panic(http.ErrAbortHandler)
}

func (s *Server) video(w http.ResponseWriter, r *http.Request) {
	s.Mu.Lock()
	size, ok := s.Sizes[r.PathValue("id")]
	mod, etag := s.Modified, s.ETag
	var out http.ResponseWriter = w
	switch {
	case r.Method == http.MethodHead:
	case len(s.CutAfter) > 0:
		out = &cutter{w, s, r, s.CutAfter[0], false}
		s.CutAfter = s.CutAfter[1:]
	case s.StallAfter > 0:
		out = &cutter{w, s, r, s.StallAfter, true}
		s.StallAfter = 0
	}
	s.Mu.Unlock()
	if !ok || r.URL.Query().Get("static") != "true" {
		http.NotFound(w, r)
		return
	}
	defer func() {
		if r.Context().Err() != nil {
			s.Cancelled <- struct{}{}
		}
		s.Ended <- struct{}{}
	}()
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.Header().Set("Content-Type", "video/x-matroska")
	http.ServeContent(out, r, "", mod, &Content{Size: size})
}

func (s *Server) transcode(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Accept-Ranges", "none")
	chunk := make([]byte, 188*20)
	for i := range chunk {
		if i%188 == 0 {
			chunk[i] = 0x47
		}
	}
	s.Mu.Lock()
	n := s.TSChunks
	s.Mu.Unlock()
	for i := 0; n == 0 || i < n; i++ {
		if _, err := w.Write(chunk); err != nil {
			break
		}
		_ = http.NewResponseController(w).Flush()
		if n == 0 {
			select {
			case <-r.Context().Done():
				s.Cancelled <- struct{}{}
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
}

// AddVideo legt ein Video unter parent an und liefert dessen Element.
func (s *Server) AddVideo(parent string, n int, typ, name, container, vcodec, acodec string, size int64) map[string]any {
	id := ID(n)
	it := map[string]any{
		"Id": id, "Name": name, "Type": typ, "RunTimeTicks": int64(36_000_000_000),
		"ImageTags": map[string]string{"Primary": "abc123"},
		"MediaSources": []map[string]any{{
			"Id": id, "Container": container, "Size": size, "Bitrate": 5_000_000, "RunTimeTicks": int64(36_000_000_000),
			"MediaStreams": []map[string]any{
				{"Type": "Video", "Codec": vcodec, "Index": 0, "Width": 1920, "Height": 1080, "BitDepth": 8},
				{"Type": "Audio", "Codec": acodec, "Index": 1, "Channels": 6, "SampleRate": 48000, "IsDefault": true},
			},
		}},
	}
	s.Items[id] = it
	s.Sizes[id] = size
	s.Children[parent] = append(s.Children[parent], it)
	return it
}

// AddFolder legt einen Ordner an. Ohne parent ist es eine Bibliothek.
func (s *Server) AddFolder(parent string, n int, typ, collection, name string) map[string]any {
	it := map[string]any{"Id": ID(n), "Name": name, "Type": typ, "CollectionType": collection, "IsFolder": true}
	s.Items[ID(n)] = it
	if parent == "" {
		s.Views = append(s.Views, it)
	} else {
		s.Children[parent] = append(s.Children[parent], it)
	}
	return it
}
