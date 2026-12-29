// Package weather zeigt das Wetter für einen einstellbaren Ort.
package weather

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"homecloud/internal/dashboard"
	"homecloud/web"
)

const shownDays = 5 // einschließlich heute

type Widget struct {
	dash      *dashboard.Dashboard
	templates *template.Template
	client    *client
}

func New(db *sql.DB, dash *dashboard.Dashboard) (*Widget, error) {
	templates, err := web.Templates("widgets/weather.html")
	if err != nil {
		return nil, err
	}
	return &Widget{dash: dash, templates: templates, client: newClient(db)}, nil
}

func (*Widget) Type() string                   { return "weather" }
func (*Widget) Title() string                  { return "Wetter" }
func (*Widget) Icon() string                   { return "⛅" }
func (*Widget) Description() string            { return "Vorhersage für einen Ort" }
func (*Widget) DefaultConfig() json.RawMessage { return json.RawMessage("{}") }
func (*Widget) DefaultSize() (w, h int)        { return 6, 3 }

// Label nennt den eingestellten Ort.
func (*Widget) Label(_ context.Context, inst dashboard.Instance) (string, error) {
	var p place
	if err := json.Unmarshal(inst.Config, &p); err != nil {
		return "", err
	}
	if p.Name == "" {
		return "Noch ohne Ort", nil
	}
	return p.Name, nil
}

func (we *Widget) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /w/{id}/weather/edit", we.dash.Handle(we, we.edit))
	mux.HandleFunc("POST /w/{id}/weather/search", we.dash.Handle(we, we.search))
	mux.HandleFunc("PUT /w/{id}/weather/place", we.dash.Handle(we, we.setPlace))
}

type day struct {
	Name      string
	Condition condition
	Max, Min  string
	Rain      string // Regenwahrscheinlichkeit, leer wenn unbekannt
}

type view struct {
	InstanceID int64
	Place      string
	Available  bool
	Outdated   string // Uhrzeit des Abrufs, wenn die Werte nicht mehr frisch sind
	Temp       string
	Apparent   string
	Condition  condition
	Phase      string // Tageszeit am Ort: "day", "night", "dawn" oder "dusk"
	Days       []day
}

type editView struct {
	InstanceID int64
	Current    string // bisheriger Ort
	Query      string
	Error      string
	Results    []place
}

func (we *Widget) Render(ctx context.Context, inst dashboard.Instance) (template.HTML, error) {
	var p place
	if err := json.Unmarshal(inst.Config, &p); err != nil {
		return "", err
	}
	name, data := "edit", any(editView{InstanceID: inst.ID})
	if p.Name != "" {
		f, fetched, err := we.client.forecast(ctx, p)
		if err != nil && !errors.Is(err, errUnavailable) {
			return "", err
		}
		v := view{InstanceID: inst.ID, Place: p.Name}
		if err == nil {
			v.fill(f, fetched, time.Now())
		}
		name, data = "view", v
	}
	var buf bytes.Buffer
	err := we.templates.ExecuteTemplate(&buf, name, data)
	return template.HTML(buf.String()), err
}

func (v *view) fill(f forecast, fetched, now time.Time) {
	v.Available = true
	if now.Sub(fetched) >= freshFor {
		v.Outdated = fetched.Format("15:04")
	}
	v.Temp, v.Apparent = degrees(f.Current.Temp), degrees(f.Current.Apparent)

	// Es zählen Tag und Uhrzeit am angezeigten Ort, nicht die auf dem Pi.
	local := now.In(time.FixedZone("", f.UTCOffset))
	v.Phase = f.phase(local)
	v.Condition = describe(f.Current.Code, v.Phase != "night")
	today := local.Format(time.DateOnly)
	for i, date := range f.Daily.Date {
		t, err := time.Parse(time.DateOnly, date)
		if err != nil || date < today || len(v.Days) == shownDays {
			continue
		}
		d := day{
			Name:      [...]string{"So", "Mo", "Di", "Mi", "Do", "Fr", "Sa"}[t.Weekday()],
			Condition: describe(f.Daily.Code[i], true),
			Max:       degrees(f.Daily.Max[i]),
			Min:       degrees(f.Daily.Min[i]),
		}
		if date == today {
			d.Name = "Heute"
		}
		if rain := f.Daily.Rain[i]; rain != nil {
			d.Rain = strconv.Itoa(int(math.Round(*rain))) + " %"
		}
		v.Days = append(v.Days, d)
	}
}

// twilight ist die Zeit vor und nach Sonnenauf- und -untergang, in der sich
// der Himmel färbt.
const twilight = 40 * time.Minute

