package notes

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"homecloud/internal/auth"
	"homecloud/internal/dashboard"
	"homecloud/internal/store"
)

type app struct {
	t    *testing.T
	db   *sql.DB
	dash *dashboard.Dashboard
	mux  *http.ServeMux
}

// newApp legt zwei Benutzer mit je einer Liste und einem Postit an: Benutzer 1
// hat Instanz 1 (Liste) und 2 (Postit), Benutzer 2 hat 3 und 4.
func newApp(t *testing.T) *app {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec("INSERT INTO users (id, name, password_hash) VALUES (1, 'max', ''), (2, 'eva', '')"); err != nil {
		t.Fatal(err)
	}
	dash := dashboard.New(db)
	for _, create := range []func(*sql.DB, *dashboard.Dashboard) (*Widget, error){New, NewPostit} {
		widget, err := create(db, dash)
		if err != nil {
			t.Fatal(err)
		}
		dash.Register(widget)
	}
	for user := range int64(2) {
		if err := dash.AddDefaults(t.Context(), user+1, "pi"); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	dash.Routes(mux)
	return &app{t, db, dash, mux}
}

func (a *app) do(user int64, method, path string, form url.Values, status int) string {
	a.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.WithUser(req.Context(), auth.User{ID: user}))
	rec := httptest.NewRecorder()
	a.mux.ServeHTTP(rec, req)
	if rec.Code != status {
		a.t.Errorf("%s %s: %d, erwartet %d\n%s", method, path, rec.Code, status, rec.Body)
	}
	return rec.Body.String()
}

func note1(title, body string) url.Values { return url.Values{"title": {title}, "body": {body}} }

func contains(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(body, s) {
			t.Errorf("%q fehlt in:\n%s", s, body)
		}
	}
}

// save schickt eine Notiz wie notes.js und liefert ihren neuen Stand.
func (a *app) save(user int64, method, path string, form url.Values) saveResult {
	a.t.Helper()
	var res saveResult
	if err := json.Unmarshal([]byte(a.do(user, method, path, form, 200)), &res); err != nil {
		a.t.Fatal(err)
	}
	return res
}

func with(form url.Values, key, value string) url.Values {
	form.Set(key, value)
	return form
}

func lacks(t *testing.T, body string, unwanted ...string) {
	t.Helper()
	for _, s := range unwanted {
		if strings.Contains(body, s) {
			t.Errorf("%q unerwartet in:\n%s", s, body)
		}
	}
}

func TestLifecycle(t *testing.T) {
	a := newApp(t)
	contains(t, a.do(1, "GET", "/w/1", nil, 200), "Noch keine Notizen")
	contains(t, a.do(1, "GET", "/w/1/notes/new", nil, 200), "<textarea", `data-note=""`)

	first := a.save(1, "POST", "/w/1/notes", note1("Einkauf <1>", "**Milch**\r\nBrot"))
	contains(t, a.do(1, "GET", "/w/1", nil, 200), "Einkauf &lt;1&gt;</span>")
	contains(t, a.do(1, "GET", "/w/1/notes/1", nil, 200), "<h3>Einkauf &lt;1&gt;</h3>", "<strong>Milch</strong>", "<br", first.Base)
	contains(t, a.do(1, "GET", "/w/1/notes/1/edit", nil, 200), `data-note="1"`, first.Base, "**Milch**\nBrot</textarea>")

	second := a.save(1, "PUT", "/w/1/notes/1", with(note1("Einkauf", "~~Käse~~ ==Brot=="), "base", first.Base))
	contains(t, a.do(1, "GET", "/w/1/notes/1", nil, 200), "<del>Käse</del>", "<mark>Brot</mark>", second.Base)

	// Eine leer geräumte Notiz bleibt als leere bestehen.
	a.save(1, "PUT", "/w/1/notes/1", with(note1("", ""), "base", second.Base))
	contains(t, a.do(1, "GET", "/w/1", nil, 200), "Leere Notiz</span>")

	contains(t, a.do(1, "DELETE", "/w/1/notes/1", nil, 200), "Noch keine Notizen")
	a.do(1, "GET", "/w/1/notes/1/edit", nil, 404)
	contains(t, a.do(1, "GET", "/w/1/notes/1", nil, 200), "Noch keine Notizen") // zurück zur Liste
}

