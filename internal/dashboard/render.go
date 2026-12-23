package dashboard

import (
	"bytes"
	"html/template"
	"net/http"
)

// WriteTemplate schickt einen HTML-Teil an den Browser. Schlägt das Template
// fehl, ist noch nichts geschrieben und der Fehler kann gemeldet werden.
func WriteTemplate(w http.ResponseWriter, status int, t *template.Template, name string, data any) error {
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, data); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
	return nil
}
