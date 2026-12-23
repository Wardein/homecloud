// Package web enthält Templates und statische Dateien, eingebettet ins Binary.
package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html/template"
	"io/fs"
	"net/http"
)

//go:embed templates static
var files embed.FS

// Templates parst die angegebenen Dateien unter templates/.
func Templates(patterns ...string) (*template.Template, error) {
	sub, err := fs.Sub(files, "templates")
	if err != nil {
		return nil, err
	}
	return template.New("").Funcs(template.FuncMap{"asset": asset}).ParseFS(sub, patterns...)
}

// asset liefert die URL einer statischen Datei mit ihrem Inhalts-Hash. So darf
// der Browser sie dauerhaft behalten und holt sie nach einem Update trotzdem neu.
func asset(name string) (string, error) {
	content, err := files.ReadFile("static/" + name)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(content)
	return "/static/" + name + "?v=" + hex.EncodeToString(sum[:6]), nil
}

// Static liefert die Dateien unter /static/ aus.
func Static() http.Handler {
	next := http.FileServerFS(files)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("v") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		next.ServeHTTP(w, r)
	})
}
