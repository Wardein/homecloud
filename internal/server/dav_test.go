package server

import (
	"net/http"
	"strings"
	"testing"
)

// Kalender-Apps brauchen kein CSRF-Token, aber immer ein App-Passwort.
func TestCalDAVNeedsAppPassword(t *testing.T) {
	b := newBrowser(t)
	b.login("geheim-123") // die Sitzung im Browser darf hier nicht helfen
	for _, path := range []string{"/dav/", "/dav/1/kalender/termine/", "/.well-known/caldav", "/"} {
		for _, password := range []string{"", "geheim-123"} {
			req, _ := http.NewRequest("PROPFIND", b.base+path, strings.NewReader(""))
			if password != "" {
				req.SetBasicAuth("max", password)
			}
			res, err := b.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusUnauthorized || res.Header.Get("WWW-Authenticate") == "" {
				t.Errorf("%s mit %q: %d", path, password, res.StatusCode)
			}
		}
	}
}
