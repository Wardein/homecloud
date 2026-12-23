package calendar

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/teambition/rrule-go"
)

// Occurrence ist ein Termin an einem bestimmten Tag. Aus einer Wiederholung
// werden viele davon.
type Occurrence struct {
	EventID   int64
	Title     string
	Location  string
	Start     time.Time
	End       time.Time // ausschließlich; ganztägig also der Tag danach
	AllDay    bool
	Recurring bool
	Key       string // kennzeichnet die Wiederholung, siehe Event.Exclude
}

func (o Occurrence) overlaps(from, to time.Time) bool {
	if o.Start.Equal(o.End) {
		return !o.Start.Before(from) && o.Start.Before(to)
	}
	return o.Start.Before(to) && o.End.After(from)
}

// maxSteps begrenzt, wie viele Wiederholungen durchgezählt werden. Täglich
// reicht das für über 100 Jahre.
const maxSteps = 40000

// text liest einen Text; bei fehlerhafter Maskierung lieber roh als gar nicht.
func text(comp *ical.Component, name string) string {
	prop := comp.Props.Get(name)
	if prop == nil {
		return ""
	}
	// Prop.Text würde an unmaskierten Kommas abschneiden.
	list, err := prop.TextList()
	if err != nil {
		return prop.Value
	}
	return strings.Join(list, ",")
}

// span ist die Dauer eines Termins, ganztägig in Tagen, damit die
// Zeitumstellung nichts verschiebt.
type span struct {
	days     int
	duration time.Duration
}

func (s span) end(start time.Time) time.Time {
	return start.AddDate(0, 0, s.days).Add(s.duration)
}

func spanOf(comp *ical.Component, start time.Time, allDay bool) span {
	var length time.Duration
	if end, endAllDay, err := parseTime(comp.Props.Get(ical.PropDateTimeEnd)); err == nil && endAllDay == allDay {
		if allDay {
			return span{days: max(1, daysBetween(start, end))}
		}
		length = end.Sub(start)
	} else if prop := comp.Props.Get(ical.PropDuration); prop != nil {
		length, _ = prop.Duration()
	}
	if allDay {
		return span{days: max(1, int(length/(24*time.Hour)))}
	}
	return span{duration: max(0, length)}
}

func daysBetween(a, b time.Time) int {
	return int(math.Round(b.Sub(a).Hours() / 24))
}

func newOccurrence(comp *ical.Component, start time.Time, allDay bool, length span) Occurrence {
	o := Occurrence{
		Title:    text(comp, ical.PropSummary),
		Location: text(comp, ical.PropLocation),
		Start:    start.In(time.Local),
		End:      length.end(start).In(time.Local),
		AllDay:   allDay,
		Key:      key(start, allDay),
	}
	if o.Title == "" {
		o.Title = "Ohne Titel"
	}
	return o
}

func cancelled(comp *ical.Component) bool {
	return strings.EqualFold(text(comp, ical.PropStatus), "CANCELLED")
}

// split trennt den eigentlichen Termin von einzeln geänderten Wiederholungen.
func split(cal *ical.Calendar) (master *ical.Component, overrides []*ical.Component) {
	for _, comp := range cal.Children {
		switch {
		case comp.Name != ical.CompEvent:
		case comp.Props.Get(ical.PropRecurrenceID) != nil:
			overrides = append(overrides, comp)
		case master == nil:
			master = comp
		}
	}
	return master, overrides
}

func isRecurring(master *ical.Component) bool {
	return master != nil && (master.Props.Get(ical.PropRecurrenceRule) != nil || master.Props.Get(ical.PropRecurrenceDates) != nil)
}

