package links

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"homecloud/internal/auth"
	"homecloud/internal/dashboard"
	"homecloud/internal/store"
)

// newApp liefert eine Funktion, die Anfragen als Benutzer 1 stellt. Seine
// Instanz 1 enthält Jellyfin (Link 1) und Cockpit (Link 2); Instanz 2 mit
// Links 3 und 4 gehört Benutzer 2.
func newApp(t *testing.T) func(method, path string, form url.Values) (int, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec("INSERT INTO users (id, name, password_hash) VALUES (1, 'max', ''), (2, 'eva', '')"); err != nil {
		t.Fatal(err)
	}
	dash := dashboard.New(db)
	widget, err := New(db, dash)
	if err != nil {
		t.Fatal(err)
	}
	dash.Register(widget)
	for user, host := range []string{1: "homepi", 2: "fd00::1"} {
		if user == 0 {
			continue
		}
		if err := dash.AddDefaults(t.Context(), int64(user), host); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	dash.Routes(mux)
	return func(method, path string, form url.Values) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req = req.WithContext(auth.WithUser(req.Context(), auth.User{ID: 1}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
}

func contains(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(body, s) {
			t.Errorf("%q fehlt in:\n%s", s, body)
		}
	}
}

func TestEditLinks(t *testing.T) {
	do := newApp(t)
	_, body := do("GET", "/w/1", nil)
	contains(t, body, `href="http://homepi:8096"`, `href="https://homepi:9090"`, "/w/1/links/1/status")

	code, _ := do("POST", "/w/1/links", url.Values{"name": {"<Router>"}, "url": {"http://192.168.1.1"}})
	if code != 200 {
		t.Fatalf("Anlegen: %d", code)
	}
	_, body = do("GET", "/w/1", nil)
	contains(t, body, "&lt;Router&gt;")
	if strings.Contains(body, "links/5/status") {
		t.Error("Status wird trotz Abwahl geprüft")
	}

	if code, _ := do("PUT", "/w/1/links/1", url.Values{"name": {"Filme"}, "url": {"https://filme"}, "check_status": {"1"}}); code != 200 {
		t.Fatalf("Ändern: %d", code)
	}
	if code, _ := do("DELETE", "/w/1/links/2", nil); code != 200 {
		t.Fatalf("Löschen: %d", code)
	}
	_, body = do("GET", "/w/1", nil)
	contains(t, body, "Filme", `href="https://filme"`)
	if strings.Contains(body, "Cockpit") {
		t.Error("Cockpit wurde nicht gelöscht")
	}
}

func TestInvalidInput(t *testing.T) {
	do := newApp(t)
	for _, form := range []url.Values{
		{"name": {""}, "url": {"http://x"}},
		{"name": {"Böse"}, "url": {"javascript:alert(1)"}},
		{"name": {"Leer"}, "url": {"http://"}},
	} {
		for method, path := range map[string]string{"POST": "/w/1/links", "PUT": "/w/1/links/1"} {
			code, body := do(method, path, form)
			if code != http.StatusUnprocessableEntity {
				t.Errorf("%s %v: %d", method, form, code)
			}
			contains(t, body, `class="error"`, `value="`+form.Get("name")+`"`) // Eingaben bleiben stehen
		}
	}
	_, body := do("GET", "/w/1", nil)
	contains(t, body, "Jellyfin")
}

func TestForeignLinks(t *testing.T) {
	do := newApp(t)
	form := url.Values{"name": {"x"}, "url": {"http://x"}}
	// Link 3 gehört zur Instanz des anderen Benutzers.
	for _, req := range [][2]string{
		{"PUT", "/w/1/links/3"}, {"DELETE", "/w/1/links/3"}, {"GET", "/w/1/links/3/status"},
		{"PUT", "/w/2/links/3"}, {"POST", "/w/2/links"}, {"GET", "/w/2/links/edit"}, {"PUT", "/w/1/links/x"},
	} {
		if code, _ := do(req[0], req[1], form); code != http.StatusNotFound {
			t.Errorf("%v: %d, erwartet 404", req, code)
		}
	}
}

func TestReachable(t *testing.T) {
	var hits atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/kaputt":
			w.WriteHeader(http.StatusBadGateway)
		case "/login":
			http.Redirect(w, r, "/kaputt", http.StatusFound)
		}
	})
	plain, secure := httptest.NewServer(handler), httptest.NewTLSServer(handler)
	defer plain.Close()
	defer secure.Close()
	gone := httptest.NewServer(handler)
	gone.Close()

	c := newChecker()
	for u, want := range map[string]bool{
		plain.URL:             true,
		secure.URL:            true, // selbst signiert wie bei Cockpit
		plain.URL + "/login":  true,
		plain.URL + "/kaputt": false,
		gone.URL:              false,
	} {
		if got := c.reachable(t.Context(), u); got != want {
			t.Errorf("%s: %v, erwartet %v", u, got, want)
		}
	}
	before := hits.Load()
	c.reachable(t.Context(), plain.URL)
	if hits.Load() != before {
		t.Error("Ergebnis wird nicht zwischengespeichert")
	}
}
