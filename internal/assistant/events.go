package assistant

import (
	"context"
	"strings"
	"time"

	"homecloud/internal/calendar"
)

const (
	minuteFormat = "2006-01-02T15:04"
	maxDays      = 370
)

// parseTime liest einen Tag oder einen Zeitpunkt in Ortszeit.
func parseTime(value string) (t time.Time, allDay bool, err error) {
	value = strings.TrimSpace(value)
	if t, err = time.ParseInLocation(time.DateOnly, value, time.Local); err == nil {
		allDay = true
	} else {
		for _, layout := range []string{minuteFormat, "2006-01-02T15:04:05", "2006-01-02 15:04", time.RFC3339} {
			if t, err = time.ParseInLocation(layout, value, time.Local); err == nil {
				t = t.In(time.Local)
				break
			}
		}
	}
	if err != nil || t.Year() < 1900 || t.Year() > 2200 {
		return time.Time{}, false, problem("Unlesbare Zeitangabe „" + value + "“. Erwartet wird 2026-12-24T18:00 oder für ganze Tage 2026-12-24.")
	}
	return t, allDay, nil
}

func parseDay(value string) (time.Time, error) {
	t, _, err := parseTime(value)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local), err
}

// span schreibt Anfang und Ende auf, ganztägig mit dem letzten Tag als Ende.
func span(start, end time.Time, allDay bool) (from, to string) {
	if allDay {
		return start.Format(time.DateOnly), end.AddDate(0, 0, -1).Format(time.DateOnly)
	}
	return start.In(time.Local).Format(minuteFormat), end.In(time.Local).Format(minuteFormat)
}

type occurrence struct {
	ID        int64  `json:"id" jsonschema:"Kennung des Termins, bei Wiederholungen für alle gleich"`
	Title     string `json:"title"`
	Start     string `json:"start"`
	End       string `json:"end" jsonschema:"bei ganzen Tagen der letzte Tag"`
	Location  string `json:"location,omitempty"`
	Recurring bool   `json:"recurring,omitempty"`
}

type holiday struct {
	Date string `json:"date"`
	Name string `json:"name"`
}

type listEventsIn struct {
	From string `json:"from,omitempty" jsonschema:"erster Tag, z. B. 2026-12-24; ohne Angabe heute"`
	To   string `json:"to,omitempty" jsonschema:"letzter Tag; ohne Angabe 30 Tage nach from, höchstens 370"`
}

type listEventsOut struct {
	Now       string       `json:"now" jsonschema:"aktuelle Ortszeit"`
	Events    []occurrence `json:"events"`
	Holidays  []holiday    `json:"holidays" jsonschema:"gesetzliche Feiertage"`
	Truncated bool         `json:"truncated,omitempty" jsonschema:"es gibt mehr Termine, bitte den Zeitraum verkleinern"`
}

func (t *tools) listEvents(ctx context.Context, in listEventsIn) (out listEventsOut, err error) {
	now := time.Now()
	from := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	if in.From != "" {
		if from, err = parseDay(in.From); err != nil {
			return out, err
		}
	}
	last := from.AddDate(0, 0, 30)
	if in.To != "" {
		if last, err = parseDay(in.To); err != nil {
			return out, err
		}
	}
	if last.Before(from) {
		return out, problem("Das Ende des Zeitraums liegt vor dem Anfang.")
	}
	if last.After(from.AddDate(0, 0, maxDays)) {
		return out, problem("Der Zeitraum darf höchstens 370 Tage lang sein. Für längere Zeiträume gibt es search_events.")
	}
	found, err := t.Events.Between(ctx, t.user, from, last.AddDate(0, 0, 1))
	if err != nil {
		return out, err
	}
	out = listEventsOut{Now: now.Format(minuteFormat), Events: []occurrence{}, Holidays: []holiday{}}
	if len(found) > maxResults {
		found, out.Truncated = found[:maxResults], true
	}
	for _, o := range found {
		item := occurrence{ID: o.EventID, Title: o.Title, Location: o.Location, Recurring: o.Recurring}
		item.Start, item.End = span(o.Start, o.End, o.AllDay)
		out.Events = append(out.Events, item)
	}
	state, err := t.State(ctx, t.user)
	if err != nil {
		return out, err
	}
	for year := from.Year(); year <= last.Year(); year++ {
		for _, day := range calendar.Holidays(year, state) {
			if !day.Date.Before(from) && !day.Date.After(last) {
				out.Holidays = append(out.Holidays, holiday{day.Date.Format(time.DateOnly), day.Name})
			}
		}
	}
	return out, nil
}

