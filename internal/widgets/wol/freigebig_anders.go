//go:build !linux

package wol

import "syscall"

// freigebig: ohne Linux gibt es kein SO_REUSEPORT in der syscall-Sammlung –
// mDNS-Raten bleibt dort dann einfach aus.
func freigebig(_, _ string, c syscall.RawConn) error { return nil }
