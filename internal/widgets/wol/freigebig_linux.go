//go:build linux

package wol

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// freigebig belegt Port 5353 neben anderen Hörenden (Avahi & Co.) – ohne
// SO_REUSEPORT wäre die mDNS-Belauschung nicht möglich.
func freigebig(_, _ string, c syscall.RawConn) error {
	var fehler error
	if err := c.Control(func(fd uintptr) {
		if err := unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); err != nil {
			fehler = err
			return
		}
		if err := unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1); err != nil {
			fehler = err
		}
	}); err != nil {
		return err
	}
	return fehler
}
