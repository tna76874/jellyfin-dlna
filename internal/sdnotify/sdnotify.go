// Package sdnotify meldet systemd den Zustand des Dienstes (sd_notify).
package sdnotify

import (
	"net"
	"os"
	"strconv"
	"time"
)

// Send schickt eine Statusmeldung. Ohne systemd passiert nichts.
func Send(state string) {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return
	}
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		return
	}
	defer c.Close()
	_, _ = c.Write([]byte(state))
}

// WatchdogInterval liefert den halben Watchdog-Zeitraum oder 0.
func WatchdogInterval() time.Duration {
	us, err := strconv.ParseInt(os.Getenv("WATCHDOG_USEC"), 10, 64)
	if err != nil || us <= 0 {
		return 0
	}
	return time.Duration(us) * time.Microsecond / 2
}
