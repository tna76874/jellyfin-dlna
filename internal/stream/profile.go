// Package stream liefert Videos an den TV: Originale mit Byte-Suche und
// Wiederaufnahme, Transcodes als fortlaufenden MPEG-TS-Strom.
package stream

import (
	"slices"
	"strings"

	"github.com/tna76874/jellyfin-dlna/internal/config"
	"github.com/tna76874/jellyfin-dlna/internal/jellyfin"
)

// Profile beschreibt, was der TV direkt abspielen kann.
type Profile struct {
	Mode           string
	Containers     []string
	VideoCodecs    []string
	AudioCodecs    []string
	MaxBitrate     int64 // Bit/s
	MaxHeight      int
	TranscodeAudio string
}

// ProfileFrom übernimmt die Einstellungen.
func ProfileFrom(c config.Config) Profile {
	return Profile{
		Mode: c.Mode, Containers: c.AllowedContainers, VideoCodecs: c.AllowedVideoCodecs,
		AudioCodecs: c.AllowedAudioCodecs, MaxBitrate: int64(c.MaxBitrateKbps) * 1000,
		MaxHeight: c.MaxHeight, TranscodeAudio: c.TranscodeAudioCodec,
	}
}

type container struct{ ext, mime string }

var containers = map[string]container{
	"mkv":      {"mkv", "video/x-matroska"},
	"matroska": {"mkv", "video/x-matroska"},
	"webm":     {"webm", "video/webm"},
	"mp4":      {"mp4", "video/mp4"},
	"m4v":      {"mp4", "video/mp4"},
	"mov":      {"mov", "video/quicktime"},
	"ts":       {"ts", "video/mpeg"},
	"mpegts":   {"ts", "video/mpeg"},
	"m2ts":     {"m2ts", "video/vnd.dlna.mpeg-tts"},
	"mts":      {"m2ts", "video/vnd.dlna.mpeg-tts"},
	"mpeg":     {"mpg", "video/mpeg"},
	"mpg":      {"mpg", "video/mpeg"},
	"vob":      {"mpg", "video/mpeg"},
	"avi":      {"avi", "video/x-msvideo"},
	"wmv":      {"wmv", "video/x-ms-wmv"},
	"asf":      {"wmv", "video/x-ms-wmv"},
	"flv":      {"flv", "video/x-flv"},
}

// containerOf löst auch Listen wie "mov,mp4,m4a,3gp" auf. mp4 geht vor.
func containerOf(s string) container {
	names := strings.Split(strings.ToLower(s), ",")
	if slices.Contains(names, "mp4") {
		return containers["mp4"]
	}
	for _, n := range names {
		if c, ok := containers[strings.TrimSpace(n)]; ok {
			return c
		}
	}
	return container{"bin", "video/mpeg"}
}

// Resource beschreibt die eine URL, die der TV für ein Video bekommt.
type Resource struct {
	Transcode  bool
	File       string // "direct.mkv" oder "transcode.ts"
	Mime       string
	SourceID   string
	Size       int64
	Bitrate    int64 // Bit/s
	Ticks      int64
	Width      int
	Height     int
	Channels   int
	SampleRate int
}

// Features ist der Inhalt von contentFeatures.dlna.org und des vierten
// Feldes von protocolInfo.
func (r Resource) Features() string {
	if r.Transcode {
		return "DLNA.ORG_OP=00;DLNA.ORG_CI=1;DLNA.ORG_FLAGS=01700000000000000000000000000000"
	}
	return "DLNA.ORG_OP=01;DLNA.ORG_CI=0;DLNA.ORG_FLAGS=01700000000000000000000000000000"
}

// Resource wählt Original oder Transcode.
func (p Profile) Resource(it *jellyfin.Item) Resource {
	var src jellyfin.MediaSource
	if len(it.MediaSources) > 0 {
		src = it.MediaSources[0]
	}
	r := Resource{SourceID: src.ID, Ticks: max(src.RunTimeTicks, it.RunTimeTicks)}
	if p.Mode == config.ModeTranscode || (p.Mode == config.ModeAuto && !p.Fits(src)) {
		r.Transcode, r.File, r.Mime = true, "transcode.ts", "video/mpeg"
		return r
	}
	c := containerOf(src.Container)
	r.File, r.Mime, r.Size, r.Bitrate = "direct."+c.ext, c.mime, src.Size, bitrate(src)
	if v := videoOf(src); v != nil {
		r.Width, r.Height = v.Width, v.Height
	}
	if a := audioOf(src); a != nil {
		r.Channels, r.SampleRate = a.Channels, a.SampleRate
	}
	return r
}

// Fits prüft, ob der TV die Originaldatei abspielen kann. Unbekannte Angaben
// gelten als unpassend.
func (p Profile) Fits(s jellyfin.MediaSource) bool {
	if !slices.ContainsFunc(p.Containers, func(a string) bool {
		c, ok := containers[a]
		return ok && c == containerOf(s.Container)
	}) {
		return false
	}
	v := videoOf(s)
	if v == nil || !slices.Contains(p.VideoCodecs, strings.ToLower(v.Codec)) || v.Height > p.MaxHeight {
		return false
	}
	// 10-Bit-H.264 kann praktisch kein Fernseher, auch wenn er H.264 kann.
	if strings.EqualFold(v.Codec, "h264") && v.BitDepth > 8 {
		return false
	}
	if a := audioOf(s); a != nil && !slices.Contains(p.AudioCodecs, strings.ToLower(a.Codec)) {
		return false
	}
	return bitrate(s) <= p.MaxBitrate
}

func bitrate(s jellyfin.MediaSource) int64 {
	if s.Bitrate > 0 {
		return s.Bitrate
	}
	if secs := s.RunTimeTicks / 10_000_000; secs > 0 {
		return s.Size / secs * 8
	}
	return 0
}

func videoOf(s jellyfin.MediaSource) *jellyfin.MediaStream {
	for i := range s.MediaStreams {
		if s.MediaStreams[i].Type == "Video" {
			return &s.MediaStreams[i]
		}
	}
	return nil
}

// audioOf liefert die Tonspur, die standardmäßig abgespielt wird.
func audioOf(s jellyfin.MediaSource) *jellyfin.MediaStream {
	var first *jellyfin.MediaStream
	for i := range s.MediaStreams {
		a := &s.MediaStreams[i]
		if a.Type != "Audio" {
			continue
		}
		if s.DefaultAudioStreamIndex != nil && a.Index == *s.DefaultAudioStreamIndex {
			return a
		}
		if first == nil || (a.IsDefault && !first.IsDefault) {
			first = a
		}
	}
	return first
}
