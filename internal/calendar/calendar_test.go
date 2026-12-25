package calendar

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

func newStore(t *testing.T) *Store {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec("INSERT INTO users (id, name, password_hash) VALUES (1, 'max', ''), (2, 'eva', '')"); err != nil {
		t.Fatal(err)
	}
	return NewStore(db)
}

func at(value string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", value, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

func ics(events ...string) string {
	return strings.ReplaceAll("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:test\n"+strings.Join(events, "\n")+"\nEND:VCALENDAR\n", "\n", "\r\n")
}

func event(lines string) string {
	return "BEGIN:VEVENT\nDTSTAMP:20260101T000000Z\n" + lines + "\nEND:VEVENT"
}

// starts nennt die Anfangszeiten aller Termine im Zeitraum.
func (s *Store) starts(t *testing.T, from, to string) []string {
	t.Helper()
	list, err := s.Between(t.Context(), 1, at(from+" 00:00"), at(to+" 00:00"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range list {
		got = append(got, o.Start.Format("01-02 15:04")+" "+o.Title)
	}
	return got
}

func (s *Store) load(t *testing.T, content string) {
	t.Helper()
	if got, err := s.Import(t.Context(), 1, strings.NewReader(content)); err != nil || got.Skipped > 0 {
		t.Fatal(got, err)
	}
}

func equal(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("erhalten:\n%s\nerwartet:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestExpand(t *testing.T) {
	tests := map[string]struct {
		content  string
		from, to string
		want     []string
	}{
		"Uhrzeit bleibt über die Zeitumstellung": {
			ics(event("UID:a\nSUMMARY:x\nDTSTART;TZID=Europe/Berlin:20260322T090000\nDURATION:PT1H\nRRULE:FREQ=WEEKLY")),
			"2026-03-20", "2026-04-01", []string{"03-22 09:00 x", "03-29 09:00 x"},
		},
		"Ausnahme und verschobener Termin": {
			ics(event("UID:a\nSUMMARY:x\nDTSTART:20260105T080000Z\nDTEND:20260105T090000Z\nRRULE:FREQ=DAILY;COUNT=4\nEXDATE:20260106T080000Z"),
				event("UID:a\nSUMMARY:y\nRECURRENCE-ID;TZID=Europe/Berlin:20260107T090000\nDTSTART:20260107T150000Z")),
			"2026-01-01", "2026-02-01", []string{"01-05 09:00 x", "01-07 16:00 y", "01-08 09:00 x"},
		},
		"abgesagte Wiederholung": {
			ics(event("UID:a\nSUMMARY:x\nDTSTART;VALUE=DATE:20260105\nRRULE:FREQ=DAILY;COUNT=2"),
				event("UID:a\nRECURRENCE-ID;VALUE=DATE:20260106\nDTSTART;VALUE=DATE:20260106\nSTATUS:CANCELLED")),
			"2026-01-01", "2026-02-01", []string{"01-05 00:00 x"},
		},
		"Zeitzone aus Outlook": {
			ics(event("UID:a\nSUMMARY:x\nDTSTART;TZID=W. Europe Standard Time:20260701T090000")),
			"2026-07-01", "2026-07-02", []string{"07-01 09:00 x"},
		},
		"UNTIL zählt mit": {
			ics(event("UID:a\nSUMMARY:x\nDTSTART;TZID=Europe/Berlin:20260105T200000\nRRULE:FREQ=DAILY;UNTIL=20260106")),
			"2026-01-01", "2026-02-01", []string{"01-05 20:00 x", "01-06 20:00 x"},
		},
		"zusätzliche Termine": {
			ics(event("UID:a\nSUMMARY:x\nDTSTART;VALUE=DATE:20260105\nRDATE;VALUE=DATE:20260110,20260112")),
			"2026-01-01", "2026-02-01", []string{"01-05 00:00 x", "01-10 00:00 x", "01-12 00:00 x"},
		},
		"mehrtägig, begann vorher": {
			ics(event("UID:a\nSUMMARY:x\nDTSTART;VALUE=DATE:20251230\nDTEND;VALUE=DATE:20260102")),
			"2026-01-01", "2026-02-01", []string{"12-30 00:00 x"},
		},
		"Enddatum zählt nicht mit": {
			ics(event("UID:a\nSUMMARY:x\nDTSTART;VALUE=DATE:20251230\nDTEND;VALUE=DATE:20260101")),
			"2026-01-01", "2026-02-01", nil,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newStore(t)
			s.load(t, tt.content)
			equal(t, s.starts(t, tt.from, tt.to), tt.want...)
		})
	}
}

func TestDetailsRoundTrip(t *testing.T) {
	s := newStore(t)
	in := Details{
		Title: "Zahnarzt; Dr. Müller, 2. Stock", Description: "Zeile 1\nZeile 2", Location: "Köln",
		Start: at("2026-12-28 10:00"), End: at("2026-12-28 11:00"), Repeat: Weekly, Until: at("2027-01-11 00:00"),
	}
	if _, err := s.Create(t.Context(), 1, in); err != nil {
		t.Fatal(err)
	}
	equal(t, s.starts(t, "2026-12-01", "2027-03-01"),
		"12-28 10:00 "+in.Title, "01-04 10:00 "+in.Title, "01-11 10:00 "+in.Title)
	e, err := s.Get(t.Context(), 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	got := e.Details()
	if got.Until.Format(time.DateOnly) != "2027-01-11" {
		t.Errorf("Until = %v", got.Until)
	}
	got.Until = in.Until
	if !got.Start.Equal(in.Start) || !got.End.Equal(in.End) {
		t.Errorf("Zeiten: %v bis %v", got.Start, got.End)
	}
	got.Start, got.End = in.Start, in.End
	if got != in {
		t.Errorf("erhalten %+v, erwartet %+v", got, in)
	}
	if _, err := s.Get(t.Context(), 2, 1); err == nil {
		t.Error("fremder Termin lesbar")
	}
	if err := s.Update(t.Context(), 1, 1, "alt", in); !errors.Is(err, ErrConflict) {
		t.Errorf("veralteter Stand: %v", err)
	}
}

// Was die Seite nicht kennt, muss beim Bearbeiten erhalten bleiben.
func TestUpdateKeepsForeignData(t *testing.T) {
	s := newStore(t)
	s.load(t, ics(
		event("UID:a\nSUMMARY:alt\nDTSTART;TZID=America/New_York:20260105T080000\nDTEND;TZID=America/New_York:20260105T090000\n"+
			"RRULE:FREQ=WEEKLY;BYDAY=MO,WE\nEXDATE;TZID=America/New_York:20260107T080000\nX-APPLE-FOO:1\n"+
			"BEGIN:VALARM\nACTION:DISPLAY\nTRIGGER:-PT15M\nEND:VALARM"),
		event("UID:a\nSUMMARY:geändert\nRECURRENCE-ID;TZID=America/New_York:20260112T080000\nDTSTART;TZID=America/New_York:20260112T120000")))
	edit := func(change func(*Details)) string {
		t.Helper()
		e, err := s.Get(t.Context(), 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		d := e.Details()
		change(&d)
		if err := s.Update(t.Context(), 1, 1, e.ETag, d); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := s.Export(t.Context(), 1, &buf); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	out := edit(func(d *Details) {
		if d.Repeat != Custom {
			t.Errorf("Repeat = %q", d.Repeat)
		}
		d.Title = "neu"
	})
	for _, want := range []string{"SUMMARY:neu", "TRIGGER:-PT15M", "X-APPLE-FOO:1", "BYDAY=MO,WE", "DTSTART;TZID=America/New_York:20260105T080000"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q fehlt in\n%s", want, out)
		}
	}
	// Eine Stunde später: Ausnahmen wandern mit.
	edit(func(d *Details) { d.Start, d.End = d.Start.Add(time.Hour), d.End.Add(time.Hour) })
	equal(t, s.starts(t, "2026-01-01", "2026-01-15"), "01-05 15:00 neu", "01-12 18:00 geändert", "01-14 15:00 neu")
	// Ohne Wiederholung bleiben keine einzelnen Termine übrig.
	edit(func(d *Details) { d.Repeat = Never })
	equal(t, s.starts(t, "2026-01-01", "2026-02-01"), "01-05 15:00 neu")
}

func TestExclude(t *testing.T) {
	s := newStore(t)
	if _, err := s.Create(t.Context(), 1, Details{Title: "x", Start: at("2026-03-28 09:00"), End: at("2026-03-28 10:00"), Repeat: Daily}); err != nil {
		t.Fatal(err)
	}
	list, _ := s.Between(t.Context(), 1, at("2026-03-29 00:00"), at("2026-03-30 00:00"))
	e, _ := s.Get(t.Context(), 1, 1)
	if err := s.Exclude(t.Context(), 1, 1, e.ETag, list[0].Key); err != nil {
		t.Fatal(err)
	}
	equal(t, s.starts(t, "2026-03-28", "2026-03-31"), "03-28 09:00 x", "03-30 09:00 x")
}

func TestImport(t *testing.T) {
	s := newStore(t)
	content := ics(event("UID:a\nSUMMARY:x\nDTSTART:20260105T080000Z"), event("SUMMARY:ohne UID\nDTSTART:20260106T080000Z"),
		event("UID:c\nSUMMARY:ohne Beginn"), "BEGIN:VTODO\nUID:t\nDTSTAMP:20260101T000000Z\nEND:VTODO")
	if got, err := s.Import(t.Context(), 1, strings.NewReader(content)); err != nil || got != (Imported{2, 0, 2}) {
		t.Errorf("%+v, %v", got, err)
	}
	if got, err := s.Import(t.Context(), 1, strings.NewReader(ics(event("UID:a\nSUMMARY:neu\nDTSTART:20260105T080000Z")))); err != nil || got != (Imported{0, 1, 0}) {
		t.Errorf("%+v, %v", got, err)
	}
	equal(t, s.starts(t, "2026-01-01", "2026-02-01"), "01-05 09:00 neu", "01-06 09:00 ohne UID")
	for _, broken := range []string{"", "Hallo", "BEGIN:VCALENDAR\r\nEND:VEVENT\r\n", "BEGIN:VCALENDAR\r\nX;"} {
		if _, err := s.Import(t.Context(), 1, strings.NewReader(broken)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", broken, err)
		}
	}
}

func TestExportEmptyAndFolded(t *testing.T) {
	s := newStore(t)
	var buf bytes.Buffer
	if err := s.Export(t.Context(), 1, &buf); err != nil || !strings.HasPrefix(buf.String(), "BEGIN:VCALENDAR\r\n") {
		t.Fatal(buf.String(), err)
	}
	title := strings.Repeat("Übergröße ", 20) + "Ende"
	if _, err := s.Create(t.Context(), 1, Details{Title: title, Start: at("2026-01-05 09:00"), End: at("2026-01-05 10:00")}); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := s.Export(t.Context(), 1, &buf); err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(buf.String(), "\r\n") {
		if len(line) > 75 {
			t.Errorf("Zeile mit %d Bytes: %q", len(line), line)
		}
	}
	if !strings.Contains(buf.String(), "BEGIN:VTIMEZONE") {
		t.Error("VTIMEZONE fehlt")
	}
	other := newStore(t)
	other.load(t, buf.String())
	equal(t, other.starts(t, "2026-01-01", "2026-02-01"), "01-05 09:00 "+title)
}

func TestTimezone(t *testing.T) {
	comp := timezone(time.Local)
	var rules []string
	for _, c := range comp.Children {
		rules = append(rules, c.Name+" "+c.Props.Get("DTSTART").Value+" "+c.Props.Get("TZOFFSETTO").Value+" "+c.Props.Get("RRULE").Value)
	}
	equal(t, rules, "DAYLIGHT 19700329T020000 +0200 FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU",
		"STANDARD 19701025T030000 +0100 FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU")
}

func TestHolidays(t *testing.T) {
	list := func(days []NamedDay) []string {
		var got []string
		for _, d := range days {
			got = append(got, d.Date.Format("01-02")+" "+d.Name)
		}
		slices.Sort(got)
		return got
	}
	// Verglichen mit openholidaysapi.org
	equal(t, list(Holidays(2027, "BY")), "01-01 Neujahr", "01-06 Heilige Drei Könige", "03-26 Karfreitag", "03-29 Ostermontag",
		"05-01 Tag der Arbeit", "05-06 Christi Himmelfahrt", "05-17 Pfingstmontag", "05-27 Fronleichnam",
		"08-15 Mariä Himmelfahrt", "10-03 Tag der Deutschen Einheit", "11-01 Allerheiligen",
		"12-25 1. Weihnachtsfeiertag", "12-26 2. Weihnachtsfeiertag")
	if n := len(Holidays(2027, "")); n != 9 {
		t.Errorf("%d bundesweite Feiertage", n)
	}
	for year, want := range map[int]string{2025: "11-19", 2026: "11-18", 2027: "11-17"} {
		if !slices.Contains(list(Holidays(year, "SN")), want+" Buß- und Bettag") {
			t.Errorf("Buß- und Bettag %d", year)
		}
	}
	special := list(SpecialDays(2026))
	for _, want := range []string{"02-16 Rosenmontag", "05-10 Muttertag", "11-29 1. Advent", "12-20 4. Advent", "11-22 Totensonntag",
		"03-29 Beginn der Sommerzeit", "10-25 Ende der Sommerzeit"} {
		if !slices.Contains(special, want) {
			t.Errorf("%s fehlt in %v", want, special)
		}
	}
	if got := advent(2023).Format("01-02"); got != "12-24" {
		t.Errorf("4. Advent 2023: %s", got)
	}
}
