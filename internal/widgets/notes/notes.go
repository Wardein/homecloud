// Package notes enthält zwei Widgets für Notizen in Markdown: die Liste aller
// Notizen und das Postit, das immer die Notiz mit diesem Namen zeigt.
package notes

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"homecloud/internal/dashboard"
	"homecloud/internal/notes"
	"homecloud/web"
)

type Widget struct {
	db        *sql.DB
	store     *notes.Store
	dash      *dashboard.Dashboard
	templates *template.Template
	postit    bool
}

// New liefert das Widget mit der Liste aller Notizen.
func New(db *sql.DB, dash *dashboard.Dashboard) (*Widget, error) {
	templates, err := web.Templates("widgets/notes.html")
	if err != nil {
		return nil, err
	}
	return &Widget{db: db, store: notes.NewStore(db), dash: dash, templates: templates}, nil
}

// NewPostit liefert das Widget für die Notiz namens "Postit".
func NewPostit(db *sql.DB, dash *dashboard.Dashboard) (*Widget, error) {
	n, err := New(db, dash)
	if err != nil {
		return nil, err
	}
	n.postit = true
	return n, nil
}

func (n *Widget) Type() string {
	if n.postit {
		return "postit"
	}
	return "notes"
}

func (n *Widget) Title() string {
	if n.postit {
		return notes.PostitTitle
	}
	return "Notizen"
}

func (n *Widget) Icon() string {
	if n.postit {
		return "📌"
	}
	return "📝"
}

func (n *Widget) Description() string {
	if n.postit {
		return "Ein Zettel, der immer offen ist"
	}
	return "Überschriften aller Notizen"
}

func (*Widget) DefaultConfig() json.RawMessage { return json.RawMessage("{}") }
func (*Widget) DefaultSize() (w, h int)        { return 6, 4 }

func (n *Widget) Routes(mux *http.ServeMux) {
	path := "/w/{id}/" + n.Type()
	mux.HandleFunc("GET "+path+"/{note}", n.dash.Handle(n, n.showNote))
	mux.HandleFunc("GET "+path+"/{note}/edit", n.dash.Handle(n, n.withNote(n.editForm)))
	// Diese drei ruft notes.js auf; sie antworten mit saveResult.
	mux.HandleFunc("POST "+path, n.dash.Handle(n, n.create))
	mux.HandleFunc("PUT "+path+"/{note}", n.dash.Handle(n, n.withNote(n.update)))
	mux.HandleFunc("PUT "+path+"/{note}/task", n.dash.Handle(n, n.withNote(n.checkTask)))
	if !n.postit {
		mux.HandleFunc("GET "+path+"/new", n.dash.Handle(n, n.newForm))
		mux.HandleFunc("PUT "+path+"/{note}/pin", n.dash.Handle(n, n.withNote(n.pin)))
		mux.HandleFunc("DELETE "+path+"/{note}", n.dash.Handle(n, n.withNote(n.delete)))
	}
}

type note = notes.Note

// noteView ist eine einzelne Notiz in einer Widget-Instanz, zum Lesen oder im
// Formular. Eine neue Notiz hat die ID 0.
type noteView struct {
	note
	InstanceID int64
	Path       string // Adresse der Notiz-Aktionen dieser Instanz
	Postit     bool
	HTML       template.HTML
	Focus      bool // Schreibmarke gleich ins Textfeld setzen
}

func (n *Widget) view(inst dashboard.Instance, shown note) noteView {
	return noteView{
		note:       shown,
		InstanceID: inst.ID,
		Path:       fmt.Sprintf("/w/%d/%s", inst.ID, n.Type()),
		Postit:     n.postit,
	}
}

func (n *Widget) Render(ctx context.Context, inst dashboard.Instance) (template.HTML, error) {
	var name string
	var data any
	var err error
	if n.postit {
		name, data, err = n.renderPostit(ctx, inst)
	} else {
		name = "list"
		var list []note
		list, err = n.store.List(ctx, inst.UserID)
		data = struct {
			InstanceID int64
			Notes      []note
		}{inst.ID, list}
	}
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	err = n.templates.ExecuteTemplate(&buf, name, data)
	return template.HTML(buf.String()), err
}

// renderPostit zeigt die Notiz namens "Postit" oder, wenn es sie noch nicht
// gibt, ein leeres Blatt zum Losschreiben.
func (n *Widget) renderPostit(ctx context.Context, inst dashboard.Instance) (string, any, error) {
	saved, err := n.store.Postit(ctx, inst.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		return "form", n.view(inst, note{Title: notes.PostitTitle}), nil
	}
	if err != nil {
		return "", nil, err
	}
	view := n.view(inst, saved)
	view.HTML, err = renderMarkdown(saved.Body)
	return "note", view, err
}

// showNote zeigt eine Notiz. Wurde sie inzwischen gelöscht, erscheint wieder
// der Grundzustand des Widgets.
func (n *Widget) showNote(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	saved, err := n.find(r, inst)
	if errors.Is(err, sql.ErrNoRows) {
		return n.dash.WriteInstance(w, r, inst)
	}
	if err != nil {
		return err
	}
	return n.writeNote(w, inst, saved)
}

