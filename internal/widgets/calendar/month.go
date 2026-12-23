package calendar

import (
	"context"
	"fmt"
	"strings"
	"time"

	"homecloud/internal/calendar"
	"homecloud/internal/dashboard"
)

const (
	shownPerDay = 2 // Termine je Tagesfeld, bevor "+3" erscheint
	upcomingMax = 5
)

var (
	weekdays = [...]string{"Sonntag", "Montag", "Dienstag", "Mittwoch", "Donnerstag", "Freitag", "Samstag"}
	months   = [...]string{"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"}
)

func monthName(t time.Time) string { return months[t.Month()-1] }

// longDate liefert z. B. "Donnerstag, 24. Dezember".
func longDate(t time.Time) string {
	return fmt.Sprintf("%s, %d. %s", weekdays[t.Weekday()], t.Day(), monthName(t))
}

// shortDate liefert "Heute", "Morgen" oder z. B. "Do, 24. Dezember", in einem
// anderen Jahr mit Jahreszahl.
func shortDate(t, today time.Time) string {
	switch {
	case sameDay(t, today):
		return "Heute"
	case sameDay(t, today.AddDate(0, 0, 1)):
		return "Morgen"
	}
	s := fmt.Sprintf("%s, %d. %s", weekdays[t.Weekday()][:2], t.Day(), monthName(t))
	if t.Year() != today.Year() {
		s += fmt.Sprintf(" %d", t.Year())
	}
	return s
}

func sameDay(a, b time.Time) bool { return a.Format(time.DateOnly) == b.Format(time.DateOnly) }

func midnight(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
}

// entry ist ein Termin, wie er an einem bestimmten Tag erscheint.
type entry struct {
	calendar.Occurrence
	Path    string
	ShowDay bool   // Tag dazuschreiben, er steht dann in Time
	Day     string // Tag, unter dem der Termin in der Liste steht
	When    string // z. B. "09:30–10:15"
	Time    string // kurz fürs Tagesfeld, leer an Folgetagen
}

type cell struct {
	Date     time.Time
	Key      string // 2026-12-24
	Label    string // für Vorleseprogramme
	Outside  bool   // gehört zum Nachbarmonat
	Weekend  bool
	Today    bool
	Selected bool
	Holiday  string
	Special  string
	Vacation string
	Entries  []entry
	More     int
}

type week struct {
	Number int
	Days   []cell
}

type view struct {
	InstanceID     int64
	Path, Self     string
	Title          string
	Previous, Next string // Monate
	OtherMonth     bool   // nicht der aktuelle, "Heute" anbieten
	NeedsState     bool
	Weeks          []week
	Selected       *cell // angeklickter Tag mit allen Terminen
	SelectedTitle  string
	NewDay         string
	Upcoming       []entry
	NextHoliday    string
	NextVacation   string
}

// marks sind Feiertage, besondere Tage und Ferien, nach Datum abrufbar.
type marks struct {
	holidays, special map[string]string
	vacations         []vacation
}

func (m marks) vacation(t time.Time) string {
	for _, v := range m.vacations {
		if v.contains(t) {
			return v.Name
		}
	}
	return ""
}

func (c *Widget) marks(ctx context.Context, s settings, from, to time.Time) (marks, error) {
	m := marks{holidays: map[string]string{}, special: map[string]string{}}
	add := func(into map[string]string, days []calendar.NamedDay) {
		for _, d := range days {
			key := d.Date.Format(time.DateOnly)
			if old := into[key]; old != "" {
				d.Name = old + ", " + d.Name
			}
			into[key] = d.Name
		}
	}
	for year := from.Year(); year <= to.Year(); year++ {
		add(m.holidays, calendar.Holidays(year, s.State))
		if s.Special {
			add(m.special, calendar.SpecialDays(year))
		}
		if s.School && s.State != "" {
			list, err := c.school.year(ctx, s.State, year)
			if err != nil {
				return m, err
			}
			m.vacations = append(m.vacations, list...)
		}
	}
	// Was in einem Land gesetzlicher Feiertag ist, nicht doppelt nennen
	for key, name := range m.special {
		if m.holidays[key] == name {
			delete(m.special, key)
		}
	}
	return m, nil
}

