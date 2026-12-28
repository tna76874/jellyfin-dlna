package ssdp

import (
	"bufio"
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/tna76874/jellyfin-dlna/internal/netif"
)

const loc = "http://192.168.1.2:8097/device.xml"

func search(st string) []byte {
	return []byte("M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 1\r\nST: " + st + "\r\n\r\n")
}

func TestRespond(t *testing.T) {
	s := &Server{UUID: "abc", Location: loc, Banner: "x"}
	for st, want := range map[string]int{
		"ssdp:all": 5, TypeRoot: 1, "uuid:abc": 1, TypeMediaServer: 1, TypeContentDirectory: 1, TypeConnectionManager: 1,
		"uuid:anders": 0, "urn:schemas-upnp-org:device:MediaRenderer:1": 0, "": 0,
	} {
		got, _ := s.Respond(search(st))
		if len(got) != want {
			t.Errorf("%q: %d Antworten, erwartet %d", st, len(got), want)
		}
		for _, b := range got {
			r, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(b)), nil)
			if err != nil {
				t.Fatal(err)
			}
			if r.Header.Get("Location") != loc || !strings.HasPrefix(r.Header.Get("Usn"), "uuid:abc") || (st != "ssdp:all" && r.Header.Get("St") != st) {
				t.Errorf("%q: %v", st, r.Header)
			}
		}
	}
	for _, m := range []string{"", "NOTIFY * HTTP/1.1\r\n\r\n", "M-SEARCH * HTTP/1.1\r\nST: ssdp:all\r\n\r\n", "M-SEARCH \x00"} {
		if got, _ := s.Respond([]byte(m)); got != nil {
			t.Errorf("%q beantwortet", m)
		}
	}
	noBlank := bytes.TrimSuffix(search("ssdp:all"), []byte("\r\n"))
	if got, _ := s.Respond(noBlank); len(got) != 5 {
		t.Error("fehlende Leerzeile nicht toleriert")
	}
	if _, mx := s.Respond([]byte("M-SEARCH * HTTP/1.1\r\nMAN: \"ssdp:discover\"\r\nMX: 9999\r\nST: ssdp:all\r\n\r\n")); mx > 2*time.Second {
		t.Errorf("MX nicht begrenzt: %v", mx)
	}
}

// TestMulticast sucht den Server über echtes Multicast auf einem Interface
// dieses Rechners.
func TestMulticast(t *testing.T) {
	lan, err := netif.Find("")
	if err != nil {
		t.Skip("kein LAN-Interface:", err)
	}
	s := &Server{LAN: lan, UUID: "abc-multicast", Location: loc, Banner: "x", Log: slog.New(slog.DiscardHandler)}
	c, err := s.sender(context.Background())
	if err != nil {
		t.Skip("kein Multicast möglich:", err)
	}
	defer c.Close()
	listener, err := net.ListenMulticastUDP("udp4", lan.Interface, group)
	if err != nil {
		t.Skip("kein Multicast möglich:", err)
	}
	defer listener.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()

	expect := func(c net.PacketConn, parts ...string) {
		t.Helper()
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 4096)
		for {
			n, from, err := c.ReadFrom(buf)
			if err != nil {
				t.Fatalf("%v nicht empfangen: %v", parts, err)
			}
			ok := true
			for _, p := range append(parts, "abc-multicast") {
				ok = ok && strings.Contains(string(buf[:n]), p)
			}
			if ok {
				if ip := netip.MustParseAddrPort(from.String()).Addr(); ip != lan.Addr() {
					t.Errorf("Absender %s statt %s", ip, lan.Addr())
				}
				return
			}
		}
	}
	expect(listener, "NOTIFY", "ssdp:alive", loc)
	if _, err := c.WriteTo(search(TypeMediaServer), group); err != nil {
		t.Fatal(err)
	}
	expect(c, "200 OK", "ST: "+TypeMediaServer, loc)
	cancel()
	expect(listener, "NOTIFY", "ssdp:byebye")
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestRejoin(t *testing.T) {
	lan, err := netif.Find("")
	if err != nil {
		t.Skip("kein LAN-Interface:", err)
	}
	s := &Server{LAN: lan}
	send, err := s.sender(context.Background())
	if err != nil {
		t.Skip("kein Multicast möglich:", err)
	}
	defer send.Close()
	recv, err := net.ListenMulticastUDP("udp4", lan.Interface, group)
	if err != nil {
		t.Skip("kein Multicast möglich:", err)
	}
	defer recv.Close()
	for i := range 3 {
		if err := rejoin(recv, lan.Interface.Index); err != nil {
			t.Fatal(err)
		}
		want := "rejoin-test-" + string(rune('a'+i))
		if _, err := send.WriteTo([]byte(want), group); err != nil {
			t.Fatal(err)
		}
		_ = recv.SetReadDeadline(time.Now().Add(5 * time.Second))
		for buf := make([]byte, 4096); ; {
			n, _, err := recv.ReadFrom(buf)
			if err != nil {
				t.Fatal("nach Neuanmeldung kein Empfang:", err)
			}
			if string(buf[:n]) == want {
				break
			}
		}
	}
}
