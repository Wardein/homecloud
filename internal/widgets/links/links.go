// Package links zeigt Kacheln mit Links zu anderen Diensten.
package links

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"homecloud/internal/dashboard"
	"homecloud/web"
)

type Widget struct {
	db        *sql.DB
	dash      *dashboard.Dashboard
	templates *template.Template
	checker   *checker
}

func New(db *sql.DB, dash *dashboard.Dashboard) (*Widget, error) {
	templates, err := web.Templates("widgets/links.html")
	if err != nil {
		return nil, err
	}
	return &Widget{db: db, dash: dash, templates: templates, checker: newChecker()}, nil
}

func (*Widget) Type() string                   { return "links" }
func (*Widget) Title() string                  { return "Links" }
func (*Widget) Icon() string                   { return "🔗" }
func (*Widget) Description() string            { return "Kacheln zu deinen Diensten" }
func (*Widget) DefaultConfig() json.RawMessage { return json.RawMessage("{}") }
func (*Widget) DefaultSize() (w, h int)        { return 6, 3 }

// Label nennt die ersten Links, damit sich mehrere Widgets unterscheiden lassen.
func (l *Widget) Label(ctx context.Context, inst dashboard.Instance) (string, error) {
	list, err := l.list(ctx, inst.ID)
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return "Noch ohne Links", nil
	}
	var names []string
	for _, link := range list[:min(len(list), 3)] {
		names = append(names, link.Name)
	}
	return strings.Join(names, ", "), nil
}

// RemovalWarning weist darauf hin, dass die Links zum Widget gehören.
func (*Widget) RemovalWarning() string { return "Die Links darin werden mitgelöscht." }

// Seed legt Kacheln für die Dienste an, die schon auf dem Pi laufen.
func (*Widget) Seed(ctx context.Context, tx *sql.Tx, instanceID int64, host string) error {
	for _, l := range []link{
		{Name: "Jellyfin", URL: "http://" + net.JoinHostPort(host, "8096"), Icon: "🎬", CheckStatus: true},
		{Name: "Cockpit", URL: "https://" + net.JoinHostPort(host, "9090"), Icon: "🛠️", CheckStatus: true},
	} {
		if err := insert(ctx, tx, instanceID, l); err != nil {
			return err
		}
	}
	return nil
}

func (l *Widget) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /w/{id}/links/edit", l.dash.Handle(l, l.edit))
	mux.HandleFunc("POST /w/{id}/links", l.dash.Handle(l, l.create))
	mux.HandleFunc("PUT /w/{id}/links/{link}", l.dash.Handle(l, l.update))
	mux.HandleFunc("DELETE /w/{id}/links/{link}", l.dash.Handle(l, l.delete))
	mux.HandleFunc("GET /w/{id}/links/{link}/status", l.dash.Handle(l, l.status))
}

type link struct {
	ID          int64
	Name        string
	URL         string
	Icon        string
	CheckStatus bool
	Error       string // Eingabefehler im Bearbeiten-Formular
}

// Symbol ist das Icon oder ersatzweise der erste Buchstabe des Namens.
func (l link) Symbol() string {
	if l.Icon != "" {
		return l.Icon
	}
	r, _ := utf8.DecodeRuneInString(l.Name)
	return strings.ToUpper(string(r))
}

type view struct {
	InstanceID int64
	Links      []link
	New        link // Eingaben im Formular für einen neuen Link
}

func (l *Widget) Render(ctx context.Context, inst dashboard.Instance) (template.HTML, error) {
	list, err := l.list(ctx, inst.ID)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	err = l.templates.ExecuteTemplate(&buf, "view", view{InstanceID: inst.ID, Links: list})
	return template.HTML(buf.String()), err
}

func (l *Widget) edit(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	return l.writeEdit(w, r, inst, link{CheckStatus: true})
}

