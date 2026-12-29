// Package calendar zeigt den Kalender: Monatsansicht, nächste Termine,
// Feiertage und die Verwaltung der verbundenen Geräte.
package calendar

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
	"time"
	"unicode/utf8"

	"homecloud/internal/auth"
	"homecloud/internal/calendar"
	"homecloud/internal/dashboard"
	"homecloud/web"
)

const (
	monthFormat   = "2006-01"
	maxImportSize = 20 << 20
)

type Widget struct {
	dash      *dashboard.Dashboard
	auth      *auth.Service
	store     *calendar.Store
	school    *schoolClient
	templates *template.Template
}

func New(db *sql.DB, dash *dashboard.Dashboard, authService *auth.Service, store *calendar.Store) (*Widget, error) {
	templates, err := web.Templates("widgets/calendar.html")
	if err != nil {
		return nil, err
	}
	return &Widget{dash: dash, auth: authService, store: store, school: newSchoolClient(db), templates: templates}, nil
}

func (*Widget) Type() string        { return "calendar" }
func (*Widget) Title() string       { return "Kalender" }
func (*Widget) Icon() string        { return "📅" }
func (*Widget) Description() string { return "Termine, Feiertage und Ferien" }
func (*Widget) DefaultConfig() json.RawMessage {
	return json.RawMessage(`{"state":"","special":true,"school":true}`)
}
func (*Widget) DefaultSize() (w, h int) { return 12, 6 }

func (c *Widget) Routes(mux *http.ServeMux) {
	const path = "/w/{id}/calendar"
	handle := func(pattern string, next dashboard.InstanceHandler) {
		method, rest, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" "+path+rest, c.dash.Handle(c, next))
	}
	handle("GET ", c.show)
	handle("GET /new", c.newForm)
	handle("GET /events/{event}", c.editForm)
	handle("POST /events", c.save)
	handle("PUT /events/{event}", c.save)
	handle("POST /events/{event}/exclude", c.exclude)
	handle("DELETE /events/{event}", c.delete)
	handle("GET /settings", c.showSettings)
	handle("PUT /settings", c.saveSettings)
	handle("GET /export", c.export)
	handle("POST /import", c.importFile)
	handle("GET /devices", c.showDevices)
	handle("POST /devices", c.addDevice)
	handle("DELETE /devices/{device}", c.removeDevice)
}

// settings ist die gespeicherte Einstellung einer Instanz.
type settings struct {
	State   string `json:"state"` // Bundesland, leer: nur bundesweite Feiertage
	Special bool   `json:"special"`
	School  bool   `json:"school"`
}

func readSettings(inst dashboard.Instance) (settings, error) {
	var s settings
	err := json.Unmarshal(inst.Config, &s)
	return s, err
}

// State liefert das Bundesland aus dem ersten Kalender des Benutzers.
func (c *Widget) State(ctx context.Context, userID int64) (string, error) {
	instances, err := c.dash.Instances(ctx, userID)
	if err != nil {
		return "", err
	}
	for _, inst := range instances {
		if inst.Type == c.Type() {
			s, err := readSettings(inst)
			return s.State, err
		}
	}
	return "", nil
}

func (c *Widget) Render(ctx context.Context, inst dashboard.Instance) (template.HTML, error) {
	now := time.Now()
	v, err := c.monthView(ctx, inst, now, nil, now)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	err = c.templates.ExecuteTemplate(&buf, "view", v)
	return template.HTML(buf.String()), err
}

func (c *Widget) write(w http.ResponseWriter, status int, name string, data any) error {
	return dashboard.WriteTemplate(w, status, c.templates, name, data)
}

// parseDay liest einen Tag aus Adresse oder Formular.
func parseDay(value string) (time.Time, bool) {
	t, err := time.ParseInLocation(time.DateOnly, value, time.Local)
	return t, err == nil && validYear(t)
}

func validYear(t time.Time) bool { return t.Year() >= 1900 && t.Year() <= 2200 }

func (c *Widget) show(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	if day, ok := parseDay(r.FormValue("day")); ok {
		return c.writeDay(w, r, inst, day)
	}
	now := time.Now()
	month, err := time.ParseInLocation(monthFormat, r.FormValue("month"), time.Local)
	if err != nil || !validYear(month) {
		month = now
	}
	v, err := c.monthView(r.Context(), inst, month, nil, now)
	if err != nil {
		return err
	}
	return c.write(w, http.StatusOK, "view", v)
}

