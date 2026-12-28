// Package netif findet das LAN-Interface und dessen IPv4-Adresse.
package netif

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// LAN beschreibt das gewählte Interface.
type LAN struct {
	Interface *net.Interface
	Prefix    netip.Prefix // Adresse samt Netzmaske
}

// Addr liefert die LAN-IP.
func (l LAN) Addr() netip.Addr { return l.Prefix.Addr() }

// Equal vergleicht Interface und Adresse.
func (l LAN) Equal(o LAN) bool {
	return l.Interface != nil && o.Interface != nil &&
		l.Interface.Index == o.Interface.Index && l.Prefix == o.Prefix
}

// Tunnel, Container und virtuelle Bridges sind nie das LAN des Fernsehers.
var virtual = []string{"docker", "br-", "veth", "virbr", "tun", "tap", "wg", "tailscale", "zt", "podman", "cni", "ppp"}

// Find sucht das Interface mit dem angegebenen Namen. Ohne Namen wird das
// erste passende physische Interface gewählt.
func Find(name string) (LAN, error) {
	if name != "" {
		ifi, err := net.InterfaceByName(name)
		if err != nil {
			return LAN{}, fmt.Errorf("Interface %q nicht gefunden", name)
		}
		return fromInterface(ifi)
	}
	all, err := net.Interfaces()
	if err != nil {
		return LAN{}, err
	}
	for i := range all {
		ifi := &all[i]
		if ifi.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 || ifi.Flags&net.FlagMulticast == 0 || isVirtual(ifi.Name) {
			continue
		}
		if l, err := fromInterface(ifi); err == nil {
			return l, nil
		}
	}
	return LAN{}, errors.New("kein LAN-Interface mit privater IPv4-Adresse gefunden")
}

func isVirtual(name string) bool {
	for _, p := range virtual {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func fromInterface(ifi *net.Interface) (LAN, error) {
	if ifi.Flags&net.FlagUp == 0 {
		return LAN{}, fmt.Errorf("Interface %q ist nicht aktiv", ifi.Name)
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return LAN{}, err
	}
	for _, a := range addrs {
		p, err := netip.ParsePrefix(a.String())
		if err == nil && p.Addr().Is4() && p.Addr().IsPrivate() {
			return LAN{Interface: ifi, Prefix: p}, nil
		}
	}
	return LAN{}, fmt.Errorf("Interface %q hat keine private IPv4-Adresse", ifi.Name)
}
