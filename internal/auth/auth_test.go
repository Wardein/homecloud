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
