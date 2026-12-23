package files

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"homecloud/internal/auth"
	"homecloud/internal/dashboard"
	"homecloud/internal/files"
)

type app struct {
	t   *testing.T
	dir string
	w   *Widget
	h   http.Handler
}

func newApp(t *testing.T, requireMount bool) *app {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"Jellyfin/Filme/f.mkv": "film", "Videos/clip.mp4": "0123456789", "böse <b>.html": "<script>", "liste.txt": "Zeile",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	opts := files.Options{Path: dir, Writable: true, Protected: []string{"Jellyfin"}}
	if requireMount {
		opts.RequireMount, opts.Path = true, "/" // die Systemplatte selbst
	}
	store, err := files.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	w, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	return &app{t, dir, w, w.Handler()}
}

func (a *app) send(req *http.Request, status int, want ...string) *httptest.ResponseRecorder {
	a.t.Helper()
	req = req.WithContext(auth.WithUser(req.Context(), auth.User{ID: 1}))
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	if rec.Code != status {
		a.t.Errorf("%s %s: %d, erwartet %d\n%s", req.Method, req.URL, rec.Code, status, rec.Body)
	}
	for _, s := range want {
		if !strings.Contains(rec.Body.String(), s) {
			a.t.Errorf("%s %s: %q fehlt in\n%s", req.Method, req.URL, s, rec.Body)
		}
	}
	return rec
}

func (a *app) get(path string, status int, want ...string) *httptest.ResponseRecorder {
	a.t.Helper()
	return a.send(httptest.NewRequest("GET", path, nil), status, want...)
}

func (a *app) post(path, form string, status int, want ...string) *httptest.ResponseRecorder {
	a.t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return a.send(req, status, want...)
}

func TestListAndWidget(t *testing.T) {
	a := newApp(t, false)
	a.get("/files/list", 200, "böse &lt;b&gt;.html", "geschützt", "data-writable", "Jellyfin")
	a.get("/files/list?dir=Videos", 200, "clip.mp4", "10 Byte")
	a.get("/files/list?dir=fehlt", 200, "Das gibt es nicht mehr.")
	html, err := a.w.Render(t.Context(), dashboard.Instance{ID: 7})
	if err != nil || !strings.Contains(string(html), "Videos") || !strings.Contains(string(html), "frei") {
		t.Error(html, err)
	}
}

func TestDiskMissing(t *testing.T) {
	a := newApp(t, true)
	body := a.get("/files/list", 200, "Die Festplatte ist nicht verbunden.").Body.String()
	if strings.Contains(body, "data-writable") {
		t.Error("Hochladen trotzdem angeboten")
	}
	a.post("/files/mkdir", "name=x", 503)
	a.send(httptest.NewRequest("POST", "/files/uploads", strings.NewReader(`{"name":"x","size":1}`)), 503)
	html, err := a.w.Render(t.Context(), dashboard.Instance{ID: 7})
	if err != nil || !strings.Contains(string(html), "nicht verbunden") {
		t.Error(html, err)
	}
}

func TestRaw(t *testing.T) {
	a := newApp(t, false)
	res := a.get("/files/raw?path="+url.QueryEscape("böse <b>.html"), 200)
	if h := res.Header(); h.Get("Content-Type") != "application/octet-stream" ||
		h.Get("Content-Disposition") != "attachment; filename*=UTF-8''b%C3%B6se%20%3Cb%3E.html" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("HTML darf nicht im Browser laufen:", h)
	}
	if h := a.get("/files/raw?path=liste.txt", 200, "Zeile").Header(); !strings.HasPrefix(h.Get("Content-Disposition"), "inline") {
		t.Error(h)
	}
	// Vorspulen in Videos
	req := httptest.NewRequest("GET", "/files/raw?path=Videos/clip.mp4", nil)
	req.Header.Set("Range", "bytes=3-5")
	if got := a.send(req, 206).Body.String(); got != "345" {
		t.Error(got)
	}
	a.get("/files/raw?path=Videos", 404)
	a.get("/files/raw?path=../../etc/passwd", 404)
}

func TestChanges(t *testing.T) {
	a := newApp(t, false)
	a.post("/files/mkdir", "name=Neu", 200, "angelegt")
	a.post("/files/mkdir", "name=Neu", 409)
	a.post("/files/ask", "action=move", 200, "zuerst etwas auswählen")
	a.post("/files/ask", "action=rename&path=liste.txt&path=Neu", 200, "genau einen")
	a.post("/files/rename", "path=liste.txt&name=Neu", 422, "gibt es hier schon", `value="Neu"`)
	a.post("/files/rename", "path=liste.txt&name=l.txt", 200, "Umbenannt")
	body := a.post("/files/ask", "action=move&path=Neu&dest=Videos&dest=", 200, "Jellyfin").Body.String()
	if strings.Contains(body, `name="dest" value="Neu"`) {
		t.Error("Ordner als eigenes Ziel angeboten")
	}
	a.post("/files/move", "path=l.txt&path=fehlt&dest=Neu", 200, "1 Eintrag verschoben", "„fehlt“: Das gibt es nicht mehr.")
	a.post("/files/delete", "dir=Jellyfin&path=Jellyfin/Filme", 422, "geschützten Ordner", "confirmed")
	a.post("/files/delete", "dir=Jellyfin&path=Jellyfin/Filme&confirmed=1", 200, "Papierkorb gelegt")

	id := regexp.MustCompile(`name="id" value="([a-z0-9]+)"`).FindStringSubmatch(a.get("/files/trash", 200, "aus Jellyfin/Filme").Body.String())
	if id == nil {
		t.Fatal("Papierkorb ohne Kennung")
	}
	a.post("/files/trash/restore", "id="+id[1], 200, "Wiederhergestellt: Jellyfin/Filme", "Der Papierkorb ist leer")
	a.get("/files/list?dir=Jellyfin/Filme", 200, "f.mkv")
	a.post("/files/delete", "path=Neu", 200)
	id = regexp.MustCompile(`name="id" value="([a-z0-9]+)"`).FindStringSubmatch(a.get("/files/trash", 200).Body.String())
	a.post("/files/trash/purge", "id="+id[1], 200, "endgültig gelöscht", "Der Papierkorb ist leer")
}

func TestUploadProtocol(t *testing.T) {
	a := newApp(t, false)
	start := func() string {
		t.Helper()
		body := a.send(httptest.NewRequest("POST", "/files/uploads",
			strings.NewReader(`{"dir":"Videos","name":"neu.mp4","size":6}`)), 200).Body.String()
		return regexp.MustCompile(`"id":"([a-z0-9]+)"`).FindStringSubmatch(body)[1]
	}
	id := start()
	patch := func(offset, content string, status int, want string) {
		t.Helper()
		req := httptest.NewRequest("PATCH", "/files/uploads/"+id, strings.NewReader(content))
		req.Header.Set("Upload-Offset", offset)
		a.send(req, status, want)
	}
	patch("", "abc", 400, "")
	patch("0", "abc", 200, `"offset":3`)
	patch("0", "abc", 409, "")
	patch("3", "def", 200, `"path":"Videos/neu.mp4"`)
	id = start()
	a.send(httptest.NewRequest("DELETE", "/files/uploads/"+id, nil), 204)
	patch("0", "abc", 404, "")
}

func TestSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0 Byte", 999: "999 Byte", 1000: "1,0 kB", 999_950: "1,0 MB", 4_700_000_000: "4,7 GB", 25_000_000_000: "25 GB"} {
		if got := size(n); got != want {
			t.Errorf("size(%d) = %q, erwartet %q", n, got, want)
		}
	}
}
