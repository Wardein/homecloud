package server

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"homecloud/internal/auth"
	"homecloud/internal/calendar"
	"homecloud/internal/dashboard"
	"homecloud/internal/store"
	"homecloud/internal/widgets/links"
)

// browser verhält sich wie ein Browser mit Cookies, folgt aber keinen
// Weiterleitungen.
type browser struct {
	t      *testing.T
	base   string
	client *http.Client
}

type response struct {
	*http.Response
	body string
}

func newBrowser(t *testing.T) *browser {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	authService, err := auth.New(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := authService.CreateUser(t.Context(), "max", "geheim-123"); err != nil {
		t.Fatal(err)
	}
	dash := dashboard.New(db)
	widget, err := links.New(db, dash)
	if err != nil {
		t.Fatal(err)
	}
	dash.Register(widget)
	handler, err := New(authService, dash, calendar.NewHandler(calendar.NewStore(db)), http.NotFoundHandler(), nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &browser{t, srv.URL, &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (b *browser) do(method, path string, form url.Values, header http.Header) response {
	b.t.Helper()
	req, err := http.NewRequest(method, b.base+path, strings.NewReader(form.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}
	if header != nil {
		req.Header = header
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return response{res, string(body)}
}

var csrfPattern = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

func (b *browser) csrf(path string) string {
	b.t.Helper()
	m := csrfPattern.FindStringSubmatch(b.do("GET", path, nil, nil).body)
	if m == nil {
		b.t.Fatalf("kein CSRF-Token auf %s", path)
	}
	return m[1]
}

func (b *browser) login(password string) response {
	b.t.Helper()
	return b.do("POST", "/login", url.Values{
		"csrf_token": {b.csrf("/login")}, "name": {"max"}, "password": {password}}, nil)
}

func expect(t *testing.T, res response, status int, location string) {
	t.Helper()
	if res.StatusCode != status || res.Header.Get("Location") != location {
		t.Errorf("%s %s: %d nach %q, erwartet %d nach %q", res.Request.Method, res.Request.URL.Path,
			res.StatusCode, res.Header.Get("Location"), status, location)
	}
}

func TestPublicRoutes(t *testing.T) {
	b := newBrowser(t)
	expect(t, b.do("GET", "/", nil, nil), http.StatusSeeOther, "/login")
	expect(t, b.do("GET", "/login", nil, nil), http.StatusOK, "")
	expect(t, b.do("GET", "/gibt-es-nicht", nil, nil), http.StatusNotFound, "")
	css := b.do("GET", "/static/app.css", nil, nil)
	expect(t, css, http.StatusOK, "")
	if ct := css.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestLoginLogout(t *testing.T) {
	b := newBrowser(t)
	expect(t, b.login("falsch-123"), http.StatusUnauthorized, "")
	expect(t, b.do("GET", "/", nil, nil), http.StatusSeeOther, "/login")

	res := b.login("geheim-123")
	expect(t, res, http.StatusSeeOther, "/")
	for _, c := range res.Cookies() {
		if c.Name == sessionCookie && (!c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 30*24*3600) {
			t.Errorf("Session-Cookie falsch gesetzt: %v", c)
		}
	}
	home := b.do("GET", "/", nil, nil)
	expect(t, home, http.StatusOK, "")
	if !strings.Contains(home.body, "<span>max</span>") || !strings.Contains(home.body, `hx-get="/w/1"`) {
		t.Errorf("Startseite unvollständig:\n%s", home.body)
	}
	expect(t, b.do("GET", "/login", nil, nil), http.StatusSeeOther, "/")

	expect(t, b.do("POST", "/logout", url.Values{"csrf_token": {b.csrf("/")}}, nil), http.StatusSeeOther, "/login")
	expect(t, b.do("GET", "/", nil, nil), http.StatusSeeOther, "/login")
}

func TestCSRF(t *testing.T) {
	b := newBrowser(t)
	// Ganz ohne Cookie darf auch ein leeres Token nicht durchgehen.
	expect(t, b.do("POST", "/login", nil, nil), http.StatusForbidden, "")
	b.login("geheim-123")
	token := b.csrf("/")

	expect(t, b.do("POST", "/logout", nil, nil), http.StatusForbidden, "")
	expect(t, b.do("POST", "/logout", url.Values{"csrf_token": {"falsch"}}, nil), http.StatusForbidden, "")
	expect(t, b.do("POST", "/logout?csrf_token="+token, nil, nil), http.StatusForbidden, "")
	expect(t, b.do("GET", "/", nil, nil), http.StatusOK, "") // weiterhin angemeldet
	expect(t, b.do("POST", "/logout", nil, http.Header{csrfHeader: {token}}), http.StatusSeeOther, "/login")
}

func TestLoginIsThrottled(t *testing.T) {
	b := newBrowser(t)
	for range maxFailures {
		expect(t, b.login("falsch-123"), http.StatusUnauthorized, "")
	}
	expect(t, b.login("geheim-123"), http.StatusTooManyRequests, "")
}

func TestLimiter(t *testing.T) {
	var l loginLimiter
	now := time.Now()
	for range maxFailures {
		l.allow("a", now)
	}
	if l.allow("a", now.Add(loginPause-time.Second)) {
		t.Error("Pause wird nicht eingehalten")
	}
	if !l.allow("b", now) {
		t.Error("andere Adresse ist mitgesperrt")
	}
	now = now.Add(loginPause)
	if !l.allow("a", now) || l.allow("a", now) {
		t.Error("nach der Pause ist genau ein Versuch erlaubt")
	}
	l.reset("a")
	if !l.allow("a", now) {
		t.Error("reset hebt die Sperre nicht auf")
	}
}

func TestWidgetRoutes(t *testing.T) {
	b := newBrowser(t)
	hx := func() http.Header { return http.Header{"Hx-Request": {"true"}} }

	expect(t, b.do("GET", "/w/1", nil, nil), http.StatusSeeOther, "/login")
	res := b.do("GET", "/w/1", nil, hx())
	expect(t, res, http.StatusUnauthorized, "")
	if res.Header.Get("HX-Redirect") != "/login" {
		t.Error("HTMX wird nicht zur Anmeldung geschickt")
	}

	b.login("geheim-123")
	token := b.csrf("/")
	widget := b.do("GET", "/w/1", nil, hx())
	expect(t, widget, http.StatusOK, "")
	if !strings.Contains(widget.body, `href="http://127.0.0.1:8096"`) {
		t.Errorf("Jellyfin-Link nutzt nicht den aufgerufenen Host:\n%s", widget.body)
	}
	expect(t, b.do("DELETE", "/w/1/links/1", nil, hx()), http.StatusForbidden, "")
	header := hx()
	header.Set(csrfHeader, token)
	expect(t, b.do("DELETE", "/w/1/links/1", nil, header), http.StatusOK, "")
}

func TestAssetsAreCached(t *testing.T) {
	b := newBrowser(t)
	m := regexp.MustCompile(`/static/app\.css\?v=\w+`).FindString(b.do("GET", "/login", nil, nil).body)
	if m == "" {
		t.Fatal("app.css ist nicht versioniert")
	}
	if cc := b.do("GET", m, nil, nil).Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("Cache-Control = %q", cc)
	}
	if cc := b.do("GET", "/static/app.css", nil, nil).Header.Get("Cache-Control"); cc != "" {
		t.Errorf("ohne Version: Cache-Control = %q", cc)
	}
}

func TestEditPage(t *testing.T) {
	b := newBrowser(t)
	expect(t, b.do("GET", "/edit", nil, nil), http.StatusSeeOther, "/login")
	expect(t, b.do("PUT", "/api/layout", nil, nil), http.StatusForbidden, "")
	b.login("geheim-123")
	home := b.do("GET", "/", nil, nil)
	if strings.Contains(home.body, "gridstack") {
		t.Error("gridstack wird auch außerhalb des Bearbeiten-Modus geladen")
	}
	edit := b.do("GET", "/edit", nil, nil)
	expect(t, edit, http.StatusOK, "")
	for _, want := range []string{"gridstack-all.js", `gs-w="6"`, `hx-put="/widgets/1"`} {
		if !strings.Contains(edit.body, want) {
			t.Errorf("%q fehlt auf der Bearbeiten-Seite", want)
		}
	}
	expect(t, b.do("PUT", "/api/layout", nil, nil), http.StatusForbidden, "")
}

func TestWidgetMenu(t *testing.T) {
	b := newBrowser(t)
	b.login("geheim-123")
	token := b.csrf("/")
	do := func(method, path, page string, form url.Values) response {
		t.Helper()
		header := http.Header{}
		header.Set("HX-Request", "true")
		header.Set("HX-Current-URL", b.base+page)
		header.Set(csrfHeader, token)
		return b.do(method, path, form, header)
	}
	has := func(res response, wants ...string) {
		t.Helper()
		expect(t, res, http.StatusOK, "")
		for _, want := range wants {
			if !strings.Contains(res.body, want) {
				t.Errorf("%q fehlt in:\n%s", want, res.body)
			}
		}
	}
	on := url.Values{"visible": {"1"}}

	expect(t, b.do("PUT", "/widgets/1", nil, nil), http.StatusForbidden, "") // ohne CSRF-Token
	has(do("GET", "/widgets", "/", nil), "Kacheln zu deinen Diensten", "Jellyfin", "checked", `href="/edit"`)

	hidden := do("PUT", "/widgets/1", "/", nil)
	has(hidden, `<div id="widget-1" hx-swap-oob="delete">`, "endgültig löschen?", "Die Links darin")
	if strings.Contains(hidden.body, "checked") {
		t.Error("ausgeblendetes Widget steht noch auf an")
	}
	// Es kommt beim nächsten Aufruf nicht zurück.
	if home := b.do("GET", "/", nil, nil); strings.Contains(home.body, `id="widget-1"`) {
		t.Error("ausgeblendetes Widget ist auf der Seite")
	}
	has(do("PUT", "/widgets/1", "/", on), `beforeend:.grid"`, `id="widget-1"`, "Jellyfin")

	edit := do("POST", "/widgets", "/edit", url.Values{"type": {"links"}})
	has(edit, `beforeend:.grid-stack"`, `gs-w="6"`, `id="widget-2"`, "Noch ohne Links")
	if strings.Contains(edit.body, `href="/edit"`) {
		t.Error("Bearbeiten-Modus verweist auf sich selbst")
	}
	has(do("PUT", "/widgets/2", "/", nil))
	if res := do("DELETE", "/widgets/2", "/", nil); strings.Contains(res.body, "Noch ohne Links") {
		t.Error("gelöschtes Widget steht noch im Menü")
	}
	expect(t, do("PUT", "/widgets/2", "/", on), http.StatusNotFound, "")
	expect(t, do("PUT", "/widgets/abc", "/", on), http.StatusNotFound, "")
	expect(t, do("POST", "/widgets", "/", url.Values{"type": {"gibtsnicht"}}), http.StatusBadRequest, "")
}
