package upnp

import (
	"fmt"
	"strings"
	"time"

	"github.com/tna76874/jellyfin-dlna/internal/jellyfin"
	"github.com/tna76874/jellyfin-dlna/internal/library"
	"github.com/tna76874/jellyfin-dlna/internal/stream"
)

const (
	didlOpen  = `<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" xmlns:dlna="urn:schemas-dlna-org:metadata-1-0/">`
	didlClose = `</DIDL-Lite>`
)

// DIDL beschreibt nodes. base ist die Adresse des Proxys ohne Schrägstrich.
func DIDL(nodes []library.Node, base string, p stream.Profile) string {
	var b strings.Builder
	b.WriteString(didlOpen)
	for _, n := range nodes {
		if n.IsVideo() {
			writeItem(&b, n, base, p)
		} else {
			writeContainer(&b, n, base)
		}
	}
	b.WriteString(didlClose)
	return b.String()
}

func writeContainer(b *strings.Builder, n library.Node, base string) {
	class := "object.container.storageFolder"
	if n.ID == library.RootID {
		class = "object.container"
	}
	fmt.Fprintf(b, `<container id="%s" parentID="%s" restricted="1" searchable="0"><dc:title>%s</dc:title>`,
		Escape(n.ID), Escape(n.ParentID), Escape(n.Title))
	writeArt(b, n.Item, base)
	fmt.Fprintf(b, `<upnp:class>%s</upnp:class></container>`, class)
}

func writeItem(b *strings.Builder, n library.Node, base string, p stream.Profile) {
	r := p.Resource(n.Item)
	fmt.Fprintf(b, `<item id="%s" parentID="%s" restricted="1"><dc:title>%s</dc:title>`,
		Escape(n.ID), Escape(n.ParentID), Escape(n.Title))
	if d := n.Item.PremiereDate; len(d) >= 10 && !strings.HasPrefix(d, "0001") {
		fmt.Fprintf(b, `<dc:date>%s</dc:date>`, Escape(d[:10]))
	}
	writeArt(b, n.Item, base)
	class := "object.item.videoItem"
	if n.Item.Type == "Movie" {
		class = "object.item.videoItem.movie"
	}
	fmt.Fprintf(b, `<upnp:class>%s</upnp:class><res protocolInfo="http-get:*:%s:%s"`, class, r.Mime, r.Features())
	if r.Size > 0 {
		fmt.Fprintf(b, ` size="%d"`, r.Size)
	}
	if r.Ticks > 0 {
		fmt.Fprintf(b, ` duration="%s"`, duration(r.Ticks))
	}
	if r.Bitrate > 0 {
		fmt.Fprintf(b, ` bitrate="%d"`, r.Bitrate/8) // laut UPnP in Byte/s
	}
	if r.Width > 0 && r.Height > 0 {
		fmt.Fprintf(b, ` resolution="%dx%d"`, r.Width, r.Height)
	}
	if r.Channels > 0 {
		fmt.Fprintf(b, ` nrAudioChannels="%d"`, r.Channels)
	}
	if r.SampleRate > 0 {
		fmt.Fprintf(b, ` sampleFrequency="%d"`, r.SampleRate)
	}
	fmt.Fprintf(b, `>%s/media/%s/%s</res></item>`, Escape(base), itemID(n), r.File)
}

// itemID nimmt die bereits geprüfte ID aus dem Objektpfad.
func itemID(n library.Node) string { return n.ID[len(n.ID)-32:] }

func writeArt(b *strings.Builder, it *jellyfin.Item, base string) {
	if it == nil {
		return
	}
	id, tag := it.ID, it.ImageTags["Primary"]
	if tag == "" {
		id, tag = it.SeriesID, it.SeriesPrimaryImageTag
	}
	if id == "" || tag == "" {
		return
	}
	id = strings.ToLower(strings.ReplaceAll(id, "-", ""))
	fmt.Fprintf(b, `<upnp:albumArtURI dlna:profileID="JPEG_SM">%s/art/%s/%s.jpg</upnp:albumArtURI>`, Escape(base), Escape(id), Escape(tag))
}

// duration formatiert Ticks (100 ns) als H:MM:SS.mmm.
func duration(ticks int64) string {
	d := time.Duration(ticks) * 100
	return fmt.Sprintf("%d:%02d:%02d.%03d", int64(d.Hours()), int64(d.Minutes())%60, int64(d.Seconds())%60, d.Milliseconds()%1000)
}