func TestPostit(t *testing.T) {
	a := newApp(t)
	contains(t, a.do(1, "GET", "/w/2", nil, 200), "<textarea", `data-note=""`) // leeres Blatt

	n := a.save(1, "POST", "/w/2/postit", note1("egal", "- [ ] Milch"))
	a.do(1, "POST", "/w/2/postit", note1("", "zweites Blatt"), http.StatusConflict)
	a.save(1, "POST", "/w/1/notes", note1("Andere", "neuer"))
	contains(t, a.do(1, "GET", "/w/2", nil, 200), "Milch", `data-task="0"`)
	contains(t, a.do(1, "GET", "/w/1", nil, 200), "Postit</span>", "Andere</span>") // steht auch in der Liste

	// Schreiben und Abhaken ändern den Namen nicht, auch nicht über die Liste
	// und wenn der Text selbst mit "Postit" beginnt.
	n = a.save(1, "PUT", "/w/2/postit/1/task", url.Values{"task": {"0"}, "checked": {"1"}, "base": {n.Base}})
	n = a.save(1, "PUT", "/w/2/postit/1", with(note1("", "Postit"), "base", n.Base))
	contains(t, a.do(1, "GET", "/w/1/notes/1/edit", nil, 200), `name="title" value="Postit"`)
	n = a.save(1, "PUT", "/w/1/notes/1", with(note1("postit", "über die Liste"), "base", n.Base))
	contains(t, a.do(1, "GET", "/w/2", nil, 200), "über die Liste")

	// Umbenannt oder gelöscht: wieder ein leeres Blatt.
	n = a.save(1, "PUT", "/w/1/notes/1", with(note1("Archiv", "x"), "base", n.Base))
	contains(t, a.do(1, "GET", "/w/2", nil, 200), "<textarea", `data-note=""`)
	a.save(1, "PUT", "/w/1/notes/1", with(note1("Postit", "x"), "base", n.Base))
	a.do(1, "DELETE", "/w/1/notes/1", nil, 200)
	contains(t, a.do(1, "GET", "/w/2", nil, 200), "<textarea", `data-note=""`)

	// Jeder Benutzer hat sein eigenes.
	a.save(1, "POST", "/w/2/postit", note1("", "von Max"))
	a.save(2, "POST", "/w/4/postit", note1("", "von Eva"))
	contains(t, a.do(2, "GET", "/w/4", nil, 200), "von Eva")
	contains(t, a.do(1, "GET", "/w/2", nil, 200), "von Max")
}

func TestOrderAndPin(t *testing.T) {
	a := newApp(t)
	for _, title := range []string{"Alt", "Mittel", "Neu"} {
		a.save(1, "POST", "/w/1/notes", note1(title, ""))
	}
	if _, err := a.db.Exec("UPDATE notes SET updated_at = id"); err != nil {
		t.Fatal(err)
	}
	order := func() string {
		var out string
		for _, m := range regexp.MustCompile(`(Alt|Mittel|Neu)</span>`).FindAllStringSubmatch(a.do(1, "GET", "/w/1", nil, 200), -1) {
			out += m[1] + " "
		}
		return out
	}
	if got := order(); got != "Neu Mittel Alt " {
		t.Errorf("neueste zuerst: %s", got)
	}
	contains(t, a.do(1, "PUT", "/w/1/notes/1/pin", url.Values{"pinned": {"1"}}, 200), "Lösen", "<h3>Alt</h3>")
	if got := order(); got != "Alt Neu Mittel " {
		t.Errorf("angeheftet zuerst: %s", got)
	}
	contains(t, a.do(1, "PUT", "/w/1/notes/1/pin", url.Values{"pinned": {"0"}}, 200), "Anheften", "<h3>Alt</h3>")
	if got := order(); got != "Neu Mittel Alt " {
		t.Errorf("nach Lösen: %s", got)
	}
}

func TestTitle(t *testing.T) {
	a := newApp(t)
	for body, want := range map[string]string{
		"\n\n## Ideen\nmehr":          "Ideen",
		"- [x] ~~**Milch**~~\n- Brot": "Milch",
		"1. ==Erstens==":              "Erstens",
		"---\ntext":                   "Ohne Titel",
		"2 Eier":                      "2 Eier",
		strings.Repeat("ä", 70):       strings.Repeat("ä", 60) + "…",
	} {
		// In der Liste steht die erste Zeile, in der Notiz nicht noch einmal.
		n := a.save(1, "POST", "/w/1/notes", note1(" ", body))
		lacks(t, a.do(1, "GET", fmt.Sprintf("/w/1/notes/%d", n.ID), nil, 200), "<h3>")
		contains(t, a.do(1, "GET", "/w/1", nil, 200), "<span>"+want+"</span>")
	}
	// Ein abgeleiteter Titel folgt dem Text, ein eigener bleibt.
	n := a.save(1, "POST", "/w/1/notes", note1("", "Alte Zeile"))
	path := fmt.Sprintf("/w/1/notes/%d", n.ID)
	contains(t, a.do(1, "GET", path+"/edit", nil, 200), `name="title" value=""`)
	n = a.save(1, "PUT", path, with(note1("", "Neue Zeile"), "base", n.Base))
	contains(t, a.do(1, "GET", "/w/1", nil, 200), "Neue Zeile</span>")
	a.save(1, "PUT", path, with(note1("Eigener", "Neue Zeile"), "base", n.Base))
	contains(t, a.do(1, "GET", path, nil, 200), "<h3>Eigener</h3>")
}

