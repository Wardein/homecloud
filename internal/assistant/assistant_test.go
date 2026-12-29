package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"homecloud/internal/auth"
	"homecloud/internal/calendar"
	"homecloud/internal/notes"
	"homecloud/internal/store"
)

type app struct {
	t       *testing.T
	opts    Options
	session *mcp.ClientSession
}

// newApp verbindet einen echten MCP-Client als Benutzer 1.
func newApp(t *testing.T, access auth.AssistantAccess) *app {
	t.Helper()
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Local
	time.Local = zone
	t.Cleanup(func() { time.Local = old })
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec("INSERT INTO users (id, name, password_hash) VALUES (1, 'max', ''), (2, 'eva', '')"); err != nil {
		t.Fatal(err)
	}
	opts := Options{calendar.NewStore(db), notes.NewStore(db), func(context.Context, int64) (string, error) { return "BY", nil }}
	handler := NewHandler(opts)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(auth.WithAssistant(auth.WithUser(r.Context(), auth.User{ID: 1}), access)))
	}))
	t.Cleanup(srv.Close)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: srv.URL, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return &app{t, opts, session}
}

func (a *app) call(name string, args map[string]any) (text string, failed bool) {
	a.t.Helper()
	res, err := a.session.CallTool(a.t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error(), true
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func (a *app) ok(name string, args map[string]any, want ...string) string {
	a.t.Helper()
	text, failed := a.call(name, args)
	if failed {
		a.t.Fatalf("%s: %s", name, text)
	}
	for _, s := range want {
		if !strings.Contains(text, s) {
			a.t.Errorf("%s: %q fehlt in %s", name, s, text)
		}
	}
	return text
}

func (a *app) fails(name string, args map[string]any, want string) {
	a.t.Helper()
	if text, failed := a.call(name, args); !failed || !strings.Contains(text, want) {
		a.t.Errorf("%s: %v %q, erwartet Fehler mit %q", name, failed, text, want)
	}
}

func idOf(t *testing.T, text string) int64 {
	t.Helper()
	var v struct{ ID int64 }
	if err := json.Unmarshal([]byte(text), &v); err != nil || v.ID == 0 {
		t.Fatal(text, err)
	}
	return v.ID
}

func TestRights(t *testing.T) {
	read := map[string][]string{
		"calendar": {"get_event", "list_events", "search_events"}, "notes": {"get_note", "list_notes"},
	}
	write := map[string][]string{
		"calendar": {"create_event", "update_event"}, "notes": {"append_to_note", "create_note"},
	}
	for calendar := auth.NoAccess; calendar <= auth.ReadWrite; calendar++ {
		for notes := auth.NoAccess; notes <= auth.ReadWrite; notes++ {
			a := newApp(t, auth.AssistantAccess{Calendar: calendar, Notes: notes})
			var want, got, denied []string
			for area, level := range map[string]auth.Level{"calendar": calendar, "notes": notes} {
				for need, list := range map[auth.Level][]string{auth.ReadOnly: read[area], auth.ReadWrite: write[area]} {
					if level >= need {
						want = append(want, list...)
					} else {
						denied = append(denied, list...)
					}
				}
			}
			res, err := a.session.ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range res.Tools {
				got = append(got, tool.Name)
			}
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("Kalender %d, Notizen %d: %v, erwartet %v", calendar, notes, got, want)
			}
			// Auch wer den Namen kennt, darf nicht.
			for _, name := range denied {
				a.fails(name, map[string]any{"id": 1, "query": "x", "title": "x", "text": "x", "start": "2026-01-01"}, "unknown tool")
			}
		}
	}
}

func TestEvents(t *testing.T) {
	a := newApp(t, auth.AssistantAccess{Calendar: auth.ReadWrite})
	id := idOf(t, a.ok("create_event", map[string]any{"title": "Zahnarzt", "start": "2026-12-23T15:00", "description": "Karte mitnehmen"},
		`"end":"2026-12-23T16:00"`, `"repeat":"none"`))
	a.ok("create_event", map[string]any{"title": "Urlaub", "start": "2026-12-24", "end": "2026-12-26"}, `"end":"2026-12-26"`)
	a.ok("create_event", map[string]any{"title": "Yoga", "start": "2026-12-01T18:00", "repeat": "weekly", "until": "2026-12-31"})
	list := a.ok("list_events", map[string]any{"from": "2026-12-21", "to": "2026-12-27"},
		"Zahnarzt", "Urlaub", "2026-12-22T18:00", "1. Weihnachtsfeiertag", `"now":`)
	// Nur der Beginn zählt: "now" enthält das heutige Datum.
	if strings.Contains(list, `"start":"2026-12-29`) {
		t.Error("Termin nach dem Zeitraum:", list)
	}
	a.ok("list_events", map[string]any{"from": "2027-01-06", "to": "2027-01-06"}, "Heilige Drei Könige", `"events":[]`)

	a.ok("search_events", map[string]any{"query": "KARTE"}, "Zahnarzt")
	a.ok("update_event", map[string]any{"id": id, "start": "2026-12-28T09:30"},
		`"start":"2026-12-28T09:30"`, `"end":"2026-12-28T10:30"`, "Karte mitnehmen", "Zahnarzt")
	a.ok("update_event", map[string]any{"id": id, "end": "2026-12-28T12:00", "location": "Praxis"},
		`"start":"2026-12-28T09:30"`, `"end":"2026-12-28T12:00"`, "Praxis")
	a.ok("update_event", map[string]any{"id": id, "start": "2026-12-29", "location": ""}, `"end":"2026-12-29"`)
	if text := a.ok("get_event", map[string]any{"id": id}); strings.Contains(text, "Praxis") {
		t.Error("Ort nicht geleert:", text)
	}

	for want, args := range map[string]map[string]any{
		"Titel":          {"title": " ", "start": "2026-12-24"},
		"Unlesbare":      {"title": "x", "start": "morgen"},
		"vor dem Anfang": {"title": "x", "start": "2026-12-24", "end": "2026-12-23"},
		"beide":          {"title": "x", "start": "2026-12-24T10:00", "end": "2026-12-24"},
		"Wiederholung":   {"title": "x", "start": "2026-12-24", "repeat": "hourly"},
		"until":          {"title": "x", "start": "2026-12-24", "until": "2026-12-30"},
		"ersten Termin":  {"title": "x", "start": "2026-12-24", "repeat": "daily", "until": "2026-12-01"},
	} {
		a.fails("create_event", args, want)
	}
	a.fails("list_events", map[string]any{"from": "2026-01-01", "to": "2028-01-01"}, "370")
	a.fails("get_event", map[string]any{"id": 999}, "gibt es nicht")

	foreign, err := a.opts.Events.Create(t.Context(), 2, calendar.Details{Title: "Geheim", Start: time.Now(), End: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	a.fails("get_event", map[string]any{"id": foreign.ID}, "gibt es nicht")
	a.fails("update_event", map[string]any{"id": foreign.ID, "title": "x"}, "gibt es nicht")
	a.ok("search_events", map[string]any{"query": "geheim"}, `"events":[]`)
}

func TestNotes(t *testing.T) {
	a := newApp(t, auth.AssistantAccess{Notes: auth.ReadWrite})
	id := idOf(t, a.ok("create_note", map[string]any{"text": "# Einkauf\n\n- [ ] Brot\n"}, `"title":"Einkauf"`))
	a.ok("append_to_note", map[string]any{"id": id, "text": "- [ ] Milch\n"}, `- [ ] Brot\n- [ ] Milch"`, `"title":"Einkauf"`)
	a.ok("list_notes", map[string]any{"query": "MILCH"}, "Einkauf")
	a.ok("list_notes", map[string]any{"query": "Käse"}, `"notes":[]`)
	a.ok("create_note", map[string]any{"title": "postit", "text": "Hallo"}, `"title":"Postit"`)
	a.fails("create_note", map[string]any{"title": "Postit", "text": "zwei"}, "append_to_note")
	a.fails("create_note", map[string]any{"text": " "}, "leer")
	a.fails("append_to_note", map[string]any{"id": id, "text": "\n"}, "leer")

	foreign, err := a.opts.Notes.Create(t.Context(), 2, notes.Note{Title: "Geheim", Body: "x"}, false)
	if err != nil {
		t.Fatal(err)
	}
	a.fails("get_note", map[string]any{"id": foreign.ID}, "gibt es nicht")
	a.fails("append_to_note", map[string]any{"id": foreign.ID, "text": "x"}, "gibt es nicht")
}
