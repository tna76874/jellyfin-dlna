package jellyfin

import (
	"context"
	"net/url"
	"strconv"
)

// Item enthält nur die Felder, die der Proxy braucht.
type Item struct {
	ID                    string `json:"Id"`
	Name                  string
	Type                  string
	CollectionType        string
	IsFolder              bool
	IndexNumber           *int
	IndexNumberEnd        *int
	ParentIndexNumber     *int
	ProductionYear        int
	PremiereDate          string
	RunTimeTicks          int64
	SeriesID              string `json:"SeriesId"`
	SeriesName            string
	ImageTags             map[string]string
	SeriesPrimaryImageTag string
	MediaSources          []MediaSource
}

// MediaSource beschreibt eine Datei.
type MediaSource struct {
	ID                      string `json:"Id"`
	Container               string
	Size                    int64
	Bitrate                 int64
	RunTimeTicks            int64
	DefaultAudioStreamIndex *int
	MediaStreams            []MediaStream
}

// MediaStream beschreibt eine Bild- oder Tonspur.
type MediaStream struct {
	Type       string
	Codec      string
	Index      int
	Width      int
	Height     int
	BitDepth   int
	Channels   int
	SampleRate int
	IsDefault  bool
}

// Page ist ein Ausschnitt einer Liste.
type Page struct {
	Items            []Item
	TotalRecordCount int
}

func paging(q url.Values, start, limit int) url.Values {
	q.Set("startIndex", strconv.Itoa(start))
	q.Set("limit", strconv.Itoa(limit))
	q.Set("enableUserData", "false")
	q.Set("enableImageTypes", "Primary")
	return q
}

// Views liefert die Bibliotheken des Benutzers.
func (c *Client) Views(ctx context.Context) (Page, error) {
	var p Page
	return p, c.getJSON(ctx, "Bibliotheken", "/UserViews", nil, &p)
}

// Items liefert Kinder von parentID. types ist eine Liste wie "Movie,Series".
func (c *Client) Items(ctx context.Context, parentID, types string, recursive bool, start, limit int) (Page, error) {
	q := paging(url.Values{
		"parentId":         {parentID},
		"includeItemTypes": {types},
		"recursive":        {strconv.FormatBool(recursive)},
		"sortBy":           {"SortName"},
		"sortOrder":        {"Ascending"},
		"fields":           {"MediaSources"},
		"isMissing":        {"false"},
	}, start, limit)
	if recursive {
		q.Set("collapseBoxSetItems", "false")
	}
	var p Page
	return p, c.getJSON(ctx, "Inhalte", "/Items", q, &p)
}

// Item liefert ein einzelnes Element.
func (c *Client) Item(ctx context.Context, id string) (*Item, error) {
	var it Item
	if err := c.getJSON(ctx, "Element", "/Items/"+url.PathEscape(id), nil, &it); err != nil {
		return nil, err
	}
	return &it, nil
}

// Seasons liefert die Staffeln einer Serie.
func (c *Client) Seasons(ctx context.Context, seriesID string) (Page, error) {
	var p Page
	return p, c.getJSON(ctx, "Staffeln", "/Shows/"+url.PathEscape(seriesID)+"/Seasons",
		url.Values{"isMissing": {"false"}, "enableUserData": {"false"}}, &p)
}

// Episodes liefert Folgen einer Staffel.
func (c *Client) Episodes(ctx context.Context, seriesID, seasonID string, start, limit int) (Page, error) {
	q := paging(url.Values{"seasonId": {seasonID}, "isMissing": {"false"}, "fields": {"MediaSources"}}, start, limit)
	var p Page
	return p, c.getJSON(ctx, "Folgen", "/Shows/"+url.PathEscape(seriesID)+"/Episodes", q, &p)
}
