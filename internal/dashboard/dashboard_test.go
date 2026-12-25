package dashboard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"homecloud/internal/auth"
	"homecloud/internal/store"
)

type fakeWidget struct {
	typ  string
	w, h int
}

func (f fakeWidget) Type() string                   { return f.typ }
func (f fakeWidget) Title() string                  { return f.typ }
func (f fakeWidget) Icon() string                   { return "x" }
func (f fakeWidget) Description() string            { return "Beschreibung" }
func (f fakeWidget) DefaultConfig() json.RawMessage { return json.RawMessage(`{"a":1}`) }
func (f fakeWidget) DefaultSize() (int, int)        { return f.w, f.h }
func (f fakeWidget) Routes(*http.ServeMux)          {}
func (f fakeWidget) Render(context.Context, Instance) (template.HTML, error) {
	return template.HTML("Inhalt " + f.typ), nil
}

type repeatableWidget struct{ fakeWidget }

func (repeatableWidget) Label(context.Context, Instance) (string, error) { return "", nil }

func newDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec("INSERT INTO users (id, name, password_hash) VALUES (1, 'max', ''), (2, 'eva', '')"); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestFreeSpot(t *testing.T) {
	left := Instance{X: 0, Y: 0, W: 6, H: 3}
	right := Instance{X: 6, Y: 0, W: 6, H: 2}
	for name, tt := range map[string]struct {
		existing   []Instance
		w, h, x, y int
	}{
		"leer":              {nil, 4, 2, 0, 0},
		"daneben":           {[]Instance{left}, 6, 2, 6, 0},
		"unter dem Rechten": {[]Instance{left, right}, 6, 2, 6, 2},
		"volle Breite":      {[]Instance{left, right}, 12, 1, 0, 3},
		"zu breit":          {[]Instance{left}, 20, 1, 0, 3},
	} {
		if x, y := freeSpot(tt.existing, tt.w, tt.h); x != tt.x || y != tt.y {
			t.Errorf("%s: %d,%d, erwartet %d,%d", name, x, y, tt.x, tt.y)
		}
	}
}