// expand liefert alle Termine, die den Zeitraum berühren.
func expand(cal *ical.Calendar, from, to time.Time) []Occurrence {
	master, overrides := split(cal)
	recurring := isRecurring(master)
	var found []Occurrence
	add := func(o Occurrence) {
		o.Recurring = recurring
		if o.overlaps(from, to) {
			found = append(found, o)
		}
	}

	changed := map[string]bool{}
	for _, comp := range overrides {
		original, allDay, err := parseTime(comp.Props.Get(ical.PropRecurrenceID))
		if err != nil {
			continue
		}
		changed[key(original, allDay)] = true
		start, startAllDay, err := parseTime(comp.Props.Get(ical.PropDateTimeStart))
		if err != nil || cancelled(comp) {
			continue
		}
		o := newOccurrence(comp, start, startAllDay, spanOf(comp, start, startAllDay))
		o.Key = key(original, allDay)
		add(o)
	}
	if master == nil || cancelled(master) {
		return found
	}
	start, allDay, err := parseTime(master.Props.Get(ical.PropDateTimeStart))
	if err != nil {
		return found
	}
	length := spanOf(master, start, allDay)
	eachStart(master, start, allDay, to, func(t time.Time) {
		if !changed[key(t, allDay)] {
			add(newOccurrence(master, t, allDay, length))
		}
	})
	return found
}

// eachStart nennt die Anfangszeiten vor to, ohne die gestrichenen.
func eachStart(master *ical.Component, start time.Time, allDay bool, to time.Time, yield func(time.Time)) {
	excluded := map[string]bool{}
	eachDate(master, ical.PropExceptionDates, func(t time.Time, dateOnly bool) {
		excluded[key(t, dateOnly)] = true
	})
	seen := map[string]bool{}
	visit := func(t time.Time) {
		k := key(t, allDay)
		// Manche Programme streichen auch Termine mit Uhrzeit nur per Datum.
		if t.Before(to) && !seen[k] && !excluded[k] && !excluded[t.Format(dateFormat)] {
			seen[k] = true
			yield(t)
		}
	}

	// Der Beginn zählt immer, auch wenn er nicht zur Regel passt.
	visit(start)
	if rule := ruleOf(master, start, allDay); rule != nil {
		next := rule.Iterator()
		for range maxSteps {
			t, ok := next()
			if !ok || !t.Before(to) {
				break
			}
			visit(t)
		}
	}
	eachDate(master, ical.PropRecurrenceDates, func(t time.Time, _ bool) { visit(t) })
}

// eachDate liest EXDATE und RDATE, die mehrere Werte enthalten können.
func eachDate(comp *ical.Component, name string, yield func(t time.Time, allDay bool)) {
	for _, prop := range comp.Props.Values(name) {
		for value := range strings.SplitSeq(prop.Value, ",") {
			if t, allDay, err := parseValue(&prop, value); err == nil {
				yield(t, allDay)
			}
		}
	}
}

// ruleOf liest die Wiederholungsregel oder liefert nil. Regeln im Stunden-
// oder Minutentakt werden nicht ausgerechnet, sie würden die Seite fluten.
func ruleOf(master *ical.Component, start time.Time, allDay bool) *rrule.RRule {
	prop := master.Props.Get(ical.PropRecurrenceRule)
	if prop == nil {
		return nil
	}
	value := strings.ToUpper(strings.TrimSpace(prop.Value))
	option, err := rrule.StrToROptionInLocation(value, start.Location())
	if err != nil || option.Freq > rrule.DAILY {
		return nil
	}
	option.Dtstart = start
	if until := ruleParts(value)["UNTIL"]; len(until) == len(dateFormat) && !allDay {
		option.Until = option.Until.AddDate(0, 0, 1).Add(-time.Second)
	}
	rule, err := rrule.NewRRule(*option)
	if err != nil {
		return nil
	}
	return rule
}

func ruleParts(rule string) map[string]string {
	parts := map[string]string{}
	for part := range strings.SplitSeq(strings.ToUpper(rule), ";") {
		name, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		parts[name] = value
	}
	return parts
}

func sortOccurrences(list []Occurrence) {
	slices.SortStableFunc(list, func(a, b Occurrence) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}
		if a.AllDay != b.AllDay {
			if a.AllDay {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Title, b.Title)
	})
}
