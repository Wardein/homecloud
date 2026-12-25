package calendar

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"homecloud/internal/auth"
	"homecloud/internal/calendar"
	"homecloud/internal/dashboard"
	"homecloud/internal/store"
)

func TestMain(m *testing.M) {
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		panic(err)
	}
	time.Local = zone
	os.Exit(m.Run())
}

type app struct {
	t       *testing.T
	widget  *Widget
	mux     *http.ServeMux
	fetches int // Abrufe der Schulferien
	down    bool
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
	authService, err := auth.New(db)
	if err != nil {
		t.Fatal(err)
	}
	dash := dashboard.New(db)
	widget, err := New(db, dash, authService, calendar.NewStore(db))
	if err != nil {
		t.Fatal(err)
	}
	dash.Register(widget)
	for user := range 2 {
		if err := dash.AddDefaults(t.Context(), int64(user+1), "homepi"); err != nil {
			t.Fatal(err)
		}
	}
	a := &app{t: t, widget: widget, mux: http.NewServeMux()}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.fetches++
		if a.down {
			http.Error(w, "kaputt", http.StatusBadGateway)
			return
		}
		year := r.FormValue("validFrom")[:4]
		_, _ = w.Write([]byte(`[{"startDate":"` + year + `-06-01","endDate":"` + year + `-06-10","name":[{"text":"Testferien"}]},
			{"startDate":"` + year + `-07-01","endDate":"` + year + `-07-10","name":[{"text":"Berufsschule"}],"groups":[{"code":"DE-MV-BBS"}]}]`))
	}))
	t.Cleanup(fake.Close)
	widget.school.url = fake.URL
	dash.Routes(a.mux)
	return a
}

// do stellt eine Anfrage als Benutzer 1, dem Instanz 1 gehört.
func (a *app) do(method, path string, form url.Values, status int, want ...string) string {
	a.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.WithUser(req.Context(), auth.User{ID: 1, Name: "max"}))
	rec := httptest.NewRecorder()
	a.mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != status {
		a.t.Errorf("%s %s: %d, erwartet %d\n%s", method, path, rec.Code, status, body)
	}
	for _, s := range want {
		if !strings.Contains(body, s) {
			a.t.Errorf("%s %s: %q fehlt in\n%s", method, path, s, body)
		}
	}
	return body
}

func eventForm(changes ...string) url.Values {
	form := url.Values{"title": {"Zahnarzt <b>"}, "start_date": {"2027-05-03"}, "start_time": {"09:30"},
		"end_date": {"2027-05-03"}, "end_time": {"10:15"}, "day": {"2027-05-03"}}
	for i := 0; i < len(changes); i += 2 {
		form.Set(changes[i], changes[i+1])
	}
	return form
}

var etagPattern = regexp.MustCompile(`name="etag" value="([0-9a-f]+)"`)

func (a *app) etag() string {
	a.t.Helper()
	m := etagPattern.FindStringSubmatch(a.do("GET", "/w/1/calendar/events/1", nil, 200))
	if m == nil {
		a.t.Fatal("kein ETag im Formular")
	}
	return m[1]
}

func TestEvents(t *testing.T) {
	a := newApp(t)
	a.do("GET", "/w/1", nil, 200, "Nächste Termine", "Bundesland wählen")
	a.do("POST", "/w/1/calendar/events", eventForm("repeat", "weekly"), 200, "Montag, 3. Mai", "Zahnarzt &lt;b&gt;", "09:30–10:15")
	a.do("GET", "/w/1/calendar?month=2027-05", nil, 200, "Mai 2027", "Montag, 31. Mai, 1 Termin", "Tag der Arbeit", "Muttertag")
	a.do("GET", "/w/1/calendar/events/1?day=2027-05-10&key=20270510T073000Z", nil, 200, "Nur diesen Tag absagen", "Ganze Reihe löschen")

	etag := a.etag()
	a.do("POST", "/w/1/calendar/events/1/exclude", url.Values{"etag": {etag}, "occurrence": {"20270510T073000Z"}, "day": {"2027-05-10"}},
		200, "Montag, 10. Mai", "Keine Termine")
	a.do("PUT", "/w/1/calendar/events/1", eventForm("etag", etag), 409, "anderen Gerät")
	a.do("PUT", "/w/1/calendar/events/1", eventForm("etag", a.etag(), "all_day", "1", "end_date", "2027-05-05", "title", "Reise"),
		200, "Reise", "3.5. bis 5.5.")
	a.do("GET", "/w/1/calendar?day=2027-05-05", nil, 200, "Reise")
	if strings.Contains(a.do("GET", "/w/1/calendar?day=2027-05-06", nil, 200), `class="entry"`) {
		t.Error("ganztägiger Termin reicht einen Tag zu weit")
	}
	a.do("GET", "/w/2/calendar/events/1", nil, 404)
	a.do("DELETE", "/w/1/calendar/events/1?day=2027-05-03&etag="+a.etag(), nil, 200, "Keine Termine")
}