func TestAddDefaults(t *testing.T) {
	db := newDB(t)
	ctx := t.Context()
	types := func(d *Dashboard, user int64) (out string) {
		t.Helper()
		if err := d.AddDefaults(ctx, user, "pi"); err != nil {
			t.Fatal(err)
		}
		list, err := d.Instances(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range list {
			out += i.Type + " "
		}
		return out
	}

	d := New(db)
	d.Register(fakeWidget{"a", 6, 3})
	types(d, 1)
	if got := types(d, 1); got != "a " {
		t.Errorf("zweiter Aufruf: %q", got)
	}
	// Ein Update bringt ein neues Widget mit, ein entferntes bleibt weg.
	if _, err := db.Exec("DELETE FROM widget_instances WHERE user_id = 1"); err != nil {
		t.Fatal(err)
	}
	d.Register(fakeWidget{"b", 6, 3})
	if got := types(d, 1); got != "b " {
		t.Errorf("nach Update: %q", got)
	}
	if got := types(d, 2); got != "a b " {
		t.Errorf("anderer Benutzer: %q", got)
	}
}

func TestInstanceAccess(t *testing.T) {
	db := newDB(t)
	d := New(db)
	a, b := fakeWidget{"a", 6, 3}, fakeWidget{"b", 6, 3}
	d.Register(a)
	d.Register(b)
	if err := d.AddDefaults(t.Context(), 1, "pi"); err != nil { // Instanz 1: a, 2: b
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	d.Routes(mux)
	mux.HandleFunc("GET /w/{id}/a", d.Handle(a, func(http.ResponseWriter, *http.Request, Instance) error { return nil }))

	for _, tt := range []struct {
		user   int64
		path   string
		status int
	}{
		{1, "/w/1", 200},
		{2, "/w/1", 404}, // fremde Instanz
		{0, "/w/1", 404},
		{1, "/w/99", 404},
		{1, "/w/abc", 404},
		{1, "/w/1/a", 200},
		{1, "/w/2/a", 404}, // falscher Typ
		{2, "/w/1/a", 404},
	} {
		req := httptest.NewRequest("GET", tt.path, nil)
		req = req.WithContext(auth.WithUser(req.Context(), auth.User{ID: tt.user}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != tt.status {
			t.Errorf("Benutzer %d, %s: %d, erwartet %d", tt.user, tt.path, rec.Code, tt.status)
		}
	}
}

func TestLayoutRoutes(t *testing.T) {
	db := newDB(t)
	d := New(db)
	a := repeatableWidget{fakeWidget{"a", 6, 3}}
	d.Register(a)
	for user := range int64(2) { // Instanz 1 gehört Benutzer 1, Instanz 2 Benutzer 2
		if err := d.AddDefaults(t.Context(), user+1, "pi"); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	d.Routes(mux)
	do := func(method, path, contentType, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		req = req.WithContext(auth.WithUser(req.Context(), auth.User{ID: 1}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	layout := func(user int64) (out string) {
		t.Helper()
		list, err := d.Instances(t.Context(), user)
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range list {
			out += fmt.Sprintf("%d:%d,%d,%d,%d ", i.ID, i.X, i.Y, i.W, i.H)
		}
		return out
	}

	if _, err := d.Add(t.Context(), 1, a); err != nil {
		t.Fatal(err)
	}
	if got := layout(1); got != "1:0,0,6,3 3:6,0,6,3 " {
		t.Fatalf("nach Hinzufügen: %s", got)
	}

	for body, status := range map[string]int{
		`kein json`:                                                           400,
		`[{"id":1,"x":7,"y":0,"w":6,"h":3}]`:                                  400, // ragt rechts hinaus
		`[{"id":1,"x":-1,"y":0,"w":6,"h":3}]`:                                 400,
		`[{"id":1,"x":0,"y":0,"w":0,"h":3}]`:                                  400,
		`[{"id":1,"x":0,"y":9223372036854775807,"w":1,"h":1}]`:                400,
		`[{"id":1,"x":1,"y":1,"w":2,"h":2},{"id":2,"x":0,"y":0,"w":1,"h":1}]`: 409, // fremde Instanz
	} {
		if code := do("PUT", "/api/layout", "application/json", body); code != status {
			t.Errorf("%s: %d, erwartet %d", body, code, status)
		}
	}
	if got := layout(1) + layout(2); got != "1:0,0,6,3 3:6,0,6,3 2:0,0,6,3 " {
		t.Errorf("abgelehnte Layouts haben etwas geändert: %s", got)
	}

	if code := do("PUT", "/api/layout", "application/json",
		`[{"id":1,"x":8,"y":2,"w":4,"h":5},{"id":3,"x":0,"y":0,"w":3,"h":2}]`); code != http.StatusNoContent {
		t.Errorf("Speichern: %d", code)
	}
	if got := layout(1); got != "3:0,0,3,2 1:8,2,4,5 " {
		t.Errorf("nach Speichern: %s", got)
	}

	// Ein ausgeblendetes Widget lässt sich nicht verschieben.
	if err := d.Hide(t.Context(), 1, 1); err != nil {
		t.Fatal(err)
	}
	if code := do("PUT", "/api/layout", "application/json", `[{"id":1,"x":0,"y":0,"w":4,"h":5}]`); code != http.StatusConflict {
		t.Errorf("ausgeblendetes Widget verschieben: %d", code)
	}
}

func TestVisibility(t *testing.T) {
	db := newDB(t)
	d := New(db)
	single, many := fakeWidget{"a", 6, 3}, repeatableWidget{fakeWidget{"b", 6, 3}}
	d.Register(single)
	d.Register(many)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(d.AddDefaults(ctx, 1, "pi")) // 1: a links, 2: b rechts
	must(d.SetConfig(ctx, 1, "bleibt"))
	at := func(inst Instance, err error, id int64, x, y int) {
		t.Helper()
		must(err)
		if inst.ID != id || inst.X != x || inst.Y != y || inst.Hidden {
			t.Errorf("%+v, erwartet %d bei %d,%d", inst, id, x, y)
		}
	}

	// Alter Platz frei: Das Widget kommt genau dorthin zurück.
	must(d.Hide(ctx, 1, 1))
	inst, err := d.Show(ctx, 1, 1)
	at(inst, err, 1, 0, 0)
	if string(inst.Config) != `"bleibt"` {
		t.Errorf("Einstellungen verloren: %s", inst.Config)
	}

	// Alter Platz belegt: Es weicht auf den nächsten freien aus.
	must(d.Hide(ctx, 1, 1))
	inst, err = d.Add(ctx, 1, many)
	at(inst, err, 3, 0, 0)
	inst, err = d.Add(ctx, 1, single) // nur einmal sinnvoll: blendet 1 ein
	at(inst, err, 1, 0, 3)
	inst, err = d.Add(ctx, 1, single)
	at(inst, err, 1, 0, 3)

	// Ausgeblendetes kommt nicht durch AddDefaults zurück.
	must(d.Hide(ctx, 1, 2))
	must(d.AddDefaults(ctx, 1, "pi"))
	list, err := d.Instances(ctx, 1)
	must(err)
	if len(list) != 3 {
		t.Errorf("%d Widgets, erwartet 3", len(list))
	}

	// Fremde und unbekannte Widgets bleiben unberührt.
	_, showErr := d.Show(ctx, 2, 2)
	for name, err := range map[string]error{
		"Einblenden": showErr, "Ausblenden": d.Hide(ctx, 2, 1), "Löschen": d.Delete(ctx, 2, 1), "unbekannt": d.Delete(ctx, 1, 99),
	} {
		if !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("%s: %v", name, err)
		}
	}
	must(d.Delete(ctx, 1, 2))
	if _, err := d.Show(ctx, 1, 2); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("gelöschtes Widget: %v", err)
	}
}
