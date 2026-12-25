package calendar

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-ical"
)

const productID = "-//Homecloud//Kalender//DE"

// Repeat ist eine der Wiederholungen, die das Formular anbietet.
type Repeat string

const (
	Never    Repeat = ""
	Daily    Repeat = "daily"
	Weekly   Repeat = "weekly"
	Biweekly Repeat = "biweekly"
	Monthly  Repeat = "monthly"
	Yearly   Repeat = "yearly"
	// Custom ist eine Regel aus einem anderen Programm. Sie bleibt, wie sie ist.
	Custom Repeat = "custom"
)

var rules = map[Repeat]string{
	Daily:    "FREQ=DAILY",
	Weekly:   "FREQ=WEEKLY",
	Biweekly: "FREQ=WEEKLY;INTERVAL=2",
	Monthly:  "FREQ=MONTHLY",
	Yearly:   "FREQ=YEARLY",
}

// Valid meldet, ob das Formular diesen Wert schicken darf.
func (r Repeat) Valid() bool { return r == Never || r == Custom || rules[r] != "" }

// Details sind die Angaben, die man auf der Seite bearbeiten kann. Alles andere
// im Termin, z. B. Erinnerungen vom Handy, bleibt beim Speichern erhalten.
type Details struct {
	Title       string
	Location    string
	Description string
	AllDay      bool
	Start       time.Time
	End         time.Time // ausschließlich, wie bei Occurrence
	Repeat      Repeat
	Until       time.Time // letzter Tag der Wiederholung, null: ohne Ende
}

// Check prüft die Angaben. Der Fehler ist ein ganzer Satz für den Benutzer.
func (d Details) Check() error {
	switch {
	case d.Title == "":
		return errors.New("Bitte einen Titel eingeben.")
	case utf8.RuneCountInString(d.Title) > 200 || utf8.RuneCountInString(d.Location) > 500 || len(d.Description) > 100_000:
		return errors.New("Der Text ist zu lang.")
	case d.End.Before(d.Start) || d.AllDay && !d.End.After(d.Start):
		return errors.New("Das Ende liegt vor dem Anfang.")
	case !d.Repeat.Valid():
		return errors.New("Unbekannte Wiederholung.")
	case !d.Until.IsZero() && d.Until.Before(date(d.Start.Year(), d.Start.Month(), d.Start.Day())):
		return errors.New("Die Wiederholung endet vor dem ersten Termin.")
	}
	return nil
}

// Details liest die Angaben des Termins. Bei einer Reihe gelten sie für den
// ersten Termin.
func (e Event) Details() Details {
	master, overrides := split(e.cal)
	if master == nil {
		if len(overrides) == 0 {
			return Details{}
		}
		master = overrides[0]
	}
	start, allDay, err := parseTime(master.Props.Get(ical.PropDateTimeStart))
	if err != nil {
		return Details{}
	}
	d := Details{
		Title:       text(master, ical.PropSummary),
		Location:    text(master, ical.PropLocation),
		Description: text(master, ical.PropDescription),
		AllDay:      allDay,
		Start:       start.In(time.Local),
		End:         spanOf(master, start, allDay).end(start).In(time.Local),
	}
	d.Repeat, d.Until = repeatOf(master, start)
	return d
}

func repeatOf(master *ical.Component, start time.Time) (Repeat, time.Time) {
	prop := master.Props.Get(ical.PropRecurrenceRule)
	if prop == nil {
		if isRecurring(master) {
			return Custom, time.Time{}
		}
		return Never, time.Time{}
	}
	parts := ruleParts(prop.Value)
	var until time.Time
	if value, ok := parts["UNTIL"]; ok {
		t, _, err := parseValue(prop, value)
		if err != nil {
			return Custom, time.Time{}
		}
		until = t.In(time.Local)
	}
	// Überflüssige Angaben, die andere Programme gern dazuschreiben
	if parts["FREQ"] == "WEEKLY" && parts["BYDAY"] == strings.ToUpper(start.Weekday().String()[:2]) {
		delete(parts, "BYDAY")
	}
	if parts["INTERVAL"] == "1" {
		delete(parts, "INTERVAL")
	}
	delete(parts, "UNTIL")
	delete(parts, "WKST")
	for repeat, rule := range rules {
		want := ruleParts(rule)
		same := len(want) == len(parts)
		for name, value := range want {
			same = same && parts[name] == value
		}
		if same {
			return repeat, until
		}
	}
	return Custom, time.Time{}
}

