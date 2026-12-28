// Package library bildet Jellyfin auf den DLNA-Verzeichnisbaum ab.
//
// Eine Objekt-ID ist der Pfad ab der Wurzel, z. B. "tAAA/sBBB/nCCC/vDDD".
// Der Buchstabe gibt die Art an, danach folgt die Jellyfin-ID. Dadurch ist die
// parentID immer eindeutig, ohne dass der Proxy sich etwas merken muss.
package library

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tna76874/jellyfin-dlna/internal/jellyfin"
)

const (
	RootID   = "0"
	pageSize = 100
	maxDepth = 12

	kindMovies = 'm' // Filmbibliothek
	kindTV     = 't' // Serienbibliothek
	kindFolder = 'f' // gemischte Bibliothek, Ordner, Sammlung
	kindSeries = 's'
	kindSeason = 'n'
	kindVideo  = 'v'

	folderTypes = "Movie,Video,Episode,Series,Season,Folder,BoxSet"
)

// ErrNoObject bedeutet, dass die Objekt-ID nicht existiert.
var ErrNoObject = errors.New("Objekt nicht gefunden")

var segmentRe = regexp.MustCompile(`^[mtfsnv][0-9a-f]{32}$`)

// Node ist ein Eintrag im Verzeichnisbaum.
type Node struct {
	ID       string
	ParentID string
	Title    string
	Item     *jellyfin.Item // nil bei der Wurzel
}

// IsVideo meldet, ob der Eintrag abspielbar ist.
func (n Node) IsVideo() bool { return n.ID != RootID && kindOf(n.ID) == kindVideo }

func lastSegment(id string) string { return id[strings.LastIndexByte(id, '/')+1:] }
func kindOf(id string) byte        { return lastSegment(id)[0] }
func itemID(id string) string      { return lastSegment(id)[1:] }

func parentOf(id string) string {
	if id == RootID {
		return "-1"
	}
	if i := strings.LastIndexByte(id, '/'); i >= 0 {
		return id[:i]
	}
	return RootID
}

func validID(id string) bool {
	if id == RootID {
		return true
	}
	segs := strings.Split(id, "/")
	return len(segs) <= maxDepth && !slices.ContainsFunc(segs, func(s string) bool { return !segmentRe.MatchString(s) })
}

// Library ist der gecachte Zugriff auf Jellyfin.
type Library struct {
	jf    *jellyfin.Client
	cache *Cache
	name  string
}

// New erzeugt eine Library. name ist der Titel der Wurzel.
func New(jf *jellyfin.Client, name string, ttl time.Duration, maxItems int) *Library {
	c := NewCache(ttl, maxItems)
	c.Final = jellyfin.IsNotFound
	return &Library{jf: jf, cache: c, name: name}
}

// Item liefert ein einzelnes Element aus Cache oder Jellyfin.
func (l *Library) Item(ctx context.Context, id string) (*jellyfin.Item, error) {
	v, err := l.cache.Get(ctx, "i"+id, func(ctx context.Context) (any, int, error) {
		it, err := l.jf.Item(ctx, id)
		return it, 1, err
	})
	if err != nil {
		if jellyfin.IsNotFound(err) {
			return nil, ErrNoObject
		}
		return nil, err
	}
	return v.(*jellyfin.Item), nil
}

// Metadata liefert den Eintrag selbst (BrowseMetadata).
func (l *Library) Metadata(ctx context.Context, id string) (Node, error) {
	if !validID(id) {
		return Node{}, ErrNoObject
	}
	if id == RootID {
		return Node{ID: RootID, ParentID: "-1", Title: l.name}, nil
	}
	it, err := l.Item(ctx, itemID(id))
	if err != nil {
		return Node{}, err
	}
	return Node{ID: id, ParentID: parentOf(id), Title: title(it), Item: it}, nil
}

// Children liefert count Einträge ab start (count 0 = alle) und die
// Gesamtzahl.
func (l *Library) Children(ctx context.Context, id string, start, count int) ([]Node, int, error) {
	if !validID(id) || (id != RootID && kindOf(id) == kindVideo) {
		return nil, 0, ErrNoObject
	}
	items, total, err := l.children(ctx, id, start, count)
	if err != nil {
		if jellyfin.IsNotFound(err) {
			err = ErrNoObject
		}
		return nil, 0, err
	}
	nodes := make([]Node, 0, len(items))
	for i := range items {
		it := &items[i]
		seg := string(kindFor(it)) + strings.ToLower(strings.ReplaceAll(it.ID, "-", ""))
		if !segmentRe.MatchString(seg) {
			return nil, 0, fmt.Errorf("unerwartete Element-ID von Jellyfin")
		}
		child := seg
		if id != RootID {
			child = id + "/" + seg
		}
		nodes = append(nodes, Node{ID: child, ParentID: id, Title: title(it), Item: it})
	}
	return nodes, total, nil
}

func (l *Library) children(ctx context.Context, id string, start, count int) ([]jellyfin.Item, int, error) {
	if id == RootID {
		return l.whole(ctx, "root", start, count, l.views)
	}
	jid := itemID(id)
	switch kindOf(id) {
	case kindMovies:
		return l.paged(ctx, jid, "Movie", true, start, count)
	case kindTV:
		return l.paged(ctx, jid, "Series", true, start, count)
	case kindSeries:
		return l.whole(ctx, "s"+jid, start, count, func(ctx context.Context) ([]jellyfin.Item, error) {
			p, err := l.jf.Seasons(ctx, jid)
			sortByIndex(p.Items)
			return p.Items, err
		})
	case kindSeason:
		return l.whole(ctx, "n"+jid, start, count, func(ctx context.Context) ([]jellyfin.Item, error) {
			return l.episodes(ctx, id, jid)
		})
	default:
		return l.paged(ctx, jid, folderTypes, false, start, count)
	}
}

