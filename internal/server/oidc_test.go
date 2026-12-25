package server

import (
	"crypto"
	crand "crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"homecloud/internal/auth"
	"homecloud/internal/calendar"
	"homecloud/internal/config"
	"homecloud/internal/dashboard"
	"homecloud/internal/store"
)

const testKlient = "wolkentest"

// testAnbieter ist ein kleiner OpenID-Connect-Anbieter für Tests: Discovery,
// Schlüssel und Token-Knopf, alles mit einem Wegwerf-RSA-Schlüssel signiert.
// Was er zurückschickt, stellt der Test vor dem Rückruf in den Feldern ein.
type testAnbieter struct {
	srv       *httptest.Server
	schlüssel *rsa.PrivateKey
	kid       string

	nonce, subjekt, benutzer string
}

var (
	testSchlüsselEinmal sync.Once
	testSchlüssel       *rsa.PrivateKey
	testSchlüsselErr    error
)

func neuerTestAnbieter(t *testing.T) *testAnbieter {
	t.Helper()
	testSchlüsselEinmal.Do(func() {
		testSchlüssel, testSchlüsselErr = rsa.GenerateKey(crand.Reader, 2048)
	})
	if testSchlüsselErr != nil {
		t.Fatal(testSchlüsselErr)
	}
	a := &testAnbieter{schlüssel: testSchlüssel, kid: "test-schluessel"}
	mux := http.NewServeMux()
	antwort := func(w http.ResponseWriter, inhalt any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(inhalt)
	}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		antwort(w, map[string]any{
			"issuer":                 a.srv.URL,
			"authorization_endpoint": a.srv.URL + "/auth",
			"token_endpoint":         a.srv.URL + "/token",
			"jwks_uri":               a.srv.URL + "/keys",
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		antwort(w, map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "use": "sig", "alg": "RS256", "kid": a.kid,
			"n": base64.RawURLEncoding.EncodeToString(a.schlüssel.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(a.schlüssel.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		antwort(w, map[string]any{
			"access_token": "zugriff", "token_type": "Bearer", "expires_in": 3600,
			"id_token": a.idToken(),
		})
	})
	a.srv = httptest.NewServer(mux)
	t.Cleanup(a.srv.Close)
	return a
}

// idToken baut ein JWT mit den gerade eingestellten Angaben.
func (a *testAnbieter) idToken() string {
	kopf := map[string]string{"alg": "RS256", "typ": "JWT", "kid": a.kid}
	behauptungen := map[string]any{
		"iss": a.srv.URL, "aud": testKlient, "sub": a.subjekt, "nonce": a.nonce,
		"iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix(),
	}
	if a.benutzer != "" {
		behauptungen["preferred_username"] = a.benutzer
	}
	var segmente []string
	for _, teil := range []any{kopf, behauptungen} {
		roh, err := json.Marshal(teil)
		if err != nil {
			panic(err)
		}
		segmente = append(segmente, base64.RawURLEncoding.EncodeToString(roh))
	}
	toSign := strings.Join(segmente, ".")
	summe := sha256.Sum256([]byte(toSign))
	sig, err := rsa.SignPKCS1v15(crand.Reader, a.schlüssel, crypto.SHA256, summe[:])
	if err != nil {
		panic(err)
	}
	return toSign + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// neueOIDCBrowser baut eine Homecloud-Instanz mit dem Testanbieter.
func neueOIDCBrowser(t *testing.T, a *testAnbieter,
	tweak func(*config.OIDC)) (*browser, *auth.Service, *sql.DB) {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	authService, err := auth.New(db)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.OIDC{Enabled: true, Issuer: a.srv.URL, ClientID: testKlient,
		ClientSecret: "streng geheim", RedirectURL: "http://homecloud.example/login"}
	if tweak != nil {
		tweak(&cfg)
	}
	dash := dashboard.New(db)
	handler, err := New(authService, dash, calendar.NewHandler(calendar.NewStore(db)),
		http.NotFoundHandler(), nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &browser{t, srv.URL, &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, authService, db
}

// rückruf lässt den Browser durch /oidc/start laufen und holt ihn mit dem
// Anbieter-Tu wieder ein. Das Nonce liest er aus dem Ablauf-Cookie, damit der
// Rückruf durchgeht. In falsch dürfen "state" und "nonce" stehen.
func rückruf(t *testing.T, b *browser, a *testAnbieter, falsch ...string) response {
	t.Helper()
	start := b.do("GET", "/oidc/start", nil, nil)
	if start.StatusCode != http.StatusSeeOther {
		t.Fatalf("/oidc/start antwortet %d – läuft der Anbieter?", start.StatusCode)
	}
	ziel, err := url.Parse(start.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	state := ziel.Query().Get("state")
	base, _ := url.Parse(b.base)
	for _, c := range b.client.Jar.Cookies(base) {
		if c.Name == oidcFlowCookie {
			a.nonce, _, _ = strings.Cut(c.Value, ".")
		}
	}
	if a.nonce == "" {
		t.Fatal("kein Nonce im Ablauf-Cookie")
	}
	for _, f := range falsch {
		switch f {
		case "state":
			state = strings.Repeat("0", len(state))
		case "nonce":
			a.nonce = "anders als im Ablauf"
		}
	}
	return b.do("GET", "/oidc/callback?code=code-vom-anbieter&state="+url.QueryEscape(state), nil, nil)
}

func hatSitzung(res response) bool {
	for _, c := range res.Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			return true
		}
	}
	return false
}

func TestOIDCAnmeldung(t *testing.T) {
	a := neuerTestAnbieter(t)
	b, _, db := neueOIDCBrowser(t, a, nil)
	a.subjekt, a.benutzer = "sub-neu", "neu"

	res := rückruf(t, b, a)
	expect(t, res, http.StatusSeeOther, "/")
	if !hatSitzung(res) {
		t.Error("kein Sitzungs-Cookie nach der Anbieter-Anmeldung")
	}
	expect(t, b.do("GET", "/", nil, nil), http.StatusOK, "")
	var subject string
	if err := db.QueryRow("SELECT oidc_subject FROM users WHERE name = 'neu'").Scan(&subject); err != nil || subject != "sub-neu" {
		t.Errorf("oidc_subject = %q (%v), erwartet sub-neu", subject, err)
	}
}

func TestOIDCStateUndNonce(t *testing.T) {
	a := neuerTestAnbieter(t)
	b, _, db := neueOIDCBrowser(t, a, nil)
	a.subjekt, a.benutzer = "sub-li", "li"

	res := rückruf(t, b, a, "state")
	expect(t, res, http.StatusSeeOther, "/login?error=abgelehnt")
	if hatSitzung(res) {
		t.Error("falscher state darf keine Sitzung geben")
	}
	res = rückruf(t, b, a, "nonce")
	expect(t, res, http.StatusSeeOther, "/login?error=abgelehnt")
	if hatSitzung(res) {
		t.Error("falsches nonce darf keine Sitzung geben")
	}
	var anzahl int
	if err := db.QueryRow("SELECT count(*) FROM users").Scan(&anzahl); err != nil {
		t.Fatal(err)
	}
	if anzahl != 0 {
		t.Errorf("%d Benutzer, erwartet niemand", anzahl)
	}
}

func TestOIDCAuswahl(t *testing.T) {
	a := neuerTestAnbieter(t)
	b, _, _ := neueOIDCBrowser(t, a, func(c *config.OIDC) { c.AllowedUsers = []string{"erlaubt"} })
	a.subjekt, a.benutzer = "sub-fremd", "fremder"

	res := rückruf(t, b, a)
	expect(t, res, http.StatusSeeOther, "/login?error=verboten")
	if hatSitzung(res) {
		t.Error("nicht erlaubter Benutzer bekam eine Sitzung")
	}
	a.subjekt, a.benutzer = "sub-ok", "Erlaubt"
	res = rückruf(t, b, a)
	expect(t, res, http.StatusSeeOther, "/")
	if !hatSitzung(res) {
		t.Error("erlaubter Benutzer bekam keine Sitzung")
	}
}

func TestOIDCKontoVerbinden(t *testing.T) {
	a := neuerTestAnbieter(t)
	b, svc, db := neueOIDCBrowser(t, a, nil)
	if err := svc.CreateUser(t.Context(), "anna", "geheim-123"); err != nil {
		t.Fatal(err)
	}
	a.subjekt, a.benutzer = "sub-anna", "anna"

	// Das lokale Konto anna bleibt zu, bis das Passwort kommt.
	res := rückruf(t, b, a)
	expect(t, res, http.StatusSeeOther, "/oidc/claim")
	if hatSitzung(res) {
		t.Error("Übernahme allein über den Namen")
	}
	seite := b.do("GET", "/oidc/claim", nil, nil)
	expect(t, seite, http.StatusOK, "")
	if !strings.Contains(seite.body, "Konto verbinden") {
		t.Error("keine Verbindungsseite")
	}
	res = b.do("POST", "/oidc/claim", url.Values{
		"csrf_token": {b.csrf("/oidc/claim")}, "password": {"daneben"}}, nil)
	expect(t, res, http.StatusUnauthorized, "")
	var subject any
	if err := db.QueryRow("SELECT oidc_subject FROM users WHERE name = 'anna'").Scan(&subject); err != nil {
		t.Fatal(err)
	}
	if subject != nil {
		t.Errorf("schon verbunden trotz falschem Passwort: %v", subject)
	}

	res = b.do("POST", "/oidc/claim", url.Values{
		"csrf_token": {b.csrf("/oidc/claim")}, "password": {"geheim-123"}}, nil)
	expect(t, res, http.StatusSeeOther, "/")
	if !hatSitzung(res) {
		t.Error("keine Sitzung nach der Verbindung")
	}
	if err := db.QueryRow("SELECT oidc_subject FROM users WHERE name = 'anna'").Scan(&subject); err != nil || subject != "sub-anna" {
		t.Errorf("oidc_subject = %v (%v), erwartet sub-anna", subject, err)
	}
	// Der Beleg gilt nur einmal – ohne neuen Anbieterweg geht hier nichts mehr.
	res = b.do("POST", "/oidc/claim", url.Values{
		"csrf_token": {b.csrf("/")}, "password": {"geheim-123"}}, nil)
	expect(t, res, http.StatusSeeOther, "/login?error=abgelaufen")
}

func TestOIDCVerbündetOhnePasswortWennAngemeldet(t *testing.T) {
	a := neuerTestAnbieter(t)
	b, svc, db := neueOIDCBrowser(t, a, nil)
	if err := svc.CreateUser(t.Context(), "anna", "geheim-123"); err != nil {
		t.Fatal(err)
	}
	res := b.do("POST", "/login", url.Values{
		"csrf_token": {b.csrf("/login")}, "name": {"anna"}, "password": {"geheim-123"}}, nil)
	expect(t, res, http.StatusSeeOther, "/")

	a.subjekt, a.benutzer = "sub-anna", "anna"
	res = rückruf(t, b, a)
	expect(t, res, http.StatusSeeOther, "/")
	if !hatSitzung(res) {
		t.Error("wer schon angemeldet ist, braucht kein Passwort")
	}
	var subject string
	if err := db.QueryRow("SELECT oidc_subject FROM users WHERE name = 'anna'").Scan(&subject); err != nil || subject != "sub-anna" {
		t.Errorf("oidc_subject = %q (%v), erwartet sub-anna", subject, err)
	}
}

func TestOIDCNurMitAusweg(t *testing.T) {
	a := neuerTestAnbieter(t)
	b, svc, _ := neueOIDCBrowser(t, a, func(c *config.OIDC) { c.Only = true })
	if err := svc.CreateUser(t.Context(), "pia", "geheim-123"); err != nil {
		t.Fatal(err)
	}

	// Ohne anderes Login geht es gleich zum Anbieter …
	expect(t, b.do("GET", "/login", nil, nil), http.StatusSeeOther, "/oidc/start")
	// … der Ausweg zum Formular bleibt aber offen, falls der Anbieter ausfällt.
	res := b.do("GET", "/login?password", nil, nil)
	expect(t, res, http.StatusOK, "")
	if !strings.Contains(res.body, `name="password"`) {
		t.Error("kein Passwortformular auf /login?password")
	}
	res = b.do("POST", "/login?password=1", url.Values{
		"csrf_token": {b.csrf("/login?password")}, "name": {"pia"}, "password": {"geheim-123"}}, nil)
	expect(t, res, http.StatusSeeOther, "/")
}

func TestLoginZeigtNurBekannteFehler(t *testing.T) {
	a := neuerTestAnbieter(t)
	b, _, _ := neueOIDCBrowser(t, a, nil)

	res := b.do("GET", "/login?error=abgelehnt", nil, nil)
	expect(t, res, http.StatusOK, "")
	if !strings.Contains(res.body, "Anmeldung beim Anbieter hat nicht geklappt") {
		t.Error("Kürzel abgelehnt ohne Text")
	}
	res = b.do("GET", `/login?error=<b>Der%20Server%20ist%20kaputt`, nil, nil)
	if strings.Contains(res.body, "Der Server ist kaputt") {
		t.Error("Text aus der Adresse landet ungeprüft auf der Seite")
	}
}
