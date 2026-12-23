package server

import (
	"sync"
	"time"
)

const (
	maxFailures  = 5
	loginPause   = 30 * time.Second
	failuresKept = 15 * time.Minute
)

type attempts struct {
	count int
	last  time.Time
}

// loginLimiter bremst Passwort-Raten: Nach maxFailures Fehlversuchen einer
// Adresse ist nur noch ein Versuch pro loginPause erlaubt.
type loginLimiter struct {
	mu     sync.Mutex
	byAddr map[string]attempts
}

// allow zählt den Versuch schon vor der Passwortprüfung, damit gleichzeitige
// Anfragen die Grenze nicht umgehen.
func (l *loginLimiter) allow(addr string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for a, v := range l.byAddr {
		if now.Sub(v.last) > failuresKept {
			delete(l.byAddr, a)
		}
	}
	a := l.byAddr[addr]
	if a.count >= maxFailures && now.Sub(a.last) < loginPause {
		return false
	}
	if l.byAddr == nil {
		l.byAddr = map[string]attempts{}
	}
	l.byAddr[addr] = attempts{a.count + 1, now}
	return true
}

func (l *loginLimiter) reset(addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.byAddr, addr)
}