// writeEdit zeigt das Bearbeiten-Formular. Trägt submitted einen Fehler, bleiben
// dessen Eingaben stehen.
func (l *Widget) writeEdit(w http.ResponseWriter, r *http.Request, inst dashboard.Instance, submitted link) error {
	list, err := l.list(r.Context(), inst.ID)
	if err != nil {
		return err
	}
	v := view{InstanceID: inst.ID, Links: list, New: link{CheckStatus: true}}
	if submitted.ID == 0 {
		v.New = submitted
	}
	for i := range list {
		if list[i].ID == submitted.ID {
			list[i] = submitted
		}
	}
	status := http.StatusOK
	if submitted.Error != "" {
		status = http.StatusUnprocessableEntity
	}
	return dashboard.WriteTemplate(w, status, l.templates, "edit", v)
}

func (l *Widget) create(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	in := readForm(r)
	if in.Error != "" {
		return l.writeEdit(w, r, inst, in)
	}
	if err := insert(r.Context(), l.db, inst.ID, in); err != nil {
		return err
	}
	return l.edit(w, r, inst)
}

func (l *Widget) update(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	saved, err := l.find(r, inst)
	if err != nil {
		return err
	}
	in := readForm(r)
	in.ID = saved.ID
	if in.Error != "" {
		return l.writeEdit(w, r, inst, in)
	}
	_, err = l.db.ExecContext(r.Context(),
		"UPDATE links SET name = ?, url = ?, icon = ?, check_status = ? WHERE id = ?",
		in.Name, in.URL, in.Icon, in.CheckStatus, in.ID)
	if err != nil {
		return err
	}
	return l.edit(w, r, inst)
}

func (l *Widget) delete(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	saved, err := l.find(r, inst)
	if err != nil {
		return err
	}
	if _, err := l.db.ExecContext(r.Context(), "DELETE FROM links WHERE id = ?", saved.ID); err != nil {
		return err
	}
	return l.edit(w, r, inst)
}

func (l *Widget) status(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	saved, err := l.find(r, inst)
	if err != nil {
		return err
	}
	return dashboard.WriteTemplate(w, http.StatusOK, l.templates, "status", l.checker.reachable(r.Context(), saved.URL))
}

func readForm(r *http.Request) link {
	in := link{
		Name:        strings.TrimSpace(r.PostFormValue("name")),
		URL:         strings.TrimSpace(r.PostFormValue("url")),
		Icon:        strings.TrimSpace(r.PostFormValue("icon")),
		CheckStatus: r.PostFormValue("check_status") != "",
	}
	u, err := url.Parse(in.URL)
	switch {
	case in.Name == "":
		in.Error = "Bitte einen Namen angeben."
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "":
		in.Error = "Die Adresse muss mit http:// oder https:// beginnen."
	}
	return in
}

const selectLinks = "SELECT id, name, url, icon, check_status FROM links WHERE instance_id = ?"

func scan(row interface{ Scan(...any) error }) (link, error) {
	var l link
	err := row.Scan(&l.ID, &l.Name, &l.URL, &l.Icon, &l.CheckStatus)
	return l, err
}

func (l *Widget) list(ctx context.Context, instanceID int64) ([]link, error) {
	rows, err := l.db.QueryContext(ctx, selectLinks+" ORDER BY sort, id", instanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []link
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

// find lädt den Link aus dem Pfad, sofern er zu dieser Instanz gehört.
func (l *Widget) find(r *http.Request, inst dashboard.Instance) (link, error) {
	id, err := strconv.ParseInt(r.PathValue("link"), 10, 64)
	if err != nil {
		return link{}, errors.Join(sql.ErrNoRows, err)
	}
	return scan(l.db.QueryRowContext(r.Context(), selectLinks+" AND id = ?", inst.ID, id))
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func insert(ctx context.Context, db execer, instanceID int64, l link) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO links (instance_id, name, url, icon, check_status, sort)
		VALUES (?1, ?2, ?3, ?4, ?5, (SELECT coalesce(max(sort), 0) + 1 FROM links WHERE instance_id = ?1))`,
		instanceID, l.Name, l.URL, l.Icon, l.CheckStatus)
	return err
}
