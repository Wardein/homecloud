package dashboard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"homecloud/internal/auth"
)

// maxRow begrenzt das Raster nach unten, damit ein fehlerhaftes Layout die
// Seite nicht endlos lang macht.
const maxRow = 1000

// Position ist Platz und Größe einer Instanz in Rasterzellen.
type Position struct {
	ID int64 `json:"id"`
	X  int   `json:"x"`
	Y  int   `json:"y"`
	W  int   `json:"w"`
	H  int   `json:"h"`
}

func (p Position) valid() bool {
	// Erst die Einzelwerte begrenzen, dann kann die Summe nicht überlaufen.
	return p.X >= 0 && p.X < Columns && p.W >= 1 && p.W <= Columns && p.X+p.W <= Columns &&
		p.Y >= 0 && p.Y < maxRow && p.H >= 1 && p.H <= maxRow && p.Y+p.H <= maxRow
}

// SaveLayout speichert die Positionen ganz oder gar nicht. Gehört eine Instanz
// nicht dem Benutzer oder gibt es sie nicht mehr, kommt sql.ErrNoRows.
func (d *Dashboard) SaveLayout(ctx context.Context, userID int64, layout []Position) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range layout {
		res, err := tx.ExecContext(ctx,
			"UPDATE widget_instances SET x = ?, y = ?, w = ?, h = ? WHERE id = ? AND user_id = ?",
			p.X, p.Y, p.W, p.H, p.ID, userID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return sql.ErrNoRows
		}
	}
	return tx.Commit()
}

func (d *Dashboard) putLayout(w http.ResponseWriter, r *http.Request) {
	var layout []Position
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&layout); err != nil {
		http.Error(w, "Ungültiges Layout", http.StatusBadRequest)
		return
	}
	for _, p := range layout {
		if !p.valid() {
			http.Error(w, fmt.Sprintf("Ungültige Position für Widget %d", p.ID), http.StatusBadRequest)
			return
		}
	}
	err := d.SaveLayout(r.Context(), auth.CurrentUser(r.Context()).ID, layout)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		http.Error(w, "Ein Widget gibt es nicht mehr. Bitte die Seite neu laden.", http.StatusConflict)
	case err != nil:
		slog.Error("Layout speichern fehlgeschlagen", "err", err)
		http.Error(w, "Interner Fehler", http.StatusInternalServerError)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// Add legt eine leere Instanz am ersten freien Platz an.
func (d *Dashboard) Add(ctx context.Context, userID int64, widget Widget) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := addInstance(ctx, tx, userID, widget); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *Dashboard) postWidget(w http.ResponseWriter, r *http.Request) {
	widget := d.Widget(r.PostFormValue("type"))
	if widget == nil {
		http.Error(w, "Unbekanntes Widget", http.StatusBadRequest)
		return
	}
	if err := d.Add(r.Context(), auth.CurrentUser(r.Context()).ID, widget); err != nil {
		slog.Error("Widget hinzufügen fehlgeschlagen", "err", err)
		http.Error(w, "Interner Fehler", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/edit", http.StatusSeeOther)
}

// remove löscht die Instanz. Ihre Inhalte räumt die Datenbank über
// ON DELETE CASCADE mit ab.
func (d *Dashboard) remove(w http.ResponseWriter, r *http.Request, inst Instance) error {
	if _, err := d.db.ExecContext(r.Context(), "DELETE FROM widget_instances WHERE id = ?", inst.ID); err != nil {
		return err
	}
	http.Redirect(w, r, "/edit", http.StatusSeeOther)
	return nil
}
