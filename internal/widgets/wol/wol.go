// Package wol zeigt das Wake-on-LAN-Widget: eine Liste eigener Geräte,
// die ein Klick per MAGIC-Paket aufweckt. Ein Scan unter den Einstellungen
// findet die Geräte, die zuletzt im Netz unterwegs waren.
package wol

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"homecloud/internal/dashboard"
	"homecloud/web"
)

type Widget struct {
	db        *sql.DB
	dash      *dashboard.Dashboard
	templates *template.Template
	// Die drei Funktionen sind der Anteil am Netz. Tests setzen sie um.
	scannen func(context.Context) ([]Fund, error)
	wecken  func(net.HardwareAddr, string, int) ([]string, error)
	laeuft  func(string) bool
}

func New(db *sql.DB, dash *dashboard.Dashboard) (*Widget, error) {
	templates, err := web.Templates("widgets/wol.html")
	if err != nil {
		return nil, err
	}
	return &Widget{db: db, dash: dash, templates: templates,
		scannen: scant, wecken: wecken, laeuft: laeuft}, nil
}

func (*Widget) Type() string                   { return "wol" }
func (*Widget) Title() string                  { return "Wake on LAN" }
func (*Widget) DefaultConfig() json.RawMessage { return json.RawMessage("{}") }
func (*Widget) DefaultSize() (w, h int)        { return 6, 3 }

// RemovalWarning weist darauf hin, dass die Geräteliste zum Widget gehört.
func (*Widget) RemovalWarning() string { return "Die Geräteliste wird mitgelöscht." }

func (w *Widget) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /w/{id}/wol/edit", w.dash.Handle(w, w.edit))
	mux.HandleFunc("POST /w/{id}/wol", w.dash.Handle(w, w.create))
	mux.HandleFunc("PUT /w/{id}/wol/{dev}", w.dash.Handle(w, w.update))
	mux.HandleFunc("DELETE /w/{id}/wol/{dev}", w.dash.Handle(w, w.delete))
	mux.HandleFunc("GET /w/{id}/wol/{dev}/status", w.dash.Handle(w, w.status))
	mux.HandleFunc("POST /w/{id}/wol/{dev}/wake", w.dash.Handle(w, w.wake))
	mux.HandleFunc("POST /w/{id}/wol/scan", w.dash.Handle(w, w.scan))
}

type gerät struct {
	ID     int64
	Name   string
	Icon   string
	MAC    string
	IP     string
	Port   int
	Fehler string // Eingabefehler im Bearbeiten-Formular
}

// Symbol ist der Sprite-Schlüssel: eingestelltes Icon, sonst der erratenen
// Geräteart oder dem Herstellerlogo entsprechend.
func (g gerät) Symbol() string {
	if symbolBekannt(g.Icon) {
		return g.Icon
	}
	return iconFür(g.MAC, typAus(g.Name, g.MAC))
}

// GeräteArten und HerstellerArten speisen die Symbolauswahl im Formular.
// (html/template kann nur Methoden am mitgegebenen Wert aufrufen – deshalb
// hängen sie am Gerät und nicht an einem eigenen Datentyp.)
func (gerät) GeräteArten() []Iconart     { return geräteArten }
func (gerät) HerstellerArten() []Iconart { return herstellerArten }

type ansicht struct {
	InstanceID int64
	Geräte     []gerät
	Neu        gerät
	Hinweis    string // kurze Rückmeldung nach einem Weckruf
}

type scanansicht struct {
	InstanceID int64
	Gefunden   []Fund
	Fehler     string // die Nachbartabelle war nicht zu lesen
}

func (w *Widget) Render(ctx context.Context, inst dashboard.Instance) (template.HTML, error) {
	var buf bytes.Buffer
	err := w.templates.ExecuteTemplate(&buf, "view", w.ansicht(ctx, inst))
	return template.HTML(buf.String()), err
}

// ansicht lädt die Geräteliste für die Kachel.
func (w *Widget) ansicht(ctx context.Context, inst dashboard.Instance) ansicht {
	liste, err := w.list(ctx, inst.ID)
	if err != nil {
		slog.Error("Geräteliste laden", "err", err)
	}
	return ansicht{InstanceID: inst.ID, Geräte: liste, Neu: gerät{Port: 9}}
}

