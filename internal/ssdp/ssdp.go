// Package ssdp macht den MediaServer im LAN per Multicast bekannt.
package ssdp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tna76874/jellyfin-dlna/internal/netif"
)

const (
	maxAge         = 1800
	notifyInterval = 2 * time.Minute

	TypeRoot              = "upnp:rootdevice"
	TypeMediaServer       = "urn:schemas-upnp-org:device:MediaServer:1"
	TypeContentDirectory  = "urn:schemas-upnp-org:service:ContentDirectory:1"
	TypeConnectionManager = "urn:schemas-upnp-org:service:ConnectionManager:1"
)

var group = &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}

// Server beantwortet Suchanfragen und sendet Ankündigungen.
type Server struct {
	LAN      netif.LAN
	UUID     string // ohne "uuid:"
	Location string
	Banner   string // SERVER-Header
	Log      *slog.Logger
}

type target struct{ typ, usn string }

func (s *Server) targets() []target {
	u := "uuid:" + s.UUID
	return []target{
		{TypeRoot, u + "::" + TypeRoot},
		{u, u},
		{TypeMediaServer, u + "::" + TypeMediaServer},
		{TypeContentDirectory, u + "::" + TypeContentDirectory},
		{TypeConnectionManager, u + "::" + TypeConnectionManager},
	}
}

// Run arbeitet, bis ctx endet, und meldet sich dann mit byebye ab.
func (s *Server) Run(ctx context.Context) error {
	recv, err := net.ListenMulticastUDP("udp4", s.LAN.Interface, group)
	if err != nil {
		return fmt.Errorf("SSDP-Port 1900: %w", err)
	}
	defer recv.Close()
	_ = recv.SetReadBuffer(256 << 10)
	send, err := s.sender(ctx)
	if err != nil {
		return err
	}
	defer send.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { recv.Close() })
	defer stop()

	var wg sync.WaitGroup
	wg.Go(func() { s.announce(ctx, recv, send) })
	err = s.serve(ctx, recv, send)
	cancel()
	wg.Wait()
	for range 2 {
		s.notify(send, "ssdp:byebye")
	}
	return err
}

// sender öffnet den Socket für Antworten und Ankündigungen und bindet ihn
// fest an das LAN-Interface.
func (s *Server) sender(ctx context.Context) (net.PacketConn, error) {
	ip := s.LAN.Addr().As4()
	lc := net.ListenConfig{Control: func(_, _ string, rc syscall.RawConn) error {
		var serr error
		err := rc.Control(func(fd uintptr) {
			serr = errors.Join(
				syscall.SetsockoptInet4Addr(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, ip),
				syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 4))
		})
		return errors.Join(err, serr)
	}}
	c, err := lc.ListenPacket(ctx, "udp4", net.JoinHostPort(s.LAN.Addr().String(), "0"))
	if err != nil {
		return nil, fmt.Errorf("SSDP-Sendesocket: %w", err)
	}
	return c, nil
}

// rejoin meldet den Rechner neu für die Multicast-Gruppe an. Router und
// Switches vergessen Mitglieder nach einigen Minuten, wenn deren Firewall die
// IGMP-Nachfragen verwirft (Standard bei ufw). Suchanfragen kämen dann nicht
// mehr an. Die neue Anmeldung wirkt ohne Nachfrage.
func rejoin(c *net.UDPConn, ifindex int) error {
	rc, err := c.SyscallConn()
	if err != nil {
		return err
	}
	m := syscall.IPMreqn{Multiaddr: [4]byte(group.IP.To4()), Ifindex: int32(ifindex)}
	var serr error
	err = rc.Control(func(fd uintptr) {
		// Fehler beim Abmelden sind egal: Dann bestand keine Anmeldung mehr.
		_ = syscall.SetsockoptIPMreqn(int(fd), syscall.IPPROTO_IP, syscall.IP_DROP_MEMBERSHIP, &m)
		serr = syscall.SetsockoptIPMreqn(int(fd), syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP, &m)
	})
	return errors.Join(err, serr)
}

