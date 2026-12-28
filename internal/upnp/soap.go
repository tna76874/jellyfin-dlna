// Package upnp enthält Gerätebeschreibung, SOAP und DIDL-Lite.
package upnp

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// Fehlercodes nach UPnP Device Architecture und ContentDirectory:1.
const (
	ErrInvalidAction = 401
	ErrInvalidArgs   = 402
	ErrActionFailed  = 501
	ErrNoSuchObject  = 701
	ErrNoConnection  = 706
)

var faultText = map[int]string{
	ErrInvalidAction: "Invalid Action",
	ErrInvalidArgs:   "Invalid Args",
	ErrActionFailed:  "Action Failed",
	ErrNoSuchObject:  "No such object",
	ErrNoConnection:  "Invalid connection reference",
}

// Action ist ein eingehender SOAP-Aufruf.
type Action struct {
	Name string
	Args map[string]string
}

// Arg ist ein Ausgabewert. Die Reihenfolge ist in UPnP vorgeschrieben.
type Arg struct{ Name, Value string }

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

// Escape maskiert Text für XML und entfernt Zeichen, die dort verboten sind.
func Escape(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case r < 0x20 || r == utf8.RuneError || r == 0xFFFE || r == 0xFFFF:
			return -1
		}
		return r
	}, s)
	return escaper.Replace(s)
}

// ParseAction liest den Aufruf aus einem SOAP-Umschlag.
func ParseAction(r io.Reader) (Action, error) {
	d := xml.NewDecoder(r)
	// Falsch deklarierte Zeichensätze (z. B. "utf8") wie UTF-8 behandeln.
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	a := Action{Args: map[string]string{}}
	inBody := false
	for {
		t, err := d.Token()
		if err != nil {
			return a, fmt.Errorf("SOAP: %w", err)
		}
		el, ok := t.(xml.StartElement)
		if !ok {
			continue
		}
		if !inBody {
			inBody = el.Name.Local == "Body"
			continue
		}
		a.Name = el.Name.Local
		break
	}
	for {
		t, err := d.Token()
		if err != nil {
			return a, fmt.Errorf("SOAP: %w", err)
		}
		switch el := t.(type) {
		case xml.StartElement:
			var v string
			if err := d.DecodeElement(&v, &el); err != nil {
				return a, fmt.Errorf("SOAP: %w", err)
			}
			if len(a.Args) > 32 {
				return a, errors.New("SOAP: zu viele Argumente")
			}
			a.Args[el.Name.Local] = v
		case xml.EndElement:
			return a, nil
		}
	}
}

const envelope = `<?xml version="1.0" encoding="utf-8"?>` + "\n" +
	`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body>%s</s:Body></s:Envelope>`

// Response baut die Antwort auf einen erfolgreichen Aufruf.
func Response(service, action string, args []Arg) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<u:%sResponse xmlns:u="%s">`, action, service)
	for _, a := range args {
		fmt.Fprintf(&b, "<%s>%s</%s>", a.Name, Escape(a.Value), a.Name)
	}
	fmt.Fprintf(&b, "</u:%sResponse>", action)
	return fmt.Sprintf(envelope, b.String())
}

// Fault baut einen SOAP-Fehler.
func Fault(code int) string {
	return fmt.Sprintf(envelope, fmt.Sprintf(`<s:Fault><faultcode>s:Client</faultcode><faultstring>UPnPError</faultstring><detail><UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>%d</errorCode><errorDescription>%s</errorDescription></UPnPError></detail></s:Fault>`, code, faultText[code]))
}
