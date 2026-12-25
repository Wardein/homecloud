// Package server enthält Routen und Middleware des HTTP-Servers.
package server

import (
	"bytes"
	"context"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"homecloud/internal/auth"
	"homecloud/internal/config"
	"homecloud/internal/dashboard"
	"homecloud/web"
)

type server struct {
	templates *template.Template
	auth      *auth.Service
	dash      *dashboard.Dashboard
	limiter   loginLimiter
	oidc      *oidcLogin // nil: Anmeldung über einen Anbieter ist aus
	oidcOnly  bool       // Login-Seite bietet nur den Anbieter an
}

// New baut den HTTP-Handler mit allen Routen. dav beantwortet Kalender-Apps,
// assistant die Anfragen von KI-Programmen (MCP), files alles unter /files/; nil schaltet
// den Dateibereich ab. oidcCfg schaltet die optionale Anmeldung beim Anbieter.
func New(authService *auth.Service, dash *dashboard.Dashboard, dav, assistant, files http.Handler, oidcCfg config.OIDC) (http.Handler, error) {
	templates, err := web.Templates("*.html")
	if err != nil {
		return nil, err
	}
	s := &server{templates: templates, auth: authService, dash: dash}

	mux := http.NewServeMux()
	mux.Handle("GET /{$}", s.requireLogin(s.index))
	mux.Handle("GET /edit", s.requireLogin(s.edit))
	mux.Handle("GET /assistant", s.requireLogin(s.assistantPage))
	mux.Handle("POST /assistant", s.requireLogin(s.addAssistant))
	mux.Handle("PUT /assistant/{id}", s.requireLogin(s.setAssistant))
	mux.Handle("DELETE /assistant/{id}", s.requireLogin(s.removeAssistant))
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.logout)
	mux.Handle("GET /static/", web.Static())

	if oidcCfg.Enabled {
		o, err := newOIDC(context.Background(), oidcCfg)
		if err != nil {
			// Die Anmeldung beim Anbieter ist optional: ohne sie läuft alles
			// weiter, nur die lokale Anmeldung bleibt übrig.
			slog.Warn("Anmeldung über den Anbieter deaktiviert", "err", err)
		} else {
			s.oidc = o
			s.oidcOnly = oidcCfg.Only
			mux.HandleFunc("GET /oidc/start", o.start)
			mux.HandleFunc("GET /oidc/callback", s.oidcCallback(o))
			mux.HandleFunc("/oidc/claim", s.oidcClaim(o))
		}
	}

	if files != nil {
		mux.Handle("GET /files", s.requireLogin(s.filePage))
		mux.Handle("/files/", s.requireLogin(files.ServeHTTP))
	}

	widgetMux := http.NewServeMux()
	dash.Routes(widgetMux)
	mux.Handle("/w/", s.requireLogin(widgetMux.ServeHTTP))
	mux.Handle("/api/", s.requireLogin(widgetMux.ServeHTTP))

	// Kalender-Apps und KI-Programme haben weder Cookie noch CSRF-Token, sondern
	// melden sich bei jeder Anfrage mit ihrem eigenen Zugang an.
	outer := http.NewServeMux()
	outer.Handle("/", csrf(mux))
	outer.Handle("/dav/", s.requireAppPassword(dav))
	outer.Handle("/.well-known/caldav", s.requireAppPassword(dav))
	outer.Handle("PROPFIND /{$}", s.requireAppPassword(dav))
	outer.Handle("/mcp", s.requireAssistantAccess(assistant))
	return logRequests(outer), nil
}

// widgetFrame ist der Platzhalter einer Instanz; den Inhalt lädt HTMX nach.
type widgetFrame struct {
	dashboard.Instance
	Title       string
	Column, Row int // CSS zählt Rasterlinien ab 1

	RemovalWarning string
}

func (s *server) index(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r.Context())
	if err := s.dash.AddDefaults(r.Context(), user.ID, hostname(r)); err != nil {
		serverError(w, "Standard-Widgets anlegen", err)
		return
	}
	s.renderDashboard(w, r, "index.html")
}

func (s *server) filePage(w http.ResponseWriter, r *http.Request) {
	s.render(w, http.StatusOK, "files.html", struct{ CSRF, Dir string }{csrfToken(r), r.FormValue("dir")})
}

func (s *server) edit(w http.ResponseWriter, r *http.Request) {
	s.renderDashboard(w, r, "edit.html")
}

func (s *server) renderDashboard(w http.ResponseWriter, r *http.Request, name string) {
	user := auth.CurrentUser(r.Context())
	instances, err := s.dash.Instances(r.Context(), user.ID)
	if err != nil {
		serverError(w, "Widgets laden", err)
		return
	}
	var frames []widgetFrame
	for _, inst := range instances {
		// Widgets, die es im Programm nicht mehr gibt, werden übersprungen.
		widget := s.dash.Widget(inst.Type)
		if widget == nil {
			continue
		}
		frame := widgetFrame{Instance: inst, Title: widget.Title(), Column: inst.X + 1, Row: inst.Y + 1}
		if warner, ok := widget.(dashboard.RemovalWarner); ok {
			frame.RemovalWarning = warner.RemovalWarning()
		}
		frames = append(frames, frame)
	}
	s.render(w, http.StatusOK, name, struct {
		CSRF, UserName string
		Widgets        []widgetFrame
		Types          []dashboard.Widget // Auswahl zum Hinzufügen
	}{csrfToken(r), user.Name, frames, s.dash.Widgets()})
}

// hostname liefert den Namen aus der Adresszeile ohne Port.
func hostname(r *http.Request) string {
	return (&url.URL{Host: r.Host}).Hostname()
}

// render schreibt erst in einen Puffer, damit ein Template-Fehler keine halbe
// Seite ausliefert.
func (s *server) render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := s.templates.ExecuteTemplate(&buf, name, data); err != nil {
		serverError(w, "Template "+name, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Persönliche Seiten sollen nach dem Abmelden nicht aus dem Cache kommen.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	buf.WriteTo(w)
}

func serverError(w http.ResponseWriter, action string, err error) {
	slog.Error("Interner Fehler", "aktion", action, "err", err)
	http.Error(w, "Interner Fehler", http.StatusInternalServerError)
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		slog.Info("Anfrage", "method", r.Method, "path", r.URL.Path, "dauer", time.Since(start))
	})
}