func (s *Server) announce(ctx context.Context, recv *net.UDPConn, c net.PacketConn) {
	wait := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
			return true
		case <-ctx.Done():
			return false
		}
	}
	// UDP geht verloren, deshalb beim Start mehrfach senden.
	for range 3 {
		s.notify(c, "ssdp:alive")
		if !wait(300 * time.Millisecond) {
			return
		}
	}
	for wait(notifyInterval) {
		if err := rejoin(recv, s.LAN.Interface.Index); err != nil {
			s.Log.Warn("Multicast-Anmeldung nicht erneuert", "fehler", err)
		}
		s.notify(c, "ssdp:alive")
	}
}

func (s *Server) notify(c net.PacketConn, nts string) {
	for _, t := range s.targets() {
		var b bytes.Buffer
		fmt.Fprintf(&b, "NOTIFY * HTTP/1.1\r\nHOST: %s\r\nNT: %s\r\nNTS: %s\r\nUSN: %s\r\n", group, t.typ, nts, t.usn)
		if nts == "ssdp:alive" {
			fmt.Fprintf(&b, "CACHE-CONTROL: max-age=%d\r\nLOCATION: %s\r\nSERVER: %s\r\n", maxAge, s.Location, s.Banner)
		}
		b.WriteString("\r\n")
		if _, err := c.WriteTo(b.Bytes(), group); err != nil {
			s.Log.Debug("SSDP-Ankündigung nicht gesendet", "fehler", err)
			return
		}
	}
}

func (s *Server) serve(ctx context.Context, recv *net.UDPConn, send net.PacketConn) error {
	buf := make([]byte, 4096)
	pending := make(chan struct{}, 64) // begrenzt gleichzeitige Antworten
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		n, from, err := recv.ReadFromUDPAddrPort(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("SSDP-Empfang: %w", err)
		}
		src := netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		// Nur das eigene Subnetz: schützt vor Paketen anderer Interfaces.
		if !s.LAN.Prefix.Contains(src.Addr()) {
			continue
		}
		replies, mx := s.Respond(buf[:n])
		if len(replies) == 0 {
			continue
		}
		s.Log.Debug("SSDP-Suche", "von", src.String(), "antworten", len(replies))
		select {
		case pending <- struct{}{}:
		default:
			continue
		}
		wg.Go(func() {
			defer func() { <-pending }()
			t := time.NewTimer(rand.N(mx/2 + time.Millisecond))
			defer t.Stop()
			select {
			case <-t.C:
			case <-ctx.Done():
				return
			}
			for _, r := range replies {
				if _, err := send.WriteTo(r, net.UDPAddrFromAddrPort(src)); err != nil {
					s.Log.Debug("SSDP-Antwort nicht gesendet", "fehler", err)
					return
				}
			}
		})
	}
}

// Respond liefert die Antworten auf eine M-SEARCH-Nachricht und die
// Zeitspanne, über die sie verteilt werden dürfen (höchstens 2 s).
func (s *Server) Respond(msg []byte) ([][]byte, time.Duration) {
	if !bytes.HasPrefix(msg, []byte("M-SEARCH ")) {
		return nil, 0
	}
	// Manche Clients vergessen die abschließende Leerzeile.
	msg = append(bytes.Clone(msg), "\r\n\r\n"...)
	req, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(msg)))
	if err != nil || strings.Trim(req.Header.Get("Man"), `" `) != "ssdp:discover" {
		return nil, 0
	}
	mx, err := strconv.Atoi(strings.TrimSpace(req.Header.Get("Mx")))
	if err != nil || mx < 0 {
		mx = 1
	}
	st := strings.TrimSpace(req.Header.Get("St"))
	var out [][]byte
	for _, t := range s.targets() {
		if st != "ssdp:all" && !strings.EqualFold(st, t.typ) {
			continue
		}
		out = append(out, fmt.Appendf(nil,
			"HTTP/1.1 200 OK\r\nCACHE-CONTROL: max-age=%d\r\nDATE: %s\r\nEXT:\r\nLOCATION: %s\r\nSERVER: %s\r\nST: %s\r\nUSN: %s\r\nCONTENT-LENGTH: 0\r\n\r\n",
			maxAge, time.Now().UTC().Format(http.TimeFormat), s.Location, s.Banner, t.typ, t.usn))
	}
	return out, time.Duration(min(mx, 2)) * time.Second
}