func (c *Widget) writeDay(w http.ResponseWriter, r *http.Request, inst dashboard.Instance, day time.Time) error {
	day = midnight(day)
	v, err := c.monthView(r.Context(), inst, day, &day, time.Now())
	if err != nil {
		return err
	}
	return c.write(w, http.StatusOK, "view", v)
}

type repeatOption struct {
	Value calendar.Repeat
	Name  string
}

var repeatOptions = []repeatOption{
	{calendar.Never, "Nie"}, {calendar.Daily, "Täglich"}, {calendar.Weekly, "Wöchentlich"},
	{calendar.Biweekly, "Alle zwei Wochen"}, {calendar.Monthly, "Monatlich"}, {calendar.Yearly, "Jährlich"},
}

// form enthält die Eingaben so, wie sie im Formular stehen.
type form struct {
	InstanceID           int64
	Path                 string
	EventID              int64 // 0: neuer Termin
	ETag                 string
	Day                  string // Tag, zu dem Abbrechen zurückführt
	Occurrence           string // angeklickte Wiederholung
	OccurrenceDate       string
	Title                string
	AllDay               bool
	StartDate, StartTime string
	EndDate, EndTime     string
	Repeat               calendar.Repeat
	Until                string
	Location             string
	Description          string
	Options              []repeatOption
	Error                string
}

func (f *form) fill(d calendar.Details) {
	f.Title, f.Location, f.Description = d.Title, d.Location, d.Description
	f.AllDay, f.Repeat = d.AllDay, d.Repeat
	end := d.End
	if d.AllDay {
		end = end.AddDate(0, 0, -1)
		// Falls jemand den Haken entfernt
		f.StartTime, f.EndTime = "09:00", "10:00"
	} else {
		f.StartTime, f.EndTime = d.Start.Format("15:04"), end.Format("15:04")
	}
	f.StartDate, f.EndDate = d.Start.Format(time.DateOnly), end.Format(time.DateOnly)
	if !d.Until.IsZero() {
		f.Until = d.Until.Format(time.DateOnly)
	}
}

// details prüft die Eingaben. Bei einem Fehler steht er danach in f.Error.
func (f *form) details() (d calendar.Details, ok bool) {
	d = calendar.Details{
		Title: f.Title, Location: f.Location, Description: f.Description,
		AllDay: f.AllDay, Repeat: f.Repeat,
	}
	startDay, okStart := parseDay(f.StartDate)
	endDay, okEnd := parseDay(f.EndDate)
	if !okStart || !okEnd {
		f.Error = "Bitte ein gültiges Datum eingeben."
		return d, false
	}
	d.Start, d.End = startDay, endDay.AddDate(0, 0, 1)
	if !f.AllDay {
		var errStart, errEnd error
		d.Start, errStart = time.ParseInLocation(time.DateOnly+" 15:04", f.StartDate+" "+f.StartTime, time.Local)
		d.End, errEnd = time.ParseInLocation(time.DateOnly+" 15:04", f.EndDate+" "+f.EndTime, time.Local)
		if errStart != nil || errEnd != nil {
			f.Error = "Bitte eine Uhrzeit eingeben."
			return d, false
		}
	}
	if f.Repeat == calendar.Custom && f.EventID == 0 {
		f.Error = "Unbekannte Wiederholung."
		return d, false
	}
	if f.Until != "" && f.Repeat != calendar.Never && f.Repeat != calendar.Custom {
		until, ok := parseDay(f.Until)
		if !ok {
			f.Error = "Bitte ein gültiges Datum eingeben."
			return d, false
		}
		d.Until = until
	}
	if err := d.Check(); err != nil {
		f.Error = err.Error()
		return d, false
	}
	return d, true
}

func (c *Widget) writeForm(w http.ResponseWriter, status int, inst dashboard.Instance, f form) error {
	f.InstanceID, f.Path = inst.ID, fmt.Sprintf("/w/%d/calendar", inst.ID)
	f.Options = repeatOptions
	if f.Repeat == calendar.Custom {
		f.Options = append([]repeatOption{{calendar.Custom, "Eigene Regel (unverändert)"}}, repeatOptions...)
	}
	return c.write(w, status, "form", f)
}

