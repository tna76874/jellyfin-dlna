package upnp

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestEscapeRoundTrip(t *testing.T) {
	for in, want := range map[string]string{
		`Käse & <Brot> "ß" 'x' €😀`: `Käse & <Brot> "ß" 'x' €😀`,
		"a\x00b\x0bc\xffd\ne":      "abcd e",
		"&amp;":                    "&amp;",
	} {
		// Zweifach maskiert wie DIDL-Lite im SOAP-Umschlag.
		var outer, inner struct {
			V string `xml:",chardata"`
		}
		if err := xml.Unmarshal([]byte("<a>"+Escape("<b>"+Escape(in)+"</b>")+"</a>"), &outer); err != nil {
			t.Fatal(err)
		}
		if err := xml.Unmarshal([]byte(outer.V), &inner); err != nil {
			t.Fatal(err)
		}
		if inner.V != want {
			t.Errorf("%q wird %q", in, inner.V)
		}
	}
}

func TestParseAction(t *testing.T) {
	a, err := ParseAction(strings.NewReader(`<?xml version="1.0" encoding="utf8"?><e:Envelope xmlns:e="x"><e:Header><q/></e:Header><e:Body><u:Browse xmlns:u="y"><ObjectID>a&amp;b</ObjectID><Filter/></u:Browse></e:Body></e:Envelope>`))
	if err != nil || a.Name != "Browse" || a.Args["ObjectID"] != "a&b" {
		t.Errorf("%+v %v", a, err)
	}
	for _, s := range []string{"", "<a>", "<Envelope><Body/></Envelope>", "<Envelope><Body><X><y>"} {
		if _, err := ParseAction(strings.NewReader(s)); err == nil {
			t.Errorf("%q akzeptiert", s)
		}
	}
}
