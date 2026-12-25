package server

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"homecloud/internal/auth"
)

const sessionCookie = "homecloud_session"

// requireLogin lässt nur angemeldete Benutzer durch.
func (s *server) requireLogin(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, err := s.sessionUser(r)
		if errors.Is(err, auth.ErrNoSession) {
			if r.Header.Get("HX-Request") != "" {
				// Einer normalen Weiterleitung würde HTMX folgen und die
				// Login-Seite ins Widget setzen.
				w.Header().Set("HX-Redirect", "/login")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if err != nil {
			serverError(w, "Sitzung prüfen", err)
			return
		}
		next(w, r.WithContext(auth.WithUser(r.Context(), user)))
	})
}

// requireAppPassword prüft den Zugang eines Geräts. Eine Bremse gegen Raten
// braucht es nicht: Die Passwörter sind zufällig und 80 Bit lang.
func (s *server) requireAppPassword(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, password, ok := r.BasicAuth()
		var user auth.User
		err := auth.ErrInvalidLogin
		if ok {
			user, err = s.auth.UserByAppPassword(r.Context(), name, password)
		}
		if errors.Is(err, auth.ErrInvalidLogin) {
			w.Header().Set("WWW-Authenticate", `Basic realm="Homecloud", charset="UTF-8"`)
			http.Error(w, "App-Passwort nötig", http.StatusUnauthorized)
			return
		}
		if err != nil {
			serverError(w, "App-Passwort prüfen", err)
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), user)))
	})
}

func (s *server) sessionUser(r *http.Request) (auth.User, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return auth.User{}, auth.ErrNoSession
	}
	return s.auth.UserBySession(r.Context(), c.Value)
}

type loginPage struct {
	CSRF, Name, Error string
	OIDC              bool // Knopf zur Anmeldung beim Anbieter zeigen
	Only              bool // Name und Passwort sind ganz ausgeblendet
	PasswordFlucht    bool // Formular bleibt offen, auch wenn nur der Anbieter erlaubt wäre
}

// claimPage ist die Seite, auf der ein Anbieterkonto gegen das Passwort des
// gleichnamigen Homecloud-Kontos verbunden wird.
type claimPage struct {
	CSRF, Name, Error string
}

func (s *server) loginForm(w http.ResponseWriter, r *http.Request) {
	if _, err := s.sessionUser(r); err == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	seites := loginPage{CSRF: csrfToken(r), OIDC: s.oidc != nil, Only: s.oidc != nil && s.oidcOnly}
	// Fehlermeldungen vom Anbieterablauf kommen als festes Kürzel in der
	// Adresse; nur bekannte Kürzel bekommen ihren Text.
	seites.Error = oidcFehler[r.URL.Query().Get("error")]
	// Fällt der Anbieter im laufenden Betrieb aus, führt /login?password zurück
	// zum Formular – sonst sperrt only = true bis zum Neustart alle aus.
	if r.URL.Query().Has("password") {
		seites.Only, seites.PasswordFlucht = false, true
	}
	// Ohne anderes Login gleich zum Anbieter, damit die Seite ein Klick spart.
	if seites.Only && seites.Error == "" {
		http.Redirect(w, r, "/oidc/start", http.StatusSeeOther)
		return
	}
	s.render(w, http.StatusOK, "login.html", seites)
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	if s.oidc != nil && s.oidcOnly && !r.URL.Query().Has("password") {
		// Ohne Formular gibt es hier nichts zu versuchen. Der Ausweg über
		// /login?password bleibt erlaubt, falls der Anbieter ausfällt.
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	name := r.PostFormValue("name")
	addr, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		addr = r.RemoteAddr
	}
	if !s.limiter.allow(addr, time.Now()) {
		s.render(w, http.StatusTooManyRequests, "login.html", loginPage{
			CSRF: csrfToken(r), Name: name, OIDC: s.oidc != nil,
			Error: "Zu viele Fehlversuche. Bitte warte 30 Sekunden."})
		return
	}

	token, err := s.auth.Login(r.Context(), name, r.PostFormValue("password"))
	if errors.Is(err, auth.ErrInvalidLogin) {
		slog.Warn("Anmeldung fehlgeschlagen", "adresse", addr)
		s.render(w, http.StatusUnauthorized, "login.html", loginPage{
			CSRF: csrfToken(r), Name: name, OIDC: s.oidc != nil,
			Error: "Name oder Passwort falsch."})
		return
	}
	if err != nil {
		serverError(w, "Anmeldung", err)
		return
	}
	s.limiter.reset(addr)
	setCookie(w, r, sessionCookie, token, auth.SessionDuration)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	ziel := "/login"
	c, err := r.Cookie(sessionCookie)
	if err == nil {
		// Beim Anbieter ebenfalls abmelden, sonst meldet er den Browser gleich
		// wieder an und Ausloggen wirkt wirkungslos. Nötig ist der id_token
		// der Sitzung; bei lokaler Anmeldung gibt es ihn nicht.
		if s.oidc != nil {
			if roh, err := s.auth.SessionIDToken(r.Context(), c.Value); err == nil {
				if anbieter := s.oidc.providerLogout(roh); anbieter != "" {
					ziel = anbieter
				}
			}
		}
		if err := s.auth.Logout(r.Context(), c.Value); err != nil {
			serverError(w, "Abmeldung", err)
			return
		}
	}
	setCookie(w, r, sessionCookie, "", -time.Second)
	http.Redirect(w, r, ziel, http.StatusSeeOther)
}

// setCookie setzt ein Cookie; maxAge 0 heißt: bis der Browser schließt,
// negativ heißt: löschen.
func setCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(maxAge.Seconds()),
		HttpOnly: true,
		Secure:   r.TLS != nil, // im Heimnetz läuft die Seite ohne HTTPS
		SameSite: http.SameSiteLaxMode,
	})
}