func (c *Widget) newForm(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	now := time.Now()
	day, ok := parseDay(r.FormValue("day"))
	if !ok {
		day = midnight(now)
	}
	hour := 9
	if sameDay(day, now) {
		hour = min(now.Hour()+1, 23)
	}
	start := time.Date(day.Year(), day.Month(), day.Day(), hour, 0, 0, 0, time.Local)
	f := form{Day: day.Format(time.DateOnly)}
	f.fill(calendar.Details{Start: start, End: start.Add(time.Hour)})
	return c.writeForm(w, http.StatusOK, inst, f)
}

func (c *Widget) event(r *http.Request, inst dashboard.Instance) (calendar.Event, error) {
	id, err := strconv.ParseInt(r.PathValue("event"), 10, 64)
	if err != nil {
		return calendar.Event{}, sql.ErrNoRows
	}
	return c.store.Get(r.Context(), inst.UserID, id)
}

func (c *Widget) editForm(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	e, err := c.event(r, inst)
	if errors.Is(err, sql.ErrNoRows) {
		// Inzwischen auf einem anderen Gerät gelöscht
		return c.show(w, r, inst)
	}
	if err != nil {
		return err
	}
	f := form{EventID: e.ID, ETag: e.ETag}
	f.fill(e.Details())
	f.Day = f.StartDate
	if day, ok := parseDay(r.FormValue("day")); ok {
		f.Day = day.Format(time.DateOnly)
		if f.Repeat != calendar.Never {
			f.Occurrence, f.OccurrenceDate = r.FormValue("key"), longDate(day)
		}
	}
	return c.writeForm(w, http.StatusOK, inst, f)
}

func (c *Widget) save(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	trimmed := func(name string) string { return strings.TrimSpace(r.PostFormValue(name)) }
	f := form{
		Title: trimmed("title"), Location: trimmed("location"),
		Description: strings.ReplaceAll(trimmed("description"), "\r\n", "\n"),
		AllDay:      r.PostFormValue("all_day") == "1",
		StartDate:   r.PostFormValue("start_date"), StartTime: r.PostFormValue("start_time"),
		EndDate: r.PostFormValue("end_date"), EndTime: r.PostFormValue("end_time"),
		Repeat: calendar.Repeat(r.PostFormValue("repeat")), Until: r.PostFormValue("until"),
		Day: r.PostFormValue("day"), ETag: r.PostFormValue("etag"),
	}
	isNew := r.PathValue("event") == ""
	if !isNew {
		e, err := c.event(r, inst)
		if err != nil {
			return err
		}
		f.EventID = e.ID
	}
	d, ok := f.details()
	if !ok {
		return c.writeForm(w, http.StatusUnprocessableEntity, inst, f)
	}
	var err error
	if isNew {
		_, err = c.store.Create(r.Context(), inst.UserID, d)
	} else {
		err = c.store.Update(r.Context(), inst.UserID, f.EventID, f.ETag, d)
	}
	if errors.Is(err, calendar.ErrConflict) {
		return conflict(w)
	}
	if err != nil {
		return err
	}
	return c.writeDay(w, r, inst, d.Start)
}

func conflict(w http.ResponseWriter) error {
	http.Error(w, "Der Termin wurde inzwischen auf einem anderen Gerät geändert. Brich ab und öffne ihn neu.", http.StatusConflict)
	return nil
}

func (c *Widget) exclude(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	return c.remove(w, r, inst, func(e calendar.Event) error {
		return c.store.Exclude(r.Context(), inst.UserID, e.ID, r.FormValue("etag"), r.FormValue("occurrence"))
	})
}

func (c *Widget) delete(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	return c.remove(w, r, inst, func(e calendar.Event) error {
		return c.store.Delete(r.Context(), inst.UserID, e.ID, r.FormValue("etag"))
	})
}

func (c *Widget) remove(w http.ResponseWriter, r *http.Request, inst dashboard.Instance, remove func(calendar.Event) error) error {
	e, err := c.event(r, inst)
	if err == nil {
		err = remove(e)
	}
	switch {
	case errors.Is(err, calendar.ErrConflict):
		return conflict(w)
	case errors.Is(err, calendar.ErrInvalid):
		http.Error(w, "Dieser Termin lässt sich nicht einzeln absagen.", http.StatusBadRequest)
		return nil
	case err != nil && !errors.Is(err, sql.ErrNoRows): // schon weg ist auch gut
		return err
	}
	return c.show(w, r, inst)
}