// phase bestimmt die Tageszeit. Ohne Sonnenzeiten, auch bei Polartag und
// Polarnacht, gilt die Angabe des Dienstes.
func (f forecast) phase(local time.Time) string {
	for i, date := range f.Daily.Date {
		if date != local.Format(time.DateOnly) || i >= len(f.Daily.Sunrise) || i >= len(f.Daily.Sunset) {
			continue
		}
		rise, errRise := time.ParseInLocation("2006-01-02T15:04", f.Daily.Sunrise[i], local.Location())
		set, errSet := time.ParseInLocation("2006-01-02T15:04", f.Daily.Sunset[i], local.Location())
		if errRise != nil || errSet != nil || set.Sub(rise) < 2*twilight || set.Sub(rise) >= 24*time.Hour-2*twilight {
			break
		}
		switch {
		case local.Sub(rise).Abs() <= twilight:
			return "dawn"
		case local.Sub(set).Abs() <= twilight:
			return "dusk"
		case local.After(rise) && local.Before(set):
			return "day"
		}
		return "night"
	}
	if f.Current.IsDay == 1 {
		return "day"
	}
	return "night"
}

// degrees rundet auf ganze Grad, mit echtem Minuszeichen und ohne "-0".
func degrees(f float64) string {
	return strings.Replace(strconv.Itoa(int(math.Round(f))), "-", "−", 1) + "°"
}

// condition beschreibt das Wetter; Icon ist ein Name im Template "icon".
type condition struct{ Text, Icon string }

// describe übersetzt die WMO-Codes von Open-Meteo.
func describe(code int, isDay bool) condition {
	night := func(day, night string) string {
		if isDay {
			return day
		}
		return night
	}
	switch code {
	case 0:
		return condition{"Klar", night("sun", "moon")}
	case 1:
		return condition{"Meist klar", night("sun", "moon")}
	case 2:
		return condition{"Teils bewölkt", night("cloud-sun", "cloud-moon")}
	case 3:
		return condition{"Bedeckt", "cloud"}
	case 45, 48:
		return condition{"Nebel", "fog"}
	case 51, 53, 55:
		return condition{"Nieselregen", "rain"}
	case 56, 57, 66, 67:
		return condition{"Gefrierender Regen", "rain"}
	case 61:
		return condition{"Leichter Regen", "rain"}
	case 63:
		return condition{"Regen", "rain"}
	case 65:
		return condition{"Starker Regen", "rain"}
	case 71:
		return condition{"Leichter Schneefall", "snow"}
	case 73, 77:
		return condition{"Schneefall", "snow"}
	case 75:
		return condition{"Starker Schneefall", "snow"}
	case 80, 81, 82:
		return condition{"Regenschauer", "rain"}
	case 85, 86:
		return condition{"Schneeschauer", "snow"}
	case 95:
		return condition{"Gewitter", "thunder"}
	case 96, 99:
		return condition{"Gewitter mit Hagel", "thunder"}
	}
	return condition{"Unbekannt", "cloud"}
}

func (we *Widget) edit(w http.ResponseWriter, _ *http.Request, inst dashboard.Instance) error {
	return we.writeEdit(w, http.StatusOK, inst, editView{})
}

func (we *Widget) writeEdit(w http.ResponseWriter, status int, inst dashboard.Instance, v editView) error {
	var p place
	if err := json.Unmarshal(inst.Config, &p); err != nil {
		return err
	}
	v.InstanceID, v.Current = inst.ID, p.Name
	return dashboard.WriteTemplate(w, status, we.templates, "edit", v)
}

func (we *Widget) search(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	v := editView{Query: strings.TrimSpace(r.FormValue("query"))}
	// Mit weniger Zeichen sucht der Dienst nicht.
	if n := utf8.RuneCountInString(v.Query); n < 2 || n > 100 {
		v.Error = "Bitte einen Ortsnamen eingeben."
		return we.writeEdit(w, http.StatusUnprocessableEntity, inst, v)
	}
	results, err := we.client.search(r.Context(), v.Query)
	if err != nil {
		slog.Warn("Ortssuche fehlgeschlagen", "err", err)
		http.Error(w, "Der Wetterdienst ist gerade nicht erreichbar.", http.StatusBadGateway)
		return nil
	}
	if len(results) == 0 {
		v.Error = "Kein Ort gefunden."
		return we.writeEdit(w, http.StatusUnprocessableEntity, inst, v)
	}
	v.Results = results
	return we.writeEdit(w, http.StatusOK, inst, v)
}

func (we *Widget) setPlace(w http.ResponseWriter, r *http.Request, inst dashboard.Instance) error {
	p := place{Name: strings.TrimSpace(r.FormValue("name"))}
	var errLat, errLon error
	p.Latitude, errLat = strconv.ParseFloat(r.FormValue("latitude"), 64)
	p.Longitude, errLon = strconv.ParseFloat(r.FormValue("longitude"), 64)
	// Verneint formuliert, damit auch NaN durchfällt
	if p.Name == "" || utf8.RuneCountInString(p.Name) > 200 || errLat != nil || errLon != nil ||
		!(math.Abs(p.Latitude) <= 90) || !(math.Abs(p.Longitude) <= 180) {
		http.Error(w, "Ungültiger Ort.", http.StatusBadRequest)
		return nil
	}
	p.Latitude, p.Longitude = roundCoordinate(p.Latitude), roundCoordinate(p.Longitude)
	if err := we.dash.SetConfig(r.Context(), inst.ID, p); err != nil {
		return err
	}
	inst.Config, _ = json.Marshal(p)
	return we.dash.WriteInstance(w, r, inst)
}