// event sind alle Angaben eines Termins. Bei einer Reihe gelten die Zeiten für
// den ersten Termin.
type event struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Start       string `json:"start" jsonschema:"bei einer Reihe der erste Termin"`
	End         string `json:"end" jsonschema:"bei ganzen Tagen der letzte Tag"`
	Location    string `json:"location,omitempty"`
	Description string `json:"description,omitempty"`
	Repeat      string `json:"repeat" jsonschema:"none, daily, weekly, biweekly, monthly, yearly oder custom für eine Regel aus einem anderen Programm"`
	Until       string `json:"until,omitempty" jsonschema:"letzter Tag der Wiederholung"`
}

func describe(e calendar.Event) event {
	d := e.Details()
	out := event{
		ID: e.ID, Title: d.Title, Location: d.Location, Description: d.Description, Repeat: string(d.Repeat),
	}
	out.Start, out.End = span(d.Start, d.End, d.AllDay)
	if d.Repeat == calendar.Never {
		out.Repeat = "none"
	}
	if !d.Until.IsZero() {
		out.Until = d.Until.Format(time.DateOnly)
	}
	return out
}

type searchIn struct {
	Query string `json:"query" jsonschema:"gesuchter Text, Groß- und Kleinschreibung egal"`
}

type searchEventsOut struct {
	Events    []event `json:"events"`
	Truncated bool    `json:"truncated,omitempty" jsonschema:"es gibt mehr Treffer, bitte genauer suchen"`
}

func (t *tools) searchEvents(ctx context.Context, in searchIn) (searchEventsOut, error) {
	out := searchEventsOut{Events: []event{}}
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return out, problem("Bitte einen Suchbegriff angeben.")
	}
	found, err := t.Events.Search(ctx, t.user, query)
	if err != nil {
		return out, err
	}
	if len(found) > maxResults {
		found, out.Truncated = found[:maxResults], true
	}
	for _, e := range found {
		out.Events = append(out.Events, describe(e))
	}
	return out, nil
}

type idIn struct {
	ID int64 `json:"id"`
}

func (t *tools) getEvent(ctx context.Context, in idIn) (event, error) {
	e, err := t.Events.Get(ctx, t.user, in.ID)
	if err != nil {
		return event{}, err
	}
	return describe(e), nil
}

type createEventIn struct {
	Title       string `json:"title"`
	Start       string `json:"start" jsonschema:"2026-12-24T18:00 oder für ganze Tage 2026-12-24"`
	End         string `json:"end,omitempty" jsonschema:"wie start, bei ganzen Tagen der letzte Tag; ohne Angabe eine Stunde oder ein Tag"`
	Location    string `json:"location,omitempty"`
	Description string `json:"description,omitempty"`
	Repeat      string `json:"repeat,omitempty" jsonschema:"none, daily, weekly, biweekly, monthly oder yearly"`
	Until       string `json:"until,omitempty" jsonschema:"letzter Tag der Wiederholung, ohne Angabe endlos"`
}

func (t *tools) createEvent(ctx context.Context, in createEventIn) (event, error) {
	d := calendar.Details{Title: strings.TrimSpace(in.Title), Location: strings.TrimSpace(in.Location), Description: in.Description}
	if err := setTimes(&d, in.Start, in.End); err != nil {
		return event{}, err
	}
	if err := setRepeat(&d, in.Repeat, in.Until); err != nil {
		return event{}, err
	}
	if err := d.Check(); err != nil {
		return event{}, problem(err.Error())
	}
	e, err := t.Events.Create(ctx, t.user, d)
	if err != nil {
		return event{}, err
	}
	return describe(e), nil
}