func setText(comp *ical.Component, name, value string) {
	if value == "" {
		comp.Props.Del(name)
		return
	}
	comp.Props.SetText(name, strings.ReplaceAll(value, "\r\n", "\n"))
}

// newCalendar baut aus den Angaben einen neuen Termin.
func newCalendar(d Details) *ical.Calendar {
	cal := emptyCalendar()
	event := ical.NewComponent(ical.CompEvent)
	event.Props.SetText(ical.PropUID, strings.ToLower(rand.Text())+"@homecloud")
	event.Props.Set(timeProp(ical.PropCreated, time.Now().UTC(), false))
	cal.Children = append(cal.Children, event)
	apply(cal, d)
	return cal
}

func emptyCalendar() *ical.Calendar {
	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropVersion, "2.0")
	cal.Props.SetText(ical.PropProductID, productID)
	return cal
}

// apply überträgt die Angaben in den Termin.
func apply(cal *ical.Calendar, d Details) {
	event, overrides := split(cal)
	if event == nil {
		event = overrides[0]
	}
	setText(event, ical.PropSummary, d.Title)
	setText(event, ical.PropLocation, d.Location)
	setText(event, ical.PropDescription, d.Description)

	oldStart, oldAllDay, err := parseTime(event.Props.Get(ical.PropDateTimeStart))
	isNew := err != nil
	oldEnd := oldStart
	if !isNew {
		oldEnd = spanOf(event, oldStart, oldAllDay).end(oldStart)
	}
	// Unveränderte Zeiten bleiben stehen, auch in einer fremden Zeitzone.
	if isNew || oldAllDay != d.AllDay || !oldStart.Equal(d.Start) || !oldEnd.Equal(d.End) {
		event.Props.Set(timeProp(ical.PropDateTimeStart, d.Start, d.AllDay))
		event.Props.Set(timeProp(ical.PropDateTimeEnd, d.End, d.AllDay))
		event.Props.Del(ical.PropDuration)
		if !d.AllDay {
			ensureTimezone(cal, d.Start.Location())
		}
		if !isNew && oldAllDay == d.AllDay {
			shiftExceptions(cal, event, oldStart, d.Start, d.AllDay)
		}
	}

	switch d.Repeat {
	case Custom:
	case Never:
		for _, name := range []string{ical.PropRecurrenceRule, ical.PropRecurrenceDates, ical.PropExceptionDates} {
			event.Props.Del(name)
		}
	default:
		rule := ical.NewProp(ical.PropRecurrenceRule)
		rule.Value = rules[d.Repeat]
		if !d.Until.IsZero() {
			// Der letzte Tag zählt mit. Mit Uhrzeit verlangt der Standard UTC.
			last := date(d.Until.Year(), d.Until.Month(), d.Until.Day())
			if d.AllDay {
				rule.Value += ";UNTIL=" + last.Format(dateFormat)
			} else {
				rule.Value += ";UNTIL=" + last.AddDate(0, 0, 1).Add(-time.Second).UTC().Format(utcFormat)
			}
		}
		event.Props.Set(rule)
	}
	dropStaleOverrides(cal)
	touch(event)
}

// touch vermerkt die Änderung, damit andere Geräte sie als neuer erkennen.
func touch(event *ical.Component) {
	now := time.Now().UTC()
	event.Props.Set(timeProp(ical.PropDateTimeStamp, now, false))
	event.Props.Set(timeProp(ical.PropLastModified, now, false))
	sequence := 0
	if prop := event.Props.Get(ical.PropSequence); prop != nil {
		sequence, _ = strconv.Atoi(prop.Value)
		sequence++
	}
	prop := ical.NewProp(ical.PropSequence)
	prop.Value = strconv.Itoa(sequence)
	event.Props.Set(prop)
}

