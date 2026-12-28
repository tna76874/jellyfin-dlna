package stream

import (
	"testing"

	"github.com/tna76874/jellyfin-dlna/internal/config"
	"github.com/tna76874/jellyfin-dlna/internal/jellyfin"
)

func TestResourceSelection(t *testing.T) {
	src := func(change func(*jellyfin.MediaSource)) *jellyfin.Item {
		s := jellyfin.MediaSource{ID: "x", Container: "mkv", Size: 9, Bitrate: 8_000_000, MediaStreams: []jellyfin.MediaStream{
			{Type: "Video", Codec: "h264", Height: 1080, BitDepth: 8},
			{Type: "Audio", Codec: "dts", Index: 1},
			{Type: "Audio", Codec: "ac3", Index: 2, IsDefault: true},
		}}
		change(&s)
		return &jellyfin.Item{MediaSources: []jellyfin.MediaSource{s}}
	}
	one := 1
	for name, c := range map[string]struct {
		transcode bool
		change    func(*jellyfin.MediaSource)
	}{
		"passt":           {false, func(*jellyfin.MediaSource) {}},
		"mp4-Liste":       {false, func(s *jellyfin.MediaSource) { s.Container = "mov,mp4,m4a" }},
		"Container fremd": {true, func(s *jellyfin.MediaSource) { s.Container = "avi" }},
		"Container leer":  {true, func(s *jellyfin.MediaSource) { s.Container = "" }},
		"Video fremd":     {true, func(s *jellyfin.MediaSource) { s.MediaStreams[0].Codec = "av1" }},
		"H.264 10 Bit":    {true, func(s *jellyfin.MediaSource) { s.MediaStreams[0].BitDepth = 10 }},
		"HEVC 10 Bit": {false, func(s *jellyfin.MediaSource) {
			s.MediaStreams[0].Codec, s.MediaStreams[0].BitDepth = "hevc", 10
		}},
		"4K":                {true, func(s *jellyfin.MediaSource) { s.MediaStreams[0].Height = 2160 }},
		"Standardton fremd": {true, func(s *jellyfin.MediaSource) { s.DefaultAudioStreamIndex = &one }},
		"Bitrate zu hoch":   {true, func(s *jellyfin.MediaSource) { s.Bitrate = 10_000_001 }},
		"Bitrate berechnet": {true, func(s *jellyfin.MediaSource) { s.Bitrate, s.Size, s.RunTimeTicks = 0, 20<<30, 36_000_000_000 }},
		"ohne Spuren":       {true, func(s *jellyfin.MediaSource) { s.MediaStreams = nil }},
	} {
		p := ProfileFrom(config.Default())
		if got := p.Resource(src(c.change)); got.Transcode != c.transcode {
			t.Errorf("auto, %s: Transcode = %v", name, got.Transcode)
		}
		p.Mode = config.ModeDirect
		if p.Resource(src(c.change)).Transcode {
			t.Errorf("direct, %s: transcodiert", name)
		}
		p.Mode = config.ModeTranscode
		if r := p.Resource(src(c.change)); !r.Transcode || r.Size != 0 {
			t.Errorf("transcode, %s: %+v", name, r)
		}
	}
}

func TestParseContentRange(t *testing.T) {
	if a, b, n, err := parseContentRange("bytes 4294967296-5000000000/6000000000"); err != nil || a != 1<<32 || b != 5000000000 || n != 6000000000 {
		t.Error(a, b, n, err)
	}
	for _, s := range []string{"", "bytes */5", "bytes 1-2/*", "bytes 5-1/9", "bytes 0-9/9", "bytes -1-2/9"} {
		if _, _, _, err := parseContentRange(s); err == nil {
			t.Errorf("%q akzeptiert", s)
		}
	}
}
