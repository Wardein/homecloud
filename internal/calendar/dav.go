package calendar

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"

	"homecloud/internal/auth"
)

// DAVPath ist die Adresse, die Kalender-Apps bekommen. Alles Weitere, etwa den
// Pfad des Kalenders, finden sie von dort aus selbst.
const DAVPath = "/dav/"

const maxEventSize = 1 << 20

// NewHandler liefert den CalDAV-Server. Der Benutzer muss schon angemeldet
// sein, siehe auth.WithUser.
func NewHandler(store *Store) http.Handler {
	dav := &caldav.Handler{Backend: backend{store}, Prefix: strings.TrimSuffix(DAVPath, "/")}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Zum Abonnieren in Programmen, die kein CalDAV können
		if r.URL.Path == DAVPath+"termine.ics" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			if err := store.Export(r.Context(), auth.CurrentUser(r.Context()).ID, w); err != nil {
				http.Error(w, "Interner Fehler", http.StatusInternalServerError)
			}
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxEventSize)
		// Die Bibliothek reicht If-Match beim Löschen nicht weiter.
		ctx := context.WithValue(r.Context(), ifMatchKey{}, webdav.ConditionalMatch(r.Header.Get("If-Match")))
		dav.ServeHTTP(w, r.WithContext(ctx))
	})
}

type ifMatchKey struct{}

// backend verbindet die CalDAV-Bibliothek mit dem Store. Jeder Benutzer hat
// genau einen Kalender: /dav/<Benutzer>/kalender/termine/
type backend struct{ store *Store }

func principalPath(ctx context.Context) string {
	return fmt.Sprintf("%s%d/", DAVPath, auth.CurrentUser(ctx).ID)
}

func homePath(ctx context.Context) string     { return principalPath(ctx) + "kalender/" }
func calendarPath(ctx context.Context) string { return homePath(ctx) + "termine/" }

func (backend) CurrentUserPrincipal(ctx context.Context) (string, error) {
	return principalPath(ctx), nil
}

func (backend) CalendarHomeSetPath(ctx context.Context) (string, error) { return homePath(ctx), nil }

func (backend) CreateCalendar(context.Context, *caldav.Calendar) error {
	return webdav.NewHTTPError(http.StatusForbidden, errors.New("weitere Kalender werden nicht unterstützt"))
}

func (b backend) ListCalendars(ctx context.Context) ([]caldav.Calendar, error) {
	return []caldav.Calendar{{
		Path:                  calendarPath(ctx),
		Name:                  "Homecloud",
		Description:           "Termine aus Homecloud",
		MaxResourceSize:       maxEventSize,
		SupportedComponentSet: []string{ical.CompEvent},
		Color:                 "#e08a55",
	}}, nil
}

func (b backend) GetCalendar(ctx context.Context, path string) (*caldav.Calendar, error) {
	if strings.TrimSuffix(path, "/")+"/" != calendarPath(ctx) {
		return nil, errNotFound
	}
	list, err := b.ListCalendars(ctx)
	if err != nil {
		return nil, err
	}
	return &list[0], nil
}

var errNotFound = webdav.NewHTTPError(http.StatusNotFound, errors.New("nicht gefunden"))

// eventName liest den Dateinamen aus der Adresse. Fremde Kalender gibt es für
// den angemeldeten Benutzer nicht.
func eventName(ctx context.Context, path string) (string, error) {
	name, ok := strings.CutPrefix(path, calendarPath(ctx))
	if !ok || name == "" || strings.Contains(name, "/") || len(name) > 255 {
		return "", errNotFound
	}
	return name, nil
}

func object(ctx context.Context, e Event) caldav.CalendarObject {
	return caldav.CalendarObject{
		Path:          calendarPath(ctx) + e.Name,
		ModTime:       e.Updated,
		ContentLength: int64(e.size),
		ETag:          e.ETag,
		Data:          e.cal,
	}
}

func objects(ctx context.Context, events []Event) []caldav.CalendarObject {
	list := make([]caldav.CalendarObject, len(events))
	for i, e := range events {
		list[i] = object(ctx, e)
	}
	return list
}

func (b backend) GetCalendarObject(ctx context.Context, path string, _ *caldav.CalendarCompRequest) (*caldav.CalendarObject, error) {
	name, err := eventName(ctx, path)
	if err != nil {
		return nil, err
	}
	e, err := b.store.byName(ctx, auth.CurrentUser(ctx).ID, name)
	if err != nil {
		return nil, httpError(err)
	}
	o := object(ctx, e)
	return &o, nil
}