func TestInvalidForms(t *testing.T) {
	a := newApp(t)
	for _, changes := range [][]string{
		{"title", " "}, {"start_date", "morgen"}, {"start_time", ""}, {"end_date", "2027-05-02"}, {"end_time", "09:00"},
		{"repeat", "custom"}, {"repeat", "stündlich"}, {"repeat", "daily", "until", "2027-05-01"}, {"start_date", "0001-01-01"},
	} {
		body := a.do("POST", "/w/1/calendar/events", eventForm(changes...), 422, `role="alert"`)
		if changes[0] != "title" && !strings.Contains(body, "Zahnarzt &lt;b&gt;") {
			t.Errorf("%v: Eingaben verloren", changes)
		}
	}
	a.do("GET", "/w/1/calendar?month=quatsch&day=x", nil, 200, "Nächste Termine")
}

func TestUpcoming(t *testing.T) {
	a := newApp(t)
	now := time.Date(2027, 5, 3, 12, 0, 0, 0, time.Local)
	for _, d := range []calendar.Details{
		{Title: "vorbei", Start: now.Add(-3 * time.Hour), End: now.Add(-2 * time.Hour)},
		{Title: "läuft", Start: now.AddDate(0, 0, -1), End: now.Add(time.Hour)},
		{Title: "täglich", Start: now.Add(time.Hour), End: now.Add(2 * time.Hour), Repeat: calendar.Daily},
		{Title: "morgen", Start: now.AddDate(0, 0, 1), End: now.AddDate(0, 0, 1)},
	} {
		if _, err := a.widget.store.Create(t.Context(), 1, d); err != nil {
			t.Fatal(err)
		}
	}
	inst := dashboard.Instance{ID: 1, UserID: 1, Type: "calendar", Config: a.widget.DefaultConfig()}
	v, err := a.widget.monthView(t.Context(), inst, now, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range v.Upcoming {
		got = append(got, e.Time+" "+e.Title)
	}
	if want := "Heute läuft|Heute täglich|Morgen morgen"; strings.Join(got, "|") != want {
		t.Errorf("%q, erwartet %q", got, want)
	}
	if v.NextHoliday != "Do, 6. Mai: Christi Himmelfahrt" {
		t.Errorf("NextHoliday = %q", v.NextHoliday)
	}
}

func TestSchoolHolidays(t *testing.T) {
	a := newApp(t)
	year := time.Now().Format("2006")
	a.do("GET", "/w/1/calendar?month="+year+"-06", nil, 200)
	if a.fetches != 0 {
		t.Error("ohne Bundesland wurde der Dienst gefragt")
	}
	a.do("PUT", "/w/1/calendar/settings", url.Values{"state": {"XX"}}, 400)
	a.do("PUT", "/w/1/calendar/settings", url.Values{"state": {"MV"}, "school": {"1"}}, 200)
	a.do("GET", "/w/1/calendar?day="+year+"-06-10", nil, 200, "Testferien")
	if body := a.do("GET", "/w/1/calendar?month="+year+"-07", nil, 200); strings.Contains(body, "Berufsschule") {
		t.Error("Ferien der Berufsschulen erscheinen")
	}
	if a.fetches != 2 { // dieses und nächstes Jahr
		t.Errorf("%d Abrufe, erwartet 2", a.fetches)
	}
}

func TestSchoolHolidaysOffline(t *testing.T) {
	a := newApp(t)
	a.down = true
	year := time.Now().Format("2006")
	a.do("PUT", "/w/1/calendar/settings", url.Values{"state": {"NI"}, "school": {"1"}}, 200, "Nächste Termine")
	before := a.fetches
	a.do("GET", "/w/1/calendar?month="+year+"-06", nil, 200)
	if a.fetches != before {
		t.Error("nach einem Fehler sofort erneut gefragt")
	}
}

func TestDevices(t *testing.T) {
	a := newApp(t)
	body := a.do("POST", "/w/1/calendar/devices", url.Values{"name": {"Handy"}}, 200, "http://example.com/dav/", "nur dieses eine Mal")
	password := regexp.MustCompile(`<code>([a-z2-7-]{19})</code>`).FindStringSubmatch(body)
	if password == nil {
		t.Fatal("kein App-Passwort angezeigt")
	}
	if u, err := a.widget.auth.UserByAppPassword(t.Context(), "max", password[1]); err != nil || u.ID != 1 {
		t.Errorf("Anmeldung: %+v, %v", u, err)
	}
	if _, err := a.widget.auth.UserByAppPassword(t.Context(), "eva", password[1]); err == nil {
		t.Error("App-Passwort gilt für andere Benutzer")
	}
	if strings.Contains(a.do("GET", "/w/1/calendar/devices", nil, 200, "Handy"), password[1]) {
		t.Error("App-Passwort erneut sichtbar")
	}
	a.do("DELETE", "/w/1/calendar/devices/1", nil, 200)
	if _, err := a.widget.auth.UserByAppPassword(t.Context(), "max", password[1]); err == nil {
		t.Error("widerrufenes App-Passwort gilt noch")
	}
}