func ensureTimezone(cal *ical.Calendar, loc *time.Location) {
	for _, comp := range cal.Children {
		if comp.Name == ical.CompTimezone && text(comp, ical.PropTimezoneID) == loc.String() {
			return
		}
	}
	cal.Children = append([]*ical.Component{timezone(loc)}, cal.Children...)
}

// shiftExceptions verschiebt gestrichene und einzeln geänderte Wiederholungen
// mit, wenn die ganze Reihe einen neuen Beginn bekommt.
func shiftExceptions(cal *ical.Calendar, master *ical.Component, oldStart, newStart time.Time, allDay bool) {
	wall := func(t time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
	}
	delta := wall(newStart).Sub(wall(oldStart))
	shift := func(t time.Time) time.Time {
		w := wall(t.In(oldStart.Location())).Add(delta)
		return time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), 0, newStart.Location())
	}
	var dates []time.Time
	eachDate(master, ical.PropExceptionDates, func(t time.Time, dateOnly bool) {
		if dateOnly == allDay {
			dates = append(dates, t)
		}
	})
	master.Props.Del(ical.PropExceptionDates)
	for _, t := range dates {
		master.Props.Add(timeProp(ical.PropExceptionDates, shift(t), allDay))
	}
	_, overrides := split(cal)
	for _, comp := range overrides {
		if t, dateOnly, err := parseTime(comp.Props.Get(ical.PropRecurrenceID)); err == nil && dateOnly == allDay {
			comp.Props.Set(timeProp(ical.PropRecurrenceID, shift(t), allDay))
		}
	}
}

// dropStaleOverrides entfernt einzeln geänderte Wiederholungen, die es nach
// einer neuen Regel nicht mehr gibt. Sonst blieben sie als Geister stehen.
func dropStaleOverrides(cal *ical.Calendar) {
	master, overrides := split(cal)
	if master == nil || len(overrides) == 0 {
		return
	}
	start, allDay, err := parseTime(master.Props.Get(ical.PropDateTimeStart))
	if err != nil {
		return
	}
	var last time.Time
	for _, comp := range overrides {
		if t, _, err := parseTime(comp.Props.Get(ical.PropRecurrenceID)); err == nil && t.After(last) {
			last = t
		}
	}
	valid := map[string]bool{}
	eachStart(master, start, allDay, last.Add(time.Second), func(t time.Time) { valid[key(t, allDay)] = true })
	kept := cal.Children[:0]
	for _, comp := range cal.Children {
		if prop := comp.Props.Get(ical.PropRecurrenceID); comp.Name == ical.CompEvent && prop != nil {
			if t, dateOnly, err := parseTime(prop); err != nil || !valid[key(t, dateOnly)] {
				continue
			}
		}
		kept = append(kept, comp)
	}
	cal.Children = kept
}

// exclude streicht eine einzelne Wiederholung.
func exclude(cal *ical.Calendar, occurrence string) error {
	master, _ := split(cal)
	if !isRecurring(master) {
		return fmt.Errorf("%w: keine Wiederholung", ErrInvalid)
	}
	start, allDay, err := parseTime(master.Props.Get(ical.PropDateTimeStart))
	if err != nil {
		return err
	}
	t, dateOnly, err := parseValue(ical.NewProp(ical.PropExceptionDates), occurrence)
	if err != nil || dateOnly != allDay {
		return fmt.Errorf("%w: unbekannte Wiederholung", ErrInvalid)
	}
	if !allDay {
		t = t.In(start.Location())
	}
	master.Props.Add(timeProp(ical.PropExceptionDates, t, allDay))
	dropStaleOverrides(cal)
	touch(master)
	return nil
}
