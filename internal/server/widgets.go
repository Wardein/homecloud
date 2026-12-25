package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"homecloud/internal/auth"
	"homecloud/internal/dashboard"
)

// widgetFrame ist der Platzhalter einer Instanz; den Inhalt lädt HTMX nach.
type widgetFrame struct {
	dashboard.Instance
	Title       string
	Column, Row int // CSS zählt Rasterlinien ab 1
}

func newFrame(widget dashboard.Widget, inst dashboard.Instance) *widgetFrame {
	return &widgetFrame{Instance: inst, Title: widget.Title(), Column: inst.X + 1, Row: inst.Y + 1}
}

func (s *server) renderDashboard(w http.ResponseWriter, r *http.Request, name string) {
	user := auth.CurrentUser(r.Context())
	instances, err := s.dash.Instances(r.Context(), user.ID)
	if err != nil {
		serverError(w, "Widgets laden", err)
		return
	}
	var frames []*widgetFrame
	for _, inst := range instances {
		// Widgets, die es im Programm nicht mehr gibt, werden übersprungen.
		if widget := s.dash.Widget(inst.Type); widget != nil && !inst.Hidden {
			frames = append(frames, newFrame(widget, inst))
		}
	}
	s.render(w, http.StatusOK, name, struct {
		CSRF, UserName string
		Widgets        []*widgetFrame
	}{csrfToken(r), user.Name, frames})
}

// menuEntry ist eine Art von Widget im Menü.
type menuEntry struct {
	dashboard.Widget
	Items      []menuItem // leer: noch nie angelegt oder gelöscht
	Repeatable bool
	Warning    string // was beim endgültigen Löschen verloren geht
}

type menuItem struct {
	dashboard.Instance
	Label     string
	Deletable bool
}

// menuPage ist das Widget-Menü. Nach einer Änderung bringt es das neue Widget
// mit oder sagt, welches von der Seite verschwindet.
type menuPage struct {
	Entries []menuEntry
	Editing bool // geöffnet im Bearbeiten-Modus
	Added   *widgetFrame
	Removed int64
}

func (s *server) menuEntries(ctx context.Context, userID int64) ([]menuEntry, error) {
	instances, err := s.dash.Instances(ctx, userID)
	if err != nil {
		return nil, err
	}
	var entries []menuEntry
	for _, widget := range s.dash.Widgets() {
		entry := menuEntry{Widget: widget}
		repeatable, ok := widget.(dashboard.Repeatable)
		entry.Repeatable = ok
		if warner, ok := widget.(dashboard.RemovalWarner); ok {
			entry.Warning = warner.RemovalWarning()
		}
		for _, inst := range instances {
			if inst.Type != widget.Type() {
				continue
			}
			item := menuItem{Instance: inst}
			if entry.Repeatable {
				if item.Label, err = repeatable.Label(ctx, inst); err != nil {
					return nil, err
				}
			}
			entry.Items = append(entry.Items, item)
		}
		// Gelöscht wird nur, was ausgeblendet ist, und nie das einzige Widget
		// einer Art, die es nur einmal gibt: Dort reicht der Schalter.
		for i := range entry.Items {
			entry.Items[i].Deletable = entry.Items[i].Hidden && (entry.Repeatable || len(entry.Items) > 1)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (s *server) writeMenu(w http.ResponseWriter, r *http.Request, page menuPage) {
	var err error
	if page.Entries, err = s.menuEntries(r.Context(), auth.CurrentUser(r.Context()).ID); err != nil {
		serverError(w, "Widget-Menü laden", err)
		return
	}
	if u, err := url.Parse(r.Header.Get("HX-Current-URL")); err == nil {
		page.Editing = u.Path == "/edit"
	}
	s.render(w, http.StatusOK, "widget-menu", page)
}

func (s *server) widgetMenu(w http.ResponseWriter, r *http.Request) {
	s.writeMenu(w, r, menuPage{})
}

func (s *server) addWidget(w http.ResponseWriter, r *http.Request) {
	widget := s.dash.Widget(r.PostFormValue("type"))
	if widget == nil {
		http.Error(w, "Unbekanntes Widget.", http.StatusBadRequest)
		return
	}
	inst, err := s.dash.Add(r.Context(), auth.CurrentUser(r.Context()).ID, widget)
	if err != nil {
		widgetError(w, "Widget hinzufügen", err)
		return
	}
	s.writeMenu(w, r, menuPage{Added: newFrame(widget, inst)})
}

// setWidget blendet ein Widget ein (visible=1) oder aus.
func (s *server) setWidget(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64) // 0 gibt es nicht
	user := auth.CurrentUser(r.Context())
	if r.PostFormValue("visible") != "1" {
		if err := s.dash.Hide(r.Context(), user.ID, id); err != nil {
			widgetError(w, "Widget ausblenden", err)
			return
		}
		s.writeMenu(w, r, menuPage{Removed: id})
		return
	}
	inst, err := s.dash.Show(r.Context(), user.ID, id)
	if err != nil {
		widgetError(w, "Widget einblenden", err)
		return
	}
	page := menuPage{}
	if widget := s.dash.Widget(inst.Type); widget != nil {
		page.Added = newFrame(widget, inst)
	}
	s.writeMenu(w, r, page)
}

func (s *server) deleteWidget(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.dash.Delete(r.Context(), auth.CurrentUser(r.Context()).ID, id); err != nil {
		widgetError(w, "Widget löschen", err)
		return
	}
	s.writeMenu(w, r, menuPage{}) // ausgeblendet, also schon weg von der Seite
}

func widgetError(w http.ResponseWriter, action string, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "Das Widget gibt es nicht mehr. Bitte die Seite neu laden.", http.StatusNotFound)
		return
	}
	serverError(w, action, err)
}
