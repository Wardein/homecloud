// Package notes enthält zwei Widgets für Notizen in Markdown: die Liste aller
// Notizen und das Postit, das immer die Notiz mit diesem Namen zeigt.
package notes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"homecloud/internal/dashboard"
	"homecloud/web"
)

// postitTitle ist der Name der Notiz, die das Postit-Widget zeigt.
const postitTitle = "Postit"

type Widget struct {
	db        *sql.DB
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
	return &Widget{db: db, dash: dash, templates: templates}, nil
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
		return postitTitle
	}
	return "Notizen"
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

type note struct {
	ID      int64
	Title   string
	Body    string
	Pinned  bool
	Updated time.Time
}

// OwnTitle ist der Titel, sofern er nicht nur aus der ersten Textzeile stammt.
// Sonst stünde er in der Notiz doppelt und bliebe beim Bearbeiten veraltet stehen.
// Der Name des Postits ist immer ein eigener, sonst ginge er beim Schreiben verloren.
func (n note) OwnTitle() string {
	if n.Title == titleFromBody(n.Body) && !n.isPostit() {
		return ""
	}
	return n.Title
}

func (n note) isPostit() bool { return strings.EqualFold(n.Title, postitTitle) }

// Base kennzeichnet den Stand von Titel und Text. Der Browser schickt ihn beim
// Speichern mit; so fällt auf, wenn die Notiz woanders geändert wurde.
func (n note) Base() string {
	sum := sha256.Sum256([]byte(n.Title + "\x00" + n.Body))
	return hex.EncodeToString(sum[:8])
}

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
		list, err = n.list(ctx, inst.UserID)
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
	saved, err := scan(n.db.QueryRowContext(ctx,
		selectNotes+" AND title = ? COLLATE NOCASE ORDER BY id LIMIT 1", inst.UserID, postitTitle))
	if errors.Is(err, sql.ErrNoRows) {
		return "form", n.view(inst, note{Title: postitTitle}), nil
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
	// Das Postit gibt es nur einmal, auch wenn zwei leere Blätter offen waren.
	res, err := n.db.ExecContext(r.Context(), `
		INSERT INTO notes (user_id, title, body, updated_at)
		SELECT ?1, ?2, ?3, ?4
		WHERE NOT ?5 OR NOT EXISTS (SELECT 1 FROM notes WHERE user_id = ?1 AND title = ?2 COLLATE NOCASE)`,
		inst.UserID, in.Title, in.Body, time.Now().Unix(), n.postit)
	if err != nil {
		return err
	}
	if count, err := res.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return writeConflict(w)
	}
	if in.ID, err = res.LastInsertId(); err != nil {
		return err
	}
	return writeSaved(w, in)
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
	in := note{Title: saved.Title, Body: body}
	if saved.OwnTitle() == "" {
		in.Title = titleFromBody(body)
	}
	return n.save(w, r, saved, in)
}

// save schreibt Titel und Text aus in, sofern der Browser vom gespeicherten
// Stand ausging und niemand dazwischenkam.
func (n *Widget) save(w http.ResponseWriter, r *http.Request, saved, in note) error {
	if r.PostForm.Get("base") != saved.Base() {
		return writeConflict(w)
	}
	res, err := n.db.ExecContext(r.Context(),
		"UPDATE notes SET title = ?, body = ?, updated_at = ? WHERE id = ? AND title = ? AND body = ?",
		in.Title, in.Body, time.Now().Unix(), saved.ID, saved.Title, saved.Body)
	if err != nil {
		return err
	}
	if count, err := res.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return writeConflict(w)
	}
	in.ID = saved.ID
	return writeSaved(w, in)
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
		in.Title = postitTitle
	} else if in.Title == "" {
		in.Title = titleFromBody(in.Body)
	}
	return in, true
}

// listPrefix sind Listen- und Überschriftzeichen am Zeilenanfang.
var listPrefix = regexp.MustCompile(`^(?:[#>\-*+\s]|\d+[.)]\s|\[[ xX]\]\s)+`)

// inlineMarks sind die Zeichen der Werkzeugleiste; im Titel stören sie nur.
var inlineMarks = strings.NewReplacer("**", "", "~~", "", "==", "")

func titleFromBody(body string) string {
	const maxLength = 60
	line, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	title := []rune(strings.TrimSpace(listPrefix.ReplaceAllString(inlineMarks.Replace(line)+" ", "")))
	if len(title) > maxLength {
		return string(title[:maxLength]) + "…"
	}
	if len(title) == 0 && line != "" {
		return "Ohne Titel" // etwa eine Notiz, die mit einer Trennlinie beginnt
	}
	return string(title)
}

const selectNotes = "SELECT id, title, body, pinned, updated_at FROM notes WHERE user_id = ?"

func scan(row interface{ Scan(...any) error }) (note, error) {
	var n note
	var updated int64
	err := row.Scan(&n.ID, &n.Title, &n.Body, &n.Pinned, &updated)
	n.Updated = time.Unix(updated, 0)
	return n, err
}

func (n *Widget) list(ctx context.Context, userID int64) ([]note, error) {
	rows, err := n.db.QueryContext(ctx, selectNotes+" ORDER BY pinned DESC, updated_at DESC, id DESC", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []note
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

// find lädt die Notiz aus dem Pfad, sofern sie dem Benutzer gehört.
func (n *Widget) find(r *http.Request, inst dashboard.Instance) (note, error) {
	id, err := strconv.ParseInt(r.PathValue("note"), 10, 64)
	if err != nil {
		return note{}, errors.Join(sql.ErrNoRows, err)
	}
	return scan(n.db.QueryRowContext(r.Context(), selectNotes+" AND id = ?", inst.UserID, id))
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