type updateEventIn struct {
	ID          int64   `json:"id"`
	Title       *string `json:"title,omitempty"`
	Start       string  `json:"start,omitempty" jsonschema:"neuer Beginn; ohne end bleibt die Dauer gleich"`
	End         string  `json:"end,omitempty" jsonschema:"neues Ende, bei ganzen Tagen der letzte Tag"`
	Location    *string `json:"location,omitempty"`
	Description *string `json:"description,omitempty" jsonschema:"ersetzt die ganze Notiz des Termins"`
	Repeat      string  `json:"repeat,omitempty" jsonschema:"none, daily, weekly, biweekly, monthly oder yearly"`
	Until       string  `json:"until,omitempty" jsonschema:"letzter Tag der Wiederholung"`
}

func (t *tools) updateEvent(ctx context.Context, in updateEventIn) (event, error) {
	e, err := t.Events.Get(ctx, t.user, in.ID)
	if err != nil {
		return event{}, err
	}
	d := e.Details()
	if in.Title != nil {
		d.Title = strings.TrimSpace(*in.Title)
	}
	if in.Location != nil {
		d.Location = strings.TrimSpace(*in.Location)
	}
	if in.Description != nil {
		d.Description = *in.Description
	}
	if in.Start != "" || in.End != "" {
		if err := setTimes(&d, in.Start, in.End); err != nil {
			return event{}, err
		}
	}
	if err := setRepeat(&d, in.Repeat, in.Until); err != nil {
		return event{}, err
	}
	if err := d.Check(); err != nil {
		return event{}, problem(err.Error())
	}
	if err := t.Events.Update(ctx, t.user, e.ID, e.ETag, d); err != nil {
		return event{}, err
	}
	return t.getEvent(ctx, idIn{e.ID})
}

// setTimes überträgt Anfang und Ende. Fehlt eines davon, gilt das bisherige;
// ein neuer Anfang allein verschiebt den Termin mit seiner Dauer.
func setTimes(d *calendar.Details, start, end string) error {
	old := *d
	if start != "" || old.Start.IsZero() {
		var err error
		if d.Start, d.AllDay, err = parseTime(start); err != nil {
			return err
		}
		switch {
		case old.Start.IsZero() || old.AllDay != d.AllDay:
			d.End = d.Start.Add(time.Hour)
			if d.AllDay {
				d.End = d.Start.AddDate(0, 0, 1)
			}
		case d.AllDay:
			days := 0
			for day := old.Start; day.Before(old.End); day = day.AddDate(0, 0, 1) {
				days++
			}
			d.End = d.Start.AddDate(0, 0, max(days, 1))
		default:
			d.End = d.Start.Add(old.End.Sub(old.Start))
		}
	}
	if end != "" {
		t, allDay, err := parseTime(end)
		if err != nil {
			return err
		}
		if allDay != d.AllDay {
			return problem("Anfang und Ende müssen beide eine Uhrzeit haben oder beide ganze Tage sein.")
		}
		if allDay {
			t = t.AddDate(0, 0, 1)
		}
		d.End = t
	}
	return nil
}

func setRepeat(d *calendar.Details, repeat, until string) error {
	switch repeat {
	case "":
	case "none":
		d.Repeat, d.Until = calendar.Never, time.Time{}
	case string(calendar.Custom):
		if d.Repeat != calendar.Custom {
			return problem("Eine eigene Wiederholungsregel lässt sich hier nicht anlegen.")
		}
	default:
		d.Repeat = calendar.Repeat(repeat)
	}
	if until == "" {
		return nil
	}
	if d.Repeat == calendar.Never || d.Repeat == calendar.Custom {
		return problem("until geht nur zusammen mit einer Wiederholung.")
	}
	var err error
	d.Until, err = parseDay(until)
	return err
}