func (b backend) ListCalendarObjects(ctx context.Context, path string, _ *caldav.CalendarCompRequest) ([]caldav.CalendarObject, error) {
	if _, err := b.GetCalendar(ctx, path); err != nil {
		return nil, err
	}
	events, err := b.store.all(ctx, auth.CurrentUser(ctx).ID)
	return objects(ctx, events), err
}

var (
	minTime = time.Date(1, 1, 2, 0, 0, 0, 0, time.UTC)
	maxTime = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
)

func (b backend) QueryCalendarObjects(ctx context.Context, path string, q *caldav.CalendarQuery) ([]caldav.CalendarObject, error) {
	if _, err := b.GetCalendar(ctx, path); err != nil {
		return nil, err
	}
	// Den Zeitraum prüft der Store, weil er auch geänderte Wiederholungen und
	// Zeitzonen aus Outlook versteht. Die übrigen Bedingungen die Bibliothek.
	var from, to time.Time
	filter := q.CompFilter
	filter.Comps = append([]caldav.CompFilter(nil), filter.Comps...)
	for i := range filter.Comps {
		if c := &filter.Comps[i]; c.Name == ical.CompEvent && !c.IsNotDefined {
			from, to = c.Start, c.End
			c.Start, c.End = time.Time{}, time.Time{}
		}
	}
	userID := auth.CurrentUser(ctx).ID
	var events []Event
	var err error
	if from.IsZero() && to.IsZero() {
		events, err = b.store.all(ctx, userID)
	} else {
		if from.IsZero() {
			from = minTime
		}
		if to.IsZero() {
			// Offenes Ende: Bei endlosen Reihen genügt es, dass noch etwas kommt.
			to = maxTime
			if limit := time.Now().AddDate(10, 0, 0); from.Before(limit) {
				to = limit
			}
		}
		events, _, err = b.store.touching(ctx, userID, from, to)
	}
	if err != nil {
		return nil, err
	}
	return caldav.Filter(&caldav.CalendarQuery{CompFilter: filter}, objects(ctx, events))
}

func (b backend) PutCalendarObject(ctx context.Context, path string, cal *ical.Calendar, opts *caldav.PutCalendarObjectOptions) (*caldav.CalendarObject, error) {
	name, err := eventName(ctx, path)
	if err != nil {
		return nil, webdav.NewHTTPError(http.StatusForbidden, errors.New("hier lässt sich nichts speichern"))
	}
	e, err := b.store.put(ctx, auth.CurrentUser(ctx).ID, name, cal, func(current *Event) error {
		if opts.IfNoneMatch.IsSet() && current != nil {
			if match, err := opts.IfNoneMatch.MatchETag(current.ETag); err != nil || match {
				return errPrecondition
			}
		}
		return matches(opts.IfMatch, current)
	})
	if err != nil {
		return nil, httpError(err)
	}
	o := object(ctx, e)
	return &o, nil
}

func (b backend) DeleteCalendarObject(ctx context.Context, path string) error {
	name, err := eventName(ctx, path)
	if err != nil {
		if path == calendarPath(ctx) {
			// Sonst löschte ein Fehlgriff in der App den ganzen Kalender.
			return webdav.NewHTTPError(http.StatusForbidden, errors.New("der Kalender lässt sich nicht löschen"))
		}
		return err
	}
	ifMatch, _ := ctx.Value(ifMatchKey{}).(webdav.ConditionalMatch)
	return httpError(b.store.deleteIf(ctx, auth.CurrentUser(ctx).ID, name, func(current *Event) error {
		return matches(ifMatch, current)
	}))
}

var errPrecondition = webdav.NewHTTPError(http.StatusPreconditionFailed, ErrConflict)

// matches setzt If-Match um: Der Termin muss noch auf dem Stand sein, den die
// App kennt. So überschreibt kein Gerät die Änderung eines anderen.
func matches(ifMatch webdav.ConditionalMatch, current *Event) error {
	if !ifMatch.IsSet() {
		return nil
	}
	if current == nil {
		return errPrecondition
	}
	if ok, err := ifMatch.MatchETag(current.ETag); err != nil || !ok {
		return errPrecondition
	}
	return nil
}

func httpError(err error) error {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return errNotFound
	case errors.Is(err, errDuplicateUID):
		return caldav.NewPreconditionError(caldav.PreconditionNoUIDConflict)
	case errors.Is(err, ErrInvalid):
		return webdav.NewHTTPError(http.StatusBadRequest, err)
	}
	return err
}