func (l *Library) views(ctx context.Context) ([]jellyfin.Item, error) {
	p, err := l.jf.Views(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(p.Items, func(it jellyfin.Item) bool {
		switch strings.ToLower(it.CollectionType) {
		case "movies", "tvshows", "homevideos", "boxsets", "folders", "trailers", "unknown", "":
			return false
		}
		return true // Musik, Fotos, Bücher, Live-TV
	}), nil
}

func (l *Library) episodes(ctx context.Context, id, seasonID string) ([]jellyfin.Item, error) {
	// Die Serie steht normalerweise im Pfad. In gemischten Ordnern kann sie
	// fehlen, dann liefert sie das Staffel-Element.
	series := ""
	if p := parentOf(id); p != RootID && kindOf(p) == kindSeries {
		series = itemID(p)
	} else {
		it, err := l.jf.Item(ctx, seasonID)
		if err != nil {
			return nil, err
		}
		series = it.SeriesID
	}
	var all []jellyfin.Item
	for {
		p, err := l.jf.Episodes(ctx, series, seasonID, len(all), pageSize)
		if err != nil {
			return nil, err
		}
		all = append(all, p.Items...)
		if len(p.Items) == 0 || len(all) >= p.TotalRecordCount {
			break
		}
	}
	sortByIndex(all)
	return all, nil
}

// sortByIndex sortiert nach Staffel und Nummer. Specials (Staffel 0) und
// Einträge ohne Nummer stehen am Ende.
func sortByIndex(items []jellyfin.Item) {
	key := func(p *int) int {
		if p == nil {
			return 1 << 30
		}
		return *p
	}
	special := func(p *int) int {
		if p != nil && *p == 0 {
			return 1 << 29
		}
		return key(p)
	}
	slices.SortStableFunc(items, func(a, b jellyfin.Item) int {
		if a.Type == "Season" {
			return cmp.Compare(special(a.IndexNumber), special(b.IndexNumber))
		}
		return cmp.Or(
			cmp.Compare(special(a.ParentIndexNumber), special(b.ParentIndexNumber)),
			cmp.Compare(key(a.IndexNumber), key(b.IndexNumber)))
	})
}

// whole cacht kurze Listen vollständig.
func (l *Library) whole(ctx context.Context, key string, start, count int, fetch func(context.Context) ([]jellyfin.Item, error)) ([]jellyfin.Item, int, error) {
	v, err := l.cache.Get(ctx, key, func(ctx context.Context) (any, int, error) {
		items, err := fetch(ctx)
		return items, len(items), err
	})
	if err != nil {
		return nil, 0, err
	}
	items := v.([]jellyfin.Item)
	lo := min(start, len(items))
	hi := len(items)
	if count > 0 && count < hi-lo {
		hi = lo + count
	}
	return items[lo:hi], len(items), nil
}

// paged lädt nur die Seiten, die der TV gerade braucht.
func (l *Library) paged(ctx context.Context, parent, types string, recursive bool, start, count int) ([]jellyfin.Item, int, error) {
	var out []jellyfin.Item
	for pos := start; ; {
		first := pos / pageSize * pageSize
		v, err := l.cache.Get(ctx, fmt.Sprintf("p%s:%s:%d", parent, types, first), func(ctx context.Context) (any, int, error) {
			p, err := l.jf.Items(ctx, parent, types, recursive, first, pageSize)
			return p, len(p.Items), err
		})
		if err != nil {
			return nil, 0, err
		}
		p := v.(jellyfin.Page)
		items := p.Items[min(pos-first, len(p.Items)):]
		if count > 0 && len(items) > count-len(out) {
			items = items[:count-len(out)]
		}
		out = append(out, items...)
		pos += len(items)
		if len(items) == 0 || pos >= p.TotalRecordCount || (count > 0 && len(out) >= count) || pos != first+pageSize {
			return out, p.TotalRecordCount, nil
		}
	}
}

func kindFor(it *jellyfin.Item) byte {
	switch it.Type {
	case "CollectionFolder", "UserView":
		switch strings.ToLower(it.CollectionType) {
		case "movies":
			return kindMovies
		case "tvshows":
			return kindTV
		}
		return kindFolder
	case "Series":
		return kindSeries
	case "Season":
		return kindSeason
	case "Movie", "Episode", "Video", "Trailer":
		return kindVideo
	}
	if it.IsFolder {
		return kindFolder
	}
	return kindVideo
}

func title(it *jellyfin.Item) string {
	name := it.Name
	if name == "" {
		name = "Ohne Titel"
	}
	if it.Type == "Episode" && it.IndexNumber != nil {
		season := 1
		if it.ParentIndexNumber != nil {
			season = *it.ParentIndexNumber
		}
		num := fmt.Sprintf("S%02dE%02d", season, *it.IndexNumber)
		if it.IndexNumberEnd != nil && *it.IndexNumberEnd > *it.IndexNumber {
			num += fmt.Sprintf("-E%02d", *it.IndexNumberEnd)
		}
		return num + " - " + name
	}
	if it.Type == "Movie" && it.ProductionYear > 0 {
		return fmt.Sprintf("%s (%d)", name, it.ProductionYear)
	}
	return name
}