func (n *Widget) writeNote(w http.ResponseWriter, inst dashboard.Instance, saved note) error {
	view := n.view(inst, saved)
	var err error
	if view.HTML, err = renderMarkdown(saved.Body); err != nil {
		return err
	}
	return n.write(w, "note", view)
}

func (n *Widget) newForm(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	return n.editForm(w, r, inst, note{})
}

func (n *Widget) editForm(w http.ResponseWriter, _ *http.Request, inst dashboard.Instance, saved note) error {
	view := n.view(inst, saved)
	view.Focus = true
	return n.write(w, "form", view)
}

func (n *Widget) pin(w http.ResponseWriter, r *http.Request, inst dashboard.Instance, saved note) error {
	saved.Pinned = r.PostFormValue("pinned") == "1"
	// updated_at bleibt: Anheften ändert den Inhalt nicht.
	if _, err := n.db.ExecContext(r.Context(),
		"UPDATE notes SET pinned = ? WHERE id = ?", saved.Pinned, saved.ID); err != nil {
		return err
	}
	return n.writeNote(w, inst, saved)
}

func (n *Widget) delete(w http.ResponseWriter, r *http.Request, inst dashboard.Instance, saved note) error {
	if _, err := n.db.ExecContext(r.Context(), "DELETE FROM notes WHERE id = ?", saved.ID); err != nil {
		return err
	}
	return n.dash.WriteInstance(w, r, inst)
}

// saveResult sagt dem Browser, auf welchem Stand er weiterschreibt.
type saveResult struct {
	ID   int64  `json:"id"`
	Base string `json:"base"`
}

func writeSaved(w http.ResponseWriter, saved note) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(saveResult{saved.ID, saved.Base()})
}

func (n *Widget) create(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	in, ok := n.readForm(w, r)
	if !ok {
		return nil
	}
	saved, err := n.store.Create(r.Context(), inst.UserID, in, n.postit)
	if errors.Is(err, notes.ErrConflict) {
		return writeConflict(w)
	}
	if err != nil {
		return err
	}
	return writeSaved(w, saved)
}

func (n *Widget) update(w http.ResponseWriter, r *http.Request, _ dashboard.Instance, saved note) error {
	in, ok := n.readForm(w, r)
	if !ok {
		return nil
	}
	return n.save(w, r, saved, in)
}

func (n *Widget) checkTask(w http.ResponseWriter, r *http.Request, _ dashboard.Instance, saved note) error {
	index, err := strconv.Atoi(r.PostFormValue("task"))
	if err != nil {
		http.Error(w, "Ungültiger Haken", http.StatusBadRequest)
		return nil
	}
	body, err := setTask(saved.Body, index, r.PostFormValue("checked") == "1")
	if errors.Is(err, errNoTask) {
		return writeConflict(w)
	}
	if err != nil {
		return err
	}
	return n.save(w, r, saved, saved.WithBody(body))
}

// save schreibt Titel und Text aus in, sofern der Browser vom gespeicherten
// Stand ausging und niemand dazwischenkam.
func (n *Widget) save(w http.ResponseWriter, r *http.Request, saved, in note) error {
	if r.PostForm.Get("base") != saved.Base() {
		return writeConflict(w)
	}
	saved, err := n.store.Update(r.Context(), saved, in)
	if errors.Is(err, notes.ErrConflict) {
		return writeConflict(w)
	}
	if err != nil {
		return err
	}
	return writeSaved(w, saved)
}

func writeConflict(w http.ResponseWriter) error {
	http.Error(w, "Die Notiz wurde inzwischen woanders geändert. Kopiere bei Bedarf deinen Text und lade die Seite neu.", http.StatusConflict)
	return nil
}

func (n *Widget) write(w http.ResponseWriter, name string, data any) error {
	return dashboard.WriteTemplate(w, http.StatusOK, n.templates, name, data)
}

// readForm liest Titel und Text. Ohne Titel dient die erste Textzeile, im
// Postit steht er fest. Bei false ist die Fehlerantwort schon geschickt.
func (n *Widget) readForm(w http.ResponseWriter, r *http.Request) (note, bool) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Die Notiz ist zu groß oder ungültig.", http.StatusBadRequest)
		return note{}, false
	}
	in := note{
		Title: strings.TrimSpace(r.PostForm.Get("title")),
		// Formulare schicken Zeilenumbrüche als CRLF.
		Body: strings.ReplaceAll(r.PostForm.Get("body"), "\r\n", "\n"),
	}
	if n.postit {
		in.Title = notes.PostitTitle
	} else if in.Title == "" {
		in.Title = notes.TitleFromBody(in.Body)
	}
	return in, true
}

// find lädt die Notiz aus dem Pfad, sofern sie dem Benutzer gehört.
func (n *Widget) find(r *http.Request, inst dashboard.Instance) (note, error) {
	id, err := strconv.ParseInt(r.PathValue("note"), 10, 64)
	if err != nil {
		return note{}, errors.Join(sql.ErrNoRows, err)
	}
	return n.store.Get(r.Context(), inst.UserID, id)
}

func (n *Widget) withNote(next func(http.ResponseWriter, *http.Request, dashboard.Instance, note) error) dashboard.InstanceHandler {
	return func(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
		saved, err := n.find(r, inst)
		if err != nil {
			return err
		}
		return next(w, r, inst, saved)
	}
}