// monthView baut die Ansicht. Ohne selected erscheinen neben dem Monat die
// nächsten Termine, sonst die des gewählten Tages.
func (c *Widget) monthView(ctx context.Context, inst dashboard.Instance, month time.Time, selected *time.Time, now time.Time) (view, error) {
	s, err := readSettings(inst)
	if err != nil {
		return view{}, err
	}
	first := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.Local)
	next := first.AddDate(0, 1, 0)
	from := first.AddDate(0, 0, -(int(first.Weekday())+6)%7) // Wochen beginnen am Montag
	to := next.AddDate(0, 0, (8-int(next.Weekday()))%7)
	today := midnight(now)

	path := fmt.Sprintf("/w/%d/calendar", inst.ID)
	v := view{
		InstanceID: inst.ID, Path: path,
		Title:      fmt.Sprintf("%s %d", monthName(first), first.Year()),
		Previous:   first.AddDate(0, -1, 0).Format(monthFormat),
		Next:       next.Format(monthFormat),
		OtherMonth: first.Year() != today.Year() || first.Month() != today.Month(),
		NeedsState: s.State == "",
		NewDay:     today.Format(time.DateOnly),
	}
	// Ohne feste Angaben wandert die Ansicht um Mitternacht mit.
	v.Self = path
	if v.OtherMonth {
		v.Self += "?month=" + first.Format(monthFormat)
	}

	m, err := c.marks(ctx, s, from, to)
	if err != nil {
		return v, err
	}
	found, err := c.store.Between(ctx, inst.UserID, from, to)
	if err != nil {
		return v, err
	}
	for day := from; day.Before(to); day = day.AddDate(0, 0, 1) {
		if day.Weekday() == time.Monday {
			_, number := day.ISOWeek()
			v.Weeks = append(v.Weeks, week{Number: number})
		}
		key := day.Format(time.DateOnly)
		d := cell{
			Date: day, Key: key,
			Outside: day.Month() != first.Month(),
			Weekend: day.Weekday() == time.Saturday || day.Weekday() == time.Sunday,
			Today:   day.Equal(today),
			Holiday: m.holidays[key], Special: m.special[key], Vacation: m.vacation(day),
			Entries: entriesOn(path, found, day),
		}
		d.Label = label(d)
		if selected != nil && day.Equal(*selected) {
			d.Selected = true
			full := d
			v.Selected, v.SelectedTitle, v.NewDay = &full, longDate(day), key
			v.Self = path + "?day=" + key
		}
		if len(d.Entries) > shownPerDay {
			d.More = len(d.Entries) - (shownPerDay - 1)
			d.Entries = d.Entries[:shownPerDay-1]
		}
		w := &v.Weeks[len(v.Weeks)-1]
		w.Days = append(w.Days, d)
	}
	if v.Selected == nil {
		err = c.upcoming(ctx, inst, s, &v, now)
	}
	return v, err
}

func label(d cell) string {
	parts := []string{longDate(d.Date)}
	for _, name := range []string{d.Holiday, d.Special, d.Vacation} {
		if name != "" {
			parts = append(parts, name)
		}
	}
	switch n := len(d.Entries); n {
	case 0:
	case 1:
		parts = append(parts, "1 Termin")
	default:
		parts = append(parts, fmt.Sprintf("%d Termine", n))
	}
	return strings.Join(parts, ", ")
}

func entriesOn(path string, found []calendar.Occurrence, day time.Time) []entry {
	end := day.AddDate(0, 0, 1)
	var list []entry
	for _, o := range found {
		if !o.Start.Before(end) || o.End.Before(day) || o.End.Equal(day) && !o.Start.Equal(day) {
			continue
		}
		e := entry{Occurrence: o, Path: path, Day: day.Format(time.DateOnly), When: when(o)}
		if !o.AllDay && !o.Start.Before(day) {
			e.Time = o.Start.Format("15:04")
		}
		list = append(list, e)
	}
	return list
}

// lastDay ist der letzte Tag, den der Termin noch berührt.
func lastDay(o calendar.Occurrence) time.Time {
	if o.End.After(o.Start) {
		return midnight(o.End.Add(-time.Second))
	}
	return midnight(o.Start)
}

func when(o calendar.Occurrence) string {
	short := func(t time.Time) string { return fmt.Sprintf("%d.%d.", t.Day(), t.Month()) }
	last := lastDay(o)
	oneDay := sameDay(o.Start, last)
	switch {
	case o.AllDay && oneDay:
		return "Ganztägig"
	case o.AllDay:
		return short(o.Start) + " bis " + short(last)
	case o.Start.Equal(o.End):
		return o.Start.Format("15:04")
	case oneDay:
		return o.Start.Format("15:04") + "–" + o.End.Format("15:04")
	}
	return short(o.Start) + " " + o.Start.Format("15:04") + " bis " + short(o.End) + " " + o.End.Format("15:04")
}

func (c *Widget) upcoming(ctx context.Context, inst dashboard.Instance, s settings, v *view, now time.Time) error {
	today := midnight(now)
	horizon := today.AddDate(1, 0, 0)
	found, err := c.store.Between(ctx, inst.UserID, now, horizon)
	if err != nil {
		return err
	}
	// Von einer Reihe zählt nur der nächste Termin, sonst füllte ein täglicher
	// die ganze Liste.
	seen := map[int64]bool{}
	for _, o := range found {
		if seen[o.EventID] {
			continue
		}
		seen[o.EventID] = true
		if len(v.Upcoming) == upcomingMax {
			break
		}
		day := midnight(o.Start)
		if day.Before(today) {
			day = today // läuft gerade
		}
		v.Upcoming = append(v.Upcoming, entry{
			Occurrence: o, Path: v.Path, ShowDay: true, Day: day.Format(time.DateOnly), Time: shortDate(day, today), When: when(o),
		})
	}

	m, err := c.marks(ctx, s, today, horizon)
	if err != nil {
		return err
	}
	for day := today; day.Before(horizon); day = day.AddDate(0, 0, 1) {
		if name := m.holidays[day.Format(time.DateOnly)]; name != "" {
			v.NextHoliday = shortDate(day, today) + ": " + name
			break
		}
	}
	date := today.Format(time.DateOnly)
	var next *vacation
	for i, vac := range m.vacations {
		if vac.End >= date && (next == nil || vac.Start < next.Start) {
			next = &m.vacations[i]
		}
	}
	if next != nil {
		start, _ := time.ParseInLocation(time.DateOnly, next.Start, time.Local)
		end, _ := time.ParseInLocation(time.DateOnly, next.End, time.Local)
		if next.Start <= date {
			v.NextVacation = next.Name + " bis " + shortDate(end, today)
		} else {
			v.NextVacation = next.Name + " ab " + shortDate(start, today)
		}
	}
	return nil
}
