// Package calendar speichert Termine im iCalendar-Format (RFC 5545) und stellt
// sie per CalDAV (RFC 4791) bereit.
package calendar

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/emersion/go-ical"
)

const (
	dateFormat  = "20060102"
	localFormat = "20060102T150405"
	utcFormat   = "20060102T150405Z"
)

// Outlook schreibt Windows-Namen statt der üblichen Zeitzonen.
var windowsZones = map[string]string{
	"W. Europe Standard Time":        "Europe/Berlin",
	"Central Europe Standard Time":   "Europe/Budapest",
	"Central European Standard Time": "Europe/Warsaw",
	"Romance Standard Time":          "Europe/Paris",
	"GMT Standard Time":              "Europe/London",
	"Eastern Standard Time":          "America/New_York",
	"Pacific Standard Time":          "America/Los_Angeles",
	"UTC":                            "UTC",
}

// location findet die Zeitzone zu einer TZID. Unbekannte gelten als Ortszeit;
// das ist besser, als den Termin gar nicht zu zeigen.
func location(tzid string) *time.Location {
	if name, ok := windowsZones[tzid]; ok {
		tzid = name
	}
	// Manche Programme stellen etwas voran: /mozilla.org/20050126_1/Europe/Berlin
	parts := strings.Split(strings.Trim(tzid, "/"), "/")
	for i := range parts {
		name := strings.Join(parts[i:], "/")
		if name == "" || name == "Local" {
			continue
		}
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return time.Local
}

func parseValue(prop *ical.Prop, value string) (t time.Time, allDay bool, err error) {
	value = strings.TrimSpace(value)
	switch {
	case len(value) == len(dateFormat):
		t, err = time.ParseInLocation(dateFormat, value, time.Local)
		return t, true, err
	case strings.HasSuffix(value, "Z"):
		t, err = time.Parse(utcFormat, value)
		return t, false, err
	}
	loc := time.Local
	if tzid := prop.Params.Get(ical.ParamTimezoneID); tzid != "" {
		loc = location(tzid)
	}
	t, err = time.ParseInLocation(localFormat, value, loc)
	return t, false, err
}

func parseTime(prop *ical.Prop) (t time.Time, allDay bool, err error) {
	if prop == nil {
		return time.Time{}, false, errors.New("Zeitangabe fehlt")
	}
	return parseValue(prop, prop.Value)
}

// timeProp schreibt einen Zeitpunkt so auf, wie ihn alle Programme verstehen:
// ganztägig als Datum, sonst als Ortszeit mit Zeitzone oder in UTC.
func timeProp(name string, t time.Time, allDay bool) *ical.Prop {
	prop := ical.NewProp(name)
	switch {
	case allDay:
		prop.Params.Set(ical.ParamValue, string(ical.ValueDate))
		prop.Value = t.Format(dateFormat)
	case t.Location() == time.UTC:
		prop.Value = t.Format(utcFormat)
	default:
		prop.Params.Set(ical.ParamTimezoneID, t.Location().String())
		prop.Value = t.Format(localFormat)
	}
	return prop
}

// key kennzeichnet eine Wiederholung unabhängig von der Schreibweise.
func key(t time.Time, allDay bool) string {
	if allDay {
		return t.Format(dateFormat)
	}
	return t.UTC().Format(utcFormat)
}

// timezone beschreibt eine Zeitzone als VTIMEZONE. Der Standard verlangt das
// für jede verwendete TZID. Es gelten die heutigen Umstellungsregeln.
func timezone(loc *time.Location) *ical.Component {
	comp := ical.NewComponent(ical.CompTimezone)
	set := func(c *ical.Component, name, value string) {
		p := ical.NewProp(name)
		p.Value = value
		c.Props.Set(p)
	}
	set(comp, ical.PropTimezoneID, loc.String())

	offset := func(seconds int) string {
		sign := '+'
		if seconds < 0 {
			sign, seconds = '-', -seconds
		}
		return fmt.Sprintf("%c%02d%02d", sign, seconds/3600, seconds/60%60)
	}
	part := func(isDST bool, name string, from, to int, start, rule string) {
		kind := ical.CompTimezoneStandard
		if isDST {
			kind = ical.CompTimezoneDaylight
		}
		c := ical.NewComponent(kind)
		set(c, ical.PropDateTimeStart, start)
		set(c, ical.PropTimezoneOffsetFrom, offset(from))
		set(c, ical.PropTimezoneOffsetTo, offset(to))
		set(c, ical.PropTimezoneName, name)
		if rule != "" {
			set(c, ical.PropRecurrenceRule, rule)
		}
		comp.Children = append(comp.Children, c)
	}

	year := time.Now().Year()
	first := time.Date(year, 1, 1, 0, 0, 0, 0, loc)
	for t := first; ; {
		_, next := t.ZoneBounds()
		if next.IsZero() || next.Year() != year {
			break
		}
		_, from := next.Add(-time.Second).Zone()
		name, to := next.Zone()
		// Uhrzeit der Umstellung nach alter Zeit
		wall := next.UTC().Add(time.Duration(from) * time.Second)
		nth := (wall.Day()-1)/7 + 1
		if wall.AddDate(0, 0, 7).Month() != wall.Month() {
			nth = -1
		}
		rule := fmt.Sprintf("FREQ=YEARLY;BYMONTH=%d;BYDAY=%d%s", wall.Month(), nth, strings.ToUpper(wall.Weekday().String()[:2]))
		start := nthWeekday(1970, wall.Month(), wall.Weekday(), nth).Format(dateFormat) + wall.Format("T150405")
		part(next.IsDST(), name, from, to, start, rule)
		t = next
	}
	if len(comp.Children) == 0 {
		name, off := first.Zone()
		part(false, name, off, off, "19700101T000000", "")
	}
	return comp
}

// nthWeekday liefert z. B. den zweiten Sonntag im Mai; nth -1 ist der letzte.
func nthWeekday(year int, month time.Month, day time.Weekday, nth int) time.Time {
	if nth < 0 {
		last := date(year, month+1, 0)
		return last.AddDate(0, 0, -(int(last.Weekday())-int(day)+7)%7)
	}
	first := date(year, month, 1)
	return first.AddDate(0, 0, (int(day)-int(first.Weekday())+7)%7+7*(nth-1))
}

func date(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.Local)
}
