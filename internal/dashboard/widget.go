// Package dashboard verwaltet die Widgets und ihre Anordnung.
package dashboard

import (
	"context"
	"database/sql"
	"encoding/json"
	"html/template"
	"net/http"
)

// Widget ist eine Art von Widget.
type Widget interface {
	Type() string                   // "links", "notes", ...
	Title() string                  // Anzeigename
	Icon() string                   // Emoji fürs Widget-Menü
	Description() string            // kurzer Satz fürs Widget-Menü
	DefaultConfig() json.RawMessage // z. B. Ort fürs Wetter
	DefaultSize() (w, h int)        // Rasterzellen
	Render(ctx context.Context, inst Instance) (template.HTML, error)
	// Routes meldet eigene Aktionen an. Die Pfade beginnen mit
	// /w/{id}/<Type> und laufen über Dashboard.Handle.
	Routes(mux *http.ServeMux)
}

// Seeder können Widgets erfüllen, die beim ersten automatischen Anlegen
// Startinhalte mitbringen. host ist der Name, unter dem der Browser den Pi
// aufgerufen hat.
type Seeder interface {
	Seed(ctx context.Context, tx *sql.Tx, instanceID int64, host string) error
}

// Repeatable können Widgets erfüllen, von denen mehrere sinnvoll sind, z. B.
// das Wetter an zwei Orten. Label unterscheidet sie im Widget-Menü.
type Repeatable interface {
	Label(ctx context.Context, inst Instance) (string, error)
}

// RemovalWarner können Widgets erfüllen, deren Inhalte beim endgültigen Löschen
// verloren gehen. Der Text erscheint in der Rückfrage.
type RemovalWarner interface {
	RemovalWarning() string
}

// Instance ist ein Widget auf der Seite eines Benutzers.
type Instance struct {
	ID         int64
	UserID     int64
	Type       string
	X, Y, W, H int
	Config     json.RawMessage
	Hidden     bool // liegt nicht auf der Seite, behält aber alles
}
