package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"net/http"
)

const (
	csrfCookie = "homecloud_csrf"
	csrfField  = "csrf_token"
	csrfHeader = "X-CSRF-Token"
)

type csrfKey struct{}

// csrf schützt ändernde Anfragen: Das Token aus dem Cookie muss zusätzlich als
// Header (HTMX) oder Formularfeld kommen. Fremde Seiten können das Cookie zwar
// mitschicken lassen, aber nicht lesen.
func csrf(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var token string
		if c, err := r.Cookie(csrfCookie); err == nil {
			token = c.Value
		}

		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			sent := r.Header.Get(csrfHeader)
			if sent == "" {
				// ParseForm liest nur einfache Formulare. Uploads (multipart)
				// müssen den Header nutzen und werden hier nicht gepuffert.
				if err := r.ParseForm(); err != nil {
					http.Error(w, "Ungültiges Formular", http.StatusBadRequest)
					return
				}
				sent = r.PostForm.Get(csrfField)
			}
			if token == "" || subtle.ConstantTimeCompare([]byte(sent), []byte(token)) != 1 {
				http.Error(w, "Sicherheitstoken ungültig. Bitte die Seite neu laden.", http.StatusForbidden)
				return
			}
		}

		if token == "" {
			token = rand.Text()
			setCookie(w, r, csrfCookie, token, 0)
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), csrfKey{}, token)))
	})
}

func csrfToken(r *http.Request) string {
	token, _ := r.Context().Value(csrfKey{}).(string)
	return token
}