func (w *Widget) edit(rw http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	return w.writeEdit(rw, r, inst, gerät{})
}

// writeEdit zeigt das Bearbeiten-Formular. Trägt submitted einen Fehler,
// bleiben dessen Eingaben stehen.
func (w *Widget) writeEdit(rw http.ResponseWriter, r *http.Request, inst dashboard.Instance, submitted gerät) error {
	v := w.ansicht(r.Context(), inst)
	if submitted.ID == 0 {
		v.Neu = submitted
	}
	for i := range v.Geräte {
		if v.Geräte[i].ID == submitted.ID {
			v.Geräte[i] = submitted
		}
	}
	status := http.StatusOK
	if submitted.Fehler != "" {
		status = http.StatusUnprocessableEntity
	}
	return dashboard.WriteTemplate(rw, status, w.templates, "edit", v)
}

func (w *Widget) create(rw http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	in := leseFormular(r)
	if in.Fehler == "" && w.macVorhanden(r.Context(), inst.ID, in.MAC, 0) {
		in.Fehler = "Ein Gerät mit dieser MAC-Adresse ist schon in der Liste."
	}
	if in.Fehler != "" {
		return w.writeEdit(rw, r, inst, in)
	}
	if err := w.insert(r.Context(), inst.ID, in); err != nil {
		return err
	}
	return w.edit(rw, r, inst)
}

func (w *Widget) update(rw http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	saved, err := w.find(r, inst)
	if err != nil {
		return err
	}
	in := leseFormular(r)
	in.ID = saved.ID
	if in.Fehler == "" && w.macVorhanden(r.Context(), inst.ID, in.MAC, in.ID) {
		in.Fehler = "Ein anderes Gerät hat schon diese MAC-Adresse."
	}
	if in.Fehler != "" {
		return w.writeEdit(rw, r, inst, in)
	}
	_, err = w.db.ExecContext(r.Context(),
		"UPDATE wol_devices SET name = ?, icon = ?, mac = ?, ip = ?, port = ? WHERE id = ?",
		in.Name, in.Icon, in.MAC, in.IP, in.Port, in.ID)
	if err != nil {
		return err
	}
	return w.edit(rw, r, inst)
}

func (w *Widget) delete(rw http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	saved, err := w.find(r, inst)
	if err != nil {
		return err
	}
	if _, err := w.db.ExecContext(r.Context(), "DELETE FROM wol_devices WHERE id = ?", saved.ID); err != nil {
		return err
	}
	return w.edit(rw, r, inst)
}

// status antwortet mit dem kleinen Punkt: sichtbar im Netz oder nicht.
func (w *Widget) status(rw http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	saved, err := w.find(r, inst)
	if err != nil {
		return err
	}
	return dashboard.WriteTemplate(rw, http.StatusOK, w.templates, "status", w.laeuft(saved.MAC))
}

// wake schickt das MAGIC-Paket und zeigt die Kachel mit der Meldung erneut.
func (w *Widget) wake(rw http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	saved, err := w.find(r, inst)
	if err != nil {
		return err
	}
	v := w.ansicht(r.Context(), inst)
	hw, err := net.ParseMAC(saved.MAC)
	switch {
	case err != nil || len(hw) != 6:
		v.Hinweis = "Die MAC-Adresse „" + saved.MAC + "“ taugt nichts. Bitte im Bearbeitungsdialog nachsehen."
	default:
		ziele, err := w.wecken(hw, saved.IP, saved.Port)
		if err != nil {
			slog.Error("Weckruf gescheitert", "gerät", saved.Name, "err", err)
			v.Hinweis = "Der Weckruf konnte nicht gesendet werden."
		} else {
			slog.Info("Weckruf gesendet", "gerät", saved.Name, "mac", saved.MAC, "ziele", strings.Join(ziele, " "))
			v.Hinweis = "Weckruf an „" + saved.Name + "“ gesendet (" + strings.Join(ziele, " und ") + ")."
		}
	}
	return dashboard.WriteTemplate(rw, http.StatusOK, w.templates, "view", v)
}