type settingsView struct {
	settings
	InstanceID int64
	Path       string
	States     []calendar.State
	Notice     string
}

func (c *Widget) writeSettings(w http.ResponseWriter, inst dashboard.Instance, notice string) error {
	s, err := readSettings(inst)
	if err != nil {
		return err
	}
	return c.write(w, http.StatusOK, "settings", settingsView{
		s, inst.ID, fmt.Sprintf("/w/%d/calendar", inst.ID), calendar.States, notice,
	})
}

func (c *Widget) showSettings(w http.ResponseWriter, _ *http.Request, inst dashboard.Instance) error {
	return c.writeSettings(w, inst, "")
}

func (c *Widget) saveSettings(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	s := settings{
		State:   r.PostFormValue("state"),
		Special: r.PostFormValue("special") == "1",
		School:  r.PostFormValue("school") == "1",
	}
	if s.State != "" && !calendar.ValidState(s.State) {
		http.Error(w, "Unbekanntes Bundesland.", http.StatusBadRequest)
		return nil
	}
	if err := c.dash.SetConfig(r.Context(), inst.ID, s); err != nil {
		return err
	}
	var err error
	if inst.Config, err = json.Marshal(s); err != nil {
		return err
	}
	return c.dash.WriteInstance(w, r, inst)
}

func (c *Widget) export(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	var buf bytes.Buffer
	if err := c.store.Export(r.Context(), inst.UserID, &buf); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="homecloud-termine.ics"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = buf.WriteTo(w)
	return nil
}

func (c *Widget) importFile(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxImportSize)
	file, _, err := r.FormFile("file")
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if err != nil {
		http.Error(w, "Bitte eine .ics-Datei bis 20 MB auswählen.", http.StatusBadRequest)
		return nil
	}
	defer file.Close()
	result, err := c.store.Import(r.Context(), inst.UserID, file)
	if errors.Is(err, calendar.ErrInvalid) {
		http.Error(w, "Das ist keine lesbare .ics-Datei.", http.StatusBadRequest)
		return nil
	}
	if err != nil {
		return err
	}
	return c.writeSettings(w, inst, fmt.Sprintf("Import fertig: %d neu, %d aktualisiert, %d übersprungen.",
		result.Added, result.Updated, result.Skipped))
}

type devicesView struct {
	InstanceID   int64
	Path         string
	Address      string
	Subscription string
	User         string
	Devices      []auth.AppPassword
	NewName      string
	NewPassword  string // nur direkt nach dem Anlegen
}

func (c *Widget) writeDevices(w http.ResponseWriter, r *http.Request, inst dashboard.Instance, name, password string) error {
	devices, err := c.auth.AppPasswords(r.Context(), inst.UserID)
	if err != nil {
		return err
	}
	scheme := "http://"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https://"
	}
	address := scheme + r.Host + calendar.DAVPath
	return c.write(w, http.StatusOK, "devices", devicesView{
		inst.ID, fmt.Sprintf("/w/%d/calendar", inst.ID), address, address + "termine.ics",
		auth.CurrentUser(r.Context()).Name, devices, name, password,
	})
}

func (c *Widget) showDevices(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	return c.writeDevices(w, r, inst, "", "")
}

func (c *Widget) addDevice(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" || utf8.RuneCountInString(name) > 50 {
		http.Error(w, "Bitte einen Namen für das Gerät eingeben.", http.StatusBadRequest)
		return nil
	}
	password, err := c.auth.CreateAppPassword(r.Context(), inst.UserID, name)
	if err != nil {
		return err
	}
	return c.writeDevices(w, r, inst, name, password)
}

func (c *Widget) removeDevice(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	id, err := strconv.ParseInt(r.PathValue("device"), 10, 64)
	if err != nil {
		return sql.ErrNoRows
	}
	if err := c.auth.RevokeAppPassword(r.Context(), inst.UserID, id); err != nil {
		return err
	}
	return c.writeDevices(w, r, inst, "", "")
}
