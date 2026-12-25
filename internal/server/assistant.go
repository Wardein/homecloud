package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"homecloud/internal/auth"
)

// requireAssistantAccess prüft den Schlüssel eines KI-Zugangs. Eine Bremse
// gegen Raten braucht es nicht: Er ist zufällig und über 120 Bit lang.
func (s *server) requireAssistantAccess(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		var user auth.User
		var access auth.AssistantAccess
		err := auth.ErrInvalidLogin
		if strings.EqualFold(scheme, "Bearer") {
			user, access, err = s.auth.UserByAssistantToken(r.Context(), strings.TrimSpace(token))
		}
		if errors.Is(err, auth.ErrInvalidLogin) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="Homecloud"`)
			http.Error(w, "KI-Zugang nötig", http.StatusUnauthorized)
			return
		}
		if err != nil {
			serverError(w, "KI-Zugang prüfen", err)
			return
		}
		ctx := auth.WithAssistant(auth.WithUser(r.Context(), user), access)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

type assistantPage struct {
	CSRF     string
	Address  string
	Accesses []auth.AssistantAccess
	Levels   []assistantLevel
	NewName  string
	NewToken string // nur direkt nach dem Anlegen
}

type assistantLevel struct {
	Value auth.Level
	Name  string
}

var assistantLevels = []assistantLevel{
	{auth.NoAccess, "Aus"}, {auth.ReadOnly, "Nur lesen"}, {auth.ReadWrite, "Lesen und schreiben"},
}

// writeAssistant schreibt die ganze Seite oder für HTMX nur ihren Inhalt.
func (s *server) writeAssistant(w http.ResponseWriter, r *http.Request, template, name, token string) {
	accesses, err := s.auth.AssistantAccesses(r.Context(), auth.CurrentUser(r.Context()).ID)
	if err != nil {
		serverError(w, "KI-Zugänge laden", err)
		return
	}
	scheme := "http://"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https://"
	}
	s.render(w, http.StatusOK, template, assistantPage{
		csrfToken(r), scheme + r.Host + "/mcp", accesses, assistantLevels, name, token,
	})
}

func (s *server) assistantPage(w http.ResponseWriter, r *http.Request) {
	s.writeAssistant(w, r, "assistant.html", "", "")
}

// readRights liest die beiden Auswahlfelder. Bei false ist die Fehlerantwort
// schon geschickt.
func readRights(w http.ResponseWriter, r *http.Request) (calendar, notes auth.Level, ok bool) {
	read := func(name string) auth.Level {
		n, err := strconv.Atoi(r.PostFormValue(name))
		if err != nil {
			return -1
		}
		return auth.Level(n)
	}
	calendar, notes = read("calendar"), read("notes")
	if !calendar.Valid() || !notes.Valid() {
		http.Error(w, "Unbekanntes Recht.", http.StatusBadRequest)
		return 0, 0, false
	}
	return calendar, notes, true
}

func (s *server) addAssistant(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" || utf8.RuneCountInString(name) > 50 {
		http.Error(w, "Bitte einen Namen für den Zugang eingeben.", http.StatusBadRequest)
		return
	}
	calendar, notes, ok := readRights(w, r)
	if !ok {
		return
	}
	token, err := s.auth.CreateAssistantAccess(r.Context(), auth.CurrentUser(r.Context()).ID,
		auth.AssistantAccess{Name: name, Calendar: calendar, Notes: notes})
	if err != nil {
		serverError(w, "KI-Zugang anlegen", err)
		return
	}
	s.writeAssistant(w, r, "assistant-access", name, token)
}

// changeAssistant führt eine Änderung an einem Zugang des Benutzers aus.
func (s *server) changeAssistant(w http.ResponseWriter, r *http.Request, change func(userID, id int64) error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := change(auth.CurrentUser(r.Context()).ID, id); err != nil {
		serverError(w, "KI-Zugang ändern", err)
		return
	}
	s.writeAssistant(w, r, "assistant-access", "", "")
}

func (s *server) setAssistant(w http.ResponseWriter, r *http.Request) {
	calendar, notes, ok := readRights(w, r)
	if !ok {
		return
	}
	s.changeAssistant(w, r, func(userID, id int64) error {
		return s.auth.SetAssistantRights(r.Context(), userID, id, calendar, notes)
	})
}

func (s *server) removeAssistant(w http.ResponseWriter, r *http.Request) {
	s.changeAssistant(w, r, func(userID, id int64) error {
		return s.auth.RevokeAssistantAccess(r.Context(), userID, id)
	})
}
