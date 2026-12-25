package calendar

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-ical"
)

var (
	// ErrInvalid: Die Daten sind kein brauchbarer Termin.
	ErrInvalid = errors.New("ungültiger Termin")
	// ErrConflict: Der Termin wurde inzwischen woanders geändert.
	ErrConflict = errors.New("Termin wurde inzwischen geändert")

	errDuplicateUID = errors.New("Termin ist unter anderem Namen schon vorhanden")
)

// Event ist ein gespeicherter Termin, bei Wiederholungen die ganze Reihe.
type Event struct {
	ID      int64
	Name    string // Dateiname in der CalDAV-Adresse
	UID     string
	ETag    string
	Updated time.Time

	size int
	cal  *ical.Calendar
}

type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) *Store { return &Store{db} }

const selectEvents = "SELECT id, name, uid, etag, updated_at, ical FROM events WHERE user_id = ?"

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func query(ctx context.Context, q querier, where string, args ...any) ([]Event, error) {
	rows, err := q.QueryContext(ctx, selectEvents+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Event
	for rows.Next() {
		var e Event
		var updated int64
		var content string
		if err := rows.Scan(&e.ID, &e.Name, &e.UID, &e.ETag, &updated, &content); err != nil {
			return nil, err
		}
		if e.cal, err = decode(strings.NewReader(content)); err != nil {
			return nil, fmt.Errorf("Termin %d: %w", e.ID, err)
		}
		e.size, e.Updated = len(content), time.Unix(updated, 0)
		list = append(list, e)
	}
	return list, rows.Err()
}

func queryOne(ctx context.Context, q querier, where string, args ...any) (Event, error) {
	list, err := query(ctx, q, where, args...)
	if err == nil && len(list) == 0 {
		err = sql.ErrNoRows
	}
	if err != nil {
		return Event{}, err
	}
	return list[0], nil
}

// decode liest eine iCalendar-Datei. Der Parser darf bei kaputten Dateien aus
// fremder Hand nicht das Programm mitreißen.
func decode(r io.Reader) (cal *ical.Calendar, err error) {
	defer func() {
		if p := recover(); p != nil {
			cal, err = nil, fmt.Errorf("%w: %v", ErrInvalid, p)
		}
	}()
	return ical.NewDecoder(r).Decode()
}

func (s *Store) Get(ctx context.Context, userID, id int64) (Event, error) {
	return queryOne(ctx, s.db, " AND id = ?", userID, id)
}

func (s *Store) byName(ctx context.Context, userID int64, name string) (Event, error) {
	return queryOne(ctx, s.db, " AND name = ?", userID, name)
}

func (s *Store) all(ctx context.Context, userID int64) ([]Event, error) {
	return query(ctx, s.db, " ORDER BY id", userID)
}

// touching liefert die Termine, die den Zeitraum berühren. Die Datenbank wählt
// nur grob vor, denn Wiederholungen muss man ausrechnen.
func (s *Store) touching(ctx context.Context, userID int64, from, to time.Time) ([]Event, [][]Occurrence, error) {
	list, err := query(ctx, s.db, " AND starts_at < ? AND (ends_at IS NULL OR ends_at >= ?)", userID, to.Unix(), from.Unix())
	if err != nil {
		return nil, nil, err
	}
	var events []Event
	var occurrences [][]Occurrence
	for _, e := range list {
		if found := expand(e.cal, from, to); len(found) > 0 {
			events = append(events, e)
			occurrences = append(occurrences, found)
		}
	}
	return events, occurrences, nil
}

// Between liefert alle Termine im Zeitraum, der Reihe nach.
func (s *Store) Between(ctx context.Context, userID int64, from, to time.Time) ([]Occurrence, error) {
	events, found, err := s.touching(ctx, userID, from, to)
	if err != nil {
		return nil, err
	}
	var all []Occurrence
	for i, e := range events {
		for _, o := range found[i] {
			o.EventID = e.ID
			all = append(all, o)
		}
	}
	sortOccurrences(all)
	return all, nil
}

func (s *Store) Create(ctx context.Context, userID int64, d Details) (Event, error) {
	return s.put(ctx, userID, newName(), newCalendar(d), nil)
}

// Search findet Termine, in deren Titel, Ort oder Notiz der Text vorkommt.
// Wiederholungen zählen als ein Termin. Zuletzt begonnene stehen vorn.
func (s *Store) Search(ctx context.Context, userID int64, text string) ([]Event, error) {
	list, err := query(ctx, s.db, " ORDER BY starts_at DESC, id DESC", userID)
	if err != nil {
		return nil, err
	}
	text = strings.ToLower(text)
	return slices.DeleteFunc(list, func(e Event) bool {
		d := e.Details()
		return !strings.Contains(strings.ToLower(d.Title+"\n"+d.Location+"\n"+d.Description), text)
	}), nil
}

func newName() string { return strings.ToLower(rand.Text()) + ".ics" }

// Update übernimmt die Angaben, sofern der Termin noch auf dem Stand etag ist.
func (s *Store) Update(ctx context.Context, userID, id int64, etag string, d Details) error {
	return s.change(ctx, userID, id, etag, func(cal *ical.Calendar) error {
		apply(cal, d)
		return nil
	})
}

// Exclude streicht eine einzelne Wiederholung; occurrence ist Occurrence.Key.
func (s *Store) Exclude(ctx context.Context, userID, id int64, etag, occurrence string) error {
	return s.change(ctx, userID, id, etag, func(cal *ical.Calendar) error {
		return exclude(cal, occurrence)
	})
}

func (s *Store) change(ctx context.Context, userID, id int64, etag string, edit func(*ical.Calendar) error) error {
	e, err := s.Get(ctx, userID, id)
	if err != nil {
		return err
	}
	if err := edit(e.cal); err != nil {
		return err
	}
	_, err = s.put(ctx, userID, e.Name, e.cal, func(current *Event) error {
		if current == nil || current.ETag != etag {
			return ErrConflict
		}
		return nil
	})
	return err
}

// Delete löscht den Termin, bei Wiederholungen die ganze Reihe.
func (s *Store) Delete(ctx context.Context, userID, id int64, etag string) error {
	e, err := s.Get(ctx, userID, id)
	if err != nil {
		return err
	}
	return s.deleteIf(ctx, userID, e.Name, func(current *Event) error {
		if current.ETag != etag {
			return ErrConflict
		}
		return nil
	})
}

func (s *Store) deleteIf(ctx context.Context, userID int64, name string, check func(*Event) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	e, err := queryOne(ctx, tx, " AND name = ?", userID, name)
	if err != nil {
		return err
	}
	if err := check(&e); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM events WHERE id = ?", e.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// put speichert einen Termin unter name. check sieht vorher den bisherigen
// Stand (nil, wenn es ihn nicht gibt) und kann das Speichern ablehnen.
func (s *Store) put(ctx context.Context, userID int64, name string, cal *ical.Calendar, check func(*Event) error) (Event, error) {
	uid, content, err := validate(cal)
	if err != nil {
		return Event{}, err
	}
	start, end, err := bounds(cal)
	if err != nil {
		return Event{}, err
	}
	sum := sha256.Sum256(content)
	now := time.Now()
	e := Event{
		Name: name, UID: uid, ETag: hex.EncodeToString(sum[:16]),
		Updated: now, size: len(content), cal: cal,
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback()
	var current *Event
	if old, err := queryOne(ctx, tx, " AND name = ?", userID, name); err == nil {
		current = &old
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Event{}, err
	}
	if check != nil {
		if err := check(current); err != nil {
			return Event{}, err
		}
	}
	if other, err := queryOne(ctx, tx, " AND uid = ? AND name <> ?", userID, uid, name); err == nil {
		return other, errDuplicateUID
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Event{}, err
	}
	err = tx.QueryRowContext(ctx, `
		INSERT INTO events (user_id, name, uid, etag, starts_at, ends_at, ical, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (user_id, name) DO UPDATE SET uid = excluded.uid, etag = excluded.etag,
			starts_at = excluded.starts_at, ends_at = excluded.ends_at,
			ical = excluded.ical, updated_at = excluded.updated_at
		RETURNING id`,
		userID, name, uid, e.ETag, start, end, string(content), now.Unix()).Scan(&e.ID)
	if err != nil {
		return Event{}, err
	}
	return e, tx.Commit()
}

// validate prüft, ob der Inhalt ein einzelner Termin ist (RFC 4791, 4.1), und
// liefert seine Kennung und den Text zum Speichern.
func validate(cal *ical.Calendar) (uid string, content []byte, err error) {
	if cal.Props.Get(ical.PropMethod) != nil {
		return "", nil, fmt.Errorf("%w: METHOD ist nicht erlaubt", ErrInvalid)
	}
	masters := 0
	for _, comp := range cal.Children {
		if comp.Name == ical.CompTimezone {
			continue
		}
		if comp.Name != ical.CompEvent {
			return "", nil, fmt.Errorf("%w: %s wird nicht unterstützt", ErrInvalid, comp.Name)
		}
		prop := comp.Props.Get(ical.PropUID)
		if prop == nil || prop.Value == "" || uid != "" && prop.Value != uid {
			return "", nil, fmt.Errorf("%w: genau eine UID nötig", ErrInvalid)
		}
		uid = prop.Value
		if comp.Props.Get(ical.PropRecurrenceID) == nil {
			masters++
		}
	}
	if uid == "" || masters > 1 {
		return "", nil, fmt.Errorf("%w: genau ein Termin nötig", ErrInvalid)
	}
	// Was sich nicht wieder ausgeben lässt, würde später jeden Abgleich stören.
	var buf bytes.Buffer
	if err := ical.NewEncoder(&buf).Encode(cal); err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if !utf8.Valid(buf.Bytes()) {
		return "", nil, fmt.Errorf("%w: kein UTF-8", ErrInvalid)
	}
	return uid, buf.Bytes(), nil
}

// bounds liefert Anfang und Ende für die Vorauswahl. Das Ende von
// Wiederholungen bleibt offen.
func bounds(cal *ical.Calendar) (start int64, end sql.NullInt64, err error) {
	master, overrides := split(cal)
	if master != nil {
		overrides = append(overrides, master)
	}
	var first, last time.Time
	add := func(from, to time.Time) {
		if first.IsZero() || from.Before(first) {
			first = from
		}
		if to.After(last) {
			last = to
		}
	}
	for _, comp := range overrides {
		t, allDay, err := parseTime(comp.Props.Get(ical.PropDateTimeStart))
		if err != nil || t.Year() < 1 {
			return 0, end, fmt.Errorf("%w: Beginn fehlt oder ist unlesbar", ErrInvalid)
		}
		add(t, spanOf(comp, t, allDay).end(t))
		eachDate(comp, ical.PropRecurrenceDates, func(t time.Time, _ bool) { add(t, t) })
	}
	if !isRecurring(master) {
		end = sql.NullInt64{Int64: last.Unix(), Valid: true}
	}
	return first.Unix(), end, nil
}

// Export schreibt alle Termine in eine iCalendar-Datei.
func (s *Store) Export(ctx context.Context, userID int64, w io.Writer) error {
	events, err := s.all(ctx, userID)
	if err != nil {
		return err
	}
	all := emptyCalendar()
	name := ical.NewProp("X-WR-CALNAME") // zeigen viele Programme als Namen an
	name.Value = "Homecloud"
	all.Props.Set(name)
	zones := map[string]bool{}
	var comps []*ical.Component
	for _, e := range events {
		for _, comp := range e.cal.Children {
			if comp.Name == ical.CompTimezone {
				if id := text(comp, ical.PropTimezoneID); zones[id] {
					continue
				} else {
					zones[id] = true
				}
				all.Children = append(all.Children, comp)
				continue
			}
			comps = append(comps, comp)
		}
	}
	all.Children = append(all.Children, comps...)
	if len(all.Children) == 0 {
		// Der Encoder lehnt leere Kalender ab; für Abonnenten sind sie normal.
		_, err := fmt.Fprintf(w, "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:%s\r\nEND:VCALENDAR\r\n", productID)
		return err
	}
	var buf bytes.Buffer
	if err := ical.NewEncoder(&buf).Encode(all); err != nil {
		return err
	}
	return fold(w, buf.String())
}

// fold bricht Zeilen nach höchstens 75 Bytes um, wie es RFC 5545 empfiehlt.
func fold(w io.Writer, content string) error {
	var buf bytes.Buffer
	for line := range strings.SplitSeq(strings.TrimSuffix(content, "\r\n"), "\r\n") {
		limit := 75
		for len(line) > limit {
			cut := limit
			for !utf8.RuneStart(line[cut]) {
				cut--
			}
			buf.WriteString(line[:cut] + "\r\n ")
			line = line[cut:]
			limit = 74 // das Leerzeichen zählt mit
		}
		buf.WriteString(line + "\r\n")
	}
	_, err := buf.WriteTo(w)
	return err
}

// Imported zählt, was aus einer Datei übernommen wurde.
type Imported struct{ Added, Updated, Skipped int }

// Import übernimmt alle Termine einer iCalendar-Datei. Schon vorhandene
// erkennt es an der UID und ersetzt sie. Aufgaben und Unlesbares zählt es nur.
func (s *Store) Import(ctx context.Context, userID int64, r io.Reader) (Imported, error) {
	var result Imported
	cal, err := decode(r)
	if err != nil {
		return result, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	zones := map[string]*ical.Component{}
	groups := map[string][]*ical.Component{}
	var order []string
	for _, comp := range cal.Children {
		switch comp.Name {
		case ical.CompTimezone:
			zones[text(comp, ical.PropTimezoneID)] = comp
		case ical.CompEvent:
			if comp.Props.Get(ical.PropUID) == nil {
				comp.Props.SetText(ical.PropUID, strings.ToLower(rand.Text())+"@homecloud")
			}
			if comp.Props.Get(ical.PropDateTimeStamp) == nil {
				comp.Props.Set(timeProp(ical.PropDateTimeStamp, time.Now().UTC(), false))
			}
			uid := comp.Props.Get(ical.PropUID).Value
			if groups[uid] == nil {
				order = append(order, uid)
			}
			groups[uid] = append(groups[uid], comp)
		default:
			result.Skipped++
		}
	}
	for _, uid := range order {
		one := emptyCalendar()
		for _, id := range usedZones(groups[uid]) {
			if zone := zones[id]; zone != nil {
				one.Children = append(one.Children, zone)
			}
		}
		one.Children = append(one.Children, groups[uid]...)

		_, err := s.put(ctx, userID, newName(), one, nil)
		if errors.Is(err, errDuplicateUID) {
			var old Event
			if old, err = queryOne(ctx, s.db, " AND uid = ?", userID, uid); err == nil {
				_, err = s.put(ctx, userID, old.Name, one, nil)
			}
			if err == nil {
				result.Updated++
				continue
			}
		}
		switch {
		case errors.Is(err, ErrInvalid):
			result.Skipped++
		case err != nil:
			return result, err
		default:
			result.Added++
		}
	}
	return result, nil
}

func usedZones(comps []*ical.Component) []string {
	var ids []string
	for _, comp := range comps {
		for _, props := range comp.Props {
			for _, prop := range props {
				if id := prop.Params.Get(ical.ParamTimezoneID); id != "" && !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
		}
	}
	slices.Sort(ids)
	return ids
}
