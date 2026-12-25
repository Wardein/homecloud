package auth

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"homecloud/internal/store"
)

func newService(t *testing.T) (*Service, *sql.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	return s, db
}

func TestCreateUserRejects(t *testing.T) {
	s, _ := newService(t)
	if err := s.CreateUser(t.Context(), "max", "geheim-123"); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string][2]string{
		"leerer Name":       {"  ", "geheim-123"},
		"kurzes Passwort":   {"eva", "kurz"},
		"langes Passwort":   {"eva", strings.Repeat("x", 73)},
		"doppelter Name":    {"max", "geheim-123"},
		"andere Schreibung": {"MAX", "geheim-123"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := s.CreateUser(t.Context(), in[0], in[1]); err == nil {
				t.Error("Fehler erwartet")
			}
		})
	}
}

func TestSession(t *testing.T) {
	s, db := newService(t)
	ctx := t.Context()
	if err := s.CreateUser(ctx, "max", "geheim-123"); err != nil {
		t.Fatal(err)
	}

	for _, in := range [][2]string{{"max", "falsch-123"}, {"niemand", "geheim-123"}, {"", ""}} {
		if _, err := s.Login(ctx, in[0], in[1]); !errors.Is(err, ErrInvalidLogin) {
			t.Errorf("Login(%q) = %v, erwartet ErrInvalidLogin", in, err)
		}
	}

	token, err := s.Login(ctx, "Max", "geheim-123")
	if err != nil {
		t.Fatal(err)
	}
	if u, err := s.UserBySession(ctx, token); err != nil || u.Name != "max" {
		t.Errorf("UserBySession = %v, %v", u, err)
	}
	var stored string
	if err := db.QueryRow("SELECT token FROM sessions").Scan(&stored); err != nil || stored == token {
		t.Errorf("Token liegt im Klartext in der Datenbank (%v)", err)
	}

	if err := s.Logout(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UserBySession(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Errorf("nach Logout: %v, erwartet ErrNoSession", err)
	}

	token, err = s.Login(ctx, "max", "geheim-123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE sessions SET expires_at = 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UserBySession(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Errorf("abgelaufen: %v, erwartet ErrNoSession", err)
	}
}

func TestOIDC(t *testing.T) {
	s, db := newService(t)
	ctx := t.Context()

	// Unbekanntes Anbieterkonto: Der Benutzer entsteht mit dem Namen vom Anbieter.
	token, err := s.LoginOIDC(ctx, "sub-1", "max", "id-token-von-max")
	if err != nil {
		t.Fatal(err)
	}
	user, err := s.UserBySession(ctx, token)
	if err != nil || user.Name != "max" {
		t.Fatalf("Sitzung nach OIDC-Anmeldung: %v %+v", err, user)
	}
	// Ohne Passwort kann sich niemand lokal anmelden.
	if _, err := s.Login(ctx, "max", "irgendwas"); !errors.Is(err, ErrInvalidLogin) {
		t.Errorf("lokale Anmeldung hätte scheitern müssen, kam %v", err)
	}
	// Der gemerkte id_token liegt an der Sitzung und gilt nur für sie.
	if roh, err := s.SessionIDToken(ctx, token); err != nil || roh != "id-token-von-max" {
		t.Errorf("SessionIDToken = %q, %v, erwartet id-token-von-max", roh, err)
	}

	// Dasselbe Anbieterkonto bleibt sich treu, auch wenn der Name sich ändert.
	if _, err := s.LoginOIDC(ctx, "sub-1", "anderer-name", ""); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.QueryRow("SELECT name FROM users WHERE oidc_subject = 'sub-1'").Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "max" {
		t.Errorf("Benutzer heißt %q, erwartet max", name)
	}

	// Ein bestehendes lokales Konto wird nicht allein über den Namen
	// verbunden – sonst käme jemand mit dem Anbieterkonto eva ohne Passwort
	// ins lokale Konto eva.
	if err := s.CreateUser(ctx, "eva", "geheim-123"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoginOIDC(ctx, "sub-2", "eva", ""); !errors.Is(err, ErrNameTaken) {
		t.Errorf("LoginOIDC auf bestehendes Konto: %v, erwartet ErrNameTaken", err)
	}
	var anzahl int
	if err := db.QueryRow("SELECT count(*) FROM users").Scan(&anzahl); err != nil {
		t.Fatal(err)
	}
	if anzahl != 2 {
		t.Errorf("%d Benutzer, erwartet 2", anzahl)
	}
	// Ohne das Passwort des Kontos bleibt die Verbindung zu.
	if _, err := s.VerifyPassword(ctx, "eva", "falsch"); !errors.Is(err, ErrInvalidLogin) {
		t.Errorf("falsches Passwort: %v, erwartet ErrInvalidLogin", err)
	}
	// Mit dem Passwort darf verbunden werden; die lokale Anmeldung bleibt.
	userID, err := s.VerifyPassword(ctx, "eva", "geheim-123")
	if err != nil {
		t.Fatal(err)
	}
	token, err = s.VerbindeOIDC(ctx, "sub-2", userID, "id-token-von-eva")
	if err != nil {
		t.Fatal(err)
	}
	if user, err := s.UserBySession(ctx, token); err != nil || user.Name != "eva" {
		t.Errorf("Sitzung nach Verbindung: %v %+v", err, user)
	}
	if _, err := s.Login(ctx, "eva", "geheim-123"); err != nil {
		t.Errorf("die lokale Anmeldung muss weiter gehen, kam %v", err)
	}

	// Ein Konto, das an ein anderes Anbieterkonto hängt, bleibt zu.
	if _, err := s.LoginOIDC(ctx, "sub-3", "eva", ""); !errors.Is(err, ErrNameTaken) {
		t.Errorf("LoginOIDC sub-3 auf verbundenem Konto: %v, erwartet ErrNameTaken", err)
	}
	if _, err := s.VerbindeOIDC(ctx, "sub-3", userID, ""); !errors.Is(err, ErrInvalidLogin) {
		t.Errorf("zweites Anbieterkonto: %v, erwartet ErrInvalidLogin", err)
	}

	// Die sub unterscheidet Groß- und Kleinschreibung (OpenID Connect):
	// "AbC" und "aBc" sind verschiedene Anbieterkonten.
	if _, err := s.LoginOIDC(ctx, "AbC", "tim", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoginOIDC(ctx, "aBc", "tim", ""); !errors.Is(err, ErrNameTaken) {
		t.Errorf("sub aBc: %v, erwartet ErrNameTaken (kein tim-Konto klauen)", err)
	}
	for _, in := range [][2]string{{"", "max"}, {"sub-9", " "}} {
		if _, err := s.LoginOIDC(ctx, in[0], in[1], ""); !errors.Is(err, ErrInvalidLogin) {
			t.Errorf("LoginOIDC(%q): %v, erwartet ErrInvalidLogin", in, err)
		}
	}

	// Eine lokal angemeldete Sitzung hat keinen id_token.
	if err := s.CreateUser(ctx, "lia", "geheim-123"); err != nil {
		t.Fatal(err)
	}
	lokal, err := s.Login(ctx, "lia", "geheim-123")
	if err != nil {
		t.Fatal(err)
	}
	if roh, err := s.SessionIDToken(ctx, lokal); err != nil || roh != "" {
		t.Errorf("lokale Sitzung mit id_token: %q, %v", roh, err)
	}
}