// scan listet, was das Netz gerade hergibt, und merkt sich, was schon
// in der eigenen Liste steht.
func (w *Widget) scan(rw http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	v := scanansicht{InstanceID: inst.ID}
	funde, err := w.scannen(r.Context())
	if err != nil {
		v.Fehler = fmt.Sprintf("Die Nachbartabelle war nicht zu lesen: %v", err)
	}
	eigene, err := w.list(r.Context(), inst.ID)
	if err != nil {
		return err
	}
	macs := map[string]bool{}
	for _, g := range eigene {
		macs[g.MAC] = true
	}
	for i := range funde {
		funde[i].Dabei = macs[funde[i].MAC]
	}
	sort.Slice(funde, func(i, j int) bool { return funde[i].Name < funde[j].Name })
	v.Gefunden = funde
	return dashboard.WriteTemplate(rw, http.StatusOK, w.templates, "scan", v)
}

// macVorhanden prüft die Eindeutigkeit, die auch die Datenbank erzwingt –
// hier gibt es dafür eine verständliche Meldung.
func (w *Widget) macVorhanden(ctx context.Context, instanceID int64, mac string, ausser int64) bool {
	var n int
	err := w.db.QueryRowContext(ctx,
		"SELECT count(*) FROM wol_devices WHERE instance_id = ? AND mac = ? AND id != ?",
		instanceID, mac, ausser).Scan(&n)
	return err == nil && n > 0
}

// leseFormular nimmt die Eingaben und normiert die MAC-Adresse. Port und IP
// sind optional; ohne Port nimmt das Gerät die neun, wie es die Sitte will.
func leseFormular(r *http.Request) gerät {
	g := gerät{
		Name: strings.TrimSpace(r.PostFormValue("name")),
		Icon: strings.TrimSpace(r.PostFormValue("icon")),
		MAC:  strings.TrimSpace(r.PostFormValue("mac")),
		IP:   strings.TrimSpace(r.PostFormValue("ip")),
		Port: 9,
	}
	if roh := strings.TrimSpace(r.PostFormValue("port")); roh != "" {
		n, err := strconv.Atoi(roh)
		if err != nil || n < 1 || n > 65535 {
			g.Fehler = "Der Port muss eine Zahl zwischen 1 und 65535 sein."
			return g
		}
		g.Port = n
	}
	hw, err := net.ParseMAC(g.MAC)
	switch {
	case g.Name == "":
		g.Fehler = "Bitte einen Namen angeben."
	case err != nil || len(hw) != 6:
		g.Fehler = "Die MAC-Adresse schreibt man aa:bb:cc:dd:ee:ff."
	case g.IP != "" && net.ParseIP(g.IP) == nil:
		g.Fehler = "Die IP-Adresse ist ungültig."
	default:
		g.MAC = normalisiert(hw)
	}
	return g
}

const selectGeräte = "SELECT id, name, icon, mac, ip, port FROM wol_devices WHERE instance_id = ?"

func scanGerät(row interface{ Scan(...any) error }) (gerät, error) {
	var g gerät
	err := row.Scan(&g.ID, &g.Name, &g.Icon, &g.MAC, &g.IP, &g.Port)
	return g, err
}

func (w *Widget) list(ctx context.Context, instanceID int64) ([]gerät, error) {
	rows, err := w.db.QueryContext(ctx, selectGeräte+" ORDER BY sort, id", instanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var liste []gerät
	for rows.Next() {
		g, err := scanGerät(rows)
		if err != nil {
			return nil, err
		}
		liste = append(liste, g)
	}
	return liste, rows.Err()
}

// find lädt das Gerät aus dem Pfad, sofern es zu dieser Instanz gehört.
func (w *Widget) find(r *http.Request, inst dashboard.Instance) (gerät, error) {
	id, err := strconv.ParseInt(r.PathValue("dev"), 10, 64)
	if err != nil {
		return gerät{}, errors.Join(sql.ErrNoRows, err)
	}
	return scanGerät(w.db.QueryRowContext(r.Context(), selectGeräte+" AND id = ?", inst.ID, id))
}

func (w *Widget) insert(ctx context.Context, instanceID int64, g gerät) error {
	_, err := w.db.ExecContext(ctx, `
		INSERT INTO wol_devices (instance_id, name, icon, mac, ip, port, sort)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, (SELECT coalesce(max(sort), 0) + 1 FROM wol_devices WHERE instance_id = ?1))`,
		instanceID, g.Name, g.Icon, g.MAC, g.IP, g.Port)
	return err
}
