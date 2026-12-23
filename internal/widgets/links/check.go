package links

import (
	"context"
	"crypto/tls"
	"net/http"
	"sync"
	"time"
)

const (
	checkTimeout = 3 * time.Second
	checkKept    = 50 * time.Second // etwas kürzer als das Abfrageintervall im Template
)

type result struct {
	up   bool
	when time.Time
}

// checker prüft, ob Dienste antworten, und merkt sich das Ergebnis kurz, damit
// mehrere offene Tabs nicht mehrere Abfragen auslösen.
type checker struct {
	client *http.Client
	mu     sync.Mutex
	byURL  map[string]result
}

func newChecker() *checker {
	return &checker{
		byURL: map[string]result{},
		client: &http.Client{
			Timeout: checkTimeout,
			// Schon die erste Antwort zählt, auch eine Weiterleitung.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				DisableKeepAlives: true,
				// Cockpit nutzt ein selbst signiertes Zertifikat. Es geht nur
				// um "antwortet oder nicht", vertrauliche Daten fließen nicht.
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			},
		},
	}
}

// reachable meldet, ob unter url ein Dienst antwortet. Serverfehler (5xx)
// gelten als nicht erreichbar.
func (c *checker) reachable(ctx context.Context, url string) bool {
	now := time.Now()
	c.mu.Lock()
	for u, r := range c.byURL {
		if now.Sub(r.when) > checkKept {
			delete(c.byURL, u)
		}
	}
	cached, ok := c.byURL[url]
	c.mu.Unlock()
	if ok {
		return cached.up
	}

	up := false
	if req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil); err == nil {
		if res, err := c.client.Do(req); err == nil {
			res.Body.Close()
			up = res.StatusCode < 500
		}
	}
	if ctx.Err() != nil {
		return false // Browser hat abgebrochen, das Ergebnis sagt nichts aus
	}
	c.mu.Lock()
	c.byURL[url] = result{up, time.Now()}
	c.mu.Unlock()
	return up
}
