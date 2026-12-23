package weather

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homecloud/internal/auth"
	"homecloud/internal/dashboard"
	"homecloud/internal/store"
)

// service spielt Open-Meteo nach.
type service struct {
	status    int
	forecasts []url.Values // Abfragen
}

func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.status != 0 {
		http.Error(w, "kaputt", s.status)
		return
	}
	if r.URL.Path == "/search" {
		if r.FormValue("name") == "Nirgendwo" {
			_, _ = w.Write([]byte(`{"generationtime_ms":0.2}`))
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"name":"Neustadt <b>","latitude":51.46725,"longitude":10.46726,
			"country":"Deutschland","admin1":"Thüringen","admin3":"Landkreis Eichsfeld"}]}`))
		return
	}
	s.forecasts = append(s.forecasts, r.URL.Query())
	today := time.Now().UTC()
	date := func(days int) string { return `"` + today.AddDate(0, 0, days).Format(time.DateOnly) + `"` }
	_, _ = w.Write([]byte(`{"utc_offset_seconds":0,
		"current":{"temperature_2m":-0.4,"apparent_temperature":-5.6,"weather_code":2,"is_day":0},
		"daily":{"time":[` + date(-1) + `,` + date(0) + `,` + date(1) + `],"weather_code":[99,61,73],
		"temperature_2m_max":[30,4.6,1],"temperature_2m_min":[20,-2.5,-7],
		"precipitation_probability_max":[11,95,null]}}`))
}

type app struct {
	*service
	t      *testing.T
	widget *Widget
	mux    *http.ServeMux
}

func newApp(t *testing.T) *app {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec("INSERT INTO users (id, name, password_hash) VALUES (1, 'max', ''), (2, 'eva', '')"); err != nil {
		t.Fatal(err)
	}
	dash := dashboard.New(db)
	widget, err := New(db, dash)
	if err != nil {
		t.Fatal(err)
	}
	dash.Register(widget)
	for user := range 2 {
		if err := dash.AddDefaults(t.Context(), int64(user+1), "homepi"); err != nil {
			t.Fatal(err)
		}
	}
	a := &app{service: &service{}, t: t, widget: widget, mux: http.NewServeMux()}
	fake := httptest.NewServer(a.service)
	t.Cleanup(fake.Close)
	widget.client.forecastURL = fake.URL + "/forecast"
	widget.client.searchURL = fake.URL + "/search"
	dash.Routes(a.mux)
	return a
}

// do stellt eine Anfrage als Benutzer 1, dem Instanz 1 gehört.
func (a *app) do(method, path string, form url.Values, status int, want ...string) string {
	a.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.WithUser(req.Context(), auth.User{ID: 1}))
	rec := httptest.NewRecorder()
	a.mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != status {
		a.t.Errorf("%s %s: Status %d, erwartet %d", method, path, rec.Code, status)
	}
	for _, s := range want {
		if !strings.Contains(body, s) {
			a.t.Errorf("%s %s: %q fehlt in:\n%s", method, path, s, body)
		}
	}
	return body
}

// age lässt den Zwischenspeicher altern.
func (a *app) age(d time.Duration) {
	a.t.Helper()
	if _, err := a.widget.client.db.Exec("UPDATE cache SET expires_at = expires_at - ?", int(d.Seconds())); err != nil {
		a.t.Fatal(err)
	}
}

var neustadt = url.Values{"name": {"Neustadt"}, "latitude": {"51.46725"}, "longitude": {"10.46726"}}

func TestChoosePlace(t *testing.T) {
	a := newApp(t)
	a.do("GET", "/w/1", nil, 200, "Für welchen Ort")
	a.do("POST", "/w/1/weather/search", url.Values{"query": {"x"}}, 422, "Bitte einen Ortsnamen")
	a.do("POST", "/w/1/weather/search", url.Values{"query": {"Nirgendwo"}}, 422, "Kein Ort gefunden", `value="Nirgendwo"`)
	a.do("POST", "/w/1/weather/search", url.Values{"query": {"Neustadt"}}, 200,
		"Neustadt &lt;b&gt;", "Landkreis Eichsfeld, Thüringen, Deutschland", `value="51.46725"`)

	body := a.do("PUT", "/w/1/weather/place", neustadt, 200,
		"Neustadt", "<strong>0°</strong>", "Gefühlt −6°", "Teils bewölkt", "Heute", "5°", "−3°", "95 %", "Schneefall")
	if strings.Contains(body, "Hagel") {
		t.Error("der gestrige Tag wird angezeigt")
	}
	if q := a.forecasts[0]; q.Get("latitude") != "51.47" || q.Get("longitude") != "10.47" {
		t.Errorf("Standort nicht gerundet: %v", q)
	}
	a.do("GET", "/w/1/weather/edit", nil, 200, "Abbrechen")
	a.do("GET", "/w/1", nil, 200, "Neustadt")
}

func TestInvalidPlace(t *testing.T) {
	a := newApp(t)
	for _, form := range []url.Values{
		{"name": {""}, "latitude": {"1"}, "longitude": {"1"}},
		{"name": {"x"}, "latitude": {"91"}, "longitude": {"1"}},
		{"name": {"x"}, "latitude": {"NaN"}, "longitude": {"1"}},
		{"name": {"x"}, "latitude": {"1"}},
	} {
		a.do("PUT", "/w/1/weather/place", form, 400)
	}
	a.do("PUT", "/w/2/weather/place", neustadt, 404) // gehört Benutzer 2
}

func TestCache(t *testing.T) {
	a := newApp(t)
	a.do("PUT", "/w/1/weather/place", neustadt, 200)
	a.do("GET", "/w/1", nil, 200)
	if n := len(a.forecasts); n != 1 {
		t.Errorf("%d Abrufe statt einem", n)
	}
	a.age(freshFor)
	if body := a.do("GET", "/w/1", nil, 200); strings.Contains(body, "Stand") || len(a.forecasts) != 2 {
		t.Errorf("nach 30 Minuten kein neuer Abruf (%d):\n%s", len(a.forecasts), body)
	}

	// Dienst fällt aus: erst alte Werte mit Uhrzeit, später gar keine mehr
	a.status = 500
	a.age(freshFor)
	a.do("GET", "/w/1", nil, 200, "Stand ", "Teils bewölkt")
	a.age(usableFor)
	a.do("GET", "/w/1", nil, 200, "nicht erreichbar", "Neustadt")
	a.do("POST", "/w/1/weather/search", url.Values{"query": {"Neustadt"}}, 502, "nicht erreichbar")

	// Wieder da, aber erst nach der Pause
	a.status = 0
	a.do("GET", "/w/1", nil, 200, "nicht erreichbar")
	clear(a.widget.client.failed)
	a.do("GET", "/w/1", nil, 200, "Teils bewölkt")
}

func TestPhase(t *testing.T) {
	var f forecast
	f.Daily.Date = []string{"2026-12-22", "2026-12-23"}
	f.Daily.Sunrise = []string{"2026-12-22T01:00", "2026-12-23T08:36"}
	f.Daily.Sunset = []string{"2026-12-22T23:00", "2026-12-23T16:03"}
	zone := time.FixedZone("", 3600)
	at := func(clock string) time.Time {
		local, err := time.ParseInLocation("2006-01-02 15:04", "2026-12-23 "+clock, zone)
		if err != nil {
			t.Fatal(err)
		}
		return local
	}
	for clock, want := range map[string]string{
		"03:00": "night", "08:10": "dawn", "09:10": "dawn", "12:00": "day", "15:40": "dusk", "16:40": "dusk", "17:00": "night",
	} {
		if got := f.phase(at(clock)); got != want {
			t.Errorf("%s: %s, erwartet %s", clock, got, want)
		}
	}
	// Ohne brauchbare Sonnenzeiten zählt die Angabe des Dienstes.
	f.Daily.Sunset[1] = f.Daily.Sunrise[1]
	if got := f.phase(at("12:00")); got != "night" {
		t.Errorf("Polarnacht: %s", got)
	}
	f.Daily.Sunrise = nil
	f.Current.IsDay = 1
	if got := f.phase(at("12:00")); got != "day" {
		t.Errorf("ohne Sonnenzeiten: %s", got)
	}
}
