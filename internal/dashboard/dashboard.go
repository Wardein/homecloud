package dashboard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"homecloud/internal/auth"
)

// Columns ist die Breite des Rasters. app.css verwendet denselben Wert.
const Columns = 12

type Dashboard struct {
	db      *sql.DB
	widgets []Widget // in Reihenfolge der Registrierung
}

func New(db *sql.DB) *Dashboard {
	return &Dashboard{db: db}
}

// Register meldet ein Widget an. Das muss vor Routes geschehen.
func (d *Dashboard) Register(w Widget) {
	if d.Widget(w.Type()) != nil {
		panic("Widget doppelt registriert: " + w.Type())
	}
	d.widgets = append(d.widgets, w)
}

// Widgets liefert alle angemeldeten Widgets.
func (d *Dashboard) Widgets() []Widget {
	return d.widgets
}

// Widget liefert das Widget zum Typ oder nil.
func (d *Dashboard) Widget(typ string) Widget {
	for _, w := range d.widgets {
		if w.Type() == typ {
			return w
		}
	}
	return nil
}

// Routes meldet die Routen des Dashboards und aller Widgets an. Sie setzen
// einen angemeldeten Benutzer voraus.
func (d *Dashboard) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /w/{id}", d.handle("", func(w http.ResponseWriter, r *http.Request, inst Instance) error {
		return d.WriteInstance(w, r, inst)
	}))
	mux.HandleFunc("PUT /api/layout", d.putLayout)
	for _, w := range d.widgets {
		w.Routes(mux)
	}
}

// WriteInstance schickt den aktuellen Inhalt der Instanz.
func (d *Dashboard) WriteInstance(w http.ResponseWriter, r *http.Request, inst Instance) error {
	widget := d.Widget(inst.Type)
	if widget == nil {
		return fmt.Errorf("unbekanntes Widget %q", inst.Type)
	}
	html, err := widget.Render(r.Context(), inst)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, string(html))
	return nil
}

// InstanceHandler bearbeitet eine Anfrage an eine Instanz. Ein Fehler wird
// protokolliert und als "Interner Fehler" beantwortet, sql.ErrNoRows als 404.
// Der Handler darf dann noch nichts geschrieben haben.
type InstanceHandler func(w http.ResponseWriter, r *http.Request, inst Instance) error

// Handle lädt die Instanz aus dem Pfadteil {id} und prüft, dass sie dem
// angemeldeten Benutzer gehört und zum Widget passt.
func (d *Dashboard) Handle(widget Widget, next InstanceHandler) http.HandlerFunc {
	return d.handle(widget.Type(), next)
}

func (d *Dashboard) handle(typ string, next InstanceHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		inst, err := scanInstance(d.db.QueryRowContext(r.Context(),
			selectInstances+" WHERE user_id = ? AND id = ?", auth.CurrentUser(r.Context()).ID, id))
		if err == nil && typ != "" && inst.Type != typ {
			err = sql.ErrNoRows
		}
		if err == nil {
			err = next(w, r, inst)
		}
		switch {
		case errors.Is(err, sql.ErrNoRows):
			http.NotFound(w, r)
		case err != nil:
			slog.Error("Widget fehlgeschlagen", "path", r.URL.Path, "err", err)
			http.Error(w, "Interner Fehler", http.StatusInternalServerError)
		}
	}
}

const selectInstances = "SELECT id, user_id, type, x, y, w, h, config, hidden FROM widget_instances"

func scanInstance(row interface{ Scan(...any) error }) (Instance, error) {
	var i Instance
	var config string
	err := row.Scan(&i.ID, &i.UserID, &i.Type, &i.X, &i.Y, &i.W, &i.H, &config, &i.Hidden)
	i.Config = []byte(config)
	return i, err
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func listInstances(ctx context.Context, q querier, userID int64) ([]Instance, error) {
	rows, err := q.QueryContext(ctx, selectInstances+" WHERE user_id = ? ORDER BY y, x, id", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Instance
	for rows.Next() {
		inst, err := scanInstance(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, inst)
	}
	return list, rows.Err()
}

// Instances liefert alle Widgets des Benutzers von oben links nach unten
// rechts, auch die ausgeblendeten.
func (d *Dashboard) Instances(ctx context.Context, userID int64) ([]Instance, error) {
	return listInstances(ctx, d.db, userID)
}

// AddDefaults legt jeden Widget-Typ einmal an, den der Benutzer noch nie
// automatisch bekommen hat.
func (d *Dashboard) AddDefaults(ctx context.Context, userID int64, host string) error {
	// Der Normalfall "nichts zu tun" kommt ohne Schreibzugriff aus.
	var known int
	err := d.db.QueryRowContext(ctx, "SELECT count(*) FROM widget_defaults WHERE user_id = ?", userID).Scan(&known)
	if err != nil || known >= len(d.widgets) {
		return err
	}

	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, widget := range d.widgets {
		res, err := tx.ExecContext(ctx,
			"INSERT INTO widget_defaults (user_id, type) VALUES (?, ?) ON CONFLICT DO NOTHING", userID, widget.Type())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			continue
		}
		inst, err := addInstance(ctx, tx, userID, widget)
		if err != nil {
			return err
		}
		if seeder, ok := widget.(Seeder); ok {
			if err := seeder.Seed(ctx, tx, inst.ID, host); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func addInstance(ctx context.Context, tx *sql.Tx, userID int64, widget Widget) (Instance, error) {
	existing, err := listInstances(ctx, tx, userID)
	if err != nil {
		return Instance{}, err
	}
	inst := Instance{UserID: userID, Type: widget.Type(), Config: widget.DefaultConfig()}
	inst.W, inst.H = widget.DefaultSize()
	inst.X, inst.Y = freeSpot(existing, inst.W, inst.H)
	res, err := tx.ExecContext(ctx,
		"INSERT INTO widget_instances (user_id, type, x, y, w, h, config) VALUES (?, ?, ?, ?, ?, ?, ?)",
		userID, inst.Type, inst.X, inst.Y, inst.W, inst.H, string(inst.Config))
	if err != nil {
		return Instance{}, err
	}
	inst.ID, err = res.LastInsertId()
	return inst, err
}

// freeSpot sucht zeilenweise den ersten Platz, an dem w×h Zellen frei sind.
// Ausgeblendete Widgets belegen keinen.
func freeSpot(existing []Instance, w, h int) (x, y int) {
	w = min(w, Columns)
	for y := 0; ; y++ {
		for x := 0; x+w <= Columns; x++ {
			if isFree(existing, x, y, w, h) {
				return x, y
			}
		}
	}
}

func isFree(existing []Instance, x, y, w, h int) bool {
	for _, e := range existing {
		if !e.Hidden && x < e.X+e.W && e.X < x+w && y < e.Y+e.H && e.Y < y+h {
			return false
		}
	}
	return true
}

// SetConfig speichert die Einstellungen einer Instanz.
func (d *Dashboard) SetConfig(ctx context.Context, instanceID int64, config any) error {
	b, err := json.Marshal(config)
	if err != nil {
		return err
	}
	_, err = d.db.ExecContext(ctx, "UPDATE widget_instances SET config = ? WHERE id = ?", string(b), instanceID)
	return err
}