func TestTasks(t *testing.T) {
	a := newApp(t)
	const body = "- [ ] Milch\n  - [x] Hafer\n- [link](http://x)\n\n```\n- [ ] kein Haken\n```\n\n1. [X] Ärger\n\n   Absatz\n\n> - [ ] Zitat"
	n := a.save(1, "POST", "/w/1/notes", note1("", body))
	shown := a.do(1, "GET", "/w/1/notes/1", nil, 200)
	contains(t, shown, `data-task="0" aria-label="erledigt">`, `data-task="1" aria-label="erledigt" checked>`, `data-task="2" aria-label="erledigt" checked>`, `data-task="3"`)
	lacks(t, shown, `data-task="4"`, "disabled")

	for task, checked := range map[string]string{"0": "1", "1": "0", "2": "0", "3": "1"} {
		n = a.save(1, "PUT", "/w/1/notes/1/task", url.Values{"task": {task}, "checked": {checked}, "base": {n.Base}})
	}
	var got string
	if err := a.db.QueryRow("SELECT body FROM notes").Scan(&got); err != nil {
		t.Fatal(err)
	}
	want := "- [x] Milch\n  - [ ] Hafer\n- [link](http://x)\n\n```\n- [ ] kein Haken\n```\n\n1. [ ] Ärger\n\n   Absatz\n\n> - [x] Zitat"
	if got != want {
		t.Errorf("Text nach dem Abhaken:\n%s", got)
	}

	a.do(1, "PUT", "/w/1/notes/1/task", url.Values{"task": {"x"}, "base": {n.Base}}, http.StatusBadRequest)
	a.do(1, "PUT", "/w/1/notes/1/task", url.Values{"task": {"4"}, "base": {n.Base}}, http.StatusConflict)
	a.do(1, "PUT", "/w/1/notes/1/task", url.Values{"task": {"-1"}, "base": {n.Base}}, http.StatusConflict)
}

func TestConflict(t *testing.T) {
	a := newApp(t)
	old := a.save(1, "POST", "/w/1/notes", note1("", "- [ ] Anfang"))
	a.save(1, "PUT", "/w/1/notes/1", with(note1("", "- [ ] vom Handy"), "base", old.Base))
	a.do(1, "PUT", "/w/1/notes/1", with(note1("", "vom PC"), "base", old.Base), http.StatusConflict)
	a.do(1, "PUT", "/w/1/notes/1", note1("", "ohne Stand"), http.StatusConflict)
	a.do(1, "PUT", "/w/1/notes/1/task", url.Values{"task": {"0"}, "checked": {"1"}, "base": {old.Base}}, http.StatusConflict)
	contains(t, a.do(1, "GET", "/w/1/notes/1", nil, 200), "vom Handy")
}

func TestForeignNotes(t *testing.T) {
	a := newApp(t)
	n := a.save(2, "POST", "/w/4/postit", note1("", "von Eva"))
	for _, path := range []string{"/w/1", "/w/2", "/w/1/notes/1", "/w/2/postit/1"} {
		lacks(t, a.do(1, "GET", path, nil, 200), "von Eva", "Postit</span>")
	}
	for _, path := range []string{"/w/1/notes/1", "/w/2/postit/1", "/w/3/notes/1", "/w/4/postit/1"} {
		a.do(1, "GET", path+"/edit", nil, 404)
		a.do(1, "PUT", path, with(note1("x", "x"), "base", n.Base), 404)
		a.do(1, "PUT", path+"/task", url.Values{"task": {"0"}, "base": {n.Base}}, 404)
	}
	for _, path := range []string{"/w/1/notes/1", "/w/3/notes/1"} {
		a.do(1, "PUT", path+"/pin", url.Values{"pinned": {"1"}}, 404)
		a.do(1, "DELETE", path, nil, 404)
	}
	a.do(1, "GET", "/w/3/notes/1", nil, 404)
	contains(t, a.do(2, "GET", "/w/3/notes/1", nil, 200), "von Eva", "Anheften")
}

func TestNotesSurviveWidgetRemoval(t *testing.T) {
	a := newApp(t)
	a.save(1, "POST", "/w/1/notes", note1("Bleibt", ""))
	if err := a.dash.Delete(t.Context(), 1, 1); err != nil {
		t.Fatal(err)
	}
	inst, err := a.dash.Add(t.Context(), 1, a.dash.Widget("notes"))
	if err != nil {
		t.Fatal(err)
	}
	contains(t, a.do(1, "GET", fmt.Sprintf("/w/%d", inst.ID), nil, 200), "Bleibt")
}

func TestMarkdownIsSafe(t *testing.T) {
	a := newApp(t)
	evil := "<script>alert(1)</script>\n\n<img src=x onerror=alert(1)>\n\n" +
		"[a](javascript:alert(1)) [b](JaVaScRiPt:alert(1)) [c](data:text/html,x)\n\n" +
		"<javascript:alert(1)>\n\n![d](javascript:alert(1))\n\n[e](http://x \"\\\" onclick=\\\"alert(1)\")\n\n" +
		"==<script>alert(1)</script>== == === ==="
	a.save(1, "POST", "/w/1/notes", note1("x", evil))
	body := a.do(1, "GET", "/w/1/notes/1", nil, 200)
	lacks(t, strings.ToLower(body), "<script", "onerror", `="javascript:`, `="data:`, `" onclick="`)
	contains(t, body, `href="http://x"`)
}
